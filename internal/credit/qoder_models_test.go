package credit

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

const qoderCatalogFixture = `{
  "assistant": [
    {"key":"qfmodel","display_name":"Qwen3.8-Flash","format":"qwen","enable":true,"is_vl":true,"is_reasoning":true,"max_input_tokens":262144,"max_output_tokens":65536,"price_factor":"0.1","thinking_config":{"enabled":{"supports_disabled":true,"levels":["low","medium","high"]}}},
    {"key":"hungerg","display_name":"HungerG","format":"agent","enable":1,"is_reasoning":true,"max_input_tokens":1000000,"priceFactor":0.2},
    {"key":"unknown-price","display_name":"未知倍率","format":"agent","is_free":false},
    {"key":"disabled","display_name":"已下线","format":"agent","enable":false,"price_factor":0},
    {"display_name":"没有 key","format":"agent"}
  ],
  "byok_enterprise": [
    {"key":"qfmodel","display_name":"重复模型","format":"qwen","price_factor":9},
    {"key":"byok-model","display_name":"BYOK 模型","format":"agent","price_factor":0.3}
  ]
}`

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestParseQoderModelCatalog(t *testing.T) {
	models, err := parseQoderModelCatalog([]byte(qoderCatalogFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 4 {
		t.Fatalf("应解析出 4 个模型，实际 %d：%+v", len(models), models)
	}
	byID := map[string]Model{}
	for _, model := range models {
		byID[model.ID] = model
	}
	flash := byID["qfmodel"]
	if flash.Multiplier == nil || *flash.Multiplier != 0.1 {
		t.Fatalf("Qwen3.8-Flash 应取上游当前倍率 0.1，实际 %v", flash.Multiplier)
	}
	if flash.ContextWindow != 262144 || flash.MaxOutput != 65536 || !flash.Vision || !flash.Reasoning {
		t.Fatalf("模型能力字段解析不对：%+v", flash)
	}
	if strings.Join(flash.Efforts, ",") != "low,medium,high,none" {
		t.Fatalf("思考档位解析不对：%v", flash.Efforts)
	}
	if hungerg := byID["hungerg"]; hungerg.Name != "HungerG" || hungerg.Multiplier == nil || *hungerg.Multiplier != 0.2 {
		t.Fatalf("上游新增模型没有解析出来：%+v", hungerg)
	}
	if unknown := byID["unknown-price"]; unknown.Multiplier != nil {
		t.Fatalf("未知倍率不能猜，实际 %v", unknown.Multiplier)
	}
	if _, ok := byID["disabled"]; ok {
		t.Fatal("上游停用模型不该进入目录")
	}
	if _, ok := byID["byok-model"]; !ok {
		t.Fatal("不重复的 BYOK 模型应合并进目录")
	}
}

func TestParseQoderModelCatalogRejectsInvalid(t *testing.T) {
	for _, body := range []string{"", "not JSON", `{}`, `{"assistant":{}}`, `{"assistant":[]}`, `{"assistant":[{"key":"x"}]}`} {
		if models, err := parseQoderModelCatalog([]byte(body)); err == nil || len(models) != 0 {
			t.Fatalf("无效目录 %q 应拒绝，实际 models=%v err=%v", body, models, err)
		}
	}
}

func TestQoderModelsUsesSignedCatalog(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.RequestURI() != "/algo"+qoderModelListPath || req.URL.Query().Get("Encode") != "1" {
			t.Fatalf("模型目录请求形态不对：%s %s", req.Method, req.URL.String())
		}
		if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer COSY.") {
			t.Fatal("模型目录请求缺少 WASM 生成的认证头")
		}
		if req.Header.Get("Cosy-Version") != "1.1.49" || req.Header.Get("Cosy-ClientType") != "5" || req.Header.Get("Cosy-MachineOS") == "" {
			t.Fatalf("模型目录请求缺少客户端头：%v", req.Header)
		}
		if req.Body != nil {
			t.Fatal("GET 模型目录不该有请求体")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(qoderCatalogFixture)), Request: req}, nil
	})}
	adapter := NewQoder(client, false).(*qoderAdapter)
	adapter.host = "fixture.example"
	credential := Credential{"accessToken": "fixture-token", "uid": "fixture-user", "machineId": "fixture-machine"}
	models, err := adapter.Models(context.Background(), credential)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("模型目录请求次数 = %d，期望 1", calls)
	}
	foundFlash, foundHungerG := false, false
	for _, model := range models {
		if model.ID == "qfmodel" {
			foundFlash = true
			if model.Multiplier == nil || *model.Multiplier != 0.1 {
				t.Fatalf("线上目录的倍率没有取代静态表：%v", model.Multiplier)
			}
		}
		if model.ID == "hungerg" {
			foundHungerG = true
		}
	}
	if !foundFlash || !foundHungerG {
		t.Fatalf("目录缺少 Qwen3.8-Flash 或 HungerG：%+v", models)
	}
}

