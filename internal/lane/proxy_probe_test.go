package lane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ⚠️ **代理检测必须多目标回退** ——
//
//	早先只用 api.ipify.org 一个目标，它一旦不可达（实测在部分网络下
//	会「远程主机强迫关闭了一个现有的连接」），用户就看到「连不上代理」，
//	哪怕代理本身好好地在那儿。
//
// 所以这里钉住：第一个目标失败时，要接着试下一个，
// 任意一个成功就算代理是通的。

// proxyProbeTargetsStub 临时换掉回显目标列表。
func proxyProbeTargetsStub(t *testing.T, targets []string) {
	t.Helper()
	old := proxyProbeTargets
	proxyProbeTargets = targets
	t.Cleanup(func() { proxyProbeTargets = old })
}

// 第一个目标不可达、第二个通 ⇒ 代理算通。
func TestProxyProbeFallsBackToSecondTarget(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 直接断开连接，模拟"目标站不可达"。
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(500)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer dead.Close()
	alive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("1.2.3.4"))
	}))
	defer alive.Close()

	proxyProbeTargetsStub(t, []string{dead.URL, alive.URL})

	// ⚠️ 第一跳（探代理本身）也得通 —— 用一只活着的假服务器当"代理"。
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer proxySrv.Close()
	proxyHost, proxyPort := splitHostPortForTest(t, proxySrv.Listener.Addr().String())

	// 第二跳用**直连**的 client：这里测的是"目标回退"，
	// 直连即可（代理转发的效果与直连一致）。
	client := &http.Client{Timeout: 5 * time.Second}
	cfg := ProxyConfig{Scheme: "http", Host: proxyHost, Port: proxyPort}
	if _, err := connectThroughProxy(context.Background(), client, cfg); err != nil {
		t.Fatalf("第二个目标通了就该算代理可用: %v", err)
	}
}

// 所有目标都不可达 ⇒ 报"连不上代理"，且错误里带上最后一个原因。
func TestProxyProbeFailsWhenAllTargetsDown(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(500)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer dead.Close()

	proxyProbeTargetsStub(t, []string{dead.URL, dead.URL})

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer proxySrv.Close()
	proxyHost, proxyPort := splitHostPortForTest(t, proxySrv.Listener.Addr().String())

	client := &http.Client{Timeout: 5 * time.Second}
	_, err := connectThroughProxy(context.Background(), client,
		ProxyConfig{Scheme: "http", Host: proxyHost, Port: proxyPort})
	if err == nil {
		t.Fatalf("全部目标都不可达时该报错")
	}
	// ⚠️ 代理是活的（第一跳过了），失败的是目标 ⇒ 文案要说目标不可达，
	// **不能**说"连不上代理"——那会把排障方向带偏。
	if strings.Contains(err.Error(), "连不上代理") {
		t.Fatalf("代理活着、目标不可达，不该说成「连不上代理」: %v", err)
	}
	if !strings.Contains(err.Error(), "检测目标不可达") {
		t.Fatalf("错误文案不对: %v", err)
	}
}

// 目标列表里必须有**多个**目标 —— 只有一个等于没有回退。
func TestProxyProbeTargetsHasFallbacks(t *testing.T) {
	if len(proxyProbeTargets) < 2 {
		t.Fatalf("回显目标只有 %d 个，没有回退可言", len(proxyProbeTargets))
	}
	// 也不能全是同一个（回退要真的换个地方试）。
	seen := map[string]bool{}
	for _, u := range proxyProbeTargets {
		if seen[u] {
			t.Fatalf("回显目标重复: %s", u)
		}
		seen[u] = true
	}
}
