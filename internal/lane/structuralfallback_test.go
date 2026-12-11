package lane

import (
	"context"
	"strings"
	"testing"
)

// 结构性回落规则（P0）的测试。
//
// ⚠️ 这组测试对应一次真实回归的修复：
//
//	旧实现靠 isAccountQuota 的 6 个字符串匹配上游错误文案来决定
//	"要不要跳过同车道"—— 上游改个措辞（"You've hit the limit for now"），
//	回落就断，6 次尝试全烧在一条车道上。
//	新实现**数次数**：同一条车道 2 个候选失败就整段跳过，与文案无关。

// TestStructuralSkipAfterTwoSameLaneFailures 验证**同车道 2 连败就跳**。
//
// ⚠️ 限流消息**故意**选一个不在旧 isAccountQuota 名单里的 ——
//
//	旧逻辑会把它当成"模型级配额"，把 zen 的 3 个模型逐个烧完；
//	新逻辑在第 2 个候选失败后就跳到 Kilo。
func TestStructuralSkipAfterTwoSameLaneFailures(t *testing.T) {
	router, zen, kilo, or := newPoolRouter(t, true)

	// ⚠️ zen 要有 3 个模型 —— 才能看出"试了 2 个就停"。
	router.catalog.Replace([]ModelInfo{
		{ID: "zen/model-a", Lane: ZenLaneID, Enabled: true, Free: true},
		{ID: "zen/model-b", Lane: ZenLaneID, Enabled: true, Free: true},
		{ID: "zen/model-c", Lane: ZenLaneID, Enabled: true, Free: true},
		{ID: "kilo/model-k", Lane: KiloLaneID, Enabled: true, Free: true},
		{ID: "openrouter/model-c", Lane: OpenRouterLaneID, Enabled: true, Free: true},
	})
	for _, m := range []string{"zen/model-a", "zen/model-b", "zen/model-c"} {
		zen.behavior[m] = &Error{Code: CodeQuota, Message: "You've hit the limit for now", RetryAfterSec: 3}
	}

	res, uerr := router.Complete(context.Background(), poolTurn(), func(Chunk) {}, func() bool { return false })
	if uerr != nil {
		t.Fatalf("该回落到 Kilo 成功: %v", uerr)
	}
	if len(kilo.called()) == 0 {
		t.Fatal("该换到 Kilo")
	}
	if len(or.called()) != 0 {
		t.Fatalf("Kilo 可用时不该碰 OpenRouter: %v", or.called())
	}
	// ⚠️ **核心断言**：zen 只烧了 2 个候选，第 3 个被结构性跳过。
	if n := len(zen.called()); n != 2 {
		t.Fatalf("同车道 2 连败后该跳过其余候选，实际试了 %d 个: %v", n, zen.called())
	}
	// 决策要留痕 —— 解码行必须说清为什么跳。
	if !strings.Contains(res.Resolution, "跳过其余候选") {
		t.Fatalf("解码行该记录车道跳过原因，实际 %q", res.Resolution)
	}
}

// TestContextExceededDirectedRetry 验证**上下文超限的定向回落**。
//
// ⚠️ 旧逻辑把"prompt is too long"归为"请求自身的错"直接报错 ——
//
//	可换一个窗口更大的模型恰恰是唯一有效解。
func TestContextExceededDirectedRetry(t *testing.T) {
	router, zen, kilo, _ := newPoolRouter(t, true)

	router.catalog.Replace([]ModelInfo{
		{ID: "zen/model-a", Lane: ZenLaneID, Enabled: true, Free: true, ContextWindow: 100},
		{ID: "kilo/model-big", Lane: KiloLaneID, Enabled: true, Free: true, ContextWindow: 100000},
		{ID: "openrouter/model-c", Lane: OpenRouterLaneID, Enabled: true, Free: true, ContextWindow: 100},
	})
	zen.behavior["zen/model-a"] = &Error{Code: CodeClient, Message: "prompt is too long", ContextExceeded: true}

	// 120 个汉字 → 估算 90 tokens：装不进 zen(100·但超限被上游拒)，
	// 装得进 kilo/model-big。
	turn := &Turn{
		Model:    "zen/model-a",
		Messages: []Message{{Role: RoleUser, Parts: []Part{TextPart(strings.Repeat("上下文", 40))}}},
	}

	res, uerr := router.Complete(context.Background(), turn, func(Chunk) {}, func() bool { return false })
	if uerr != nil {
		t.Fatalf("该定向回落成功: %v", uerr)
	}
	if res.Lane != KiloLaneID || res.Model != "kilo/model-big" {
		t.Fatalf("该定向回落到大窗口模型，实际 %s/%s", res.Lane, res.Model)
	}
	if len(kilo.called()) != 1 {
		t.Fatalf("定向回落只该试一个候选，实际 %v", kilo.called())
	}
	if !strings.Contains(res.Resolution, "定向回落") {
		t.Fatalf("解码行该记录定向回落，实际 %q", res.Resolution)
	}
}

