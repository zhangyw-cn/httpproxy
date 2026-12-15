package mock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxRules is the most rule blocks one profile may contain.
	MaxRules = 100
	// MaxBytes is the largest profile, in bytes.
	MaxBytes = 1048576
)

// ParseError is a profile syntax error. Line is 1-based and 0 when the
// error applies to the whole file.
type ParseError struct {
	Line int
	Msg  string
}

func (e *ParseError) Error() string {
	if e == nil {
		return ""
	}
	if e.Line > 0 {
		return fmt.Sprintf("第 %d 行：%s", e.Line, e.Msg)
	}
	return e.Msg
}

func parseErr(line int, msg string) error {
	return &ParseError{Line: line, Msg: msg}
}

// Program is an immutable mock profile.
type Program struct {
	rules []rule
}

type rule struct {
	method, host, path string // path includes the leading /
	line               int
	branches           []branch // len 1 and cond empty means unconditional
}

// branch is one if/else arm, or the only arm of a rule with no if.
// ret is the return block. On a response if arm, ret holds that arm's directives.
type branch struct {
	cond []cmp // AND. empty means else
	ret  *block
	fwd  *forward
}

// cmp is one comparison. left and right keep operand text after quote
// unescaping, with $$ still two characters. Evaluation scans $ again.
type cmp struct {
	left, right string
	op          string // "=", "!=", "contains", ">", ">=", "<", "<="
	line        int
}

type forward struct {
	req, resp *block
}

type block struct {
	line         int
	status       int // 0 means omitted
	headers      []headerOp
	body         *bodyTpl
	method, path *value // request block only
	ifs          []branch
}

type headerOp struct {
	name  string
	value *value
	line  int
}

type value struct {
	parts []part // literal text and variables, already unescaped
	line  int
}

type part struct {
	lit string
	vr  string // empty, or "id", "query.q", "header.Accept", "body", "method", "path", "host", "status", "resp"
}

type bodyTpl struct {
	raw  *value
	json json.RawMessage // nil when raw; original object or array text
	tree *ordered        // decoded json, key order preserved
	vars []jsonHit       // JSON strings that contain variables
	line int
}

// ordered is one JSON value. Object key order follows the file.
// String text is what MarshalJSON writes. With no variables, $$ is already
// collapsed to $. With variables, a literal $ is written as $$ and a
// variable as $name, so scanning text yields the same parts.
type ordered struct {
	kind   int
	fields []ordField
	items  []*ordered
	text   string
	val    *value
	raw    json.RawMessage
}

type ordField struct {
	key    string
	keyVal *value
	val    *ordered
}

type jsonStep struct {
	key string
	idx int // -1 when this step is an object field
}

// jsonHit is a JSON string that contains at least one variable.
type jsonHit struct {
	path  []jsonStep
	val   *value
	inKey bool
	key   string
}

const (
	ordObject = iota + 1
	ordArray
	ordString
	ordLiteral
)

type blockPlace int

const (
	placeReturn blockPlace = iota
	placeRequest
	placeResponse
	placeResponseInner
)

// Parse reads a mock profile. The program is nil when err is non-nil.
func Parse(src []byte) (*Program, error) {
	if len(src) > MaxBytes {
		return nil, &ParseError{Msg: "配置文件不能超过 1 MiB"}
	}
	if !utf8.Valid(src) {
		return nil, &ParseError{Msg: "配置文件必须是 UTF-8"}
	}
	p := &parser{src: src, line: 1}
	prog := &Program{}
	for {
		p.skip()
		if p.i >= len(p.src) {
			return prog, nil
		}
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		if tok.kind != tokIdent || tok.text != "rule" {
			return nil, parseErr(tok.line, "无法识别")
		}
		if len(prog.rules) >= MaxRules {
			return nil, &ParseError{Msg: "规则超过 100 条"}
		}
		rl, err := p.parseRuleRest(tok.line)
		if err != nil {
			return nil, err
		}
		prog.rules = append(prog.rules, rl)
	}
}

// Empty is a profile with no rules.
func Empty() *Program {
	return &Program{}
}

// RuleCount returns the number of rule blocks.
func (p *Program) RuleCount() int {
	if p == nil {
		return 0
	}
	return len(p.rules)
}

// MatchLines returns each rule's method, host, and path, without the rule keyword.
func (p *Program) MatchLines() []string {
	if p == nil || len(p.rules) == 0 {
		return []string{}
	}
	out := make([]string, len(p.rules))
	for i, rl := range p.rules {
		out[i] = rl.method + " " + rl.host + rl.path
	}
	return out
}

func (b *block) hasDirect() bool {
	return b != nil && (b.status != 0 || len(b.headers) > 0 || b.body != nil || b.method != nil || b.path != nil)
}

func (b *block) empty() bool {
	return b == nil || (!b.hasDirect() && len(b.ifs) == 0)
}

func (v *value) hasVar() bool {
	if v == nil {
		return false
	}
	for _, pt := range v.parts {
		if pt.vr != "" {
			return true
		}
	}
	return false
}

func (v *value) plain() string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	for _, pt := range v.parts {
		b.WriteString(pt.lit)
	}
	return b.String()
}

func (v *value) expand(get func(string) string) string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	for _, pt := range v.parts {
		if pt.vr != "" {
			if get != nil {
				b.WriteString(get(pt.vr))
			}
			continue
		}
		b.WriteString(pt.lit)
	}
	return b.String()
}

