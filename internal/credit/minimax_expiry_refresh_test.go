package credit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ── 凭据过期时间：客户端形态 expiresAtMs 的识别与修复 ────────────────

func minimaxTestExpiryMS() int64 { return time.Now().Add(time.Hour).UnixMilli() }

func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

// 客户端令牌文件（auth.json）的 credential 形状：expiresAtMs 是毫秒数，
// expiresAt 在备份透传时**不存在**。别名识别断在半路的话，
// 落盘的过期时间就是 0，主动刷新永远不会触发。
func minimaxMsAccountState(extra string) string {
	return `{"accounts":[{"id":"a1","provider":"minimax","name":"测试号","enabled":true,` +
		`"credential":{"accessToken":"mmoat_expired","refreshToken":"mmort_live",` +
		`"expiresAtMs":` + itoa64(minimaxTestExpiryMS()) + `}` + extra + `}],"lastAutoClaim":{}}`
}

// 装载老库存：expiresAtMs 形状必须被就地修复成 expiresAt（持久化，不止内存里对）。
func TestMinimaxLoadRepairsExpiresAtMs(t *testing.T) {
	db, vault := newTestStore(t)
	sealState(t, db, vault, minimaxMsAccountState(`,"revision":1`))
	m := openManager(t, db, vault)

	a, err := m.account("a1")
	if err != nil {
		t.Fatalf("读账号失败: %v", err)
	}
	if a.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("装载后过期时间仍缺失: %v（expiresAtMs 别名没生效）", a.ExpiresAt)
	}
	raw := rawState(t, db, vault)
	accounts := raw["accounts"].([]any)
	cred := accounts[0].(map[string]any)["credential"].(map[string]any)
	if _, ok := cred["expiresAtMs"]; ok {
		t.Fatalf("旧键 expiresAtMs 应该被清掉，凭据里还在: %#v", cred)
	}
	if got := Timestamp(cred["expiresAt"]); got <= 0 {
		t.Fatalf("落盘凭据里没有 expiresAt: %#v", cred)
	}
}

// 导入路径（备份还原）同样要把这个形状认出来。
func TestMinimaxImportAcceptsExpiresAtMs(t *testing.T) {
	db, vault := newTestStore(t)
	m := openManager(t, db, vault)
	m.adapters = map[string]Adapter{"minimax": &minimaxAdapter{client: &http.Client{}}}

	count, err := m.Import(context.Background(), []BackupAccount{{
		Provider:   "minimax",
		Name:       "导入号",
		Credential: Credential{"accessToken": "mmoat_x", "refreshToken": "mmort_x", "expiresAtMs": float64(minimaxTestExpiryMS())},
	}})
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("导入数量 = %d, want 1", count)
	}
	if len(m.state.Accounts) != 1 {
		t.Fatalf("账号数 = %d", len(m.state.Accounts))
	}
	if m.state.Accounts[0].ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("导入后过期时间缺失: %v", m.state.Accounts[0].ExpiresAt)
	}
}

// ── 401 反应式刷新 ──────────────────────────────────────────────────

