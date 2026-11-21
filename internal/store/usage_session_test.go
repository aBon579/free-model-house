package store

import (
	"testing"

	"github.com/aBon579/free-model-house/internal/lane"
)

// 用量页「按模型」= 一条条调用记录。这一组用例钉住一段连续调用的边界：
// 空档断开、换模型断开；同名模型隔着一段别的调用再出现，就是另一段。

// gapMS 是规则里的空档阈值（毫秒），省得每个用例写一遍单位换算。
var gapMS = UsageSessionGap.Milliseconds()

// usageRec 造一条最小可用量。
func usageRec(at int64, laneID, model, actual, keyID, label string) lane.UsageRecord {
	return lane.UsageRecord{
		At: at, Day: "2026-11-01", Lane: laneID, Model: model, ActualModel: actual,
		KeyID: keyID, KeyLabel: label, Requests: 1, Turns: 1, Attempts: 1,
		InputTokens: 100, OutputTokens: 50,
	}
}

// sessionsOf 读一遍调用记录，按"模型@最近调用时间"排成可断言的形状。
func sessionsOf(t *testing.T, d *DB, limit int) ([]ModelUsage, bool) {
	t.Helper()
	out, capped, err := d.ModelUsageSessions("2026-11-01", UsageSessionGap, limit)
	if err != nil {
		t.Fatalf("读调用记录失败: %v", err)
	}
	return out, capped
}

func TestUsageSessionGapStartsNewRecord(t *testing.T) {
	d := openMemoryDB(t)
	// 空档恰好等于阈值仍算同一段（断开要超过它）。
	for _, at := range []int64{0, gapMS} {
		if err := d.PutUsage(usageRec(at, "zen", "zen/m1", "zen/m1", "k1", "主key")); err != nil {
			t.Fatalf("写用量失败: %v", err)
		}
	}
	rows, capped := sessionsOf(t, d, UsageSessionLimit)
	if len(rows) != 1 || rows[0].Requests != 2 {
		t.Fatalf("空档恰好到阈值仍算同一段，实际 %d 条 %+v", len(rows), rows)
	}
	if capped {
		t.Fatal("只有两条记录，不该判成截断")
	}

	d2 := openMemoryDB(t)
	for _, at := range []int64{0, gapMS + 1} {
		if err := d2.PutUsage(usageRec(at, "zen", "zen/m1", "zen/m1", "k1", "主key")); err != nil {
			t.Fatalf("写用量失败: %v", err)
		}
	}
	rows, _ = sessionsOf(t, d2, UsageSessionLimit)
	if len(rows) != 2 {
		t.Fatalf("空档过了阈值该分成两段，实际 %d 条 %+v", len(rows), rows)
	}
}

func TestUsageSessionModelSwitchAndReturn(t *testing.T) {
	d := openMemoryDB(t)
	// 一分钟内 A → B → A：模型换了两次就是三段，最后那段 A 不与第一段合并。
	seq := []struct {
		at    int64
		model string
	}{
		{0, "zen/a"},
		{20_000, "zen/b"},
		{40_000, "zen/a"},
	}
	for _, s := range seq {
		if err := d.PutUsage(usageRec(s.at, "zen", s.model, s.model, "k1", "主key")); err != nil {
			t.Fatalf("写用量失败: %v", err)
		}
	}
	rows, _ := sessionsOf(t, d, UsageSessionLimit)
	if len(rows) != 3 {
		t.Fatalf("A→B→A 该有 3 条记录，实际 %d 条 %+v", len(rows), rows)
	}
	// 倒序：最新那条是切回来的 A，且只包含它自己那一次调用。
	if rows[0].Model != "zen/a" || rows[0].Requests != 1 || rows[0].LastUsedAt != 40_000 {
		t.Fatalf("最新一条不对: %+v", rows[0])
	}
	// 最早那条 A 没把后面那次 A 合并进来。
	oldest := rows[2]
	if oldest.Model != "zen/a" || oldest.Requests != 1 || oldest.LastUsedAt != 0 {
		t.Fatalf("最早一条被合并错了: %+v", oldest)
	}
}