func (v *value) seed() string {
	if v == nil {
		return ""
	}
	if !v.hasVar() {
		return v.plain()
	}
	var b strings.Builder
	for _, pt := range v.parts {
		if pt.vr != "" {
			b.WriteByte('$')
			b.WriteString(pt.vr)
			continue
		}
		for i := 0; i < len(pt.lit); i++ {
			if pt.lit[i] == '$' {
				b.WriteByte('$')
			}
			b.WriteByte(pt.lit[i])
		}
	}
	return b.String()
}

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokString
	tokNumber
	tokLBrace
	tokRBrace
	tokLParen
	tokRParen
	tokLBrack
	tokRBrack
	tokSemi
	tokComma
	tokEq
	tokNE
	tokGT
	tokGE
	tokLT
	tokLE
)

type token struct {
	kind tokenKind
	text string
	line int
}

type parser struct {
	src  []byte
	i    int
	line int
}

func (p *parser) skip() {
	for p.i < len(p.src) {
		c := p.src[p.i]
		switch c {
		case ' ', '\t', '\r', '\v', '\f':
			p.i++
		case '\n':
			p.i++
			p.line++
		case '#':
			for p.i < len(p.src) && p.src[p.i] != '\n' {
				p.i++
			}
		default:
			return
		}
	}
}

func (p *parser) peek() (token, error) {
	i, line := p.i, p.line
	tok, err := p.next()
	p.i, p.line = i, line
	return tok, err
}

func (p *parser) next() (token, error) {
	p.skip()
	if p.i >= len(p.src) {
		return token{kind: tokEOF, line: p.line}, nil
	}
	line := p.line
	c := p.src[p.i]
	switch c {
	case '{':
		p.i++
		return token{kind: tokLBrace, line: line}, nil
	case '}':
		p.i++
		return token{kind: tokRBrace, line: line}, nil
	case '(':
		p.i++
		return token{kind: tokLParen, line: line}, nil
	case ')':
		p.i++
		return token{kind: tokRParen, line: line}, nil
	case '[':
		p.i++
		return token{kind: tokLBrack, line: line}, nil
	case ']':
		p.i++
		return token{kind: tokRBrack, line: line}, nil
	case ';':
		p.i++
		return token{kind: tokSemi, line: line}, nil
	case ',':
		p.i++
		return token{kind: tokComma, line: line}, nil
	case '=':
		p.i++
		return token{kind: tokEq, text: "=", line: line}, nil
	case '!':
		if p.i+1 < len(p.src) && p.src[p.i+1] == '=' {
			p.i += 2
			return token{kind: tokNE, text: "!=", line: line}, nil
		}
		return token{}, parseErr(line, "无法识别")
	case '>':
		if p.i+1 < len(p.src) && p.src[p.i+1] == '=' {
			p.i += 2
			return token{kind: tokGE, text: ">=", line: line}, nil
		}
		p.i++
		return token{kind: tokGT, text: ">", line: line}, nil
	case '<':
		if p.i+1 < len(p.src) && p.src[p.i+1] == '=' {
			p.i += 2
			return token{kind: tokLE, text: "<=", line: line}, nil
		}
		p.i++
		return token{kind: tokLT, text: "<", line: line}, nil
	case '"', '`':
		text, err := p.readString(line)
		if err != nil {
			return token{}, err
		}
		return token{kind: tokString, text: text, line: line}, nil
	}
	start := p.i
	for p.i < len(p.src) && !identStop(p.src[p.i]) {
		p.i++
	}
	if start == p.i {
		return token{}, parseErr(line, "无法识别")
	}
	text := string(p.src[start:p.i])
	if numberText(text) {
		return token{kind: tokNumber, text: text, line: line}, nil
	}
	return token{kind: tokIdent, text: text, line: line}, nil
}

func identStop(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f', ';', '{', '}', '(', ')', '[', ']', '"', '`', ',', '=', '!', '>', '<', '#':
		return true
	default:
		return false
	}
}

