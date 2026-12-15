package proxy

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe"

	"github.com/google/uuid"
	"golang.org/x/net/http2"

	"github.com/zhangyw-cn/httpproxy/internal/capture"
	"github.com/zhangyw-cn/httpproxy/internal/flow"
	"github.com/zhangyw-cn/httpproxy/internal/wsframe"
)

// golang.org/x/net/http2 v0.43.0 rejects :protocol unless GODEBUG=http2xconnect=1.
// The MITM server is that package, so extended CONNECT has to be turned on here
// or a websocket stream never reaches the handler.
//
//go:linkname disableExtendedConnectProtocol golang.org/x/net/http2.disableExtendedConnectProtocol
var disableExtendedConnectProtocol bool

func init() {
	disableExtendedConnectProtocol = false
}

func (p *Proxy) handleHTTP2(conn *tls.Conn, connectAuthority, upstreamSNI string) {
	server := &http2.Server{}
	server.ServeConn(conn, &http2.ServeConnOpts{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p.handleHTTP2Request(w, req, connectAuthority, upstreamSNI)
		}),
	})
}

func (p *Proxy) handleHTTP2Request(w http.ResponseWriter, req *http.Request, connectAuthority, upstreamSNI string) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		// A normal return makes http2 write an implicit 200.
		panic(http.ErrAbortHandler)
	}
	p.handlerWG.Add(1)
	p.mu.Unlock()
	defer p.handlerWG.Done()

	// Each decrypted HTTP/2 stream counts once; the CONNECT itself was
	// counted as a tunnel by handleConnect.
	clientHost := connectAuthority
	if clientHost == "" {
		clientHost = req.Host
	}
	p.clientRequestAddr(req.RemoteAddr, clientHost)

	// Recording is decided per stream so pausing capture stops new flows
	// without tearing down the already-decrypted connection.
	record := p.currentPolicy().Decide(true, connectAuthority) == capture.Record

	clientBody := req.Body
	if clientBody != nil {
		defer clientBody.Close()
	}
	req.URL.Scheme = "https"
	req.URL.Host = connectAuthority

	if req.Method == "CONNECT" && strings.EqualFold(req.Header.Get(":protocol"), "websocket") {
		p.handleHTTP2WebSocket(w, req, connectAuthority, upstreamSNI, record)
		return
	}

	mockOut, mockName, mockErr := p.considerMock(req, isWebSocketRequest(req))
	if mockErr != nil {
		p.writeMockErrorHTTP2(w, req, connectAuthority, record, mockOut, mockName, mockErr)
		return
	}
	if mockReturn(mockOut) {
		p.serveMockReturnHTTP2(w, req, connectAuthority, record, mockOut, mockName)
		return
	}

	var f flow.Flow
	var rec *flowRecord
	var limit int64
	if record {
		f = flow.Flow{
			ID:          uuid.NewString(),
			Scheme:      "https",
			Method:      req.Method,
			Host:        connectAuthority,
			Path:        req.URL.RequestURI(),
			HTTPVersion: "2",
			StartedAt:   time.Now(),
			ClientAddr:  req.RemoteAddr,
		}
		if addr, profile, ok := p.hostsForURL(req.URL); ok {
			f.UpstreamAddr = addr
			f.HostsProfile = profile
		}
		noteMock(&f, mockOut, mockName)
		rec, limit = p.startFlow(req, &f)
	}
	upReq := req
	if mockForward(mockOut) {
		rewritten, err := forwardRequest(req, mockOut)
		if err != nil {
			p.writeMockErrorHTTP2(w, req, connectAuthority, false, mockOut, mockName, err)
			if rec != nil {
				f.StatusCode = http.StatusBadGateway
				f.Error = mockFailureText(err)
				discardRequestBody(req)
				p.finishRecord(rec, nil, nil)
			}
			return
		}
		upReq = rewritten
		if record && mockOut.ReqBodySet && req.Body != nil {
			_, _ = io.Copy(io.Discard, req.Body)
		}
	}
	if p.isLoopbackTarget(req.URL) {
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		if record {
			p.failUpstream(rec, errSelfProxy)
		}
		return
	}
	prepareOutgoing(upReq, false)
	resp, err := p.roundTrip(upReq, upstreamSNI)
	if err != nil {
		if errors.Is(err, errSelfProxy) {
			http.Error(w, selfProxyMessage, http.StatusBadGateway)
		} else {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
		}
		if record {
			p.failUpstream(rec, err)
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if mockForward(mockOut) {
		status := resp.StatusCode
		ch, mockErr := applyMockResponse(resp, mockOut)
		if mockErr != nil {
			p.failMockUpstream(nil, w, rec, &f, upReq, mockOut, status, mockErr)
			return
		}
		if record && mockUpstreamWanted(mockOut, ch) {
			f.MockUpstream = mockUpstreamOf(upReq, mockOut, status)
		}
		applyRespChange(resp, ch)
	}
	if record {
		f.StatusCode = resp.StatusCode
		f.RespHeaders = copyHeaders(resp.Header)
	}
	removeHopHeaders(resp.Header)
	for name, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if !record {
		writeErr := copyAndFlush(w, resp.Body)
		if writeErr != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
		}
		_ = resp.Body.Close()
		resp.Body = http.NoBody
		return
	}
	respCapture := p.openBodyCapture(limit)
	writeErr := copyAndFlush(w, io.TeeReader(resp.Body, respCapture))
	if writeErr != nil {
		_, _ = io.Copy(respCapture, resp.Body)
		f.Error = writeErr.Error()
	}
	_ = resp.Body.Close()
	resp.Body = http.NoBody
	p.finishRecord(rec, resp.Header, respCapture)
}

