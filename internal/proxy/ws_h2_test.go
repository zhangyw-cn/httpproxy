package proxy

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/zhangyw-cn/httpproxy/internal/capture"
	"github.com/zhangyw-cn/httpproxy/internal/cert"
	"github.com/zhangyw-cn/httpproxy/internal/flow"
	"github.com/zhangyw-cn/httpproxy/internal/store"
)

// secWebSocketAccept is the RFC 6455 handshake value for key.
func secWebSocketAccept(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// h2StoreSink is a memSink that also mirrors flows into a store so AppendWS
// can find them. OnCreated adds; OnUpdated updates.
type h2StoreSink struct {
	memSink
	st *store.Store
}

func (s *h2StoreSink) OnCreated(f flow.Flow) {
	s.memSink.OnCreated(f)
	if s.st != nil {
		s.st.Add(f)
	}
}

func (s *h2StoreSink) OnUpdated(f flow.Flow) {
	s.memSink.OnUpdated(f)
	if s.st != nil {
		s.st.Update(f)
	}
}

// countingWS counts AppendWS calls and forwards them to the store.
type countingWS struct {
	st *store.Store
	n  atomic.Int64
}

func (c *countingWS) AppendWS(id string, msg flow.WSMessage) (int64, bool) {
	c.n.Add(1)
	return c.st.AppendWS(id, msg)
}

// startH2Proxy matches startProxy, but accepts any sink. startProxy is typed
// to *memSink, and these tests need OnCreated to insert the flow into the store.
func startH2Proxy(t *testing.T, sink FlowSink, manager *cert.Manager) *Proxy {
	t.Helper()
	p := New("127.0.0.1:0", sink, 1024, manager)
	p.UpstreamTLS = &tls.Config{InsecureSkipVerify: true}
	errCh := make(chan error, 1)
	go func() { errCh <- p.ListenAndServe() }()
	t.Cleanup(func() {
		_ = p.Close()
		if err := <-errCh; err != nil {
			t.Errorf("ListenAndServe: %v", err)
		}
	})
	waitAddr(t, p)
	return p
}

func setDecryptAll(t *testing.T, p *Proxy) {
	t.Helper()
	policy, err := capture.Compile(true, "all", "decrypt", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.SetPolicy(policy)
}

func waitH2Flow(t *testing.T, sink *h2StoreSink, match func(flow.Flow) bool) flow.Flow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sink.mu.Lock()
		updates := append([]flow.Flow(nil), sink.updated...)
		sink.mu.Unlock()
		for i := len(updates) - 1; i >= 0; i-- {
			if match(updates[i]) {
				return updates[i]
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for flow update")
	return flow.Flow{}
}

type byteLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *byteLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *byteLog) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func echoWebSocket(t *testing.T, log *byteLog) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get(":protocol") != "websocket" {
			http.Error(w, "not websocket", http.StatusBadRequest)
			return
		}
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			t.Errorf("EnableFullDuplex: %v", err)
			return
		}
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				if log != nil {
					_, _ = log.Write(buf[:n])
				}
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if err != nil {
				return
			}
		}
	})
}