func numberText(s string) bool {
	if s == "" || s == "-" {
		return false
	}
	i := 0
	if s[0] == '-' {
		i++
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (p *parser) expect(kind tokenKind, msg string) error {
	tok, err := p.next()
	if err != nil {
		return err
	}
	if tok.kind != kind {
		if msg == "" {
			msg = "规则不完整"
		}
		return parseErr(tok.line, msg)
	}
	return nil
}

func (p *parser) readString(line int) (string, error) {
	if p.i >= len(p.src) {
		return "", parseErr(line, "字符串没有结束")
	}
	if p.src[p.i] == '`' {
		return p.readBacktick(line)
	}
	return p.readQuote(line)
}

func (p *parser) readQuote(line int) (string, error) {
	p.i++
	var b strings.Builder
	for p.i < len(p.src) {
		c := p.src[p.i]
		if c == '\n' {
			return "", parseErr(line, "字符串没有结束")
		}
		if c == '"' {
			p.i++
			return b.String(), nil
		}
		if c == '\\' {
			if p.i+1 >= len(p.src) {
				return "", parseErr(line, "字符串没有结束")
			}
			switch p.src[p.i+1] {
			case '\\', '"':
				b.WriteByte(p.src[p.i+1])
			case 'n':
				b.WriteByte('\n')
			default:
				return "", parseErr(line, "字符串转义无效")
			}
			p.i += 2
			continue
		}
		b.WriteByte(c)
		p.i++
	}
	return "", parseErr(line, "字符串没有结束")
}

func (p *parser) readBacktick(line int) (string, error) {
	p.i++
	var b strings.Builder
	for p.i < len(p.src) {
		c := p.src[p.i]
		if c == '`' {
			p.i++
			return b.String(), nil
		}
		if c == '\n' {
			p.line++
		}
		b.WriteByte(c)
		p.i++
	}
	return "", parseErr(line, "字符串没有结束")
}

func (p *parser) consume(n int) {
	end := p.i + n
	if end > len(p.src) {
		end = len(p.src)
	}
	if end < p.i {
		end = p.i
	}
	for _, c := range p.src[p.i:end] {
		if c == '\n' {
			p.line++
		}
	}
	p.i = end
}

func (p *parser) parseRuleRest(ruleLine int) (rule, error) {
	meth, err := p.next()
	if err != nil {
		return rule{}, err
	}
	if meth.kind != tokIdent || !matchMethod(meth.text) {
		return rule{}, parseErr(meth.line, "方法不合法")
	}
	hostpath, hline, err := p.readHostPath()
	if err != nil {
		return rule{}, err
	}
	host, path, err := splitMatch(hostpath, hline)
	if err != nil {
		return rule{}, err
	}
	if err := p.expect(tokLBrace, "规则不完整"); err != nil {
		return rule{}, err
	}
	branches, err := p.parseRuleBody()
	if err != nil {
		return rule{}, err
	}
	if err := p.expect(tokRBrace, "规则不完整"); err != nil {
		return rule{}, err
	}
	return rule{
		method:   meth.text,
		host:     host,
		path:     path,
		line:     ruleLine,
		branches: branches,
	}, nil
}

func (p *parser) readHostPath() (string, int, error) {
	p.skip()
	line := p.line
	if p.i >= len(p.src) {
		return "", line, parseErr(line, "路径必须以 / 开头")
	}
	start := p.i
	for p.i < len(p.src) && !hostStop(p.src[p.i]) {
		p.i++
	}
	if start == p.i {
		return "", line, parseErr(line, "路径必须以 / 开头")
	}
	return string(p.src[start:p.i]), line, nil
}

func hostStop(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f', '{', '}', ';', '"', '`', '#':
		return true
	default:
		return false
	}
}

// errStartIf means request/response blocks were empty and the next word is if.
// The if token is still unconsumed.
var errStartIf = errors.New("mock: start if")

func (p *parser) parseRuleBody() ([]branch, error) {
	br, err := p.parseAction(false)
	if errors.Is(err, errStartIf) {
		return p.parseIfChain(false)
	}
	if err != nil {
		return nil, err
	}
	return []branch{br}, nil
}

func (p *parser) parseIfChain(inResponse bool) ([]branch, error) {
	var out []branch
	seenElse := false
	first := true
	for {
		if !first {
			nxt, err := p.peek()
			if err != nil {
				return nil, err
			}
			if nxt.kind != tokIdent || nxt.text != "else" {
				break
			}
		}
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		if first && (tok.kind != tokIdent || tok.text != "if") {
			return nil, parseErr(tok.line, "规则不完整")
		}
		var cond []cmp
		if tok.text == "else" {
			if seenElse {
				return nil, parseErr(tok.line, "else 必须在最后")
			}
			nxt, err := p.peek()
			if err != nil {
				return nil, err
			}
			if nxt.kind == tokIdent && nxt.text == "if" {
				if _, err := p.next(); err != nil {
					return nil, err
				}
				cond, err = p.parseCond(inResponse)
				if err != nil {
					return nil, err
				}
			} else {
				seenElse = true
			}
		} else {
			cond, err = p.parseCond(inResponse)
			if err != nil {
				return nil, err
			}
		}
		br, err := p.parseBranchBody(inResponse)
		if err != nil {
			return nil, err
		}
		br.cond = cond
		out = append(out, br)
		first = false
	}
	if len(out) == 0 {
		return nil, parseErr(p.line, "规则不完整")
	}
	return out, nil
}

func (p *parser) parseBranchBody(inResponse bool) (branch, error) {
	open, err := p.peek()
	if err != nil {
		return branch{}, err
	}
	if err := p.expect(tokLBrace, "规则不完整"); err != nil {
		return branch{}, err
	}
	if inResponse {
		blk, err := p.parseBlockContents(placeResponseInner, false)
		if err != nil {
			return branch{}, err
		}
		blk.line = open.line
		if err := p.expect(tokRBrace, "规则不完整"); err != nil {
			return branch{}, err
		}
		return branch{ret: blk}, nil
	}
	br, err := p.parseAction(true)
	if err != nil {
		return branch{}, err
	}
	if err := p.expect(tokRBrace, "规则不完整"); err != nil {
		return branch{}, err
	}
	return br, nil
}

func (p *parser) parseAction(inIf bool) (branch, error) {
	var br branch
	sawForward := false
	needLine := 0
	for {
		tok, err := p.peek()
		if err != nil {
			return branch{}, err
		}
		if tok.kind != tokIdent {
			break
		}
		switch tok.text {
		case "if":
			if inIf {
				return branch{}, parseErr(tok.line, "if 不能嵌套")
			}
			if br.ret != nil || br.fwd != nil {
				return branch{}, parseErr(tok.line, "if 不能和动作写在一起")
			}
			return branch{}, errStartIf
		case "return":
			if _, err := p.next(); err != nil {
				return branch{}, err
			}
			blk, err := p.parseWrappedBlock(placeReturn, false, tok.line)
			if err != nil {
				return branch{}, err
			}
			if br.ret != nil || br.fwd != nil {
				return branch{}, parseErr(tok.line, "return 和 forward 不能同时出现")
			}
			br.ret = blk
		case "request":
			blk, err := p.takeSide(tok, placeRequest)
			if err != nil {
				return branch{}, err
			}
			if blk == nil {
				continue
			}
			if br.ret != nil {
				return branch{}, parseErr(tok.line, "return 和 forward 不能同时出现")
			}
			if br.fwd != nil && br.fwd.req != nil {
				return branch{}, parseErr(tok.line, "request 重复")
			}
			if br.fwd == nil {
				br.fwd = &forward{}
			}
			br.fwd.req = blk
			if needLine == 0 {
				needLine = tok.line
			}
		case "forward":
			if br.ret != nil {
				return branch{}, parseErr(tok.line, "return 和 forward 不能同时出现")
			}
			if sawForward {
				return branch{}, parseErr(tok.line, "forward 重复")
			}
			if _, err := p.next(); err != nil {
				return branch{}, err
			}
			if err := p.expect(tokSemi, "这里需要分号"); err != nil {
				return branch{}, err
			}
			sawForward = true
			if br.fwd == nil {
				br.fwd = &forward{}
			}
		case "response":
			blk, err := p.takeSide(tok, placeResponse)
			if err != nil {
				return branch{}, err
			}
			if blk == nil {
				continue
			}
			if br.ret != nil {
				return branch{}, parseErr(tok.line, "return 和 forward 不能同时出现")
			}
			if br.fwd != nil && br.fwd.resp != nil {
				return branch{}, parseErr(tok.line, "response 重复")
			}
			if br.fwd == nil {
				br.fwd = &forward{}
			}
			br.fwd.resp = blk
			if needLine == 0 {
				needLine = tok.line
			}
		default:
			return finishAction(br, sawForward, needLine, tok.line)
		}
	}
	end, err := p.peek()
	if err != nil {
		return branch{}, err
	}
	return finishAction(br, sawForward, needLine, end.line)
}

func (p *parser) takeSide(tok token, place blockPlace) (*block, error) {
	if _, err := p.next(); err != nil {
		return nil, err
	}
	allowIf := place == placeResponse
	blk, err := p.parseWrappedBlock(place, allowIf, tok.line)
	if err != nil {
		return nil, err
	}
	if blk.empty() {
		return nil, nil
	}
	return blk, nil
}

func finishAction(br branch, sawForward bool, needLine, line int) (branch, error) {
	if br.ret == nil && br.fwd == nil {
		return branch{}, parseErr(line, "缺少 return 或 forward")
	}
	if br.ret == nil && !sawForward {
		if needLine == 0 {
			needLine = line
		}
		return branch{}, parseErr(needLine, "必须有 forward")
	}
	return br, nil
}

func (p *parser) parseWrappedBlock(place blockPlace, allowIf bool, line int) (*block, error) {
	if err := p.expect(tokLBrace, "规则不完整"); err != nil {
		return nil, err
	}
	blk, err := p.parseBlockContents(place, allowIf)
	if err != nil {
		return nil, err
	}
	if err := p.expect(tokRBrace, "规则不完整"); err != nil {
		return nil, err
	}
	blk.line = line
	return blk, nil
}

func (p *parser) parseBlockContents(place blockPlace, allowIf bool) (*block, error) {
	b := &block{}
	for {
		tok, err := p.peek()
		if err != nil {
			return nil, err
		}
		if tok.kind == tokRBrace || tok.kind == tokEOF {
			break
		}
		if tok.kind == tokIdent && tok.text == "if" {
			if len(b.ifs) > 0 {
				return nil, parseErr(tok.line, "response 里不能再写 if")
			}
			if !allowIf {
				msg := "这条指令不能写在这里"
				if place == placeResponseInner {
					msg = "if 不能嵌套"
				}
				return nil, parseErr(tok.line, msg)
			}
			if b.hasDirect() {
				return nil, parseErr(tok.line, "response 里不能同时写直接改动和 if")
			}
			ifs, err := p.parseIfChain(true)
			if err != nil {
				return nil, err
			}
			b.ifs = ifs
			continue
		}
		if len(b.ifs) > 0 {
			return nil, parseErr(tok.line, "response 里不能同时写直接改动和 if")
		}
		if tok.kind != tokIdent {
			return nil, parseErr(tok.line, "无法识别")
		}
		if err := p.parseDirective(b, place, tok); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (p *parser) parseDirective(b *block, place blockPlace, tok token) error {
	switch tok.text {
	case "status":
		if place == placeRequest {
			return parseErr(tok.line, "这条指令不能写在这里")
		}
		if b.status != 0 {
			return parseErr(tok.line, "这条指令重复了")
		}
		if _, err := p.next(); err != nil {
			return err
		}
		num, err := p.next()
		if err != nil {
			return err
		}
		n, ok := statusCode(num)
		if !ok {
			return parseErr(num.line, "状态码必须是 100 到 599 的整数")
		}
		if err := p.expect(tokSemi, "这里需要分号"); err != nil {
			return err
		}
		b.status = n
		return nil
	case "header":
		if _, err := p.next(); err != nil {
			return err
		}
		name, err := p.next()
		if err != nil {
			return err
		}
		if name.text == "" || (name.kind != tokIdent && name.kind != tokString && name.kind != tokNumber) {
			return parseErr(name.line, "头名称不合法")
		}
		val, err := p.parseValue(inResponse(place))
		if err != nil {
			return err
		}
		if err := p.expect(tokSemi, "这里需要分号"); err != nil {
			return err
		}
		b.headers = append(b.headers, headerOp{name: name.text, value: val, line: name.line})
		return nil
	case "body":
		if b.body != nil {
			return parseErr(tok.line, "这条指令重复了")
		}
		if _, err := p.next(); err != nil {
			return err
		}
		body, err := p.parseBody(inResponse(place))
		if err != nil {
			return err
		}
		b.body = body
		return nil
	case "method", "path":
		if place != placeRequest {
			return parseErr(tok.line, "这条指令不能写在这里")
		}
		if (tok.text == "method" && b.method != nil) || (tok.text == "path" && b.path != nil) {
			return parseErr(tok.line, "这条指令重复了")
		}
		if _, err := p.next(); err != nil {
			return err
		}
		val, err := p.parseValue(false)
		if err != nil {
			return err
		}
		if err := p.expect(tokSemi, "这里需要分号"); err != nil {
			return err
		}
		if tok.text == "method" {
			if !val.hasVar() && !lettersOnly(val.plain()) {
				return parseErr(tok.line, "方法不合法")
			}
			b.method = val
		} else if !val.hasVar() && !strings.HasPrefix(val.plain(), "/") {
			return parseErr(tok.line, "路径必须以 / 开头")
		} else {
			b.path = val
		}
		return nil
	default:
		return parseErr(tok.line, "无法识别")
	}
}

func inResponse(place blockPlace) bool {
	return place == placeResponse || place == placeResponseInner
}

func statusCode(tok token) (int, bool) {
	if tok.kind != tokNumber {
		return 0, false
	}
	n, err := strconv.Atoi(tok.text)
	if err != nil || n < 100 || n > 599 || tok.text != strconv.Itoa(n) {
		return 0, false
	}
	return n, true
}

func (p *parser) parseCond(inResponse bool) ([]cmp, error) {
	if err := p.expect(tokLParen, "条件不完整"); err != nil {
		return nil, err
	}
	var out []cmp
	for {
		left, leftLine, err := p.parseOperand(inResponse)
		if err != nil {
			return nil, err
		}
		if err := p.requireOperandSpace(); err != nil {
			return nil, err
		}
		op, opLine, err := p.parseOp()
		if err != nil {
			return nil, err
		}
		if err := p.requireOperandSpace(); err != nil {
			return nil, err
		}
		right, _, err := p.parseOperand(inResponse)
		if err != nil {
			return nil, err
		}
		line := opLine
		if line == 0 {
			line = leftLine
		}
		out = append(out, cmp{left: left, right: right, op: op, line: line})
		nxt, err := p.peek()
		if err != nil {
			return nil, err
		}
		if nxt.kind == tokIdent && nxt.text == "and" {
			if _, err := p.next(); err != nil {
				return nil, err
			}
			continue
		}
		break
	}
	if err := p.expect(tokRParen, "条件不完整"); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *parser) parseOperand(inResponse bool) (string, int, error) {
	p.skip()
	if p.i >= len(p.src) {
		return "", p.line, parseErr(p.line, "条件不完整")
	}
	line := p.line
	if p.src[p.i] == '"' || p.src[p.i] == '`' {
		breaks := p.src[p.i] == '`'
		text, err := p.readString(line)
		if err != nil {
			return "", line, err
		}
		if _, err := scanVars(text, line, inResponse, breaks); err != nil {
			return "", line, err
		}
		return text, line, nil
	}
	start := p.i
	for p.i < len(p.src) && !operandStop(p.src[p.i]) {
		p.i++
	}
	if start == p.i {
		return "", line, parseErr(line, "条件不完整")
	}
	text := string(p.src[start:p.i])
	if _, err := scanVars(text, line, inResponse, false); err != nil {
		return "", line, err
	}
	return text, line, nil
}

// operandStop ends a condition operand. Brackets stay inside $query. and
// $header. names. Operators, and, and ) are separate tokens after a space.
// requireOperandSpace enforces the space on each side of a comparison.
func (p *parser) requireOperandSpace() error {
	if p.i >= len(p.src) {
		return parseErr(p.line, "比较符两边要留空格")
	}
	switch p.src[p.i] {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return nil
	default:
		return parseErr(p.line, "比较符两边要留空格")
	}
}

func operandStop(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f',
		'=', '!', '>', '<', ')', '(', '{', '}', ';', ',', '"', '`', '#':
		return true
	default:
		return false
	}
}

func (p *parser) parseOp() (string, int, error) {
	tok, err := p.next()
	if err != nil {
		return "", 0, err
	}
	switch tok.kind {
	case tokEq, tokNE, tokGT, tokGE, tokLT, tokLE:
		return tok.text, tok.line, nil
	case tokIdent:
		if tok.text == "contains" {
			return "contains", tok.line, nil
		}
	}
	return "", tok.line, parseErr(tok.line, "比较符不合法")
}

func (p *parser) parseValue(inResponse bool) (*value, error) {
	p.skip()
	if p.i >= len(p.src) {
		return nil, parseErr(p.line, "缺少值")
	}
	line := p.line
	if p.src[p.i] == '"' || p.src[p.i] == '`' {
		breaks := p.src[p.i] == '`'
		text, err := p.readString(line)
		if err != nil {
			return nil, err
		}
		return scanVars(text, line, inResponse, breaks)
	}
	text, vline, err := p.readRawValue()
	if err != nil {
		return nil, err
	}
	return scanVars(text, vline, inResponse, false)
}

func (p *parser) readRawValue() (string, int, error) {
	p.skip()
	line := p.line
	if p.i >= len(p.src) {
		return "", line, parseErr(line, "缺少值")
	}
	start := p.i
	for p.i < len(p.src) && !rawValueStop(p.src[p.i]) {
		p.i++
	}
	if start == p.i {
		return "", line, parseErr(line, "缺少值")
	}
	return string(p.src[start:p.i]), line, nil
}

// rawValueStop ends an unquoted value. The stopper is not consumed.
// Commas and parentheses stay in the value; they end a $query. or $header.
// name only. Brackets stay in the value. expect still sees ;, and skip
// treats # as a comment.
func rawValueStop(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f', '"', '`', ';', '#':
		return true
	default:
		return false
	}
}

func (p *parser) parseBody(inResponse bool) (*bodyTpl, error) {
	p.skip()
	if p.i >= len(p.src) {
		return nil, parseErr(p.line, "规则不完整")
	}
	line := p.line
	switch p.src[p.i] {
	case '"', '`':
		breaks := p.src[p.i] == '`'
		text, err := p.readString(line)
		if err != nil {
			return nil, err
		}
		val, err := scanVars(text, line, inResponse, breaks)
		if err != nil {
			return nil, err
		}
		if err := p.expect(tokSemi, "这里需要分号"); err != nil {
			return nil, err
		}
		return &bodyTpl{raw: val, line: line}, nil
	case '{', '[':
		return p.parseJSONBody(line, inResponse)
	}
	if p.atWord("json") {
		p.i += len("json")
		p.skip()
		if p.i >= len(p.src) || (p.src[p.i] != '{' && p.src[p.i] != '[') {
			return nil, parseErr(line, "JSON 无效")
		}
		return p.parseJSONBody(p.line, inResponse)
	}
	text, vline, err := p.readRawValue()
	if err != nil {
		return nil, err
	}
	val, err := scanVars(text, vline, inResponse, false)
	if err != nil {
		return nil, err
	}
	if err := p.expect(tokSemi, "这里需要分号"); err != nil {
		return nil, err
	}
	return &bodyTpl{raw: val, line: line}, nil
}

func (p *parser) atWord(word string) bool {
	if p.i+len(word) > len(p.src) || string(p.src[p.i:p.i+len(word)]) != word {
		return false
	}
	if p.i+len(word) == len(p.src) {
		return true
	}
	return identStop(p.src[p.i+len(word)])
}

func (p *parser) parseJSONBody(line int, inResponse bool) (*bodyTpl, error) {
	raw, n, err := takeJSON(p.src[p.i:])
	if err != nil {
		return nil, parseErr(jsonErrLine(line, p.src[p.i:], err), "JSON 无效")
	}
	p.consume(n)
	tree, hits, err := walkJSON(raw, line, inResponse)
	if err != nil {
		return nil, err
	}
	if tree.kind != ordObject && tree.kind != ordArray {
		return nil, parseErr(line, "JSON 无效")
	}
	if err := p.expect(tokSemi, "这里需要分号"); err != nil {
		return nil, err
	}
	return &bodyTpl{json: raw, tree: tree, vars: hits, line: line}, nil
}

func jsonErrLine(start int, src []byte, err error) int {
	var syn *json.SyntaxError
	if !errors.As(err, &syn) {
		return start
	}
	off := int(syn.Offset)
	if off < 0 {
		off = 0
	}
	if off > len(src) {
		off = len(src)
	}
	return start + bytes.Count(src[:off], []byte("\n"))
}

func takeJSON(src []byte) (json.RawMessage, int, error) {
	dec := json.NewDecoder(bytes.NewReader(src))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, 0, err
	}
	if bytes.HasPrefix(src, raw) {
		return raw, len(raw), nil
	}
	n := int(dec.InputOffset())
	if n < len(raw) || n > len(src) {
		return nil, 0, io.ErrUnexpectedEOF
	}
	return raw, n, nil
}

