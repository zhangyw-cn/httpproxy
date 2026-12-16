package mock

import (
	"os"
	"strings"
	"testing"
)

func TestHandbookRulesParse(t *testing.T) {
	b, err := os.ReadFile("../../docs/mock-rules.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.HasPrefix(text, "# Mock 规则\n") {
		t.Fatal("missing title")
	}
	headings := []string{
		"## 文件",
		"## 一条规则",
		"## 匹配",
		"## 分支",
		"## 指令",
		"## 条件和变量",
		"## JSON 正文",
		"## 注释和字符串",
		"## 命中之后",
		"## 场景示例",
	}
	pos := 0
	for _, h := range headings {
		i := strings.Index(text[pos:], "\n"+h+"\n")
		if i < 0 {
			t.Fatalf("missing heading %s", h)
		}
		pos += i + 1
	}
	fences := nginxFences(t, text)
	if len(fences) != 12 {
		t.Fatalf("fences %d, want 12", len(fences))
	}
	var all strings.Builder
	for i, src := range fences {
		if !strings.HasPrefix(src, "rule") {
			t.Fatalf("fence %d does not start with rule:\n%s", i, src)
		}
		if _, err := Parse([]byte(src)); err != nil {
			t.Fatalf("fence %d: %v\n%s", i, err, src)
		}
		all.WriteString(src)
		all.WriteByte('\n')
	}
	for _, needle := range []string{
		"api.example.com/health",
		"\"users\":",
		"api.example.com/v1/users/:id",
		"api.example.com/v1/session",
		"api.example.com/v1/me",
		"api.example.com/v1/*",
		"header X-Debug 1;",
		"/v1/orders?from=legacy",
		"$status >= 500",
		"header Cookie \"\";",
		"header Set-Cookie \"\";",
		"api.example.com/v1/echo",
	} {
		if !strings.Contains(all.String(), needle) {
			t.Fatalf("missing %s", needle)
		}
	}
}

func nginxFences(t *testing.T, text string) []string {
	t.Helper()
	const open = "```nginx\n"
	var out []string
	for {
		i := strings.Index(text, open)
		if i < 0 {
			return out
		}
		text = text[i+len(open):]
		j := strings.Index(text, "\n```")
		if j < 0 {
			t.Fatal("unclosed nginx fence")
		}
		out = append(out, strings.TrimSpace(text[:j]))
		text = text[j+len("\n```"):]
	}
}

func TestReadmeLinksHandbook(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	const sentence = "The full syntax and common examples are in [docs/mock-rules.md](docs/mock-rules.md) (Chinese)."
	if !strings.Contains(string(b), sentence) {
		t.Fatal("README missing handbook link")
	}
}
