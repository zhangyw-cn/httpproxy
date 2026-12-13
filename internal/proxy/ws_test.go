package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhangyw-cn/httpproxy/internal/capture"
	"github.com/zhangyw-cn/httpproxy/internal/flow"
	"github.com/zhangyw-cn/httpproxy/internal/store"
)

// wsFlowSink records sink events and mirrors them into a store so AppendWS
// can find the flow. OnCreated adds; OnUpdated updates.
type wsFlowSink struct {
	mu      sync.Mutex
	created []flow.Flow
	updated []flow.Flow
	st      *store.Store
}

func (s *wsFlowSink) OnCreated(f flow.Flow) {
	s.mu.Lock()
	s.created = append(s.created, f)
	s.mu.Unlock()
	if s.st != nil {
		s.st.Add(f)
	}
}

func (s *wsFlowSink) OnUpdated(f flow.Flow) {
	s.mu.Lock()
	s.updated = append(s.updated, f)
	s.mu.Unlock()
	if s.st != nil {
		s.st.Update(f)
	}
}

func (s *wsFlowSink) counts() (created, updated int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.created), len(s.updated)
}

func (s *wsFlowSink) updates() []flow.Flow {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]flow.Flow, len(s.updated))
	copy(out, s.updated)
	return out
}

// countingRecorder counts AppendWS calls and forwards them to the store.
type countingRecorder struct {
	st *store.Store
	n  atomic.Int64
}

func (r *countingRecorder) AppendWS(id string, msg flow.WSMessage) (int64, bool) {
	r.n.Add(1)
	return r.st.AppendWS(id, msg)
}

func TestWebSocketRecordsClientText(t *testing.T) {
	up := startUpgradeEcho(t)
	st := store.New(10)
	sink := &wsFlowSink{st: st}
	rec := &countingRecorder{st: st}
	p := startWSProxy(t, sink, 1024)
	p.SetWSRecorder(rec)

	conn := dialProxy(t, p.Addr())
	if _, err := io.WriteString(conn, websocketUpgradeRequest(up.addr)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	status, err := readStatusLine(br)
	if err != nil {
		t.Fatal(err)
	}
	if status != 101 {
		t.Fatalf("status = %d, want 101", status)
	}

	open := waitUpdate(t, sink, func(updates []flow.Flow) (flow.Flow, bool) {
		if len(updates) == 0 {
			return flow.Flow{}, false
		}
		return updates[0], true
	})
	if !open.WebSocket || open.StatusCode != 101 || !open.FinishedAt.IsZero() {
		t.Fatalf("open update websocket=%t status=%d finished=%v", open.WebSocket, open.StatusCode, open.FinishedAt)
	}

	frame := maskedTextFrame("hi")
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(frame))
	if _, err := io.ReadFull(br, echo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, frame) {
		t.Fatalf("echo = %x, want %x", echo, frame)
	}
	if got := up.received(); !bytes.Equal(got, frame) {
		t.Fatalf("upstream received %x, want %x", got, frame)
	}
	_ = conn.Close()

	finished := waitUpdate(t, sink, func(updates []flow.Flow) (flow.Flow, bool) {
		if len(updates) == 0 || updates[len(updates)-1].FinishedAt.IsZero() {
			return flow.Flow{}, false
		}
		return updates[len(updates)-1], true
	})
	if finished.DurationMs < 0 {
		t.Fatalf("DurationMs = %d", finished.DurationMs)
	}
	msgs, _, found := st.WSMessages(open.ID, 0, false)
	if !found || len(msgs) != 1 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
	msg := msgs[0]
	if msg.Direction != flow.WSClient || msg.Opcode != flow.WSText || string(msg.Payload) != "hi" || msg.Seq != 1 {
		t.Fatalf("message dir=%s opcode=%s payload=%q seq=%d", msg.Direction, msg.Opcode, msg.Payload, msg.Seq)
	}
}

