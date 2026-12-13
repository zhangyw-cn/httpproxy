package proxy

import (
	"bytes"
	"crypto/tls"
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

func TestHTTP2WebSocketFallsBackToUpgrade(t *testing.T) {
	var method atomic.Value
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method.Store(r.Method)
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
	req.Header.Set(":protocol", "websocket")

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
