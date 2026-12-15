package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/zhangyw-cn/httpproxy/internal/flow"
	"github.com/zhangyw-cn/httpproxy/internal/mock"
)

// SetMock stores the program used for later requests. A nil program stores
// mock.Empty(). The profile name is left unchanged. The program is not
// applied to an in-flight request.
func (p *Proxy) SetMock(prog *mock.Program) {
	if prog == nil {
		prog = mock.Empty()
	}
	p.mu.Lock()
	p.mockProg = prog
	p.mu.Unlock()
}

// SetMockProfileName stores the profile name recorded on flows that match a
// rule. It does not change the program. Prefer SetMockProfile when the name
// and program are installed together.
func (p *Proxy) SetMockProfileName(name string) {
	p.mu.Lock()
	p.mockName = name
	p.mu.Unlock()
}

// SetMockProfile stores the profile name and program under one lock. A request
// cannot snapshot the new name with the previous program. A nil program stores
// mock.Empty(). An in-flight request keeps the snapshot taken with its headers.
func (p *Proxy) SetMockProfile(name string, prog *mock.Program) {
	if prog == nil {
		prog = mock.Empty()
	}
	p.mu.Lock()
	p.mockName = name
	p.mockProg = prog
	p.mu.Unlock()
}

func (p *Proxy) mockProgram() *mock.Program {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mockProg
}

func (p *Proxy) mockSnapshot() (*mock.Program, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mockProg, p.mockName
}

func (p *Proxy) considerMock(req *http.Request, skip bool) (mock.Outcome, string, error) {
	if skip {
		return mock.Outcome{}, "", nil
	}
	return p.mockDecision(req)
}

func mockReturn(out mock.Outcome) bool { return out.Kind == mock.KindReturn }

func mockForward(out mock.Outcome) bool { return out.Kind == mock.KindForward }

// mockDecision snapshots the program and chooses what to do with req.
// A body is buffered only when a rule needs it, or when the chosen action is
// return or forward. KindPass leaves an unread body on req.
func (p *Proxy) mockDecision(req *http.Request) (mock.Outcome, string, error) {
	prog, name := p.mockSnapshot()
	if prog == nil || prog.RuleCount() == 0 {
		return mock.Outcome{}, name, nil
	}
	mreq := mockRequest(req)
	out, err := prog.Eval(mreq)
	buffered := false
	var body []byte
	if errors.Is(err, mock.ErrNeedBody) {
		body, err = readMockBody(req.Body)
		if err != nil {
			unreadMockBody(req, body)
			return out, name, err
		}
		buffered = true
		mreq.Body = body
		mreq.BodyKnown = true
		out, err = prog.Eval(mreq)
	}
	if err != nil {
		if buffered {
			unreadMockBody(req, body)
		}
		return out, name, err
	}
	if out.Kind == mock.KindPass {
		if buffered {
			restoreRequestBody(req, body)
		}
		return out, name, nil
	}
	if !buffered {
		body, err = readMockBody(req.Body)
		if err != nil {
			unreadMockBody(req, body)
			return out, name, err
		}
	}
	// The original bytes stay readable for capture and for a forward that
	// does not replace the body. The clone applies a replacement later.
	restoreRequestBody(req, body)
	return out, name, nil
}

func mockRequest(req *http.Request) mock.Request {
	m := mock.Request{Method: req.Method, Header: req.Header}
	if req.URL != nil {
		m.HTTPS = req.URL.Scheme == "https"
		m.Authority = req.URL.Host
		m.Path = req.URL.RequestURI()
	}
	return m
}

func readMockBody(body io.Reader) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	buf, err := io.ReadAll(io.LimitReader(body, mock.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) > mock.MaxBytes {
		// Keep the prefix. The caller records it; the capture limit truncates storage.
		return buf, &mock.RuntimeError{Msg: "body exceeds " + strconv.Itoa(mock.MaxBytes) + " bytes"}
	}
	return buf, nil
}

// unreadMockBody puts prefix back in front of the unread remainder of req.Body.
// A failed mock still needs those bytes for the capture tee, and must not dial.
func unreadMockBody(req *http.Request, prefix []byte) {
	if req == nil || len(prefix) == 0 {
		return
	}
	rest := req.Body
	if rest == nil {
		req.Body = io.NopCloser(bytes.NewReader(prefix))
		return
	}
	req.Body = struct {
		io.Reader
		io.Closer
	}{Reader: io.MultiReader(bytes.NewReader(prefix), rest), Closer: rest}
}

