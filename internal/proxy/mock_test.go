package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/zhangyw-cn/httpproxy/internal/capture"
	"github.com/zhangyw-cn/httpproxy/internal/mock"
)

func mustProgram(t *testing.T, src string) *mock.Program {
	t.Helper()
	prog, err := mock.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return prog
}

func TestMockReturnDoesNotDial(t *testing.T) {
	dialed := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed <- struct{}{}
		http.Error(w, "upstream", http.StatusTeapot)
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	sink := &memSink{}
	p := startProxy(t, sink, 1024, nil)
	p.SetMock(mustProgram(t, fmt.Sprintf("rule GET %s/hit { return { status 201; body \"ok\"; } }\n", host)))

	resp, err := proxyClient(t, p.Addr()).Get(upstream.URL + "/hit")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated || string(body) != "ok" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	select {
	case <-dialed:
		t.Fatal("upstream was dialed")
	default:
	}

	f := waitUpdatedFlow(t, sink)
	if f.MockRule != "GET "+host+"/hit" || f.MockUpstream != nil {
		t.Fatalf("rule=%q upstream=%v", f.MockRule, f.MockUpstream)
	}
}

func TestMockForwardRewritesRequest(t *testing.T) {
	var gotHeader, gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("X-Debug")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("no"))
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	sink := &memSink{}
	p := startProxy(t, sink, 1024, nil)
	p.SetMock(mustProgram(t, fmt.Sprintf(`
rule POST %s/hit {
    request { header X-Debug 1; }
    forward;
    response {
        if ($status >= 500) {
            status 200;
            body { "error": "mock" };
        }
    }
}
`, host)))

	req, err := http.NewRequest(http.MethodPost, upstream.URL+"/hit", strings.NewReader("ping"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxyClient(t, p.Addr()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != `{"error":"mock"}` {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	if gotHeader != "1" || gotBody != "ping" {
		t.Fatalf("upstream header=%q body=%q", gotHeader, gotBody)
	}

	f := waitUpdatedFlow(t, sink)
	if f.MockUpstream == nil || f.MockUpstream.StatusCode != http.StatusInternalServerError || headerValue(f.MockUpstream.Headers, "X-Debug") != "1" {
		t.Fatalf("mock upstream = %+v", f.MockUpstream)
	}
}

func TestMockReplacedBodyDropsStaleValidators(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"old"`)
		w.Header().Set("Content-MD5", "oldmd5")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("upstream-gzip"))
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	p := startProxy(t, &memSink{}, 1024, nil)
	client := proxyClient(t, p.Addr())
	fetch := func() (*http.Response, []byte) {
		t.Helper()
		resp, err := client.Get(upstream.URL + "/hit")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, body
	}

	p.SetMock(mustProgram(t, fmt.Sprintf(`
rule GET %s/hit {
    forward;
    response {
        if ($status >= 500) {
            status 200;
            body { "error": "mock" };
        }
    }
}
`, host)))
	resp, body := fetch()
	if resp.StatusCode != http.StatusOK || string(body) != `{"error":"mock"}` {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	if enc, etag := resp.Header.Get("Content-Encoding"), resp.Header.Get("ETag"); enc != "" || etag != "" {
		t.Fatalf("Content-Encoding=%q ETag=%q", enc, etag)
	}
	if resp.Header.Get("Content-MD5") != "" {
		t.Fatalf("Content-MD5=%q", resp.Header.Get("Content-MD5"))
	}

	p.SetMock(mustProgram(t, fmt.Sprintf(`
rule GET %s/hit {
    forward;
    response {
        if ($status >= 500) {
            status 200;
            header Content-Encoding identity;
            body { "error": "mock" };
        }
    }
}
`, host)))
	resp, body = fetch()
	if resp.StatusCode != http.StatusOK || string(body) != `{"error":"mock"}` {
		t.Fatalf("identity response = %d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Encoding") != "identity" {
		t.Fatalf("Content-Encoding=%q", resp.Header.Get("Content-Encoding"))
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		t.Fatalf("ETag=%q", etag)
	}
}

func TestMockForwardAppliesPathWithSpace(t *testing.T) {
	var gotMethod, gotPath, gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("q")
		_, _ = io.WriteString(w, "up")
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	p := startProxy(t, &memSink{}, 1024, nil)
	p.SetMock(mustProgram(t, fmt.Sprintf(`
rule GET %s/hit {
    request { method POST; path "/search?q=$query.q"; }
    forward;
}
`, host)))

	target, err := url.Parse(upstream.URL + "/hit")
	if err != nil {
		t.Fatal(err)
	}
	query := target.Query()
	query.Set("q", "a b")
	target.RawQuery = query.Encode()
	req, err := http.NewRequest(http.MethodGet, target.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxyClient(t, p.Addr()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "up" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	if gotMethod != http.MethodPost || gotPath != "/search" || gotQuery != "a b" {
		t.Fatalf("upstream method=%q path=%q query=%q", gotMethod, gotPath, gotQuery)
	}
}

func TestMockForwardDoesNotDialBadPath(t *testing.T) {
	dialed := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	sink := &memSink{}
	p := startProxy(t, sink, 1024, nil)
	p.SetMock(mustProgram(t, fmt.Sprintf(`
rule GET %s/hit {
    request { method POST; path "/%%zz"; }
    forward;
}
`, host)))

	resp, err := proxyClient(t, p.Addr()).Get(upstream.URL + "/hit")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	const want = "mock rule failed: path is invalid"
	if resp.StatusCode != http.StatusBadGateway || string(body) != want+"\n" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	select {
	case <-dialed:
		t.Fatal("upstream was dialed")
	default:
	}
	f := waitUpdatedFlow(t, sink)
	if f.Error != want {
		t.Fatalf("error=%q", f.Error)
	}
}

func TestMockHTTPSDecryptsMatchingHost(t *testing.T) {
	manager, pool := newCA(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, manager)
	policy, err := capture.Compile(true, "none", "tunnel", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.SetPolicy(policy)
	p.SetMock(mustProgram(t, "rule GET example.com/ { return { status 200; body \"ok\"; } }\n"))
	// Keep a mistaken tunnel on localhost. :443 cannot be bound here
	// (ip_unprivileged_port_start=1024), so the byte splice uses the listener port.
	p.SetHosts("mock", mustHostsTable(t, "127.0.0.1 example.com other.example.com\n"))

	tlsConn, err := dialMITM(t, p.Addr(), "example.com:443", &tls.Config{
		RootCAs:    pool,
		ServerName: "example.com",
		NextProtos: []string{"http/1.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = tlsConn.Close()

	refused, refusedConn := dialConnect(t, p.Addr(), "other.example.com:443")
	refusedBody, _ := io.ReadAll(refused.Body)
	_ = refused.Body.Close()
	_ = refusedConn.Close()
	if refused.StatusCode != http.StatusBadGateway || string(refusedBody) != "Bad Gateway\n" {
		t.Fatalf("other.example.com:443 status %d body %q", refused.StatusCode, refusedBody)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	const marker = "ORIGINAL-CLIENT-BYTES"
	got := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, len(marker))
		_, _ = io.ReadFull(conn, buf)
		got <- append([]byte(nil), buf...)
	}()

	target := fmt.Sprintf("other.example.com:%d", ln.Addr().(*net.TCPAddr).Port)
	tun, tunConn := dialConnect(t, p.Addr(), target)
	if tun.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(tun.Body)
		_ = tun.Body.Close()
		_ = tunConn.Close()
		t.Fatalf("tunnel status %d body %q", tun.StatusCode, body)
	}
	_ = tun.Body.Close()
	if _, err := io.WriteString(tunConn, marker); err != nil {
		t.Fatal(err)
	}
	select {
	case buf := <-got:
		if string(buf) != marker {
			t.Fatalf("upstream received %q", buf)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("upstream did not receive client bytes")
	}
	_ = tunConn.Close()
}

// dialConnect sends CONNECT and returns the proxy response. For a 200, conn is
// the tunnel and must be used for any further bytes; the response body is empty.
func dialConnect(t *testing.T, proxyAddr, target string) (*http.Response, net.Conn) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp, conn
}

func TestWebSocketSkipsMock(t *testing.T) {
	up := startUpgradeEcho(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, nil)
	p.SetMock(mustProgram(t, fmt.Sprintf("rule GET %s/chat { return { status 200; body \"mocked\"; } }\n", up.addr)))

	conn := dialProxy(t, p.Addr())
	if _, err := io.WriteString(conn, websocketUpgradeRequest(up.addr)); err != nil {
		t.Fatal(err)
	}
	status, err := readStatusLine(bufio.NewReader(conn))
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
}

func TestMockBodyLimit(t *testing.T) {
	dialed := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	sink := &memSink{}
	p := startProxy(t, sink, 1024, nil)
	p.SetMock(mustProgram(t, fmt.Sprintf("rule POST %s/big { return { status 201; body \"ok\"; } }\n", host)))

	payload := bytes.Repeat([]byte("a"), mock.MaxBytes+1)
	req, err := http.NewRequest(http.MethodPost, upstream.URL+"/big", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxyClient(t, p.Addr()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	const want = "mock rule failed: body exceeds 1048576 bytes"
	if resp.StatusCode != http.StatusBadGateway || string(body) != want+"\n" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	select {
	case <-dialed:
		t.Fatal("upstream was dialed")
	default:
	}

	f := waitUpdatedFlow(t, sink)
	if f.Error != want || f.MockRule != "POST "+host+"/big" {
		t.Fatalf("error=%q rule=%q", f.Error, f.MockRule)
	}
	if len(f.ReqBody) == 0 || len(f.ReqBody) > 1024 || !bytes.HasPrefix(payload, f.ReqBody) {
		t.Fatalf("request body len=%d", len(f.ReqBody))
	}
}

func TestMockHTTP2ReturnForwardAndFailure(t *testing.T) {
	dialed := 0
	var gotPath string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed++
		gotPath = r.URL.RequestURI()
		_, _ = io.WriteString(w, "up")
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	manager, pool := newCA(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, manager)
	proxyURL, err := url.Parse("http://" + p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		TLSClientConfig:   &tls.Config{RootCAs: pool},
		ForceAttemptHTTP2: true,
	}
	if err := http2.ConfigureTransport(transport); err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	get := func() (int, string) {
		t.Helper()
		resp, err := client.Get(upstream.URL + "/hit")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.ProtoMajor != 2 {
			t.Fatalf("client proto = %s", resp.Proto)
		}
		return resp.StatusCode, string(body)
	}
	waitN := func(n int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, updated := sink.counts(); updated >= n {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("updated flows = %d, want %d", func() int { _, u := sink.counts(); return u }(), n)
	}

	p.SetMockProfile("本地", mustProgram(t, fmt.Sprintf("rule GET %s/hit { return { status 200; body \"mocked\"; } }\n", host)))
	status, body := get()
	if status != http.StatusOK || body != "mocked" || dialed != 0 {
		t.Fatalf("return status=%d body=%q dialed=%d", status, body, dialed)
	}
	waitN(1)
	f, ok := sink.last()
	if !ok || f.HTTPVersion != "2" || f.MockProfile != "本地" || f.MockRule != "GET "+host+"/hit" {
		t.Fatalf("return flow %+v", f)
	}

	p.SetMockProfile("本地", mustProgram(t, fmt.Sprintf("rule GET %s/hit { request { path /rewritten; } forward; }\n", host)))
	status, body = get()
	if status != http.StatusOK || body != "up" || dialed != 1 || gotPath != "/rewritten" {
		t.Fatalf("forward status=%d body=%q dialed=%d path=%q", status, body, dialed, gotPath)
	}
	waitN(2)
	f, _ = sink.last()
	if f.HTTPVersion != "2" || f.MockProfile != "本地" || f.MockUpstream == nil || f.MockUpstream.Path != "/rewritten" {
		t.Fatalf("forward flow %+v", f)
	}

	p.SetMockProfile("本地", mustProgram(t, fmt.Sprintf("rule GET %s/hit { request { path \"/%%zz\"; } forward; }\n", host)))
	status, body = get()
	const want = "mock rule failed: path is invalid\n"
	if status != http.StatusBadGateway || body != want || dialed != 1 {
		t.Fatalf("failure status=%d body=%q dialed=%d", status, body, dialed)
	}
	waitN(3)
	f, _ = sink.last()
	if f.HTTPVersion != "2" || f.Error != strings.TrimSuffix(want, "\n") || f.MockUpstream != nil {
		t.Fatalf("failure flow %+v", f)
	}
}

func TestMockAppliesWhileCaptureIsOff(t *testing.T) {
	dialed := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed <- struct{}{}
		_, _ = io.WriteString(w, "real")
	}))
	defer upstream.Close()
	host := upstream.Listener.Addr().String()

	sink := &memSink{}
	p := startProxy(t, sink, 1024, nil)
	policy, err := capture.Compile(false, "all", "decrypt", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.SetPolicy(policy)
	p.SetMock(mustProgram(t, fmt.Sprintf("rule GET %s/off { return { status 200; body \"mocked\"; } }\n", host)))

	resp, err := proxyClient(t, p.Addr()).Get(upstream.URL + "/off")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "mocked" {
		t.Fatalf("response = %d %q", resp.StatusCode, body)
	}
	select {
	case <-dialed:
		t.Fatal("upstream was dialed")
	default:
	}
	waitForRecords(t, p)
	if created, updated := sink.counts(); created != 0 || updated != 0 {
		t.Fatalf("sink created=%d updated=%d", created, updated)
	}
}
