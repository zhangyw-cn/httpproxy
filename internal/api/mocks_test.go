package api_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestPutConfigValidatesMockProfile(t *testing.T) {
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
	errCh := make(chan error, 1)
	go func() { errCh <- px.ListenAndServe() }()
	t.Cleanup(func() {
		_ = px.Close()
		if err := <-errCh; err != nil {
			t.Errorf("ListenAndServe: %v", err)
		}
	})
	var addr string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if addr = px.Addr(); addr != "" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if addr == "" {
		t.Fatal("proxy did not listen")
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	dialed := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed++
		_, _ = io.WriteString(w, "real")
	}))
	t.Cleanup(upstream.Close)
	host := upstream.Listener.Addr().String()

	res := postBody(t, ts.URL+"/api/mocks", `{"name":"旧"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create 旧 status = %d", res.StatusCode)
	}
	res.Body.Close()
	oldRule := fmt.Sprintf("rule GET %s/use { return { status 200; body \"old\"; } }\n", host)
	res = putBody(t, ts.URL+"/api/mocks/"+url.PathEscape("旧"), `{"content":`+jsonString(oldRule)+`}`)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save 旧 status = %d", res.StatusCode)
	}
	res = putBody(t, ts.URL+"/api/mocks", `{"active":"旧"}`)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("activate 旧 status = %d", res.StatusCode)
	}

	cfgPath := filepath.Join(dir.Path(), "config.yaml")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(before, []byte("mock_profile: \"旧\"\n")) {
		t.Fatalf("config.yaml before rejected save = %s", before)
	}

	res = putBody(t, ts.URL+"/api/config", configBody("missing"))
	assertConfigError(t, res, http.StatusBadRequest, "配置不存在")
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("config.yaml changed after missing mock_profile:\n%s", after)
	}
	if got := mockThrough(t, addr, upstream.URL+"/use"); got != "old" {
		t.Fatalf("after rejected save body = %q, want old", got)
	}

	res = postBody(t, ts.URL+"/api/mocks", `{"name":"本地"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create 本地 status = %d", res.StatusCode)
	}
	res.Body.Close()
	newRule := fmt.Sprintf("rule GET %s/use { return { status 201; body \"new\"; } }\n", host)
	res = putBody(t, ts.URL+"/api/mocks/"+url.PathEscape("本地"), `{"content":`+jsonString(newRule)+`}`)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save 本地 status = %d", res.StatusCode)
	}

	res = putBody(t, ts.URL+"/api/config", configBody("本地"))
	var snap struct {
		File config.Values `json:"file"`
	}
	decodeJSON(t, res, &snap)
	if snap.File.MockProfile != "本地" {
		t.Fatalf("mock_profile = %q", snap.File.MockProfile)
	}
	saved, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(saved, []byte("mock_profile: \"本地\"\n")) {
		t.Fatalf("config.yaml after valid save = %s", saved)
	}
	if got := mockThrough(t, addr, upstream.URL+"/use"); got != "new" || dialed != 0 {
		t.Fatalf("after valid save body = %q dialed = %d", got, dialed)
	}
}

func configBody(mockProfile string) string {
	return fmt.Sprintf(`{"proxy":"127.0.0.1:8080","ui":"127.0.0.1:8081","max_flows":1000,"max_body":1048576,"theme":"dark","capture":false,"capture_empty":"all","capture_https":"decrypt","capture_hosts":[],"hosts_profile":"","mock_profile":%q,"capture_ws_ping":false,"max_ws_messages":1000}`, mockProfile)
}

func mockThrough(t *testing.T, proxyAddr, rawURL string) string {
	t.Helper()
	proxyURL, err := url.Parse("http://" + proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true},
		Timeout:   2 * time.Second,
	}
	resp, err := client.Get(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("proxied status = %d body %q", resp.StatusCode, body)
	}
	return string(body)
}