func restoreRequestBody(req *http.Request, body []byte) {
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	req.TransferEncoding = nil
}

func forwardRequest(req *http.Request, out mock.Outcome) (*http.Request, error) {
	clone := req.Clone(req.Context())
	if clone.Header == nil {
		clone.Header = make(http.Header)
	}
	if out.Method != "" {
		clone.Method = out.Method
	}
	if out.Path != "" {
		if clone.URL == nil {
			return nil, forwardPathError(out.Path)
		}
		if err := applyForwardPath(clone.URL, out.Path); err != nil {
			return nil, err
		}
	}
	for _, op := range out.ReqHeaders {
		if op.Value == "" {
			clone.Header.Del(op.Name)
		} else {
			clone.Header.Set(op.Name, op.Value)
		}
	}
	if out.ReqBodySet {
		clone.Body = io.NopCloser(bytes.NewReader(out.ReqBody))
		clone.ContentLength = int64(len(out.ReqBody))
		clone.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(out.ReqBody)), nil
		}
		clone.Header.Set("Content-Length", strconv.FormatInt(clone.ContentLength, 10))
		clone.TransferEncoding = nil
	}
	return clone, nil
}

// applyForwardPath installs raw on u. raw is split on the first '?': the path
// is parsed, and the raw query is stored for the upstream request line. A
// space is percent-encoded so the parse can succeed and the request stays one
// token. A path that still cannot be applied is a runtime error; the caller
// must not dial.
func applyForwardPath(u *url.URL, raw string) error {
	if !strings.HasPrefix(raw, "/") {
		return &mock.RuntimeError{Msg: "path must start with /"}
	}
	pathPart, queryPart, hasQuery := strings.Cut(raw, "?")
	parsed, err := url.ParseRequestURI(strings.ReplaceAll(pathPart, " ", "%20"))
	if err != nil || parsed.Opaque != "" || !strings.HasPrefix(parsed.Path, "/") {
		return &mock.RuntimeError{Msg: "path is invalid"}
	}
	queryPart = strings.ReplaceAll(queryPart, " ", "%20")
	if strings.IndexFunc(queryPart, isRequestLineControl) >= 0 {
		return &mock.RuntimeError{Msg: "path is invalid"}
	}
	u.Opaque = ""
	u.Path = parsed.Path
	u.RawPath = parsed.RawPath
	u.RawQuery = queryPart
	u.ForceQuery = hasQuery && queryPart == ""
	return nil
}

func forwardPathError(raw string) error {
	if !strings.HasPrefix(raw, "/") {
		return &mock.RuntimeError{Msg: "path must start with /"}
	}
	return &mock.RuntimeError{Msg: "path is invalid"}
}

func isRequestLineControl(r rune) bool {
	return r < 0x20 || r == 0x7f
}

func applyMockResponse(resp *http.Response, out mock.Outcome) (mock.RespChange, error) {
	ch, err := out.ApplyResponse(resp.StatusCode, resp.Header, nil, false)
	if err == nil {
		return ch, nil
	}
	if !errors.Is(err, mock.ErrNeedResp) {
		return mock.RespChange{}, err
	}
	buf, readErr := readMockBody(resp.Body)
	if readErr != nil {
		return mock.RespChange{}, readErr
	}
	ch, err = out.ApplyResponse(resp.StatusCode, resp.Header, buf, true)
	if err != nil {
		return mock.RespChange{}, err
	}
	if !ch.BodySet {
		old := resp.Body
		resp.Body = io.NopCloser(bytes.NewReader(buf))
		resp.ContentLength = int64(len(buf))
		resp.TransferEncoding = nil
		if resp.Header != nil {
			resp.Header.Del("Transfer-Encoding")
		}
		_ = old.Close()
	}
	return ch, nil
}

