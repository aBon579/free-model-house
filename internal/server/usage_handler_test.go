package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aBon579/free-model-house/internal/lane"
	"github.com/aBon579/free-model-house/internal/store"
)

// TestUsageHandlerShape 验证 /api/usage 把明细切成一段段调用记录，
// 并钉住前端要读的窗口字段（天数 / 条数上限 / 是否截断）。
func TestUsageHandlerShape(t *testing.T) {
	db, err := store.OpenMemory()
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now()
	day := now.Format("2006-01-02")
	put := func(offset time.Duration, laneID, model, keyID string) {
		if err := db.PutUsage(lane.UsageRecord{
			At: now.Add(-offset).UnixMilli(), Day: day, Lane: laneID,
			Model: model, ActualModel: model, KeyID: keyID, KeyLabel: "NAS",
			Requests: 1, Turns: 1, Attempts: 1, InputTokens: 10, OutputTokens: 5,
		}); err != nil {
			t.Fatalf("写用量失败: %v", err)
		}
	}
	put(0, "zen", "zen/m1", "k1")             // 最近一段：m1
	put(20*time.Minute, "zen", "zen/b", "k1") // 换模型 + 隔了 20 分钟 → 另一段
	put(21*time.Minute, "zen", "zen/b", "k1") // 与上一条同段（隔 1 分钟、模型没变）

	a := &Admin{db: db, keys: NewKeys(db), lanes: lane.NewRegistry(), catalog: lane.NewCatalog()}
	req := httptest.NewRequest(http.MethodGet, "/api/usage", nil)
	rec := httptest.NewRecorder()
	a.handleUsage(rec, req)
	var out struct {
		ByModel []struct {
			Model    string `json:"model"`
			Requests int    `json:"requests"`
		} `json:"byModel"`
		Total struct {
			Requests int `json:"requests"`
		} `json:"total"`
		ModelWindowDays int  `json:"modelWindowDays"`
		ModelRowLimit   int  `json:"modelRowLimit"`
		ModelRowCapped  bool `json:"modelRowCapped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析用量失败: %v (%s)", err, rec.Body.String())
	}
	if len(out.ByModel) != 2 {
		t.Fatalf("该是 2 段调用，实际 %d 段（%s）", len(out.ByModel), rec.Body.String())
	}
	if out.ByModel[0].Model != "zen/m1" || out.ByModel[0].Requests != 1 {
		t.Fatalf("最新一条不对: %+v", out.ByModel[0])
	}
	if out.ByModel[1].Model != "zen/b" || out.ByModel[1].Requests != 2 {
		t.Fatalf("早那段该含 2 次调用: %+v", out.ByModel[1])
	}
	// ⚠️ 总量不受切分与条数上限影响。
	if out.Total.Requests != 3 {
		t.Fatalf("总量该还是 3 次请求，实际 %d", out.Total.Requests)
	}
	if out.ModelWindowDays != store.UsageSessionDays || out.ModelRowLimit != store.UsageSessionLimit || out.ModelRowCapped {
		t.Fatalf("窗口字段不对: %+v", out)
	}
}
