package proxy

import (
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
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
		rec, limit = p.startFlow(req, &f)
	}
	if p.isLoopbackTarget(req.URL) {
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		if record {
			p.failUpstream(rec, errSelfProxy)
		}
		return
	}
	prepareOutgoing(req, false)
	resp, err := p.roundTrip(req, upstreamSNI)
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

	resp, err := p.roundTrip(upReq, upstreamSNI)
	if err != nil {
		_ = bodyWriter.CloseWithError(err)
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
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
		return
	}

	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil {
		_ = bodyWriter.CloseWithError(err)
		if record {
			p.failUpstream(rec, err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	copyResponseHeaders(w, resp.Header)
	w.WriteHeader(resp.StatusCode)
	if err := rc.Flush(); err != nil {
		_ = bodyWriter.CloseWithError(err)
		if rec != nil {
			rec.mu.Lock()
			rec.f.StatusCode = resp.StatusCode
			rec.f.RespHeaders = copyHeaders(resp.Header)
			if rec.f.Error == "" {
				rec.f.Error = err.Error()
			}
			rec.mu.Unlock()
			p.finishRecord(rec, resp.Header, nil)
		}
		return
	}
	if rec != nil {
		rec.mu.Lock()
		rec.f.WebSocket = true
		rec.f.StatusCode = resp.StatusCode
		rec.f.RespHeaders = copyHeaders(resp.Header)
		rec.mu.Unlock()
		p.publishOpen(rec)
		p.flushRecorder()
	}

	deflate := allowDeflate(resp.Header)
	var clientParser, serverParser *wsframe.Parser
	if rec != nil {
		clientParser = wsframe.New(wsframe.SideClient, deflate)
		serverParser = wsframe.New(wsframe.SideServer, deflate)
	}
	var quiet atomic.Bool
	dst := wsFlushWriter{ResponseWriter: w}
	done := make(chan struct{}, 2)
	go func() {
		body := req.Body
		if body == nil {
			body = http.NoBody
		}
		p.copyWS(bodyWriter, body, clientParser, rec, flow.WSClient, &quiet)
		_ = bodyWriter.Close()
		done <- struct{}{}
	}()
	go func() {
		p.copyWS(dst, resp.Body, serverParser, rec, flow.WSServer, &quiet)
		done <- struct{}{}
	}()
	<-done
	// The other direction is still copying. Closing here only unblocks it;
	// FinishedAt is set after that copy returns.
	quiet.Store(true)
	_ = bodyWriter.Close()
	_ = resp.Body.Close()
	if req.Body != nil {
		_ = req.Body.Close()
	}
	<-done
	if record {
		p.finishRecord(rec, resp.Header, nil)
	}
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