func applyRespChange(resp *http.Response, ch mock.RespChange) {
	if ch.StatusSet {
		resp.StatusCode = ch.Status
		resp.Status = fmt.Sprintf("%d %s", ch.Status, http.StatusText(ch.Status))
	}
	if resp.Header == nil {
		resp.Header = make(http.Header)
	}
	for _, op := range ch.Headers {
		if op.Value == "" {
			resp.Header.Del(op.Name)
		} else {
			resp.Header.Set(op.Name, op.Value)
		}
	}
	if ch.BodySet {
		old := resp.Body
		resp.Body = io.NopCloser(bytes.NewReader(ch.Body))
		resp.ContentLength = int64(len(ch.Body))
		resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		resp.TransferEncoding = nil
		resp.Header.Del("Transfer-Encoding")
		// The new body is not the gzip / hash the upstream validators describe.
		// A response header the rule already set is left as written.
		for _, name := range []string{"Content-Encoding", "ETag", "Content-MD5"} {
			if !responseSetsHeader(ch.Headers, name) {
				resp.Header.Del(name)
			}
		}
		if old != nil {
			_ = old.Close()
		}
	}
}

// responseSetsHeader reports whether the last change to name assigns a value.
// An empty value deletes the header and does not count as set.
func responseSetsHeader(headers []mock.HeaderOp, name string) bool {
	set := false
	for _, op := range headers {
		if strings.EqualFold(op.Name, name) {
			set = op.Value != ""
		}
	}
	return set
}

func requestDirective(out mock.Outcome) bool {
	return out.Method != "" || out.Path != "" || out.ReqBodySet || len(out.ReqHeaders) > 0
}

func responseDirective(ch mock.RespChange) bool {
	return ch.StatusSet || ch.BodySet || len(ch.Headers) > 0
}

func mockUpstreamWanted(out mock.Outcome, ch mock.RespChange) bool {
	return requestDirective(out) || responseDirective(ch)
}

func mockUpstreamOnError(out mock.Outcome, err error) bool {
	if requestDirective(out) {
		return true
	}
	var re *mock.RuntimeError
	return errors.As(err, &re) && strings.HasPrefix(re.Msg, "body exceeds ")
}

func mockUpstreamOf(sent *http.Request, out mock.Outcome, status int) *flow.MockUpstream {
	headers := make([]flow.Header, 0, len(out.ReqHeaders))
	for _, op := range out.ReqHeaders {
		headers = append(headers, flow.Header{Name: op.Name, Value: op.Value})
	}
	path := ""
	if sent != nil && sent.URL != nil {
		path = sent.URL.RequestURI()
	}
	method := ""
	if sent != nil {
		method = sent.Method
	}
	return &flow.MockUpstream{
		Method:     method,
		Path:       path,
		Headers:    headers,
		StatusCode: status,
	}
}

func noteMock(f *flow.Flow, out mock.Outcome, profile string) {
	if out.Rule == "" {
		return
	}
	f.MockRule = out.Rule
	f.MockProfile = profile
}

func mockFailureText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func mockReturnResponse(out mock.Outcome) *http.Response {
	header := make(http.Header)
	for _, op := range out.Headers {
		if op.Value == "" {
			continue
		}
		header.Set(op.Name, op.Value)
	}
	body := out.Body
	if body == nil {
		body = []byte{}
	}
	status := out.Status
	if status == 0 {
		status = http.StatusOK
	}
	header.Set("Content-Length", strconv.Itoa(len(body)))
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func (p *Proxy) attachHosts(req *http.Request, f *flow.Flow) {
	if addr, profile, ok := p.hostsForURL(req.URL); ok {
		f.UpstreamAddr = addr
		f.HostsProfile = profile
	}
}

func (p *Proxy) writeMockError(conn net.Conn, req *http.Request, scheme, host string, record bool, out mock.Outcome, profile string, err error) {
	text := mockFailureText(err)
	writeResponse(conn, http.StatusBadGateway, text+"\n")
	if !record {
		return
	}
	f := clientFlow(req, scheme, host, fmt.Sprintf("%d.%d", req.ProtoMajor, req.ProtoMinor), conn.RemoteAddr())
	f.StatusCode = http.StatusBadGateway
	f.Error = text
	noteMock(&f, out, profile)
	p.attachHosts(req, &f)
	rec, _ := p.startFlow(req, &f)
	// startFlow tees the original client body. Read it so the flow keeps a
	// capture-limited copy. Nothing here is forwarded upstream.
	discardRequestBody(req)
	p.finishRecord(rec, nil, nil)
}

func discardRequestBody(req *http.Request) {
	if req == nil || req.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
}

func (p *Proxy) serveMockReturn(conn net.Conn, req *http.Request, scheme, host string, record, clientClose bool, out mock.Outcome, profile string) bool {
	resp := mockReturnResponse(out)
	if !record {
		closeAfter := normalizeForHTTP1Client(resp, req, clientClose)
		writeErr := resp.Write(conn)
		_ = resp.Body.Close()
		return writeErr == nil && !closeAfter
	}
	f := clientFlow(req, scheme, host, fmt.Sprintf("%d.%d", req.ProtoMajor, req.ProtoMinor), conn.RemoteAddr())
	f.StatusCode = resp.StatusCode
	noteMock(&f, out, profile)
	p.attachHosts(req, &f)
	rec, limit := p.startFlow(req, &f)
	discardRequestBody(req)
	respCapture := p.openBodyCapture(limit)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{Reader: io.TeeReader(resp.Body, respCapture), Closer: resp.Body}
	closeAfter := normalizeForHTTP1Client(resp, req, clientClose)
	f.RespHeaders = copyHeaders(resp.Header)
	writeErr := resp.Write(conn)
	if writeErr != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		f.Error = writeErr.Error()
	}
	_ = resp.Body.Close()
	resp.Body = http.NoBody
	p.finishRecord(rec, resp.Header, respCapture)
	return writeErr == nil && !closeAfter
}