func (p *Proxy) handleHTTP2WebSocket(w http.ResponseWriter, req *http.Request, connectAuthority, upstreamSNI string, record bool) {
	var f flow.Flow
	var rec *flowRecord
	if record {
		host := connectAuthority
		if host == "" {
			host = req.Host
		}
		f = flow.Flow{
			ID:          uuid.NewString(),
			Scheme:      "https",
			Method:      req.Method,
			Host:        host,
			Path:        req.URL.RequestURI(),
			HTTPVersion: "2",
			StartedAt:   time.Now(),
			ClientAddr:  req.RemoteAddr,
		}
		if addr, profile, ok := p.hostsForURL(req.URL); ok {
			f.UpstreamAddr = addr
			f.HostsProfile = profile
		}
		// Frames belong in the message ring. A live body would be teed into ReqBody.
		meta := req.Clone(req.Context())
		meta.Body = http.NoBody
		meta.ContentLength = 0
		rec, _ = p.startFlow(meta, &f)
	}
	if p.isLoopbackTarget(req.URL) {
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		if record {
			p.failUpstream(rec, errSelfProxy)
		}
		return
	}

	// Browsers that see SETTINGS_ENABLE_CONNECT_PROTOCOL open websockets as
	// HTTP/2 extended CONNECT. Dial once and read ALPN before any request
	// bytes. h2 tries extended CONNECT; a peer that negotiated h2 but did
	// not send SETTINGS_ENABLE_CONNECT_PROTOCOL is closed and redialed
	// with HTTP/1.1 only. Any other ALPN uses HTTP/1.1 Upgrade here.
	conn, err := p.dialUpstreamTLS(req.Context(), req.URL, upstreamSNI)
	if err != nil {
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	if conn.ConnectionState().NegotiatedProtocol == "h2" {
		if p.websocketExtendedConnect(w, req, conn, rec, record) {
			return
		}
		h1, dialErr := p.dialUpstreamTLSProtos(req.Context(), req.URL, upstreamSNI, []string{"http/1.1"})
		if dialErr != nil {
			if record {
				p.failUpstream(rec, dialErr)
			}
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		p.websocketHTTP1Upgrade(w, req, h1, rec, record)
		return
	}
	p.websocketHTTP1Upgrade(w, req, conn, rec, record)
}

// websocketExtendedConnect reports whether the client response was handled.
// False means the peer negotiated h2 without extended CONNECT: the conn and
// the CONNECT body are already closed, and the caller redials with HTTP/1.1.
func (p *Proxy) websocketExtendedConnect(w http.ResponseWriter, req *http.Request, conn *tls.Conn, rec *flowRecord, record bool) bool {
	upstreamURL := *req.URL
	header := req.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	// net/http.Transport rejects ":protocol" before the HTTP/2 client encodes
	// the request. Restore it after that check, once a connection is in hand.
	header.Del(":protocol")
	bodyReader, bodyWriter := io.Pipe()
	upReq := &http.Request{
		Method:        "CONNECT",
		URL:           &upstreamURL,
		Host:          upstreamURL.Host,
		Header:        header,
		Body:          bodyReader,
		ContentLength: -1,
	}
	upReq = upReq.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			header.Set(":protocol", "websocket")
		},
	}))

	resp, err := p.roundTripTLSConn(upReq, conn)
	if err != nil {
		// Close the unbounded CONNECT body. roundTripTLSConn already closed conn.
		_ = bodyWriter.CloseWithError(err)
		if extendedConnectUnsupported(err) {
			return false
		}
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return true
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode/100 != 2 {
		_ = bodyWriter.Close()
		if rec != nil {
			rec.mu.Lock()
			rec.f.StatusCode = resp.StatusCode
			rec.f.RespHeaders = copyHeaders(resp.Header)
			rec.mu.Unlock()
		}
		copyResponseHeaders(w, resp.Header)
		w.WriteHeader(resp.StatusCode)
		writeErr := copyAndFlush(w, resp.Body)
		if writeErr != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
		}
		if record {
			p.finishRecord(rec, resp.Header, nil)
		}
		return true
	}

	p.relayWebSocket(w, req.Body, resp.Body, bodyWriter, resp.Header, resp.StatusCode, rec, record)
	return true
}

