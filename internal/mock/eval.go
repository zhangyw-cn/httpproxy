package mock

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Request is one client request. Method, Authority, and Path are the
// original values. Path includes the query. Header names are matched
// without case. BodyKnown is false until the body has been read.
type Request struct {
	HTTPS     bool
	Method    string
	Authority string
	Path      string
	Header    http.Header
	Body      []byte
	BodyKnown bool
}

// Kind is what Eval decided to do with a request.
type Kind int

const (
	// KindPass forwards the request unchanged.
	KindPass Kind = iota
	// KindReturn writes the outcome to the client and does not dial.
	KindReturn
	// KindForward applies request edits, dials, then ApplyResponse.
	KindForward
)

// HeaderOp sets or deletes one header. An empty Value deletes it.
type HeaderOp struct {
	Name, Value string
}

// Outcome is the decision for one request. needResp and the fields below
// it are for ApplyResponse.
type Outcome struct {
	Kind       Kind
	Rule       string
	Status     int
	Headers    []HeaderOp
	Body       []byte
	Method     string
	Path       string
	ReqHeaders []HeaderOp
	ReqBody    []byte
	ReqBodySet bool
	needResp   bool
	resp       *block
	bind       scope
}

// RespChange is the part of an upstream response a forward rule replaces.
type RespChange struct {
	StatusSet bool
	Status    int
	Headers   []HeaderOp
	BodySet   bool
	Body      []byte
}

// ErrNeedBody means Eval must run again with the request body.
var ErrNeedBody = errors.New("mock: need request body")

// ErrNeedResp means ApplyResponse must run again with the upstream body.
var ErrNeedResp = errors.New("mock: need response body")

// RuntimeError is a rule that matched and then failed while running.
type RuntimeError struct {
	Msg string
}

func (e *RuntimeError) Error() string {
	return "mock rule failed: " + e.Msg
}

type getter func(string) (string, error)

// scope is the original client request plus, during ApplyResponse, the
// upstream status and body.
type scope struct {
	method, path, host string
	query              url.Values
	queryErr           error
	header             http.Header
	body               []byte
	bodyKnown          bool
	caps               map[string]string
	inResp             bool
	status             int
	resp               []byte
	respKnown          bool
}

// HostMayMatch reports whether any rule host matches authority. Method and
// path are ignored. An omitted pattern port matches 80, 443, and an
// authority that has no port. An explicit pattern port matches only that port.
func (p *Program) HostMayMatch(authority string) bool {
	if p == nil {
		return false
	}
	host, port, known := splitAuthority(authority)
	for i := range p.rules {
		if hostMatch(p.rules[i].host, host, port, known) {
			return true
		}
	}
	return false
}

// Eval selects the first rule whose method, host, and path match and runs
// one branch. A matched rule whose conditions all fail does not fall through.
func (p *Program) Eval(req Request) (Outcome, error) {
	if p == nil {
		return Outcome{}, nil
	}
	host, port, known := splitAuthority(req.Authority)
	for i := range p.rules {
		rl := &p.rules[i]
		if !methodMatch(rl.method, req.Method) || !hostMatch(rl.host, host, port, known) {
			continue
		}
		caps, ok := matchPath(rl.path, req.Path)
		if !ok {
			continue
		}
		qv, qerr := queryValues(req.Path)
		sc := &scope{
			method:    req.Method,
			path:      req.Path,
			host:      host,
			query:     qv,
			queryErr:  qerr,
			header:    req.Header,
			body:      req.Body,
			bodyKnown: req.BodyKnown,
			caps:      caps,
		}
		name := ruleName(rl)
		if !req.BodyKnown && condsUse(rl.branches, "body") {
			return Outcome{Rule: name}, ErrNeedBody
		}
		br, ok, err := pickBranch(rl.branches, false, sc.get)
		if err != nil {
			return Outcome{Rule: name}, err
		}
		if !ok {
			return Outcome{}, nil
		}
		if br.ret != nil {
			return finishReturn(name, br.ret, sc)
		}
		if br.fwd != nil {
			return finishForward(name, br.fwd, sc)
		}
		return Outcome{}, nil
	}
	return Outcome{}, nil
}

