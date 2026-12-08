# Hosts Accept-Cert Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 抓包解密且被 Hosts 改写拨号地址的 HTTPS，在 `hosts_accept_cert` 打开时接受对端证书，关闭时仍用系统根证书校验。

**Architecture:** 配置增加一个全局布尔值，经单独的 PUT 写入 `config.yaml`。代理在 `roundTrip` 里判断开关和 Hosts 改写，命中时走单独的「接受证书」传输：`InsecureSkipVerify` 只开在这些传输上，会话缓存与校验用的传输分开。主传输继续校验。

**Tech Stack:** Go 1.24.4，标准库 `crypto/tls` 与 `net/http`，`golang.org/x/net/http2`，现有 React 19 + TypeScript 界面。不新增依赖。

## Global Constraints

- 配置项名是 `hosts_accept_cert`，布尔值，默认 `false`。YAML 缺项或 null 读成 `false`，启动不改写已有文件。非布尔的启动错误是 `hosts_accept_cert must be a boolean`。
- 只有开关打开，并且这次 URL 域名被当前 Hosts 表改写成 IP，解密路径才跳过证书校验。IP 字面量不会被 Hosts 改写。
- 接受证书传输拨号时再查当前 Hosts 表。映射还在就拨当前 IP。映射不在就返回 `errAcceptUnmapped`，不拨原始域名。客户端看到的仍是现在的 `502` 和 `Bad Gateway` 正文。
- SNI 与现在的解密路径相同：客户端没给 SNI，或 SNI 就是拨号主机时，发送 URL 里的原域名；客户端给了另一个名字时，发送那个名字。HTTP `Host` 仍是原来的域名。
- 对端证书可以是自签、过期，或签给别的名字。
- 没有命令行覆盖。运行时的值与文件一致。
- `PUT /api/hosts/accept-cert` 的请求体只有 `hosts_accept_cert`。成功返回 `{file, runtime}`。缺少或 null 返回 400「配置缺少字段」。非布尔返回 400「接受目标证书必须是布尔值」。其它字段返回 400「配置含有未知字段」。拒绝时文件和代理保持原样。
- `PUT /api/config` 必须带上 `hosts_accept_cert`。缺字段返回「配置缺少字段」。类型不对返回「接受目标证书必须是布尔值」。
- 界面按钮文案是「接受目标证书：开」或「接受目标证书：关」，并带 `aria-pressed`。首页 Hosts 行和 Hosts 页顶部各一处。设置页不增加控件。首页和 Hosts 页各自显示这次切换的错误，不写进抓包开关的错误。配置还没读到时，两处按钮都禁用。
- 主传输不打开 `InsecureSkipVerify`。接受证书传输的 ALPN 是 `h2` 再 `http/1.1`。共用的那条空闲上限是总 128、每主机 6，空闲保留 90 秒，握手超时 10 秒。SNI 不同的缓存最多 32 组，键是拨号地址加 SNI，每组空闲总上限和每主机上限都是 6。
- 所有接受证书传输共用一份容量 128 的会话缓存。主传输和校验用的 SNI 传输继续用原来的那份，两份互不混用。
- 开关变化时关掉接受证书传输上的空闲连接。`SetHosts` 继续关掉原有传输的空闲连接，并关掉接受证书传输的空闲连接。`Proxy.Close` 也关掉后者。已经在传的请求继续走完。
- 拨号失败、协议错误、拨回代理自己，仍是现在的 `502` 和原来的错误文案。自代理响应正文仍是 `refusing to proxy to the proxy's own listen address\n`。
- 不新增流量字段，不新增 WebSocket 事件，不改客户端叶子证书、CA 和隧道字节转发。
- 不新增浏览器自动化测试。

---

## File Structure

- `internal/config/value.go`：解析、默认值和 YAML 写出 `hosts_accept_cert`。
- `internal/config/session.go`：保存时复制该字段；`SetHostsAcceptCert` 只改这一项。
- `internal/api/config_http.go`：`PUT /api/hosts/accept-cert`，以及把值交给代理。
- `internal/api/server.go`：注册该路由。
- `cmd/httpproxy/main.go`：启动时把文件里的值交给代理。
- `internal/proxy/proxy.go`：接受证书传输、`roundTrip` 分流、`SetHosts` 与 `Close`。
- `internal/proxy/accept_cert_test.go`：新建，锁住规格第 5 节的代理行为。
- `web/src/types.ts`、`web/src/api.ts`、`web/src/App.tsx`、`web/src/components/HomePane.tsx`、`web/src/components/HostsPane.tsx`：两处开关。
- `README.md`：默认配置和 Hosts 说明。

现有测试里的整份配置 JSON 也要带上这个字段，否则 `PUT /api/config` 和 `ParseJSON` 会变成「缺少字段」。

---

### Task 1: 配置字段

**Files:**
- Modify: `internal/config/value.go`
- Modify: `internal/config/value_test.go`
- Modify: `internal/api/config_test.go`
- Modify: `internal/api/hosts_test.go`
- Modify: `internal/api/capture_rules_test.go`（只有整份 JSON 需要补字段；YAML 子串断言不用改）
- Test: `internal/config/value_test.go`

