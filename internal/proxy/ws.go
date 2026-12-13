package proxy

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhangyw-cn/httpproxy/internal/flow"
	"github.com/zhangyw-cn/httpproxy/internal/wsframe"
)

// WSRecorder stores one WebSocket message on a flow.
type WSRecorder interface {
	AppendWS(id string, msg flow.WSMessage) (seq int64, ok bool)
}

// SetWSRecorder installs the recorder used by open WebSocket tunnels.
// A nil recorder forwards bytes without parsing them.
func (p *Proxy) SetWSRecorder(r WSRecorder) {
	p.mu.Lock()
	p.wsRec = r
	p.mu.Unlock()
}

// SetRecordPing controls whether later tunnel parsers keep ping and pong frames.
func (p *Proxy) SetRecordPing(v bool) {
	p.mu.Lock()
	p.recordPing = v
	p.mu.Unlock()
}

func (p *Proxy) wsRecorder() WSRecorder {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wsRec
}

func (p *Proxy) wsRecordPing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.recordPing
}

// allowDeflate reports whether the handshake negotiated permessage-deflate.
func allowDeflate(h http.Header) bool {
	if h == nil {
		return false
	}
	for _, value := range h.Values("Sec-WebSocket-Extensions") {
		for _, part := range strings.Split(value, ",") {
			name := part
			if i := strings.IndexByte(name, ';'); i >= 0 {
				name = name[:i]
			}
			if strings.EqualFold(strings.TrimSpace(name), "permessage-deflate") {
				return true
			}
		}
	}
	return false
}

// noteWS keeps the first tunnel error and publishes the still-open flow.
func (p *Proxy) noteWS(rec *flowRecord, text string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	if rec.f.Error == "" {
		rec.f.Error = text
	}
	rec.mu.Unlock()
	p.publishOpen(rec)
}

// copyWS writes each read to dst before parsing it. A nil record is forwarded
// and not parsed. quiet, once set, suppresses errors caused by our own close.
func (p *Proxy) copyWS(dst io.Writer, src io.Reader, parser *wsframe.Parser, rec *flowRecord, dir flow.WSDirection, quiet *atomic.Bool) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if werr := writeFull(dst, buf[:n]); werr != nil {
				p.noteCopyErr(rec, werr, quiet)
				return
			}
			if rec != nil {
				p.recordWSChunk(parser, rec, dir, buf[:n])
			}
		}
		if err != nil {
			p.noteCopyErr(rec, err, quiet)
			return
		}
	}
}

func (p *Proxy) noteCopyErr(rec *flowRecord, err error, quiet *atomic.Bool) {
	if rec == nil || err == nil || errors.Is(err, io.EOF) {
		return
	}
	if quiet != nil && quiet.Load() {
		return
	}
	p.noteWS(rec, err.Error())
}

func (p *Proxy) recordWSChunk(parser *wsframe.Parser, rec *flowRecord, dir flow.WSDirection, chunk []byte) {
	if rec == nil || parser == nil {
		return
	}
	recorder := p.wsRecorder()
	if recorder == nil {
		return
	}
	parser.SetRecordPing(p.wsRecordPing())
	parser.SetMaxPayload(p.maxBodyLimit())
	for _, ev := range parser.Feed(chunk) {
		switch ev.Kind {
		case wsframe.KindMessage:
			payload := make([]byte, len(ev.Payload))
			copy(payload, ev.Payload)
			if ev.InvalidUTF8 {
				p.noteWS(rec, "invalid UTF-8 in text frame")
			}
			rec.mu.Lock()
			id := rec.f.ID
			rec.mu.Unlock()
			recorder.AppendWS(id, flow.WSMessage{
				Direction:  dir,
				Opcode:     flow.WSOpcode(ev.Opcode),
				Compressed: ev.Compressed,
				Size:       ev.Size,
				Truncated:  ev.Truncated,
				Time:       time.Now().UTC(),
				Payload:    payload,
			})
		case wsframe.KindProtocol:
			if ev.Err != nil {
				p.noteWS(rec, ev.Err.Error())
			}
		case wsframe.KindClose:
		}
	}
}

func writeFull(dst io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := dst.Write(b)
		b = b[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
