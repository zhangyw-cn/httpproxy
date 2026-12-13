package api

import (
	"net/http"
	"strconv"

	"github.com/zhangyw-cn/httpproxy/internal/flow"
)

type wsMessagePage struct {
	Reset    bool             `json:"reset"`
	Messages []flow.WSMessage `json:"messages"`
}

func (s *Server) wsMessages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	f, ok := s.store.Get(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !f.WebSocket {
		writeJSON(w, http.StatusOK, wsMessagePage{Messages: []flow.WSMessage{}})
		return
	}

	after, hasAfter, ok := parseWSAfter(r)
	if !ok {
		http.Error(w, "after 必须是整数", http.StatusBadRequest)
		return
	}
	msgs, reset, found := s.store.WSMessages(id, after, hasAfter)
	if !found {
		http.NotFound(w, r)
		return
	}
	if msgs == nil {
		msgs = []flow.WSMessage{}
	}
	writeJSON(w, http.StatusOK, wsMessagePage{Reset: reset, Messages: msgs})
}

func parseWSAfter(r *http.Request) (after int64, hasAfter bool, ok bool) {
	v := r.URL.Query().Get("after")
	if v == "" {
		return 0, false, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false, false
	}
	return n, true, true
}

func (s *Server) AppendWS(id string, msg flow.WSMessage) (seq int64, ok bool) {
	seq, ok = s.store.AppendWS(id, msg)
	if ok {
		s.hub.Broadcast(Event{Type: "ws.message", FlowID: id, Seq: seq})
	}
	return seq, ok
}
