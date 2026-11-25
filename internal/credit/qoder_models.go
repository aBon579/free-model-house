package credit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/aBon579/free-model-house/internal/credit/qoderwasm"
)

const (
	qoderModelListPath = "/api/v2/model/list?Encode=1"
	qoderModelListSize = 8 << 20
)

func (q *qoderAdapter) Models(ctx context.Context, c Credential) ([]Model, error) {
	fallback := q.fallbackModels()
	if err := ctx.Err(); err != nil {
		return fallback, err
	}
	if c == nil {
		return fallback, nil
	}
	if err := q.Validate(c); err != nil {
		return fallback, err
	}
	models, err := q.remoteModels(ctx, c)
	if err != nil {
		return fallback, err
	}
	if len(models) == 0 {
		return fallback, errors.New("Qoder 上游模型目录为空")
	}
	return models, nil
}

func (q *qoderAdapter) remoteModels(ctx context.Context, c Credential) ([]Model, error) {
	user, _ := json.Marshal(map[string]any{
		"uid":                c.Text("uid", "user_id", "userId"),
		"securityOauthToken": c.Text("accessToken", "access_token", "security_oauth_token", "token"),
		"organizationId":     c.Text("organizationId", "organization_id"),
		"dataPolicyAgreed":   c["dataPolicyAgreed"] == true,
	})
	req, err := qoderwasm.PrepareRequest(ctx, user, c.Text("machineId", "machine_id"), "1.1.49", q.host, qoderModelListPath, "GET", "", nil)
	if err != nil {
		return nil, errors.New("Qoder 模型目录签名失败：" + err.Error())
	}
	req.Headers["Accept"] = "application/json"
	req.Headers["Cosy-Version"] = "1.1.49"
	req.Headers["Cosy-ClientType"] = "5"
	req.Headers["Cosy-MachineOS"] = qoderMachineOS()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
	if err != nil {
		return nil, errors.New("Qoder 模型目录地址无效")
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := q.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstreamTransport
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{Status: resp.StatusCode, Message: fmt.Sprintf("Qoder 模型目录返回 HTTP %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, qoderModelListSize+1))
	if err != nil {
		return nil, ErrUpstreamBadBody
	}
	if len(body) > qoderModelListSize {
		return nil, ErrUpstreamBadBody
	}
	plain := string(body)
	if decrypted, decryptErr := qoderwasm.DecryptServerResponse(ctx, plain); decryptErr == nil {
		plain = decrypted
	}
	return parseQoderModelCatalog([]byte(plain))
}

func qoderMachineOS() string {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x86_64"
	} else if arch == "arm64" {
		arch = "aarch64"
	}
	return arch + "_" + runtime.GOOS
}

func parseQoderModelCatalog(data []byte) ([]Model, error) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil, ErrUpstreamBadBody
	}
	assistant, ok := doc["assistant"]
	if !ok {
		return nil, errors.New("Qoder 模型目录缺少 assistant 场景")
	}
	var entries []json.RawMessage
	if json.Unmarshal(assistant, &entries) != nil {
		return nil, ErrUpstreamBadBody
	}
	if byok, ok := doc["byok_enterprise"]; ok {
		var extra []json.RawMessage
		if json.Unmarshal(byok, &extra) == nil {
			entries = append(entries, extra...)
		}
	}
	models := make([]Model, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, raw := range entries {
		var entry map[string]any
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		if enabled, ok := qoderBool(entry["enable"]); ok && !enabled {
			continue
		}
		model, ok := parseQoderModel(entry)
		if !ok || seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, errors.New("Qoder 模型目录没有可用模型")
	}
	return models, nil
}

func parseQoderModel(entry map[string]any) (Model, bool) {
	id := strings.TrimSpace(Text(entry["key"]))
	name := strings.TrimSpace(Text(entry["display_name"]))
	if id == "" || name == "" || strings.TrimSpace(Text(entry["format"])) == "" {
		return Model{}, false
	}
	model := Model{
		ID:            id,
		Name:          name,
		ContextWindow: qoderContextWindow(entry),
		MaxOutput:     qoderPositiveInt(entry["max_output_tokens"]),
		Vision:        qoderBoolValue(entry, "is_vl"),
		Reasoning:     qoderBoolValue(entry, "is_reasoning"),
		Efforts:       qoderEfforts(entry),
		Multiplier:    qoderMultiplier(entry),
	}
	return model, true
}

func qoderContextWindow(entry map[string]any) int {
	if n := qoderPositiveInt(entry["max_input_tokens"]); n > 0 {
		return n
	}
	max := 0
	for _, value := range Object(entry["context_config"]) {
		if n := qoderPositiveInt(Object(value)["token_count"]); n > max {
			max = n
		}
	}
	return max
}

func qoderMultiplier(entry map[string]any) *float64 {
	for _, key := range []string{"price_factor", "priceFactor"} {
		if n := qoderFiniteNumber(entry[key]); n != nil && *n >= 0 {
			return n
		}
	}
	if qoderBoolValue(entry, "is_free") || qoderBoolValue(entry, "isFree") {
		n := 0.0
		return &n
	}
	return nil
}

func qoderEfforts(entry map[string]any) []string {
	containers := []map[string]any{entry}
	for _, key := range []string{"thinking_config", "thinkingConfig"} {
		if config := Object(entry[key]); len(config) > 0 {
			containers = append(containers, config)
			for _, nested := range []string{"enabled", "enabledConfig"} {
				if config := Object(config[nested]); len(config) > 0 {
					containers = append(containers, config)
				}
			}
		}
	}
	keys := []string{"efforts", "reasoning_efforts", "reasoningEfforts", "reasoning_effort_levels", "reasoningEffortLevels", "effort_level", "effortLevel", "effort_levels", "effortLevels", "supported_efforts", "supportedEfforts", "supported_effort_levels", "supportedEffortLevels", "levels"}
	var efforts []string
	seen := map[string]bool{}
	for _, container := range containers {
		for _, key := range keys {
			for _, value := range Array(container[key]) {
				effort := strings.TrimSpace(Text(value))
				if effort != "" && !seen[effort] {
					seen[effort] = true
					efforts = append(efforts, effort)
				}
			}
		}
		if len(efforts) > 0 {
			break
		}
	}
	supportsDisabled := qoderBoolValue(entry, "supports_disabled", "supportsDisabled")
	for _, container := range containers[1:] {
		if qoderBoolValue(container, "supports_disabled", "supportsDisabled") {
			supportsDisabled = true
		}
	}
	if supportsDisabled && len(efforts) > 0 && !seen["none"] {
		efforts = append(efforts, "none")
	}
	return efforts
}

func qoderBoolValue(entry map[string]any, keys ...string) bool {
	for _, key := range keys {
		if value, ok := qoderBool(entry[key]); ok {
			return value
		}
	}
	return false
}

func qoderBool(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case float64:
		if v == 0 || v == 1 {
			return v == 1, true
		}
	case string:
		switch strings.TrimSpace(v) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	}
	return false, false
}

