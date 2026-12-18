package credit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// minimaxTestAdapter 把适配器的两个主机都指向本地假服务器。
//
// ⚠️ 主机是**字段**而不是常量，就是为了这一刻 ——
// 整条登录/推理链路必须能在没有真账号的情况下被验证。
func minimaxTestAdapter(t *testing.T, handler func(*http.Request) (int, string)) (*minimaxAdapter, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, text := handler(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(server.Close)
	return &minimaxAdapter{
		client:      server.Client(),
		accountHost: server.URL,
		apiHost:     server.URL,
	}, server
}

func minimaxTestCredential() Credential {
	return Credential{
		"accessToken":  "mock-access",
		"refreshToken": "mock-refresh",
		"expiresAt":    time.Now().Add(time.Hour).UnixMilli(),
	}
}

// ── 令牌 ──────────────────────────────────────────────────────────

// ⚠️ **过期时间只能来自 `expires_in`** ——
//
//	access_token 实测不是 JWT，从 token 里解不出 exp。
//	漏写 expires_at 的话，账号会永远显示「未知」，也永远不会被自动刷新。
func TestMinimaxTokenGrantUsesExpiresIn(t *testing.T) {
	before := time.Now().UnixMilli()
	c, err := minimaxTokenGrant(map[string]any{
		"access_token":  "mmoat_token",
		"refresh_token": "mmort_token",
		"token_type":    "Bearer",
		"expires_in":    float64(1800),
		"scope":         "agent.default openid",
	}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Text("accessToken") != "mmoat_token" || c.Text("refreshToken") != "mmort_token" {
		t.Fatalf("credential not carried over: %#v", c)
	}
	exp := Timestamp(c["expiresAt"])
	if exp < before+1790_000 || exp > time.Now().Add(1810*time.Second).UnixMilli() {
		t.Fatalf("expiresAt not derived from expires_in: %d", exp)
	}
}

// ⚠️ scope 不含产品声明的那一档 ⇒ 凭据无效。
//
//	这是客户端权威实现的硬校验，不做的话上游会返回一份用不了的令牌。
func TestMinimaxTokenGrantRejectsBadPayload(t *testing.T) {
	cases := map[string]map[string]any{
		"no access":    {"refresh_token": "r", "token_type": "Bearer", "expires_in": 10.0, "scope": "agent.default"},
		"no refresh":   {"access_token": "a", "token_type": "Bearer", "expires_in": 10.0, "scope": "agent.default"},
		"bad type":     {"access_token": "a", "refresh_token": "r", "token_type": "mac", "expires_in": 10.0, "scope": "agent.default"},
		"no expires":   {"access_token": "a", "refresh_token": "r", "token_type": "Bearer", "scope": "agent.default"},
		"scope lacks":  {"access_token": "a", "refresh_token": "r", "token_type": "Bearer", "expires_in": 10.0, "scope": "openid"},
		"empty object": {},
	}
	for name, payload := range cases {
		if _, err := minimaxTokenGrant(payload, ""); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// ⚠️ 续期时上游不返回新的 refresh_token 时，**必须沿用旧的那一个** ——
//
//	抹掉它等于让这个账号在下一次续期时彻底失去续期能力。
func TestMinimaxTokenGrantKeepsPreviousRefresh(t *testing.T) {
	c, err := minimaxTokenGrant(map[string]any{
		"access_token": "a", "token_type": "Bearer", "expires_in": 10.0, "scope": "agent.default",
	}, "old-refresh")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Text("refreshToken") != "old-refresh" {
		t.Fatalf("previous refresh token lost: %#v", c)
	}
}

// ── 登录 ──────────────────────────────────────────────────────────

// ⚠️ **两种「还在等」的形态都要认** ——
//
//	OAuth 标准形态是 400 + authorization_pending，
//	MiniMax 账号服务用的是 200 + status=pending。
//	只认一种 → 要么立刻抛错（用户来不及授权），要么永远等。
func TestMinimaxPollLoginAcceptsBothPendingShapes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"http 200 with status", 200, `{"status":"pending"}`},
		{"oauth standard 400", 400, `{"error":"authorization_pending"}`},
		{"slow down", 200, `{"status":"slow_down"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) { return tc.status, tc.body })
			login := &Login{Provider: "minimax", ExpiresAt: time.Now().Add(time.Minute).UnixMilli(),
				Data: Credential{"deviceCode": "dc", "codeVerifier": "cv"}}
			credential, done, err := adapter.PollLogin(context.Background(), login, "")
			if err != nil {
				t.Fatalf("pending must not be an error: %v", err)
			}
			if done || credential != nil {
				t.Fatalf("pending must not complete the login: done=%v credential=%#v", done, credential)
			}
		})
	}
}

// ⚠️ 用户拒绝授权与设备码过期是**两种不同的结局**，消息要能分开。
func TestMinimaxPollLoginReportsDenialAndExpiry(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"status":"denied"}`, "取消"},
		{`{"status":"expired"}`, "过期"},
	} {
		adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) { return 200, tc.body })
		login := &Login{Provider: "minimax", ExpiresAt: time.Now().Add(time.Minute).UnixMilli(),
			Data: Credential{"deviceCode": "dc", "codeVerifier": "cv"}}
		_, _, err := adapter.PollLogin(context.Background(), login, "")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want an error mentioning %q, got %v", tc.want, err)
		}
	}
}