**Interfaces:**
- Consumes: 现有 `Values`、`ParseYAML`、`ParseJSON`、`MarshalYAML`、`Defaults`
- Produces: `Values.HostsAcceptCert bool`，JSON/YAML 名 `hosts_accept_cert`；`ErrHostsAcceptCert = errors.New("hosts_accept_cert must be a boolean")`

- [ ] **Step 1: Write the failing test**

在 `internal/config/value_test.go` 增加：

```go
func TestHostsAcceptCertDefaultsFalse(t *testing.T) {
	if Defaults().HostsAcceptCert {
		t.Fatal("default")
	}
	text := string(MarshalYAML(Defaults()))
	if !strings.Contains(text, "hosts_accept_cert: false\n") {
		t.Fatalf("%s", text)
	}
	if strings.Index(text, "hosts_accept_cert:") < strings.Index(text, "hosts_profile:") {
		t.Fatalf("order %s", text)
	}
}

func TestParseYAMLMissingHostsAcceptCertIsFalse(t *testing.T) {
	raw := []byte("proxy: \"127.0.0.1:8080\"\nui: \"127.0.0.1:8081\"\nmax_flows: 1\nmax_body: 1\ntheme: dark\nhosts_accept_cert: null\n")
	got, err := ParseYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostsAcceptCert {
		t.Fatal("null")
	}
	workdir := t.TempDir()
	base := filepath.Join(workdir, ".httpproxy")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("proxy: \"127.0.0.1:8080\"\nui: \"127.0.0.1:8081\"\nmax_flows: 1\nmax_body: 1\ntheme: dark\n")
	if err := os.WriteFile(filepath.Join(base, "config.yaml"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	d, got, err := Open(workdir)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostsAcceptCert {
		t.Fatal("missing")
	}
	after, err := os.ReadFile(filepath.Join(d.Path(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(body) {
		t.Fatalf("rewrote %s", after)
	}
}

func TestParseYAMLRejectsHostsAcceptCertType(t *testing.T) {
	raw := []byte("proxy: \"127.0.0.1:8080\"\nui: \"127.0.0.1:8081\"\nmax_flows: 1\nmax_body: 1\ntheme: dark\nhosts_accept_cert: \"true\"\n")
	_, err := ParseYAML(raw)
	if !errors.Is(err, ErrHostsAcceptCert) {
		t.Fatalf("%v", err)
	}
}

func TestParseJSONRequiresHostsAcceptCert(t *testing.T) {
	base := `{"proxy":"127.0.0.1:8080","ui":"127.0.0.1:8081","max_flows":1,"max_body":1,"theme":"dark","capture":false,"capture_empty":"all","capture_https":"decrypt","capture_hosts":[],"hosts_profile":"","hosts_accept_cert":true}`
	got, err := ParseJSON([]byte(base))
	if err != nil || !got.HostsAcceptCert {
		t.Fatalf("%+v %v", got, err)
	}
	missing := strings.Replace(base, `,"hosts_accept_cert":true`, ``, 1)
	if _, err := ParseJSON([]byte(missing)); !errors.Is(err, ErrMissingField) {
		t.Fatalf("%v", err)
	}
	bad := strings.Replace(base, `"hosts_accept_cert":true`, `"hosts_accept_cert":"true"`, 1)
	if _, err := ParseJSON([]byte(bad)); !errors.Is(err, ErrHostsAcceptCert) {
		t.Fatalf("%v", err)
	}
}
```

`value_test.go` 的 import 增加 `"os"` 和 `"path/filepath"`。

把 `TestDefaultsAndRoundTrip` 的两处键顺序列表末尾都加上 `"hosts_accept_cert:"`。

把本文件里每一个已经包含 `"hosts_profile"` 的 JSON 字符串，在该字段后面加上 `,"hosts_accept_cert":false`。`hosts_profile` 为 null 的那条是在测缺字段，不要给它补这个字段。

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/config/ -count=1 -run 'TestHostsAcceptCert|TestParseYAMLMissingHostsAcceptCert|TestParseYAMLRejectsHostsAcceptCert|TestParseJSONRequiresHostsAcceptCert'`

Expected: FAIL，`HostsAcceptCert` 或 `ErrHostsAcceptCert` 未定义。

- [ ] **Step 3: Write minimal implementation**

在 `Values` 末尾增加：

```go
HostsAcceptCert bool `json:"hosts_accept_cert" yaml:"hosts_accept_cert"`
```

增加错误：

```go
ErrHostsAcceptCert = errors.New("hosts_accept_cert must be a boolean")
```

`knownFields` 增加 `"hosts_accept_cert": {}`。

`Defaults` 不用写该字段，零值就是 `false`。

`ParseYAML` 在 `hosts_profile` 那段后面增加：

```go
if n, ok := fields["hosts_accept_cert"]; ok && !isYAMLNull(n) {
	b, err := yamlBool(n)
	if err != nil {
		return Values{}, ErrHostsAcceptCert
	}
	out.HostsAcceptCert = b
}
```

`ParseJSON` 在 `hosts_profile` 那段后面增加同样的布尔解析，类型错误返回 `ErrHostsAcceptCert`。把 `hosts_accept_cert` 加进末尾那个必填键列表，放在 `hosts_profile` 后面。

`MarshalYAML` 在 `hosts_profile` 之后写出：

```go
b.WriteString("hosts_accept_cert: ")
if v.HostsAcceptCert {
	b.WriteString("true")
} else {
	b.WriteString("false")
}
b.WriteByte('\n')
```

然后把下列文件里每个完整配置 JSON（含 `"hosts_profile"`，且期望解析成功或期望「未知字段」）补上 `,"hosts_accept_cert":false`：

- `internal/config/value_test.go`
- `internal/api/config_test.go`（含 `fmt.Sprintf` 那条格式字符串）
- `internal/api/hosts_test.go`
- `internal/api/capture_rules_test.go` 里的 `PUT /api/config` 或整份 JSON；只断言 YAML 子串的测试不用改

提前返回的类型错误（例如 `hosts_profile` 写成数字）可以补，也可以不补。补了也不改变它的错误。

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/config/ ./internal/api/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/config/value.go internal/config/value_test.go internal/api/config_test.go internal/api/hosts_test.go internal/api/capture_rules_test.go
git commit -m "$(cat <<'EOF'
feat: parse the hosts accept-cert setting

EOF
)"
```