func walkJSON(raw json.RawMessage, line int, inResponse bool) (*ordered, []jsonHit, error) {
	w := &jwalk{
		dec:        json.NewDecoder(bytes.NewReader(raw)),
		raw:        raw,
		base:       line,
		inResponse: inResponse,
	}
	w.dec.UseNumber()
	o, hits, err := w.value(nil)
	if err != nil {
		return nil, nil, err
	}
	if _, err := w.dec.Token(); err != io.EOF {
		return nil, nil, parseErr(line, "JSON 无效")
	}
	return o, hits, nil
}

type jwalk struct {
	dec        *json.Decoder
	raw        []byte
	base       int
	inResponse bool
}

func (w *jwalk) lineAt() int {
	off := int(w.dec.InputOffset())
	if off < 0 {
		off = 0
	}
	off = jsonTokenStart(w.raw, off)
	return w.base + bytes.Count(w.raw[:off], []byte("\n"))
}

// jsonTokenStart is the first byte of the next JSON token. InputOffset sits
// on the byte after the previous token, before the whitespace and the comma
// or colon Token skips.
func jsonTokenStart(raw []byte, off int) int {
	if off > len(raw) {
		return len(raw)
	}
	off = skipJSONSpace(raw, off)
	if off < len(raw) && (raw[off] == ':' || raw[off] == ',') {
		off = skipJSONSpace(raw, off+1)
	}
	if off > len(raw) {
		return len(raw)
	}
	return off
}

