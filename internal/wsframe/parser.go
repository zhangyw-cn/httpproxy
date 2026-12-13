package wsframe

import (
	"encoding/binary"
	"errors"
	"unicode/utf8"
)

// Side is one direction of a WebSocket connection.
type Side int

const (
	// SideClient is the browser-to-server direction. Frames are masked.
	SideClient Side = iota
	// SideServer is the server-to-client direction. Frames are not masked.
	SideServer
)

// Opcode is the stored message type.
type Opcode string

const (
	OpText   Opcode = "text"
	OpBinary Opcode = "binary"
	OpPing   Opcode = "ping"
	OpPong   Opcode = "pong"
)

// Kind classifies one parser event.
type Kind int

const (
	// KindMessage is a reassembled data frame, or a ping/pong when recording is on.
	KindMessage Kind = iota
	// KindClose is a close frame. It is not a stored payload message.
	KindClose
	// KindProtocol is the first protocol error. The parser then stops.
	KindProtocol
)

// Event is one completed message, close, or protocol error.
type Event struct {
	Kind        Kind
	Opcode      Opcode
	Compressed  bool
	Payload     []byte
	Size        int64
	Truncated   bool
	InvalidUTF8 bool
	Err         error
}

var (
	ErrReservedBits           = errors.New("websocket: reserved bits set")
	ErrUnknownOpcode          = errors.New("websocket: unknown opcode")
	ErrBadControl             = errors.New("websocket: bad control frame")
	ErrClientUnmasked         = errors.New("websocket: client frame is not masked")
	ErrServerMasked           = errors.New("websocket: server frame is masked")
	ErrUnexpectedContinuation = errors.New("websocket: unexpected continuation")
)

// Parser reads one direction of RFC 6455 frames.
type Parser struct {
	side       Side
	allowRSV1  bool
	recordPing bool
	maxPayload int64
	limit      bool
	stopped    bool

	buf []byte

	msgOpen       bool
	msgOpcode     Opcode
	msgCompressed bool
	msgPayload    []byte
	msgSize       int64
	msgInvalid    bool
	utf8Tail      []byte
}

// New returns a parser for one direction. RSV1 is accepted on data frames
// only when allowRSV1 is true (permessage-deflate negotiated).
func New(side Side, allowRSV1 bool) *Parser {
	return &Parser{side: side, allowRSV1: allowRSV1}
}

// SetRecordPing stores ping and pong frames when v is true.
// The flag is read when a control frame completes.
func (p *Parser) SetRecordPing(v bool) {
	p.recordPing = v
}

// SetMaxPayload keeps at most n payload bytes. A negative n stores 0.
// Until this is called, the parser retains every payload byte.
func (p *Parser) SetMaxPayload(n int64) {
	if n < 0 {
		n = 0
	}
	p.maxPayload = n
	p.limit = true
}

// Finish drops a partial frame or an unfinished message.
// It does not clear a protocol-error stop, and it emits nothing.
func (p *Parser) Finish() {
	if p.stopped {
		return
	}
	p.buf = nil
	p.resetMessage()
}

// Feed appends in and returns every event completed by the bytes so far.
// A short tail stays buffered. After a protocol error, Feed returns nil.
func (p *Parser) Feed(in []byte) []Event {
	if p.stopped {
		return nil
	}
	if len(in) > 0 {
		p.buf = append(p.buf, in...)
	}
	var out []Event
	for {
		ev, err, needMore := p.next()
		if err != nil {
			p.stopped = true
			p.buf = nil
			p.resetMessage()
			out = append(out, Event{Kind: KindProtocol, Err: err})
			return out
		}
		if needMore {
			return out
		}
		if ev != nil {
			out = append(out, *ev)
		}
	}
}

func (p *Parser) next() (ev *Event, err error, needMore bool) {
	if len(p.buf) < 2 {
		return nil, nil, true
	}
	b0, b1 := p.buf[0], p.buf[1]
	fin := b0&0x80 != 0
	rsv := b0 & 0x70
	opcode := b0 & 0x0f
	masked := b1&0x80 != 0
	len7 := b1 & 0x7f

	// Control opcodes are 8–15. A 7-bit length of 126 or 127 is illegal
	// without waiting for the extended length that will never be valid.
	if opcode >= 0x8 && (len7 == 126 || len7 == 127) {
		return nil, ErrBadControl, false
	}
	if isControl(opcode) && !fin {
		return nil, ErrBadControl, false
	}
	if p.side == SideClient && !masked {
		return nil, ErrClientUnmasked, false
	}
	if p.side == SideServer && masked {
		return nil, ErrServerMasked, false
	}
	if !knownOpcode(opcode) {
		return nil, ErrUnknownOpcode, false
	}
	if err := p.checkReserved(rsv, opcode); err != nil {
		return nil, err, false
	}
	if err := p.checkFragment(opcode); err != nil {
		return nil, err, false
	}

	header := 2
	var plen uint64
	switch len7 {
	case 126:
		if len(p.buf) < 4 {
			return nil, nil, true
		}
		plen = uint64(binary.BigEndian.Uint16(p.buf[2:4]))
		header = 4
	case 127:
		if len(p.buf) < 10 {
			return nil, nil, true
		}
		plen = binary.BigEndian.Uint64(p.buf[2:10])
		if plen&(1<<63) != 0 {
			return nil, ErrBadControl, false
		}
		header = 10
	default:
		plen = uint64(len7)
	}
	if masked {
		header += 4
	}
	if uint64(len(p.buf)) < uint64(header)+plen {
		return nil, nil, true
	}

	payload := make([]byte, plen)
	copy(payload, p.buf[header:header+int(plen)])
	if masked {
		key := p.buf[header-4 : header]
		for i := range payload {
			payload[i] ^= key[i%4]
		}
	}
	p.consume(header + int(plen))
	return p.accept(opcode, rsv, fin, payload), nil, false
}