func TestUsageSessionActualModelChangeSplits(t *testing.T) {
	d := openMemoryDB(t)
	// 同一个请求模型，中途实际应答的模型变了（故障转移）→ 两条记录都要看得见。
	if err := d.PutUsage(usageRec(0, "zen", "zen/a", "zen/a", "k1", "主key")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	if err := d.PutUsage(usageRec(1000, "zen", "zen/a", "zen/b", "k1", "主key")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	rows, _ := sessionsOf(t, d, UsageSessionLimit)
	if len(rows) != 2 {
		t.Fatalf("实际应答的模型变了就是另一段，实际 %d 条 %+v", len(rows), rows)
	}
}

func TestUsageSessionSeparatesKeysAndLanes(t *testing.T) {
	d := openMemoryDB(t)
	// 同一分钟内：两把 Key 各打同一模型、另一条车道打同名模型 → 三段。
	if err := d.PutUsage(usageRec(0, "zen", "zen/a", "zen/a", "k1", "NAS")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	if err := d.PutUsage(usageRec(1000, "zen", "zen/a", "zen/a", "k2", "手机")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	if err := d.PutUsage(usageRec(2000, "kilo", "zen/a", "zen/a", "k1", "NAS")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	// 同一把 Key 的第二次调用仍然并成同一段。
	if err := d.PutUsage(usageRec(3000, "zen", "zen/a", "zen/a", "k1", "NAS")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	rows, _ := sessionsOf(t, d, UsageSessionLimit)
	if len(rows) != 3 {
		t.Fatalf("应按 车道+Key 分成 3 条，实际 %d 条 %+v", len(rows), rows)
	}
	byKey := map[string]int{}
	for _, u := range rows {
		byKey[u.Lane+"|"+u.KeyID] = u.Requests
	}
	if byKey["zen|k1"] != 2 || byKey["zen|k2"] != 1 || byKey["kilo|k1"] != 1 {
		t.Fatalf("每条记录的归属不对: %+v", byKey)
	}
}

func TestUsageSessionLimitCapsAndOrders(t *testing.T) {
	d := openMemoryDB(t)
	// 5 段调用，段间空档都过了阈值 → 5 条记录；上限 2 只留最近的两条。
	for i := 0; i < 5; i++ {
		at := int64(i) * (gapMS + 1000)
		if err := d.PutUsage(usageRec(at, "zen", "zen/a", "zen/a", "k1", "主key")); err != nil {
			t.Fatalf("写用量失败: %v", err)
		}
	}
	rows, capped := sessionsOf(t, d, 2)
	if len(rows) != 2 {
		t.Fatalf("该按上限截成 2 条，实际 %d 条 %+v", len(rows), rows)
	}
	if !capped {
		t.Fatal("截断了却没报告 capped")
	}
	if rows[0].LastUsedAt != 4*(gapMS+1000) || rows[1].LastUsedAt != 3*(gapMS+1000) {
		t.Fatalf("截断后该留最近的，实际 %+v", rows)
	}
	rows, capped = sessionsOf(t, d, UsageSessionLimit)
	if len(rows) != 5 || capped {
		t.Fatalf("没撞上限时 capped 不该为真：%d 条 capped=%v", len(rows), capped)
	}
}

func TestUsageSessionTakesLatestNonEmptyLabel(t *testing.T) {
	d := openMemoryDB(t)
	// 同一段里 Key 改了名：这条记录显示最近一次的非空标签。
	if err := d.PutUsage(usageRec(0, "zen", "zen/a", "zen/a", "k1", "旧名")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	if err := d.PutUsage(usageRec(1000, "zen", "zen/a", "zen/a", "k1", "新名")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	if err := d.PutUsage(usageRec(2000, "zen", "zen/a", "zen/a", "k1", "")); err != nil {
		t.Fatalf("写用量失败: %v", err)
	}
	rows, _ := sessionsOf(t, d, UsageSessionLimit)
	if len(rows) != 1 {
		t.Fatalf("同一段调用该合成一条，实际 %d 条 %+v", len(rows), rows)
	}
	if rows[0].KeyLabel != "新名" {
		t.Fatalf("标签该取最近一次非空的那个，实际 %q", rows[0].KeyLabel)
	}
	if rows[0].Requests != 3 || rows[0].InputTokens != 300 || rows[0].OutputTokens != 150 {
		t.Fatalf("段内合计不对: %+v", rows[0])
	}
}