func TestQoderModelsFailureFallsBackWithoutClaimingFlashFree(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("offline")), Request: req}, nil
	})}
	adapter := NewQoder(client, false).(*qoderAdapter)
	adapter.host = "fixture.example"
	credential := Credential{"accessToken": "fixture-token", "uid": "fixture-user", "machineId": "fixture-machine"}
	models, err := adapter.Models(context.Background(), credential)
	if err == nil {
		t.Fatal("上游失败要返回错误，由调用方保留旧清单")
	}
	for _, model := range models {
		if model.ID == "qfmodel" && (model.Multiplier == nil || *model.Multiplier != 0.1) {
			t.Fatalf("兜底目录不能继续把 Flash 标成免费：%v", model.Multiplier)
		}
	}
}

func TestQoderModelsWithoutCredentialStaysLocal(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return nil, context.Canceled
	})}
	adapter := NewQoder(client, false).(*qoderAdapter)
	models, err := adapter.Models(context.Background(), nil)
	if err != nil || calls != 0 {
		t.Fatalf("无凭据的目录查询必须纯本地，实际 calls=%d err=%v", calls, err)
	}
	for _, model := range models {
		if model.ID == "qfmodel" && model.Multiplier != nil && *model.Multiplier == 0 {
			t.Fatal("兜底目录不能把 Qwen3.8-Flash 标成免费")
		}
	}
}

func TestRefreshModelCatalogsUpdatesExistingAccount(t *testing.T) {
	db, vault := newTestStore(t)
	sealState(t, db, vault, `{"accounts":[{"id":"q1","provider":"qoder","name":"现有账号","enabled":true,`+
		`"models":[{"id":"old-model","name":"旧模型","contextWindow":1000,"vision":false,"reasoning":false}],`+
		qoderCredJSON+`}],"lastAutoClaim":{}}`)
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(qoderCatalogFixture)), Request: req}, nil
	})}
	m, err := NewManager(db, vault, client)
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	m.SetChangeHook(func() { changes++ })
	m.refreshModelCatalogs(context.Background())
	accounts := m.Snapshot().Accounts
	if len(accounts) != 1 {
		t.Fatalf("账号数量不对：%d", len(accounts))
	}
	account := accounts[0]
	foundFlash, foundHungerG := false, false
	for _, model := range account.Models {
		if model.ID == "qfmodel" {
			foundFlash = true
			if model.Multiplier == nil || *model.Multiplier != 0.1 {
				t.Fatalf("自动刷新没有更新倍率：%v", model.Multiplier)
			}
		}
		if model.ID == "hungerg" {
			foundHungerG = true
		}
		if model.ID == "old-model" {
			t.Fatal("成功刷新后不该继续保留已从上游消失的模型")
		}
	}
	if !foundFlash || !foundHungerG {
		t.Fatalf("自动刷新后的模型不完整：%+v", account.Models)
	}
	if calls != 1 || changes != 1 {
		t.Fatalf("首次刷新应请求一次并通知车道，实际 calls=%d changes=%d", calls, changes)
	}
	m.refreshModelCatalogs(context.Background())
	if calls != 1 || changes != 1 {
		t.Fatalf("刷新间隔内不该重复请求，实际 calls=%d changes=%d", calls, changes)
	}
}

func TestRefreshModelCatalogsFailureKeepsModelsAndInferenceState(t *testing.T) {
	db, vault := newTestStore(t)
	sealState(t, db, vault, `{"accounts":[{"id":"q1","provider":"qoder","name":"现有账号","enabled":true,`+
		`"models":[{"id":"old-model","name":"旧模型","contextWindow":1000,"vision":false,"reasoning":false,"multiplier":0.9}],`+
		`"error":"原有推理错误","cooldownUntil":4102444800000,`+qoderCredJSON+`}],"lastAutoClaim":{}}`)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("offline")), Request: req}, nil
	})}
	m, err := NewManager(db, vault, client)
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	m.SetChangeHook(func() { changes++ })
	m.refreshModelCatalogs(context.Background())
	account := m.Snapshot().Accounts[0]
	if len(account.Models) != 1 || account.Models[0].ID != "old-model" {
		t.Fatalf("刷新失败不该清掉旧模型：%+v", account.Models)
	}
	if account.Models[0].Multiplier == nil || *account.Models[0].Multiplier != 0.9 {
		t.Fatalf("刷新失败不该改旧倍率：%v", account.Models[0].Multiplier)
	}
	if account.CooldownUntil != 4102444800000 {
		t.Fatalf("目录失败不该改推理冷却：%d", account.CooldownUntil)
	}
	if account.Error != "原有推理错误" {
		t.Fatalf("目录失败不该覆盖无关的账号错误：%q", account.Error)
	}
	if changes != 0 {
		t.Fatal("目录失败没有成功替换模型，不该通知车道")
	}
	stored := rawState(t, db, vault)
	accounts, ok := stored["accounts"].([]any)
	if !ok || len(accounts) == 0 {
		t.Fatal("状态里没有账号")
	}
	first, ok := accounts[0].(map[string]any)
	if !ok {
		t.Fatal("状态里的账号不是对象")
	}
	if _, ok := first["modelsRefreshAt"]; !ok {
		t.Fatal("失败时间没有落盘，下一分钟会重复请求")
	}
}
