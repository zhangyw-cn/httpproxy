package wsframe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"runtime"
	"testing"
)

func mask(payload []byte, key [4]byte) []byte {
	out := make([]byte, len(payload))
	for i, b := range payload {
		out[i] = b ^ key[i%4]
	}
	return out
}

// frame encodes one RFC 6455 frame. Masked frames use key 1,2,3,4 so callers
// can pre-mask with that key and the parser unmasks back to the original.
func frame(fin bool, rsv byte, opcode byte, masked bool, payload []byte) []byte {
	b0 := (rsv & 0x70) | (opcode & 0x0f)
	if fin {
		b0 |= 0x80
	}
	maskBit := byte(0)
	if masked {
		maskBit = 0x80
	}
	n := len(payload)
	hdr := []byte{b0}
	switch {
	case n <= 125:
		hdr = append(hdr, maskBit|byte(n))
	case n <= 65535:
		hdr = append(hdr, maskBit|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, maskBit|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, ext[:]...)
	}
	if masked {
		hdr = append(hdr, 1, 2, 3, 4)
	}
	return append(hdr, payload...)
}

func TestTextRoundTripAndFragment(t *testing.T) {
	p := New(SideClient, false)
	key := [4]byte{1, 2, 3, 4}
	// Mask each fragment from byte 0. Splitting a pre-masked buffer would
	// use the wrong key offset on the continuation (RFC 6455 §5.3).
	one := frame(false, 0, 0x1, true, mask([]byte("he"), key))
	two := frame(true, 0, 0x0, true, mask([]byte("llo"), key))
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
		name  string
		side  Side
		allow bool
		raw   []byte
		want  error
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
	if next := p2.Feed(frame(true, 0, 0x2, false, []byte{1})); len(next) != 1 || next[0].Opcode != OpBinary {
		t.Fatalf("compressed frame stopped the parser: %+v", next)
	}
}

func TestEmptyPayloadIsNonNil(t *testing.T) {
	p := New(SideServer, false)
	ev := p.Feed(frame(true, 0, 0x1, false, nil))
	if len(ev) != 1 || ev[0].Payload == nil || ev[0].Size != 0 || ev[0].Truncated {
		t.Fatalf("%+v", ev)
	}
}

func TestNegativeMaxKeepsNothing(t *testing.T) {
	p := New(SideServer, false)
	p.SetMaxPayload(-1)
	ev := p.Feed(frame(true, 0, 0x1, false, []byte("ab")))
	if len(ev) != 1 || ev[0].Payload == nil || len(ev[0].Payload) != 0 || ev[0].Size != 2 || !ev[0].Truncated || ev[0].InvalidUTF8 {
		t.Fatalf("%+v", ev)
	}
}

func TestTruncateStillValidatesDroppedUTF8(t *testing.T) {
	p := New(SideServer, false)
	p.SetMaxPayload(1)
	ev := p.Feed(frame(true, 0, 0x1, false, []byte{'a', 0xff}))
	if len(ev) != 1 || string(ev[0].Payload) != "a" || !ev[0].Truncated || !ev[0].InvalidUTF8 {
		t.Fatalf("%+v", ev)
	}
}

func TestUTF8SplitAcrossFragments(t *testing.T) {
	p := New(SideServer, false)
	euro := []byte{0xe2, 0x82, 0xac}
	if len(p.Feed(frame(false, 0, 0x1, false, euro[:2]))) != 0 {
		t.Fatal("incomplete rune emitted")
	}
	ev := p.Feed(frame(true, 0, 0x0, false, euro[2:]))
	if len(ev) != 1 || ev[0].InvalidUTF8 || string(ev[0].Payload) != "€" || ev[0].Size != 3 {
		t.Fatalf("%+v", ev)
	}

	final := New(SideServer, false)
	bad := final.Feed(frame(true, 0, 0x1, false, euro[:2]))
	if len(bad) != 1 || !bad[0].InvalidUTF8 {
		t.Fatalf("%+v", bad)
	}

	repl := New(SideServer, false)
	ok := repl.Feed(frame(true, 0, 0x1, false, []byte{0xef, 0xbf, 0xbd}))
	if len(ok) != 1 || ok[0].InvalidUTF8 {
		t.Fatalf("U+FFFD marked invalid: %+v", ok)
	}
}

