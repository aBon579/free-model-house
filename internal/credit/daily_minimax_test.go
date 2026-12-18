package credit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ── 今日消耗：MiniMax 端到端 ────────────────────────────────────────

// minimaxDailyServer 造一个按路径返回不同响应的假上游。
//
//	余额用 remaining 变量控制，好让同一个服务器先报 100、再报 70。
//	claimAfter 非空时，**领取请求到达后**余额才切到它 ——
//	真实上游就是这样：领取前报 70，领取之后才变成 90。
func minimaxDailyServer(t *testing.T, remaining *string, balanceInData bool, claimAfter ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "signin/claim"):
			if len(claimAfter) > 0 {
				*remaining = claimAfter[0]
			}
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"claim_result":1,"points":20}}`))
		case strings.Contains(r.URL.Path, "credit/details"):
			detail := `{"remaining_amount":"` + *remaining + `","granted_amount":"200.00","consumed_amount":"100.00"}`
			if balanceInData {
				w.WriteHeader(200)
				_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"details":[` + detail + `],"total_count":1}}`))
				return
			}
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"details":[` + detail + `],"total_count":1}`))
		case strings.Contains(r.URL.Path, "signin/status"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"days":[` +
				`{"day_no":1,"status":3,"points":20,"is_today":false},` +
				`{"day_no":2,"status":2,"points":20,"is_today":true}]}}`))
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// minimaxDailyManager 造一个带真实存储的 Manager，账号直接落进状态里。
func minimaxDailyManager(t *testing.T, server *httptest.Server) *Manager {
	t.Helper()
	db, vault := newTestStore(t)
	m := openManager(t, db, vault)
	m.adapters = map[string]Adapter{"minimax": &minimaxAdapter{
		client:      server.Client(),
		accountHost: server.URL,
		apiHost:     server.URL,
	}}
	sealState(t, db, vault, `{"accounts":[{"id":"a1","provider":"minimax","name":"测试号","enabled":true,`+
		`"credential":{"accessToken":"mock-access","expiresAt":`+
		strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)+`}}],"lastAutoClaim":{}}`)
	loaded, err := NewManager(db, vault, &http.Client{})
	if err != nil {
		t.Fatalf("装载状态失败: %v", err)
	}
	loaded.adapters = m.adapters
	return loaded
}

// minimaxDailyUsage 从 DailyUsage 里挑出 MiniMax 那一行。
//
// ⚠️ 渠道顺序是固定的（qoder / qodercn / trae / minimax）——
//
//	按位置取会取到别的渠道，测出来的东西自己都看不懂。
func minimaxDailyUsage(m *Manager) DailyUsedInfo {
	for _, u := range m.DailyUsage() {
		if u.Provider == "minimax" {
			return u
		}
	}
	return DailyUsedInfo{}
}

// ⚠️ **今日消耗必须真的走起来** ——
//
//	这是首页「今日消耗」那一行的完整链路：
//	Credits() 取余额 → 建基线 → 余额减少 → DailyUsage() 算出差值。
//
//	链路里任何一环断了，页面上的今日消耗就是恒 0，
//	而 Credit 页上的「查询余额」照样能显示实时值 ——
//	因为那条路是当场调上游、响应直接回页面，不经过存储快照。
//
//	两种响应形状都要跑通：
//	① `details` 在顶层
//	② `details` 在 `data` 包装层里
func TestMinimaxDailyUsedCountsDownRealSpend(t *testing.T) {
	for _, inData := range []bool{false, true} {
		name := "顶层 details"
		if inData {
			name = "data 包装层"
		}
		t.Run(name, func(t *testing.T) {
			remaining := "100.00"
			server := minimaxDailyServer(t, &remaining, inData)
			m := minimaxDailyManager(t, server)

			// 第一次刷新：建立基线（今天第一次看到 100）。
			if _, err := m.Credits(context.Background(), "a1"); err != nil {
				t.Fatalf("首次刷新失败: %v", err)
			}
			usage := minimaxDailyUsage(m)
			if !usage.Known {
				t.Fatal("余额必须算得出来 —— 算不出来时首页卡片显示的是「余额未知」")
			}
			if usage.Remaining != 100 {
				t.Fatalf("剩余 = %v, want 100", usage.Remaining)
			}
			if usage.UsedToday != 0 {
				t.Fatalf("刚开始时今日消耗该是 0，实际 %v", usage.UsedToday)
			}

			// 花了 30 分：上游报的剩余变成 70 —— 同一个 Manager 再刷一次。
			remaining = "70.00"
			if _, err := m.Credits(context.Background(), "a1"); err != nil {
				t.Fatalf("二次刷新失败: %v", err)
			}
			usage2 := minimaxDailyUsage(m)
			if usage2.Remaining != 70 {
				t.Fatalf("剩余 = %v, want 70", usage2.Remaining)
			}
			if usage2.UsedToday != 30 {
				t.Fatalf("今日消耗 = %v, want 30（基线 100 − 当前 70）", usage2.UsedToday)
			}
		})
	}
}