func extendedConnectUnsupported(err error) bool {
	return err != nil && strings.Contains(err.Error(), "extended connect not supported by peer")
}

func (p *Proxy) websocketHTTP1Upgrade(w http.ResponseWriter, req *http.Request, conn net.Conn, rec *flowRecord, record bool) {
	defer conn.Close()

	if strings.TrimSpace(req.Header.Get("Sec-WebSocket-Key")) == "" {
		if rec != nil {
			rec.mu.Lock()
			rec.f.StatusCode = http.StatusBadRequest
			if rec.f.Error == "" {
				rec.f.Error = "websocket: missing Sec-WebSocket-Key"
			}
			rec.mu.Unlock()
			p.finishRecord(rec, nil, nil)
		}
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}

	upReq, err := http1WebSocketRequest(req)
	if err != nil {
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	// Request.Write and ReadResponse do not watch req.Context. Close the
	// upstream conn when the browser goes away so this handler can return
	// and Close is not stuck on handlerWG.
	stopCancel := context.AfterFunc(req.Context(), func() { _ = conn.Close() })
	writeErr := upReq.Write(conn)
	var br *bufio.Reader
	var resp *http.Response
	if writeErr != nil {
		err = writeErr
	} else {
		br = bufio.NewReader(conn)
		resp, err = http.ReadResponse(br, upReq)
	}
	if !stopCancel() {
		if resp != nil {
			_ = resp.Body.Close()
			resp = nil
		}
		if err == nil {
			err = req.Context().Err()
		}
		if err == nil {
			err = context.Canceled
		}
	}
	if err != nil {
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		// Hop-by-hop fields, especially Connection: close, must not be written
		// on the browser's HTTP/2 stream.
		out := stripHopAndPseudo(resp.Header)
		if rec != nil {
			rec.mu.Lock()
			rec.f.StatusCode = resp.StatusCode
			rec.f.RespHeaders = copyHeaders(out)
			rec.mu.Unlock()
		}
		copyResponseHeaders(w, out)
		w.WriteHeader(resp.StatusCode)
		writeErr := copyAndFlush(w, resp.Body)
		if writeErr != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
		}
		if record {
			p.finishRecord(rec, out, nil)
		}
		return
	}

	// Extended CONNECT success is 200, not the upstream 101. Hop-by-hop
	// upgrade headers are not valid on the HTTP/2 response.
	hdr := stripHopAndPseudo(resp.Header)
	// A length on the HTTP/2 200 would end the stream before the frames.
	hdr.Del("Content-Length")
	// The upstream 101 accepts the key generated for that request. RFC 8441
	// requires this 200 to accept the browser's key instead.
	setBrowserWebSocketAccept(hdr, req.Header.Get("Sec-WebSocket-Key"))
	upstream := readerCloser{Reader: br, close: conn.Close}
	p.relayWebSocket(w, req.Body, upstream, nopCloserWriter{Writer: conn}, hdr, http.StatusOK, rec, record)
}