---

### Task 2: 会话只改这一项

**Files:**
- Modify: `internal/config/session.go`
- Test: `internal/config/session_test.go`

**Interfaces:**
- Consumes: `Values.HostsAcceptCert`，`saveLocked`
- Produces: `func (s *Session) SetHostsAcceptCert(on bool, apply func(Applied)) (Applied, error)`。`saveLocked` 把 `next.HostsAcceptCert` 写进 `s.runtime.HostsAcceptCert`。

- [ ] **Step 1: Write the failing test**

在 `internal/config/session_test.go` 增加：

```go
func TestSetHostsAcceptCert(t *testing.T) {
	d, file, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := NewSession(d, file, Overrides{}, file.Proxy, file.UI, file.MaxFlows, file.MaxBody)
	if file.HostsAcceptCert {
		t.Fatal("default")
	}
	applied, err := s.SetHostsAcceptCert(true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !applied.File.HostsAcceptCert || !applied.Runtime.HostsAcceptCert {
		t.Fatalf("%+v", applied)
	}
	if applied.File.Proxy != file.Proxy || applied.File.Capture != file.Capture || applied.File.HostsProfile != file.HostsProfile {
		t.Fatalf("other fields changed: %+v", applied.File)
	}
	data, err := os.ReadFile(filepath.Join(d.Path(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("hosts_accept_cert: true\n")) {
		t.Fatalf("%s", data)
	}
	fromDisk, err := ParseYAML(data)
	if err != nil || !fromDisk.HostsAcceptCert {
		t.Fatalf("%+v %v", fromDisk, err)
	}
	applied, err = s.SetHostsAcceptCert(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if applied.File.HostsAcceptCert || applied.Runtime.HostsAcceptCert {
		t.Fatalf("%+v", applied)
	}
	data, err = os.ReadFile(filepath.Join(d.Path(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("hosts_accept_cert: false\n")) {
		t.Fatalf("%s", data)
	}
}
```

`session_test.go` 已经导入 `bytes`、`os` 和 `path/filepath`。

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/config/ -count=1 -run TestSetHostsAcceptCert`

Expected: FAIL，`SetHostsAcceptCert` 未定义。

- [ ] **Step 3: Write minimal implementation**

`saveLocked` 在写 `HostsProfile` 的旁边增加：

```go
s.runtime.HostsAcceptCert = next.HostsAcceptCert
```

增加方法：

```go
// SetHostsAcceptCert changes only HostsAcceptCert. It copies the current file
// while holding the session lock, then writes that copy.
func (s *Session) SetHostsAcceptCert(on bool, apply func(Applied)) (Applied, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.file
	next.HostsAcceptCert = on
	next.CaptureHosts = cloneHosts(s.file.CaptureHosts)
	return s.saveLocked(next, apply)
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/config/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/config/session.go internal/config/session_test.go
git commit -m "$(cat <<'EOF'
feat: save hosts accept-cert without clobbering other settings

EOF
)"
```

---

### Task 3: 解密路径接受 Hosts 目标证书

**Files:**
- Modify: `internal/proxy/proxy.go`
- Create: `internal/proxy/accept_cert_test.go`
- Test: `internal/proxy/accept_cert_test.go`

**Interfaces:**
- Consumes: `buildTransport`、`baseTLS`、`hostsLookup`、`roundTrip`、`dialContext`、`isSelfAddr`
- Produces:
  - `func (p *Proxy) SetHostsAcceptCert(on bool)`
  - 值没变时直接返回；变了就更新字段，并关掉接受证书传输上的空闲连接
  - `func (p *Proxy) acceptUpstream() *http.Transport`
  - `func (p *Proxy) dialAccept(ctx context.Context, network, addr string) (net.Conn, error)`
  - `roundTrip` 在开关打开且 URL 域名被 Hosts 改写、客户端 SNI 为空或等于拨号主机时，返回 `acceptUpstream()`。该传输的 `DialContext` 是 `dialAccept`，不是 `dialContext`

- [ ] **Step 1: Write the failing test**

新建 `internal/proxy/accept_cert_test.go`。测试上游用 `http1TLSServer`（自签证书，名字不是 `api.test`）。每个用例在第一次请求前执行 `p.UpstreamTLS = &tls.Config{}`，让主传输按系统根证书校验。`startProxy` 默认的 `InsecureSkipVerify: true` 必须被这行盖掉，否则开关关闭时请求也会成功。

```go
func TestHostsAcceptCertOffRejectsUntrustedUpstream(t *testing.T) {
	var gotSNI string
	srv, _ := http1TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		_, _ = io.WriteString(w, "secret")
	}))
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	manager, pool := newCA(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, manager)
	p.UpstreamTLS = &tls.Config{}
	p.SetHosts("测试", mustHostsTable(t, "127.0.0.1 api.test\n"))

	resp, err := mitmHTTP1(t, p.Addr(), "api.test:"+port, "api.test", pool)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d body = %q sni = %q", resp.StatusCode, body, gotSNI)
	}
	f := waitUpdatedFlow(t, sink)
	if f.Error == "" {
		t.Fatal("missing upstream error")
	}
}

