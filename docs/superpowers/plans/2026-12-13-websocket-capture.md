# WebSocket Capture Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Record reassembled WebSocket messages on the handshake flow for HTTP/1.1 upgrade and HTTP/2 extended CONNECT, and show them in a detail tab.

**Architecture:** `internal/wsframe` parses one direction of RFC 6455. The proxy copies bytes unchanged and feeds the same bytes to a parser per direction. Completed messages go to a ring in `internal/store` keyed by flow id, not into the copied `flow.Flow`. The UI hub broadcasts `ws.message` and `ws.reset` without payloads. The detail tab loads `GET /api/flows/{id}/messages`.

**Tech Stack:** Go 1.24.4, `golang.org/x/net/http2` v0.43.0 (extended CONNECT is already enabled; `:protocol` arrives as the header `:protocol`), existing `coder/websocket` only for the UI hub, React 19, TypeScript, Vite, `node --test`. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-13-websocket-capture-design.md`

## Global Constraints

- One handshake flow per connection. `Flow` and `FlowSummary` gain `websocket` (`json:"websocket,omitempty"`). HTTP/1.1 success is status 101. HTTP/2 success is method `CONNECT`, status the upstream 2xx, `websocket` true. No tunnel means no ring.
- Do not set `FinishedAt` at handshake. Set it when either copy direction ends. `DurationMs` is then `FinishedAt - StartedAt`. A close frame is not a stored message and does not stop the other direction. Drop an unfinished fragment at the end.
- Messages are not fields of `Flow`. `seq` starts at 1, is shared by both directions, is assigned by the store, and is never reused. Frames that are not stored get no `seq`: suppressed ping/pong, close, protocol-error frames, and discarded fragments.
- Opcodes stored as `text`, `binary`, `ping`, `pong`. Directions stored as `client` (toward the server) and `server` (toward the client).
- `capture_ws_ping` defaults false. Read it when a control frame completes. Off: do not store ping/pong. On: store both directions and count them. No backfill. Turning it off leaves messages already stored.
- `max_ws_messages` defaults 1000, minimum 1, independent of `max_flows`. Sample it in the store at append time. Over the cap, drop the oldest. Shrinking the cap rolls immediately and broadcasts `ws.reset` only for rings that actually dropped a message.
- Sample runtime `max_body` (including the existing CLI override) when feeding the parser. Keep at most that many payload bytes, count the real size, set `truncated` when `size` is greater. Do not rewrite payloads already stored. Truncation is not `flow.Error`.
- `permessage-deflate` is not decompressed. Allow RSV1 on data frames only when the handshake response `Sec-WebSocket-Extensions` contains `permessage-deflate`. Those messages keep opcode `text` or `binary`, `compressed: true`, and the UI shows hex. RSV1 on a control frame, or RSV2/RSV3, or any reserved bit when the extension was not accepted, is `websocket: reserved bits set` and stops that direction only.
- Protocol errors stop only that direction, do not store the bad frame, and do not change bytes on the wire. `flow.Error` keeps the first text. Exact strings: `websocket: reserved bits set`, `websocket: unknown opcode`, `websocket: bad control frame`, `websocket: client frame is not masked`, `websocket: server frame is masked`, `websocket: unexpected continuation`, `invalid UTF-8 in text frame`. UTF-8 applies only to uncompressed text. A bad text frame is still stored. Compressed payloads skip the UTF-8 check. The existing duplex failure string stays `websocket upgrade: upstream body is not duplex`.
- First `error` and tunnel end both publish `flow.updated` with `websocket` and without message bodies. `ws.message` is `{"type":"ws.message","flow_id":"...","seq":N}` and carries no payload.
- `GET /api/flows/{id}/messages`: unknown id is 404, same as `GET /api/flows/{id}`. A known non-websocket flow is 200, `reset: false`, `messages: []`. An empty ring is `reset: false` and `messages: []`. A non-empty ring with `after` omitted or `after` less than the oldest `seq` is `reset: true` and the whole ring, oldest first. Otherwise `reset: false` and only greater seqs. `after` present and not a base-10 integer is 400 `after 必须是整数`.
- YAML: missing or null `capture_ws_ping` is false, missing or null `max_ws_messages` is 1000. Startup does not rewrite the file. New writes include both keys. JSON config requires both. English errors: `capture_ws_ping must be a boolean`, `max_ws_messages must be an integer >= 1`. HTTP 400: `记录 Ping/Pong 必须是布尔值`, `WebSocket 消息条数必须是大于等于 1 的整数`. No CLI flags. Save applies both immediately.
- A flow's record decision is fixed at handshake. Turning capture off does not stop an open websocket that was already being recorded. Connections that are not recorded are still forwarded, including HTTP/2 extended CONNECT. Capture off leaves HTTPS as a blind tunnel.
- UI copy: tabs stay `标头` / `请求` / `响应`, plus `消息` only when `websocket` is true. Leaving that tab's flow for a normal flow returns to `标头`. Directions `发送` / `接收`. Types `文本` / `二进制` / `Ping` / `Pong`. Empty list `尚无消息`. Dropped history `更早的消息已丢弃`. Corner `连接中` / `已结束`. Empty payload `(空)`. Hex is lowercase, one space between bytes, no trailing space. Pretty/raw only for uncompressed text. Settings labels `记录 Ping/Pong` and `WebSocket 消息条数`.
- Open duration: while `websocket` is true and `finished_at` is empty, the time column shows elapsed time from `started_at`, refreshed every second. After finish, show `duration_ms`. Do not add a table column.
- README replaces the old "frame-level capture is not implemented" note and adds the worst-case memory line `max_flows × max_ws_messages × max_body` on top of the existing three body buffers. The default YAML example includes the two new keys.
- `git add` only the paths named in the task. Never `git add -A`. Do not stage `docs/superpowers/plans/2026-12-12-capture-rules-dialog.md`. No new module dependency and no browser automation test.

## File Structure

| Path | Responsibility |
| --- | --- |
| `internal/wsframe/parser.go` | One-direction RFC 6455 parser |
| `internal/wsframe/parser_test.go` | Frame cases from the spec |
| `internal/flow/flow.go` | `websocket` plus `WSMessage` |
| `internal/store/ws.go` | Ring, assign `seq`, roll, fetch |
| `internal/store/ws_test.go` | Ring behavior |
| `internal/config/value.go`, `session.go` | Two config fields |
| `internal/api/config_http.go`, `hub.go`, `ws.go`, `server.go` | Errors, events, GET messages, append |
| `internal/proxy/ws.go` | Feed parsers while copying |
| `internal/proxy/http1.go` | 101 tunnel uses the copier and stays open |
| `internal/proxy/http2.go` | Extended CONNECT duplex |
| `internal/proxy/ws_test.go` | Cleartext websocket proxy test |
| `cmd/httpproxy/main.go` | Apply the two settings at startup |
| `web/src/wsMessages.ts`, `web/wsMessages.test.ts` | Hex, labels, dropped notice, duration |
| `web/src/types.ts`, `api.ts`, `columns.ts`, `components/FlowDetail.tsx`, `FlowTable.tsx`, `SettingsPane.tsx` | Tab, live fetch, settings |
| `README.md` | Limits and the default YAML |

---

### Task 1: Frame parser

**Files:**
- Create: `internal/wsframe/parser.go`
- Create: `internal/wsframe/parser_test.go`
- Test: `internal/wsframe/parser_test.go`

**Interfaces:**
- Consumes: nothing
- Produces:
  - `type Side int` with `SideClient Side = iota` (masked) and `SideServer` (unmasked)
  - `type Opcode string` constants `OpText "text"`, `OpBinary "binary"`, `OpPing "ping"`, `OpPong "pong"`
  - `type Kind int` with `KindMessage`, `KindClose`, `KindProtocol`
  - `type Event struct { Kind Kind; Opcode Opcode; Compressed bool; Payload []byte; Size int64; Truncated bool; InvalidUTF8 bool; Err error }`
  - `func New(side Side, allowRSV1 bool) *Parser`
  - `func (p *Parser) SetRecordPing(v bool)`
  - `func (p *Parser) SetMaxPayload(n int64)` — negative becomes 0
  - `func (p *Parser) Feed(in []byte) []Event`
  - `func (p *Parser) Finish()` — drops a partial frame or unfinished message and emits nothing
  - Sentinels: `ErrReservedBits`, `ErrUnknownOpcode`, `ErrBadControl`, `ErrClientUnmasked`, `ErrServerMasked`, `ErrUnexpectedContinuation` whose `Error()` values are the five `websocket:` strings in Global Constraints (`ErrBadControl` is `websocket: bad control frame`)

- [ ] **Step 1: Write the failing test**

Create `internal/wsframe/parser_test.go` with helpers `mask(payload []byte, key [4]byte) []byte` that XORs each byte with `key[i%4]`, and `frame(fin bool, rsv byte, opcode byte, masked bool, payload []byte) []byte` that encodes a legal 7-bit, 16-bit, or 64-bit length. Then:

```go
func TestTextRoundTripAndFragment(t *testing.T) {
	p := New(SideClient, false)
	key := [4]byte{1, 2, 3, 4}
	hello := mask([]byte("hello"), key)
	one := frame(false, 0, 0x1, true, hello[:2])
	two := frame(true, 0, 0x0, true, hello[2:])
	ev := p.Feed(append(one, two...))
	if len(ev) != 1 || ev[0].Kind != KindMessage || ev[0].Opcode != OpText || string(ev[0].Payload) != "hello" || ev[0].Size != 5 || ev[0].Truncated || ev[0].InvalidUTF8 {
		t.Fatalf("%+v", ev)
	}
	if len(p.Feed(nil)) != 0 {
		t.Fatal("extra event")
	}
}

