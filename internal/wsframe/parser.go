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
	off int

	// A data frame whose header is already consumed. Payload bytes are taken
	// from buf as they arrive so a declared length above maxPayload is not
	// allocated up front.
	frameOn     bool
	frameFIN    bool
	frameMasked bool
	frameKey    [4]byte
	frameOff    int
	frameRemain uint64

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
	p.off = 0
	p.frameOn = false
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
			p.off = 0
			p.frameOn = false
			p.resetMessage()
			out = append(out, Event{Kind: KindProtocol, Err: err})
			return out
		}
		if needMore {
			p.compact()
			return out
		}
		if ev != nil {
			out = append(out, *ev)
		}
	}
}

func (p *Parser) next() (ev *Event, err error, needMore bool) {
	if p.frameOn {
		return p.pullData()
	}
	buf := p.pending()
	if len(buf) < 2 {
		return nil, nil, true
	}
	b0, b1 := buf[0], buf[1]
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
		if len(buf) < 4 {
			return nil, nil, true
		}
		plen = uint64(binary.BigEndian.Uint16(buf[2:4]))
		header = 4
	case 127:
		if len(buf) < 10 {
			return nil, nil, true
		}
		plen = binary.BigEndian.Uint64(buf[2:10])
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
	if len(buf) < header {
		return nil, nil, true
	}

	// Control payloads are at most 125 bytes. Data frames are read as the
	// bytes arrive and keep at most maxPayload of them.
	if isControl(opcode) {
		if uint64(len(buf)) < uint64(header)+plen {
			return nil, nil, true
		}
		payload := make([]byte, plen)
		copy(payload, buf[header:header+int(plen)])
		if masked {
			key := buf[header-4 : header]
			for i := range payload {
				payload[i] ^= key[i%4]
			}
		}
		p.consume(header + int(plen))
		return p.acceptControl(opcode, payload), nil, false
	}

	var key [4]byte
	if masked {
		copy(key[:], buf[header-4:header])
	}
	p.consume(header)
	p.frameOn = true
	p.frameFIN = fin
	p.frameMasked = masked
	p.frameKey = key
	p.frameOff = 0
	p.frameRemain = plen
	p.startDataMessage(opcode, rsv)
	return p.pullData()
}

func (p *Parser) pullData() (*Event, error, bool) {
	if p.frameRemain == 0 {
		p.noteUTF8(nil, p.frameFIN)
		return p.endData()
	}
	buf := p.pending()
	if len(buf) == 0 {
		return nil, nil, true
	}
	n := len(buf)
	if uint64(n) > p.frameRemain {
		n = int(p.frameRemain)
	}
	chunk := buf[:n]
	if p.frameMasked {
		off := p.frameOff
		for i := 0; i < n; i++ {
			chunk[i] ^= p.frameKey[off]
			off++
			if off == 4 {
				off = 0
			}
		}
		p.frameOff = off
	}
	p.frameRemain -= uint64(n)
	p.noteUTF8(chunk, p.frameRemain == 0 && p.frameFIN)
	p.appendPayload(chunk)
	p.consume(n)
	if p.frameRemain > 0 {
		return nil, nil, true
	}
	return p.endData()
}

func (p *Parser) endData() (*Event, error, bool) {
	p.frameOn = false
	if !p.frameFIN {
		return nil, nil, false
	}
	ev := p.emitMessage()
	return &ev, nil, false
}

func (p *Parser) startDataMessage(opcode, rsv byte) {
	if opcode != 0x1 && opcode != 0x2 {
		return
	}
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

func (p *Parser) acceptControl(opcode byte, payload []byte) *Event {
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
	default:
		return nil
	}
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

func (p *Parser) pending() []byte {
	if p.off >= len(p.buf) {
		return nil
	}
	return p.buf[p.off:]
}

func (p *Parser) consume(n int) {
	p.off += n
	if p.off >= len(p.buf) {
		p.buf = nil
		p.off = 0
	}
}

// compact drops bytes already consumed so a short tail cannot retain a large frame.
func (p *Parser) compact() {
	if p.off <= 0 {
		return
	}
	if p.off >= len(p.buf) {
		p.buf = nil
		p.off = 0
		return
	}
	p.buf = append([]byte(nil), p.buf[p.off:]...)
	p.off = 0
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