func skipJSONSpace(raw []byte, off int) int {
	for off < len(raw) {
		switch raw[off] {
		case ' ', '\t', '\n', '\r':
			off++
		default:
			return off
		}
	}
	return off
}

func (w *jwalk) value(path []jsonStep) (*ordered, []jsonHit, error) {
	line := w.lineAt()
	tok, err := w.dec.Token()
	if err != nil {
		return nil, nil, parseErr(line, "JSON 无效")
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			return w.object(line, path)
		case '[':
			return w.array(line, path)
		default:
			return nil, nil, parseErr(line, "JSON 无效")
		}
	case string:
		return w.string(t, line, path, false, "")
	case json.Number:
		return &ordered{kind: ordLiteral, raw: json.RawMessage(t.String())}, nil, nil
	case bool:
		if t {
			return &ordered{kind: ordLiteral, raw: json.RawMessage("true")}, nil, nil
		}
		return &ordered{kind: ordLiteral, raw: json.RawMessage("false")}, nil, nil
	case nil:
		return &ordered{kind: ordLiteral, raw: json.RawMessage("null")}, nil, nil
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return nil, nil, parseErr(line, "JSON 无效")
		}
		return &ordered{kind: ordLiteral, raw: b}, nil, nil
	}
}

func (w *jwalk) object(_ int, path []jsonStep) (*ordered, []jsonHit, error) {
	o := &ordered{kind: ordObject, fields: []ordField{}}
	var hits []jsonHit
	for w.dec.More() {
		keyLine := w.lineAt()
		keyTok, err := w.dec.Token()
		if err != nil {
			return nil, nil, parseErr(keyLine, "JSON 无效")
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil, parseErr(keyLine, "JSON 无效")
		}
		keyVal, err := scanVars(key, keyLine, w.inResponse, false)
		if err != nil {
			return nil, nil, err
		}
		storedKey := keyVal.seed()
		if keyVal.hasVar() {
			hits = append(hits, jsonHit{
				path:  clonePath(path),
				val:   keyVal,
				inKey: true,
				key:   storedKey,
			})
		}
		childPath := append(clonePath(path), jsonStep{key: storedKey, idx: -1})
		child, chits, err := w.value(childPath)
		if err != nil {
			return nil, nil, err
		}
		o.fields = append(o.fields, ordField{key: storedKey, keyVal: keyVal, val: child})
		hits = append(hits, chits...)
	}
	endLine := w.lineAt()
	end, err := w.dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, nil, parseErr(endLine, "JSON 无效")
	}
	return o, hits, nil
}