func TestHostsAcceptCertOnServesMappedHTTPS(t *testing.T) {
	var gotSNI, gotHost string
	srv, count := http1TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		gotHost = r.Host
		_, _ = io.WriteString(w, "secret")
	}))
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	manager, pool := newCA(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, manager)
	p.UpstreamTLS = &tls.Config{}
	p.SetHosts("测试", mustHostsTable(t, "127.0.0.1 api.test\n"))
	p.SetHostsAcceptCert(true)

	target := "api.test:" + port
	conn, err := dialMITM(t, p.Addr(), target, &tls.Config{
		RootCAs:    pool,
		ServerName: "api.test",
		NextProtos: []string{"http/1.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || string(body) != "secret" {
			t.Fatalf("%d %q", resp.StatusCode, body)
		}
	}
	if gotSNI != "api.test" {
		t.Fatalf("SNI = %q", gotSNI)
	}
	if gotHost != target {
		t.Fatalf("Host = %q", gotHost)
	}
	if got := count.n.Load(); got != 1 {
		t.Fatalf("accepts = %d", got)
	}
	f := waitUpdatedFlow(t, sink)
	if string(f.RespBody) != "secret" || f.UpstreamAddr != "127.0.0.1:"+port || f.HostsProfile != "测试" {
		t.Fatalf("%+v", f)
	}
}
```

同文件再放 `mitmHTTP1`，以及 HTTP/2、未改写主机、拨号失去映射三个测试：

```go
func mitmHTTP1(t *testing.T, proxyAddr, target, serverName string, pool *x509.CertPool) (*http.Response, error) {
	t.Helper()
	conn, err := dialMITM(t, proxyAddr, target, &tls.Config{
		RootCAs:    pool,
		ServerName: serverName,
		NextProtos: []string{"http/1.1"},
	})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+target+"\r\nConnection: close\r\n\r\n"); err != nil {
		return nil, err
	}
	return http.ReadResponse(bufio.NewReader(conn), nil)
}

func TestHostsAcceptCertOnHTTP2(t *testing.T) {
	var gotSNI string
	srv := newH2TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("upstream proto %s, want HTTP/2", r.Proto)
		}
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		_, _ = io.WriteString(w, "secret")
	}))
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	manager, pool := newCA(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, manager)
	p.UpstreamTLS = &tls.Config{}
	p.SetHosts("测试", mustHostsTable(t, "127.0.0.1 api.test\n"))
	p.SetHostsAcceptCert(true)
	proxyURL, err := url.Parse("http://" + p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		TLSClientConfig:   &tls.Config{RootCAs: pool, NextProtos: []string{"h2"}, ServerName: "api.test"},
		ForceAttemptHTTP2: true,
	}
	if err := http2.ConfigureTransport(transport); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	resp, err := client.Get("https://api.test:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "secret" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if gotSNI != "api.test" {
		t.Fatalf("SNI = %q", gotSNI)
	}
	f := waitUpdatedFlow(t, sink)
	if f.HTTPVersion != "2" || string(f.RespBody) != "secret" || f.Error != "" {
		t.Fatalf("%+v", f)
	}
}

func TestHostsAcceptCertIgnoresUnmappedHost(t *testing.T) {
	srv, _ := http1TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secret")
	}))
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	manager, pool := newCA(t)
	sink := &memSink{}
	p := startProxy(t, sink, 1024, manager)
	p.UpstreamTLS = &tls.Config{}
	p.SetHosts("测试", mustHostsTable(t, "127.0.0.1 other.test\n"))
	p.SetHostsAcceptCert(true)
	resp, err := mitmHTTP1(t, p.Addr(), "api.test:"+port, "api.test", pool)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	f := waitUpdatedFlow(t, sink)
	if f.Error == "" {
		t.Fatal("missing upstream error")
	}
}