// 完整的一次登录：申请设备码 → 轮询 → 拿到凭据。
func TestMinimaxLoginEndToEnd(t *testing.T) {
	deviceCalls := 0
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		switch r.URL.Path {
		case minimaxDevicePath:
			deviceCalls++
			form := r.Form
			if form.Get("client_id") != minimaxClientID {
				t.Errorf("client_id = %q", form.Get("client_id"))
			}
			if form.Get("scope") != minimaxScope {
				t.Errorf("scope = %q", form.Get("scope"))
			}
			if form.Get("code_challenge_method") != "S256" {
				t.Errorf("code_challenge_method = %q", form.Get("code_challenge_method"))
			}
			if form.Get("code_challenge") == "" {
				t.Error("missing PKCE code_challenge")
			}
			return 200, `{"device_code":"dc-1","user_code":"ABCD-1234","verification_uri":"https://account.minimax.cn/device","verification_uri_complete":"https://account.minimax.cn/device?user_code=ABCD-1234","expires_in":600,"interval":5}`
		case minimaxTokenPath:
			form := r.Form
			if form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
				t.Errorf("grant_type = %q", form.Get("grant_type"))
			}
			if form.Get("device_code") != "dc-1" || form.Get("code_verifier") == "" {
				t.Errorf("poll body wrong: %v", form)
			}
			return 200, `{"access_token":"mmoat_x","refresh_token":"mmort_x","token_type":"Bearer","expires_in":1800,"scope":"agent.default"}`
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			return 404, `{}`
		}
	})
	login, err := adapter.StartLogin(context.Background(), "default")
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	if deviceCalls != 1 {
		t.Fatalf("device code requested %d times", deviceCalls)
	}
	if !strings.Contains(login.URL, "user_code=ABCD-1234") {
		t.Fatalf("login URL should carry the user code: %s", login.URL)
	}
	if !strings.Contains(login.Message, "ABCD-1234") {
		t.Fatalf("the user code must be visible to the operator: %s", login.Message)
	}
	credential, done, err := adapter.PollLogin(context.Background(), login, "")
	if err != nil || !done {
		t.Fatalf("PollLogin: done=%v err=%v", done, err)
	}
	if credential.Text("accessToken") != "mmoat_x" {
		t.Fatalf("unexpected credential: %#v", credential)
	}
}

// ── 模型目录 ──────────────────────────────────────────────────────

func TestMinimaxParseModels(t *testing.T) {
	payload := map[string]any{
		"providers": []any{map[string]any{
			"providerId": "minimax",
			"config": map[string]any{
				"models": map[string]any{
					"MiniMax-M3.1-Flash-Preview": map[string]any{
						"name":                   "M3.1-Flash-Preview",
						"limit":                  map[string]any{"context": 512000.0, "output": 128000.0},
						"context_window_options": []any{512000.0, 1000000.0},
						"modalities":             map[string]any{"input": []any{"text", "image"}},
						"effort_options":         []any{"default", "low", "high"},
						"default_effort":         "low",
						"thinking_config":        map[string]any{"mode": "forced_on"},
					},
					"MiniMax-M3": map[string]any{
						"name":                   "M3",
						"limit":                  map[string]any{"context": 1000000.0, "output": 128000.0},
						"context_window_options": []any{1000000.0},
						"modalities":             map[string]any{"input": []any{"text"}},
						"thinking_config":        map[string]any{"mode": "switchable"},
					},
				},
				"model_order": []any{"MiniMax-M3", "MiniMax-M3.1-Flash-Preview"},
			},
		}},
	}
	models := minimaxParseModels(payload)
	if len(models) != 2 {
		t.Fatalf("want 2 models, got %d: %#v", len(models), models)
	}
	// 远端给了 model_order 就按它排序。
	if models[0].ID != "MiniMax-M3" {
		t.Fatalf("model_order not honoured: %s first", models[0].ID)
	}
	m31 := models[1]
	if m31.Name != "M3.1-Flash-Preview" {
		t.Fatalf("display name lost: %q", m31.Name)
	}
	// ⚠️ 窗口取**档位表最大档**，不是 limit.context。
	if m31.ContextWindow != 1000000 {
		t.Fatalf("context window = %d, want the largest tier 1000000", m31.ContextWindow)
	}
	if !m31.Vision {
		t.Fatal("image input not detected")
	}
	if !m31.Reasoning {
		t.Fatal("reasoning not detected")
	}
	// forced_on ⇒ 不可关 ⇒ 档位表里**不该**有 none。
	if minimaxHasEffort(m31.Efforts, "none") {
		t.Fatalf("forced_on model must not offer the none tier: %v", m31.Efforts)
	}
	m3 := models[0]
	// switchable ⇒ 可关 ⇒ 档位表里要有 none。
	if !minimaxHasEffort(m3.Efforts, "none") || !minimaxHasEffort(m3.Efforts, "on") {
		t.Fatalf("switchable model must offer on/none: %v", m3.Efforts)
	}
}

