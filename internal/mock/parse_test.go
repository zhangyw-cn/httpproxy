package mock

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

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
		{"query", "rule GET api.example.com/a?x=1 {\n return { status 200; }\n}\n", "第 1 行：查询串不参与匹配"},
		{"space", "rule GET api.example.com/a {\n if ($query.a=1) { return { status 200; } }\n}\n", "第 2 行：比较符两边要留空格"},
		{"dup status", "rule GET api.example.com/a {\n return { status 200; status 201; }\n}\n", "第 2 行：这条指令重复了"},
		{"if in request", "rule GET api.example.com/a {\n request { if ($query.a = 1) { header A 1; } }\n forward;\n}\n", "第 2 行：这条指令不能写在这里"},
		{"bang", "rule GET api.example.com/a {\n !\n}\n", "第 2 行：无法识别"},
		{"resp", "rule GET api.example.com/a {\n return { body \"$resp\"; }\n}\n", "第 2 行：$resp 只能写在 response 里"},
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

func TestParseRejectsSecondResponseIf(t *testing.T) {
	src := []byte(`rule GET api.example.com/a {
 forward;
 response {
    if ($status >= 500) { status 200; }
    else { status 201; }
    if ($status = 404) { status 404; }
 }
}
`)
	_, err := Parse(src)
	if err == nil || err.Error() != "第 6 行：response 里不能再写 if" {
		t.Fatalf("got %v", err)
	}
}

func TestParseJSONErrorUsesLaterLine(t *testing.T) {
	src := []byte("rule GET api.example.com/a {\n return { body {\n  \"a\": 1, }\n }\n}\n")
	_, err := Parse(src)
	if err == nil || err.Error() != "第 3 行：JSON 无效" {
		t.Fatalf("got %v", err)
	}
}