func TestDialAcceptRequiresCurrentMapping(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	p := New("127.0.0.1:0", nil, 1024, nil)
	p.SetHosts("测试", mustHostsTable(t, "127.0.0.1 api.test\n"))
	conn, err := p.dialAccept(context.Background(), "tcp", "api.test:"+port)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if err := ln.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	accepted, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = accepted.Close()
	p.SetHosts("空", mustHostsTable(t, ""))
	if _, err := p.dialAccept(context.Background(), "tcp", "api.test:"+port); !errors.Is(err, errAcceptUnmapped) {
		t.Fatalf("%v", err)
	}
	if err := ln.SetDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	extra, err := ln.Accept()
	if err == nil {
		_ = extra.Close()
		t.Fatal("dialed after the mapping was removed")
	}
}
```

`accept_cert_test.go` 需要导入 `context`、`crypto/x509`、`errors`、`net/url`、`time` 和 `golang.org/x/net/http2`。

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/proxy/ -count=1 -run 'TestHostsAcceptCert'`

Expected: FAIL，`SetHostsAcceptCert` 未定义。

- [ ] **Step 3: Write minimal implementation**

`Proxy` 增加字段：

```go
hostsAcceptCert bool
acceptTransport *http.Transport
acceptSessions  tls.ClientSessionCache
```

```go
func (p *Proxy) SetHostsAcceptCert(on bool) {
	p.mu.Lock()
	if p.hostsAcceptCert == on {
		p.mu.Unlock()
		return
	}
	p.hostsAcceptCert = on
	accept := p.acceptTransport
	p.mu.Unlock()
	if accept != nil {
		accept.CloseIdleConnections()
	}
}

func (p *Proxy) acceptSessionCache() tls.ClientSessionCache {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.acceptSessions == nil {
		p.acceptSessions = tls.NewLRUClientSessionCache(sessionCacheEntries)
	}
	return p.acceptSessions
}

func (p *Proxy) buildAcceptTransport(base *tls.Config, maxIdle, perHost int) *http.Transport {
	tr := p.buildTransport(base, maxIdle, perHost)
	tr.TLSClientConfig.InsecureSkipVerify = true
	// buildTransport 已写上校验用的会话缓存。这里必须换成接受证书的缓存，两份不能混用。
	tr.TLSClientConfig.ClientSessionCache = p.acceptSessionCache()
	tr.DialContext = p.dialAccept
	return tr
}

var errAcceptUnmapped = errors.New("hosts accept-cert mapping is gone")

func (p *Proxy) dialAccept(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ip, _, ok := p.hostsLookup(host)
	if !ok {
		return nil, errAcceptUnmapped
	}
	target := net.JoinHostPort(ip.String(), port)
	if p.isSelfAddr(target) {
		return nil, errSelfProxy
	}
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, network, target)
}

func (p *Proxy) acceptUpstream() *http.Transport {
	p.mu.Lock()
	tr := p.acceptTransport
	p.mu.Unlock()
	if tr != nil {
		return tr
	}
	built := p.buildAcceptTransport(p.baseTLS(), maxIdleConnsTotal, maxIdleConnsPerHost)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.acceptTransport == nil {
		p.acceptTransport = built
		return built
	}
	built.CloseIdleConnections()
	return p.acceptTransport
}
```

`roundTrip` 在现有分支之前：

```go
if strings.EqualFold(req.URL.Scheme, "https") && p.hostsAcceptCertOn() {
	host := hostWithoutPort(req.URL.Host)
	if _, _, ok := p.hostsLookup(host); ok {
		sniHost := hostWithoutPort(upstreamSNI)
		if sniHost == "" || strings.EqualFold(sniHost, host) {
			return p.acceptUpstream().RoundTrip(req)
		}
	}
}
```

```go
func (p *Proxy) hostsAcceptCertOn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hostsAcceptCert
}
```

SNI 不同的请求不从上面的 `if` 返回，继续走现有的校验路径。Task 4 再把这条分支改成接受证书。

`SetHosts` 在关掉主传输和 `sniTransports` 之后，同样关掉 `acceptTransport`。`Close` 同样关掉它。这两处只关空闲连接，不等待正在进行的请求。

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/proxy/ -count=1 -run 'TestHostsAcceptCert'`

Expected: PASS

再跑 `go test ./internal/proxy/ -count=1`，确认原有抓包测试仍然通过。

- [ ] **Step 5: Commit**

```bash
git add internal/proxy/proxy.go internal/proxy/accept_cert_test.go
git commit -m "$(cat <<'EOF'
feat: accept upstream certificates for hosts-mapped HTTPS