// ⚠️ 远端目录坏了 ⇒ 回退到内置表，**但必须留下痕迹**。
//
//	静默回退的话，用户会以为"上游就这几个模型"。
func TestMinimaxModelsFallsBackWithError(t *testing.T) {
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		return 500, `{"base_resp":{"status_code":500,"status_msg":"boom"}}`
	})
	models, err := adapter.Models(context.Background(), minimaxTestCredential())
	if err == nil {
		t.Fatal("a broken catalog must be reported, not swallowed")
	}
	if len(models) != len(minimaxFallbackModels()) {
		t.Fatalf("want the built-in catalog, got %d models", len(models))
	}
}

// ⚠️ 兜底表与远端解析口径必须一致 ——
//
//	两处不一致会让"远端失败降级到兜底表"时窗口或档位凭空变化。
func TestMinimaxFallbackMatchesRemoteShape(t *testing.T) {
	for _, m := range minimaxFallbackModels() {
		if m.ContextWindow <= 0 || m.MaxOutput <= 0 {
			t.Fatalf("%s: window/output must be known: %#v", m.ID, m)
		}
		if !m.Reasoning {
			t.Fatalf("%s: the built-in table must mark the thinking models", m.ID)
		}
	}
	if !minimaxHasEffort(minimaxFallbackModels()[1].Efforts, "none") {
		t.Fatal("the switchable model must offer the none tier in the built-in table too")
	}
}

// ── 思考档位 ──────────────────────────────────────────────────────

// ⚠️ 三种思考形态必须分开处理 ——
//
//	只认 adaptive 的模型传 disabled 会被**硬拒**（400）。
func TestMinimaxThinkingField(t *testing.T) {
	adaptive := Model{ID: "MiniMax-M3.1-Flash-Preview", Efforts: []string{"default", "low"}}
	if got := minimaxThinkingField(adaptive, "none"); got == nil || got["type"] != "adaptive" {
		t.Fatalf("adaptive-only model must send adaptive: %#v", got)
	}
	switchable := Model{ID: "MiniMax-M3", Efforts: []string{"on", "none"}}
	if got := minimaxThinkingField(switchable, "none"); got == nil || got["type"] != "disabled" {
		t.Fatalf("switchable model must send disabled when asked: %#v", got)
	}
	if got := minimaxThinkingField(switchable, "on"); got != nil {
		t.Fatalf("switchable model must not send a thinking field by default: %#v", got)
	}
	forced := Model{ID: "MiniMax-M2.7", Efforts: nil}
	if got := minimaxThinkingField(forced, "none"); got != nil {
		t.Fatalf("forced model must not send a thinking field: %#v", got)
	}
}

// ── 请求体 ────────────────────────────────────────────────────────