func TestParseQueryBracketName(t *testing.T) {
	p, err := Parse([]byte("rule GET api.example.com/a { return { body \"$query.filter[name]\"; } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	parts := p.rules[0].branches[0].ret.body.raw.parts
	if len(parts) != 1 || parts[0].vr != "query.filter[name]" {
		t.Fatalf("%#v", parts)
	}
}

func TestParseConditionKeepsBracketName(t *testing.T) {
	src := []byte(`rule GET api.example.com/a {
    if ($query.filter[name] = 1) {
        return { status 200; }
    }
}
`)
	p, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	left := p.rules[0].branches[0].cond[0].left
	if !strings.Contains(left, "query.filter[name]") {
		t.Fatalf("%q", left)
	}
}

func TestParseStatusErrorUsesSourceLine(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{"rule GET api.example.com/a {\n    return { body \"\\n$status\"; }\n}\n", "第 2 行：$status 只能写在 response 里"},
		{"rule GET api.example.com/a {\n    return { body { \"a\": \"x\\n$status\" }; }\n}\n", "第 2 行：$status 只能写在 response 里"},
		{"rule GET api.example.com/a {\n    return {\n        body {\n            \"a\":\n            \"$status\"\n        };\n    }\n}\n", "第 5 行：$status 只能写在 response 里"},
		{"rule GET api.example.com/a {\n    return { body `\n$status`; }\n}\n", "第 3 行：$status 只能写在 response 里"},
	}
	for _, tc := range cases {
		_, err := Parse([]byte(tc.src))
		if err == nil || err.Error() != tc.want {
			t.Fatalf("got %v want %s\nsrc %q", err, tc.want, tc.src)
		}
	}
}

func TestParseEmptySideBeforeIf(t *testing.T) {
	cases := []string{
		`rule GET api.example.com/a {
    request { }
    if ($query.x = 1) {
        return { status 200; }
    }
}
`,
		`rule GET api.example.com/a {
    response { }
    if ($query.x = 1) {
        return { status 200; }
    }
}
`,
	}
	for _, src := range cases {
		p, err := Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		brs := p.rules[0].branches
		if len(brs) != 1 || brs[0].fwd != nil || brs[0].ret == nil || brs[0].ret.status != 200 {
			t.Fatalf("%#v", brs)
		}
		if len(brs[0].cond) != 1 || !strings.Contains(brs[0].cond[0].left, "query.x") {
			t.Fatalf("%#v", brs[0].cond)
		}
	}
}

func TestParseNonEmptyRequestBeforeIf(t *testing.T) {
	src := []byte(`rule GET api.example.com/a {
    request { header A 1; }
    if ($query.x = 1) {
        return { status 200; }
    }
}
`)
	_, err := Parse(src)
	if err == nil || err.Error() != "第 3 行：if 不能和动作写在一起" {
		t.Fatalf("got %v", err)
	}
}

func TestParseDollarTemplateRoundTrip(t *testing.T) {
	src := []byte(`rule GET api.example.com/:id {
    return { body { "$$$id": "a$$b$id" }; }
}
`)
	p, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	body := p.rules[0].branches[0].ret.body
	f := body.tree.fields[0]
	keyWant := []part{{lit: "$"}, {vr: "id"}}
	valWant := []part{{lit: "a$b"}, {vr: "id"}}
	if !reflect.DeepEqual(f.keyVal.parts, keyWant) {
		t.Fatalf("key parts %#v", f.keyVal.parts)
	}
	if !reflect.DeepEqual(f.val.val.parts, valWant) {
		t.Fatalf("value parts %#v", f.val.val.parts)
	}
	keyAgain, err := scanVars(f.key, 1, false, false)
	if err != nil || !reflect.DeepEqual(keyAgain.parts, keyWant) {
		t.Fatalf("stored key %q parts %#v err %v", f.key, keyAgain, err)
	}
	valAgain, err := scanVars(f.val.text, 1, false, false)
	if err != nil || !reflect.DeepEqual(valAgain.parts, valWant) {
		t.Fatalf("stored text %q parts %#v err %v", f.val.text, valAgain, err)
	}
	var sawKey bool
	for _, h := range body.vars {
		if h.inKey {
			sawKey = true
			if h.key != f.key {
				t.Fatalf("hit key %q field %q", h.key, f.key)
			}
		}
		for _, step := range h.path {
			if step.idx < 0 && step.key != f.key {
				t.Fatalf("path key %q field %q", step.key, f.key)
			}
		}
	}
	if !sawKey {
		t.Fatal("missing key hit")
	}

	plain, err := Parse([]byte("rule GET api.example.com/a { return { body { \"k\": \"$$\" }; } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(plain.rules[0].branches[0].ret.body.tree)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"k":"$"}` {
		t.Fatalf("%s", out)
	}
}

func TestParseUnquotedValueDoesNotSwallow(t *testing.T) {
	cases := []string{
		`rule GET api.example.com/a {
    return {
        header X-Debug 1
        status 200;
    }
}
`,
		`rule GET api.example.com/a {
    return {
        header A 1 # note
        status 200;
    }
}
`,
	}
	for _, src := range cases {
		_, err := Parse([]byte(src))
		if err == nil || err.Error() != "第 4 行：这里需要分号" {
			t.Fatalf("got %v", err)
		}
	}
}

func TestParseHeaderKeepsQueryBracketName(t *testing.T) {
	p, err := Parse([]byte("rule GET api.example.com/a { return { header Q $query.filter[name]; } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	parts := p.rules[0].branches[0].ret.headers[0].value.parts
	if len(parts) != 1 || parts[0].vr != "query.filter[name]" {
		t.Fatalf("%#v", parts)
	}
}

func TestParseUnquotedValueKeepsComma(t *testing.T) {
	src := []byte(`rule GET api.example.com/a {
    return {
        header Accept text/html,application/json;
        header A foo(bar);
        body hello,world;
        header Q $query.q,extra;
        header R $query.filter[name];
    }
}
`)
	p, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	ret := p.rules[0].branches[0].ret
	if got := ret.headers[0].value.plain(); got != "text/html,application/json" {
		t.Fatalf("Accept %q", got)
	}
	if got := ret.headers[1].value.plain(); got != "foo(bar)" {
		t.Fatalf("paren %q", got)
	}
	if got := ret.body.raw.plain(); got != "hello,world" {
		t.Fatalf("body %q", got)
	}
	if !reflect.DeepEqual(ret.headers[2].value.parts, []part{{vr: "query.q"}, {lit: ",extra"}}) {
		t.Fatalf("query %#v", ret.headers[2].value.parts)
	}
	if !reflect.DeepEqual(ret.headers[3].value.parts, []part{{vr: "query.filter[name]"}}) {
		t.Fatalf("filter %#v", ret.headers[3].value.parts)
	}

	noted, err := Parse([]byte(`rule GET api.example.com/a {
    return {
        header A foo; # note
        status 200;
    }
}
`))
	if err != nil {
		t.Fatal(err)
	}
	ret = noted.rules[0].branches[0].ret
	if got := ret.headers[0].value.plain(); got != "foo" || ret.status != 200 {
		t.Fatalf("value %q status %d", got, ret.status)
	}

	_, err = Parse([]byte(`rule GET api.example.com/a {
    return {
        header A foo#note;
        status 200;
    }
}
`))
	if err == nil || err.Error() != "第 4 行：这里需要分号" {
		t.Fatalf("got %v", err)
	}
}

func TestParseAcceptsOneHundredRules(t *testing.T) {
	p, err := Parse([]byte(strings.Repeat("rule GET api.example.com/a { return { status 200; } }\n", 100)))
	if err != nil {
		t.Fatal(err)
	}
	if p.RuleCount() != 100 {
		t.Fatalf("rules %d", p.RuleCount())
	}
}

func TestParseAcceptsHostForms(t *testing.T) {
	p, err := Parse([]byte(`
rule GET [::1]/a { return { status 200; } }
rule GET *.example.com:8443/b { return { status 200; } }
rule GET api.example.com/c { return { status 200; } }
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GET [::1]/a", "GET *.example.com:8443/b", "GET api.example.com/c"}
	if !reflect.DeepEqual(p.MatchLines(), want) {
		t.Fatalf("%#v", p.MatchLines())
	}
}
