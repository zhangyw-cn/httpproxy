package store

import (
	"testing"

	"github.com/zhangyw-cn/httpproxy/internal/flow"
)

func TestWSRingRollsAndResets(t *testing.T) {
	s := New(2)
	s.Add(flow.Flow{ID: "a", WebSocket: true})
	s.Add(flow.Flow{ID: "b", WebSocket: true})
	if _, ok := s.AppendWS("missing", flow.WSMessage{Opcode: flow.WSText}); ok {
		t.Fatal("missing flow stored a message")
	}
	for i := 0; i < 3; i++ {
		seq, ok := s.AppendWS("a", flow.WSMessage{Opcode: flow.WSText, Payload: []byte{byte('a' + i)}})
		if !ok || seq != int64(i+1) {
			t.Fatalf("seq %d ok %v", seq, ok)
		}
	}
	s.SetMaxWSMessages(2)
	msgs, reset, found := s.WSMessages("a", 0, false)
	if !found || !reset || len(msgs) != 2 || msgs[0].Seq != 2 || msgs[1].Seq != 3 {
		t.Fatalf("reset %+v %v", msgs, reset)
	}
	msgs, reset, found = s.WSMessages("a", 2, true)
	if !found || reset || len(msgs) != 1 || msgs[0].Seq != 3 {
		t.Fatalf("after %+v reset %v", msgs, reset)
	}
	msgs, reset, found = s.WSMessages("b", 0, true)
	if !found || reset || len(msgs) != 0 {
		t.Fatalf("empty %+v %v", msgs, reset)
	}
	s.Add(flow.Flow{ID: "c"}) // max flows is 2, so the oldest id "a" is evicted
	_, _, found = s.WSMessages("a", 0, false)
	if found {
		t.Fatal("evicted flow kept its ring")
	}
	_, _, found = s.WSMessages("b", 0, false)
	if !found {
		t.Fatal("live flow lost its ring")
	}
	s.Clear()
	_, _, found = s.WSMessages("b", 0, false)
	if found {
		t.Fatal("clear kept a ring")
	}
}

func TestWSPayloadIsolationUpdateAndShrink(t *testing.T) {
	s := New(2)
	s.Add(flow.Flow{ID: "a", WebSocket: true})
	s.Add(flow.Flow{ID: "b", WebSocket: true})
	payload := []byte("ab")
	if _, ok := s.AppendWS("a", flow.WSMessage{Opcode: flow.WSText, Payload: payload}); !ok {
		t.Fatal("append")
	}
	payload[0] = 'z'
	msgs, reset, found := s.WSMessages("a", 0, false)
	if !found || !reset || len(msgs) != 1 || string(msgs[0].Payload) != "ab" || msgs[0].Seq != 1 {
		t.Fatalf("stored payload mutated: %+v reset %v found %v", msgs, reset, found)
	}
	msgs[0].Payload[0] = 'q'
	msgs, _, _ = s.WSMessages("a", 0, false)
	if string(msgs[0].Payload) != "ab" {
		t.Fatalf("returned payload aliases ring: %q", msgs[0].Payload)
	}
	if !s.Update(flow.Flow{ID: "a", Host: "h"}) {
		t.Fatal("update")
	}
	msgs, _, found = s.WSMessages("a", 0, false)
	if !found || len(msgs) != 1 || msgs[0].Seq != 1 {
		t.Fatalf("update touched ring: %+v found %v", msgs, found)
	}
	seq, ok := s.AppendWS("a", flow.WSMessage{Payload: []byte("c")})
	if !ok || seq != 2 {
		t.Fatalf("seq reused or missing: %d %v", seq, ok)
	}
	ids := s.SetMaxWSMessages(0)
	if len(ids) != 1 || ids[0] != "a" || s.maxWS != 1 {
		t.Fatalf("shrink ids %v max %d", ids, s.maxWS)
	}
	msgs, reset, found = s.WSMessages("a", 0, true)
	if !found || !reset || len(msgs) != 1 || msgs[0].Seq != 2 {
		t.Fatalf("after shrink %+v reset %v", msgs, reset)
	}
	msgs, reset, _ = s.WSMessages("a", 1, true)
	if !reset || len(msgs) != 1 || msgs[0].Seq != 2 {
		t.Fatalf("after below oldest should reset whole ring, got %+v reset %v", msgs, reset)
	}
	s.Add(flow.Flow{ID: "a", Host: "replaced"})
	msgs, reset, found = s.WSMessages("a", 0, false)
	if !found || reset || len(msgs) != 0 {
		t.Fatalf("replace kept ring %+v reset %v", msgs, reset)
	}
	s.AppendWS("b", flow.WSMessage{Payload: []byte("b")})
	s.SetMax(1)
	_, _, found = s.WSMessages("b", 0, false)
	if found {
		t.Fatal("SetMax kept an evicted ring")
	}
	_, _, found = s.WSMessages("a", 0, false)
	if !found {
		t.Fatal("SetMax dropped the surviving flow")
	}
}
