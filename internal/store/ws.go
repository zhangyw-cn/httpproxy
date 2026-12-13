package store

import (
	"sort"

	"github.com/zhangyw-cn/httpproxy/internal/flow"
)

type wsRing struct {
	next int64
	msgs []flow.WSMessage
}

func (s *Store) SetMaxWSMessages(n int) (resetIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if n < 1 {
		n = 1
	}
	s.maxWS = n
	for id, ring := range s.ws {
		if ring == nil || len(ring.msgs) <= n {
			continue
		}
		for len(ring.msgs) > n {
			ring.msgs[0] = flow.WSMessage{}
			ring.msgs = ring.msgs[1:]
		}
		resetIDs = append(resetIDs, id)
	}
	sort.Strings(resetIDs)
	return resetIDs
}

func (s *Store) AppendWS(id string, msg flow.WSMessage) (seq int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.byID[id]; !exists {
		return 0, false
	}
	ring := s.ws[id]
	if ring == nil {
		ring = &wsRing{}
		s.ws[id] = ring
	}
	ring.next++
	msg.Seq = ring.next
	if msg.Payload != nil {
		payload := make([]byte, len(msg.Payload))
		copy(payload, msg.Payload)
		msg.Payload = payload
	}
	ring.msgs = append(ring.msgs, msg)
	for len(ring.msgs) > s.maxWS {
		ring.msgs[0] = flow.WSMessage{}
		ring.msgs = ring.msgs[1:]
	}
	return msg.Seq, true
}

func (s *Store) WSMessages(id string, after int64, hasAfter bool) (msgs []flow.WSMessage, reset bool, found bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, exists := s.byID[id]; !exists {
		return nil, false, false
	}
	ring := s.ws[id]
	if ring == nil || len(ring.msgs) == 0 {
		return []flow.WSMessage{}, false, true
	}

	src := ring.msgs
	reset = !hasAfter || after < src[0].Seq
	if !reset {
		i := 0
		for i < len(src) && src[i].Seq <= after {
			i++
		}
		src = src[i:]
	}
	msgs = make([]flow.WSMessage, len(src))
	for i, msg := range src {
		if msg.Payload != nil {
			payload := make([]byte, len(msg.Payload))
			copy(payload, msg.Payload)
			msg.Payload = payload
		}
		msgs[i] = msg
	}
	return msgs, reset, true
}