func TestMockRenameExternalEditAndLimits(t *testing.T) {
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
	errCh := make(chan error, 1)
	go func() { errCh <- px.ListenAndServe() }()
	t.Cleanup(func() {
		_ = px.Close()
		if err := <-errCh; err != nil {
			t.Errorf("ListenAndServe: %v", err)
		}
	})
	var addr string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if addr = px.Addr(); addr != "" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if addr == "" {
		t.Fatal("proxy did not listen")
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "real")
	}))
	t.Cleanup(upstream.Close)
	host := upstream.Listener.Addr().String()
	cfgPath := filepath.Join(dir.Path(), "config.yaml")

	res := postBody(t, ts.URL+"/api/mocks", `{"name":"本地"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", res.StatusCode)
	}
	res.Body.Close()
	rule := fmt.Sprintf("rule GET %s/use { return { status 200; body \"kept\"; } }\n", host)
	res = putBody(t, ts.URL+"/api/mocks/"+url.PathEscape("本地"), `{"content":`+jsonString(rule)+`}`)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save status = %d", res.StatusCode)
	}
	res = putBody(t, ts.URL+"/api/mocks", `{"active":"本地"}`)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("activate status = %d", res.StatusCode)
	}

	res = postBody(t, ts.URL+"/api/mocks/"+url.PathEscape("本地")+"/rename", `{"name":"改名"}`)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("rename status = %d", res.StatusCode)
	}
	res.Body.Close()
	yaml, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(yaml, []byte("mock_profile: \"改名\"\n")) {
		t.Fatalf("config.yaml after rename = %s", yaml)
	}
	if got := mockThrough(t, addr, upstream.URL+"/use"); got != "kept" {
		t.Fatalf("after rename body = %q", got)
	}

	profilePath := filepath.Join(dir.Path(), "mocks", "改名.mock")
	if err := os.WriteFile(profilePath, []byte("not a rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = request(t, http.MethodGet, ts.URL+"/api/mocks")
	var list struct {
		Active      string `json:"active"`
		ActiveError string `json:"active_error"`
	}
	decodeJSON(t, res, &list)
	if list.Active != "改名" || list.ActiveError == "" {
		t.Fatalf("list after external edit = %+v", list)
	}
	if got := mockThrough(t, addr, upstream.URL+"/use"); got != "kept" {
		t.Fatalf("after bad external edit body = %q", got)
	}

	res = postBody(t, ts.URL+"/api/mocks", `{"name":"坏"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create 坏 status = %d", res.StatusCode)
	}
	res.Body.Close()
	if err := os.WriteFile(filepath.Join(dir.Path(), "mocks", "坏.mock"), []byte("not a rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	yamlBefore, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	res = putBody(t, ts.URL+"/api/mocks", `{"active":"坏"}`)
	assertConfigError(t, res, http.StatusBadRequest, "当前启用的 Mock 配置无效")
	yamlAfter, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(yamlBefore, yamlAfter) {
		t.Fatalf("mock_profile changed after bad activate:\n%s", yamlAfter)
	}

	res = postBody(t, ts.URL+"/api/mocks", `{"name":"大"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create 大 status = %d", res.StatusCode)
	}
	res.Body.Close()
	huge := strings.Repeat(" ", mock.MaxBytes+1)
	beforeHuge, err := os.ReadFile(filepath.Join(dir.Path(), "mocks", "大.mock"))
	if err != nil {
		t.Fatal(err)
	}
	res = putBody(t, ts.URL+"/api/mocks/"+url.PathEscape("大"), `{"content":`+jsonString(huge)+`}`)
	assertConfigError(t, res, http.StatusBadRequest, "配置文件不能超过 1 MiB")
	afterHuge, err := os.ReadFile(filepath.Join(dir.Path(), "mocks", "大.mock"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeHuge, afterHuge) {
		t.Fatalf("oversize save wrote %d bytes", len(afterHuge))
	}
}
