package mock

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func req(method, authority, path string) Request {
	return Request{Method: method, Authority: authority, Path: path, Header: http.Header{}}
}

func mustParse(t *testing.T, src string) *Program {
	t.Helper()
	p, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func hasHeader(ops []HeaderOp, name, value string) bool {
	for _, op := range ops {
		if strings.EqualFold(op.Name, name) && op.Value == value {
			return true
		}
	}
	return false
}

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

func TestEvalEarlierStatusStreamsBody(t *testing.T) {
	p := mustParse(t, `
rule GET api.example.com/a {
    forward;
    response {
        if ($status >= 500) { status 200; }
        else if ($resp contains x) { body "y"; }
    }
}`)
	out, err := p.Eval(req("GET", "api.example.com", "/a"))
	if err != nil {
		t.Fatal(err)
	}
	ch, err := out.ApplyResponse(502, http.Header{}, nil, false)
	if err != nil || !ch.StatusSet || ch.Status != 200 || ch.BodySet {
		t.Fatalf("%v %#v", err, ch)
	}
}

func TestEvalProbeResolutions(t *testing.T) {
	t.Run("no fallthrough", func(t *testing.T) {
		p := mustParse(t, `
rule GET api.example.com/a { if ($query.admin = 1) { return { status 201; } } }
rule GET api.example.com/a { return { status 404; body "later"; } }
`)
		out, err := p.Eval(req("GET", "api.example.com", "/a"))
		if err != nil || out.Kind != KindPass || out.Rule != "" {
			t.Fatalf("%v %#v", err, out)
		}
	})
	t.Run("else and star", func(t *testing.T) {
		p := mustParse(t, `
rule GET api.example.com/v1/users/:id {
    if ($query.admin = 1) { return { status 200; body "admin"; } }
    else { return { status 200; body "user-$id"; } }
}
rule GET api.example.com/v1/* { return { status 204; } }
`)
		out, err := p.Eval(req("GET", "api.example.com", "/v1/users/7"))
		if err != nil || string(out.Body) != "user-7" {
			t.Fatalf("%v %s", err, out.Body)
		}
		for _, path := range []string{"/v1", "/v1/", "/v1/a/b"} {
			out, err = p.Eval(req("GET", "api.example.com", path))
			if err != nil || out.Status != 204 {
				t.Fatalf("%s %v %#v", path, err, out)
			}
		}
		out, err = p.Eval(req("GET", "api.example.com", "/v1/users/"))
		if err != nil || out.Status != 204 {
			t.Fatalf("empty segment %v %#v", err, out)
		}
	})
	t.Run("vars and headers", func(t *testing.T) {
		p := mustParse(t, `rule GET api.example.com/a { return { body "$method $path $host $query.a $header.accept $missing"; } }`)
		in := req("get", "API.Example.com:443", "/a?a=1&a=2")
		in.Header = http.Header{"accept": {"first", "second"}}
		out, err := p.Eval(in)
		if err != nil || string(out.Body) != "get /a?a=1&a=2 API.Example.com 1 first " {
			t.Fatalf("%v %q", err, out.Body)
		}
	})
	t.Run("content type empty and status default", func(t *testing.T) {
		p := mustParse(t, `rule GET api.example.com/a { return { body { "k": "v" }; header Content-Type ""; } }`)
		out, err := p.Eval(req("GET", "api.example.com", "/a"))
		if err != nil || string(out.Body) != `{"k":"v"}` || len(out.Headers) != 1 || out.Headers[0].Value != "" {
			t.Fatalf("%v %#v", err, out)
		}
		if hasHeader(out.Headers, "Content-Type", "application/json") {
			t.Fatal("auto content type")
		}
		p = mustParse(t, `rule GET api.example.com/a { return { body "ok"; } }`)
		out, err = p.Eval(req("GET", "api.example.com", "/a"))
		if err != nil || out.Status != 200 || string(out.Body) != "ok" || len(out.Headers) != 0 {
			t.Fatalf("%v %#v", err, out)
		}
	})
	t.Run("utf8 limit method path", func(t *testing.T) {
		p := mustParse(t, `rule POST api.example.com/a { return { body "$body"; } }`)
		_, err := p.Eval(Request{Method: "POST", Authority: "api.example.com", Path: "/a", Header: http.Header{}, Body: []byte{0xff}, BodyKnown: true})
		if err == nil || err.Error() != "mock rule failed: invalid UTF-8" {
			t.Fatalf("%v", err)
		}
		big := make([]byte, MaxBytes+1)
		_, err = p.Eval(Request{Method: "POST", Authority: "api.example.com", Path: "/a", Header: http.Header{}, Body: big, BodyKnown: true})
		if err == nil || err.Error() != "mock rule failed: body exceeds 1048576 bytes" {
			t.Fatalf("%v", err)
		}
		p = mustParse(t, `rule POST api.example.com/a { request { method "$query.m"; path "$query.p"; } forward; }`)
		out, err := p.Eval(req("POST", "api.example.com", "/a?m=1&p=no"))
		if err == nil || err.Error() != "mock rule failed: method is invalid" {
			t.Fatalf("%v", err)
		}
		out, err = p.Eval(req("POST", "api.example.com", "/a?m=PUT&p=no"))
		if err == nil || err.Error() != "mock rule failed: path must start with /" {
			t.Fatalf("%v %#v", err, out)
		}
		out, err = p.Eval(req("POST", "api.example.com", "/a?m=PUT&p=/z"))
		if err != nil || out.Method != "PUT" || out.Path != "/z" || out.Kind != KindForward {
			t.Fatalf("%v %#v", err, out)
		}
	})
	t.Run("response body and direct", func(t *testing.T) {
		p := mustParse(t, `
rule POST api.example.com/a {
    forward;
    response {
        if ($resp contains no) { status 201; body "kept"; }
        else { status 202; }
    }
}`)
		out, err := p.Eval(req("POST", "api.example.com", "/a"))
		if err != nil || !out.needResp {
			t.Fatalf("%v %#v", err, out)
		}
		_, err = out.ApplyResponse(200, nil, nil, false)
		if !errors.Is(err, ErrNeedResp) {
			t.Fatalf("%v", err)
		}
		ch, err := out.ApplyResponse(200, nil, []byte("nope"), true)
		if err != nil || !ch.StatusSet || ch.Status != 201 || string(ch.Body) != "kept" {
			t.Fatalf("%v %#v", err, ch)
		}
		ch, err = out.ApplyResponse(200, nil, []byte("ok"), true)
		if err != nil || ch.Status != 202 || ch.BodySet {
			t.Fatalf("%v %#v", err, ch)
		}
		p = mustParse(t, `rule POST api.example.com/a { forward; response { header X-A ""; status 204; } }`)
		out, err = p.Eval(req("POST", "api.example.com", "/a"))
		if err != nil {
			t.Fatal(err)
		}
		ch, err = out.ApplyResponse(500, nil, nil, false)
		if err != nil || !ch.StatusSet || ch.Status != 204 || len(ch.Headers) != 1 || ch.Headers[0].Value != "" || ch.BodySet {
			t.Fatalf("%v %#v", err, ch)
		}
		if _, err = (Outcome{Kind: KindReturn}).ApplyResponse(500, nil, nil, false); err != nil {
			t.Fatal(err)
		}
		p = mustParse(t, `rule POST api.example.com/a { forward; response { if ($status >= 500) { body "err"; } } }`)
		out, err = p.Eval(req("POST", "api.example.com", "/a"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = out.ApplyResponse(502, nil, nil, false); !errors.Is(err, ErrNeedResp) {
			t.Fatalf("static body %v", err)
		}
		ch, err = out.ApplyResponse(200, nil, nil, false)
		if err != nil || ch.StatusSet || ch.BodySet {
			t.Fatalf("miss %v %#v", err, ch)
		}
		p = mustParse(t, `rule POST api.example.com/a { forward; response { if ($status >= $query.n) { status 201; } } }`)
		out, err = p.Eval(req("POST", "api.example.com", "/a?n=100"))
		if err != nil {
			t.Fatal(err)
		}
		ch, err = out.ApplyResponse(150, nil, nil, true)
		if err != nil || !ch.StatusSet || ch.Status != 201 || ch.BodySet {
			t.Fatalf("query status %v %#v", err, ch)
		}
		ch, err = out.ApplyResponse(50, nil, nil, true)
		if err != nil || ch.StatusSet || ch.BodySet {
			t.Fatalf("below %v %#v", err, ch)
		}
	})
	t.Run("json dollar and host port", func(t *testing.T) {
		p := mustParse(t, "rule GET api.example.com/:id { return { body { \"$$$id\": \"a$$b$id\" }; } }\n")
		out, err := p.Eval(req("GET", "api.example.com", "/zz"))
		if err != nil || string(out.Body) != `{"$zz":"a$bzz"}` {
			t.Fatalf("%v %s", err, out.Body)
		}
		text := p.rules[0].branches[0].ret.body.tree.fields[0].val.text
		if text != "a$$b$id" {
			t.Fatalf("mutated template %q", text)
		}
		p = mustParse(t, "rule GET api.example.com:8443/a { return { status 200; } }\n")
		if !p.HostMayMatch("api.example.com:8443") || p.HostMayMatch("api.example.com") || p.HostMayMatch("api.example.com:443") {
			t.Fatal("explicit port")
		}
		p = mustParse(t, "rule GET *.example.com/b { return { status 200; } }\n")
		if !p.HostMayMatch("CDN.Example.COM:80") || p.HostMayMatch("example.com") {
			t.Fatal("wildcard case")
		}
		if p.HostMayMatch("[::1]:443") {
			t.Fatal("unrelated ip")
		}
		ip := mustParse(t, "rule GET [::1]/a { return { status 200; } }\n")
		if !ip.HostMayMatch("[::1]:443") || !ip.HostMayMatch("[::1]") || ip.HostMayMatch("[::1]:8443") {
			t.Fatal("ipv6")
		}
		out, err = ip.Eval(req("GET", "[::1]:80", "/a"))
		if err != nil || out.Kind != KindReturn {
			t.Fatalf("%v %#v", err, out)
		}
	})
	t.Run("condition body and dollar", func(t *testing.T) {
		p := mustParse(t, `rule GET api.example.com/a { if ($query.a = 0 and $body = x) { return { status 201; } } else { return { status 202; } } }`)
		_, err := p.Eval(req("GET", "api.example.com", "/a?a=9"))
		if !errors.Is(err, ErrNeedBody) {
			t.Fatalf("%v", err)
		}
		out, err := p.Eval(Request{Method: "GET", Authority: "api.example.com", Path: "/a?a=0", Header: http.Header{}, Body: []byte("x"), BodyKnown: true})
		if err != nil || out.Status != 201 {
			t.Fatalf("%v %#v", err, out)
		}
		p = mustParse(t, "rule GET api.example.com/a { if ($$ = \"$$\") { return { status 200; body \"$query.q\"; } } }\n")
		out, err = p.Eval(req("GET", "api.example.com", "/a?q=%24"))
		if err != nil || out.Status != 200 || string(out.Body) != "$" {
			t.Fatalf("%v %q %#v", err, out.Body, out)
		}
	})
	t.Run("request json and duplicates", func(t *testing.T) {
		p := mustParse(t, `rule POST api.example.com/a { request { header X-A 1; header x-a 2; body { "n": "$id" }; } forward; }`)
		// path has no :id; missing var is empty
		out, err := p.Eval(req("POST", "api.example.com:80", "/a"))
		if err != nil || !out.ReqBodySet || string(out.ReqBody) != `{"n":""}` || len(out.ReqHeaders) != 2 {
			t.Fatalf("%v %#v", err, out)
		}
		if out.ReqHeaders[0].Name != "x-a" || out.ReqHeaders[0].Value != "2" {
			t.Fatalf("%#v", out.ReqHeaders)
		}
		if !hasHeader(out.ReqHeaders, "Content-Type", "application/json") {
			t.Fatalf("%#v", out.ReqHeaders)
		}
	})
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

func TestEvalComparisonsAndJSONText(t *testing.T) {
	star := mustParse(t, `rule * api.example.com/Ab { return { body "any"; } }`)
	out, err := star.Eval(req("POST", "api.example.com", "/Ab"))
	if err != nil || string(out.Body) != "any" {
		t.Fatalf("star %v %q", err, out.Body)
	}
	out, err = star.Eval(req("POST", "api.example.com", "/ab"))
	if err != nil || out.Kind != KindPass {
		t.Fatalf("path case %v %#v", err, out)
	}

	contains := mustParse(t, `
rule GET api.example.com/a {
    if ($query.q contains Ab) { return { body "yes"; } }
    else { return { body "no"; } }
}`)
	out, err = contains.Eval(req("GET", "api.example.com", "/a?q=Ab"))
	if err != nil || string(out.Body) != "yes" {
		t.Fatalf("contains %v %q", err, out.Body)
	}
	out, err = contains.Eval(req("GET", "api.example.com", "/a?q=ab"))
	if err != nil || string(out.Body) != "no" {
		t.Fatalf("contains case %v %q", err, out.Body)
	}

	neq := mustParse(t, `
rule GET api.example.com/a {
    if ($query.q != 1) { return { body "ne"; } }
    else { return { body "eq"; } }
}`)
	out, err = neq.Eval(req("GET", "api.example.com", "/a?q=2"))
	if err != nil || string(out.Body) != "ne" {
		t.Fatalf("!= %v %q", err, out.Body)
	}
	out, err = neq.Eval(req("GET", "api.example.com", "/a?q=1"))
	if err != nil || string(out.Body) != "eq" {
		t.Fatalf("= %v %q", err, out.Body)
	}

	neg := mustParse(t, `rule GET api.example.com/a { if ($query.n < -1) { return { body "low"; } } else { return { body "high"; } } }`)
	out, err = neg.Eval(req("GET", "api.example.com", "/a?n=-2"))
	if err != nil || string(out.Body) != "low" {
		t.Fatalf("negative %v %q", err, out.Body)
	}
	out, err = neg.Eval(req("GET", "api.example.com", "/a?n=-1"))
	if err != nil || string(out.Body) != "high" {
		t.Fatalf("boundary %v %q", err, out.Body)
	}

	bad := mustParse(t, `rule GET api.example.com/a { return { body "$query.q"; } }`)
	_, err = bad.Eval(req("GET", "api.example.com", "/a?q=%zz"))
	if err == nil || err.Error() != "mock rule failed: query is invalid" {
		t.Fatalf("query %v", err)
	}
	plain := mustParse(t, `rule GET api.example.com/a { return { body "ok"; } }`)
	out, err = plain.Eval(req("GET", "api.example.com", "/a?q=%zz"))
	if err != nil || string(out.Body) != "ok" {
		t.Fatalf("unused query %v %q", err, out.Body)
	}

	jsonBody := mustParse(t, "rule GET api.example.com/a { return { body { \"b\": \"x&y<z>\", \"a\": 1 }; } }\n")
	out, err = jsonBody.Eval(req("GET", "api.example.com", "/a"))
	if err != nil || string(out.Body) != `{"b":"x&y<z>","a":1}` {
		t.Fatalf("json %v %s", err, out.Body)
	}

	fwd := mustParse(t, `
rule POST api.example.com/a {
    request { body "changed"; }
    forward;
    response { body "$body"; }
}`)
	in := req("POST", "api.example.com", "/a")
	in.Body = []byte("client")
	in.BodyKnown = true
	out, err = fwd.Eval(in)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := out.ApplyResponse(200, nil, []byte("upstream"), true)
	if err != nil || string(ch.Body) != "client" {
		t.Fatalf("client body %v %q", err, ch.Body)
	}
}
