package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aBon579/free-model-house/internal/lane"
	"github.com/aBon579/free-model-house/internal/store"
)

// TestCustomKeyCreateUsesProviderSlug 验证新建端点的 id 由名称 slug 生成：
// 模型 id 变成 custom/<slug>/<model>，同名冲突与纯符号名称被拒绝。
func TestCustomKeyCreateUsesProviderSlug(t *testing.T) {
	db, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	vault := newVaultForTest(t)
	registry := lane.NewRegistry()
	registry.Register(lane.NewCustomLane())
	catalog := lane.NewCatalog()
	a := &Admin{db: db, vault: vault, lanes: registry, catalog: catalog}

	create := func(name string) *httptest.ResponseRecorder {
		body := `{"name":"` + name + `","baseURL":"http://127.0.0.1:1/v1","apiKey":"sk-x","models":["agnes-3.0-flash"]}`
		req := httptest.NewRequest(http.MethodPost, "/api/custom-keys/create", strings.NewReader(body))
		rec := httptest.NewRecorder()
		a.handleCustomKeyCreate(rec, req)
		return rec
	}

	// ① 名称「Agnes」→ id 是小写 slug，模型 id custom/agnes/agnes-3.0-flash。
	rec := create("Agnes")
	if rec.Code != http.StatusOK {
		t.Fatalf("创建失败: %d %s", rec.Code, rec.Body.String())
	}
	a.ReloadCustomProviders()
	if _, ok := catalog.Get("custom/agnes/agnes-3.0-flash"); !ok {
		t.Fatalf("模型池应有 custom/agnes/agnes-3.0-flash，实际 %v", modelIDs(catalog))
	}

	// ② 大小写不敏感：「AGNES」清洗后与「Agnes」同一个 slug → 冲突拒绝。
	if rec := create("AGNES"); rec.Code != http.StatusBadRequest {
		t.Fatalf("同名端点应被拒绝，实际 %d %s", rec.Code, rec.Body.String())
	}

	// ③ 纯符号/无字母数字名称 → 无法生成 provider 段，拒绝。
	if rec := create("---***---"); rec.Code != http.StatusBadRequest {
		t.Fatalf("纯符号名称应被拒绝，实际 %d %s", rec.Code, rec.Body.String())
	}

	// ④ 不同名称（含空白折叠）：「agnes pro」→ agnes-pro，可创建。
	rec = create("agnes pro")
	if rec.Code != http.StatusOK {
		t.Fatalf("带空格名称创建失败: %d %s", rec.Code, rec.Body.String())
	}
	a.ReloadCustomProviders()
	if _, ok := catalog.Get("custom/agnes-pro/agnes-3.0-flash"); !ok {
		t.Fatalf("模型池应有 custom/agnes-pro/agnes-3.0-flash，实际 %v", modelIDs(catalog))
	}

	// ⑤ 多词混合大小写：「My AI Hub」→ my-ai-hub。
	rec = create("My AI Hub")
	if rec.Code != http.StatusOK {
		t.Fatalf("混合名称创建失败: %d %s", rec.Code, rec.Body.String())
	}
	metas := a.customKeyMetas()
	if len(metas) != 3 || metas[2].ID != "my-ai-hub" {
		t.Fatalf("slug 生成不对: %+v", metas)
	}
}
