package api_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhangyw-cn/httpproxy/internal/api"
	"github.com/zhangyw-cn/httpproxy/internal/cert"
	"github.com/zhangyw-cn/httpproxy/internal/config"
	"github.com/zhangyw-cn/httpproxy/internal/mock"
	"github.com/zhangyw-cn/httpproxy/internal/proxy"
	"github.com/zhangyw-cn/httpproxy/internal/store"
)

func newMocksServer(t *testing.T) (*httptest.Server, *config.Dir) {
	t.Helper()
	dir, file, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := config.NewSession(dir, file, config.Overrides{}, file.Proxy, file.UI, file.MaxFlows, file.MaxBody)
	profiles, err := mock.OpenProfiles(dir.Path())
	if err != nil {
		t.Fatal(err)
	}
	ca, err := cert.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	px := proxy.New("127.0.0.1:0", nil, file.MaxBody, ca)
	srv := api.New(store.New(file.MaxFlows), ca, session, px)
	srv.SetMockProfiles(profiles)
	if err := srv.InitMock(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, dir
}

func TestMocks(t *testing.T) {
	ts, dir := newMocksServer(t)
	cfgPath := filepath.Join(dir.Path(), "config.yaml")
	profilePath := filepath.Join(dir.Path(), "mocks", "本地.mock")

	res := postBody(t, ts.URL+"/api/mocks", `{"name":"本地"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want 201", res.StatusCode)
	}
	res.Body.Close()
	if _, err := os.Stat(profilePath); err != nil {
		t.Fatalf("mocks/本地.mock: %v", err)
	}

	content := "rule GET api.example.com/health {\n    return { status 200; body \"ok\"; }\n}\n"
	res = putBody(t, ts.URL+"/api/mocks/"+url.PathEscape("本地"), `{"content":`+jsonString(content)+`}`)
	var saved struct {
		Name  string `json:"name"`
		Rules int    `json:"rules"`
	}
	decodeJSON(t, res, &saved)
	if saved.Rules != 1 {
		t.Fatalf("rules = %d, want 1", saved.Rules)
	}

	before, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	res = putBody(t, ts.URL+"/api/mocks/"+url.PathEscape("本地"), `{"content":`+jsonString("rule GET api.example.com { return { status 200; } }")+`}`)
	assertConfigError(t, res, http.StatusBadRequest, "第 1 行：路径必须以 / 开头")
	after, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("file changed after parse error: %q", after)
	}

	yamlBefore, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(yamlBefore, []byte("mock_profile: \"\"")) {
		t.Fatalf("config.yaml before activate = %s", yamlBefore)
	}
	res = putBody(t, ts.URL+"/api/mocks", `{"active":"missing"}`)
	assertConfigError(t, res, http.StatusBadRequest, "配置不存在")
	yamlAfterMissing, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(yamlBefore, yamlAfterMissing) {
		t.Fatalf("mock_profile changed after missing activate:\n%s", yamlAfterMissing)
	}

	res = putBody(t, ts.URL+"/api/mocks", `{"active":"本地"}`)
	res.Body.Close()
	yamlActive, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(yamlActive, []byte("mock_profile: \"本地\"")) {
		t.Fatalf("config.yaml = %s", yamlActive)
	}

	res = request(t, http.MethodDelete, ts.URL+"/api/mocks/"+url.PathEscape("本地"))
	assertConfigError(t, res, http.StatusConflict, "当前启用的 Mock 配置不能删除")

	res = request(t, http.MethodGet, ts.URL+"/api/overview")
	var overview struct {
		MockProfile string `json:"mock_profile"`
		MockRules   int    `json:"mock_rules"`
	}
	decodeJSON(t, res, &overview)
	if overview.MockProfile != "本地" || overview.MockRules != 1 {
		t.Fatalf("overview mock = %q/%d, want 本地/1", overview.MockProfile, overview.MockRules)
	}
}