// ⚠️ **上游偶发失败时，别把已知的余额清空** ——
//
//	上游抖一下，页面上的余额就从真实值掉成 0，今日消耗也跟着归零 ——
//	用户会以为积分凭空没了。旧数字至少还是上一次的真值，
//	下一轮刷新自然就更新了。
func TestMinimaxKeepsLastBalanceWhenQueryFails(t *testing.T) {
	fail := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "credit/details"):
			if fail {
				w.WriteHeader(500)
				_, _ = w.Write([]byte(`{"error":"upstream boom"}`))
				return
			}
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"details":[` +
				`{"remaining_amount":"100.00"}],"total_count":1}}`))
		case strings.Contains(r.URL.Path, "signin/status"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"days":[` +
				`{"day_no":1,"status":3,"points":20,"is_today":true}]}}`))
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)

	m := minimaxDailyManager(t, server)
	if _, err := m.Credits(context.Background(), "a1"); err != nil {
		t.Fatalf("首次刷新失败: %v", err)
	}
	if got := minimaxDailyUsage(m).Remaining; got != 100 {
		t.Fatalf("首次剩余 = %v, want 100", got)
	}

	// 余额查询失败 —— 签到仍成功。
	fail = true
	if _, err := m.Credits(context.Background(), "a1"); err != nil {
		t.Fatalf("余额失败时不该整个失败（签到还是好的）: %v", err)
	}
	usage := minimaxDailyUsage(m)
	if !usage.Known {
		t.Fatal("余额该保留上一次的值，而不是变成未知")
	}
	if usage.Remaining != 100 {
		t.Fatalf("余额查询失败后剩余 = %v, want 100（要保留上次的真值）", usage.Remaining)
	}
}

// ⚠️ **基线必须落在账号上** ——
//
//	基线建不出来（余额算不出）时，今日消耗恒为 0，
//	而"剩余"也是未知 —— 用户看到的就是一个安静的 0。
func TestMinimaxDailyBaselineIsRecorded(t *testing.T) {
	remaining := "100.00"
	server := minimaxDailyServer(t, &remaining, true)
	m := minimaxDailyManager(t, server)
	if _, err := m.Credits(context.Background(), "a1"); err != nil {
		t.Fatalf("刷新失败: %v", err)
	}
	bl := m.state.Accounts[0].DailyBaseline
	if bl == nil {
		t.Fatal("基线没记下来 —— 今日消耗永远算不出来")
	}
	if bl.Remaining != 100 {
		t.Fatalf("基线 = %v, want 100", bl.Remaining)
	}
	if bl.Day != creditDay(time.Now()) {
		t.Fatalf("基线日期 = %q, want %q", bl.Day, creditDay(time.Now()))
	}
}

// ⚠️ **三个端点必须走同一个剥壳入口** ——
//
//	这条上游是信封形状（`{base_resp, data: {...}}`）。
//	每个端点各写各的剥壳，迟早有一个**漏掉** ——
//	漏掉的那个不报错，只是安静地取不到字段：
//	签到面板与领取结果剥了，积分余额没剥，于是余额恒为"未知"，
//	首页「今日消耗」跟着恒为 0，而 Credit 页的「查询余额」
//	（当场调上游、响应直接回页面）看起来一切正常。
//
//	所以这里是**三个端点一起验**：少剥一层都不行。
func TestMinimaxPayloadUnwrapsForEveryEndpoint(t *testing.T) {
	payload := map[string]any{
		"base_resp": map[string]any{"status_code": float64(0)},
		"data": map[string]any{
			"details":      []any{map[string]any{"remaining_amount": "100.00"}},
			"total_count":  float64(1),
			"days":         []any{map[string]any{"day_no": float64(1), "status": float64(3), "is_today": true}},
			"claim_result": float64(1),
		},
	}
	// 余额
	balance, ok := minimaxCreditBalance(payload)
	if !ok || balance.Remaining == nil || *balance.Remaining != 100 {
		t.Fatalf("余额没剥开: ok=%v %#v", ok, balance)
	}
	// 签到面板
	campaign, ok := minimaxSigninCampaign(payload)
	if !ok || !campaign.Claimed {
		t.Fatalf("签到面板没剥开: ok=%v %#v", ok, campaign)
	}
	// 领取结果（Claim 内部用的就是同一个函数）
	if got := minimaxPayload(payload)["claim_result"]; got == nil {
		t.Fatal("领取结果没剥开")
	}
}

