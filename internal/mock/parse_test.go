package mock

import (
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