func TestServerBinaryEmptyAndPingGate(t *testing.T) {
	p := New(SideServer, false)
	empty := p.Feed(frame(true, 0, 0x2, false, nil))
	if len(empty) != 1 || empty[0].Opcode != OpBinary || empty[0].Size != 0 || len(empty[0].Payload) != 0 {
		t.Fatalf("%+v", empty)
	}
	if got := p.Feed(frame(true, 0, 0x9, false, []byte("x"))); len(got) != 0 {
		t.Fatalf("ping stored while off: %+v", got)
	}
	p.SetRecordPing(true)
	pong := p.Feed(frame(true, 0, 0xA, false, nil))
	if len(pong) != 1 || pong[0].Opcode != OpPong || pong[0].Size != 0 {
		t.Fatalf("%+v", pong)
	}
}

func TestTruncateStillReadsNext(t *testing.T) {
	p := New(SideServer, false)
	p.SetMaxPayload(2)
	ev := p.Feed(frame(true, 0, 0x1, false, []byte("abcd")))
	if len(ev) != 1 || string(ev[0].Payload) != "ab" || ev[0].Size != 4 || !ev[0].Truncated || ev[0].InvalidUTF8 {
		t.Fatalf("%+v", ev)
	}
	next := p.Feed(frame(true, 0, 0x1, false, []byte("z")))
	if len(next) != 1 || string(next[0].Payload) != "z" || next[0].Truncated {
		t.Fatalf("%+v", next)
	}
}

func TestCloseAndFinishDropPartial(t *testing.T) {
	p := New(SideServer, false)
	ev := p.Feed(frame(true, 0, 0x8, false, []byte{0x03, 0xe8}))
	if len(ev) != 1 || ev[0].Kind != KindClose {
		t.Fatalf("%+v", ev)
	}
	partial := frame(false, 0, 0x1, false, []byte("hi"))
	if len(p.Feed(partial[:1])) != 0 {
		t.Fatal("short header emitted")
	}
	p.Finish()
	if len(p.Feed(frame(true, 0, 0x1, false, []byte("ok")))) != 1 {
		t.Fatal("parser stayed stuck after Finish")
	}
}

