package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aBon579/free-model-house/internal/lane"
	"github.com/aBon579/free-model-house/internal/store"
)

// TestStatusAvailableModelsCountsOwnQuotaLanes 验证首页「可用模型」的口径：
// Credit 账号池与自定义 Key 池**默认可用**（它们不参与自动探测，
// "没探过"不等于"不行"），但手动探出明确结论时以结论为准。
func TestStatusAvailableModelsCountsOwnQuotaLanes(t *testing.T) {
	db, err := store.OpenMemory()
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	catalog := lane.NewCatalog()
	catalog.Replace([]lane.ModelInfo{
		{ID: "zen/a", Lane: "zen", Enabled: true},
		{ID: "zen/b", Lane: "zen", Enabled: true},
		{ID: "credit/qoder/m1", Lane: lane.CreditLaneID, Enabled: true},
		{ID: "credit/trae/m2", Lane: lane.CreditLaneID, Enabled: true},
		{ID: "custom/ck-1/m1", Lane: lane.CustomLaneID, Enabled: true},
	})
	// 免密车道：a 实测可用、b 没探过 → 只有 a 计入。
	catalog.SetProbe(lane.ProbeResult{Model: "zen/a", State: lane.StateAvailable})
	// credit/qoder/m1 没探过 → 默认可用；credit/trae/m2 手动探出不可用 → 不计入。
	catalog.SetProbe(lane.ProbeResult{Model: "credit/trae/m2", State: lane.StateUnavailable})

	a := &Admin{db: db, keys: NewKeys(db), lanes: lane.NewRegistry(), catalog: catalog}
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	a.handleStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态接口没通: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		ModelCount      int `json:"modelCount"`
		AvailableModels int `json:"availableModels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if out.ModelCount != 5 {
		t.Fatalf("模型池该是 5，实际 %d", out.ModelCount)
	}
	// zen/a + credit/qoder/m1 + custom/ck-1/m1
	if out.AvailableModels != 3 {
		t.Fatalf("可用模型该是 3（免密实测可用 1 + Credit/自定义默认 2，且手动探出不可用的那条要排除），实际 %d", out.AvailableModels)
	}
}

// TestStatusCountsOnlyEnabledLanes 验证**关闭的车道不计入**模型池与可用模型。
//
// 关闭的车道不参与路由 —— 它的模型留着计数会让人以为还能调到。
func TestStatusCountsOnlyEnabledLanes(t *testing.T) {
	db, err := store.OpenMemory()
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	catalog := lane.NewCatalog()
	catalog.Replace([]lane.ModelInfo{
		{ID: "zen/a", Lane: "zen", Enabled: true},
		{ID: "zen/b", Lane: "zen", Enabled: true},
		{ID: "kilo/c", Lane: "kilo", Enabled: true},
	})
	catalog.SetProbe(lane.ProbeResult{Model: "zen/a", State: lane.StateAvailable})
	catalog.SetProbe(lane.ProbeResult{Model: "zen/b", State: lane.StateAvailable})
	catalog.SetProbe(lane.ProbeResult{Model: "kilo/c", State: lane.StateAvailable})

	// 关掉 kilo 车道。
	switches := lane.NewLaneSwitches()
	switches.SetKnown("zen")
	switches.SetKnown("kilo")
	if !switches.SetEnabled("kilo", false) {
		t.Fatal("关掉 kilo 车道该成功")
	}

	a := &Admin{
		db: db, keys: NewKeys(db), lanes: lane.NewRegistry(),
		catalog: catalog, switches: switches,
	}
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	a.handleStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态接口没通: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		ModelCount      int `json:"modelCount"`
		AvailableModels int `json:"availableModels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	// kilo/c 已关闭 → 不计入。
	if out.ModelCount != 2 {
		t.Fatalf("模型池该是 2（kilo 已关闭），实际 %d", out.ModelCount)
	}
	if out.AvailableModels != 2 {
		t.Fatalf("可用模型该是 2（kilo 已关闭），实际 %d", out.AvailableModels)
	}
}