func (p *Proxy) writeMockErrorHTTP2(w http.ResponseWriter, req *http.Request, host string, record bool, out mock.Outcome, profile string, err error) {
	text := mockFailureText(err)
	http.Error(w, text, http.StatusBadGateway)
	if !record {
		return
	}
	f := clientFlow(req, "https", host, "2", remoteAddr(req.RemoteAddr))
	f.StatusCode = http.StatusBadGateway
	f.Error = text
	noteMock(&f, out, profile)
	p.attachHosts(req, &f)
	rec, _ := p.startFlow(req, &f)
	discardRequestBody(req)
	p.finishRecord(rec, nil, nil)
}

func (p *Proxy) serveMockReturnHTTP2(w http.ResponseWriter, req *http.Request, host string, record bool, out mock.Outcome, profile string) {
	resp := mockReturnResponse(out)
	if !record {
		copyResponseHeaders(w, resp.Header)
		w.WriteHeader(resp.StatusCode)
		_ = copyAndFlush(w, resp.Body)
		_ = resp.Body.Close()
		return
	}
	f := clientFlow(req, "https", host, "2", remoteAddr(req.RemoteAddr))
	f.StatusCode = resp.StatusCode
	noteMock(&f, out, profile)
	p.attachHosts(req, &f)
	rec, limit := p.startFlow(req, &f)
	discardRequestBody(req)
	respCapture := p.openBodyCapture(limit)
	f.RespHeaders = copyHeaders(resp.Header)
	copyResponseHeaders(w, resp.Header)
	w.WriteHeader(resp.StatusCode)
	writeErr := copyAndFlush(w, io.TeeReader(resp.Body, respCapture))
	if writeErr != nil {
		f.Error = writeErr.Error()
	}
	_ = resp.Body.Close()
	p.finishRecord(rec, resp.Header, respCapture)
}

func clientFlow(req *http.Request, scheme, host, version string, addr net.Addr) flow.Flow {
	path := ""
	if req.URL != nil {
		path = req.URL.RequestURI()
	}
	client := ""
	if addr != nil {
		client = addr.String()
	}
	return flow.Flow{
		ID:          uuid.NewString(),
		Scheme:      scheme,
		Method:      req.Method,
		Host:        host,
		Path:        path,
		HTTPVersion: version,
		StartedAt:   time.Now(),
		ClientAddr:  client,
	}
}

func remoteAddr(addr string) net.Addr {
	return stringAddr(addr)
}

type stringAddr string

func (s stringAddr) Network() string { return "tcp" }
func (s stringAddr) String() string  { return string(s) }

func (p *Proxy) failMockUpstream(conn io.Writer, http2 http.ResponseWriter, rec *flowRecord, f *flow.Flow, sent *http.Request, out mock.Outcome, status int, err error) {
	text := mockFailureText(err)
	if http2 != nil {
		http.Error(http2, text, http.StatusBadGateway)
	} else if conn != nil {
		writeResponse(conn, http.StatusBadGateway, text+"\n")
	}
	if rec == nil || f == nil {
		return
	}
	f.StatusCode = http.StatusBadGateway
	f.Error = text
	if mockUpstreamOnError(out, err) {
		f.MockUpstream = mockUpstreamOf(sent, out, status)
	}
	p.finishRecord(rec, nil, nil)
}
