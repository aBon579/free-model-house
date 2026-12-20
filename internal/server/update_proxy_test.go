package server

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aBon579/free-model-house/internal/lane"
)

// ⚠️ **检查更新必须走代理出口** ——
//
//	用户在管理台配了代理，语义是"所有出站流量走它"。
//	检查更新却用裸 client（直连），等于绕过用户自己的配置：
//	NAS 在墙内时必然连不上，而同一台 NAS 配了代理其实是能出去的。
//
// 所以这里钉住：配了代理之后，检查更新的请求**必须经过代理**。

// updateSourcesStub 临时换掉源列表（指向本地假服务器）。
func updateSourcesStub(t *testing.T, urls []string) {
	t.Helper()
	old := updateSources
	updateSources = func() []string { return urls }
	t.Cleanup(func() { updateSources = old })
}

// 假代理：把收到的请求记下来，转发到目标站。
//
// ⚠️ **计数必须用原子操作** ——
//
//	handler 跑在 HTTP server 的 goroutine 里，而测试主 goroutine 会读它；
//	裸 `*hits++` 与主 goroutine 的读构成数据竞争，`-race` 会直接报出来。
func stubProxy(t *testing.T, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		outReq, err := http.NewRequest(r.Method, r.URL.String(), r.Body)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		outReq.Header = r.Header.Clone()
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(proxy.Close)
	return proxy
}

// newTestProxyManager 造一个代理管理器（测试用）。
func newTestProxyManager() *lane.ProxyManager {
	return lane.NewProxyManager()
}

// proxyConfigFor 把 "scheme://host:port" 拆成代理配置。
func proxyConfigFor(addr string) lane.ProxyConfig {
	u, err := url.Parse(addr)
	if err != nil {
		u = &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		host, portStr = u.Host, "1"
	}
	port := 0
	for _, c := range portStr {
		if c >= '0' && c <= '9' {
			port = port*10 + int(c-'0')
		}
	}
	return lane.ProxyConfig{Enabled: true, Scheme: u.Scheme, Host: host, Port: port}
}

// defaultProxyConfigForTest 是"关掉代理"的配置（直连）。
func defaultProxyConfigForTest() lane.ProxyConfig {
	return lane.ProxyConfig{Enabled: false, Scheme: "http"}
}

// 配了代理之后，检查更新的请求必须经过代理。
func TestUpdateCheckUsesConfiguredProxy(t *testing.T) {
	// 目标站：假装是 GitHub release 接口。
	var apiHits atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     "v99.0.0",
			"html_url":     "https://example.invalid/release",
			"published_at": "2026-12-19T00:00:00Z",
		})
	}))
	defer api.Close()

	var proxyHits atomic.Int64
	proxy := stubProxy(t, &proxyHits)

	// 把源指向目标站（经代理可达）。
	updateSourcesStub(t, []string{api.URL + "/repos/x/y/releases/latest"})

	// 配置代理并应用到共享 transport。
	pm := newTestProxyManager()
	if err := pm.Apply(proxyConfigFor(proxy.URL)); err != nil {
		t.Fatalf("应用代理失败: %v", err)
	}
	defer pm.Apply(defaultProxyConfigForTest())

	a := &Admin{}
	res := a.checkUpdate(t.Context())
	if res.Error != "" {
		t.Fatalf("检查更新失败: %s", res.Error)
	}
	if res.Latest != "v99.0.0" {
		t.Fatalf("拿到的版本不对: %q", res.Latest)
	}
	if proxyHits.Load() == 0 {
		t.Fatalf("请求没走代理（代理命中 %d 次）—— 检查更新绕过了用户配的出口", proxyHits.Load())
	}
	if apiHits.Load() == 0 {
		t.Fatalf("代理没有把请求转发出去")
	}
}

// 不配代理时，检查更新应当能直连（别把功能弄坏）。
func TestUpdateCheckWorksWithoutProxy(t *testing.T) {
	var apiHits atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v0.0.1"})
	}))
	defer api.Close()

	updateSourcesStub(t, []string{api.URL})

	pm := newTestProxyManager()
	if err := pm.Apply(defaultProxyConfigForTest()); err != nil {
		t.Fatalf("恢复直连失败: %v", err)
	}
	defer pm.Apply(defaultProxyConfigForTest())

	a := &Admin{}
	res := a.checkUpdate(t.Context())
	if res.Error != "" {
		t.Fatalf("直连时检查更新失败: %s", res.Error)
	}
	if apiHits.Load() == 0 {
		t.Fatalf("直连没有打到目标站")
	}
}

// 源列表里要有多个镜像 —— 单个镜像挂掉不能让检查更新整体不可用。
func TestUpdateSourcesHaveFallbacks(t *testing.T) {
	srcs := updateSources()
	if len(srcs) < 2 {
		t.Fatalf("源列表只有 %d 个，没有回退可言", len(srcs))
	}
	seen := map[string]bool{}
	for _, s := range srcs {
		if seen[s] {
			t.Fatalf("源重复: %s", s)
		}
		seen[s] = true
		if !strings.HasPrefix(s, "https://") {
			t.Fatalf("源不是 https: %s", s)
		}
	}
}

// FMH_UPDATE_API 能整体替换源列表（自建反代）。
func TestUpdateSourcesHonorsEnvOverride(t *testing.T) {
	t.Setenv("FMH_UPDATE_API", "https://mirror.invalid/api")
	srcs := updateSources()
	if len(srcs) != 1 {
		t.Fatalf("自定义源应只有一个，实际 %d", len(srcs))
	}
	if !strings.Contains(srcs[0], "mirror.invalid") ||
		!strings.Contains(srcs[0], updateRepo) {
		t.Fatalf("自定义源拼错了: %s", srcs[0])
	}
}

// 代理地址要能被解析成 URL（http 代理的最小要求）。
func TestProxyConfigAddressParses(t *testing.T) {
	cfg := proxyConfigFor("http://127.0.0.1:7890")
	u, err := url.Parse(cfg.Address())
	if err != nil {
		t.Fatalf("代理地址解析不了: %v", err)
	}
	if u.Host != "127.0.0.1:7890" {
		t.Fatalf("代理地址不对: %s", cfg.Address())
	}
}