func TestFinishDropsOpenMessageAndKeepsStop(t *testing.T) {
	p := New(SideServer, false)
	if len(p.Feed(frame(false, 0, 0x1, false, []byte("hi")))) != 0 {
		t.Fatal("unfinished fragment emitted")
	}
	p.Finish()
	ev := p.Feed(frame(true, 0, 0x1, false, []byte("ok")))
	if len(ev) != 1 || string(ev[0].Payload) != "ok" {
		t.Fatalf("%+v", ev)
	}

	stopped := New(SideServer, false)
	bad := stopped.Feed(frame(true, 0, 0x0, false, []byte("a")))
	if len(bad) != 1 || !errors.Is(bad[0].Err, ErrUnexpectedContinuation) {
		t.Fatalf("%+v", bad)
	}
	stopped.Finish()
	if len(stopped.Feed(frame(true, 0, 0x1, false, []byte("ok")))) != 0 {
		t.Fatal("Finish cleared a protocol stop")
	}
}

func TestControlBetweenFragmentsAndRSV1Continuation(t *testing.T) {
	p := New(SideServer, false)
	p.SetRecordPing(true)
	if len(p.Feed(frame(false, 0, 0x1, false, []byte("he")))) != 0 {
		t.Fatal("fragment emitted early")
	}
	ping := p.Feed(frame(true, 0, 0x9, false, []byte("x")))
	if len(ping) != 1 || ping[0].Kind != KindMessage || ping[0].Opcode != OpPing || string(ping[0].Payload) != "x" {
		t.Fatalf("%+v", ping)
	}
	ev := p.Feed(frame(true, 0, 0x0, false, []byte("llo")))
	if len(ev) != 1 || string(ev[0].Payload) != "hello" || ev[0].Opcode != OpText {
		t.Fatalf("%+v", ev)
	}

	intro := New(SideServer, true)
	if len(intro.Feed(frame(false, 0, 0x1, false, []byte("a")))) != 0 {
		t.Fatal("fragment emitted early")
	}
	got := intro.Feed(frame(true, 0x40, 0x0, false, []byte("b")))
	if len(got) != 1 || !errors.Is(got[0].Err, ErrReservedBits) {
		t.Fatalf("%+v", got)
	}

	kept := New(SideServer, true)
	if len(kept.Feed(frame(false, 0x40, 0x2, false, []byte{1}))) != 0 {
		t.Fatal("compressed fragment emitted early")
	}
	msg := kept.Feed(frame(true, 0x40, 0x0, false, []byte{2}))
	if len(msg) != 1 || !msg[0].Compressed || msg[0].Opcode != OpBinary || msg[0].InvalidUTF8 || len(msg[0].Payload) != 2 {
		t.Fatalf("%+v", msg)
	}
}

func TestDataWhileOpenAndLengthErrors(t *testing.T) {
	p := New(SideServer, false)
	if len(p.Feed(frame(false, 0, 0x1, false, []byte("a")))) != 0 {
		t.Fatal("fragment emitted early")
	}
	ev := p.Feed(frame(true, 0, 0x2, false, []byte("b")))
	if len(ev) != 1 || !errors.Is(ev[0].Err, ErrUnexpectedContinuation) {
		t.Fatalf("%+v", ev)
	}
	if len(p.Feed(frame(true, 0, 0x1, false, []byte("c")))) != 0 {
		t.Fatal("continued after protocol error")
	}

	rsv2 := New(SideServer, true)
	got := rsv2.Feed(frame(true, 0x20, 0x1, false, []byte("a")))
	if len(got) != 1 || !errors.Is(got[0].Err, ErrReservedBits) {
		t.Fatalf("%+v", got)
	}

	// FIN ping whose 7-bit length is 126, with no extended-length bytes.
	early := New(SideServer, false)
	badLen := early.Feed([]byte{0x89, 126})
	if len(badLen) != 1 || !errors.Is(badLen[0].Err, ErrBadControl) {
		t.Fatalf("%+v", badLen)
	}

	wide := New(SideServer, false)
	hdr := []byte{0x81, 127, 0x80, 0, 0, 0, 0, 0, 0, 0}
	msb := wide.Feed(hdr)
	if len(msb) != 1 || !errors.Is(msb[0].Err, ErrBadControl) {
		t.Fatalf("%+v", msb)
	}
}