// minimaxExpiryServer：凭据相关的读接口先回 401 一次（failAfter 次），
// 之后放行；刷新端点按 refreshShouldFail 成功或失败。failAfter<=0 表示一次都不挡。
func minimaxExpiryServer(t *testing.T, failAfter int, refreshShouldFail bool) (*httptest.Server, *int) {
	t.Helper()
	detail := `{"remaining_amount":"100.00","granted_amount":"200.00","consumed_amount":"100.00"}`
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/oauth2/token"):
			if refreshShouldFail {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token 已失效"}`))
				return
			}
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"access_token":"mmoat_new","refresh_token":"mmort_new","token_type":"Bearer","expires_in":36000,"scope":"agent.default"}`))
		case strings.Contains(r.URL.Path, "credit/details"):
			calls++
			if calls <= failAfter {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"invalid access token"}`))
				return
			}
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"details":[` + detail + `],"total_count":1}}`))
		case strings.Contains(r.URL.Path, "signin/status"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"days":[` +
				`{"day_no":1,"status":3,"points":20,"is_today":false},` +
				`{"day_no":2,"status":2,"points":20,"is_today":true}]}}`))
		case strings.Contains(r.URL.Path, "signin/claim"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"data":{"claim_result":1,"points":20}}`))
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

// 凭据里存一个**已过期**的令牌（让 activeCredential 不去主动刷新，
// 逼出业务请求撞 401 之后的那条反应式路径）。
//
// ⚠️ 过期时间要同时写两处：
//
//   - credential 里的 expiresAt（真实落盘形状）
//   - 账号顶层的 expiresAt（装载路径不从 credential 反推）
//
// 而 token 有效性靠**未来时间**保证 —— 否则适配器的本地校验（token_expired）
// 会在业务请求发出去之前就拦下，反应式刷新的那次机会被它吃掉。
func minimaxStaleManager(t *testing.T, server *httptest.Server) *Manager {
	t.Helper()
	db, vault := newTestStore(t)
	m := openManager(t, db, vault)
	m.adapters = map[string]Adapter{"minimax": &minimaxAdapter{
		client:      server.Client(),
		accountHost: server.URL,
		apiHost:     server.URL,
	}}
	future := time.Now().Add(time.Hour).UnixMilli()
	sealState(t, db, vault, `{"accounts":[{"id":"a1","provider":"minimax","name":"测试号","enabled":true,`+
		`"revision":1,"expiresAt":`+itoa64(future)+`,`+
		`"credential":{"accessToken":"mmoat_old","refreshToken":"mmort_live","expiresAt":`+
		itoa64(future)+`}}],"lastAutoClaim":{}}`)
	loaded, err := NewManager(db, vault, &http.Client{})
	if err != nil {
		t.Fatalf("装载状态失败: %v", err)
	}
	loaded.adapters = m.adapters
	return loaded
}

// Credits 撞 401：自动刷新一次凭据并重试，成功后旧令牌被替换。
func TestMinimaxCreditsRefreshesAfter401(t *testing.T) {
	server, calls := minimaxExpiryServer(t, 1, false)
	m := minimaxStaleManager(t, server)

	credits, err := m.Credits(context.Background(), "a1")
	if err != nil {
		t.Fatalf("401 后该自动刷新重试，实际失败: %v", err)
	}
	if len(credits.Balances) == 0 {
		t.Fatal("刷新重试后没拿到余额")
	}
	if *calls != 2 {
		t.Fatalf("credit/details 调用次数 = %d, want 2（一次 401 + 一次重试）", *calls)
	}
	a, err := m.account("a1")
	if err != nil {
		t.Fatalf("读账号失败: %v", err)
	}
	if a.Credential.Text("accessToken") != "mmoat_new" {
		t.Fatalf("令牌没换成新的: %q", a.Credential.Text("accessToken"))
	}
	if a.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("刷新后过期时间缺失: %v", a.ExpiresAt)
	}
	if a.Error != "" {
		t.Fatalf("刷新成功后不该留着错误: %q", a.Error)
	}
}

// Claim 路径同理：预读余额撞 401 → 刷新 → 重试 → 签到成功。
func TestMinimaxClaimRefreshesAfter401(t *testing.T) {
	server, calls := minimaxExpiryServer(t, 1, false)
	m := minimaxStaleManager(t, server)

	results, err := m.Claim(context.Background(), "a1", "")
	if err != nil {
		t.Fatalf("401 后该自动刷新重试，实际失败: %v", err)
	}
	if len(results) == 0 || !results[0].Claimed {
		t.Fatalf("签到结果不对: %#v", results)
	}
	if *calls != 3 {
		t.Fatalf("credit/details 调用次数 = %d, want 3（401 + 重试预读 + 领取后回读）", *calls)
	}
	a, _ := m.account("a1")
	if a.Credential.Text("accessToken") != "mmoat_new" {
		t.Fatalf("令牌没换成新的: %q", a.Credential.Text("accessToken"))
	}
}

// ⚠️ 领取成功后**不能**把凭据档（停到人工解除）落在号上 ——
//
//	失败发生在刷新之前，刷新成功意味着凭据活了，那一档的前提已经没了。
//	修这个 bug 之前，401 → 永久停领，哪怕令牌其实换一次就好。
func TestMinimax401RefreshLeavesNoCredentialHold(t *testing.T) {
	server, _ := minimaxExpiryServer(t, 1, false)
	m := minimaxStaleManager(t, server)

	if _, err := m.Claim(context.Background(), "a1", ""); err != nil {
		t.Fatalf("签到失败: %v", err)
	}
	a, _ := m.account("a1")
	if a.ClaimCooldownKind != "" || a.ClaimCooldownUntil != 0 {
		t.Fatalf("刷新成功后不该留领取暂停档: kind=%q until=%d", a.ClaimCooldownKind, a.ClaimCooldownUntil)
	}
}

// 刷新也失败（refresh_token 已死）：这才轮到"停到人工解除"，而且不能换掉旧令牌。
func TestMinimaxRefreshFailureFallsBackToCredentialHold(t *testing.T) {
	server, calls := minimaxExpiryServer(t, 1, true)
	m := minimaxStaleManager(t, server)

	if _, err := m.Claim(context.Background(), "a1", ""); err == nil {
		t.Fatal("刷新也失败时该报错")
	}
	if *calls != 1 {
		t.Fatalf("credit/details 调用次数 = %d, want 1（不该重试第二次）", *calls)
	}
	a, _ := m.account("a1")
	if a.ClaimCooldownKind != claimKindCredential {
		t.Fatalf("刷新失败该落凭据档, 实际 kind=%q", a.ClaimCooldownKind)
	}
	if a.Credential.Text("accessToken") != "mmoat_old" {
		t.Fatalf("刷新失败不该换掉旧令牌: %q", a.Credential.Text("accessToken"))
	}
}

// 装载修复也要经得起落盘往返：解密出来的状态里凭据已换成标准键。
func TestMinimaxStateRoundTripKeepsExpiry(t *testing.T) {
	db, vault := newTestStore(t)
	sealState(t, db, vault, minimaxMsAccountState(`,"revision":1`))
	openManager(t, db, vault)

	sealed, _, found, err := db.GetSecret(stateSecret)
	if err != nil || !found {
		t.Fatalf("读状态失败: found=%v err=%v", found, err)
	}
	plain, err := vault.Open(sealed)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	var state struct {
		Accounts []struct {
			Credential Credential `json:"credential"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(plain), &state); err != nil {
		t.Fatalf("状态不是 JSON: %v", err)
	}
	if len(state.Accounts) != 1 {
		t.Fatalf("账号数 = %d", len(state.Accounts))
	}
	if Timestamp(state.Accounts[0].Credential["expiresAt"]) <= 0 {
		t.Fatalf("往返之后 expiresAt 丢了: %#v", state.Accounts[0].Credential)
	}
}