// ⚠️ OpenAI chat 形状 → Anthropic 形状的翻译。
//
//	三个要点：system 提成独立字段、工具调用变 tool_use 块、
//	工具结果并进**用户**消息。
func TestMinimaxAnthropicMessages(t *testing.T) {
	history := []any{
		map[string]any{"role": "system", "content": "你是一个助手"},
		map[string]any{"role": "user", "content": "查一下天气"},
		map[string]any{"role": "assistant", "content": "好的", "tool_calls": []any{
			map[string]any{"id": "call_1", "type": "function", "function": map[string]any{
				"name": "weather", "arguments": `{"city":"上海"}`}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "晴 25℃"},
		map[string]any{"role": "user", "content": "谢谢"},
	}
	system, messages, err := minimaxAnthropicMessages(history, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if system != "你是一个助手" {
		t.Fatalf("system not extracted: %q", system)
	}
	if len(messages) != 3 {
		t.Fatalf("want 3 messages, got %d: %#v", len(messages), messages)
	}
	if messages[0]["role"] != "user" {
		t.Fatalf("first message must be user: %#v", messages[0])
	}
	assistant := messages[1]
	if assistant["role"] != "assistant" {
		t.Fatalf("expected the assistant turn: %#v", assistant)
	}
	blocks, _ := assistant["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("assistant must carry text + tool_use: %#v", blocks)
	}
	use, _ := blocks[1].(map[string]any)
	if use["type"] != "tool_use" || use["id"] != "call_1" || use["name"] != "weather" {
		t.Fatalf("tool_use block wrong: %#v", use)
	}
	input, _ := use["input"].(map[string]any)
	if input["city"] != "上海" {
		t.Fatalf("tool input not parsed: %#v", input)
	}
	// 工具结果必须是**用户**消息里的 tool_result 块；
	// 它后面那句"谢谢"也是用户消息 —— Anthropic 不接受**连续两条同角色**，
	// 所以两条被并成了一条。
	result := messages[2]
	if result["role"] != "user" {
		t.Fatalf("tool result must live in a user message: %#v", result)
	}
	resultBlocks, _ := result["content"].([]any)
	if len(resultBlocks) != 2 {
		t.Fatalf("want the tool_result plus the follow-up text: %#v", resultBlocks)
	}
	block, _ := resultBlocks[0].(map[string]any)
	if block["type"] != "tool_result" || block["tool_use_id"] != "call_1" {
		t.Fatalf("tool_result block wrong: %#v", block)
	}
	follow, _ := resultBlocks[1].(map[string]any)
	if follow["type"] != "text" || follow["text"] != "谢谢" {
		t.Fatalf("the follow-up text was lost: %#v", follow)
	}
}

// 图片要翻成 Anthropic 的 source 形状。
func TestMinimaxImageBlock(t *testing.T) {
	block, err := minimaxImageBlock("data:image/png;base64,AAAA")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	source, _ := block.(map[string]any)["source"].(map[string]any)
	if source["type"] != "base64" || source["media_type"] != "image/png" || source["data"] != "AAAA" {
		t.Fatalf("base64 image block wrong: %#v", source)
	}
	if _, err := minimaxImageBlock("ftp://example.com/a.png"); err == nil {
		t.Fatal("unsupported image URLs must be refused")
	}
}

// 工具定义要翻成 input_schema。
func TestMinimaxAnthropicTools(t *testing.T) {
	tools, err := minimaxAnthropicTools([]any{map[string]any{
		"type": "function",
		"function": map[string]any{
			"name": "weather", "description": "查天气",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tools) != 1 {
		t.Fatalf("want 1 tool, got %d", len(tools))
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "weather" {
		t.Fatalf("tool name lost: %#v", tool)
	}
	if tool["input_schema"] == nil {
		t.Fatalf("Anthropic tools must use input_schema: %#v", tool)
	}
	if tool["description"] != "查天气" {
		t.Fatalf("tool description lost: %#v", tool)
	}
}

// Prepare 造出来的请求：URL、头、帧形名、请求体形状。
func TestMinimaxPrepare(t *testing.T) {
	adapter, server := minimaxTestAdapter(t, func(r *http.Request) (int, string) { return 200, `{}` })
	prepared, err := adapter.Prepare(context.Background(), minimaxTestCredential(), Inference{
		Model:     Model{ID: "MiniMax-M3", ContextWindow: 1000000, MaxOutput: 128000, Efforts: []string{"on", "none"}},
		Messages:  []map[string]any{{"role": "user", "content": "你好"}},
		MaxTokens: 4096,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prepared.Wire != WireMinimax {
		t.Fatalf("wire = %q", prepared.Wire)
	}
	if !strings.HasSuffix(prepared.URL, minimaxInferPath) || !strings.HasPrefix(prepared.URL, server.URL) {
		t.Fatalf("unexpected url: %s", prepared.URL)
	}
	if prepared.Headers["Authorization"] != "Bearer mock-access" {
		t.Fatalf("missing bearer token: %#v", prepared.Headers)
	}
	if prepared.Headers["Accept"] != "text/event-stream" {
		t.Fatalf("streaming accept header missing: %#v", prepared.Headers)
	}
	// ⚠️ 不加未经验证的 anthropic-version 头。
	if _, ok := prepared.Headers["anthropic-version"]; ok {
		t.Fatal("anthropic-version must not be sent (unverified header)")
	}
	var body map[string]any
	if err := json.Unmarshal(prepared.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["stream"] != true {
		t.Fatalf("stream flag missing: %#v", body)
	}
	if body["model"] != "MiniMax-M3" {
		t.Fatalf("model missing: %#v", body)
	}
	if body["max_tokens"] != float64(4096) {
		t.Fatalf("max_tokens wrong: %#v", body["max_tokens"])
	}
}

// 输出预算要被模型自己的上限夹住。
func TestMinimaxPrepareClampsMaxTokens(t *testing.T) {
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) { return 200, `{}` })
	prepared, err := adapter.Prepare(context.Background(), minimaxTestCredential(), Inference{
		Model:     Model{ID: "MiniMax-M2.7", MaxOutput: 1000},
		Messages:  []map[string]any{{"role": "user", "content": "hi"}},
		MaxTokens: 999999,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var body map[string]any
	_ = json.Unmarshal(prepared.Body, &body)
	if body["max_tokens"] != float64(1000) {
		t.Fatalf("max_tokens not clamped: %#v", body["max_tokens"])
	}
}

// ── 额度与签到 ────────────────────────────────────────────────────

// ⚠️ **余额 = Σ remaining_amount** ——
//
//	`total_count` 是记录**条数**，不是余额。
//	余额为 0 时 details 整个缺失、total_count 恰好也是 0，
//	两者数值上偶然重合 —— 写成"total_count 就是余额"不会被测出来。
func TestMinimaxCreditBalance(t *testing.T) {
	balance, ok := minimaxCreditBalance(map[string]any{
		"data": map[string]any{
			"details": []any{
				map[string]any{"remaining_amount": "800.00", "consumed_amount": "0.00", "granted_amount": "800.00", "expire_at_ms": float64(1793203200000)},
				map[string]any{"remaining_amount": "50.50", "consumed_amount": "9.50", "granted_amount": "60.00", "expire_at_ms": float64(1793000000000)},
			},
			"total_count": float64(2),
		},
	})
	if !ok {
		t.Fatal("balance not parsed")
	}
	if balance.Remaining == nil || *balance.Remaining != 850.5 {
		t.Fatalf("remaining = %#v, want 850.5", balance.Remaining)
	}
	if balance.Total == nil || *balance.Total != 860 {
		t.Fatalf("total = %#v, want 860", balance.Total)
	}
	if balance.Used == nil || *balance.Used != 9.5 {
		t.Fatalf("used = %#v, want 9.5", balance.Used)
	}
	if balance.ExpiresAt != 1793000000000 {
		t.Fatalf("expiry should be the earliest one: %d", balance.ExpiresAt)
	}
}

// ⚠️ **`details` 在 `data` 包装层里** ——
//
//	签到面板、领取结果都是先剥 `data` 再取字段，余额这里漏了，
//	于是取不到任何明细 —— 余额恒为"未知"，今日消耗跟着恒为 0。
//
//	顶层形状也要继续认（老数据/别的网关），两处都不能崩。
func TestMinimaxCreditBalanceReadsDataEnvelope(t *testing.T) {
	nested, ok := minimaxCreditBalance(map[string]any{
		"base_resp": map[string]any{"status_code": float64(0)},
		"data": map[string]any{
			"details":     []any{map[string]any{"remaining_amount": "120.25", "granted_amount": "200.00", "consumed_amount": "79.75"}},
			"total_count": float64(1),
		},
	})
	if !ok {
		t.Fatal("the data envelope must be unwrapped")
	}
	if nested.Remaining == nil || *nested.Remaining != 120.25 {
		t.Fatalf("remaining = %#v, want 120.25", nested.Remaining)
	}
	flat, ok := minimaxCreditBalance(map[string]any{
		"details":     []any{map[string]any{"remaining_amount": "120.25"}},
		"total_count": float64(1),
	})
	if !ok {
		t.Fatal("the flat shape must keep working")
	}
	if flat.Remaining == nil || *flat.Remaining != 120.25 {
		t.Fatalf("flat remaining = %#v, want 120.25", flat.Remaining)
	}
}

// ⚠️ **金额字段是带千分位逗号的字符串** ——
//
//	`strconv.ParseFloat` 吃不下逗号，会静默失败，
//	于是这个包的剩余被当成"没有数据"，余额越算越少。
//
// ⚠️ **负数的处理按字段分家** ——
//
//	"剩余"是负数（欠费 / 过期包冲抵）时按 0 算，不拉低总额；
//	但"已用"是负数（退费）是**合法值**，要照原样计入 ——
//	一处笼统地把负数丢掉，累计已用会凭空消失。
func TestMinimaxAmountHandlesThousandsAndNegatives(t *testing.T) {
	if v := minimaxAmount("1,234.50"); v == nil || *v != 1234.5 {
		t.Fatalf("thousands separator = %#v, want 1234.5", v)
	}
	if v := minimaxAmount("-12.30"); v == nil || *v != -12.3 {
		t.Fatalf("a negative consumed amount is a legal value: %#v", v)
	}
	if v := minimaxRemainingAmount("-12.30"); v != nil {
		t.Fatalf("a negative remaining must not be counted: %#v", *v)
	}
	if v := minimaxRemainingAmount("20.00"); v == nil || *v != 20 {
		t.Fatalf("remaining = %#v, want 20", v)
	}
	if v := minimaxAmount(""); v != nil {
		t.Fatalf("an empty amount is not a number: %#v", *v)
	}
	balance, ok := minimaxCreditBalance(map[string]any{
		"data": map[string]any{
			"details": []any{
				map[string]any{"remaining_amount": "1,000.00", "granted_amount": "1,000.00"},
				map[string]any{"remaining_amount": "-20.00", "granted_amount": "50.00"},
			},
			"total_count": float64(2),
		},
	})
	if !ok {
		t.Fatal("balance not parsed")
	}
	if balance.Remaining == nil || *balance.Remaining != 1000 {
		t.Fatalf("remaining = %#v, want 1000", balance.Remaining)
	}
}

// ⚠️ **积分明细要逐页取完** ——
//
//	上游的 `total_count` 是明细总条数。只取第一页的话，
//	积分包一多（每天签到 7 天 + 各种赠送，很容易过 20 个）后面的包就漏了 ——
//	余额偏小，今日消耗跟着偏大。
func TestMinimaxCreditPagingFetchesEveryPage(t *testing.T) {
	var pages []string
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if !strings.Contains(r.URL.Path, minimaxCreditPath) {
			return 200, `{"base_resp":{"status_code":0},"data":{"days":[]}}`
		}
		page := r.URL.Query().Get("page_number")
		pages = append(pages, page)
		switch page {
		case "1":
			return 200, `{"base_resp":{"status_code":0},"data":{"details":[` +
				`{"remaining_amount":"100.00"},{"remaining_amount":"200.00"}],` +
				`"total_count":4}}`
		case "2":
			return 200, `{"base_resp":{"status_code":0},"data":{"details":[` +
				`{"remaining_amount":"300.00"},{"remaining_amount":"400.00"}],` +
				`"total_count":4}}`
		}
		return 200, `{"base_resp":{"status_code":0},"data":{"details":[],"total_count":4}}`
	})
	balance, err := adapter.creditBalance(context.Background(), minimaxTestCredential())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if balance.Remaining == nil || *balance.Remaining != 1000 {
		t.Fatalf("remaining = %#v, want 1000（两页都要算进去）", balance.Remaining)
	}
	if len(pages) != 2 || pages[0] != "1" || pages[1] != "2" {
		t.Fatalf("该翻两页，实际翻了 %v", pages)
	}
}

// ⚠️ **上游的页数畸形时不能无限翻** ——
//
//	一直说"还有下一页"而每页都返回满，不设上限就是卡死在这里：
//	首页一直转圈，每一次翻页还都是一次上游请求。
//	超限时用已取到的部分继续 —— 少算比卡死好。
func TestMinimaxCreditPagingStopsAtLimit(t *testing.T) {
	calls := 0
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if !strings.Contains(r.URL.Path, minimaxCreditPath) {
			return 200, `{"base_resp":{"status_code":0},"data":{"days":[]}}`
		}
		calls++
		// 每页都返回满页，且每页内容都不一样 —— 上游像是永远还有下一页。
		items := make([]string, 0, minimaxCreditPageSize)
		for i := 0; i < minimaxCreditPageSize; i++ {
			items = append(items, `{"remaining_amount":"10.00","expire_at_ms":`+strconv.Itoa(calls*1000+i)+`}`)
		}
		return 200, `{"base_resp":{"status_code":0},"data":{"details":[` +
			strings.Join(items, ",") + `],"total_count":999999}}`
	})
	balance, err := adapter.creditBalance(context.Background(), minimaxTestCredential())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if balance.Remaining == nil || *balance.Remaining != 10*float64(calls*minimaxCreditPageSize) {
		t.Fatalf("remaining = %#v, want %v", balance.Remaining, 10*float64(calls*minimaxCreditPageSize))
	}
	if calls != minimaxCreditMaxPages {
		t.Fatalf("该在 %d 页停下，实际翻了 %d 页", minimaxCreditMaxPages, calls)
	}
}

// ⚠️ **上游不认 `page_number` 时，同一份明细不能被累加两次** ——
//
//	参数被忽略的话，第二页拿到的还是第一页那份明细。
//	不做检测的话同一批包会被加两遍，余额直接翻倍 —— 比漏算还糟。
func TestMinimaxCreditPagingDoesNotDoubleCount(t *testing.T) {
	calls := 0
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if !strings.Contains(r.URL.Path, minimaxCreditPath) {
			return 200, `{"base_resp":{"status_code":0},"data":{"days":[]}}`
		}
		calls++
		// 每次都返回同一页 —— 上游根本没在翻页。
		return 200, `{"base_resp":{"status_code":0},"data":{"details":[` +
			`{"remaining_amount":"10.00"},{"remaining_amount":"20.00"}],` +
			`"total_count":999999}}`
	})
	balance, err := adapter.creditBalance(context.Background(), minimaxTestCredential())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if balance.Remaining == nil || *balance.Remaining != 30 {
		t.Fatalf("remaining = %#v, want 30（同一页不能被加两遍）", balance.Remaining)
	}
	if calls != 2 {
		t.Fatalf("认出重复页就该停，实际请求了 %d 次", calls)
	}
}

// 余额为 0 是**真的 0**，不是查询失败。
func TestMinimaxCreditBalanceZeroIsNotAFailure(t *testing.T) {
	balance, ok := minimaxCreditBalance(map[string]any{"data": map[string]any{"total_count": float64(0)}})
	if !ok {
		t.Fatal("a zero balance must parse")
	}
	if balance.Remaining == nil || *balance.Remaining != 0 {
		t.Fatalf("remaining = %#v, want 0", balance.Remaining)
	}
}

// ⚠️ 「今日已领」的判据是 `is_today && status == 3` ——
//
//	不能用"没有可领项"反推（那会把"今天还没到点"说成"已经领过了"）。
func TestMinimaxSigninCampaign(t *testing.T) {
	days := []any{}
	for i := 1; i <= 7; i++ {
		days = append(days, map[string]any{
			"day_no": float64(i), "points": float64(800), "bonus_points": float64(400),
			"status": float64(minimaxStatusUpcoming), "is_today": false,
		})
	}
	days[2].(map[string]any)["is_today"] = true
	days[2].(map[string]any)["status"] = float64(minimaxStatusClaimable)
	campaign, ok := minimaxSigninCampaign(map[string]any{"data": map[string]any{"days": days}})
	if !ok {
		t.Fatal("panel not parsed")
	}
	if !campaign.Claimable || campaign.Claimed {
		t.Fatalf("today should be claimable: %#v", campaign)
	}
	if campaign.Amount == nil || *campaign.Amount != 800 {
		t.Fatalf("amount = %#v, want 800 (points only, bonus excluded)", campaign.Amount)
	}
	days[2].(map[string]any)["status"] = float64(minimaxStatusClaimed)
	campaign, _ = minimaxSigninCampaign(map[string]any{"data": map[string]any{"days": days}})
	if !campaign.Claimed || campaign.Claimable {
		t.Fatalf("today should be claimed: %#v", campaign)
	}
}

// ⚠️ 业务码在 `base_resp.status_code`，而且失败也是 HTTP 200。
func TestMinimaxBaseError(t *testing.T) {
	if err := minimaxBaseError(map[string]any{"base_resp": map[string]any{"status_code": float64(0)}}); err != nil {
		t.Fatalf("status_code 0 must be success: %v", err)
	}
	err := minimaxBaseError(map[string]any{"base_resp": map[string]any{"status_code": float64(1001), "status_msg": "invalid timezone_id"}})
	if err == nil {
		t.Fatal("a non-zero business code must be an error")
	}
	if !strings.Contains(err.Error(), "invalid timezone_id") {
		t.Fatalf("business message lost: %v", err)
	}
}

// ⚠️ 凭据失效要给**中文**并说清下一步 ——
//
//	上游给的是一句 "invalid access token"，直接透给用户等于让用户自己猜。
func TestMinimaxUnauthorizedIsActionable(t *testing.T) {
	err := minimaxHTTPError(401, map[string]any{"error": "invalid access token"})
	if err == nil {
		t.Fatal("401 must be an error")
	}
	var api *APIError
	if !errors.As(err, &api) || api.Status != 401 {
		t.Fatalf("status lost: %v", err)
	}
	if !strings.Contains(api.Message, "重新登录") {
		t.Fatalf("the user must be told what to do: %q", api.Message)
	}
}

// 领取的幂等判据是 claim_result，**不是** HTTP 状态码。
func TestMinimaxClaimIdempotency(t *testing.T) {
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if !strings.Contains(r.URL.RawQuery, "timezone_id=Asia%2FShanghai") {
			t.Errorf("timezone_id missing: %s", r.URL.RawQuery)
		}
		return 200, `{"base_resp":{"status_code":0},"data":{"claim_result":2}}`
	})
	result, err := adapter.Claim(context.Background(), minimaxTestCredential(), "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.AlreadyClaimed || result.Claimed {
		t.Fatalf("claim_result 2 must mean already claimed: %#v", result)
	}
}

// ── 续期 ──────────────────────────────────────────────────────────

// refresh_token 失效 ⇒ 明确告诉用户要重新登录。
func TestMinimaxRefreshReportsExpiredGrant(t *testing.T) {
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		return 400, `{"error":"invalid_grant"}`
	})
	_, err := adapter.Refresh(context.Background(), minimaxTestCredential())
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "重新登录") {
		t.Fatalf("the user must be told to log in again: %v", err)
	}
}