// relayWebSocket writes status to the browser and copies websocket frames
// unchanged in both directions. upWrite is closed when the client body ends;
// upRead is closed to unblock the other copy.
func (p *Proxy) relayWebSocket(w http.ResponseWriter, clientBody io.ReadCloser, upRead io.ReadCloser, upWrite io.WriteCloser, header http.Header, status int, rec *flowRecord, record bool) {
	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil {
		closeWrite(upWrite, err)
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	copyResponseHeaders(w, header)
	w.WriteHeader(status)
	if err := rc.Flush(); err != nil {
		closeWrite(upWrite, err)
		if rec != nil {
			rec.mu.Lock()
			rec.f.StatusCode = status
			rec.f.RespHeaders = copyHeaders(header)
			if rec.f.Error == "" {
				rec.f.Error = err.Error()
			}
			rec.mu.Unlock()
			p.finishRecord(rec, header, nil)
		}
		return
	}
	if rec != nil {
		rec.mu.Lock()
		rec.f.WebSocket = true
		rec.f.StatusCode = status
		rec.f.RespHeaders = copyHeaders(header)
		rec.mu.Unlock()
		p.publishOpen(rec)
		p.flushRecorder()
	}

	deflate := allowDeflate(header)
	var clientParser, serverParser *wsframe.Parser
	if rec != nil {
		clientParser = wsframe.New(wsframe.SideClient, deflate)
		serverParser = wsframe.New(wsframe.SideServer, deflate)
	}
	var quiet atomic.Bool
	dst := wsFlushWriter{ResponseWriter: w}
	done := make(chan struct{}, 2)
	go func() {
		body := clientBody
		if body == nil {
			body = http.NoBody
		}
		p.copyWS(upWrite, body, clientParser, rec, flow.WSClient, &quiet)
		_ = upWrite.Close()
		done <- struct{}{}
	}()
	go func() {
		p.copyWS(dst, upRead, serverParser, rec, flow.WSServer, &quiet)
		done <- struct{}{}
	}()
	<-done
	// The other direction is still copying. Closing here only unblocks it;
	// FinishedAt is set after that copy returns.
	quiet.Store(true)
	_ = upWrite.Close()
	_ = upRead.Close()
	if clientBody != nil {
		_ = clientBody.Close()
	}
	<-done
	if record {
		p.finishRecord(rec, header, nil)
	}
}

// dialUpstreamTLS dials with dialContext and the proxy's upstream TLS config.
// ServerName follows roundTrip: UpstreamTLS, unless upstreamSNI names a
// different host than the dial target. ALPN offers h2 and HTTP/1.1.
func (p *Proxy) dialUpstreamTLS(ctx context.Context, u *url.URL, upstreamSNI string) (*tls.Conn, error) {
	return p.dialUpstreamTLSProtos(ctx, u, upstreamSNI, []string{"h2", "http/1.1"})
}

// dialUpstreamTLSProtos is dialUpstreamTLS with an explicit ALPN list.
func (p *Proxy) dialUpstreamTLSProtos(ctx context.Context, u *url.URL, upstreamSNI string, nextProtos []string) (*tls.Conn, error) {
	addr := upstreamDialAddr(u)
	if addr == "" {
		return nil, errors.New("missing upstream address")
	}
	raw, err := p.dialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	host := ""
	if u != nil {
		host = u.Host
	}
	tc := tls.Client(raw, p.upstreamClientTLS(host, upstreamSNI, nextProtos))
	hsCtx, cancel := context.WithTimeout(ctx, tlsHandshakeTimeout)
	defer cancel()
	if err := tc.HandshakeContext(hsCtx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return tc, nil
}

func (p *Proxy) upstreamClientTLS(dialHost, upstreamSNI string, nextProtos []string) *tls.Config {
	cfg := p.baseTLS()
	sniHost := hostWithoutPort(upstreamSNI)
	name := hostWithoutPort(dialHost)
	if sniHost != "" && !strings.EqualFold(sniHost, name) {
		cfg.ServerName = sniHost
	} else if cfg.ServerName == "" {
		cfg.ServerName = name
	}
	cfg.NextProtos = nextProtos
	cfg.ClientSessionCache = p.sessionCache()
	return cfg
}

// roundTripTLSConn runs req on a connection whose handshake already finished.
// A second dial would be a different peer connection, so the transport is
// handed this conn once.
func (p *Proxy) roundTripTLSConn(req *http.Request, conn *tls.Conn) (*http.Response, error) {
	tr := p.buildTransport(p.baseTLS(), 1, 1)
	var mu sync.Mutex
	pending := net.Conn(conn)
	tr.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if pending == nil {
			return nil, errors.New("websocket: upstream connection already used")
		}
		c := pending
		pending = nil
		return c, nil
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		tr.CloseIdleConnections()
		_ = conn.Close()
		return nil, err
	}
	resp.Body = &idleCloseBody{ReadCloser: resp.Body, after: func() {
		tr.CloseIdleConnections()
		_ = conn.Close()
	}}
	return resp, nil
}

func upstreamDialAddr(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "http":
			port = "80"
		default:
			port = "443"
		}
	}
	return net.JoinHostPort(host, port)
}