func TestExtendedLengthAndForeignMaskKey(t *testing.T) {
	body := make([]byte, 126)
	for i := range body {
		body[i] = 'a'
	}
	p := New(SideServer, false)
	ev := p.Feed(frame(true, 0, 0x1, false, body))
	if len(ev) != 1 || ev[0].Size != 126 || string(ev[0].Payload) != string(body) || ev[0].Truncated {
		t.Fatalf("size=%d truncated=%v len=%d", ev[0].Size, ev[0].Truncated, len(ev[0].Payload))
	}

	key := [4]byte{9, 8, 7, 6}
	masked := mask([]byte("xy"), key)
	raw := []byte{0x81, 0x82, key[0], key[1], key[2], key[3], masked[0], masked[1]}
	client := New(SideClient, false)
	got := client.Feed(raw)
	if len(got) != 1 || string(got[0].Payload) != "xy" || got[0].Size != 2 {
		t.Fatalf("%+v", got)
	}

	// 64-bit length (not the minimal form) still carries one data byte.
	wideOK := New(SideServer, false)
	wideEv := wideOK.Feed([]byte{0x81, 127, 0, 0, 0, 0, 0, 0, 0, 1, 'z'})
	if len(wideEv) != 1 || string(wideEv[0].Payload) != "z" || wideEv[0].Size != 1 {
		t.Fatalf("%+v", wideEv)
	}

	// Continuation uses its own masking key, restarted at byte 0.
	k1 := [4]byte{1, 2, 3, 4}
	k2 := [4]byte{9, 8, 7, 6}
	a := mask([]byte("he"), k1)
	b := mask([]byte("llo"), k2)
	frag := []byte{
		0x01, 0x82, k1[0], k1[1], k1[2], k1[3], a[0], a[1],
		0x80, 0x83, k2[0], k2[1], k2[2], k2[3], b[0], b[1], b[2],
	}
	parts := New(SideClient, false)
	msg := parts.Feed(frag)
	if len(msg) != 1 || string(msg[0].Payload) != "hello" || msg[0].Size != 5 {
		t.Fatalf("%+v", msg)
	}

	slow := New(SideServer, false)
	wire := frame(true, 0, 0x1, false, []byte("ok"))
	var last []Event
	for i, b := range wire {
		last = slow.Feed([]byte{b})
		if i < len(wire)-1 && len(last) != 0 {
			t.Fatalf("emitted at byte %d: %+v", i, last)
		}
	}
	if len(last) != 1 || string(last[0].Payload) != "ok" {
		t.Fatalf("%+v", last)
	}
}

func TestDataFrameAboveMaxDoesNotAllocateDeclaredLength(t *testing.T) {
	p := New(SideServer, false)
	p.SetMaxPayload(4)
	const declared = 200
	payload := bytes.Repeat([]byte{'a'}, declared)
	payload[declared-1] = 0xff
	raw := frame(true, 0, 0x1, false, payload)
	// 126-form header is 4 bytes. Keep the declared tail out of this feed.
	head := append([]byte(nil), raw[:4+6]...)
	if len(p.Feed(head)) != 0 {
		t.Fatal("partial frame emitted")
	}
	if !p.frameOn || p.msgSize != 6 || len(p.msgPayload) != 4 || p.frameRemain != declared-6 || len(p.buf) != 0 {
		t.Fatalf("streaming state on=%v size=%d kept=%d remain=%d buf=%d", p.frameOn, p.msgSize, len(p.msgPayload), p.frameRemain, len(p.buf))
	}

	ev := p.Feed(raw[4+6:])
	if len(ev) != 1 || ev[0].Size != declared || len(ev[0].Payload) != 4 || string(ev[0].Payload) != "aaaa" || !ev[0].Truncated || !ev[0].InvalidUTF8 {
		t.Fatalf("%+v", ev)
	}

	const plen = 1 << 20
	big := frame(true, 0, 0x1, false, bytes.Repeat([]byte{'b'}, plen))
	limited := New(SideServer, false)
	limited.SetMaxPayload(8)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := limited.Feed(big)
	runtime.ReadMemStats(&after)
	delta := after.TotalAlloc - before.TotalAlloc
	if delta > uint64(len(big))+256<<10 {
		t.Fatalf("allocated %d for declared payload %d", delta, plen)
	}
	if len(got) != 1 || got[0].Size != plen || len(got[0].Payload) != 8 || !got[0].Truncated || got[0].InvalidUTF8 {
		t.Fatalf("%+v", got)
	}
}

func TestProtocolErrorDropsTailInSameFeed(t *testing.T) {
	p := New(SideServer, false)
	good := frame(true, 0, 0x1, false, []byte("a"))
	bad := frame(true, 0, 0x3, false, nil)
	tail := frame(true, 0, 0x1, false, []byte("b"))
	ev := p.Feed(append(append(good, bad...), tail...))
	if len(ev) != 2 || string(ev[0].Payload) != "a" || ev[1].Kind != KindProtocol || !errors.Is(ev[1].Err, ErrUnknownOpcode) {
		t.Fatalf("%+v", ev)
	}
	if len(p.Feed(frame(true, 0, 0x1, false, []byte("c")))) != 0 {
		t.Fatal("continued after protocol error")
	}
}