func (w *jwalk) array(_ int, path []jsonStep) (*ordered, []jsonHit, error) {
	o := &ordered{kind: ordArray, items: []*ordered{}}
	var hits []jsonHit
	idx := 0
	for w.dec.More() {
		childPath := append(clonePath(path), jsonStep{idx: idx})
		child, chits, err := w.value(childPath)
		if err != nil {
			return nil, nil, err
		}
		o.items = append(o.items, child)
		hits = append(hits, chits...)
		idx++
	}
	endLine := w.lineAt()
	end, err := w.dec.Token()
	if err != nil || end != json.Delim(']') {
		return nil, nil, parseErr(endLine, "JSON 无效")
	}
	return o, hits, nil
}

func (w *jwalk) string(text string, line int, path []jsonStep, inKey bool, key string) (*ordered, []jsonHit, error) {
	val, err := scanVars(text, line, w.inResponse, false)
	if err != nil {
		return nil, nil, err
	}
	o := &ordered{kind: ordString, text: val.seed(), val: val}
	if !val.hasVar() {
		return o, nil, nil
	}
	hit := jsonHit{path: clonePath(path), val: val, inKey: inKey, key: key}
	return o, []jsonHit{hit}, nil
}

func clonePath(path []jsonStep) []jsonStep {
	if len(path) == 0 {
		return nil
	}
	out := make([]jsonStep, len(path))
	copy(out, path)
	return out
}

