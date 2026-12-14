package flow_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhangyw-cn/httpproxy/internal/flow"
)

func TestSummaryOmitsBodies(t *testing.T) {
	f := flow.Flow{
		ID:         "abc",
		Method:     "GET",
		Host:       "example.com",
		Path:       "/x",
		ReqBody:    []byte("secret-req"),
		RespBody:   []byte("secret-resp"),
		StatusCode: 200,
	}
	s := f.Summary()
	if s.ID != "abc" || s.Method != "GET" || s.StatusCode != 200 {
		t.Fatalf("unexpected summary meta: %+v", s)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	if strings.Contains(string(b), "secret-req") || strings.Contains(string(b), "secret-resp") {
		t.Fatal("bodies leaked into summary JSON")
	}
}

func TestSummaryCopiesWebSocket(t *testing.T) {
	f := flow.Flow{ID: "a", WebSocket: true, StatusCode: 101}
	if !f.Summary().WebSocket {
		t.Fatal("summary dropped websocket")
	}
}

func TestSummaryCopiesMockRuleOnly(t *testing.T) {
	f := flow.Flow{
		ID: "1", MockRule: "GET api.example.com/a", MockProfile: "本地",
		MockUpstream: &flow.MockUpstream{Method: "GET", Path: "/a", Headers: []flow.Header{}, StatusCode: 200},
	}
	s := f.Summary()
	if s.MockRule != f.MockRule {
		t.Fatalf("%q", s.MockRule)
	}
	b, _ := json.Marshal(s)
	if bytes.Contains(b, []byte("mock_profile")) || bytes.Contains(b, []byte("mock_upstream")) {
		t.Fatalf("%s", b)
	}
}
