package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/zhangyw-cn/httpproxy/internal/api"
	"github.com/zhangyw-cn/httpproxy/internal/cert"
	"github.com/zhangyw-cn/httpproxy/internal/config"
	"github.com/zhangyw-cn/httpproxy/internal/flow"
	"github.com/zhangyw-cn/httpproxy/internal/proxy"
	"github.com/zhangyw-cn/httpproxy/internal/store"
)

func TestGetWSMessagesAndBroadcast(t *testing.T) {
	st := store.New(10)
	st.Add(flow.Flow{ID: "a", WebSocket: true})
	st.Add(flow.Flow{ID: "b"})
	ca, err := cert.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(st, ca, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/flows", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitForClient(t, srv)

	seq, ok := srv.AppendWS("a", flow.WSMessage{Direction: flow.WSClient, Opcode: flow.WSText, Payload: []byte("hi"), Time: time.Unix(0, 0).UTC()})
	if !ok || seq != 1 {
		t.Fatalf("%d %v", seq, ok)
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "payload") {
		t.Fatalf("event carried a payload: %s", raw)
	}
	var ev struct {
		Type   string `json:"type"`
		FlowID string `json:"flow_id"`
		Seq    int64  `json:"seq"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "ws.message" || ev.FlowID != "a" || ev.Seq != 1 {
		t.Fatalf("%+v", ev)
	}

	var page struct {
		Reset    bool `json:"reset"`
		Messages []struct {
			Seq     int64  `json:"seq"`
			Payload string `json:"payload"`
		} `json:"messages"`
	}
	res := request(t, http.MethodGet, ts.URL+"/api/flows/a/messages")
	decodeJSON(t, res, &page)
	if !page.Reset || len(page.Messages) != 1 || page.Messages[0].Seq != 1 || page.Messages[0].Payload != "aGk=" {
		t.Fatalf("%+v", page)
	}
	res = request(t, http.MethodGet, ts.URL+"/api/flows/a/messages?after=1")
	decodeJSON(t, res, &page)
	if page.Reset || len(page.Messages) != 0 {
		t.Fatalf("after: %+v", page)
	}
	res = request(t, http.MethodGet, ts.URL+"/api/flows/b/messages")
	decodeJSON(t, res, &page)
	if page.Reset || len(page.Messages) != 0 {
		t.Fatalf("plain flow: %+v", page)
	}
	res = request(t, http.MethodGet, ts.URL+"/api/flows/missing/messages")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", res.StatusCode)
	}
	res.Body.Close()
	res = request(t, http.MethodGet, ts.URL+"/api/flows/a/messages?after=nope")
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest || strings.TrimSpace(string(body)) != "after 必须是整数" {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}

func TestWSResetOnSmallerCap(t *testing.T) {
	dir, file, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := config.NewSession(dir, file, config.Overrides{}, file.Proxy, file.UI, file.MaxFlows, file.MaxBody)
	_, runtime := session.Snapshot()
	st := store.New(runtime.MaxFlows)
	ca, err := cert.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	px := proxy.New("127.0.0.1:0", nil, runtime.MaxBody, ca)
	srv := api.New(st, ca, session, px)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	st.Add(flow.Flow{ID: "a", WebSocket: true})
	st.Add(flow.Flow{ID: "b", WebSocket: true})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/flows", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitForClient(t, srv)

	for i := 0; i < 3; i++ {
		seq, ok := srv.AppendWS("a", flow.WSMessage{Direction: flow.WSClient, Opcode: flow.WSText, Payload: []byte("x")})
		if !ok || seq != int64(i+1) {
			t.Fatalf("%d %v", seq, ok)
		}
	}
	if _, ok := srv.AppendWS("b", flow.WSMessage{Opcode: flow.WSText, Payload: []byte("y")}); !ok {
		t.Fatal("append b")
	}
	for i := 0; i < 4; i++ {
		var msgEv struct {
			Type   string `json:"type"`
			FlowID string `json:"flow_id"`
		}
		if err := wsjsonRead(ctx, conn, &msgEv); err != nil {
			t.Fatal(err)
		}
		if msgEv.Type != "ws.message" {
			t.Fatalf("event type = %q", msgEv.Type)
		}
	}

	res := putBody(t, ts.URL+"/api/config", `{"proxy":"127.0.0.1:9090","ui":"127.0.0.1:9091","max_flows":1000,"max_body":8,"theme":"light","capture":true,"capture_empty":"all","capture_https":"decrypt","capture_hosts":[],"hosts_profile":"","mock_profile":"","capture_ws_ping":false,"max_ws_messages":1}`)
	var snap struct {
		File    config.Values `json:"file"`
		Runtime config.Values `json:"runtime"`
	}
	decodeJSON(t, res, &snap)

	var event struct {
		Type   string `json:"type"`
		FlowID string `json:"flow_id"`
	}
	if err := wsjsonRead(ctx, conn, &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != "ws.reset" || event.FlowID != "a" {
		t.Fatalf("%+v", event)
	}

	short, cancelShort := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelShort()
	if _, _, err := conn.Read(short); err == nil {
		t.Fatal("ws.reset was broadcast for a ring that kept every message")
	}

	var page struct {
		Reset    bool `json:"reset"`
		Messages []struct {
			Seq int64 `json:"seq"`
		} `json:"messages"`
	}
	res = request(t, http.MethodGet, ts.URL+"/api/flows/a/messages")
	decodeJSON(t, res, &page)
	if !page.Reset || len(page.Messages) != 1 || page.Messages[0].Seq != 3 {
		t.Fatalf("%+v", page)
	}
}