func TestProtocolErrorsStopOneParser(t *testing.T) {
	cases := []struct {
		name string
		side Side
		allow bool
		raw  []byte
		want error
	}{
		{"reserved", SideServer, false, frame(true, 0x40, 0x1, false, []byte("a")), ErrReservedBits},
		{"rsv1 allowed on data", SideServer, true, frame(true, 0x40, 0x1, false, []byte{0xff}), nil},
		{"rsv1 on ping", SideServer, true, frame(true, 0x40, 0x9, false, nil), ErrReservedBits},
		{"unknown", SideServer, false, frame(true, 0, 0x3, false, nil), ErrUnknownOpcode},
		{"frag control", SideServer, false, frame(false, 0, 0x9, false, nil), ErrBadControl},
		{"client unmasked", SideClient, false, frame(true, 0, 0x1, false, []byte("a")), ErrClientUnmasked},
		{"server masked", SideServer, false, frame(true, 0, 0x1, true, mask([]byte("a"), [4]byte{9, 9, 9, 9})), ErrServerMasked},
		{"bad continuation", SideServer, false, frame(true, 0, 0x0, false, []byte("a")), ErrUnexpectedContinuation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New(tc.side, tc.allow)
			ev := p.Feed(tc.raw)
			if tc.want == nil {
				if len(ev) != 1 || !ev[0].Compressed || ev[0].Opcode != OpText {
					t.Fatalf("%+v", ev)
				}
				return
			}
			if len(ev) != 1 || ev[0].Kind != KindProtocol || !errors.Is(ev[0].Err, tc.want) {
				t.Fatalf("%+v", ev)
			}
			payload := []byte("a")
			masked := tc.side == SideClient
			if masked {
				payload = mask(payload, [4]byte{1, 2, 3, 4})
			}
			if len(p.Feed(frame(true, 0, 0x1, masked, payload))) != 0 {
				t.Fatal("continued after protocol error")
			}
		})
	}
}

