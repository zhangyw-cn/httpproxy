# Mock Rules Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let one active `.mock` profile return a response, or change the request and then the upstream response, using the rule language in the spec.

**Architecture:** `internal/mock` parses a profile into an immutable program and evaluates one request against it. `config.yaml` stores `mock_profile`. Profile files live in `.httpproxy/mocks/`. The API mirrors hosts. The proxy snapshots the program when request headers are in hand, before dialing. The UI edits the file text the same way Hosts does.

**Tech Stack:** Go 1.24.4, existing `net/http` proxy, React 19, TypeScript, Vite, `node --test`. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-14-mock-rules-design.md`

## Global Constraints

- Keywords are English. Directives end with `;`. Blocks (`rule`, `if`, `else`, `return`, `request`, `response`) do not.
- A file is UTF-8, at most 1048576 bytes, and at most 100 `rule` blocks. Parse failures do not write the file.
- Parse errors that have a line are `第 N 行：` plus the reason, `N` starting at 1. File-level errors, with no line: `规则超过 100 条`, `配置文件不能超过 1 MiB`, `配置文件必须是 UTF-8`.
- Runtime failures use `mock rule failed: ` plus one of: `body exceeds 1048576 bytes`, `invalid UTF-8`, `comparison is not an integer`, `method is invalid`, `path must start with /`, `path is invalid`, `query is invalid`. The HTTP body is that sentence plus `\n`. `flow.Error` is the sentence without the extra newline. `path is invalid` means the rewritten path cannot be written as a request line, so the proxy does not dial. `query is invalid` means a rule read a query string that is not valid percent-encoding.
- `$status` and `$resp` are legal only inside `response`. Anywhere else is a parse error `第 N 行：$status 只能写在 response 里` (use `$resp` in the message when that is the variable).
- `return` and `forward` in one branch: `第 N 行：return 和 forward 不能同时出现`.
- A missing path, or a path that does not start with `/`: `第 N 行：路径必须以 / 开头`.
- `*` only as the last path segment: `第 N 行：* 只能放在路径末尾`.
- Duplicate `:name` in one match: `第 N 行：路径参数重复`.
- Nested `if`: `第 N 行：if 不能嵌套`.
- `body` JSON that is not an object or array, has a trailing comma, or contains `$` outside a string: `第 N 行：JSON 无效`.
- `body { ... };` and `body json { ... };` are the same. `body [ ... ];` and `body json [ ... ];` are the same. Quoted and backtick bodies are raw text.
- JSON is re-encoded as one line. Object key order follows the file. Interpolated string values are JSON-escaped. `$$` is one `$`. A missing variable is empty.
- A block with JSON body and no `Content-Type` header directive adds `Content-Type: application/json`. `header Content-Type "";` counts as written.
- Host patterns follow capture-host rules: omitted port matches 80 and 443, `*.example.com` does not match `example.com`, host compare is case-insensitive.
- `:name` is one segment. `name` is one or more of letters, digits, `_`. Trailing `*` matches the rest of the path, including empty, so `/v1/*` matches `/v1`, `/v1/`, and `/v1/a/b`.
- Query string is not part of the match. `$path` is the client path plus query, for example `/v1/users/1?x=1`. `$host` has no port. `$method`, `$path`, `$host`, `$body`, and path params are the original client request.
- First matching rule wins. `if` / `else if` / `else` pick one branch. No `else` and no true `if` means forward unchanged and do not buffer the body. `if` conditions that read `$body` are the exception: the body is read before the branch is chosen.
- Once a branch is selected, read the request body up to 1048576 bytes. Over the limit, fail and do not forward a truncated body. Invalid UTF-8 fails only when that body is interpolated. Unreplaced forwarded bytes stay as received.
- `response` reads `$resp` or replaces the body only after buffering the upstream body with the same limit. Status-only and header-only response edits stream the upstream body.
- `forward` does not change the host, `Host`, or TLS server name. Hosts still only changes the dial address.
- WebSocket (HTTP/1.1 `Upgrade: websocket`, and HTTP/2 CONNECT with `:protocol` `websocket`) skips Mock.
- Capture off, or a capture rule that does not record, still applies Mock and writes no flow. An active profile decrypts HTTPS whose host matches any rule even when capture would tunnel. Other HTTPS stays on the capture policy.
- `mock_profile: ""` means off. A missing or null YAML key reads as `""` and does not rewrite the file. New YAML writes the key after `hosts_profile`. `PUT /api/config` requires a string `mock_profile`. English error: `mock_profile must be a string`. HTTP 400: `Mock 配置名必须是字符串`.
- Profile names use the hosts name rules. Directory `.httpproxy/mocks/` is `0700`. Files are `0644`, suffix `.mock`, replaced by temp file plus rename.
- API: `GET/POST /api/mocks`, `PUT /api/mocks` with `{"active":"..."}`, `GET/PUT /api/mocks/{name}`, `POST /api/mocks/{name}/rename`, `DELETE /api/mocks/{name}`. Status codes and `error` strings are the table in spec section 7. Save body is `{"content":"..."}`. Save success is `{"name","rules"}`. List is `{"active","active_error","profiles":[{"name","rules","error"}]}`.
- Flow list and detail include `mock_rule` when a branch ran. Detail also includes `mock_profile`. `mock_upstream` is present only for a `forward` branch that executed at least one request or response directive, and only after an upstream status exists. Its `headers` are only the request headers the rule set or cleared. An empty value means cleared.
- UI copy is the spec section 6 text, including the placeholder rule, the discard confirm `未保存的修改会丢失，继续？`, and the two CA hints.
- `git add` only the paths named in the task. Never `git add -A`. No new module dependency and no browser automation test. After the UI task, open the app and exercise Mock edit, home switch, and a mocked flow detail by hand.

## File Structure

| Path | Responsibility |
| --- | --- |
| `internal/mock/parse.go` | Scan and parse a profile into a `Program` |
| `internal/mock/parse_test.go` | Syntax errors and successful shape |
| `internal/mock/eval.go` | Match, variables, `return`, request edits, response edits |
| `internal/mock/eval_test.go` | Match order, branches, JSON, limits |
| `internal/mock/files.go` | `.mock` profile directory |
| `internal/mock/files_test.go` | Name, write, rename, delete |
| `internal/config/value.go`, `session.go` | `mock_profile` |
| `internal/api/mocks.go`, `server.go`, `overview.go` | REST, refresh, overview fields |
| `internal/flow/flow.go` | `mock_rule`, `mock_profile`, `mock_upstream` |
| `internal/proxy/mock.go`, `http1.go`, `http2.go` | Apply a program before dial |
| `internal/proxy/mock_test.go` | Return, forward, HTTPS decrypt, WebSocket skip |
| `cmd/httpproxy/main.go` | Open the mocks directory and install the active program |
| `web/src/mockView.ts`, `web/mockView.test.ts` | CA hint and Mock mark |
| `web/src/components/MockPane.tsx` | Editor, same behavior as Hosts |
| `web/src/components/ActivityBar.tsx`, `HomePane.tsx`, `App.tsx` | Entry and home row |
| `web/src/components/FlowTable.tsx`, `FlowDetail.tsx`, `columns.ts`, `types.ts`, `api.ts` | Badge and upstream section |
| `README.md` | Directory, YAML key, and what Mock does |

---

### Task 1: Parse a profile

**Files:**
- Create: `internal/mock/parse.go`
- Create: `internal/mock/parse_test.go`
- Test: `internal/mock/parse_test.go`

**Interfaces:**
- Consumes: nothing
- Produces:
  - `const MaxRules = 100` and `const MaxBytes = 1048576`
  - `type ParseError struct { Line int; Msg string }` with `Error()` as in Global Constraints
  - `func Parse(src []byte) (*Program, error)`
  - `func Empty() *Program`
  - `func (p *Program) RuleCount() int`
  - `func (p *Program) MatchLines() []string` — each line is `GET api.example.com/health` with no `rule` prefix

- [ ] **Step 1: Write the failing test**

Create `internal/mock/parse_test.go`:

```go
func TestParseReturnAndForward(t *testing.T) {
	src := []byte(`
rule GET api.example.com/health {
    return { status 200; body "ok"; }
}
rule POST api.example.com/v1/orders {
    request { header X-Debug 1; }
    forward;
    response {
        if ($status >= 500) {
            status 200;
            body { "error": "mock" };
        }
    }
}
`)
	p, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if p.RuleCount() != 2 {
		t.Fatalf("rules %d", p.RuleCount())
	}
	got := p.MatchLines()
	want := []string{"GET api.example.com/health", "POST api.example.com/v1/orders"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%#v", got)
	}
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{"both", "rule GET api.example.com/a {\n return { status 200; }\n forward;\n}\n", "第 3 行：return 和 forward 不能同时出现"},
		{"path", "rule GET api.example.com {\n return { status 200; }\n}\n", "第 1 行：路径必须以 / 开头"},
		{"star", "rule GET api.example.com/*/x {\n return { status 200; }\n}\n", "第 1 行：* 只能放在路径末尾"},
		{"dup", "rule GET api.example.com/:id/:id {\n return { status 200; }\n}\n", "第 1 行：路径参数重复"},
		{"nest", "rule GET api.example.com/a {\n if ($query.a = 1) {\n  if ($query.b = 1) { return { status 200; } }\n }\n}\n", "第 3 行：if 不能嵌套"},
		{"status var", "rule GET api.example.com/a {\n return { body \"$status\"; }\n}\n", "第 2 行：$status 只能写在 response 里"},
		{"json", "rule GET api.example.com/a {\n return { body { \"a\": $id }; }\n}\n", "第 2 行：JSON 无效"},
		{"too many", strings.Repeat("rule GET api.example.com/a { return { status 200; } }\n", 101), "规则超过 100 条"},
		{"size", strings.Repeat(" ", MaxBytes+1), "配置文件不能超过 1 MiB"},
		{"utf8", "\xff", "配置文件必须是 UTF-8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v want %s", err, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/mock/ -count=1 -run 'TestParse'`

Expected: FAIL because `Parse` is undefined.

- [ ] **Step 3: Write the parser**

Create `internal/mock/parse.go`. Scanner skips whitespace and `#` comments outside strings. Tokens: identifiers (a run that is not space, `;`, `{}()[]`, or a quote), strings (`"` with `\\` `\"` `\n`, and backticks with no escapes), numbers, and the single characters `{}()[];,=`. `!=`, `>=`, `<=` are two-character tokens. Keywords are identifiers matched later: `rule`, `if`, `else`, `return`, `request`, `forward`, `response`, `status`, `header`, `body`, `json`, `method`, `path`, `and`, `contains`.

AST, unexported:

```go
type Program struct{ rules []rule }

type rule struct {
    method, host, path string // path includes the leading /
    line int
    branches []branch // len 1 and cond empty means unconditional
}

type branch struct {
    cond []cmp // AND. empty means else
    ret  *block
    fwd  *forward
}

type cmp struct {
    left, right string
    op string // "=", "!=", "contains", ">", ">=", "<", "<="
    line int
}

type forward struct {
    req, resp *block
}

type block struct {
    line int
    status int // 0 means omitted
    headers []headerOp
    body *bodyTpl
    method, path *value // request block only
    ifs []branch       // response block only; mutually exclusive with the fields above
}

type value struct {
    parts []part // literal text and variables, already unescaped
    line int
}

type part struct {
    lit string
    vr  string // empty, or "id", "query.q", "header.Accept", "body", "method", "path", "host", "status", "resp"
}

type bodyTpl struct {
    raw *value
    json json.RawMessage // nil when raw
    line int
}
```

`Parse` checks size and UTF-8 first. It then parses rules until EOF. More than `MaxRules` returns `ParseError{Msg: "规则超过 100 条"}`. A match line is split on the first `/` into host and path. Validate host with the same character rules as `internal/capture.parseRule` (no path, no `://`). Validate `:name` and trailing `*`. Store `MatchLines()` as `method + " " + host + path`.

A `return` block and a `forward` in the same branch return the both-actions error at the `forward` or second `return` line. `response` may contain either direct directives or `if` branches, not both (`第 N 行：response 里不能同时写直接改动和 if`). Scan every `value` and every JSON string for `$`. `$$` is a literal `$` part stored as lit `"$"`. A variable is `$` plus `[A-Za-z0-9_]+`, or `$query.` / `$header.` plus the following run of characters other than whitespace, quotes, parentheses, braces, semicolon, or comma. `$status` and `$resp` outside a `response` block are the save error above.

JSON body: after optional keyword `json`, decode one JSON value with `encoding/json`. It must be an object or array. Walk strings with a `json.Decoder` token loop that preserves object key order in a private `ordered` type, but store the original `json.RawMessage` plus the list of string variable locations. Reject `$` that the JSON decoder reports as invalid syntax with `JSON 无效`.

`Empty()` returns a non-nil program with no rules. `RuleCount` and `MatchLines` read that slice.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/mock/ -count=1 -run 'TestParse'`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/mock/parse.go internal/mock/parse_test.go
git commit -m "feat: parse mock rule profiles"
```

---

### Task 2: Match and evaluate

**Files:**
- Create: `internal/mock/eval.go`
- Create: `internal/mock/eval_test.go`
- Test: `internal/mock/eval_test.go`

**Interfaces:**
- Consumes: `Parse`, `Program`, `MaxBytes` from Task 1
- Produces:
  - `type Request struct { HTTPS bool; Method, Authority, Path string; Header http.Header; Body []byte; BodyKnown bool }`
  - `type Kind int` with `KindPass`, `KindReturn`, `KindForward`
  - `type HeaderOp struct { Name, Value string }`
  - `type Outcome struct { Kind Kind; Rule string; Status int; Headers []HeaderOp; Body []byte; Method, Path string; ReqHeaders []HeaderOp; ReqBody []byte; ReqBodySet bool; needResp bool }`
  - `type RespChange struct { StatusSet bool; Status int; Headers []HeaderOp; BodySet bool; Body []byte }`
  - `var ErrNeedBody = errors.New("mock: need request body")`
  - `var ErrNeedResp = errors.New("mock: need response body")`
  - `func (p *Program) HostMayMatch(authority string) bool`
  - `func (p *Program) Eval(req Request) (Outcome, error)`
  - `func (o Outcome) ApplyResponse(status int, header http.Header, body []byte, bodyKnown bool) (RespChange, error)`
  - `type RuntimeError struct { Msg string }` whose `Error()` is `mock rule failed: ` + `Msg`

- [ ] **Step 1: Write the failing test**

Create `internal/mock/eval_test.go`. Import `errors`, `net/http`, `strings`, and `testing`. Add a helper `req(method, authority, path string) Request` that sets `Header` to an empty `http.Header`. Then:

```go
func TestEvalReturnUsesFirstBranch(t *testing.T) {
	p := mustParse(t, `
rule GET api.example.com/v1/users/:id {
    if ($query.admin = 1) {
        return { status 200; body { "id": "$id", "role": "admin" }; }
    }
    else {
        return { status 200; body { "id": "$id", "role": "user" }; }
    }
}
rule GET api.example.com/v1/* {
    return { status 404; body "no"; }
}
`)
	out, err := p.Eval(Request{
		HTTPS: true, Method: "get", Authority: "api.example.com",
		Path: "/v1/users/42?admin=1", Header: http.Header{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Kind != KindReturn || out.Rule != "GET api.example.com/v1/users/:id" || out.Status != 200 {
		t.Fatalf("%#v", out)
	}
	if string(out.Body) != `{"id":"42","role":"admin"}` {
		t.Fatalf("body %s", out.Body)
	}
	if !hasHeader(out.Headers, "Content-Type", "application/json") {
		t.Fatalf("headers %#v", out.Headers)
	}
}

func TestEvalSkipsRuleWhenIfFails(t *testing.T) {
	p := mustParse(t, `rule GET api.example.com/a { if ($query.admin = 1) { return { status 201; } } }`)
	out, err := p.Eval(Request{Method: "GET", Authority: "api.example.com", Path: "/a", Header: http.Header{}})
	if err != nil || out.Kind != KindPass {
		t.Fatalf("%v %#v", err, out)
	}
}

func TestEvalForwardAndResponse(t *testing.T) {
	p := mustParse(t, `
rule POST api.example.com/v1/orders {
    request { header X-Debug 1; }
    forward;
    response {
        if ($status >= 500) {
            status 200;
            body { "error": "mock" };
        }
    }
}`)
	out, err := p.Eval(Request{Method: "POST", Authority: "api.example.com:443", Path: "/v1/orders", Header: http.Header{}})
	if err != nil || out.Kind != KindForward || len(out.ReqHeaders) != 1 {
		t.Fatalf("%v %#v", err, out)
	}
	ch, err := out.ApplyResponse(502, http.Header{}, nil, true)
	if err != nil || !ch.StatusSet || ch.Status != 200 || string(ch.Body) != `{"error":"mock"}` {
		t.Fatalf("%v %#v", err, ch)
	}
	ch, err = out.ApplyResponse(200, http.Header{}, []byte("up"), true)
	if err != nil || ch.StatusSet || ch.BodySet {
		t.Fatalf("kept upstream %#v %v", ch, err)
	}
}

func TestEvalNeedsBodyAndEscapes(t *testing.T) {
	p := mustParse(t, `rule POST api.example.com/a { return { body { "q": "$body" }; } }`)
	_, err := p.Eval(Request{Method: "POST", Authority: "api.example.com", Path: "/a", Header: http.Header{}})
	if !errors.Is(err, ErrNeedBody) {
		t.Fatalf("%v", err)
	}
	out, err := p.Eval(Request{
		Method: "POST", Authority: "api.example.com", Path: "/a",
		Header: http.Header{}, Body: []byte("a\"b"), BodyKnown: true,
	})
	if err != nil || string(out.Body) != `{"q":"a\"b"}` {
		t.Fatalf("%v %s", err, out.Body)
	}
}

func TestHostMayMatch(t *testing.T) {
	p := mustParse(t, "rule GET api.example.com/a { return { status 200; } }\nrule GET *.example.com/b { return { status 200; } }\n")
	if !p.HostMayMatch("api.example.com:443") || p.HostMayMatch("other.test:443") {
		t.Fatal("host match")
	}
	if p.HostMayMatch("api.example.com:8443") {
		t.Fatal("omitted port must not match 8443")
	}
	if !p.HostMayMatch("cdn.example.com:443") || p.HostMayMatch("example.com:443") {
		t.Fatal("wildcard host")
	}
}

func TestEvalElseIfAndIntegerFailure(t *testing.T) {
	p := mustParse(t, `
rule GET api.example.com/a {
    if ($query.n = 1 and $path contains /a) {
        return { status 201; }
    }
    else if ($query.n = 2) {
        return { status 202; }
    }
    else {
        return { status 203; }
    }
}
rule POST api.example.com/b {
    forward;
    response { if ($status >= $query.n) { status 200; } }
}`)
	out, err := p.Eval(Request{Method: "GET", Authority: "api.example.com", Path: "/a?n=2", Header: http.Header{}})
	if err != nil || out.Status != 202 {
		t.Fatalf("%v %#v", err, out)
	}
	out, err = p.Eval(Request{Method: "POST", Authority: "api.example.com", Path: "/b?n=no", Header: http.Header{}})
	if err != nil || out.Kind != KindForward {
		t.Fatal(err)
	}
	_, err = out.ApplyResponse(500, http.Header{}, nil, true)
	if err == nil || err.Error() != "mock rule failed: comparison is not an integer" {
		t.Fatalf("%v", err)
	}
}

func TestBodyJSONAlias(t *testing.T) {
	literal := "rule GET api.example.com/:id { return { body { \"k\": \"$id\" }; } }\n"
	a := mustParse(t, literal)
	b := mustParse(t, strings.Replace(literal, "body {", "body json {", 1))
	in := Request{Method: "GET", Authority: "api.example.com", Path: "/a", Header: http.Header{}}
	left, err := a.Eval(in)
	if err != nil {
		t.Fatal(err)
	}
	right, err := b.Eval(in)
	if err != nil || string(left.Body) != string(right.Body) || string(left.Body) != `{"k":"a"}` {
		t.Fatalf("%v %s %s", err, left.Body, right.Body)
	}
}
```

`mustParse` fatals on `Parse` error. `hasHeader` compares header names case-insensitively.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/mock/ -count=1 -run 'TestEval|TestHost|TestBody'`

Expected: FAIL because `Eval` is undefined.

- [ ] **Step 3: Implement match and eval**

In `internal/mock/eval.go`:

`HostMayMatch` and `Eval` split `authority` with `net.SplitHostPort`. When the port is absent, an omitted-port pattern still matches. An explicit pattern port matches only that port. Each rule host is parsed the same way as capture rules: optional `*.` prefix, optional port, IP or DNS. Omitted pattern port matches only 80 and 443. `*.example.com` matches a longer name that ends in `.example.com`.

`Eval` walks rules in order. Method `*` matches all. Otherwise compare uppercased methods. Path match walks segments. A final pattern `*` matches any remainder including none. `:name` captures one non-empty segment. Query is stripped before the walk and kept for `$query` and `$path`.

Before testing `if`, if any condition in that rule references `$body` and `!req.BodyKnown`, return `ErrNeedBody`. Conditions are text for `=`, `!=`, and `contains` (case-sensitive substring). Numeric operators parse both sides with `strconv.Atoi` after interpolation. Failure is `&RuntimeError{Msg: "comparison is not an integer"}`. Missing variables interpolate as empty. The first true `if` wins. An empty condition is `else`. No winner returns `KindPass`.

A selected `return` interpolates headers and body. JSON uses the ordered structure from Task 1, interpolates string values, and `json.Marshal`s without added indentation. Marshal of an ordered object writes keys in file order. Status 0 becomes 200. Append `Content-Type: application/json` when the block has JSON and no Content-Type directive. `$body` with `!BodyKnown` returns `ErrNeedBody`. `!utf8.Valid` on a body that is interpolated returns `&RuntimeError{Msg: "invalid UTF-8"}`.

A selected `forward` fills `ReqHeaders`, and `Method` / `Path` / `ReqBody` only when those directives exist. `ReqBodySet` is true when `body` was written. After interpolation, `method` must match `^[A-Za-z]+$` or the runtime error is `method is invalid`. `path` must start with `/` or `path must start with /`. Store the response block on the outcome for `ApplyResponse`.

`ApplyResponse` on a `KindPass` or `KindReturn` outcome returns an empty change. For `forward`, if the response block is nil or its `if`s all fail, return an empty change. If the winning response branch reads `$resp` or sets a body, and `!bodyKnown`, return `ErrNeedResp`. Otherwise apply `status`, `header`, and `body` the same way as `return`. Numeric status from the file is already an integer. Upstream `$status` is `strconv.Itoa(status)`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/mock/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/mock/eval.go internal/mock/eval_test.go
git commit -m "feat: evaluate mock rules against one request"
```

---

### Task 3: Record mock fields on a flow

**Files:**
- Modify: `internal/flow/flow.go`
- Test: `internal/flow/flow_test.go` if a summary test exists; otherwise add `internal/flow/summary_test.go`

**Interfaces:**
- Consumes: nothing from `internal/mock`
- Produces:
  - `type MockUpstream struct { Method string \`json:"method"\`; Path string \`json:"path"\`; Headers []Header \`json:"headers"\`; StatusCode int \`json:"status_code"\` }`
  - On `Flow`: `MockRule string \`json:"mock_rule,omitempty"\``, `MockProfile string \`json:"mock_profile,omitempty"\``, `MockUpstream *MockUpstream \`json:"mock_upstream,omitempty"\``
  - On `FlowSummary`: `MockRule string \`json:"mock_rule,omitempty"\``
  - `Summary()` copies `MockRule` and does not copy `MockProfile` or `MockUpstream`

- [ ] **Step 1: Write the failing test**

```go
func TestSummaryCopiesMockRuleOnly(t *testing.T) {
	f := Flow{
		ID: "1", MockRule: "GET api.example.com/a", MockProfile: "本地",
		MockUpstream: &MockUpstream{Method: "GET", Path: "/a", Headers: []Header{}, StatusCode: 200},
	}
	s := f.Summary()
	if s.MockRule != f.MockRule {
		t.Fatalf("%q", s.MockRule)
	}
	b, _ := json.Marshal(s)
	if bytes.Contains(b, []byte("mock_profile")) || bytes.Contains(b, []byte("mock_upstream")) {
		t.Fatalf("%s", b)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/flow/ -count=1 -run TestSummaryCopiesMockRuleOnly`

Expected: FAIL to compile, `MockRule` unknown.

- [ ] **Step 3: Add the fields**

Add the struct and the three fields. In `Summary()`, set `MockRule: f.MockRule`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/flow/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/flow/flow.go internal/flow/summary_test.go internal/flow/flow_test.go
git commit -m "feat: record which mock rule handled a flow"
```

---

### Task 4: `mock_profile` in config

**Files:**
- Modify: `internal/config/value.go`
- Modify: `internal/config/session.go`
- Modify: `internal/config/value_test.go`
- Test: `internal/config/value_test.go`

**Interfaces:**
- Consumes: existing `Values`, `ParseYAML`, `ParseJSON`, `MarshalYAML`, `Session.SetHostsProfile`
- Produces:
  - `Values.MockProfile string \`json:"mock_profile" yaml:"mock_profile"\``
  - `var ErrMockProfile = errors.New("mock_profile must be a string")`
  - `func (s *Session) SetMockProfile(name string, apply func(Applied)) (Applied, error)` which changes only `MockProfile`, keeps every other field, and calls `apply` after the file is saved

- [ ] **Step 1: Write the failing test**

Add a test beside the hosts-profile cases. A YAML document that omits `mock_profile` parses as `""`. `MarshalYAML` of `Defaults()` contains `hosts_profile: ""` followed later by nothing between it and `mock_profile: ""` — the new key is the next line after `hosts_profile`. `ParseJSON` rejects a body that omits `mock_profile` with `ErrMissingField`, rejects `mock_profile: 1` with `ErrMockProfile`, and accepts `"mock_profile":"本地"`.

Also call `SetMockProfile("本地", nil)` on a session whose file has `HostsProfile: "测试"` and assert the saved YAML still contains `hosts_profile: "测试"` and `mock_profile: "本地"`.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/config/ -count=1 -run 'MockProfile|HostsProfile'`

Expected: FAIL to compile or FAIL the omitted-key assertion.

- [ ] **Step 3: Implement the field**

Follow `HostsProfile` in `value.go`: add the key to `knownFields`, default `""`, YAML read of a missing or null key leaves `""`, JSON read of a non-string returns `ErrMockProfile`. Add `"mock_profile"` to the required JSON key slice immediately after `"hosts_profile"`. `MarshalYAML` writes `mock_profile: ` plus `strconv.Quote` on the line after `hosts_profile`.

`SetMockProfile` copies `SetHostsProfile`: lock, copy `s.file`, set `MockProfile`, clone `CaptureHosts`, `saveLocked`.

Update every existing JSON fixture in `value_test.go`, `session_test.go`, and `internal/api/*_test.go` that builds a full config object so it includes `"mock_profile":""`. A missing key must now fail `ParseJSON`, so those fixtures are part of making the package tests pass. Do not change their other assertions.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/config/ ./internal/api/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/config/value.go internal/config/value_test.go internal/config/session.go internal/config/session_test.go internal/api
git commit -m "feat: store the active mock profile in config"
```

---

### Task 5: Profile files

**Files:**
- Create: `internal/mock/files.go`
- Create: `internal/mock/files_test.go`
- Test: `internal/mock/files_test.go`

**Interfaces:**
- Consumes: `Parse` from Task 1, only at the API layer. This task does not parse rule text.
- Produces:
  - `func OpenProfiles(root string) (*Profiles, error)` creating `root/mocks` mode `0700`
  - `func ValidName(name string) bool` with the hosts name rules (1–64 runes, letters, digits, space, `-`, `_`, `.`, no leading `.`, not `.` or `..`)
  - `func (p *Profiles) Dir() string`
  - `func (p *Profiles) List() ([]string, error)`
  - `func (p *Profiles) Read(name string) ([]byte, error)`
  - `func (p *Profiles) Write(name string, data []byte) error` — file must already exist, temp file in the same directory, mode `0644`, then rename
  - `func (p *Profiles) Create(name string) error`
  - `func (p *Profiles) Rename(oldName, newName string) error`
  - `func (p *Profiles) Delete(name string) error`
  - `var ErrInvalidName, ErrExists, ErrNotFound` with `Error()` values `invalid profile name`, `profile already exists`, `profile not found`

- [ ] **Step 1: Write the failing test**

Use `t.TempDir()`. `OpenProfiles` creates `mocks`. `Create("本地")` writes `本地.mock`. `List` returns that name. `Write` of `[]byte("rule")` then `Read` returns it. `Create("本地")` again returns `ErrExists`. `Create("../x")` returns `ErrInvalidName`. `Rename("本地", "预发")` moves the file and `Delete("预发")` removes it. A hidden file `.keep.mock` is not listed.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/mock/ -count=1 -run 'TestProfiles|TestOpenProfiles'`

Expected: FAIL because `OpenProfiles` is undefined.

- [ ] **Step 3: Implement the directory store**

Copy the control flow of `internal/hosts/profiles.go` into `internal/mock/files.go` with suffix `.mock` and directory name `mocks`. Keep the same `cleanName` rules and the atomic `Write`. Do not import `internal/hosts`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/mock/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/mock/files.go internal/mock/files_test.go
git commit -m "feat: store mock profiles under the work directory"
```

---

### Task 6: Mock HTTP API

**Files:**
- Create: `internal/api/mocks.go`
- Create: `internal/api/mocks_test.go`
- Modify: `internal/api/server.go`
- Modify: `internal/api/overview.go`
- Modify: `cmd/httpproxy/main.go`
- Test: `internal/api/mocks_test.go`

**Interfaces:**
- Consumes: `mock.OpenProfiles`, `mock.Parse`, `mock.Program`, `mock.Empty`, `config.Session.SetMockProfile`, `proxy.Proxy`
- Produces:
  - `func (s *Server) SetMockProfiles(p *mock.Profiles)`
  - `func (s *Server) InitMock() error` — load `runtime.MockProfile`, parse it, call `proxy.SetMock`
  - `func (p *Proxy) SetMock(prog *mock.Program)` — store the program under the proxy mutex. `nil` stores `mock.Empty()`. Defined in `internal/proxy/mock.go` in this task as only the setter and `func (p *Proxy) mockProgram() *mock.Program`
  - Routes listed in Global Constraints
  - Overview JSON adds `mock_profile`, `mock_rules`, `mock_error`

- [ ] **Step 1: Write the failing test**

Start a server the way `internal/api/hosts_test.go` does, with `SetMockProfiles` on a temp root and `InitMock`. Then:

- `POST /api/mocks` `{"name":"本地"}` returns 201 and creates `mocks/本地.mock`.
- `PUT /api/mocks/本地` with a valid one-rule file returns 200 `rules: 1`.
- `PUT` with `rule GET api.example.com { return { status 200; } }` returns 400, `error` `第 1 行：路径必须以 / 开头`, and the file is unchanged.
- `PUT /api/mocks` `{"active":"本地"}` sets `mock_profile` in the saved YAML.
- `PUT /api/mocks` `{"active":"missing"}` returns 400 `配置不存在` and leaves `mock_profile` empty.
- `DELETE` of the active name returns 409 `当前启用的 Mock 配置不能删除`.
- `GET /api/overview` includes `"mock_profile":"本地"` and `"mock_rules":1`.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/ -count=1 -run TestMocks`

Expected: FAIL because the routes are not registered.

- [ ] **Step 3: Implement the handlers**

`server.go` `routes()` registers the seven paths next to the hosts routes. `Server` gains `mockProfiles *mock.Profiles` and the same active/modtime/size/error fields hosts uses.

`InitMock` reads `session` runtime `MockProfile`. Empty string calls `SetMock(mock.Empty())`. A name that does not parse returns the error to `main`, which prints `mock: %v` and exits 1, matching hosts. `main.go` calls `mock.OpenProfiles(dir.Path())` after hosts, `SetMockProfiles`, and `InitMock`.

Handlers use the status table in spec section 7. `PUT` content parses with `mock.Parse` before `Write`. Over `MaxBytes` is `配置文件不能超过 1 MiB`. When the saved name is the active profile, replace the proxy program immediately. `refreshActiveMock` stats the file on `GET /api/mocks` and `GET /api/overview`, like `refreshActiveHosts`. A bad external edit keeps the previous program and sets `active_error` to the parse `Error()` string. `overview` calls `refreshActiveMock` after `refreshActiveHosts`.

Chinese config error for `ErrMockProfile` in the existing config error map: `Mock 配置名必须是字符串`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/api/ ./internal/proxy/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/api/mocks.go internal/api/mocks_test.go internal/api/server.go internal/api/overview.go internal/api/config_http.go internal/proxy/mock.go cmd/httpproxy/main.go
git commit -m "feat: edit and activate mock profiles over HTTP"
```

---

### Task 7: Apply rules in the proxy

**Files:**
- Modify: `internal/proxy/mock.go`
- Modify: `internal/proxy/http1.go`
- Modify: `internal/proxy/http2.go`
- Create: `internal/proxy/mock_test.go`
- Test: `internal/proxy/mock_test.go`

**Interfaces:**
- Consumes: `SetMock`, `mock.Eval`, `mock.ApplyResponse`, `flow.MockRule`, `flow.MockProfile`, `flow.MockUpstream`
- Produces: `func (p *Proxy) SetMockProfileName(name string)` stored beside the program. The API `InitMock` and active-save path set the name and the program together.

- [ ] **Step 1: Write the failing test**

`TestMockReturnDoesNotDial`: httptest upstream that fatals if hit. Proxy with a program whose rule is `return` 201 body `ok` for `GET upstream/hit`. Plain HTTP through the proxy returns 201 `ok` and the sink's updated flow has `MockRule` `GET <upstream host>/hit` and nil `MockUpstream`.

`TestMockForwardRewritesRequest`: upstream records the `X-Debug` header and returns 500 `no`. Rule sets that header and, when `$status >= 500`, returns status 200 body `{"error":"mock"}`. Client sees 200 and that JSON. Flow `MockUpstream.StatusCode` is 500 and headers contain `X-Debug`.

`TestMockHTTPSDecryptsMatchingHost`: capture policy tunnel (`capture` true, `capture_https` `tunnel`, empty host list). Active program matches `example.com`. CONNECT to `example.com:443` is decrypted (client completes TLS with the proxy CA). CONNECT to `other.example.com:443` is a raw tunnel and the upstream receives the original client bytes. Use the existing cert test helper in `internal/proxy/proxy_test.go`.

`TestWebSocketSkipsMock`: an `Upgrade: websocket` request that matches a `return` rule still receives the upstream 101, not the mock body.

`TestMockBodyLimit`: a matched `return` rule and a request body of `MaxBytes+1` yields 502 whose body starts with `mock rule failed: body exceeds 1048576 bytes`. The upstream is not dialed.

`TestMockAppliesWhileCaptureIsOff`: `capture` false and a matching `return` rule still returns the mock body. The sink records no flow.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/proxy/ -count=1 -run 'TestMock|TestWebSocketSkipsMock'`

Expected: FAIL because intercept is not called.

- [ ] **Step 3: Intercept before dial**

`handleConnect`: tunnel only when `Decide(true, authority) == capture.Tunnel` and `mockProgram().HostMayMatch(authority)` is false. Otherwise keep the current MITM path.

`handleRequest` and `handleHTTP2Request`: if `isWebSocketRequest(req)` or the HTTP/2 extended CONNECT branch, do not call mock. Otherwise snapshot `prog, name := p.mockSnapshot()`. Build `mock.Request` from the client method, URL host, and `RequestURI`. Call `Eval`. On `ErrNeedBody`, read the client body with a limit of `mock.MaxBytes+1`. Over the limit writes 502 `mock rule failed: body exceeds 1048576 bytes\n`, sets `flow.Error` to the sentence without `\n`, sets `MockRule` from the outcome when `Eval` had already selected a rule, and does not dial. On a smaller body, set `Body` and `BodyKnown` and `Eval` again.

`KindPass`: continue the existing forward path. If the body was buffered, replace `req.Body` with it so the unread remainder is not lost.

`KindReturn`: write status, headers, and body to the client. Set `Content-Length`. Record the client request and this response. Set `MockRule` and `MockProfile`. Do not set `MockUpstream`.

`KindForward`: apply method, path, and header ops onto a cloned request. Empty header value deletes. When `ReqBodySet`, replace the body and `Content-Length`. Dial with the original host. On dial error, keep the existing 502 path and do not label it a mock runtime error. If `ApplyResponse` returns `ErrNeedResp`, buffer the upstream body with the same limit. Over the limit, 502 the mock runtime error and still set `MockUpstream` with the upstream status because the status was already known. Apply status and header ops. When `BodySet`, replace the body and recompute `Content-Length`. Set `MockUpstream` when the forward block contained at least one request directive or the applied response change is non-empty.

HTTP/2 writes through `http.ResponseWriter` instead of `resp.Write`. Share the decision function so both callers use it:

```go
func (p *Proxy) mockDecision(req *http.Request) (out mock.Outcome, profile string, err error)
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/proxy/ ./internal/mock/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/proxy/mock.go internal/proxy/mock_test.go internal/proxy/http1.go internal/proxy/http2.go internal/api/mocks.go
git commit -m "feat: apply mock rules before dialing upstream"
```

---

### Task 8: Mock page and capture display

**Files:**
- Create: `web/src/mockView.ts`
- Create: `web/mockView.test.ts`
- Create: `web/src/components/MockPane.tsx`
- Modify: `web/src/types.ts`
- Modify: `web/src/api.ts`
- Modify: `web/src/App.tsx`
- Modify: `web/src/components/ActivityBar.tsx`
- Modify: `web/src/components/HomePane.tsx`
- Modify: `web/src/components/FlowTable.tsx`
- Modify: `web/src/components/FlowDetail.tsx`
- Modify: `web/src/columns.ts`
- Modify: `web/package.json`
- Test: `web/mockView.test.ts`

**Interfaces:**
- Consumes: the REST shapes from Task 6 and the flow fields from Task 3
- Produces:
  - `export function caHint(capture: boolean, mockActive: boolean): string`
  - `export function mockMark(mockRule: string | undefined): string` — `"Mock"` or `""`
  - `View` includes `'mock'`

- [ ] **Step 1: Write the failing test**

`web/mockView.test.ts`:

```ts
import assert from 'node:assert/strict'
import test from 'node:test'
import { caHint, mockMark } from './src/mockView.ts'

test('ca hint depends on capture and mock', () => {
  assert.equal(caHint(false, false), '抓包关闭时不需要安装证书')
  assert.equal(caHint(false, true), '命中 Mock 规则的 HTTPS 需要安装证书')
  assert.equal(caHint(true, true), '')
})

test('mock mark is present only when a rule ran', () => {
  assert.equal(mockMark('GET api.example.com/a'), 'Mock')
  assert.equal(mockMark(undefined), '')
  assert.equal(mockMark(''), '')
})
```

Add `mockView.test.ts` to the `test` script in `web/package.json`.

- [ ] **Step 2: Run test to verify it fails**

Run: `npm test` in `web/`

Expected: FAIL because `./src/mockView.ts` does not exist.

- [ ] **Step 3: Build the page**

`caHint` and `mockMark` implement the test.

`types.ts`: add `'mock'` to `View`. Add `mock_rule?: string` to `FlowSummary`. Add `mock_profile?: string` and `mock_upstream?: { method: string; path: string; headers: Header[]; status_code: number }` to `Flow`. Add overview fields `mock_profile`, `mock_rules`, `mock_error`. Add mock list types parallel to hosts: `MockProfileInfo`, `MocksList`.

`api.ts`: `listMocks`, `createMock`, `getMock`, `saveMock`, `renameMock`, `deleteMock`, `activateMock` calling `/api/mocks` the same way the hosts functions call `/api/hosts`.

`MockPane.tsx` is the Hosts pane with hosts words replaced by Mock, endpoints replaced by the new API, and the textarea placeholder:

```nginx
rule GET api.example.com/health {
    return {
        status 200;
        body "ok";
    }
}
```

Use `font-family: var(--mono)` on that textarea. Discard confirm remains `未保存的修改会丢失，继续？`. Save error from the server `error` string is shown under the editor and the textarea value is left as typed.

`ActivityBar` inserts `{ view: 'mock', label: 'Mock', icon }` after Hosts. The icon is a 16px document with a brace, `stroke="currentColor"`.

`App.tsx` renders `MockPane` when `view === 'mock'`.

`HomePane` adds a row under Hosts: label `Mock`, text `未配置` or `当前「名字」· N 条`, a select whose empty option is `不启用`, and button `管理` that switches to the Mock view. `caHint(capture === true, activeMock !== '')` replaces the old capture-off sentence. Show `mock_error` as `当前启用的 Mock 配置有误：` plus the error.

`columns.ts` `CellFlow` gains optional `mock_rule`. Do not put the word Mock into `statusCell` text.

`FlowTable.tsx`: when `mockMark(f.mock_rule)` is non-empty, render `<span className="mock-mark">Mock</span>` after the status text. Widen the status column default from 80 to 120.

`FlowDetail.tsx` 常规 section adds `Mock 配置：` and `命中规则：` when `mock_rule` is set. When `mock_upstream` is set, add a section titled `发给上游` with method, path, each header as `name: value` (empty value shown as `(删除)`), and `上游状态码`.

- [ ] **Step 4: Run test to verify it passes**

Run: `npm test` in `web/`

Expected: PASS, including the existing tests.

- [ ] **Step 5: Check the UI in the browser**

Start the app, create a Mock profile from the new page, save the health rule, enable it from the home row, and send `curl -x http://127.0.0.1:8080 http://api.example.com/health`. The capture list shows `Mock` beside the status when capture is recording that host. The detail 常规 section shows the profile name and `GET api.example.com/health`. A save of `rule GET api.example.com { return { status 200; } }` stays on screen and shows `第 1 行：路径必须以 / 开头`.

- [ ] **Step 6: Commit**

```bash
git add web/src/mockView.ts web/mockView.test.ts web/src/components/MockPane.tsx web/src/types.ts web/src/api.ts web/src/App.tsx web/src/components/ActivityBar.tsx web/src/components/HomePane.tsx web/src/components/FlowTable.tsx web/src/components/FlowDetail.tsx web/src/columns.ts web/package.json web/src/components/MockPane.css
git commit -m "feat: edit mock profiles and mark mocked flows"
```

Only add `MockPane.css` if the pane adds a stylesheet. Otherwise leave it out of `git add`.

---

### Task 9: Document mock profiles

**Files:**
- Modify: `README.md`
- Test: `internal/ui/embed_test.go` only if a README string is asserted there. Do not change it unless a test fails.

**Interfaces:**
- Consumes: the behavior from Tasks 4–8
- Produces: README text a new user can follow

- [ ] **Step 1: Update the README**

In the work-directory tree, add `mocks/` mode `0700` and `本地.mock`. In the default YAML, add `mock_profile: ""` on the line after `hosts_profile: ""`. Add a Mock section after Hosts:

- An empty `mock_profile` leaves forwarding unchanged.
- The file language is the `rule` / `return` / `forward` form, with one short example that returns 200 `ok` for `GET api.example.com/health`.
- Enabling a profile decrypts HTTPS for hosts that appear in its rules, so those clients need the local CA even when capture is off.
- WebSocket is unchanged.
- Rules do not change the dial host. Hosts still does.

Mention the activity-bar entry **Mock** next to the Hosts bullet in the Panels section.

- [ ] **Step 2: Run the full test suite**

Run: `go test ./...` and `npm test` in `web/`

Expected: PASS

- [ ] **Step 3: Commit**

```bash
git add README.md
git commit -m "docs: describe mock profiles"
```