// 续期成功 ⇒ 拿到新凭据。
func TestMinimaxRefreshSucceeds(t *testing.T) {
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		return 200, `{"access_token":"new-access","refresh_token":"new-refresh","token_type":"Bearer","expires_in":1800,"scope":"agent.default"}`
	})
	credential, err := adapter.Refresh(context.Background(), minimaxTestCredential())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if credential.Text("accessToken") != "new-access" || credential.Text("refreshToken") != "new-refresh" {
		t.Fatalf("unexpected credential: %#v", credential)
	}
}

// 续期请求体要对。
func TestMinimaxRefreshRequestShape(t *testing.T) {
	var seen url.Values
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		seen = r.Form
		return 200, `{"access_token":"a","token_type":"Bearer","expires_in":1800,"scope":"agent.default"}`
	})
	if _, err := adapter.Refresh(context.Background(), minimaxTestCredential()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seen.Get("grant_type") != "refresh_token" || seen.Get("refresh_token") != "mock-refresh" {
		t.Fatalf("refresh body wrong: %v", seen)
	}
	if seen.Get("client_id") != minimaxClientID {
		t.Fatalf("client_id = %q", seen.Get("client_id"))
	}
}

// ── 网关签名 ──────────────────────────────────────────────────────

// `/minimax-cloud/*` 网关要 `x-timestamp` + `x-signature`，只带 Bearer 会拿到
// HTTP 400 {"error":"invalid signature"}，签到 / 积分整条失效（2026-12 实测）。
//
//	这两个测试各守一头：签到请求必须带签名；mavis 路径**必须不带**
//	（加未经验证的头是猜测，可能被上游按"非官方客户端"处理）。
func TestMinimaxCloudRequestsAreSigned(t *testing.T) {
	var signedStatus, signedClaim bool
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		ts := r.Header.Get("x-timestamp")
		sig := r.Header.Get("x-signature")
		switch r.URL.Path {
		case minimaxSigninStatusPath:
			if ts == "" || sig == "" {
				t.Errorf("signin status missing signature headers: ts=%q sig=%q", ts, sig)
			}
			want := minimaxSignHex(ts, "")
			if sig != want {
				t.Errorf("status signature = %q, want md5(ts+salt) = %q", sig, want)
			}
			signedStatus = true
			return 200, `{"base_resp":{"status_code":0},"data":{"days":[` +
				`{"day_no":1,"status":3,"points":20,"is_today":false},` +
				`{"day_no":2,"status":2,"points":20,"is_today":true}]}}`
		case minimaxSigninClaimPath:
			if ts == "" || sig == "" {
				t.Errorf("signin claim missing signature headers: ts=%q sig=%q", ts, sig)
			}
			want := minimaxSignHex(ts, "{}")
			if sig != want {
				t.Errorf("claim signature = %q, want md5(ts+salt+body) = %q", sig, want)
			}
			signedClaim = true
			return 200, `{"base_resp":{"status_code":0},"data":{"claim_result":1,"points":20}}`
		case minimaxCreditPath:
			if ts == "" || sig == "" {
				t.Errorf("credit details missing signature headers: ts=%q sig=%q", ts, sig)
			}
			signedStatus = true
			return 200, `{"base_resp":{"status_code":0},"data":{"details":[],"total_count":0}}`
		}
		return 200, `{}`
	})
	credits, err := adapter.Credits(context.Background(), minimaxTestCredential())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(credits.Campaigns) != 1 || !credits.Campaigns[0].Claimable {
		t.Fatalf("campaign parse broken by signature change: %#v", credits.Campaigns)
	}
	if _, err := adapter.Claim(context.Background(), minimaxTestCredential(), ""); err != nil {
		t.Fatalf("claim failed: %v", err)
	}
	if !signedStatus || !signedClaim {
		t.Fatalf("expected signed status+claim+credit requests, got status=%v claim=%v", signedStatus, signedClaim)
	}
}