// ApplyResponse applies the stored response block. KindPass and KindReturn
// change nothing. A forward whose response conditions all fail keeps the
// upstream response. header is that upstream response; $header still reads
// the client request stored on the outcome.
func (o Outcome) ApplyResponse(status int, header http.Header, body []byte, bodyKnown bool) (RespChange, error) {
	if o.Kind != KindForward || o.resp == nil {
		return RespChange{}, nil
	}
	sc := o.bind
	sc.inResp = true
	sc.status = status
	sc.resp = body
	sc.respKnown = bodyKnown
	blk, err := winningResp(o.resp, &sc)
	if err != nil || blk == nil {
		return RespChange{}, err
	}
	if !bodyKnown && (blk.body != nil || blockUses(blk, "resp")) {
		return RespChange{}, ErrNeedResp
	}
	rendered, err := renderBlock(blk, false, sc.get)
	if err != nil {
		return RespChange{}, err
	}
	return RespChange{
		StatusSet: rendered.statusSet,
		Status:    rendered.status,
		Headers:   rendered.headers,
		BodySet:   rendered.bodySet,
		Body:      rendered.body,
	}, nil
}

func ruleName(rl *rule) string {
	return rl.method + " " + rl.host + rl.path
}

func finishReturn(name string, blk *block, sc *scope) (Outcome, error) {
	out := Outcome{Kind: KindReturn, Rule: name}
	rendered, err := renderBlock(blk, true, sc.get)
	if err != nil {
		return out, err
	}
	out.Status = rendered.status
	out.Headers = rendered.headers
	out.Body = rendered.body
	return out, nil
}

func finishForward(name string, fwd *forward, sc *scope) (Outcome, error) {
	out := Outcome{Kind: KindForward, Rule: name, bind: *sc}
	if fwd == nil {
		return out, nil
	}
	out.resp = fwd.resp
	out.needResp = responseNeeds(fwd.resp)
	if fwd.req != nil {
		if fwd.req.method != nil {
			method, err := expandValue(fwd.req.method, sc.get)
			if err != nil {
				return out, err
			}
			if !lettersOnly(method) {
				return out, &RuntimeError{Msg: "method is invalid"}
			}
			out.Method = method
		}
		if fwd.req.path != nil {
			path, err := expandValue(fwd.req.path, sc.get)
			if err != nil {
				return out, err
			}
			if !strings.HasPrefix(path, "/") {
				return out, &RuntimeError{Msg: "path must start with /"}
			}
			out.Path = path
		}
		headers, err := renderHeaders(fwd.req.headers, sc.get)
		if err != nil {
			return out, err
		}
		if fwd.req.body != nil {
			body, isJSON, err := renderBody(fwd.req.body, sc.get)
			if err != nil {
				return out, err
			}
			out.ReqBody = body
			out.ReqBodySet = true
			if isJSON && !hasContentType(fwd.req.headers) {
				headers = append(headers, HeaderOp{Name: "Content-Type", Value: "application/json"})
			}
		}
		out.ReqHeaders = headers
	}
	if !sc.bodyKnown && blockUses(fwd.resp, "body") {
		return out, ErrNeedBody
	}
	return out, nil
}

func winningResp(blk *block, sc *scope) (*block, error) {
	if blk == nil {
		return nil, nil
	}
	if len(blk.ifs) == 0 {
		return blk, nil
	}
	br, ok, err := pickBranch(blk.ifs, true, sc.get)
	if err != nil || !ok {
		return nil, err
	}
	return br.ret, nil
}

func responseNeeds(blk *block) bool {
	if blk == nil {
		return false
	}
	if blk.body != nil || blockUses(blk, "resp") {
		return true
	}
	for _, br := range blk.ifs {
		if br.ret != nil && br.ret.body != nil {
			return true
		}
	}
	return false
}

type rendered struct {
	status    int
	statusSet bool
	headers   []HeaderOp
	body      []byte
	bodySet   bool
}