func (o *ordered) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	switch o.kind {
	case ordObject:
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i, f := range o.fields {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := marshalJSONString(f.key)
			if err != nil {
				return nil, err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			vb, err := f.val.MarshalJSON()
			if err != nil {
				return nil, err
			}
			buf.Write(vb)
		}
		buf.WriteByte('}')
		return buf.Bytes(), nil
	case ordArray:
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, item := range o.items {
			if i > 0 {
				buf.WriteByte(',')
			}
			vb, err := item.MarshalJSON()
			if err != nil {
				return nil, err
			}
			buf.Write(vb)
		}
		buf.WriteByte(']')
		return buf.Bytes(), nil
	case ordString:
		return marshalJSONString(o.text)
	case ordLiteral:
		if len(o.raw) == 0 {
			return []byte("null"), nil
		}
		return append([]byte(nil), o.raw...), nil
	default:
		return nil, errors.New("mock: empty json value")
	}
}

// marshalJSONString encodes s as a JSON string without HTML escaping.
// & < > stay as themselves; quotes, backslashes, and controls are still escaped.
func marshalJSONString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func scanVars(s string, line int, inResponse, sourceBreaks bool) (*value, error) {
	v := &value{line: line, parts: []part{}}
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		v.parts = append(v.parts, part{lit: b.String()})
		b.Reset()
	}
	for i := 0; i < len(s); {
		if s[i] == '\n' {
			if sourceBreaks {
				line++
			}
			b.WriteByte('\n')
			i++
			continue
		}
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 < len(s) && s[i+1] == '$' {
			b.WriteByte('$')
			i += 2
			continue
		}
		name, n, ok := cutVar(s[i:])
		if !ok {
			return nil, parseErr(line, "变量不合法")
		}
		if !inResponse && (name == "status" || name == "resp") {
			return nil, parseErr(line, "$"+name+" 只能写在 response 里")
		}
		flush()
		v.parts = append(v.parts, part{vr: name})
		i += n
	}
	flush()
	return v, nil
}