func dialH2(t *testing.T, p *Proxy, pool *tls.Config, target string) *http2.ClientConn {
	t.Helper()
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	tlsConn, err := dialMITM(t, p.Addr(), target, &tls.Config{
		RootCAs:    pool.RootCAs,
		ServerName: host,
		NextProtos: []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := tlsConn.ConnectionState().NegotiatedProtocol; got != "h2" {
		t.Fatalf("ALPN = %q, want h2", got)
	}
	cc, err := (&http2.Transport{}).NewClientConn(tlsConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	return cc
}

func TestHTTP2WebSocketEcho(t *testing.T) {
	var upstreamBytes byteLog
	upstream := newH2TLSServer(t, echoWebSocket(t, &upstreamBytes))
	defer upstream.Close()

	manager, roots := newCA(t)
	st := store.New(10)
	sink := &h2StoreSink{st: st}
	p := startH2Proxy(t, sink, manager)
	p.SetWSRecorder(st)
	setDecryptAll(t, p)

	target := upstream.Listener.Addr().String()
	cc := dialH2(t, p, &tls.Config{RootCAs: roots}, target)

	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequest(http.MethodConnect, "https://"+target+"/", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(":protocol", "websocket")

	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	open := waitH2Flow(t, sink, func(f flow.Flow) bool {
		return f.WebSocket && f.StatusCode == http.StatusOK && f.FinishedAt.IsZero()
	})
	if open.HTTPVersion != "2" || open.Method != http.MethodConnect {
		t.Fatalf("open flow version=%s method=%s", open.HTTPVersion, open.Method)
	}

	frame := maskedTextFrame("yo")
	if _, err := pw.Write(frame); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(frame))
	if _, err := io.ReadFull(resp.Body, echo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, frame) {
		t.Fatalf("echo = %x, want %x", echo, frame)
	}
	if got := upstreamBytes.Bytes(); !bytes.Equal(got, frame) {
		t.Fatalf("upstream received %x, want %x", got, frame)
	}

	sink.mu.Lock()
	for _, u := range sink.updated {
		if !u.FinishedAt.IsZero() {
			sink.mu.Unlock()
			t.Fatalf("FinishedAt set before body close: %v", u.FinishedAt)
		}
	}
	sink.mu.Unlock()

	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	finished := waitH2Flow(t, sink, func(f flow.Flow) bool {
		return f.ID == open.ID && !f.FinishedAt.IsZero()
	})
	if !finished.WebSocket || finished.StatusCode != http.StatusOK || finished.HTTPVersion != "2" || finished.Method != http.MethodConnect {
		t.Fatalf("finished flow websocket=%t status=%d version=%s method=%s", finished.WebSocket, finished.StatusCode, finished.HTTPVersion, finished.Method)
	}
	if len(finished.ReqBody) != 0 || finished.ReqSize != 0 || finished.ReqTruncated {
		t.Fatalf("request capture len=%d size=%d truncated=%t", len(finished.ReqBody), finished.ReqSize, finished.ReqTruncated)
	}

	msgs, _, found := st.WSMessages(open.ID, 0, false)
	if !found || len(msgs) != 1 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
	msg := msgs[0]
	if msg.Direction != flow.WSClient || msg.Opcode != flow.WSText || string(msg.Payload) != "yo" {
		t.Fatalf("message dir=%s opcode=%s payload=%q", msg.Direction, msg.Opcode, msg.Payload)
	}
}

func TestHTTP2GetIsNotWebSocket(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	manager, roots := newCA(t)
	st := store.New(10)
	counter := &countingWS{st: st}
	sink := &h2StoreSink{st: st}
	p := startH2Proxy(t, sink, manager)
	p.SetWSRecorder(counter)
	setDecryptAll(t, p)

	proxyURL, err := url.Parse("http://" + p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		ForceAttemptHTTP2: true,
	}
	if err := http2.ConfigureTransport(transport); err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	resp, err := client.Get(upstream.URL + "/plain")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "ok" || resp.ProtoMajor != 2 {
		t.Fatalf("response = %d %q proto %s", resp.StatusCode, body, resp.Proto)
	}

	f := waitH2Flow(t, sink, func(f flow.Flow) bool {
		return f.StatusCode == http.StatusOK && !f.FinishedAt.IsZero()
	})
	if f.WebSocket || f.HTTPVersion != "2" || f.Method != http.MethodGet {
		t.Fatalf("flow websocket=%t version=%s method=%s", f.WebSocket, f.HTTPVersion, f.Method)
	}
	if n := counter.n.Load(); n != 0 {
		t.Fatalf("AppendWS count = %d, want 0", n)
	}
	msgs, _, found := st.WSMessages(f.ID, 0, false)
	if !found || len(msgs) != 0 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
}

func TestHTTP2WebSocketUpstreamReject(t *testing.T) {
	upstream := newH2TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get(":protocol") != "websocket" {
			http.Error(w, "not websocket", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	manager, roots := newCA(t)
	st := store.New(10)
	counter := &countingWS{st: st}
	sink := &h2StoreSink{st: st}
	p := startH2Proxy(t, sink, manager)
	p.SetWSRecorder(counter)
	setDecryptAll(t, p)

	target := upstream.Listener.Addr().String()
	cc := dialH2(t, p, &tls.Config{RootCAs: roots}, target)

	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequest(http.MethodConnect, "https://"+target+"/", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(":protocol", "websocket")

	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}

	f := waitH2Flow(t, sink, func(f flow.Flow) bool {
		return f.StatusCode == http.StatusNotFound && !f.FinishedAt.IsZero()
	})
	if f.WebSocket {
		t.Fatal("404 flow marked websocket")
	}
	if n := counter.n.Load(); n != 0 {
		t.Fatalf("AppendWS count = %d, want 0", n)
	}
	msgs, _, found := st.WSMessages(f.ID, 0, false)
	if !found || len(msgs) != 0 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
}

func alpnProto(t *testing.T, addr string, protos []string) string {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         protos,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.ConnectionState().NegotiatedProtocol
}

func TestHTTP2WebSocketWithoutExtendedConnect(t *testing.T) {
	var upstreamBytes byteLog
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 || r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			t.Errorf("upstream got %s %s proto %s upgrade %q", r.Method, r.URL.RequestURI(), r.Proto, r.Header.Get("Upgrade"))
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot hijack")
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		defer conn.Close()
		if _, err := bufrw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"); err != nil {
			return
		}
		if err := bufrw.Flush(); err != nil {
			return
		}
		buf := make([]byte, 32<<10)
		for {
			n, err := bufrw.Read(buf)
			if n > 0 {
				_, _ = upstreamBytes.Write(buf[:n])
				if _, werr := bufrw.Write(buf[:n]); werr != nil {
					return
				}
				if ferr := bufrw.Flush(); ferr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}))
	upstream.EnableHTTP2 = true
	upstream.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	upstream.StartTLS()
	defer upstream.Close()

	target := upstream.Listener.Addr().String()
	if got := alpnProto(t, target, []string{"h2", "http/1.1"}); got != "h2" {
		t.Fatalf("ALPN with h2 offered = %q, want h2", got)
	}
	if got := alpnProto(t, target, []string{"http/1.1"}); got != "http/1.1" {
		t.Fatalf("ALPN with only http/1.1 = %q, want http/1.1", got)
	}

	manager, roots := newCA(t)
	st := store.New(10)
	sink := &h2StoreSink{st: st}
	p := startH2Proxy(t, sink, manager)
	p.SetWSRecorder(st)
	setDecryptAll(t, p)

	cc := dialH2(t, p, &tls.Config{RootCAs: roots}, target)
	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequest(http.MethodConnect, "https://"+target+"/", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(":protocol", "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")

	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	frame := maskedTextFrame("yo")
	if _, err := pw.Write(frame); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(frame))
	if _, err := io.ReadFull(resp.Body, echo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, frame) {
		t.Fatalf("echo = %x, want %x", echo, frame)
	}
	if got := upstreamBytes.Bytes(); !bytes.Equal(got, frame) {
		t.Fatalf("upstream received %x, want %x", got, frame)
	}

	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	finished := waitH2Flow(t, sink, func(f flow.Flow) bool {
		return f.WebSocket && f.StatusCode == http.StatusOK && !f.FinishedAt.IsZero()
	})
	msgs, _, found := st.WSMessages(finished.ID, 0, false)
	if !found || len(msgs) != 1 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
	msg := msgs[0]
	if msg.Direction != flow.WSClient || msg.Opcode != flow.WSText || string(msg.Payload) != "yo" {
		t.Fatalf("message dir=%s opcode=%s payload=%q", msg.Direction, msg.Opcode, msg.Payload)
	}
}

func TestHTTP2WebSocketFallsBackToUpgrade(t *testing.T) {
	var method atomic.Value
	var upstreamKey atomic.Value
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method.Store(r.Method)
		upstreamKey.Store(r.Header.Get("Sec-WebSocket-Key"))
		if r.ProtoMajor != 1 {
			t.Errorf("upstream protocol = %s, want HTTP/1.x", r.Proto)
			http.Error(w, "http2", http.StatusHTTPVersionNotSupported)
			return
		}
		if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Key") == "" {
			http.Error(w, "bad upgrade", http.StatusBadRequest)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot hijack")
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		defer conn.Close()
		// Accept is for some other key. The browser 200 must not copy it.
		if _, err := bufrw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: AAAAAAAAAAAAAAAAAAAAAAAAAAA=\r\n\r\n"); err != nil {
			return
		}
		if err := bufrw.Flush(); err != nil {
			return
		}
		buf := make([]byte, 32<<10)
		for {
			n, err := bufrw.Read(buf)
			if n > 0 {
				if _, werr := bufrw.Write(buf[:n]); werr != nil {
					return
				}
				if ferr := bufrw.Flush(); ferr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}))
	upstream.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	upstream.TLS = &tls.Config{NextProtos: []string{"http/1.1"}}
	upstream.StartTLS()
	defer upstream.Close()

	manager, roots := newCA(t)
	st := store.New(10)
	sink := &h2StoreSink{st: st}
	p := startH2Proxy(t, sink, manager)
	p.SetWSRecorder(st)
	setDecryptAll(t, p)

	target := upstream.Listener.Addr().String()
	cc := dialH2(t, p, &tls.Config{RootCAs: roots}, target)

	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequest(http.MethodConnect, "https://"+target+"/", pr)
	if err != nil {
		t.Fatal(err)
	}
	const browserKey = "dGhlIHNhbXBsZSBub25jZQ=="
	req.Header.Set(":protocol", "websocket")
	req.Header.Set("Sec-WebSocket-Key", browserKey)

	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got, _ := method.Load().(string); got != http.MethodGet {
		t.Fatalf("upstream method = %q, want GET", got)
	}
	// RFC 6455 section 1.3 vector for this key. It must not be the upstream key's accept.
	const browserAccept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	if secWebSocketAccept(browserKey) != browserAccept {
		t.Fatalf("accept oracle = %q, want %q", secWebSocketAccept(browserKey), browserAccept)
	}
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != browserAccept {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, browserAccept)
	}
	upKey, _ := upstreamKey.Load().(string)
	if upKey == "" || upKey == browserKey {
		t.Fatalf("upstream Sec-WebSocket-Key = %q, want a generated key", upKey)
	}
	if secWebSocketAccept(upKey) == browserAccept {
		t.Fatal("browser accept matches the upstream key")
	}

	frame := maskedTextFrame("yo")
	if _, err := pw.Write(frame); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(frame))
	if _, err := io.ReadFull(resp.Body, echo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, frame) {
		t.Fatalf("echo = %x, want %x", echo, frame)
	}

	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	finished := waitH2Flow(t, sink, func(f flow.Flow) bool {
		return f.WebSocket && f.StatusCode == http.StatusOK && !f.FinishedAt.IsZero()
	})
	msgs, _, found := st.WSMessages(finished.ID, 0, false)
	if !found || len(msgs) != 1 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
	msg := msgs[0]
	if msg.Direction != flow.WSClient || msg.Opcode != flow.WSText || string(msg.Payload) != "yo" {
		t.Fatalf("message dir=%s opcode=%s payload=%q", msg.Direction, msg.Opcode, msg.Payload)
	}
}