func renderBlock(blk *block, asReturn bool, get getter) (rendered, error) {
	var out rendered
	if blk == nil {
		if asReturn {
			out.status = 200
			out.statusSet = true
		}
		return out, nil
	}
	if asReturn {
		out.status = blk.status
		if out.status == 0 {
			out.status = 200
		}
		out.statusSet = true
	} else if blk.status != 0 {
		out.status = blk.status
		out.statusSet = true
	}
	headers, err := renderHeaders(blk.headers, get)
	if err != nil {
		return rendered{}, err
	}
	if blk.body != nil {
		body, isJSON, err := renderBody(blk.body, get)
		if err != nil {
			return rendered{}, err
		}
		out.body = body
		out.bodySet = true
		if isJSON && !hasContentType(blk.headers) {
			headers = append(headers, HeaderOp{Name: "Content-Type", Value: "application/json"})
		}
	}
	out.headers = headers
	return out, nil
}

func renderHeaders(ops []headerOp, get getter) ([]HeaderOp, error) {
	if len(ops) == 0 {
		return nil, nil
	}
	out := make([]HeaderOp, 0, len(ops))
	pos := make(map[string]int, len(ops))
	for _, op := range ops {
		val, err := expandValue(op.value, get)
		if err != nil {
			return nil, err
		}
		item := HeaderOp{Name: op.name, Value: val}
		key := strings.ToLower(op.name)
		if i, ok := pos[key]; ok {
			out[i] = item
			continue
		}
		pos[key] = len(out)
		out = append(out, item)
	}
	return out, nil
}

func hasContentType(ops []headerOp) bool {
	for _, op := range ops {
		if strings.EqualFold(op.name, "Content-Type") {
			return true
		}
	}
	return false
}

func renderBody(tpl *bodyTpl, get getter) ([]byte, bool, error) {
	if tpl == nil {
		return nil, false, nil
	}
	if tpl.tree == nil {
		text, err := expandValue(tpl.raw, get)
		if err != nil {
			return nil, false, err
		}
		return []byte(text), false, nil
	}
	root := cloneOrdered(tpl.tree)
	if err := interpOrdered(root, get); err != nil {
		return nil, false, err
	}
	buf, err := root.MarshalJSON()
	if err != nil {
		return nil, false, err
	}
	return buf, true, nil
}

func cloneOrdered(o *ordered) *ordered {
	if o == nil {
		return nil
	}
	n := *o
	if len(o.fields) > 0 {
		n.fields = make([]ordField, len(o.fields))
		for i, f := range o.fields {
			f.val = cloneOrdered(f.val)
			n.fields[i] = f
		}
	}
	if len(o.items) > 0 {
		n.items = make([]*ordered, len(o.items))
		for i, item := range o.items {
			n.items[i] = cloneOrdered(item)
		}
	}
	return &n
}

func interpOrdered(o *ordered, get getter) error {
	if o == nil {
		return nil
	}
	switch o.kind {
	case ordObject:
		for i := range o.fields {
			f := &o.fields[i]
			if f.keyVal.hasVar() {
				text, err := expandValue(f.keyVal, get)
				if err != nil {
					return err
				}
				f.key = text
			}
			if err := interpOrdered(f.val, get); err != nil {
				return err
			}
		}
	case ordArray:
		for _, item := range o.items {
			if err := interpOrdered(item, get); err != nil {
				return err
			}
		}
	case ordString:
		if o.val.hasVar() {
			text, err := expandValue(o.val, get)
			if err != nil {
				return err
			}
			o.text = text
		}
	}
	return nil
}

func expandValue(v *value, get getter) (string, error) {
	if v == nil {
		return "", nil
	}
	var b strings.Builder
	for _, pt := range v.parts {
		if pt.vr == "" {
			b.WriteString(pt.lit)
			continue
		}
		if get == nil {
			continue
		}
		text, err := get(pt.vr)
		if err != nil {
			return "", err
		}
		b.WriteString(text)
	}
	return b.String(), nil
}