func (p *Parser) accept(opcode, rsv byte, fin bool, payload []byte) *Event {
	switch opcode {
	case 0x8:
		ev := p.single(KindClose, "", payload)
		return &ev
	case 0x9:
		if !p.recordPing {
			return nil
		}
		ev := p.single(KindMessage, OpPing, payload)
		return &ev
	case 0xA:
		if !p.recordPing {
			return nil
		}
		ev := p.single(KindMessage, OpPong, payload)
		return &ev
	}

	if opcode == 0x1 || opcode == 0x2 {
		p.msgOpen = true
		p.msgOpcode = OpBinary
		if opcode == 0x1 {
			p.msgOpcode = OpText
		}
		p.msgCompressed = rsv&0x40 != 0
		p.msgPayload = nil
		p.msgSize = 0
		p.msgInvalid = false
		p.utf8Tail = nil
	}
	p.noteUTF8(payload, fin)
	p.appendPayload(payload)
	if !fin {
		return nil
	}
	ev := p.emitMessage()
	return &ev
}

func (p *Parser) checkReserved(rsv, opcode byte) error {
	if rsv&0x30 != 0 {
		return ErrReservedBits
	}
	if rsv&0x40 == 0 {
		return nil
	}
	// RSV1 is allowed only on data frames, and only after permessage-deflate.
	if opcode >= 0x8 || !p.allowRSV1 {
		return ErrReservedBits
	}
	// A continuation must not turn RSV1 on when the first frame left it off.
	if opcode == 0x0 && p.msgOpen && !p.msgCompressed {
		return ErrReservedBits
	}
	return nil
}

func (p *Parser) checkFragment(opcode byte) error {
	switch opcode {
	case 0x0:
		if !p.msgOpen {
			return ErrUnexpectedContinuation
		}
	case 0x1, 0x2:
		if p.msgOpen {
			return ErrUnexpectedContinuation
		}
	}
	return nil
}

func (p *Parser) noteUTF8(data []byte, final bool) {
	if p.msgCompressed || p.msgOpcode != OpText {
		return
	}
	buf := data
	if len(p.utf8Tail) > 0 {
		merged := make([]byte, 0, len(p.utf8Tail)+len(data))
		merged = append(merged, p.utf8Tail...)
		merged = append(merged, data...)
		buf = merged
		p.utf8Tail = nil
	}
	for len(buf) > 0 {
		if !utf8.FullRune(buf) {
			if final {
				p.msgInvalid = true
				return
			}
			p.utf8Tail = append([]byte(nil), buf...)
			return
		}
		r, size := utf8.DecodeRune(buf)
		if r == utf8.RuneError && size == 1 {
			p.msgInvalid = true
		}
		buf = buf[size:]
	}
}

func (p *Parser) appendPayload(data []byte) {
	p.msgSize += int64(len(data))
	if len(data) == 0 {
		return
	}
	if !p.limit {
		p.msgPayload = append(p.msgPayload, data...)
		return
	}
	room := p.maxPayload - int64(len(p.msgPayload))
	if room <= 0 {
		return
	}
	if int64(len(data)) > room {
		data = data[:int(room)]
	}
	p.msgPayload = append(p.msgPayload, data...)
}

func (p *Parser) emitMessage() Event {
	payload := p.msgPayload
	if payload == nil {
		payload = []byte{}
	}
	ev := Event{
		Kind:        KindMessage,
		Opcode:      p.msgOpcode,
		Compressed:  p.msgCompressed,
		Payload:     payload,
		Size:        p.msgSize,
		Truncated:   p.limit && p.msgSize > int64(len(payload)),
		InvalidUTF8: p.msgInvalid,
	}
	p.resetMessage()
	return ev
}

func (p *Parser) single(kind Kind, op Opcode, data []byte) Event {
	size := int64(len(data))
	payload := data
	truncated := false
	if payload == nil {
		payload = []byte{}
	}
	if p.limit && size > p.maxPayload {
		truncated = true
		if p.maxPayload <= 0 {
			payload = []byte{}
		} else {
			payload = append([]byte{}, data[:int(p.maxPayload)]...)
		}
	}
	return Event{
		Kind:      kind,
		Opcode:    op,
		Payload:   payload,
		Size:      size,
		Truncated: truncated,
	}
}

func (p *Parser) resetMessage() {
	p.msgOpen = false
	p.msgOpcode = ""
	p.msgCompressed = false
	p.msgPayload = nil
	p.msgSize = 0
	p.msgInvalid = false
	p.utf8Tail = nil
}

func (p *Parser) consume(n int) {
	if n >= len(p.buf) {
		p.buf = nil
		return
	}
	p.buf = append([]byte(nil), p.buf[n:]...)
}

func knownOpcode(opcode byte) bool {
	switch opcode {
	case 0x0, 0x1, 0x2, 0x8, 0x9, 0xA:
		return true
	default:
		return false
	}
}

func isControl(opcode byte) bool {
	return opcode == 0x8 || opcode == 0x9 || opcode == 0xA
}