EOF
)"
```

---

### Task 4: SNI、隧道、开关和 Hosts 切换

**Files:**
- Modify: `internal/proxy/proxy.go`
- Modify: `internal/proxy/accept_cert_test.go`
- Test: `internal/proxy/accept_cert_test.go`

**Interfaces:**
- Consumes: `SetHostsAcceptCert`、`buildAcceptTransport`、`acceptSessionCache`、`sniTransport`
- Produces: `func (p *Proxy) acceptSNITransport(dialHost, sniHost string) *http.Transport`。`roundTrip` 在 SNI 不同且 Hosts 已改写、开关打开时调用它。`SetHostsAcceptCert`、`SetHosts`、`Close` 关掉这些传输的空闲连接。

- [ ] **Step 1: Write the failing test**

在 `accept_cert_test.go` 追加下面五个测试，HTTP/1.1 请求用 Task 3 的 `mitmHTTP1`。五个测试是：

1. `TestHostsAcceptCertUsesClientSNI`：`http1TLSServer` 记录 `r.TLS.ServerName`。Hosts 把 `api.test` 映到 `127.0.0.1`。`UpstreamTLS` 是空配置。`SetHostsAcceptCert(true)`。`dialMITM` 的 CONNECT 目标是 `api.test:<port>`，`tls.Config.ServerName` 是 `other.test`，ALPN 是 `http/1.1`。GET 返回正文，记录到的 SNI 是 `other.test`。

2. `TestHostsAcceptCertTunnelStillVerifies`：两个子测试。
   - 抓包关闭：`capture.Compile(false, "all", "decrypt", nil)`，开关打开，Hosts 改写 `api.test`。客户端 `tls.Config` 只有 `ServerName: "api.test"`，不放行校验。`dialMITM` 返回握手错误。`sink.counts()` 是 `(0, 0)`。
   - 抓包开启但走隧道：`capture.Compile(true, "none", "tunnel", nil)`，其余相同，握手失败，计数仍是 `(0, 0)`。

3. `TestHostsAcceptCertToggleDropsUnverifiedConn`：开关先打开，HTTP/1.1 请求成功，`countingListener` 接受次数是 1。再 `SetHostsAcceptCert(false)`，下一条 GET 得到 502。然后重新 `SetHostsAcceptCert(true)`，再成功一次。接受次数必须是 3。只看到「关掉之后 502、接受次数变成 2」不够：校验路径本来就会新拨一条连接，空闲的未校验连接可以还留着。关了再开之后若仍复用那条空闲连接，接受次数会停在 2。

4. `TestSetHostsAcceptCertFollowsNewIP`：先 `net.Listen("tcp", "127.0.0.1:0")`，用 `httptest.NewUnstartedServer` 挂上这个 listener 后 `StartTLS`，处理函数写 `A`。从地址取出端口，再 `net.Listen("tcp", "127.0.0.2:"+port)`；失败就 `t.Skip`。第二个服务器同样 `StartTLS`，写 `B`。代理 `UpstreamTLS` 为空配置，`SetHostsAcceptCert(true)`。Hosts 先是 `127.0.0.1 api.test`，`mitmHTTP1` 到 `api.test:<port>` 的正文是 `A`。然后 `SetHosts("b", mustHostsTable(t, "127.0.0.2 api.test\n"))`，再请求一次，正文是 `B`。

5. `TestHostsAcceptCertStillRejectsSelfProxy`：调用同包已有的 `wildcardProxyAddr(t, sink, manager)`，`SetHosts("测试", mustHostsTable(t, "127.0.0.1 loop.test\n"))`，再 `SetHostsAcceptCert(true)`。`mitmHTTP1` 的目标是 `loop.test:<proxyPort>`，`ServerName` 是 `loop.test`。状态码 502，正文是 `refusing to proxy to the proxy's own listen address\n`。

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/proxy/ -count=1 -run 'TestHostsAcceptCertUsesClientSNI|TestHostsAcceptCertTunnelStillVerifies|TestHostsAcceptCertToggleDropsUnverifiedConn|TestSetHostsAcceptCertFollowsNewIP|TestHostsAcceptCertStillRejectsSelfProxy'`

Expected: FAIL。SNI 用例里上游看到的名字是 `api.test` 而不是 `other.test`，或隧道握手意外成功。

- [ ] **Step 3: Write minimal implementation**

`Proxy` 增加 `acceptSNI []sniTransport`。

`acceptSNITransport` 如下。查找和淘汰都作用在 `p.acceptSNI` 上，容量是 `maxSNITransports`。

```go
func (p *Proxy) touchAcceptSNI(key string) *http.Transport {
	for i := range p.acceptSNI {
		if p.acceptSNI[i].key != key {
			continue
		}
		entry := p.acceptSNI[i]
		copy(p.acceptSNI[i:], p.acceptSNI[i+1:])
		p.acceptSNI[len(p.acceptSNI)-1] = entry
		return entry.tr
	}
	return nil
}