func qoderPositiveInt(value any) int {
	n := qoderFiniteNumber(value)
	if n == nil || *n <= 0 || *n > float64(^uint(0)>>1) || math.Trunc(*n) != *n {
		return 0
	}
	return int(*n)
}

func qoderFiniteNumber(value any) *float64 {
	n := Number(value)
	if n == nil || math.IsNaN(*n) || math.IsInf(*n, 0) {
		return nil
	}
	return n
}

func (q *qoderAdapter) fallbackModels() []Model {
	type entry struct {
		id, name string
		rate     float64
		efforts  string
	}
	entries := []entry{
		{"auto", "Auto", .5, ""}, {"qmodel_38max", "Qwen3.8-Max", .5, "none,low,medium,xhigh"}, {"qfmodel", "Qwen3.8-Flash", .1, "none,low,medium,xhigh"},
		{"qmodel_latest", "Qwen3.7-Max", .5, "none"}, {"qmodel", "Qwen3.7-Plus", .1, "none"}, {"kmodel_latest", "Kimi-K3", 1.4, "low,high,max"}, {"kmodel", "Kimi-K2.8-Preview", .8, "low,high,max"},
		{"gmodel", "GLM-5.3", .8, "low,high,max"}, {"gfmodel", "GLM-5.3-Flash", .1, "high,max"}, {"dmodel", "DeepSeek-V4-Pro", .5, "none,high,max"}, {"dfmodel", "DeepSeek-Flash", .1, "none,low,high,max"}, {"mmodel", "MiniMax-M3", .2, ""},
	}
	if q.china {
		entries = append(entries, entry{"q37fmodel", "Qwen3.7-Flash", .1, ""}, entry{"gm51model", "GLM-5.2", .6, "none,high,max"})
	} else {
		entries = append(entries, entry{"ultimate", "Ultimate", 2, "none,low,medium,high,xhigh,max"}, entry{"performance", "Performance", 1.1, "none,low,medium,high,xhigh,max"}, entry{"efficient", "Efficient", .3, ""}, entry{"smodel", "Sonus", 8, "low,medium,high,xhigh,max"}, entry{"cmodel", "Cantus", 4, "low,medium,high,xhigh,max"})
	}
	hour := time.Now().In(time.FixedZone("UTC+8", 8*3600)).Hour()
	models := make([]Model, 0, len(entries))
	for _, e := range entries {
		m := Model{ID: e.id, Name: e.name, ContextWindow: 1000000, Vision: true, Reasoning: true}
		if e.efforts != "" {
			m.Efforts = strings.Split(e.efforts, ",")
		}
		if e.id == "auto" {
			m.ContextWindow = 200000
			m.Reasoning = q.china
		}
		if e.id == "mmodel" {
			m.Reasoning = false
			if q.china {
				m.Name = "MiniMax-M2.7"
				m.Vision = false
				m.ContextWindow = 200000
			}
		}
		if e.id == "performance" || e.id == "efficient" || e.id == "kmodel_latest" {
			m.Reasoning = false
		}
		if (!q.china && (e.id == "qmodel" || e.id == "qmodel_latest" || e.id == "kmodel")) || (q.china && e.id == "dfmodel") {
			m.Reasoning = false
		}
		price := e.rate
		if hour >= 22 || hour < 8 {
			switch e.id {
			case "qmodel_38max", "qmodel":
				price *= .4
			case "qmodel_latest":
				price *= .2
			}
		}
		m.Multiplier = &price
		models = append(models, m)
	}
	return models
}