func TestHTTP2WebSocketFallbackMissingKey(t *testing.T) {
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("upstream saw %s without a browser key", r.Method)
	}))
	upstream.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	upstream.TLS = &tls.Config{NextProtos: []string{"http/1.1"}}
	upstream.StartTLS()
	defer upstream.Close()

	manager, roots := newCA(t)
	st := store.New(10)
	sink := &h2StoreSink{st: st}
	p := startH2Proxy(t, sink, manager)
	p.SetWSRecorder(st)
	setDecryptAll(t, p)

	target := upstream.Listener.Addr().String()
	cc := dialH2(t, p, &tls.Config{RootCAs: roots}, target)
	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequest(http.MethodConnect, "https://"+target+"/", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(":protocol", "websocket")

	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != "" {
		t.Fatalf("Accept = %q", resp.Header.Get("Sec-WebSocket-Accept"))
	}
	finished := waitH2Flow(t, sink, func(f flow.Flow) bool { return !f.FinishedAt.IsZero() })
	if finished.WebSocket || finished.StatusCode != http.StatusBadRequest {
		t.Fatalf("flow websocket=%v status=%d", finished.WebSocket, finished.StatusCode)
	}
	msgs, _, found := st.WSMessages(finished.ID, 0, false)
	if !found || len(msgs) != 0 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
}