func (sc *scope) get(name string) (string, error) {
	switch name {
	case "status":
		if !sc.inResp {
			return "", nil
		}
		return strconv.Itoa(sc.status), nil
	case "resp":
		if !sc.inResp {
			return "", nil
		}
		return payloadText(sc.resp, sc.respKnown, ErrNeedResp)
	case "body":
		return payloadText(sc.body, sc.bodyKnown, ErrNeedBody)
	case "method":
		return sc.method, nil
	case "path":
		return sc.path, nil
	case "host":
		return sc.host, nil
	}
	if key, ok := strings.CutPrefix(name, "query."); ok {
		if sc.queryErr != nil {
			return "", sc.queryErr
		}
		if sc.query == nil {
			return "", nil
		}
		return sc.query.Get(key), nil
	}
	if key, ok := strings.CutPrefix(name, "header."); ok {
		return firstHeader(sc.header, key), nil
	}
	if sc.caps == nil {
		return "", nil
	}
	return sc.caps[name], nil
}

func firstHeader(h http.Header, name string) string {
	if len(h) == 0 {
		return ""
	}
	if vs, ok := h[http.CanonicalHeaderKey(name)]; ok {
		if len(vs) == 0 {
			return ""
		}
		return vs[0]
	}
	for k, vs := range h {
		if strings.EqualFold(k, name) && len(vs) > 0 {
			return vs[0]
		}
	}
	return ""
}

func payloadText(body []byte, known bool, need error) (string, error) {
	if !known {
		return "", need
	}
	if len(body) > MaxBytes {
		return "", &RuntimeError{Msg: "body exceeds " + strconv.Itoa(MaxBytes) + " bytes"}
	}
	if !utf8.Valid(body) {
		return "", &RuntimeError{Msg: "invalid UTF-8"}
	}
	return string(body), nil
}

func pickBranch(branches []branch, inResp bool, get getter) (branch, bool, error) {
	for _, br := range branches {
		// Empty cond is the unconditional action of a rule with no if,
		// or the else arm after other conditions. Both run this branch.
		if len(br.cond) == 0 {
			return br, true, nil
		}
		ok, err := evalAnd(br.cond, inResp, get)
		if err != nil {
			return branch{}, false, err
		}
		if ok {
			return br, true, nil
		}
	}
	return branch{}, false, nil
}