func TestWebSocketFrameBufferedWithHandshake(t *testing.T) {
	up := startUpgradeEcho(t)
	st := store.New(10)
	sink := &wsFlowSink{st: st}
	p := startWSProxy(t, sink, 1024)
	p.SetWSRecorder(st)

	conn := dialProxy(t, p.Addr())
	frame := maskedTextFrame("hi")
	req := append([]byte(websocketUpgradeRequest(up.addr)), frame...)
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	status, err := readStatusLine(br)
	if err != nil {
		t.Fatal(err)
	}
	if status != 101 {
		t.Fatalf("status = %d, want 101", status)
	}
	echo := make([]byte, len(frame))
	if _, err := io.ReadFull(br, echo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, frame) {
		t.Fatalf("echo = %x, want %x", echo, frame)
	}
	if got := up.received(); !bytes.Equal(got, frame) {
		t.Fatalf("upstream received %x, want %x", got, frame)
	}
	_ = conn.Close()

	finished := waitUpdate(t, sink, func(updates []flow.Flow) (flow.Flow, bool) {
		if len(updates) == 0 || updates[len(updates)-1].FinishedAt.IsZero() {
			return flow.Flow{}, false
		}
		return updates[len(updates)-1], true
	})
	msgs, _, found := st.WSMessages(finished.ID, 0, false)
	if !found || len(msgs) != 1 {
		t.Fatalf("messages found=%t len=%d", found, len(msgs))
	}
	msg := msgs[0]
	if msg.Direction != flow.WSClient || msg.Opcode != flow.WSText || string(msg.Payload) != "hi" || msg.Seq != 1 {
		t.Fatalf("message dir=%s opcode=%s payload=%q seq=%d", msg.Direction, msg.Opcode, msg.Payload, msg.Seq)
	}
}

func TestWebSocketNotRecordedStillForwards(t *testing.T) {
	up := startUpgradeEcho(t)
	st := store.New(10)
	sink := &wsFlowSink{st: st}
	rec := &countingRecorder{st: st}
	p := startWSProxy(t, sink, 1024)
	p.SetWSRecorder(rec)
	policy, err := capture.Compile(false, "all", "decrypt", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.SetPolicy(policy)

	conn := dialProxy(t, p.Addr())
	if _, err := io.WriteString(conn, websocketUpgradeRequest(up.addr)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	status, err := readStatusLine(br)
	if err != nil {
		t.Fatal(err)
	}
	if status != 101 {
		t.Fatalf("status = %d, want 101", status)
	}
	frame := maskedTextFrame("hi")
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(frame))
	if _, err := io.ReadFull(br, echo); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, frame) {
		t.Fatalf("echo = %x, want %x", echo, frame)
	}
	_ = conn.Close()
	up.wait(t)

	if created, _ := sink.counts(); created != 0 {
		t.Fatalf("OnCreated count = %d, want 0", created)
	}
	if n := rec.n.Load(); n != 0 {
		t.Fatalf("AppendWS count = %d, want 0", n)
	}
}

// startWSProxy starts a proxy the same way as startProxy. startProxy is typed
// to *memSink, and this test needs a sink that writes the store.
func startWSProxy(t *testing.T, sink FlowSink, maxBody int64) *Proxy {
	t.Helper()
	p := New("127.0.0.1:0", sink, maxBody, nil)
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

type upgradeEcho struct {
	addr string
	mu   sync.Mutex
	buf  []byte
	done chan struct{}
}

func startUpgradeEcho(t *testing.T) *upgradeEcho {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	up := &upgradeEcho{addr: ln.Addr().String(), done: make(chan struct{})}
	go func() {
		defer close(up.done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"); err != nil {
			return
		}
		tmp := make([]byte, 4096)
		for {
			n, err := br.Read(tmp)
			if n > 0 {
				up.mu.Lock()
				up.buf = append(up.buf, tmp[:n]...)
				up.mu.Unlock()
				if _, werr := conn.Write(tmp[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return up
}

func (u *upgradeEcho) received() []byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]byte, len(u.buf))
	copy(out, u.buf)
	return out
}

func (u *upgradeEcho) wait(t *testing.T) {
	t.Helper()
	select {
	case <-u.done:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream did not finish")
	}
}

func dialProxy(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	return conn
}

func websocketUpgradeRequest(addr string) string {
	return fmt.Sprintf("GET http://%s/chat HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", addr, addr)
}

func readStatusLine(r *bufio.Reader) (int, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return 0, err
	}
	var status int
	if _, err := fmt.Sscanf(line, "HTTP/1.%d %d", new(int), &status); err != nil {
		return 0, fmt.Errorf("status line %q: %w", line, err)
	}
	for {
		line, err = r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		if line == "\r\n" {
			return status, nil
		}
	}
}

func maskedTextFrame(payload string) []byte {
	raw := []byte(payload)
	key := [4]byte{1, 2, 3, 4}
	masked := make([]byte, len(raw))
	for i, b := range raw {
		masked[i] = b ^ key[i%4]
	}
	frame := []byte{0x81, 0x80 | byte(len(raw)), key[0], key[1], key[2], key[3]}
	return append(frame, masked...)
}

func waitUpdate(t *testing.T, sink *wsFlowSink, match func([]flow.Flow) (flow.Flow, bool)) flow.Flow {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f, ok := match(sink.updates()); ok {
			return f
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for flow update")
	return flow.Flow{}
}
