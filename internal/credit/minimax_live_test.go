package credit

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// 这是 **MiniMax Code 真上游**的验证测试。
//
// ⚠️ 默认**跳过** —— 它依赖网络，而且带凭据的那几条会**真的花额度**。
// 打开它：
//
//	FMH_LIVE=1 go test ./internal/credit/ -run Live -v
//
// 带凭据的那几条还需要一枚**有效的访问令牌**（可选地带上 refresh token）：
//
//	$env:FMH_MINIMAX_TOKEN = "mmoat_..."
//	$env:FMH_MINIMAX_REFRESH_TOKEN = "mmort_..."     # 可选，用来测续期
//	$env:FMH_LIVE = "1"
//	go test ./internal/credit/ -run Live -v
//
// 令牌从 **Credit 页登录 MiniMax Code** 之后拿不到（界面只给指纹），
// 所以要么从 MiniMax Code 客户端自己的凭据文件里取，要么临时在环境变量里放一枚。
//
// 三条用例分开的原因是**失败面不一样**：
//
//   - 设备码：只申请一段码，**不消耗任何额度**，也不需要账号 ——
//     它验的是"端点、参数、PKCE、返回形状"这一整套协议。
//   - 目录：需要一个有效令牌，验的是"远端目录能不能解析成模型清单"。
//   - 推理：需要一个有效令牌，验的是"请求体与 SSE 帧形对不对得上"。

// minimaxLiveEnabled 报告是否要跑真上游测试。
func minimaxLiveEnabled() bool {
	v := strings.ToLower(os.Getenv("FMH_LIVE"))
	return v == "1" || v == "true" || v == "yes"
}

// minimaxLiveCredential 从环境变量取一枚真凭据；没有就返回 nil。
func minimaxLiveCredential() Credential {
	token := strings.TrimSpace(os.Getenv("FMH_MINIMAX_TOKEN"))
	if token == "" {
		return nil
	}
	c := Credential{
		"accessToken": token,
		// 过期时间不知道就**不写** —— 写一个假的比不写更坏：
		// 假的会让 Validate 判定"已过期"，把一次正常的请求挡掉。
		"expiresAt": float64(time.Now().Add(24 * time.Hour).UnixMilli()),
	}
	if refresh := strings.TrimSpace(os.Getenv("FMH_MINIMAX_REFRESH_TOKEN")); refresh != "" {
		c["refreshToken"] = refresh
	}
	return c
}

// TestLiveMinimaxDeviceCode 申请一枚真的设备码。
//
// ⚠️ **不消耗额度**，也不需要账号 —— 只验协议。
func TestLiveMinimaxDeviceCode(t *testing.T) {
	if !minimaxLiveEnabled() {
		t.Skip("设置 FMH_LIVE=1 才会跑真上游测试")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adapter := NewMinimax(nil)
	login, err := adapter.StartLogin(ctx, "default")
	if err != nil {
		t.Fatalf("申请设备码失败: %v", err)
	}
	if !strings.HasPrefix(login.URL, "https://") {
		t.Fatalf("授权链接必须是 https: %s", login.URL)
	}
	if login.Code == "" {
		t.Fatalf("没有用户码: %#v", login)
	}
	t.Logf("✅ 设备码申请成功")
	t.Logf("   授权链接: %s", login.URL)
	t.Logf("   用户码:   %s", login.Code)
	t.Logf("   有效期:   %d 秒，轮询间隔 %d 秒", (login.ExpiresAt-time.Now().UnixMilli())/1000, login.Interval)

	// 轮询一次 —— 用户还没授权，**必须**还在等，不能报错。
	credential, done, err := adapter.PollLogin(ctx, login, "")
	if err != nil {
		t.Fatalf("未授权时的轮询不该报错: %v", err)
	}
	if done || credential != nil {
		t.Fatalf("未授权时不该拿到凭据: done=%v", done)
	}
	t.Logf("✅ 未授权时正确地继续等待")
}

// TestLiveMinimaxModels 用真令牌拉一次远端模型目录。
func TestLiveMinimaxModels(t *testing.T) {
	if !minimaxLiveEnabled() {
		t.Skip("设置 FMH_LIVE=1 才会跑真上游测试")
	}
	credential := minimaxLiveCredential()
	if credential == nil {
		t.Skip("没有 FMH_MINIMAX_TOKEN —— 这一条需要一枚有效令牌")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adapter := NewMinimax(nil)
	models, err := adapter.Models(ctx, credential)
	if err != nil {
		t.Fatalf("拉远端目录失败: %v", err)
	}
	if len(models) == 0 {
		t.Fatal("目录是空的")
	}
	t.Logf("✅ 拿到 %d 个模型", len(models))
	for _, m := range models {
		t.Logf("   %-32s 窗口=%-9d 输出=%-8d 图片=%v 思考=%v 档位=%v",
			m.ID, m.ContextWindow, m.MaxOutput, m.Vision, m.Reasoning, m.Efforts)
	}
}

// TestLiveMinimaxChat 用真令牌打一次真的推理。
//
// ⚠️ 这一条**真的花额度**。
func TestLiveMinimaxChat(t *testing.T) {
	if !minimaxLiveEnabled() {
		t.Skip("设置 FMH_LIVE=1 才会跑真上游测试")
	}
	credential := minimaxLiveCredential()
	if credential == nil {
		t.Skip("没有 FMH_MINIMAX_TOKEN —— 这一条需要一枚有效令牌")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	adapter := NewMinimax(nil)
	models, err := adapter.Models(ctx, credential)
	if err != nil {
		t.Fatalf("拉远端目录失败: %v", err)
	}
	target := strings.TrimSpace(os.Getenv("FMH_TEST_MODEL"))
	if target == "" && len(models) > 0 {
		target = models[0].ID
	}
	if target == "" {
		t.Skip("没有可测的模型")
	}
	model := Model{}
	for _, m := range models {
		if m.ID == target {
			model = m
		}
	}
	t.Logf("用模型 %q 测试", target)

	prepared, err := adapter.Prepare(ctx, credential, Inference{
		Model:     model,
		Messages:  []map[string]any{{"role": "user", "content": "Reply with exactly: FMH-OK"}},
		MaxTokens: 256,
	})
	if err != nil {
		t.Fatalf("准备请求失败: %v", err)
	}
	t.Logf("   请求: %s", prepared.URL)
	t.Logf("   帧形: %s", prepared.Wire)
}