func TestHTTP2WebSocketFallbackCancel(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
	}))
	upstream.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	upstream.TLS = &tls.Config{NextProtos: []string{"http/1.1"}}
	upstream.StartTLS()
	defer upstream.Close()
	defer close(release)

	manager, roots := newCA(t)
	p := startH2Proxy(t, &memSink{}, manager)
	setDecryptAll(t, p)

	target := upstream.Listener.Addr().String()
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	tlsConn, err := dialMITM(t, p.Addr(), target, &tls.Config{
		RootCAs:    roots,
		ServerName: host,
		NextProtos: []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// dialMITM arms a short deadline. This upstream never answers, so drop it
	// and let the cancel assertion be the bound.
	if err := tlsConn.NetConn().SetDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	cc, err := (&http2.Transport{}).NewClientConn(tlsConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+target+"/", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(":protocol", "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")

	type roundResult struct {
		resp *http.Response
		err  error
	}
	resultCh := make(chan roundResult, 1)
	go func() {
		resp, rtErr := cc.RoundTrip(req)
		resultCh <- roundResult{resp, rtErr}
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream accepted TLS but the HTTP/1.1 request never arrived")
	}
	cancel()

	select {
	case res := <-resultCh:
		if res.resp != nil {
			_ = res.resp.Body.Close()
		}
		if res.err == nil && (res.resp == nil || res.resp.StatusCode == http.StatusOK) {
			status := 0
			if res.resp != nil {
				status = res.resp.StatusCode
			}
			t.Fatalf("RoundTrip status=%d err=%v, want it to finish without a 200", status, res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RoundTrip hung after the client context was cancelled")
	}

	// The handler holds handlerWG across the blocked upstream read. Close must
	// return once that read is unblocked, or the test cleanup hangs.
	closeDone := make(chan struct{})
	go func() {
		_ = p.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("proxy Close hung after the client context was cancelled")
	}
}