func (p *Proxy) acceptSNITransport(dialHost, sniHost string) *http.Transport {
	key := dialHost + "\n" + sniHost
	p.mu.Lock()
	if tr := p.touchAcceptSNI(key); tr != nil {
		p.mu.Unlock()
		return tr
	}
	p.mu.Unlock()

	base := p.baseTLS()
	base.ServerName = sniHost
	tr := p.buildAcceptTransport(base, maxIdleConnsPerHost, maxIdleConnsPerHost)
	tr.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		raw, err := p.dialAccept(ctx, network, dialHost)
		if err != nil {
			return nil, err
		}
		tc := tls.Client(raw, tr.TLSClientConfig)
		hsCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := tc.HandshakeContext(hsCtx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return tc, nil
	}

	p.mu.Lock()
	if existing := p.touchAcceptSNI(key); existing != nil {
		p.mu.Unlock()
		tr.CloseIdleConnections()
		return existing
	}
	var evict *http.Transport
	if len(p.acceptSNI) == maxSNITransports {
		evict = p.acceptSNI[0].tr
		p.acceptSNI = p.acceptSNI[1:]
	}
	p.acceptSNI = append(p.acceptSNI, sniTransport{key: key, tr: tr})
	p.mu.Unlock()
	if evict != nil {
		evict.CloseIdleConnections()
	}
	return tr
}
```

把 `roundTrip` 里 Hosts 命中的判断换成：

```go
if _, _, ok := p.hostsLookup(host); ok {
	sniHost := hostWithoutPort(upstreamSNI)
	if sniHost == "" || strings.EqualFold(sniHost, host) {
		return p.acceptUpstream().RoundTrip(req)
	}
	return p.acceptSNITransport(req.URL.Host, sniHost).RoundTrip(req)
}
```

`SetHostsAcceptCert` 在值变化时，除了关掉 `acceptTransport`，也复制并关掉 `acceptSNI` 里每一条的空闲连接。`SetHosts` 和 `Close` 同样关掉 `acceptSNI`。关空闲连接时不要持有 `p.mu`。

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/proxy/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/proxy/proxy.go internal/proxy/accept_cert_test.go
git commit -m "$(cat <<'EOF'
feat: keep hosts accept-cert off the verifying paths

EOF
)"
```

---

### Task 5: HTTP 接口和启动

**Files:**
- Modify: `internal/api/server.go`
- Modify: `internal/api/config_http.go`
- Modify: `internal/api/config_test.go`
- Modify: `cmd/httpproxy/main.go`
- Test: `internal/api/config_test.go`

**Interfaces:**
- Consumes: `Session.SetHostsAcceptCert`，`Proxy.SetHostsAcceptCert`，`writeConfigError`
- Produces: `PUT /api/hosts/accept-cert`。`applySaved` 调用 `proxy.SetHostsAcceptCert(applied.Runtime.HostsAcceptCert)`。进程启动时用运行时配置调用同名方法。

- [ ] **Step 1: Write the failing test**

在 `internal/api/config_test.go` 增加测试，沿用现有 `putBody` 和 `assertConfigError`。先用现有助手建好带 session 和 proxy 的测试服务器，并写一份已知的 `hosts_profile` 与 `capture`。

- `PUT /api/hosts/accept-cert`，正文 `{"hosts_accept_cert":true}`，状态 200。响应和解码后的 `GET /api/config` 里，`file` 与 `runtime` 的该字段都是 `true`，`hosts_profile` 和 `capture` 不变。磁盘 YAML 含 `hosts_accept_cert: true`。
- 再 PUT `false`，文件和运行时都是 `false`。
- 正文 `{}`、`{"hosts_accept_cert":null}` 返回「配置缺少字段」。
- 正文 `{"hosts_accept_cert":"true"}` 返回「接受目标证书必须是布尔值」。
- 正文 `{"hosts_accept_cert":true,"theme":"light"}` 返回「配置含有未知字段」。
- 上述四个失败之后，再读磁盘，YAML 与失败前相同。
- `PUT /api/config` 用一份其它字段合法、但没有 `hosts_accept_cert` 的 JSON，返回「配置缺少字段」，磁盘不变。
- `PUT /api/config` 的 `hosts_accept_cert` 是字符串时，返回「接受目标证书必须是布尔值」，磁盘不变。
- 测试服务器要带上 `proxy.New` 并用 `SetProxy` 装上。`PUT /api/hosts/accept-cert` 写成 `true` 之后，用 `reflect` 读代理未导出字段 `hostsAcceptCert`，必须是 `true`；再写成 `false` 之后必须是 `false`。另一份合法且 `hosts_accept_cert` 为 `true` 的 `PUT /api/config` 之后，同一字段也必须是 `true`。只看响应里的 `file` 和 `runtime` 不够，漏掉 `applySaved` 时会话仍然是对的。

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/api/ -count=1 -run TestPutHostsAcceptCert`

Expected: FAIL，路由 404。

- [ ] **Step 3: Write minimal implementation**

`server.go` 的 `routes` 增加：

```go
s.mux.HandleFunc("PUT /api/hosts/accept-cert", s.putHostsAcceptCert)
```

`putHostsAcceptCert` 复制 `putCapture`：限制 1 MiB，拒绝尾随 JSON，只接受 `hosts_accept_cert`。缺字段或 null 用 `config.ErrMissingField`。非布尔用 `config.ErrHostsAcceptCert`。成功调用 `s.session.SetHostsAcceptCert(on, s.applySaved)`，返回 `{file, runtime}`。

`writeConfigError` 增加：

```go
case errors.Is(err, config.ErrHostsAcceptCert):
	status, msg = http.StatusBadRequest, "接受目标证书必须是布尔值"
```

`applySaved` 在 `applyCapture` 之后调用：

```go
if s.proxy != nil {
	s.proxy.SetHostsAcceptCert(applied.Runtime.HostsAcceptCert)
}
```

`cmd/httpproxy/main.go` 在 `proxyServer.SetPolicy(policy)` 之后增加：

```go
proxyServer.SetHostsAcceptCert(runtime.HostsAcceptCert)
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/api/ ./cmd/httpproxy/ -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/api/server.go internal/api/config_http.go internal/api/config_test.go cmd/httpproxy/main.go
git commit -m "$(cat <<'EOF'
feat: expose the hosts accept-cert switch