func evalAnd(cond []cmp, inResp bool, get getter) (bool, error) {
	for _, c := range cond {
		left, err := interpText(c.left, inResp, get)
		if err != nil {
			return false, err
		}
		right, err := interpText(c.right, inResp, get)
		if err != nil {
			return false, err
		}
		ok, err := compare(c.op, left, right)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func interpText(s string, inResp bool, get getter) (string, error) {
	v, err := scanVars(s, 1, inResp, false)
	if err != nil {
		return "", err
	}
	return expandValue(v, get)
}

func compare(op, left, right string) (bool, error) {
	switch op {
	case "=":
		return left == right, nil
	case "!=":
		return left != right, nil
	case "contains":
		return strings.Contains(left, right), nil
	case ">", ">=", "<", "<=":
		l, errL := strconv.Atoi(left)
		r, errR := strconv.Atoi(right)
		if errL != nil || errR != nil {
			return false, &RuntimeError{Msg: "comparison is not an integer"}
		}
		switch op {
		case ">":
			return l > r, nil
		case ">=":
			return l >= r, nil
		case "<":
			return l < r, nil
		default:
			return l <= r, nil
		}
	default:
		return false, &RuntimeError{Msg: "comparison is not an integer"}
	}
}

func condsUse(branches []branch, name string) bool {
	for _, br := range branches {
		for _, c := range br.cond {
			if textUses(c.left, name) || textUses(c.right, name) {
				return true
			}
		}
	}
	return false
}

func textUses(s, name string) bool {
	v, err := scanVars(s, 1, true, false)
	if err != nil || v == nil {
		return false
	}
	return valueUses(v, name)
}

func blockUses(blk *block, name string) bool {
	if blk == nil {
		return false
	}
	if valueUses(blk.method, name) || valueUses(blk.path, name) || bodyUses(blk.body, name) {
		return true
	}
	for _, h := range blk.headers {
		if valueUses(h.value, name) {
			return true
		}
	}
	for _, br := range blk.ifs {
		for _, c := range br.cond {
			if textUses(c.left, name) || textUses(c.right, name) {
				return true
			}
		}
		if blockUses(br.ret, name) {
			return true
		}
	}
	return false
}

func bodyUses(tpl *bodyTpl, name string) bool {
	if tpl == nil {
		return false
	}
	return valueUses(tpl.raw, name) || orderedUses(tpl.tree, name)
}

func orderedUses(o *ordered, name string) bool {
	if o == nil {
		return false
	}
	switch o.kind {
	case ordObject:
		for _, f := range o.fields {
			if valueUses(f.keyVal, name) || orderedUses(f.val, name) {
				return true
			}
		}
	case ordArray:
		for _, item := range o.items {
			if orderedUses(item, name) {
				return true
			}
		}
	case ordString:
		return valueUses(o.val, name)
	}
	return false
}

func valueUses(v *value, name string) bool {
	if v == nil {
		return false
	}
	for _, pt := range v.parts {
		if pt.vr == name {
			return true
		}
	}
	return false
}

func methodMatch(pattern, method string) bool {
	if pattern == "*" {
		return true
	}
	return strings.ToUpper(pattern) == strings.ToUpper(method)
}

func matchPath(pattern, raw string) (map[string]string, bool) {
	path, _, _ := strings.Cut(raw, "?")
	ps := strings.Split(pattern, "/")
	rs := strings.Split(path, "/")
	caps := make(map[string]string)
	for i, seg := range ps {
		if seg == "*" && i == len(ps)-1 {
			return caps, true
		}
		if i >= len(rs) {
			return nil, false
		}
		if strings.HasPrefix(seg, ":") {
			name := seg[1:]
			if name == "" || rs[i] == "" {
				return nil, false
			}
			caps[name] = rs[i]
			continue
		}
		if seg != rs[i] {
			return nil, false
		}
	}
	if len(ps) != len(rs) {
		return nil, false
	}
	return caps, true
}

func queryValues(raw string) (url.Values, error) {
	_, q, ok := strings.Cut(raw, "?")
	if !ok {
		return url.Values{}, nil
	}
	v, err := url.ParseQuery(q)
	if err != nil {
		return nil, &RuntimeError{Msg: "query is invalid"}
	}
	if v == nil {
		return url.Values{}, nil
	}
	return v, nil
}

func splitAuthority(authority string) (host string, port int, known bool) {
	if h, p, err := net.SplitHostPort(authority); err == nil {
		n, nerr := strconv.Atoi(p)
		if nerr != nil {
			return h, 0, false
		}
		return h, n, true
	}
	host = authority
	if len(host) >= 2 && strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host, 0, false
}

type hostPat struct {
	ok      bool
	wild    bool
	anyPort bool
	port    int
	ip      net.IP
	host    string
}

func hostMatch(pattern, host string, port int, known bool) bool {
	return compileHost(pattern).match(host, port, known)
}

func compileHost(s string) hostPat {
	wild := false
	rest := s
	if strings.HasPrefix(s, "*.") {
		wild = true
		rest = s[2:]
	}
	host, portText, err := splitHostPort(rest)
	if err != nil {
		return hostPat{}
	}
	pat := hostPat{ok: true, wild: wild, anyPort: portText == "", host: host}
	if portText != "" {
		n, nerr := strconv.Atoi(portText)
		if nerr != nil {
			return hostPat{}
		}
		pat.port = n
	}
	if ip := net.ParseIP(host); ip != nil {
		pat.ip = ip
		return pat
	}
	pat.host = strings.ToLower(host)
	return pat
}

func (pat hostPat) match(host string, port int, known bool) bool {
	if !pat.ok {
		return false
	}
	if pat.anyPort {
		if known && port != 80 && port != 443 {
			return false
		}
	} else if !known || port != pat.port {
		return false
	}
	if pat.ip != nil {
		return pat.ip.Equal(net.ParseIP(host))
	}
	host = strings.ToLower(host)
	if pat.wild {
		return host != pat.host && strings.HasSuffix(host, "."+pat.host)
	}
	return host == pat.host
}
