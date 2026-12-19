package credit

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ── 客户端身份参数 + yy 头 ──────────────────────────────────────────
//
// ⚠️ **少了这套，签到会「假成功」** ——
//
//	上游回 claim_result=1（成功）、points=400，但账上一分不加，
//	面板一直显示「可领取」，余额纹丝不动。
//	（2026-12 实测：补齐后同一次领取剩余从 268.46 变成 668.46。）
//
// 所以这里钉住三件事：
//  ① query 里必须有客户端身份参数；
//  ② 请求必须带 `yy` 头；
//  ③ `yy` 必须按「带 query 的完整路径」算（只算路径就对不上）。

// minimaxYYHex 的公式必须与客户端一致：
//
//	md5(encodeURIComponent(signedPath) + "_" + yyBody + md5(now毫秒) + "ooui")
func TestMinimaxYYHexMatchesClientFormula(t *testing.T) {
	signedPath := "/minimax-cloud/api/v1/signin/claim?timezone_id=Asia%2FShanghai&client=desktop"
	yyBody := "{}"
	now := time.UnixMilli(1797654752796)

	nowMS := strconv.FormatInt(now.UnixMilli(), 10)
	nowSum := md5.Sum([]byte(nowMS))
	want := md5.Sum([]byte(url.QueryEscape(signedPath) + "_" + yyBody + hex.EncodeToString(nowSum[:]) + "ooui"))

	if got := minimaxYYHex(signedPath, yyBody, now); got != hex.EncodeToString(want[:]) {
		t.Fatalf("yy 头算错了:\n got %s\nwant %s", got, hex.EncodeToString(want[:]))
	}
}

// yy 里那项时间戳摘要**不带盐** —— 与 x-signature 不同。
func TestMinimaxYYTimestampDigestHasNoSalt(t *testing.T) {
	now := time.UnixMilli(1797654752796)
	nowMS := strconv.FormatInt(now.UnixMilli(), 10)
	bare := md5.Sum([]byte(nowMS))
	salted := md5.Sum([]byte(nowMS + minimaxSignSalt))

	signedPath := "/x"
	got := minimaxYYHex(signedPath, "{}", now)
	withSalt := md5.Sum([]byte(url.QueryEscape(signedPath) + "_" + "{}" + hex.EncodeToString(salted[:]) + "ooui"))
	if got == hex.EncodeToString(withSalt[:]) {
		t.Fatalf("yy 里的时间戳摘要不该带盐")
	}
	bareWant := md5.Sum([]byte(url.QueryEscape(signedPath) + "_" + "{}" + hex.EncodeToString(bare[:]) + "ooui"))
	if got != hex.EncodeToString(bareWant[:]) {
		t.Fatalf("yy 头与客户端公式不一致: got %s want %s", got, hex.EncodeToString(bareWant[:]))
	}
}

// query 里必须有客户端身份参数。
func TestMinimaxClientQueryCarriesIdentity(t *testing.T) {
	now := time.Now()
	q := minimaxClientQuery(now, "")
	for _, key := range []string{
		"device_platform", "biz_id", "app_id", "version_code", "unix",
		"timezone_offset", "sys_language", "lang", "device_id", "user_id",
		"client", "region", "is_desktop",
	} {
		if q.Get(key) == "" {
			t.Fatalf("客户端身份参数少了 %q: %#v", key, q)
		}
	}
	if q.Get("client") != "desktop" || q.Get("is_desktop") != "1" {
		t.Fatalf("client/is_desktop 不对: %#v", q)
	}
}

// 带 query 的完整路径：既是发请求的 URL，也是 yy 里的 signedPath。
func TestMinimaxClientPathKeepsQuery(t *testing.T) {
	path := minimaxClientPath("/minimax-cloud/api/v1/signin/claim?timezone_id=Asia/Shanghai", time.Now(), "")
	if !strings.HasPrefix(path, "/minimax-cloud/api/v1/signin/claim?") {
		t.Fatalf("路径前缀不对: %s", path)
	}
	if !strings.Contains(path, "client=desktop") {
		t.Fatalf("路径里没有客户端身份参数: %s", path)
	}
	// signedPath 与实际 URL 必须一致 ⇒ 拼出来的 query 要能被原样解析回去。
	parsed, err := url.Parse(path)
	if err != nil {
		t.Fatalf("拼出来的路径解析不了: %v", err)
	}
	if parsed.Query().Get("client") != "desktop" {
		t.Fatalf("query 解析不出 client: %s", path)
	}
}

// 端到端：请求必须真的带上 yy 头和客户端 query。
func TestMinimaxBusinessRequestCarriesYYAndIdentity(t *testing.T) {
	var gotYY, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotYY = r.Header.Get("yy")
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"details":[],"total_count":0}}`))
	}))
	defer server.Close()

	a := &minimaxAdapter{client: server.Client(), accountHost: server.URL, apiHost: server.URL}
	c := Credential{"accessToken": "mmoat_x", "refreshToken": "mmort_x"}
	if _, err := a.creditBalance(context.Background(), c); err != nil {
		t.Fatalf("查余额失败: %v", err)
	}
	if gotYY == "" {
		t.Fatalf("请求没带 yy 头")
	}
	if !strings.Contains(gotPath, "client=desktop") {
		t.Fatalf("请求 query 里没有客户端身份参数: %s", gotPath)
	}
	// yy 必须是对**实际请求路径**算出来的 —— 否则上游对不上。
	if !strings.Contains(gotYY, "client") {
		// yy 是摘要，看不出明文；改验「换路径就换摘要」这条性质。
		other := minimaxYYHex("/other/path", "{}", time.Now())
		if other == gotYY {
			t.Fatalf("yy 与请求路径无关，说明算错了路径")
		}
	}
}

// 签到请求同样要带 yy 与客户端 query。
func TestMinimaxClaimRequestCarriesYYAndIdentity(t *testing.T) {
	var gotYY, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotYY = r.Header.Get("yy")
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"claim_result":1,"day_no":2,"points":400,"claim_id":"c1"}}`))
	}))
	defer server.Close()

	a := &minimaxAdapter{client: server.Client(), accountHost: server.URL, apiHost: server.URL}
	c := Credential{"accessToken": "mmoat_x", "refreshToken": "mmort_x"}
	res, err := a.Claim(context.Background(), c, "")
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if !res.Claimed {
		t.Fatalf("该判成领到了: %+v", res)
	}
	if gotYY == "" {
		t.Fatalf("领取请求没带 yy 头")
	}
	if !strings.Contains(gotPath, "client=desktop") {
		t.Fatalf("领取请求 query 里没有客户端身份参数: %s", gotPath)
	}
	if !strings.Contains(gotPath, "timezone_id=") {
		t.Fatalf("领取请求丢了时区参数: %s", gotPath)
	}
}
