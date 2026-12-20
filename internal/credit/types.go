package credit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Credential map[string]any

func (c Credential) Text(keys ...string) string {
	for _, k := range keys {
		if v, ok := c[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Clone 深拷贝一份凭据。
//
// ⚠️ 走 JSON 往返而不是手写拷贝 —— 前提是各适配器往 Credential 里写的
//
//	**只有 JSON 能表示的值**（字符串、数字、布尔、嵌套对象/数组），
//	所以解回来的 map 与原对象等价，改一份不会动到另一份。
func (c Credential) Clone() Credential {
	b, _ := json.Marshal(c)
	var out Credential
	_ = json.Unmarshal(b, &out)
	return out
}

type Model struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ContextWindow int      `json:"contextWindow"`
	MaxOutput     int      `json:"maxOutput,omitempty"`
	Vision        bool     `json:"vision"`
	Reasoning     bool     `json:"reasoning"`
	Efforts       []string `json:"efforts,omitempty"`
	Multiplier    *float64 `json:"multiplier,omitempty"`
	Function      string   `json:"function,omitempty"`
	MaxMode       bool     `json:"maxMode,omitempty"`
	// ConfigSource / Provider 来自动态目录条目，llm_utils_chat 的 body 需要
	// 原样回传（config_source 缺省按预置模型 1 处理）。
	ConfigSource int    `json:"configSource,omitempty"`
	Provider     string `json:"provider,omitempty"`
}

type Balance struct {
	Name      string   `json:"name"`
	Total     *float64 `json:"total,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	Unit      string   `json:"unit"`
	ExpiresAt int64    `json:"expiresAt,omitempty"`
}

type Campaign struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Amount    *float64 `json:"amount,omitempty"`
	Claimable bool     `json:"claimable"`
	Claimed   bool     `json:"claimed"`
	ExpiresAt int64    `json:"expiresAt,omitempty"`
}

type Credits struct {
	Balances  []Balance  `json:"balances"`
	Campaigns []Campaign `json:"campaigns"`
	UpdatedAt int64      `json:"updatedAt"`
	Warning   string     `json:"warning,omitempty"`
}

type ClaimResult struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Claimed        bool     `json:"claimed"`
	AlreadyClaimed bool     `json:"alreadyClaimed"`
	Amount         *float64 `json:"amount,omitempty"`
	Message        string   `json:"message"`
}

type Login struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	URL      string `json:"url"`
	State    string `json:"state"`
	// Message 是给操作者看的一句话（"去浏览器完成授权"之类的提示）。
	//
	// ⚠️ 它**不是**给机器读的字段 —— 需要结构化展示的东西（比如设备码的
	// 用户码）要单开一个字段，别塞进这里再让前端去切字符串。
	Message string `json:"message,omitempty"`
	// Code 是要用户手动输入的那段码（设备码登录的用户码）。
	//
	// ⚠️ 它**不是**令牌，也不参与任何鉴权 —— 只是一个给人抄的短码。
	Code      string     `json:"code,omitempty"`
	AccountID string     `json:"accountId,omitempty"`
	ExpiresAt int64      `json:"expiresAt"`
	Interval  int        `json:"interval"`
	Data      Credential `json:"-"`
}

type Inference struct {
	Model     Model
	Messages  []map[string]any
	Tools     []map[string]any
	MaxTokens int
	Effort    string
	MaxMode   bool
	SessionID string
}

type Prepared struct {
	URL     string
	Headers map[string]string
	Body    []byte
	Wire    string
}

type Adapter interface {
	StartLogin(context.Context, string) (*Login, error)
	PollLogin(context.Context, *Login, string) (Credential, bool, error)
	Validate(Credential) error
	Refresh(context.Context, Credential) (Credential, error)
	Models(context.Context, Credential) ([]Model, error)
	Credits(context.Context, Credential) (Credits, error)
	Claim(context.Context, Credential, string) (ClaimResult, error)
	Prepare(context.Context, Credential, Inference) (Prepared, error)
}

// ErrUpstreamTransport / ErrUpstreamBadBody 把"上游连不上 / 答非所问"做成可被
// errors.Is 认出来的哨兵。领取失败要按错误类型决定暂停多久，靠比错误文案判定
// 会在有人顺手改一句提示时静默失效。
var (
	ErrUpstreamTransport = errors.New("无法连接上游，请检查出口代理或稍后重试")
	ErrUpstreamBadBody   = errors.New("上游返回了无法解析的数据")
)

// APIError 是上游判决在本项目里的形状。
//
// ⚠️ Message 只许放**能安全展示给用户**的话：它会经 writeCreditError 原样
//
//	回到管理台页面，也会进车道错误里。凭据、令牌、验证码参数一律不能进去 ——
//	要定位问题用 Status 与 Code，不是把响应体原文塞进文案。
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Message }

func JSONRequest(ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, body any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return errors.New("上游请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUpstreamTransport
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Message: fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode)}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return ErrUpstreamBadBody
	}
	return nil
}

func Object(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}
func Array(v any) []any { a, _ := v.([]any); return a }
func Text(v any) string { s, _ := v.(string); return s }
func Number(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	// ⚠️ int64 也要认 —— Timestamp 把毫秒数存成 int64 写进凭据，
	//
	//	只认 float64/json.Number 的话，落盘那一刻它读回来就是 0
	//	（"过期时间丢失"被伪装成"永不过期"，主动刷新从此不触发）。
	case int64:
		f := float64(n)
		return &f
	case json.Number:
		f, err := n.Float64()
		if err == nil {
			return &f
		}
	case string:
		f, err := strconv.ParseFloat(n, 64)
		if err == nil {
			return &f
		}
	}
	return nil
}
func Timestamp(v any) int64 {
	if n := Number(v); n != nil {
		t := int64(*n)
		if t > 0 && t < 100000000000 {
			t *= 1000
		}
		return t
	}
	if s := Text(v); s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}