func TestUncompressedBadUTF8StillEmits(t *testing.T) {
	p := New(SideServer, false)
	ev := p.Feed(frame(true, 0, 0x1, false, []byte{0xff}))
	if len(ev) != 1 || !ev[0].InvalidUTF8 || ev[0].Opcode != OpText {
		t.Fatalf("%+v", ev)
	}
	p2 := New(SideServer, true)
	comp := p2.Feed(frame(true, 0x40, 0x1, false, []byte{0xff}))
	if len(comp) != 1 || comp[0].InvalidUTF8 || !comp[0].Compressed {
		t.Fatalf("%+v", comp)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/wsframe/ -count=1`

Expected: FAIL, package `wsframe` does not exist, or `New` is undefined.

- [ ] **Step 3: Write the parser**

Create `internal/wsframe/parser.go`. Behavior to implement, all of it in this file:

- Buffer `Feed` input. Parse as many complete frames as the buffer holds. A short tail stays buffered.
- Header bits: FIN, RSV1=`0x40`, RSV2=`0x20`, RSV3=`0x10`, opcode nibble, MASK, 7-bit length, optional 2-byte or 8-byte length, optional 4-byte key. Reject a control opcode whose 7-bit length is 126 or 127 as `ErrBadControl` without waiting for an extended length. Reject a 64-bit length whose top bit is set as `ErrBadControl`.
- Known opcodes are 0, 1, 2, 8, 9, 10. Anything else is `ErrUnknownOpcode`.
- `SideClient` requires MASK. `SideServer` rejects MASK.
- Reserved bits follow Global Constraints. RSV1 on a data frame with `allowRSV1` sets `Compressed` on the assembled message. A continuation may not introduce RSV1 if the first frame did not have it; if it does, return `ErrReservedBits`.
- Opcode 0 is valid only while a data message is open. Opcode 1 or 2 is valid only while a data message is not open. Both failures are `ErrUnexpectedContinuation`.
- Control frames must be FIN and at most 125 bytes.
- Unmask client payloads before storing. `Size` is the unmasked length. Retain at most `maxPayload` bytes (0 retains nothing and sets `Truncated` when size is greater than 0). A negative `SetMaxPayload` stores 0.
- Assemble fragments. Emit one `KindMessage` on FIN. Empty payload emits a message with a non-nil empty `Payload`.
- Uncompressed text runs a streaming UTF-8 check across fragments, including bytes that were not retained. Invalid data sets `InvalidUTF8` and still emits the message. Compressed text skips that check.
- Ping and pong emit `KindMessage` only when `recordPing` is true. Otherwise consume them and emit nothing.
- Close emits `KindProtocol`? No. Close emits one `KindClose` and no payload message.
- The first protocol error emits one `KindProtocol` event, clears the buffer and the open message, and further `Feed` calls return nil.
- `Finish` clears the buffer and the open message and returns no event. A later `Feed` parses new frames. `Finish` does not clear a protocol-error stop.

Use `unicode/utf8` for the streaming check: if `utf8.FullRune` is false and the frame is not final, keep the tail (at most 3 bytes); if the frame is final, the tail is invalid. `utf8.DecodeRune` returning `RuneError` with size 1 on a full rune sets invalid.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/wsframe/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/wsframe/parser.go internal/wsframe/parser_test.go
git commit -m "feat: parse websocket frames for capture"
```

---

### Task 2: Flow message type

**Files:**
- Modify: `internal/flow/flow.go`
- Test: `internal/flow/flow_test.go` (create it if absent; otherwise add to the existing test)

**Interfaces:**
- Consumes: nothing
- Produces:
  - `Flow.WebSocket bool` with json `websocket,omitempty`
  - `FlowSummary.WebSocket bool` with the same tag, copied in `Summary()`
  - `type WSDirection string` constants `WSClient = "client"`, `WSServer = "server"`
  - `type WSOpcode string` constants `WSText`, `WSBinary`, `WSPing`, `WSPong` equal to `text`, `binary`, `ping`, `pong`
  - `type WSMessage struct` with json fields `seq`, `direction`, `opcode`, `compressed,omitempty`, `size`, `truncated`, `time`, `payload` (no omitempty on payload)

- [ ] **Step 1: Write the failing test**

```go
func TestSummaryCopiesWebSocket(t *testing.T) {
	f := Flow{ID: "a", WebSocket: true, StatusCode: 101}
	if !f.Summary().WebSocket {
		t.Fatal("summary dropped websocket")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/flow/ -count=1 -run TestSummaryCopiesWebSocket`

Expected: FAIL, `WebSocket` is not a field.

- [ ] **Step 3: Add the fields**

Add the struct fields and constants above. In `Summary()`, set `WebSocket: f.WebSocket`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/flow/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/flow/flow.go internal/flow/flow_test.go
git commit -m "feat: add websocket fields on flows"
```

---

### Task 3: Message ring

**Files:**
- Create: `internal/store/ws.go`
- Create: `internal/store/ws_test.go`
- Modify: `internal/store/store.go` (`Add`, `Clear`, and the `Store` struct)

**Interfaces:**
- Consumes: `flow.WSMessage`
- Produces:
  - `func (s *Store) SetMaxWSMessages(n int) (resetIDs []string)` — `n < 1` becomes 1; returns sorted ids whose rings dropped at least one message
  - `func (s *Store) AppendWS(id string, msg flow.WSMessage) (seq int64, ok bool)` — `ok` is false when the flow id is absent; on success `msg.Seq` is the assigned seq
  - `func (s *Store) WSMessages(id string, after int64, hasAfter bool) (msgs []flow.WSMessage, reset bool, found bool)`
  - `New` sets the cap to 1000

- [ ] **Step 1: Write the failing test**

```go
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
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -count=1 -run TestWSRingRollsAndResets`

Expected: FAIL, `SetMaxWSMessages` is undefined.

- [ ] **Step 3: Implement the ring**

Add `maxWS int` and `ws map[string]*wsRing` to `Store`. `wsRing` holds `msgs []flow.WSMessage`. `New` sets `maxWS: 1000` and `ws: map[string]*wsRing{}`.

`AppendWS` locks, returns `0, false` if `id` is not in `byID`, otherwise assigns `seq` from a per-ring counter starting at 1, appends a copy of the message (copy `Payload`), and while `len > maxWS` deletes index 0. Return the seq and true.

`WSMessages` uses the rules in Global Constraints. Copy messages out so the caller cannot mutate the ring. `found` is false only when the flow id is absent. A missing ring on a live flow is an empty ring.

`SetMaxWSMessages` drops the prefix of every ring until `len <= n`. Include an id only when the length changed. Sort the ids.

In `Add`, when a flow id is evicted or replaced, `delete(s.ws, id)`. In `Clear`, replace `s.ws` with a new map. `Update` does not touch rings.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/store/store.go internal/store/ws.go internal/store/ws_test.go
git commit -m "feat: keep websocket messages in a ring"
```

---

### Task 4: Config fields

**Files:**
- Modify: `internal/config/value.go`
- Modify: `internal/config/value_test.go`
- Modify: `internal/config/session.go` (copy the two fields in `saveLocked`)
- Modify: `internal/api/config_http.go` (`writeConfigError` only in this task)
- Test: `internal/config/value_test.go`

**Interfaces:**
- Consumes: nothing
- Produces on `config.Values`: `CaptureWSPing bool` json/yaml `capture_ws_ping`; `MaxWSMessages int` json/yaml `max_ws_messages`
- Produces errors `ErrCaptureWSPing`, `ErrMaxWSMessages` with the English strings in Global Constraints
- `Defaults()` uses false and 1000
- `MarshalYAML` writes `capture_ws_ping` then `max_ws_messages` after `hosts_profile`
- YAML missing or null uses the defaults. JSON requires both keys. A JSON boolean string `"false"` is illegal for the ping flag. `max_ws_messages` of 0, a float, or a string is `ErrMaxWSMessages`

- [ ] **Step 1: Write the failing test**

Extend `TestDefaultsAndRoundTrip` key order with `capture_ws_ping:` and `max_ws_messages:`. Add:

```go
func TestWSConfigDefaultsAndRejects(t *testing.T) {
	raw := []byte("proxy: \"127.0.0.1:8080\"\nui: \"127.0.0.1:8081\"\nmax_flows: 1\nmax_body: 1\ntheme: dark\n")
	got, err := ParseYAML(raw)
	if err != nil || got.CaptureWSPing || got.MaxWSMessages != 1000 {
		t.Fatalf("%+v %v", got, err)
	}
	base := `{"proxy":"127.0.0.1:8080","ui":"127.0.0.1:8081","max_flows":1,"max_body":1,"theme":"dark","capture":false,"capture_empty":"all","capture_https":"decrypt","capture_hosts":[],"hosts_profile":"","capture_ws_ping":true,"max_ws_messages":10}`
	got, err = ParseJSON([]byte(base))
	if err != nil || !got.CaptureWSPing || got.MaxWSMessages != 10 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err = ParseJSON([]byte(strings.Replace(base, `"capture_ws_ping":true`, `"capture_ws_ping":null`, 1))); !errors.Is(err, ErrMissingField) {
		t.Fatal(err)
	}
	if _, err = ParseJSON([]byte(strings.Replace(base, `"max_ws_messages":10`, `"max_ws_messages":0`, 1))); !errors.Is(err, ErrMaxWSMessages) {
		t.Fatal(err)
	}
}
```

Update every other full JSON object in `value_test.go` and `session_test.go` so it includes `"capture_ws_ping":false,"max_ws_messages":1000`. YAML fixtures that omit the keys stay omitted.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/config/ ./internal/api/ -count=1`

Expected: FAIL compiling or on the new assertions. `./internal/api/` fails only if a fixture there embeds a full config; update those fixtures in this same step before the implementation, as part of the failing test.

- [ ] **Step 3: Parse and marshal the fields**

Follow the `hosts_profile` pattern for YAML (optional) and the required-key list for JSON. Add both names to `knownFields`. In `saveLocked`, assign `s.runtime.CaptureWSPing` and `s.runtime.MaxWSMessages` from `next` with no override flag. Map the two errors in `writeConfigError` to the Chinese sentences in Global Constraints.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/config/ ./internal/api/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/config/value.go internal/config/value_test.go internal/config/session.go internal/config/session_test.go internal/api/config_http.go internal/api/config_test.go
git commit -m "feat: configure websocket ping capture and message cap"
```

Add a listed test file only if that step actually changed it.

---

### Task 5: Messages API and live events

**Files:**
- Modify: `internal/api/hub.go` (`Event.Seq int64` with json `seq,omitempty`)
- Create: `internal/api/ws.go`
- Modify: `internal/api/server.go` (route)
- Modify: `internal/api/config_http.go` (`applySaved`)
- Modify: `cmd/httpproxy/main.go`
- Test: `internal/api/ws_test.go`

**Interfaces:**
- Consumes: `Store.AppendWS`, `Store.WSMessages`, `Store.SetMaxWSMessages`, `config.Values.CaptureWSPing`, `config.Values.MaxWSMessages`
- Produces:
  - `GET /api/flows/{id}/messages`
  - `func (s *Server) AppendWS(id string, msg flow.WSMessage) (seq int64, ok bool)` which broadcasts `ws.message` only when `ok` is true
  - `applySaved` calls `proxy.SetRecordPing` (added in Task 6; until that method exists, this task stores the ping flag on the server and Task 6 reads it — do not call a missing method)

To keep this task compiling before Task 6, `applySaved` only rolls the store and broadcasts `ws.reset`. `main` calls `st.SetMaxWSMessages(runtime.MaxWSMessages)` before `proxy.New`. Task 6 adds `SetRecordPing` and the `main` call.

- [ ] **Step 1: Write the failing test**

`internal/api/ws_test.go` is `package api_test`. Reuse `request`, `decodeJSON`, `wsjsonRead`, and `waitForClient` from `server_test.go`.

```go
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
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "after 必须是整数") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}
```

`decodeJSON` rejects non-2xx, so the 404 and 400 requests stay on `request` and read the body themselves.

Add `TestWSResetOnSmallerCap` in the same file. Copy the session setup from `TestConfigHTTP` (`config.Open`, `NewSession`, `proxy.New`, `api.New`). Add websocket flow `a`. Dial `/ws/flows` and `waitForClient`. `AppendWS` three text messages. PUT `/api/config` with the same JSON shape as `TestConfigHTTP`, plus `"capture_ws_ping":false,"max_ws_messages":1`, and `max_flows` left at 1000 so no `flow.evicted` is emitted. Read one event and require `type == "ws.reset"` and `flow_id == "a"`. GET `/api/flows/a/messages` and require `reset == true`, one message, `seq == 3`. The PUT body must include every key `ParseJSON` requires after Task 4.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/ -count=1 -run TestGetWSMessagesAndBroadcast`

Expected: FAIL, route 404 or `AppendWS` missing.

- [ ] **Step 3: Implement the route and broadcasts**

`Event` gains `Seq`. `server.routes` registers `GET /api/flows/{id}/messages` to `s.wsMessages`.

`wsMessages` reads the flow with `s.store.Get`. Missing: `http.NotFound`. `!f.WebSocket`: write `{"reset":false,"messages":[]}`. Query `after`: absent or empty means `hasAfter false`. Otherwise `strconv.ParseInt(v, 10, 64)`; on failure write 400 and the Chinese sentence, content type `application/json` is not required if the existing error helper writes plain text. Match `writeConfigError`'s plain-text style: `http.Error(w, "after 必须是整数", 400)`.

`AppendWS` calls the store and, when `ok`, broadcasts `Event{Type: "ws.message", FlowID: id, Seq: seq}`.

`applySaved`, after the existing max-flows block, calls `s.store.SetMaxWSMessages(applied.Runtime.MaxWSMessages)` and broadcasts `Event{Type: "ws.reset", FlowID: id}` for each returned id.

`main` calls `st.SetMaxWSMessages(runtime.MaxWSMessages)` immediately after `store.New`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/api/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/api/hub.go internal/api/ws.go internal/api/ws_test.go internal/api/server.go internal/api/config_http.go cmd/httpproxy/main.go
git commit -m "feat: serve websocket messages and live events"
```

---

### Task 6: HTTP/1.1 tunnel records messages

**Files:**
- Create: `internal/proxy/ws.go`
- Modify: `internal/proxy/http1.go` (`tunnelWebSocket`, and do not call `finishRecord` before the copy)
- Modify: `internal/proxy/record.go` (`publishOpen`, `flushRecorder`)
- Modify: `cmd/httpproxy/main.go` (`SetRecordPing`)
- Test: `internal/proxy/ws_test.go`

**Interfaces:**
- Consumes: `wsframe.New`, `wsframe.Parser.Feed`, `api.Server.AppendWS` via this interface declared in `internal/proxy`:

```go
type WSRecorder interface {
	AppendWS(id string, msg flow.WSMessage) (seq int64, ok bool)
}
```

- Produces:
  - `func (p *Proxy) SetWSRecorder(r WSRecorder)`
  - `func (p *Proxy) SetRecordPing(v bool)`
  - `func allowDeflate(h http.Header) bool`
  - `publishOpen` updates the flow without setting `FinishedAt`
  - `flushRecorder` waits until previously queued record jobs have been applied

- [ ] **Step 1: Write the failing test**

`internal/proxy/ws_test.go` starts a raw TCP upstream that reads one HTTP request, writes `HTTP/1.1 101 Switching Protocols` with `Upgrade: websocket` and `Connection: Upgrade`, then echoes bytes. Start the proxy with `startProxy`, `SetWSRecorder` to a recorder that appends into `store.New(10)` after `store.Add` of each created flow (the recorder's `AppendWS` calls `OnCreated` is too early; have the test sink `Add` the flow into the store on `OnCreated`, and `Update` it on `OnUpdated`). Set capture by leaving the default policy, which records.

Client sends:

```http
GET http://127.0.0.1:<upstream-port>/chat HTTP/1.1
Host: 127.0.0.1:<upstream-port>
Upgrade: websocket
Connection: Upgrade
Sec-WebSocket-Version: 13
Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==

```

Then write a masked text frame for `hi`, read the echoed frame, and close.

Wait until `OnUpdated` has `FinishedAt` set (poll up to 2s). Assert:

- The created or updated flow has `WebSocket` true, status 101, and `FinishedAt` was zero on the update that happened before close. Capture that by having `publishOpen` emit `OnUpdated` while the tunnel is open: the test reads the first `OnUpdated` before closing the client, and that snapshot has `FinishedAt.IsZero()` and `WebSocket` true.
- After close, the last `OnUpdated` has non-zero `FinishedAt` and `DurationMs >= 0`.
- The store ring has one message, direction `client`, opcode `text`, payload `hi`, seq 1.
- The upstream received the same masked bytes the client sent (compare the echo).

Add a second test `TestWebSocketNotRecordedStillForwards`: `SetPolicy` compiled with `capture=false`, `capture_empty=all`, `capture_https=decrypt`, no hosts. No `OnCreated`. The echo still matches. `store.WSMessages` is not called because no flow exists; assert the recorder's append count is 0.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/proxy/ -count=1 -run 'TestWebSocket'`

Expected: FAIL, `SetWSRecorder` undefined, or the flow finishes at handshake so the first `OnUpdated` already has `FinishedAt` set.

- [ ] **Step 3: Implement the open tunnel**

`SetRecordPing` and `SetWSRecorder` store fields under `p.mu`.

`allowDeflate` returns true when any `Sec-WebSocket-Extensions` list element, before `;`, equals `permessage-deflate` ignoring case.

`publishOpen(rec)` copies `rec.f` under a new `sync.Mutex` embedded in `flowRecord` and queues an update job that does **not** call `finishFlow`. `finishRecord` takes the same mutex when it reads `rec.f`. Add `open bool` on `recordJob`. `applyJob` for `open` calls `p.updated` and returns before the body-capture code.

`flushRecorder` sends `recordJob{flush: true, done: done}` and waits. If the recorder is not started, return immediately.

`noteWS(rec, text string)` under the record mutex sets `rec.f.Error` only when it is empty, then `publishOpen`.

Replace the body of `tunnelWebSocket` after the existing duplex check and `101` write:

- If `rec != nil`, set `rec.f.WebSocket = true`, keep the status and response headers already set by `handleRequest`, call `publishOpen`, then `flushRecorder`.
- Build two parsers: client side `wsframe.SideClient`, server side `wsframe.SideServer`, `allowDeflate(resp.Header)`.
- Copy client→upstream and upstream→client concurrently, same as today (close upstream when either side ends, return false). Each read is written to the peer first. Then, if `rec != nil && p.wsRecorder() != nil`, set the parser's ping flag from `SetRecordPing` and max payload from `maxBodyLimit`, `Feed` the chunk, and handle events:
  - `KindMessage`: build `flow.WSMessage` with `time.Now().UTC()`, the event's opcode, compressed, size, truncated, and a copy of payload. If `InvalidUTF8`, `noteWS(rec, "invalid UTF-8 in text frame")`. Call `AppendWS`.
  - `KindProtocol`: `noteWS(rec, ev.Err.Error())`.
  - `KindClose`: ignore.
- A write or read error other than `io.EOF` calls `noteWS` with `err.Error()` when `rec != nil`.
- After both copies finish, if `rec != nil`, call the existing `finishRecord(rec, resp.Header, nil)` so `FinishedAt` is set once.

Do not parse when `rec == nil`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/proxy/ -count=1`

Expected: PASS, including the previous proxy tests. Handshake no longer finishes the websocket flow early; no existing test covers that path.

- [ ] **Step 5: Commit**

```bash
git add internal/proxy/ws.go internal/proxy/ws_test.go internal/proxy/http1.go internal/proxy/record.go cmd/httpproxy/main.go
git commit -m "feat: record messages on http/1.1 websocket tunnels"
```

`main.go` in this commit adds `proxyServer.SetRecordPing(runtime.CaptureWSPing)` and `proxyServer.SetWSRecorder(apiServer)` after `SetPolicy`. Also call `SetRecordPing(applied.Runtime.CaptureWSPing)` from `applySaved` when `s.proxy != nil`. That edit is `internal/api/config_http.go`; add it in this commit too.

---

### Task 7: HTTP/2 extended CONNECT

**Files:**
- Modify: `internal/proxy/http2.go`
- Test: `internal/proxy/ws_h2_test.go`

**Interfaces:**
- Consumes: `wsframe` parsers, `publishOpen`, `finishRecord`, `SetWSRecorder`, `allowDeflate`, `req.Header.Get(":protocol")`
- Produces: no new exported API. A stream whose method is `CONNECT` and whose `:protocol` is `websocket` (case-insensitive) is a websocket. Every other HTTP/2 stream stays on the current request/response path.

- [ ] **Step 1: Write the failing test**

`TestHTTP2WebSocketEcho` in `internal/proxy/ws_h2_test.go`:

- Upstream: `http2.Server{}.ServeConn` on a TLS listener using `httptest.NewUnstartedServer` upgraded with `http2.ConfigureServer`, or a manual `tls.Listen` plus `http2.Server`. The handler requires `r.Method == "CONNECT"` and `r.Header.Get(":protocol") == "websocket"`, calls `http.NewResponseController(w).EnableFullDuplex()`, writes 200, and echoes `r.Body` to `w` until EOF.
- Proxy: `startProxy` with a CA. `protocol_test.go` already builds one with `cert.NewManager` in `t.TempDir()`; call that same helper if it is in package `proxy`, otherwise construct `cert.NewManager` the same way that file does and pass it to `startProxy`. `startProxy` sets `UpstreamTLS` insecure. Recorder: a `store.Store` from `store.New(10)`, a `memSink` whose `OnCreated` calls `st.Add` and whose `OnUpdated` calls `st.Update`, and `p.SetWSRecorder(st)`. `st` implements `AppendWS`, which matches `WSRecorder`. Then `p.SetPolicy` with `capture.Compile(true, "all", "decrypt", nil)`.
- Client: TCP to the proxy, write `CONNECT <upstream host:port> HTTP/1.1`, read `200`. TLS handshake with `NextProtos: []string{"h2"}` and the proxy CA as `RootCAs`. `http2.Transport` without a dialer, using `NewClientConn` on that TLS conn if `RoundTrip` cannot be given an existing conn. Simpler path: `(&http2.Transport{DialTLSContext: ...}).RoundTrip` is unnecessary if the test speaks HTTP/2 on the already-handshaken conn via `http2.ClientConn`.
- Request: `Method: CONNECT`, URL `https://<upstream-host>/`, header `:protocol` = `websocket`, body an `io.Pipe`. Write a server-unmasked expectation: the client must send a masked text frame `yo`. Read it back from `resp.Body`. Close the pipe and the body.
- Assert the store has one message, opcode `text`, payload `yo`, direction `client`, and the flow `HTTPVersion == "2"`, method `CONNECT`, status 200, `WebSocket` true, `FinishedAt` set only after the body closes.

`TestHTTP2GetIsNotWebSocket`: a normal GET through the same MITM still has `WebSocket` false and the recorder append count stays 0. Use the existing HTTP/2 GET coverage in `protocol_test.go` as the client shape; do not change that test, add a focused one beside it.

`TestHTTP2WebSocketUpstreamReject`: upstream handler writes 404 and does not echo. The flow is status 404, `WebSocket` false, and `WSMessages` for that id is empty. The client receives 404.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/proxy/ -count=1 -run 'TestHTTP2WebSocket|TestHTTP2GetIsNotWebSocket'`

Expected: FAIL. The GET-style handler consumes the CONNECT stream as a normal body, or the client never gets a duplex 200.

- [ ] **Step 3: Branch extended CONNECT**

At the start of `handleHTTP2Request`, after the record decision:

```go
if req.Method == "CONNECT" && strings.EqualFold(req.Header.Get(":protocol"), "websocket") {
	p.handleHTTP2WebSocket(w, req, connectAuthority, upstreamSNI, record)
	return
}
```

`handleHTTP2WebSocket`:

- Build the upstream request with `Method: CONNECT`, `URL` copied from `req.URL`, `Header` cloned, and `Header.Set(":protocol", "websocket")`. Body is an `io.Pipe` reader. `ContentLength = -1`.
- Call `p.roundTrip`. On error, `failUpstream` when recording, and `http.Error` 502. Close the pipe writer with that error.
- If `resp.StatusCode/100 != 2`, copy the status and headers to `w`, copy `resp.Body` once, and `finishRecord` when recording. Do not set `WebSocket`. Do not create parsers. Close the pipe.
- On 2xx, `http.NewResponseController(w).EnableFullDuplex()`. Write the upstream status and headers. If recording, set `WebSocket`, status, response headers, `publishOpen`, `flushRecorder`.
- Copy `req.Body` into the pipe and `resp.Body` into `w` with the same `ws.go` copier as HTTP/1.1, using `allowDeflate(resp.Header)`. Close the pipe when the client body ends. `finishRecord` after both copies when recording.
- A non-2xx or round-trip failure must not call `AppendWS`.

`prepareOutgoing(req, false)` strips headers the websocket needs. Do not call it on this branch. Do not strip `:protocol`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/proxy/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/proxy/http2.go internal/proxy/ws_h2_test.go internal/proxy/ws.go
git commit -m "feat: capture websocket over http/2 extended connect"
```

---

### Task 8: Detail tab, duration, and settings

**Files:**
- Create: `web/src/wsMessages.ts`
- Create: `web/wsMessages.test.ts`
- Modify: `web/package.json` (add `wsMessages.test.ts` to the `test` script)
- Modify: `web/src/types.ts`, `web/src/api.ts`, `web/src/columns.ts`, `web/src/components/FlowDetail.tsx`, `web/src/components/FlowTable.tsx`, `web/src/components/SettingsPane.tsx`, `web/src/settings.ts` only if a config literal lives there
- Modify: every web test fixture that builds a full `ConfigValues` (`capture.test.ts`, `settings.test.ts`, and any other file the typecheck names)

**Interfaces:**
- Consumes: `GET /api/flows/{id}/messages`, events `ws.message` and `ws.reset`, `FlowSummary.websocket`
- Produces pure functions in `wsMessages.ts`:
  - `formatHex(bytes: Uint8Array): string`
  - `directionLabel(direction: string): string`
  - `opcodeLabel(opcode: string): string`
  - `showDropped(messages: {seq: number}[], reset: boolean): boolean`
  - `displayDuration(flow: {websocket?: boolean; finished_at?: string; started_at: string; duration_ms: number}, now: number): number`
  - `decodePayload(b64: string): Uint8Array`

- [ ] **Step 1: Write the failing test**

`web/wsMessages.test.ts`:

```ts
import assert from 'node:assert/strict'
import test from 'node:test'
import { decodePayload, directionLabel, displayDuration, formatHex, opcodeLabel, showDropped } from './src/wsMessages.ts'

test('hex and labels', () => {
  assert.equal(formatHex(new Uint8Array([0, 15, 255])), '00 0f ff')
  assert.equal(formatHex(new Uint8Array()), '')
  assert.equal(directionLabel('client'), '发送')
  assert.equal(directionLabel('server'), '接收')
  assert.equal(opcodeLabel('text'), '文本')
  assert.equal(opcodeLabel('binary'), '二进制')
  assert.equal(opcodeLabel('ping'), 'Ping')
  assert.equal(opcodeLabel('pong'), 'Pong')
})

test('dropped notice', () => {
  assert.equal(showDropped([], false), false)
  assert.equal(showDropped([{ seq: 1 }], true), false)
  assert.equal(showDropped([{ seq: 2 }], true), true)
  assert.equal(showDropped([{ seq: 4 }], false), true)
})

test('open websocket duration uses now', () => {
  const started = '2026-12-13T00:00:00.000Z'
  const flow = { websocket: true, started_at: started, duration_ms: 0 }
  assert.equal(displayDuration(flow, Date.parse(started) + 1500), 1500)
  assert.equal(displayDuration({ ...flow, finished_at: started, duration_ms: 9 }, Date.parse(started) + 1500), 9)
  assert.equal(displayDuration({ started_at: started, duration_ms: 9 }, Date.parse(started) + 1500), 9)
})

test('decode payload', () => {
  assert.deepEqual(decodePayload('aGk='), new Uint8Array([104, 105]))
  assert.deepEqual(decodePayload(''), new Uint8Array())
})
```

- [ ] **Step 2: Run test to verify it fails**

Run: `npm test` from `web/`

Expected: FAIL, cannot find `web/src/wsMessages.ts`.

- [ ] **Step 3: Implement the view model and wire it**

`wsMessages.ts` implements the functions above. `showDropped` is true when the list is non-empty and the smallest `seq` is greater than 1. `displayDuration` uses `now - Date.parse(started_at)` only when `websocket` is true and `finished_at` is absent; otherwise it returns `duration_ms`. Clamp negative elapsed to 0.

`types.ts`: add `websocket?: boolean` to `FlowSummary`. Add `seq` to `FlowEvent`. Add `WSMessage` and `WSMessagesResponse` matching the JSON. Add `capture_ws_ping: boolean` and `max_ws_messages: number` to `ConfigValues`.

`api.ts`: `fetchWSMessages(id: string, after?: number)`.

`FlowTable.tsx`: `useState` + `useEffect` interval of 1000ms, enabled only when some flow has `websocket && !finished_at`. Pass `now` into `flowCell` by extending `CellFormats` with `now: number`. In the `time` case, when `flow.websocket && !flow.finished_at`, format `displayDuration`. Existing rows keep the current `status_code || error` rule. Update `columns.test.ts` only if the `time` assertions change; they should not, because those fixtures are not websockets.

`FlowDetail.tsx`:

- Tab list is `headers`, `request`, `response`, and `messages` when `flow.websocket`. If the selected flow is not a websocket and the tab is `messages`, `setTab('headers')`.
- On `messages`, fetch with no `after` when the flow id changes and replace local state. Subscribe via the existing flow websocket owner in `App.tsx`: pass an `onFlowEvent` into the detail, or handle `ws.message` / `ws.reset` in `App` and pass `messageTick`. The detail, when its flow is selected, refetches `after` the local max seq on `ws.message` for that id. On `reset: true` or a seq gap, replace the list. On `ws.reset` for that id, refetch with no `after`.
- List oldest first. Stick to the bottom only when the list element is already within 8px of the bottom. Rows show direction, type, `size`, and `time`. Uncompressed text preview is the first line of the UTF-8 decode. Compressed, binary, ping, and pong show type and size only.
- Empty list: `尚无消息`. `showDropped`: `更早的消息已丢弃` above the rows. Corner: `连接中` or `已结束` from `finished_at`.
- Selection: text uncompressed uses the existing `prettyBody` path (trim, `{` or `[`, `JSON.parse`). Other payloads use `formatHex`. Empty payload shows `(空)`. `truncated` uses the same sentence as `Body`: `载荷已截断——仅保存有限预览；原始大小 ${formatSize(size)}。` Wait: the existing body sentence is `正文已截断——仅保存有限预览；原始传输大小 ${formatSize(size)}。` Use that same sentence, with this message's `size`.
- Pretty/raw buttons render only when the selected message is uncompressed text. Copy uses the existing button. No selection: disabled. Uncompressed text: copy the pretty or raw string. Otherwise copy the hex, which is empty when the payload is empty.
- If the selected seq disappears after a refetch, clear the selection.

`SettingsPane.tsx`: a checkbox `记录 Ping/Pong` bound to `capture_ws_ping`, and a text input `WebSocket 消息条数` bound like `保留条数`. Include both in the PUT body. Invalid numbers still go through `Number(...)` and the server error text is shown the same way as a bad `max_flows`.

Update config fixtures so `tsc` and the existing tests construct complete `ConfigValues`.

- [ ] **Step 4: Run test to verify it passes**

Run from `web/`: `npm test`

Then from the repo root: `go test ./internal/api/ ./internal/config/ -count=1`

Expected: PASS. `npm test` includes `wsMessages.test.ts` and the previous web tests.

- [ ] **Step 5: Commit**

```bash
git add web/src/wsMessages.ts web/wsMessages.test.ts web/package.json web/src/types.ts web/src/api.ts web/src/columns.ts web/src/components/FlowDetail.tsx web/src/components/FlowTable.tsx web/src/components/SettingsPane.tsx web/columns.test.ts web/capture.test.ts web/settings.test.ts web/src/App.tsx
git commit -m "feat: show websocket messages in the detail tab"
```

Add `web/src/App.tsx` only if the event subscription was placed there. Do not `git add` unrelated web files.

---

### Task 9: README

**Files:**
- Modify: `README.md`

**Interfaces:**
- Consumes: the config keys and the memory formula from Global Constraints
- Produces: the documented default YAML and the limitations section

- [ ] **Step 1: Write the failing test**

There is no README test. Instead, a Go test already locks the default YAML through `TestDefaultsAndRoundTrip`. This task only changes prose. Read the current WebSocket bullet and the memory bullet before editing so the new text replaces them in place.

- [ ] **Step 2: Update the prose**

In the default YAML block, after `hosts_profile: ""`, add:

```yaml
capture_ws_ping: false
max_ws_messages: 1000
```

Replace the limitations bullet that says frame-level capture is not implemented with:

- **WebSocket:** HTTP/1.1 upgrade and HTTP/2 extended CONNECT are frame-captured when that flow is recorded. Messages are reassembled text and binary. Ping and Pong are stored only while `capture_ws_ping` is true. Each connection keeps at most `max_ws_messages` messages, dropping the oldest. Close frames are not stored. `permessage-deflate` payloads are stored compressed and shown as hex.

In the memory bullet, after the sentence about three `max-body` buffers, add: WebSocket payloads add at most `max_flows × max_ws_messages × max_body` more bytes.

- [ ] **Step 3: Check the default block matches the marshal order**

Run: `go test ./internal/config/ -count=1 -run TestDefaultsAndRoundTrip`

Expected: PASS. The README order does not have to match marshal order; the keys and default values must match `Defaults()`.

- [ ] **Step 4: Commit**

```bash
git add README.md
git commit -m "docs: describe websocket capture limits"
```

---

## Spec coverage

- Parser, both tunnels, ring, config, API, live events, detail tab, duration, settings, and README each have a task above.
- Capture-off forwarding is `TestWebSocketNotRecordedStillForwards` and the HTTP/2 non-2xx test.
- An in-flight websocket keeps recording after capture is turned off because the proxy never re-reads the policy inside the tunnel. No extra test beyond the code path in Task 6: the parsers are created once and the copier does not call `currentPolicy`.
- First-error stickiness is `noteWS`. Task 6's test does not send a bad frame; Task 1 locks the parser errors. A proxy-level assertion is not repeated.
