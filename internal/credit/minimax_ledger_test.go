package credit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// ── 上游只对「像客户端的请求」记账 ──────────────────────────────────
//
// ⚠️ **这是本条根因的回归测试** ——
//
//	上游对缺客户端身份参数（query）与 `yy` 头的请求，会回一个
//	**假成功**：claim_result=1（成功）、points=400，
//	但账上一分不加、面板仍显示「可领取」。
//	症状是「点了签到，余额没变化」。
//
//	假服务器在这里就按上游的规矩来：
//	请求缺 yy 头或 query 里没有 client=desktop ⇒ 只回成功，不发积分。
//
// ⚠️ **这个测试必须真的能失败** ——
//
//	若哪天签名/参数又被改坏，它要立刻红；
//	所以断言的是**余额有没有涨**，不是「有没有回 200」。

// minimaxLedgerServer 模拟上游的记账规矩：
// 带客户端身份 + yy 头才发积分；否则回"成功"但不记账。
func minimaxLedgerServer(t *testing.T, ledger *atomic.Int64) *httptest.Server {
	t.Helper()
	detail := `{"remaining_amount":"100.00","granted_amount":"200.00","consumed_amount":"100.00"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		isClient := r.Header.Get("yy") != "" && r.URL.Query().Get("client") == "desktop"
		switch {
		case strings.Contains(r.URL.Path, "credit/details"):
			w.WriteHeader(200)
			if isClient {
				_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"details":[` + detail + `],"total_count":1}}`))
			} else {
				// 不带客户端身份 ⇒ 上游只回一份空账本。
				_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"details":[],"total_count":0}}`))
			}
		case strings.Contains(r.URL.Path, "signin/status"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"days":[` +
				`{"day_no":1,"status":3,"points":20,"is_today":false},` +
				`{"day_no":2,"status":2,"points":20,"is_today":true}]}}`))
		case strings.Contains(r.URL.Path, "signin/claim"):
			w.WriteHeader(200)
			if isClient {
				ledger.Add(1)
				_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"claim_result":1,"day_no":2,"points":20,"claim_id":"c1"}}`))
			} else {
				// ⚠️ 假成功：回成功，但不发积分（上游对非客户端请求就是这样）。
				_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"claim_result":1,"day_no":2,"points":20,"claim_id":"c0"}}`))
			}
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// 领取必须让上游**真的记一笔** —— 只回 200 不算成功。
func TestMinimaxClaimActuallyCreditsWhenClientIdentityPresent(t *testing.T) {
	ledger := atomic.Int64{}
	server := minimaxLedgerServer(t, &ledger)
	a := &minimaxAdapter{client: server.Client(), accountHost: server.URL, apiHost: server.URL}
	c := Credential{"accessToken": "mmoat_x", "refreshToken": "mmort_x"}

	res, err := a.Claim(context.Background(), c, "")
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if !res.Claimed {
		t.Fatalf("该判成领到了: %+v", res)
	}
	if ledger.Load() != 1 {
		t.Fatalf("上游没记账（ledger=%d）—— 请求缺客户端身份参数或 yy 头，"+
			"上游会回假成功：签到显示成功，余额却不变", ledger.Load())
	}
}

// 余额查询也要带客户端身份 —— 否则上游回空账本，页面显示余额 0。
func TestMinimaxCreditsRequestCarriesClientIdentity(t *testing.T) {
	ledger := atomic.Int64{}
	server := minimaxLedgerServer(t, &ledger)
	a := &minimaxAdapter{client: server.Client(), accountHost: server.URL, apiHost: server.URL}
	c := Credential{"accessToken": "mmoat_x", "refreshToken": "mmort_x"}

	bal, err := a.creditBalance(context.Background(), c)
	if err != nil {
		t.Fatalf("查余额失败: %v", err)
	}
	if bal.Remaining == nil {
		t.Fatalf("余额缺失")
	}
	if *bal.Remaining <= 0 {
		t.Fatalf("余额为 %v —— 上游回了空账本，说明请求缺客户端身份参数", *bal.Remaining)
	}
}
