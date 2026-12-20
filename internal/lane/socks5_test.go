package lane

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// ⚠️ **socks5 代理不能走 `http.Transport.Proxy`** ——
//
//	Go 的 Transport.Proxy 只会用 **HTTP CONNECT** 去问代理。
//	填 `socks5://…` 时，Go 照样发 HTTP CONNECT ——
//	对只说 SOCKS5 协议的端口（Clash / Surge / v2ray 的 socks5 混合端口
//	有的是纯 socks5）来说**协议对不上，必然连不上**。
//
//	症状：管理台里把协议选成 socks5，代理状态永远是「不通」，
//	而同一个工具的 http 端口却是通的。
//
// 这里用一只"只会说 SOCKS5"的假服务器复现。

// socks5OnlyServer 是一只只说 SOCKS5 的服务器：
// 回 SOCKS5 握手应答，然后就不认 HTTP 了。
func socks5OnlyServer(t *testing.T, firstByte chan<- []byte) string {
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
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 64)
				n, _ := c.Read(buf)
				// ⚠️ **必须拷一份再发** ——
				//
				//	buf 是这个 goroutine 复用的缓冲区（下面还会再 Read 一次），
				//	直接把 buf[:n] 送进 channel 的话，接收方读它的同时
				//	这里正在写同一块内存 —— `-race` 会直接报数据竞争。
				first := make([]byte, n)
				copy(first, buf[:n])
				select {
				case firstByte <- first:
				default:
				}
				// SOCKS5 握手应答：版本 5、方法 0（无认证）。
				_, _ = c.Write([]byte{0x05, 0x00})
				// 然后它就不认 HTTP 了 —— 一直等，直到对端断开。
				_, _ = c.Read(make([]byte, 64))
			}(conn)
		}
	}()
	return ln.Addr().String()
}

// Go 1.24 起的标准库 `Transport.Proxy` **原生支持 socks5** ——
// 配 `socks5://` 时发出去的是 SOCKS5 握手（05 01 00），不是 HTTP CONNECT。
//
// 这条测试是**防回归**用的：哪天 transport 改成手搓 DialContext 而漏了
// socks5 支持，这里会立刻红 —— 因为对只说 SOCKS5 的端口发 HTTP CONNECT
// 是必然连不上的。
func TestSocks5ProxyMustNotUseTransportProxy(t *testing.T) {
	first := make(chan []byte, 4)
	addr := socks5OnlyServer(t, first)

	// 用现在的实现：socks5:// 也交给 Transport.Proxy。
	cfg := ProxyConfig{Enabled: true, Scheme: "socks5", Host: "127.0.0.1", Port: portOf(t, addr)}
	client := &http.Client{Transport: newTransportWithProxy(cfg), Timeout: 3 * time.Second}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.invalid/", nil)
	_, _ = client.Do(req)

	select {
	case data := <-first:
		if len(data) < 3 || data[0] != 0x05 {
			t.Fatalf("socks5 首包 = %q —— 不是 SOCKS5 握手（应为 05 01 00），"+
				"说明 transport 把 socks5 当成 HTTP 代理了，那必然连不上 socks5 端口",
				string(data))
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("根本没连上假 socks5 服务器")
	}
}

// portOf 从 "host:port" 里取出端口。
func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("拆地址失败: %v", err)
	}
	n := 0
	for _, c := range p {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return n
}
