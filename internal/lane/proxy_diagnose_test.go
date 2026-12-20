package lane

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ⚠️ **代理检测要分清三种失败** ——
//
//	① 连不上代理本身（本机 → 代理这一跳就断了）
//	② 连上了代理，但目标不可达（代理活着，目标站的问题）
//	③ 目标可达但内容不对
//
// 早先的实现把 ①② 都报成「连不上代理」，
// 用户看到"代理不通"就去查代理工具 —— 而实际可能是目标站被墙。
// 分不清这两种，用户永远排不对方向。
//
// 这条测试钉住：代理**活着但目标不可达**时，错误文案
// 不得说"连不上代理"，否则误导排障方向。

// 一个只接受 CONNECT 的假代理：CONNECT 成功，但之后不回任何数据。
func halfDeadProxy(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				buf := make([]byte, 4096)
				if _, err := c.Read(buf); err != nil {
					return
				}
				// 回 CONNECT 成功，然后**立刻断开** —— 模拟"代理转发出去了但目标挂了"。
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				_ = c.Close()
			}(conn)
		}
	}()
	return ln.Addr().String()
}

// 一个完全不通的地址（连接被拒）。
func deadAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // 关掉 ⇒ 连它会被拒
	return addr
}

// 代理本身连不上 ⇒ 错误要说"连不上代理"。
func TestProxyErrorSaysCannotReachProxyWhenProxyIsDead(t *testing.T) {
	addr := deadAddr(t)
	host, port := splitHostPortForTest(t, addr)
	cfg := ProxyConfig{Enabled: true, Scheme: "http", Host: host, Port: port}
	client := &http.Client{Transport: newTransportWithProxy(cfg), Timeout: 3 * time.Second}

	_, err := connectThroughProxy(context.Background(), client, cfg)
	if err == nil {
		t.Fatalf("代理不通时该报错")
	}
	if !strings.Contains(err.Error(), "连不上代理") {
		t.Fatalf("错误文案不该说别的: %v", err)
	}
}

// 代理活着但目标不可达 ⇒ 错误**不能**说"连不上代理"。
func TestProxyErrorDoesNotBlameProxyWhenTargetIsUnreachable(t *testing.T) {
	addr := halfDeadProxy(t)
	host, port := splitHostPortForTest(t, addr)
	cfg := ProxyConfig{Enabled: true, Scheme: "http", Host: host, Port: port}
	client := &http.Client{Transport: newTransportWithProxy(cfg), Timeout: 3 * time.Second}

	// 目标用一个必然连不上的地址。
	old := proxyProbeTargets
	proxyProbeTargets = []string{"https://127.0.0.1:1/nothing"}
	t.Cleanup(func() { proxyProbeTargets = old })

	_, err := connectThroughProxy(context.Background(), client, cfg)
	if err == nil {
		t.Fatalf("目标不可达时该报错")
	}
	if strings.Contains(err.Error(), "连不上代理") {
		t.Fatalf("代理是通的、只是目标不可达，却报成「连不上代理」—— 会把排障方向带偏: %v", err)
	}
}

// splitHostPortForTest 拆 "host:port"。
func splitHostPortForTest(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("拆地址失败: %v", err)
	}
	n := 0
	for _, c := range p {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return host, n
}

// 一个真实可用的 HTTP 代理（转发型）：应当检测为通。
func TestProxyProbeSucceedsWithWorkingProxy(t *testing.T) {
	// 目标站
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("1.2.3.4"))
	}))
	defer api.Close()

	// 代理
	//
	// ⚠️ 计数用原子操作 —— handler 跑在 HTTP server 的 goroutine 里，
	// 裸 `proxied++` 与主 goroutine 的读构成数据竞争，`-race` 会报出来。
	var proxied atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		outReq, err := http.NewRequest(r.Method, r.URL.String(), nil)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		buf := make([]byte, 4096)
		n, _ := resp.Body.Read(buf)
		_, _ = w.Write(buf[:n])
	}))
	defer proxy.Close()

	pu, _ := url.Parse(proxy.URL)
	host, port := splitHostPortForTest(t, pu.Host)
	cfg := ProxyConfig{Enabled: true, Scheme: "http", Host: host, Port: port}
	client := &http.Client{Transport: newTransportWithProxy(cfg), Timeout: 5 * time.Second}

	old := proxyProbeTargets
	proxyProbeTargets = []string{api.URL}
	t.Cleanup(func() { proxyProbeTargets = old })

	if _, err := connectThroughProxy(context.Background(), client, cfg); err != nil {
		t.Fatalf("可用的代理却检测失败: %v", err)
	}
	if proxied.Load() == 0 {
		t.Fatalf("请求没经过代理")
	}
	_ = fmt.Sprint()
}