func http1WebSocketRequest(req *http.Request) (*http.Request, error) {
	header, err := http1WebSocketHeader(req.Header)
	if err != nil {
		return nil, err
	}
	u := url.URL{}
	if req.URL != nil {
		u = *req.URL
	}
	host := req.Host
	if host == "" {
		host = u.Host
	}
	return &http.Request{
		Method:     http.MethodGet,
		URL:        &u,
		Host:       host,
		Header:     header,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
	}, nil
}

func http1WebSocketHeader(src http.Header) (http.Header, error) {
	dst := make(http.Header)
	for name, values := range src {
		if strings.HasPrefix(name, ":") {
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
	removeHopHeaders(dst)
	dst.Del("Content-Length")
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	dst.Set("Upgrade", "websocket")
	dst.Set("Connection", "Upgrade")
	dst.Set("Sec-WebSocket-Version", "13")
	dst.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(key[:]))
	return dst, nil
}

// websocketGUID is the RFC 6455 magic value mixed into Sec-WebSocket-Accept.
const websocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// setBrowserWebSocketAccept replaces any upstream Sec-WebSocket-Accept with
// the RFC 6455 accept for browserKey. An empty key omits the header.
func setBrowserWebSocketAccept(header http.Header, browserKey string) {
	header.Del("Sec-WebSocket-Accept")
	if browserKey == "" {
		return
	}
	sum := sha1.Sum([]byte(browserKey + websocketGUID))
	header.Set("Sec-WebSocket-Accept", base64.StdEncoding.EncodeToString(sum[:]))
}

func stripHopAndPseudo(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		out = make(http.Header)
	}
	removeHopHeaders(out)
	for name := range out {
		if strings.HasPrefix(name, ":") {
			out.Del(name)
		}
	}
	return out
}

func closeWrite(w io.WriteCloser, err error) {
	if err != nil {
		if c, ok := w.(interface{ CloseWithError(error) error }); ok {
			_ = c.CloseWithError(err)
			return
		}
	}
	_ = w.Close()
}

type nopCloserWriter struct{ io.Writer }

func (nopCloserWriter) Close() error { return nil }

type readerCloser struct {
	io.Reader
	close func() error
}

func (r readerCloser) Close() error {
	if r.close == nil {
		return nil
	}
	return r.close()
}

type idleCloseBody struct {
	io.ReadCloser
	once  sync.Once
	after func()
	err   error
}

func (b *idleCloseBody) Close() error {
	b.once.Do(func() {
		b.err = b.ReadCloser.Close()
		if b.after != nil {
			b.after()
		}
	})
	return b.err
}

func copyResponseHeaders(w http.ResponseWriter, header http.Header) {
	for name, values := range header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
}

// wsFlushWriter pushes each chunk out of the HTTP/2 buffer so the peer can
// read it before this handler returns.
type wsFlushWriter struct {
	http.ResponseWriter
}

func (w wsFlushWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
	return n, err
}

func copyAndFlush(w http.ResponseWriter, r io.Reader) error {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