// /mavis/*（模型目录、推理）不走签名网关，头里**不许**出现签名 ——
// 多一个未经验证的头可能被上游按"非官方客户端"处理。
func TestMinimaxMavisRequestsStayUnsigned(t *testing.T) {
	adapter, _ := minimaxTestAdapter(t, func(r *http.Request) (int, string) {
		if strings.HasPrefix(r.URL.Path, "/minimax-cloud/") {
			return 200, `{}`
		}
		if r.Header.Get("x-signature") != "" || r.Header.Get("x-timestamp") != "" {
			t.Errorf("mavis path %s must not carry signature headers", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer mock-access" {
			t.Errorf("mavis path %s lost the bearer token", r.URL.Path)
		}
		return 200, `{"providers":[{"providerId":"minimax","config":{"models":{"MiniMax-M3":{"name":"M3","limit":{"context":1000000,"output":128000},"thinking_config":{"mode":"switchable"}},"MiniMax-M3.1-Flash-Preview":{"name":"M3.1-Flash-Preview","limit":{"context":512000,"output":128000},"modalities":{"input":["text","image"]},"thinking_config":{"mode":"forced_on"}},"model_order":["MiniMax-M3","MiniMax-M3.1-Flash-Preview"]}}}]}`
	})
	if _, err := adapter.Models(context.Background(), minimaxTestCredential()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// 独立向量锁算法：md5(秒 + 盐 + 请求体)。
//
//	期望值由本测试外部工具按 hashlib.md5 独立算出，不与实现共用代码。
func TestMinimaxSignHexVector(t *testing.T) {
	if got := minimaxSignHex("1700000000", "{}"); got != "b0c74b46e28053fb22e53239b1061505" {
		t.Fatalf("signed body vector = %s", got)
	}
	if got := minimaxSignHex("1700000000", ""); got != "05064c6d0266350eeac121b673536c14" {
		t.Fatalf("empty body vector = %s", got)
	}
}