// 再套一层也要剥开 —— 上游随时可能在 `data` 里再包一层。
func TestMinimaxPayloadUnwrapsNested(t *testing.T) {
	deep := map[string]any{
		"base_resp": map[string]any{"status_code": float64(0)},
		"data": map[string]any{
			"data": map[string]any{
				"details":     []any{map[string]any{"remaining_amount": "42.00"}},
				"total_count": float64(1),
			},
		},
	}
	balance, ok := minimaxCreditBalance(deep)
	if !ok || balance.Remaining == nil || *balance.Remaining != 42 {
		t.Fatalf("嵌套两层没剥开: ok=%v %#v", ok, balance)
	}
}

// ⚠️ **同层既有目标字段、又有一个叫 `result` 的业务对象时，不许多剥** ——
//
//	剥壳是"有 data/result 就剥一层"。要是这一层里同时有要取的 `details`
//	和一个同名的业务对象，多剥一层就把 `details` 弄丢了 ——
//	症状还是那个静默的 0。
func TestMinimaxPayloadStopsAtLayerHoldingTheField(t *testing.T) {
	payload := map[string]any{
		"base_resp": map[string]any{"status_code": float64(0)},
		"data": map[string]any{
			"details":     []any{map[string]any{"remaining_amount": "77.00"}},
			"total_count": float64(1),
			// 同一层里还有别的业务对象 —— 但目标字段就在这一层，不能再剥。
			"result": map[string]any{"something": "else"},
		},
	}
	balance, ok := minimaxCreditBalance(payload)
	if !ok {
		t.Fatal("balance not parsed")
	}
	if balance.Remaining == nil || *balance.Remaining != 77 {
		t.Fatalf("remaining = %#v, want 77（不该被多剥一层）", balance.Remaining)
	}
}

// ⚠️ **签到领到的积分要补进基线** ——
//
//	领取把剩余推高了，不补基线的话今天已经花掉的积分会被冲掉：
//	差值变负 → 钳成 0 → 今日消耗凭空消失。
//
//	这是"每天零点重置 + 签到补增量"这套算法的最后一环。
func TestMinimaxClaimAddsBackToBaseline(t *testing.T) {
	remaining := "100.00"
	server := minimaxDailyServer(t, &remaining, true, "90.00")
	m := minimaxDailyManager(t, server)

	// 建基线：今天第一次看到 100。
	if _, err := m.Credits(context.Background(), "a1"); err != nil {
		t.Fatalf("首次刷新失败: %v", err)
	}
	// 花掉 30：上游报的剩余变成 70。
	remaining = "70.00"
	if _, err := m.Credits(context.Background(), "a1"); err != nil {
		t.Fatalf("二次刷新失败: %v", err)
	}
	if got := minimaxDailyUsage(m).UsedToday; got != 30 {
		t.Fatalf("花掉 30 之后今日消耗该是 30，实际 %v", got)
	}

	// 签到领到 20：领取请求到达后上游才报 90 —— 今天已经花掉的 30 分不能被冲掉。
	if _, err := m.Claim(context.Background(), "a1", ""); err != nil {
		t.Fatalf("签到失败: %v", err)
	}
	usage := minimaxDailyUsage(m)
	if usage.Remaining != 90 {
		t.Fatalf("领取后剩余 = %v, want 90", usage.Remaining)
	}
	bl := m.state.Accounts[0].DailyBaseline
	t.Logf("领取后基线: day=%v remaining=%v", bl.Day, bl.Remaining)
	if usage.UsedToday != 30 {
		t.Fatalf("领取后今日消耗该还是 30（领取的 20 分要补进基线），实际 %v", usage.UsedToday)
	}
}