EOF
)"
```

---

### Task 6: 界面和 README

**Files:**
- Modify: `web/src/types.ts`
- Modify: `web/src/api.ts`
- Modify: `web/src/App.tsx`
- Modify: `web/src/components/HomePane.tsx`
- Modify: `web/src/components/HostsPane.tsx`
- Modify: `web/capture.test.ts`
- Modify: `README.md`

**Interfaces:**
- Consumes: `PUT /api/hosts/accept-cert`，`ConfigSnapshot.file.hosts_accept_cert`
- Produces: `putHostsAcceptCert(on: boolean): Promise<ConfigSnapshot>`。首页和 Hosts 页的按钮调用它。

- [ ] **Step 1: Write the failing test**

只改 `web/capture.test.ts` 的 `file` 对象，给它加上 `hosts_accept_cert: false`。先不要改 `ConfigValues`。

- [ ] **Step 2: Run test to verify it fails**

Run: `npx tsc -b --pretty false`（工作目录 `web/`）

Expected: FAIL，`capture.test.ts` 的对象字面量含有 `ConfigValues` 上不存在的 `hosts_accept_cert`。

- [ ] **Step 3: Write minimal implementation**

`ConfigValues` 增加 `hosts_accept_cert: boolean`。

`web/src/api.ts`：

```ts
export async function putHostsAcceptCert(hostsAcceptCert: boolean): Promise<ConfigSnapshot> {
  const r = await fetch('/api/hosts/accept-cert', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ hosts_accept_cert: hostsAcceptCert }),
  })
  if (!r.ok) throw await readError(r, '无法写入配置')
  return r.json()
}
```

`App.tsx` 增加 `acceptError` 状态和 `onToggleAccept`。结构与 `onToggle` 相同，调用 `putHostsAcceptCert(!(snapshot?.file.hosts_accept_cert ?? false))`。成功时清空 `acceptError`，失败时只写入 `acceptError`，不要写入 `toggleError`。`toggleError` 继续只表示抓包开关的错误。

`HomePane` 增加可选属性 `onToggleAccept: () => void`。Hosts 那一行的「管理」按钮旁增加：

```tsx
<button
  className="btn"
  type="button"
  aria-pressed={snapshot?.file.hosts_accept_cert ?? false}
  disabled={captureBusy || snapshot == null}
  onClick={onToggleAccept}
>
  {snapshot?.file.hosts_accept_cert ? '接受目标证书：开' : '接受目标证书：关'}
</button>
```

`HomePane` 增加 `acceptError: string`，`App` 传入 `acceptError={acceptError}`。`captureError` 那段下面，若 `acceptError` 非空就再渲染一段 `<p className="notice">{acceptError}</p>`。

`HostsPane` 增加属性 `acceptCert: boolean`、`acceptReady: boolean`、`acceptError: string` 和 `onToggleAccept: () => void`。在 `.hosts-head` 里「新建配置」按钮之前放同一个按钮，`disabled={locked || !acceptReady}`，`aria-pressed={acceptCert}`，文案用 `acceptCert` 决定开或关。`.hosts-head` 后面、现有错误提示之前，若 `acceptError` 非空就渲染 `<p className="notice">{acceptError}</p>`。`App` 传入 `acceptCert={snapshot?.file.hosts_accept_cert ?? false}`、`acceptReady={snapshot != null}` 和 `acceptError={acceptError}`。配置还没读到时按钮保持禁用，避免按「关」把开关打开。

设置页继续 `...snapshot.file`，因此整份保存会带上这个字段。不要在设置页加控件。

`README.md` 默认 YAML 在 `hosts_profile: ""` 下增加 `hosts_accept_cert: false`。在「缺 `hosts_profile` 不改写文件」那句后面加上：缺 `hosts_accept_cert` 时按 `false` 读取，启动不改写文件。

把 Hosts 节这句：

```text
For HTTPS, `CONNECT api.example.com:443`
dials the mapped IP on port 443, but TLS SNI, certificate validation, and the
`Host` header all remain `api.example.com`.
```

换成：

```text
For HTTPS, `CONNECT api.example.com:443` dials the mapped IP on port 443.
The `Host` header remains `api.example.com`, and TLS SNI follows the decrypted
client hello. Certificate verification still uses the system roots for that
name. Turn on 接受目标证书 (`hosts_accept_cert: true`) and a decrypted
connection whose dial address was rewritten accepts the certificate the peer
presents. Tunneled HTTPS, including every HTTPS connection while capture is
off, is still verified by the client.
```

- [ ] **Step 4: Run test to verify it passes**

Run from `web/`: `npx tsc -b --pretty false && npm test`

Expected: PASS

Run from the repo root: `go test ./... -count=1`

Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add web/src/types.ts web/src/api.ts web/src/App.tsx web/src/components/HomePane.tsx web/src/components/HostsPane.tsx web/capture.test.ts README.md
git commit -m "$(cat <<'EOF'
feat: toggle hosts certificate acceptance from the UI

EOF
)"
```