func cutVar(s string) (string, int, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", 0, false
	}
	rest := s[1:]
	if strings.HasPrefix(rest, "query.") || strings.HasPrefix(rest, "header.") {
		dot := strings.IndexByte(rest, '.')
		i := dot + 1
		for i < len(rest) {
			r, size := utf8.DecodeRuneInString(rest[i:])
			if r == utf8.RuneError && size == 1 {
				return "", 0, false
			}
			if varStop(r) {
				break
			}
			i += size
		}
		return rest[:i], 1 + i, true
	}
	i := 0
	for i < len(rest) && nameByte(rest[i]) {
		i++
	}
	if i == 0 {
		return "", 0, false
	}
	return rest[:i], 1 + i, true
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func varStop(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '"', '\'', '`', '(', ')', '{', '}', ';', ',':
		return true
	default:
		return false
	}
}

func matchMethod(s string) bool {
	return s == "*" || lettersOnly(s)
}

func lettersOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 'A' || (c > 'Z' && c < 'a') || c > 'z' {
			return false
		}
	}
	return true
}

func splitMatch(hostpath string, line int) (string, string, error) {
	slash := strings.IndexByte(hostpath, '/')
	if slash < 0 {
		return "", "", parseErr(line, "路径必须以 / 开头")
	}
	host, path := hostpath[:slash], hostpath[slash:]
	if err := validateHost(host); err != nil {
		return "", "", parseErr(line, "主机不合法")
	}
	if err := validatePath(path, line); err != nil {
		return "", "", err
	}
	return host, path, nil
}

func validatePath(path string, line int) error {
	if !strings.HasPrefix(path, "/") {
		return parseErr(line, "路径必须以 / 开头")
	}
	if strings.Contains(path, "?") {
		return parseErr(line, "查询串不参与匹配")
	}
	segs := strings.Split(path, "/")
	seen := make(map[string]struct{})
	for i := 1; i < len(segs); i++ {
		seg := segs[i]
		if strings.Contains(seg, "*") {
			if seg != "*" || i != len(segs)-1 {
				return parseErr(line, "* 只能放在路径末尾")
			}
			continue
		}
		if !strings.HasPrefix(seg, ":") {
			continue
		}
		name := seg[1:]
		if !paramName(name) {
			return parseErr(line, "路径参数不合法")
		}
		if _, ok := seen[name]; ok {
			return parseErr(line, "路径参数重复")
		}
		seen[name] = struct{}{}
	}
	return nil
}

func paramName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !nameByte(name[i]) {
			return false
		}
	}
	return true
}

var errBadHost = errors.New("bad host")

func validateHost(s string) error {
	if s == "" {
		return errBadHost
	}
	for _, r := range s {
		if r > unicode.MaxASCII || unicode.IsSpace(r) {
			return errBadHost
		}
	}
	if strings.Contains(s, "://") || strings.Contains(s, "/") || strings.Contains(s, "@") || (strings.Contains(s, "*") && !strings.HasPrefix(s, "*.")) {
		return errBadHost
	}
	rest := s
	wildcard := false
	if strings.HasPrefix(s, "*.") {
		wildcard = true
		rest = s[2:]
		if rest == "" || strings.Contains(rest, "*") {
			return errBadHost
		}
	}
	bracketed := strings.HasPrefix(rest, "[")
	host, portText, err := splitHostPort(rest)
	if err != nil {
		return err
	}
	if bracketed && net.ParseIP(host) == nil {
		return errBadHost
	}
	if portText != "" {
		n, convErr := strconv.Atoi(portText)
		if convErr != nil || n < 1 || n > 65535 || portText != strconv.Itoa(n) {
			return errBadHost
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if wildcard {
			return errBadHost
		}
		return nil
	}
	if !validDNS(host) {
		return errBadHost
	}
	return nil
}

func splitHostPort(s string) (string, string, error) {
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end <= 1 {
			return "", "", errBadHost
		}
		host := s[1:end]
		tail := s[end+1:]
		if tail == "" {
			return host, "", nil
		}
		if len(tail) < 2 || tail[0] != ':' {
			return "", "", errBadHost
		}
		port := tail[1:]
		if port == "" {
			return "", "", errBadHost
		}
		return host, port, nil
	}
	if strings.Count(s, ":") > 1 {
		return "", "", errBadHost
	}
	host, port, ok := strings.Cut(s, ":")
	if !ok {
		return s, "", nil
	}
	if port == "" {
		return "", "", errBadHost
	}
	return host, port, nil
}

func validDNS(host string) bool {
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			default:
				return false
			}
		}
	}
	return true
}