// TestContextExceededNoBiggerWindow 验证**没有大窗口候选时如实报错**。
//
// ⚠️ 窗口未知的模型**不瞎试** —— ContextWindow=0 不参与定向回落。
func TestContextExceededNoBiggerWindow(t *testing.T) {
	router, zen, kilo, _ := newPoolRouter(t, true)

	router.catalog.Replace([]ModelInfo{
		{ID: "zen/model-a", Lane: ZenLaneID, Enabled: true, Free: true, ContextWindow: 100},
		{ID: "kilo/model-k", Lane: KiloLaneID, Enabled: true, Free: true},
	})
	zen.behavior["zen/model-a"] = &Error{Code: CodeClient, Message: "prompt is too long", ContextExceeded: true}

	turn := &Turn{
		Model:    "zen/model-a",
		Messages: []Message{{Role: RoleUser, Parts: []Part{TextPart(strings.Repeat("上下文", 40))}}},
	}

	res, uerr := router.Complete(context.Background(), turn, func(Chunk) {}, func() bool { return false })
	if uerr == nil {
		t.Fatal("没有窗口足够的候选，该如实报错")
	}
	if !uerr.ContextExceeded {
		t.Fatalf("该保留原始超限错误，实际 %v", uerr.Code)
	}
	if len(kilo.called()) != 0 {
		t.Fatalf("窗口未知的模型不该被定向回落试掉，实际 %v", kilo.called())
	}
	if !strings.Contains(res.Resolution, "没有窗口足够的模型") {
		t.Fatalf("解码行该说明为什么没回落，实际 %q", res.Resolution)
	}
}

// TestCreditProviderNotRetriedInSameRequest 验证 **credit 同渠道的其他模型不进回落链**。
//
// ⚠️ 渠道的额度与风控是**账号级**的 —— qoder/a 被拒，
//
//	qoder/b 大概率拿到同一个拒绝（换账号是 creditlane.Do 那一层的职责）。
//	所以路由器这一层：qoder 失败 1 次就直接落 trae。
func TestCreditProviderNotRetriedInSameRequest(t *testing.T) {
	zen := &fakeLane{id: ZenLaneID, ready: true}
	cr := &fakeLane{id: CreditLaneID, ready: true, text: "ok", emitText: true, behavior: map[string]*Error{}}
	router, catalog := newTestRouter(zen, cr)
	catalog.Replace([]ModelInfo{
		{ID: "credit/qoder/a", Lane: CreditLaneID, Enabled: true},
		{ID: "credit/qoder/b", Lane: CreditLaneID, Enabled: true},
		{ID: "credit/trae/a", Lane: CreditLaneID, Enabled: true},
	})
	router.SetAutoModelSwitch(true)
	cr.behavior["credit/qoder/a"] = &Error{Code: CodeQuota, Message: "账号配额", RetryAfterSec: 3}

	turn := &Turn{
		Model:    "credit/qoder/a",
		Messages: []Message{{Role: RoleUser, Parts: []Part{TextPart("hi")}}},
	}
	res, uerr := router.Complete(context.Background(), turn, func(Chunk) {}, func() bool { return false })
	if uerr != nil {
		t.Fatalf("该落到 trae 成功: %v", uerr)
	}
	if res.Model != "credit/trae/a" {
		t.Fatalf("该落到其他渠道的同名模型，实际 %q", res.Model)
	}
	for _, m := range cr.called() {
		if m == "qoder/b" {
			t.Fatalf("同渠道的其他模型不该被重试: %v", cr.called())
		}
	}
}

// TestPlanSlotSkipReasonInNotes 验证**计划槽位跳过原因进决策备注**。
//
// ⚠️ 旧实现静默跳过 —— 用户只会觉得"计划列表不生效"。
func TestPlanSlotSkipReasonInNotes(t *testing.T) {
	router, _ := creditTestRouter()
	router.SetPlanModels([]string{"credit/trae/a", "gone/model"})
	router.SetPlanModelsEnabled(true)

	notes := []string{}
	router.buildCandidates("", "zen/z", Needs{}, &notes)
	joined := strings.Join(notes, "；")
	if !strings.Contains(joined, "不在模型目录") {
		t.Fatalf("失效槽位的原因该留痕，实际 notes=%v", notes)
	}
	if !strings.Contains(joined, "计划列表生效") {
		t.Fatalf("计划列表生效也该留痕，实际 notes=%v", notes)
	}
}
