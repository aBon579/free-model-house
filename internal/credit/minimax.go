package credit

// MiniMax Code（中国版）适配器。
//
// **为什么用设备码而不是本地回调** ——
//
// OAuth 的「本地回调」那一套要求网关自己监听一个端口。FMH 常常跑在 NAS / 容器里，
// 用户在自己电脑的浏览器上完成授权后，回调要回到**网关**的地址 —— 那条路要么让用户
// 手工粘回调 URL（TRAE 现在的做法），要么要求 NAS 有公网入口。
//
// 设备码把这两件事都绕开了：用户在浏览器里确认一段码，网关**轮询**账号服务换令牌。
// 凭据的传输方向反了过来 —— 令牌从网关**取**回来，而不是浏览器**送**过来。
// 本项目的登录框架本来就是轮询式的（Qoder 那一档），所以这一条几乎不用改架子。
//
// **推理走 Anthropic Messages 协议** ——
//
// 上游的推理端点是 `/mavis/api/v1/llm/v1/messages`：请求体是 Anthropic 的形状，
// 响应是 Anthropic 的 SSE 事件流。所以这条上游**不吃** OpenAI chat 的请求体，
// 转换发生在本文件里（Prepare），帧形转换发生在 creditlane（复用内置的 messages 解码器）。
//
// 数据来源：MiniMax Code 客户端（asar）里的 `PRESET_BASE_URLS['cn-prod']` 与
// `@mavis/oauth-core` 的端点表，以及账号服务与业务端点的实测响应形状。

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// WireMinimax 是这条上游在 creditlane 里的帧形名。
	//
	// ⚠️ 真身只有这一处 —— creditlane 要按它挑解码器，
	//
	//	两边各写一个字符串的话，改了一边就会静默落到「不认识的帧形」。
	WireMinimax = "minimax"

	minimaxAccountHost = "https://account.minimax.cn"
	minimaxAPIHost     = "https://agent.minimax.cn"

	// OAuth 端点（设备码 + PKCE）。
	minimaxDevicePath = "/oauth2/device/code"
	minimaxTokenPath  = "/oauth2/token"

	// 业务端点。
	minimaxModelsPath       = "/mavis/api/v1/models"
	minimaxInferPath        = "/mavis/api/v1/llm/v1/messages"
	minimaxSigninStatusPath = "/minimax-cloud/api/v1/signin/status"
	minimaxSigninClaimPath  = "/minimax-cloud/api/v1/signin/claim"
	minimaxCreditPath       = "/minimax-cloud/api/v1/credit/details"

	// OAuth 客户端常量。scope 少了会被账号服务判成 invalid_token_response。
	minimaxClientID = "mcode-public"
	minimaxAudience = "agent-backend"
	minimaxScope    = "agent.default"

	// 目录查询参数。
	minimaxRegion   = "cn"
	minimaxBuildEnv = "prod"

	// minimaxTimezone 是签到结算用的时区。
	//
	// ⚠️ 上游按**客户端上报的时区**结算签到，不按服务器时区。
	//
	//	这里钉死 UTC+8，与本项目「自动领取时刻是 UTC+8」的既有口径一致 ——
	//	让 NAS 上跑的服务跟着容器的 TZ 走，会让"今天"在用户眼里错位一天。
	minimaxTimezone = "Asia/Shanghai"

	// minimaxAdaptivePrefix 是**只认 adaptive 思考**的模型前缀。
	//
	// ⚠️ 这一档传 `disabled` 会被上游**硬拒**（400），所以它不受档位控制。
	minimaxAdaptivePrefix = "MiniMax-M3.1"

	// minimaxCheckinID 是每日签到的领取项 id。
	minimaxCheckinID = "daily-checkin"

	// minimaxSignSalt 是 `/minimax-cloud/*` 网关签名用的盐，来自网页端打包产物。
	//
	// ⚠️ 它是**公开常量**（所有客户端都埋着同一份），不是凭据；
	//
	//	但上游换了版本它就可能跟着换 —— 届时签到/积分会集体退回
	//	「invalid signature」，这个症状字符串就是排障入口。
	minimaxSignSalt = "I*7Cf%WZ#S&%1RlZJ&C2"

	// minimaxYYSuffix 是 `yy` 头公式的尾串，同样是客户端里的公开常量。
	minimaxYYSuffix = "ooui"

	// minimaxYYSalt 是 `yy` 头公式里的固定盐（客户端 YY_SUFFIX）。
	minimaxYYSalt = "ooui"

	// 客户端上报身份用的固定参数。
	//
	// ⚠️ **不带这些，签到会"假成功"** ——
	//
	//	上游看的是「这是不是客户端发来的请求」：query 里没有这组
	//	客户端身份参数、头里没有 `yy`，它就当这是第三方脚本，
	//	回一个 claim_result=1（成功）+ points=400 糊弄过去，
	//	**但账上一分不加** —— 面板仍显示"可领取"，余额纹丝不动。
	//	（2026-12 实测：补齐后同一次领取剩余从 268.46 变成 668.46。）
	//
	//	这些值全部取自桌面客户端 3.1.26 的打包产物。
	minimaxClientPlatform = "web"
	minimaxClientBizID    = "3"
	minimaxClientAppID    = "3001"
	minimaxClientVerCode  = "22201"
	minimaxClientName     = "desktop"

	// minimaxCreditPageSize 是积分明细每页的条数（网页端用的就是 20）。
	minimaxCreditPageSize = 20

	// minimaxCreditMaxPages 是积分明细最多翻几页。
	//
	// ⚠️ 不是"要翻多少页"，而是"最多允许翻多少页" ——
	//
	//	上游要是返回了畸形页数（总条数说很大、每页都返回满），无限翻下去
	//	就是卡死在这里：首页一直转圈，每一次翻页还都是一次上游请求。
	//	超限时用已取到的部分继续 —— 少算比卡死好。
	minimaxCreditMaxPages = 20

	// minimaxDefaultMaxTokens 是没有输出预算时的兜底值。
	//
	// ⚠️ 不能留 0 —— 0 在 Anthropic 形状里是"一个 token 都不给"。
	minimaxDefaultMaxTokens = 8192

	// minimaxTimeout 是一次业务请求的超时。
	minimaxTimeout = 30 * time.Second

	// minimaxExpiryLead 是「凭据即将过期」的提前量。
	minimaxExpiryLead = 60 * time.Second
)

// 签到面板的单日状态（上游的 SigninDayStatus）。
const (
	minimaxStatusUpcoming  = 1
	minimaxStatusClaimable = 2
	minimaxStatusClaimed   = 3
	minimaxStatusDisabled  = 4
)

// 领取结果（上游的 SigninClaimResult）。
const (
	minimaxClaimClaimed      = 1
	minimaxClaimAlreadyClaim = 2
)

type minimaxAdapter struct {
	client *http.Client
	// accountHost 是 OAuth 端点的主机；apiHost 是业务端点的主机。
	//
	// ⚠️ 它们是**字段**而不是常量 —— 测试要能把它们指向本地假服务器，
	// 否则整条登录/推理链路只能靠真账号验证。
	accountHost string
	apiHost     string
}

// NewMinimax 建一个 MiniMax Code 适配器。
//
// 只用官方端点；凭据的落盘由调用方负责（与 TRAE/Qoder 同一套约定）。
func NewMinimax(client *http.Client) Adapter {
	if client == nil {
		client = &http.Client{Timeout: minimaxTimeout}
	}
	copyClient := *client
	// 不把凭据转发给跳转目标（哪怕是另一个 host）。
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &minimaxAdapter{client: &copyClient, accountHost: minimaxAccountHost, apiHost: minimaxAPIHost}
}

// ── 登录 ──────────────────────────────────────────────────────────

// StartLogin 申请设备码。
//
// ⚠️ 这里**同步**发一次上游请求 —— 设备码必须当场拿到才能给出授权链接。
//
//	返回链接之后不阻塞等待授权：轮询由 Manager 的通用登录循环负责。
func (a *minimaxAdapter) StartLogin(ctx context.Context, method string) (*Login, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if method != "" && method != "default" && method != "browser" {
		return nil, errors.New("MiniMax Code 仅支持浏览器设备码登录")
	}
	verifier, challenge, err := minimaxPKCE()
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"client_id":             {minimaxClientID},
		"scope":                 {minimaxScope},
		"audience":              {minimaxAudience},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	payload, status, err := a.call(ctx, http.MethodPost, a.accountHost+minimaxDevicePath, nil, []byte(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return nil, err
	}
	if herr := minimaxHTTPError(status, payload); herr != nil {
		return nil, herr
	}
	deviceCode := minimaxString(payload, "device_code")
	userCode := minimaxString(payload, "user_code")
	verifyURI := minimaxString(payload, "verification_uri", "verification_url")
	complete := minimaxString(payload, "verification_uri_complete")
	if complete == "" {
		complete = verifyURI
	}
	expiresIn := minimaxInt(payload, "expires_in")
	if deviceCode == "" || userCode == "" || verifyURI == "" || expiresIn <= 0 {
		return nil, errors.New("MiniMax 设备码响应无法解析，请稍后重试")
	}
	interval := minimaxInt(payload, "interval")
	if interval < 1 {
		interval = 5
	}
	data := Credential{
		"deviceCode":   deviceCode,
		"codeVerifier": verifier,
		"userCode":     userCode,
		"interval":     interval,
	}
	return &Login{
		Provider:  "minimax",
		URL:       complete,
		State:     "pending",
		ExpiresAt: time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli(),
		Interval:  interval,
		Code:      userCode,
		Data:      data,
		Message:   "用户码 " + userCode + " —— 打开官方链接完成授权；若页面要手动输入码，填这个即可。",
	}, nil
}

// PollLogin 轮询令牌端点。
//
// ⚠️ **两种「还在等」的形态都要认** ——
//
//	OAuth 标准形态是 400 + `error=authorization_pending`，
//	而 MiniMax 的账号服务用 **200 + `status=pending`**。
//	只认标准形态会**立刻抛错**，用户连授权的机会都没有。
func (a *minimaxAdapter) PollLogin(ctx context.Context, login *Login, callback string) (Credential, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if login == nil || login.Provider != "minimax" {
		return nil, false, errors.New("MiniMax 登录会话无效，请重新开始")
	}
	if login.ExpiresAt <= time.Now().UnixMilli() {
		return nil, false, errors.New("MiniMax 登录会话已过期")
	}
	deviceCode := login.Data.Text("deviceCode")
	verifier := login.Data.Text("codeVerifier")
	if deviceCode == "" || verifier == "" {
		return nil, false, errors.New("MiniMax 登录会话无效，请重新开始")
	}
	form := url.Values{
		"grant_type":    {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code":   {deviceCode},
		"client_id":     {minimaxClientID},
		"code_verifier": {verifier},
	}
	payload, status, err := a.call(ctx, http.MethodPost, a.accountHost+minimaxTokenPath, nil, []byte(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return nil, false, err
	}
	state := minimaxString(payload, "status")
	oauthErr := minimaxOAuthError(payload)
	switch {
	case state == "pending" || oauthErr == "authorization_pending":
		return nil, false, nil
	case state == "slow_down" || oauthErr == "slow_down":
		// 账号服务让我们放慢 —— 但轮询间隔由登录框架统一管，
		// 这里只当"还在等"，不报错（报错会让这次登录直接失败）。
		return nil, false, nil
	case state == "denied" || state == "access_denied" ||
		oauthErr == "access_denied" || oauthErr == "authorization_denied":
		return nil, false, errors.New("你取消了 MiniMax 授权")
	case state == "expired" || state == "expired_token" ||
		oauthErr == "expired_token" || oauthErr == "expired":
		return nil, false, errors.New("MiniMax 设备码已过期，请重新登录")
	case oauthErr == "invalid_grant":
		// 设备码被拒（换过账号、PKCE 对不上、码已作废……）—— 重试没有意义。
		return nil, false, errors.New("MiniMax 拒绝了这次授权，请重新登录")
	}
	if herr := minimaxHTTPError(status, payload); herr != nil {
		return nil, false, herr
	}
	credential, gerr := minimaxTokenGrant(payload, "")
	if gerr != nil {
		return nil, false, gerr
	}
	return credential, true, nil
}

// minimaxTokenGrant 解析令牌响应（轮询与续期共用）。
//
// ⚠️ 过期时间**只能**用 `expires_in` 自算 ——
//
//	实测 access_token 不是 JWT（前缀 `mmoat_`，无点段），
//	从 token 里解 `exp` 永远解不出来。漏写 expires_at 的话，
//	账号会永远显示「未知」，而且永远不会被自动刷新。
func minimaxTokenGrant(payload map[string]any, previousRefresh string) (Credential, error) {
	access := minimaxString(payload, "access_token")
	refresh := minimaxString(payload, "refresh_token")
	if refresh == "" {
		refresh = previousRefresh
	}
	tokenType := minimaxString(payload, "token_type")
	expiresIn := minimaxInt(payload, "expires_in")
	scope := minimaxString(payload, "scope")
	if access == "" {
		return nil, errors.New("MiniMax 令牌响应缺少 access_token")
	}
	if refresh == "" {
		return nil, errors.New("MiniMax 令牌响应缺少 refresh_token")
	}
	if !strings.EqualFold(tokenType, "bearer") {
		return nil, errors.New("MiniMax 令牌响应的 token_type 不是 Bearer")
	}
	if expiresIn <= 0 {
		return nil, errors.New("MiniMax 令牌响应缺少 expires_in")
	}
	// 客户端的权威实现要求 scope 含 agent.default；不含即视为无效凭据。
	if !minimaxScopeHas(scope, minimaxScope) {
		return nil, errors.New("MiniMax 令牌响应的 scope 不含 " + minimaxScope)
	}
	out := Credential{
		"accessToken":  access,
		"refreshToken": refresh,
		"tokenType":    "Bearer",
		"scope":        scope,
		// ⚠️ 存成 **float64** 而不是 int64 ——
		//
		//	凭据在落盘前会走一次 JSON 往返（Clone），那时数字都会变成 float64；
		//	若这里写 int64，读取端按 float64 解析就会拿到 0，
		//	过期时间**整块丢失**，账号永远显示「未知」，也永远不会被自动刷新。
		"expiresAt": float64(time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()),
	}
	if uid := minimaxIdentity(payload, access); uid != "" {
		out["uid"] = uid
	}
	return out, nil
}

// minimaxIdentity 找一个稳定的账号标识。
//
// ⚠️ **可能拿不到** —— 账号服务不一定回传用户 id。
//
//	拿不到时 uid 留空：账号的身份就退化成"这个登录会话"，
//	同一个账号登录两次会得到两个账号（见 manager.add 的说明）。
//	宁可少一个字段，也不要编一个假的 id —— 编出来的 id 会让
//	**两个不同的账号**被判成同一个，那比重复更糟。
func minimaxIdentity(payload map[string]any, access string) string {
	if id := minimaxString(payload, "account_id", "accountId", "uid", "user_id", "userId", "sub"); id != "" {
		return id
	}
	return minimaxJWTSub(access)
}

// ── 凭据维护 ──────────────────────────────────────────────────────

func (a *minimaxAdapter) Validate(c Credential) error {
	if c.Text("accessToken", "access_token") == "" {
		return &APIError{Status: 401, Code: "missing_credential", Message: "MiniMax Code 缺少访问凭据，请重新登录"}
	}
	if exp := minimaxExpiry(c); exp > 0 && exp <= time.Now().Add(minimaxExpiryLead).UnixMilli() {
		return &APIError{Status: 401, Code: "token_expired", Message: "MiniMax Code 访问凭据已过期，请先刷新"}
	}
	return nil
}

// Refresh 用 refresh_token 换新令牌。
//
// ⚠️ 上游**没有**"续期但保持原样"这回事：换出来的是一套新凭据，
//
//	所以旧的那套必须整体作废 —— 凭据的落盘由 Manager 负责。
func (a *minimaxAdapter) Refresh(ctx context.Context, c Credential) (Credential, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	refresh := c.Text("refreshToken", "refresh_token")
	if refresh == "" {
		return nil, errors.New("MiniMax Code 缺少 refresh_token，请重新登录")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {minimaxClientID},
		"scope":         {minimaxScope},
		"audience":      {minimaxAudience},
	}
	payload, status, err := a.call(ctx, http.MethodPost, a.accountHost+minimaxTokenPath, nil, []byte(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return nil, err
	}
	if herr := minimaxHTTPError(status, payload); herr != nil {
		var api *APIError
		if errors.As(herr, &api) && (api.Status == 400 || api.Status == 401) {
			return nil, &APIError{Status: api.Status, Code: "refresh_token_expired", Message: "MiniMax Code 授权已失效，请重新登录"}
		}
		return nil, herr
	}
	return minimaxTokenGrant(payload, refresh)
}

// ── 模型目录 ──────────────────────────────────────────────────────

// Models 取远端模型目录；取不到时回退到内置表。
//
// ⚠️ **回退不是"当成成功"** —— 返回的 error 会让账号上显示一条说明，
//
//	用户才知道"模型列表是旧的"，而不是以为远端就是这样。
func (a *minimaxAdapter) Models(ctx context.Context, c Credential) ([]Model, error) {
	if err := a.Validate(c); err != nil {
		return nil, err
	}
	endpoint := a.apiHost + minimaxModelsPath + "?region=" + minimaxRegion + "&buildEnv=" + minimaxBuildEnv
	payload, status, err := a.call(ctx, http.MethodGet, endpoint, minimaxMavisHeaders(c), nil, "")
	if err == nil && status < 300 {
		if models := minimaxParseModels(payload); len(models) > 0 {
			return models, nil
		}
		err = errors.New("远端模型目录为空")
	}
	fallback := minimaxFallbackModels()
	if err == nil {
		err = errors.New("远端模型目录请求失败")
	}
	return fallback, fmt.Errorf("MiniMax Code 远端模型目录不可用，已回退到内置目录（%d 个模型）：%w", len(fallback), err)
}

// minimaxParseModels 解析远端目录。
//
// 形状：`providers[]` 里 `providerId == "minimax"` 的那一条，其 `config.models`
// 是一个**以模型 id 为键**的对象；条目的 `name` 是短名（展示用）。
// ⚠️ 键（长名）与 `name`（短名）是**两个字段**，不能合并。
func minimaxParseModels(payload map[string]any) []Model {
	out := []Model{}
	for _, item := range Array(payload["providers"]) {
		provider := Object(item)
		if minimaxString(provider, "providerId") != "minimax" {
			continue
		}
		config := Object(provider["config"])
		raw := Object(config["models"])
		if len(raw) == 0 {
			continue
		}
		ids := make([]string, 0, len(raw))
		for id := range raw {
			ids = append(ids, id)
		}
		// 远端给了 model_order 就按它排序（那是官方展示顺序）。
		order := map[string]int{}
		for i, v := range Array(config["model_order"]) {
			if s, ok := v.(string); ok {
				order[s] = i
			}
		}
		sort.Slice(ids, func(i, j int) bool {
			oi, iok := order[ids[i]]
			oj, jok := order[ids[j]]
			switch {
			case iok && jok:
				return oi < oj
			case iok:
				return true
			case jok:
				return false
			default:
				return ids[i] < ids[j]
			}
		})
		for _, id := range ids {
			if m, ok := minimaxNormalizeModel(id, Object(raw[id])); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

// minimaxNormalizeModel 把远端条目归一成 credit.Model。
func minimaxNormalizeModel(id string, raw map[string]any) (Model, bool) {
	if strings.TrimSpace(id) == "" {
		return Model{}, false
	}
	name := minimaxString(raw, "name")
	if name == "" {
		name = id
	}
	limit := Object(raw["limit"])

	// 窗口取档位表的**最大档**；没有档位表才回退 limit.context。
	window := 0
	options := []int{}
	for _, v := range Array(raw["context_window_options"]) {
		if n := Number(v); n != nil && *n > 0 && float64(int(*n)) == *n {
			options = append(options, int(*n))
		}
	}
	if len(options) > 0 {
		window = options[0]
		for _, o := range options[1:] {
			if o > window {
				window = o
			}
		}
	} else if n := Number(limit["context"]); n != nil && *n > 0 {
		window = int(*n)
	}
	output := 0
	if n := Number(limit["output"]); n != nil && *n > 0 {
		output = int(*n)
	}
	vision := false
	for _, v := range Array(Object(raw["modalities"])["input"]) {
		if s, ok := v.(string); ok && s == "image" {
			vision = true
		}
	}
	efforts := []string{}
	for _, v := range Array(raw["effort_options"]) {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			efforts = append(efforts, strings.TrimSpace(s))
		}
	}
	thinkingMode := ""
	if cfg, ok := raw["thinking_config"].(map[string]any); ok {
		thinkingMode = minimaxString(cfg, "mode")
	}
	// 「可以关掉思考」的模型追加 on/none 两档 ——
	// 本项目用档位表达"可开关"，没有别的字段能表达它。
	if thinkingMode == "switchable" {
		efforts = append(efforts, "on", "none")
	}
	m := Model{
		ID:            id,
		Name:          name,
		ContextWindow: window,
		MaxOutput:     output,
		Vision:        vision,
		Reasoning:     thinkingMode != "" || len(efforts) > 0,
		Efforts:       efforts,
	}
	return m, true
}

// minimaxFallbackModels 是远端目录不可用时的兜底表。
//
// ⚠️ **必须与远端实测值一致** ——
//
//	两处不一致会让"远端失败降级到兜底表"时档位或窗口凭空变化，且极难排查。
//	窗口取的是**档位表最大档**（不是 limit.context）。
func minimaxFallbackModels() []Model {
	return []Model{
		{
			ID: "MiniMax-M3.1-Flash-Preview", Name: "M3.1-Flash-Preview",
			ContextWindow: 1000000, MaxOutput: 128000, Vision: true, Reasoning: true,
			Efforts: []string{"default", "low", "medium", "high", "xhigh", "max"},
		},
		{
			// 可开关思考（switchable）⇒ 档位表里有 on/none。
			ID: "MiniMax-M3", Name: "M3",
			ContextWindow: 1000000, MaxOutput: 128000, Vision: true, Reasoning: true,
			Efforts: []string{"on", "none"},
		},
		{
			ID: "MiniMax-M2.7-highspeed", Name: "M2.7-highspeed",
			ContextWindow: 200000, MaxOutput: 128000, Reasoning: true,
		},
		{
			ID: "MiniMax-M2.7", Name: "M2.7",
			ContextWindow: 200000, MaxOutput: 128000, Reasoning: true,
		},
	}
}

// ── 额度与签到 ────────────────────────────────────────────────────

func (a *minimaxAdapter) Credits(ctx context.Context, c Credential) (Credits, error) {
	out := Credits{Balances: []Balance{}, Campaigns: []Campaign{}, UpdatedAt: time.Now().UnixMilli()}
	if err := a.Validate(c); err != nil {
		return out, err
	}
	warnings := []string{}

	balance, berr := a.creditBalance(ctx, c)
	if berr == nil {
		out.Balances = append(out.Balances, balance)
	} else if minimaxCredentialExpired(berr) {
		// ⚠️ 凭据失效必须**原样**往外抛 ——
		//
		//	聚合层把它折成一句"均查询失败"的话，Manager 那边的反应式刷新
		//	（业务请求撞 401 → 刷新凭据重试一次）就认不出它了，
		//	结果"其实换一次令牌就好"被当成"号死了"。
		return out, berr
	} else {
		warnings = append(warnings, "积分余额查询失败："+berr.Error())
	}

	campaign, cerr := a.signin(ctx, c)
	if cerr == nil {
		out.Campaigns = append(out.Campaigns, campaign)
	} else if minimaxCredentialExpired(cerr) {
		return out, cerr
	} else {
		warnings = append(warnings, "签到状态查询失败："+cerr.Error())
	}
	out.Warning = strings.Join(warnings, "；")
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if len(out.Balances) == 0 && len(out.Campaigns) == 0 {
		return out, errors.New("MiniMax Code 积分和签到状态均查询失败")
	}
	return out, nil
}

// minimaxPayload 剥掉上游响应的包装层，取出真正装数据的那个对象。
//
// ⚠️ **为什么要统一走这里** ——
//
//	这条上游是信封形状：`{base_resp, data: {...}}`，而 `data` 里可能再套一层。
//	每个端点各写各的剥壳逻辑，迟早有**一个**端点漏掉 ——
//	漏掉的那个不报错，只是安静地取不到字段：
//	签到面板与领取结果都剥了，积分余额没剥，于是余额恒为"未知"，
//	首页「今日消耗」跟着恒为 0，而 Credit 页的「查询余额」
//	（当场调上游、响应直接回页面）看起来一切正常。
//
//	所以这里给**统一入口**，三个端点都走它。
//
// ⚠️ **要报目标字段名** ——
//
//	剥壳不能盲目剥：某一层里同时有要取的字段（如 `details`）和一个
//	同名的业务对象（如 `result`）时，多剥一层就把字段弄丢了。
//	所以剥到**含目标字段的那一层**就停。
func minimaxPayload(m map[string]any, keys ...string) map[string]any {
	for i := 0; i < 4; i++ {
		// 当前层已经有要的东西了 —— 别再剥。
		for _, key := range keys {
			if _, ok := m[key]; ok {
				return m
			}
		}
		var next map[string]any
		for _, key := range []string{"data", "Data", "Result", "result"} {
			if obj, ok := m[key].(map[string]any); ok {
				next = obj
				break
			}
		}
		if next == nil {
			return m
		}
		m = next
	}
	return m
}

// creditBalance 查积分余额，明细**逐页取完**。
//
// ⚠️ **必须取完所有页** ——
//
//	上游的 `total_count` 是明细的总条数，网页端按"加载更多"逐页翻。
//	只取第一页的话，积分包一多（每天签到 7 天 + 各种赠送，很容易过 20 个）
//	后面的包就漏了 —— 余额偏小，今日消耗跟着偏大。
//
// ⚠️ **页数有上限，且要认得出"翻不动了"** ——
//
//	上游要是返回了畸形页数（一直说"还有下一页"），不能无限翻下去：
//	卡死在这里 = 首页一直转圈，而且每一次翻页都是一次上游请求。
//	超限时用已取到的部分继续 —— 少算比卡死好。
//
// ⚠️ **同一页被返回两次时要停** ——
//
//	万一上游不认 `page_number` 这个参数（参数被忽略），第二页拿到的
//	还是第一页那份明细。不做检测的话，同一批包会被**累加两次**，
//	余额直接翻倍 —— 比漏算还糟。
func (a *minimaxAdapter) creditBalance(ctx context.Context, c Credential) (Balance, error) {
	details := []any{}
	fetched := 0
	total := 0
	var lastPage string
	for page := 1; page <= minimaxCreditMaxPages; page++ {
		now := time.Now()
		// ⚠️ 带客户端身份参数的**完整路径**（含 query）——
		//
		//	它同时用于发请求的 URL 和 `yy` 头里的 signedPath，两者必须逐字节一致。
		signedPath := minimaxClientPath(minimaxCreditPath+
			"?page_number="+strconv.Itoa(page)+
			"&page_size="+strconv.Itoa(minimaxCreditPageSize)+
			"&include_expired=true", now, "")
		endpoint := a.apiHost + signedPath
		payload, status, err := a.call(ctx, http.MethodGet, endpoint, minimaxSignedHeaders(c, signedPath, nil, now), nil, "")
		if err != nil {
			return Balance{}, err
		}
		if herr := minimaxHTTPError(status, payload); herr != nil {
			return Balance{}, herr
		}
		if be := minimaxBaseError(payload); be != nil {
			return Balance{}, be
		}
		data := minimaxPayload(payload, "details", "total_count")
		items, ok := data["details"].([]any)
		if !ok {
			// 第一页就没有明细 ⇒ 响应形状不对，直接报错。
			if fetched == 0 {
				return Balance{}, errors.New("MiniMax Code 积分余额响应格式无法解析")
			}
			break
		}
		if len(items) == 0 {
			break
		}
		// 同一份明细又来了一遍 ⇒ 上游没在翻页，别把它累加第二次。
		fingerprint := minimaxDetailsFingerprint(items)
		if page > 1 && fingerprint == lastPage {
			break
		}
		lastPage = fingerprint
		details = append(details, items...)
		fetched += len(items)
		if n := minimaxIntOf(data["total_count"]); n > 0 {
			total = n
		}
		// ⚠️ **终止以 `total_count` 为准** ——
		//
		//	"这一页没满"不能当终止条件：上游可能不认 `page_size`，
		//	于是每页只给几条，明明还有下一页也会被当成"取完了"。
		//	只有 `total_count` 说取够了，或者这一页是空的，才是真的取完。
		if total > 0 {
			if fetched >= total {
				break
			}
		} else if len(items) < minimaxCreditPageSize {
			// 没有总数可依 —— 只能靠"这页没满"猜。猜错的后果是多翻几页，
			//	而多翻几页的最坏情况被下面的重复页检测兜住。
			break
		}
	}
	balance, ok := minimaxCreditBalance(map[string]any{
		"details":     details,
		"total_count": total,
	})
	if !ok {
		return Balance{}, errors.New("MiniMax Code 积分余额响应格式无法解析")
	}
	return balance, nil
}

// minimaxDetailsFingerprint 给一页明细算个指纹，用来认出"翻页没生效"。
//
//	只取能区分两页的字段（包类型 + 额度 + 到期时间）——
//	指纹必须稳：同样的内容必须算出同样的指纹。
func minimaxDetailsFingerprint(items []any) string {
	var b strings.Builder
	for _, item := range items {
		e := Object(item)
		for _, key := range []string{"credit_type", "granted_amount", "remaining_amount", "consumed_amount", "granted_at_ms", "expire_at_ms"} {
			b.WriteString(key)
			b.WriteByte('=')
			b.WriteString(fmt.Sprintf("%v", e[key]))
			b.WriteByte(';')
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// minimaxCreditBalance 解析积分余额。
//
// ⚠️ **余额 = Σ `details[].remaining_amount`**（各包剩余之和）。
//
//	`total_count` 是 `details[]` 的**记录条数**，不是余额 ——
//	余额为 0 时 details 整个缺失、total_count 恰好也是 0，
//	两者在数值上偶然重合，写成"total_count 就是余额"不会被测出来。
func minimaxCreditBalance(payload map[string]any) (Balance, bool) {
	data := minimaxPayload(payload, "details", "total_count")
	details, ok := data["details"].([]any)
	if !ok {
		// 缺 details ⇒ 余额 0（真的为 0）—— 但要先确认形状对得上。
		if _, exists := data["total_count"]; !exists {
			return Balance{}, false
		}
		zero := 0.0
		return Balance{Name: "积分余额", Unit: "points", Total: &zero, Remaining: &zero}, true
	}
	remaining, granted, consumed := 0.0, 0.0, 0.0
	haveTotal, haveUsed := false, false
	var expiry int64
	for _, item := range details {
		e := Object(item)
		if v := minimaxRemainingAmount(e["remaining_amount"]); v != nil {
			remaining += *v
		}
		if v := minimaxAmount(e["granted_amount"]); v != nil {
			granted += *v
			haveTotal = true
		}
		if v := minimaxAmount(e["consumed_amount"]); v != nil {
			consumed += *v
			haveUsed = true
		}
		if t := Timestamp(e["expire_at_ms"]); t > 0 && (expiry == 0 || t < expiry) {
			expiry = t
		}
	}
	b := Balance{Name: "积分余额", Unit: "points", Remaining: &remaining, ExpiresAt: expiry}
	if haveTotal {
		b.Total = &granted
	}
	if haveUsed {
		b.Used = &consumed
	}
	return b, true
}

// signin 查签到面板。
func (a *minimaxAdapter) signin(ctx context.Context, c Credential) (Campaign, error) {
	now := time.Now()
	// ⚠️ 带客户端身份参数的完整路径（同时用于 URL 与 yy 头的 signedPath）。
	signedPath := minimaxClientPath(minimaxSigninStatusPath+
		"?timezone_id="+url.QueryEscape(minimaxTimezone), now, "")
	endpoint := a.apiHost + signedPath
	payload, status, err := a.call(ctx, http.MethodGet, endpoint, minimaxSignedHeaders(c, signedPath, nil, now), nil, "")
	if err != nil {
		return Campaign{}, err
	}
	if herr := minimaxHTTPError(status, payload); herr != nil {
		return Campaign{}, herr
	}
	if be := minimaxBaseError(payload); be != nil {
		return Campaign{}, be
	}
	campaign, ok := minimaxSigninCampaign(payload)
	if !ok {
		return Campaign{}, errors.New("MiniMax Code 签到面板格式无法解析")
	}
	return campaign, nil
}

// minimaxAmount 解析上游的金额字段。
//
// ⚠️ **这些字段可能是带千分位逗号的字符串**，例如 "1,234.50" ——
//
//	`strconv.ParseFloat` 直接吃不下逗号，会静默解析失败，
//	于是这个包的剩余被当成"没有数据"，余额越算越少。
func minimaxAmount(v any) *float64 {
	switch n := v.(type) {
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(n, ",", ""))
		if s == "" {
			return nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		return &f
	}
	return Number(v)
}

// minimaxRemainingAmount 解析"剩余"字段。
//
// ⚠️ **负数按 0 算** ——
//
//	上游的剩余可能是 "-12.30"（欠费 / 过期包冲抵），
//	这种包不参与"剩余"求和，否则整个余额会被拉成负数。
func minimaxRemainingAmount(v any) *float64 {
	f := minimaxAmount(v)
	if f == nil || *f < 0 {
		return nil
	}
	return f
}

// minimaxSigninCampaign 解析签到面板。
//
// ⚠️ 「今日已领」的判据是 `is_today && status == 3` ——
//
//	不能用"没有可领项"反推（那会把"今天还没到点"说成"已经领过了"）。
func minimaxSigninCampaign(payload map[string]any) (Campaign, bool) {
	data := minimaxPayload(payload, "days")
	days := Array(data["days"])
	if len(days) == 0 {
		return Campaign{}, false
	}
	campaign := Campaign{ID: minimaxCheckinID, Name: "每日签到"}
	var today map[string]any
	var claimable map[string]any
	for _, item := range days {
		d := Object(item)
		if today == nil && minimaxBool(d["is_today"]) {
			today = d
		}
		if claimable == nil && minimaxIntOf(d["status"]) == minimaxStatusClaimable {
			claimable = d
		}
	}
	if today == nil {
		today = claimable
	}
	if today == nil {
		return campaign, true
	}
	status := minimaxIntOf(today["status"])
	campaign.Claimed = status == minimaxStatusClaimed
	campaign.Claimable = status == minimaxStatusClaimable && !campaign.Claimed
	if p := Number(today["points"]); p != nil {
		campaign.Amount = p
	}
	return campaign, true
}

func (a *minimaxAdapter) Claim(ctx context.Context, c Credential, id string) (ClaimResult, error) {
	out := ClaimResult{ID: minimaxCheckinID, Name: "每日签到"}
	if id != "" && id != minimaxCheckinID {
		return out, errors.New("MiniMax Code 不支持该领取项目")
	}
	if err := a.Validate(c); err != nil {
		return out, err
	}
	// ⚠️ **这里必须带客户端身份参数 + `yy` 头** ——
	//
	//	缺了它们，上游会回一个**假成功**：claim_result=1（成功）、
	//	points=400，账上一分不加，面板还是"可领取"。
	//	（2026-12 实测：补齐后同一次领取剩余从 268.46 变成 668.46。）
	now := time.Now()
	body := []byte("{}")
	signedPath := minimaxClientPath(minimaxSigninClaimPath+
		"?timezone_id="+url.QueryEscape(minimaxTimezone), now, "")
	endpoint := a.apiHost + signedPath
	payload, status, err := a.call(ctx, http.MethodPost, endpoint, minimaxSignedHeaders(c, signedPath, body, now), body, "application/json")
	if err != nil {
		out.Message = "领取未确认成功，请先查询签到状态；未自动重试"
		return out, err
	}
	if herr := minimaxHTTPError(status, payload); herr != nil {
		out.Message = "领取未确认成功，请先查询签到状态；未自动重试"
		return out, herr
	}
	if be := minimaxBaseError(payload); be != nil {
		out.Message = "领取未确认成功，请先查询签到状态；未自动重试"
		return out, be
	}
	data := minimaxPayload(payload, "claim_result")
	// ⚠️ 幂等判据是 `claim_result`（2 = 已领过），**不是** HTTP 状态码 ——
	// 重复领取同样返回 200。
	switch minimaxIntOf(data["claim_result"]) {
	case minimaxClaimClaimed:
		out.Claimed = true
		out.Amount = Number(data["points"])
		out.Message = "签到领取成功"
	case minimaxClaimAlreadyClaim:
		out.AlreadyClaimed = true
		out.Message = "今日已签到"
	default:
		out.Message = "MiniMax Code 未确认领取结果，请查询签到状态"
		return out, errors.New(out.Message)
	}
	return out, nil
}

// ── 推理 ──────────────────────────────────────────────────────────

// Prepare 造一次 Anthropic Messages 形状的请求。
//
// ⚠️ **请求侧也要翻译** ——
//
//	credit 车道统一给的是 OpenAI chat 形状的消息与工具，
//	而这条上游吃的是 Anthropic 形状（system 是独立字段、工具用 input_schema、
//	工具结果是 user 消息里的 tool_result 块）。转换放在这里，
//	creditlane 那头就只管帧形，不用知道每个渠道的消息方言。
func (a *minimaxAdapter) Prepare(ctx context.Context, c Credential, in Inference) (Prepared, error) {
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if err := a.Validate(c); err != nil {
		return Prepared{}, err
	}
	if strings.TrimSpace(in.Model.ID) == "" {
		return Prepared{}, errors.New("MiniMax Code 缺少模型 id")
	}
	if in.MaxTokens < 0 {
		return Prepared{}, errors.New("MiniMax Code 输出 token 上限无效")
	}
	// JSON 往返：让嵌套的历史与工具定义只属于本次请求。
	encoded, err := json.Marshal(map[string]any{"messages": in.Messages, "tools": in.Tools})
	if err != nil {
		return Prepared{}, errors.New("MiniMax Code 消息或工具定义不可序列化")
	}
	var source map[string]any
	if json.Unmarshal(encoded, &source) != nil {
		return Prepared{}, errors.New("MiniMax Code 输入格式无效")
	}
	system, messages, err := minimaxAnthropicMessages(Array(source["messages"]), in.Model.Vision)
	if err != nil {
		return Prepared{}, err
	}
	tools, err := minimaxAnthropicTools(Array(source["tools"]))
	if err != nil {
		return Prepared{}, err
	}
	body := map[string]any{
		"model":    in.Model.ID,
		"stream":   true,
		"messages": messages,
	}
	if system != "" {
		body["system"] = system
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	output := in.MaxTokens
	if output <= 0 {
		output = minimaxDefaultMaxTokens
	}
	if in.Model.MaxOutput > 0 && output > in.Model.MaxOutput {
		output = in.Model.MaxOutput
	}
	body["max_tokens"] = output
	if thinking := minimaxThinkingField(in.Model, in.Effort); thinking != nil {
		body["thinking"] = thinking
	}
	// `on` / `none` 是"开/关思考"两态，不是真正的档位 —— 别把它们塞给上游。
	if in.Effort != "" && in.Effort != "on" && in.Effort != "none" && minimaxHasEffort(in.Model.Efforts, in.Effort) {
		body["output_config"] = map[string]any{"effort": in.Effort}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return Prepared{}, errors.New("MiniMax Code 请求不可序列化")
	}
	return Prepared{
		URL:     a.apiHost + minimaxInferPath,
		Headers: minimaxInferHeaders(c),
		Body:    b,
		Wire:    WireMinimax,
	}, nil
}

// minimaxThinkingField 决定请求里的 `thinking` 字段。
//
// ⚠️ 三种情形完全不同，抄错会被上游**硬拒**或**静默忽略**：
//
//	· 只认 adaptive 的模型（MiniMax-M3.1 开头）：必须发 adaptive；
//	  发 disabled 会被 400 拒掉。
//	· 可开关的模型：只有用户明确要"关"（档位 none）时才发 disabled。
//	· 其余：不发（上游默认就是思考）。
//
// 「可开关」这件事是从档位表里**有 none** 判断出来的 ——
// 本项目的 Model 结构没有单独的字段表达它，而 none 档只会被加给可开关的模型。
func minimaxThinkingField(m Model, effort string) map[string]any {
	if strings.HasPrefix(m.ID, minimaxAdaptivePrefix) {
		return map[string]any{"type": "adaptive"}
	}
	if minimaxHasEffort(m.Efforts, "none") && effort == "none" {
		return map[string]any{"type": "disabled"}
	}
	return nil
}

// minimaxAnthropicMessages 把 OpenAI chat 形状的消息翻成 Anthropic 形状。
//
// 返回 system 文本与 messages 列表。
func minimaxAnthropicMessages(history []any, vision bool) (string, []map[string]any, error) {
	if len(history) == 0 {
		return "", nil, errors.New("MiniMax Code 消息列表不能为空")
	}
	systemParts := []string{}
	messages := []map[string]any{}
	appendBlocks := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		// Anthropic 不接受**连续两条同角色**的消息 —— 合并掉。
		if n := len(messages); n > 0 && messages[n-1]["role"] == role {
			last := messages[n-1]
			existing, _ := last["content"].([]any)
			last["content"] = append(existing, blocks...)
			return
		}
		messages = append(messages, map[string]any{"role": role, "content": blocks})
	}
	for _, item := range history {
		m, ok := item.(map[string]any)
		if !ok {
			return "", nil, errors.New("MiniMax Code 消息格式无效")
		}
		switch Text(m["role"]) {
		case "system", "developer":
			if s := minimaxTextOf(m["content"]); s != "" {
				systemParts = append(systemParts, s)
			}
		case "user":
			blocks, err := minimaxUserBlocks(m["content"], vision)
			if err != nil {
				return "", nil, err
			}
			appendBlocks("user", blocks)
		case "assistant":
			blocks, err := minimaxAssistantBlocks(m)
			if err != nil {
				return "", nil, err
			}
			appendBlocks("assistant", blocks)
		case "tool":
			id := Text(m["tool_call_id"])
			if id == "" {
				return "", nil, errors.New("MiniMax Code 工具结果缺少 tool_call_id")
			}
			// ⚠️ Anthropic 把工具结果放在**用户**消息里（role=user + tool_result 块）。
			appendBlocks("user", []any{map[string]any{
				"type": "tool_result", "tool_use_id": id, "content": minimaxTextOf(m["content"]),
			}})
		default:
			return "", nil, errors.New("MiniMax Code 不支持该消息角色")
		}
	}
	// Anthropic 要求第一条是 user —— 历史被塞了 assistant 开头的场合补一条空文本。
	if len(messages) > 0 && messages[0]["role"] != "user" {
		messages = append([]map[string]any{{
			"role":    "user",
			"content": []any{map[string]any{"type": "text", "text": ""}},
		}}, messages...)
	}
	return strings.Join(systemParts, "\n\n"), messages, nil
}

// minimaxUserBlocks 把用户消息的 OpenAI 内容块翻成 Anthropic 内容块。
func minimaxUserBlocks(content any, vision bool) ([]any, error) {
	if content == nil {
		return []any{}, nil
	}
	if s, ok := content.(string); ok {
		if s == "" {
			return []any{}, nil
		}
		return []any{map[string]any{"type": "text", "text": s}}, nil
	}
	parts, ok := content.([]any)
	if !ok {
		return nil, errors.New("MiniMax Code content 必须为文本或内容数组")
	}
	blocks := []any{}
	for _, p := range parts {
		part := Object(p)
		switch part["type"] {
		case "text":
			text, ok := part["text"].(string)
			if !ok {
				return nil, errors.New("MiniMax Code 文本块缺少 text")
			}
			if text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
		case "image_url":
			if !vision {
				return nil, errors.New("MiniMax Code 当前模型不支持图片")
			}
			url := minimaxString(Object(part["image_url"]), "url")
			if url == "" {
				return nil, errors.New("MiniMax Code 图片块缺少 URL")
			}
			block, err := minimaxImageBlock(url)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		default:
			return nil, errors.New("MiniMax Code 仅支持文本与图片内容块")
		}
	}
	return blocks, nil
}

// minimaxAssistantBlocks 把 assistant 消息翻成 Anthropic 内容块。
func minimaxAssistantBlocks(m map[string]any) ([]any, error) {
	blocks := []any{}
	if s := minimaxTextOf(m["content"]); s != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": s})
	}
	calls, _ := m["tool_calls"].([]any)
	for _, item := range calls {
		call := Object(item)
		fn := Object(call["function"])
		name := minimaxString(fn, "name")
		id := Text(call["id"])
		if name == "" || id == "" {
			return nil, errors.New("MiniMax Code 工具调用缺少 ID 或函数名")
		}
		args := Text(fn["arguments"])
		input := map[string]any{}
		if strings.TrimSpace(args) != "" {
			if json.Unmarshal([]byte(args), &input) != nil {
				return nil, errors.New("MiniMax Code 工具调用 arguments 必须是有效 JSON 对象")
			}
		}
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": id, "name": name, "input": input})
	}
	return blocks, nil
}

// minimaxImageBlock 把 OpenAI 的图片 URL 翻成 Anthropic 的 source。
//
// ⚠️ 图片**只转发不下载** —— 不会去拉任意 URL。
func minimaxImageBlock(raw string) (any, error) {
	if strings.HasPrefix(raw, "data:") {
		rest := raw[len("data:"):]
		i := strings.Index(rest, ",")
		if i < 0 {
			return nil, errors.New("MiniMax Code 图片 data URL 格式无效")
		}
		meta, payload := rest[:i], rest[i+1:]
		if !strings.HasSuffix(meta, ";base64") {
			return nil, errors.New("MiniMax Code 图片只支持 base64 data URL")
		}
		mediaType := strings.TrimSuffix(meta, ";base64")
		if mediaType == "" {
			mediaType = "image/png"
		}
		return map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": mediaType, "data": payload,
		}}, nil
	}
	if strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") {
		return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": raw}}, nil
	}
	return nil, errors.New("MiniMax Code 图片 URL 格式不支持")
}

// minimaxAnthropicTools 把 OpenAI 的 function 工具翻成 Anthropic 的 input_schema。
func minimaxAnthropicTools(tools []any) ([]any, error) {
	out := []any{}
	for _, item := range tools {
		tool := Object(item)
		fn, ok := tool["function"].(map[string]any)
		if !ok {
			return nil, errors.New("MiniMax Code 仅支持有效的 OpenAI function 工具定义")
		}
		name := minimaxString(fn, "name")
		if name == "" {
			return nil, errors.New("MiniMax Code 工具定义缺少函数名")
		}
		schema := map[string]any{"type": "object", "properties": map[string]any{}}
		if raw, exists := fn["parameters"]; exists {
			obj, ok := raw.(map[string]any)
			if !ok {
				return nil, errors.New("MiniMax Code 工具 parameters 必须是 JSON 对象")
			}
			schema = obj
		}
		entry := map[string]any{"name": name, "input_schema": schema}
		if desc := minimaxString(fn, "description"); desc != "" {
			entry["description"] = desc
		}
		out = append(out, entry)
	}
	return out, nil
}

// ── HTTP ──────────────────────────────────────────────────────────

// call 发一次请求并解出响应体。
//
// ⚠️ **HTTP 状态码由调用方自己判** ——
//
//	OAuth 的"还在等"形态是 400 + authorization_pending，
//	把它当成错误就永远等不到授权。
//	这里只在**传输层**出错时返回 error。
func (a *minimaxAdapter) call(ctx context.Context, method, endpoint string, headers map[string]string, body []byte, contentType string) (map[string]any, int, error) {
	ctx, cancel := context.WithTimeout(ctx, minimaxTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, 0, errors.New("MiniMax Code 请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, ErrUpstreamTransport
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, ErrUpstreamTransport
	}
	payload := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&payload); err != nil {
			return nil, resp.StatusCode, ErrUpstreamBadBody
		}
	}
	return payload, resp.StatusCode, nil
}

// minimaxCloudHeaders 业务（`/minimax-cloud/*`）请求的头。
//
// ⚠️ **这条网关要签名** —— 只带 Bearer 会拿到
//
//	HTTP 400 {"error":"invalid signature"}，签到 / 积分因此整条失效
//	（2026-12 实测：补上两个头之后同一端点改回 401 invalid access token）。
//
// 签名取自网页端（code.minimax.cn 3.1.26）的请求拦截器：
//
//	x-timestamp 秒级 Unix；
//	x-signature = md5(时间戳 + 盐 + 请求体)，
//	GET 的请求体按空串计，POST 按**实际发送的 JSON 字节**计
//	（网页端 JSON.stringify 的输出与本项目 json.Marshal 的紧凑输出一致，
//	都是无空格键序保持的 JSON —— 签名对字节，所以两边必须逐字节相同）。
//
// 盐是网页端打包产物里的公开常量；md5 只作请求防篡改，不是凭据。
// `/mavis/*`（推理、模型目录）不走这条网关，**不带**这两个头（实测同样放行到鉴权层）。
//
// ⚠️ **signedPath 必须含完整 query** —— 客户端的 yy 头是把
//
//	「路径 + query」整体编码后参与计算的；只把路径算进去，
//	yy 就对不上，上游照样不记账。
func minimaxCloudHeaders(c Credential, body []byte) map[string]string {
	headers := map[string]string{"Authorization": "Bearer " + c.Text("accessToken", "access_token")}
	sec := strconv.FormatInt(time.Now().Unix(), 10)
	payload := ""
	if len(body) > 0 {
		payload = string(body)
	}
	headers["x-timestamp"] = sec
	headers["x-signature"] = minimaxSignHex(sec, payload)
	return headers
}

// minimaxSignedHeaders 算带 `yy` 头的完整业务请求头。
//
// ⚠️ **yy 是签到能记账的关键** ——
//
//	客户端（桌面端 native 通道）给每个 `/minimax-cloud/*` 请求都带三个头：
//	`yy`、`x-timestamp`、`x-signature`。yy 的公式是
//
//	md5(encodeURIComponent(signedPath) + "_" + yyBody + md5(now毫秒) + "ooui")
//
//	其中 signedPath 是**带 query 的完整路径**，yyBody 是请求体 JSON
//	（无体时 "{}"），now 是毫秒时间戳。
//
//	少了 yy（或者 query 里少了客户端身份参数），上游会回
//	claim_result=1（成功）却**不记账** —— 面板一直显示"可领取"，
//	余额一分不变。这个假成功最难认，所以单独记一笔。
func minimaxSignedHeaders(c Credential, signedPath string, body []byte, now time.Time) map[string]string {
	headers := minimaxCloudHeaders(c, body)
	payload := ""
	if len(body) > 0 {
		payload = string(body)
	}
	yyBody := payload
	if yyBody == "" {
		yyBody = "{}"
	}
	headers["yy"] = minimaxYYHex(signedPath, yyBody, now)
	return headers
}

// minimaxYYHex 算 `yy` 头：md5(编码后的带查询路径 + "_" + 请求体 + md5(毫秒) + 尾串)。
//
// ⚠️ 中间那项是 **md5(毫秒时间戳字符串)** —— 不带盐，与 x-signature 不同。
func minimaxYYHex(signedPath, yyBody string, now time.Time) string {
	nowMS := strconv.FormatInt(now.UnixMilli(), 10)
	sum := md5.Sum([]byte(url.QueryEscape(signedPath) + "_" + yyBody + minimaxMD5Hex(nowMS) + minimaxYYSuffix))
	return hex.EncodeToString(sum[:])
}

// minimaxMD5Hex 算裸 md5（不带盐）—— `yy` 公式里那项时间戳摘要用它。
func minimaxMD5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// minimaxClientQuery 拼客户端身份参数（query string）。
//
// ⚠️ **这些参数不能省** —— 上游靠它们判断"请求来自客户端"。
//
//	缺了它们，签到接口会回一个**假成功**（claim_result=1、points=400），
//	但账上一分不加，页面看到的现象是"点了签到，余额没变化"。
//
//	值取自桌面客户端 3.1.26 的打包产物。
func minimaxClientQuery(now time.Time, userID string) url.Values {
	if userID == "" {
		userID = "0"
	}
	offset := -int(now.UTC().Sub(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)).Hours()) * 60
	return url.Values{
		"device_platform": {minimaxClientPlatform},
		"biz_id":          {minimaxClientBizID},
		"app_id":          {minimaxClientAppID},
		"version_code":    {minimaxClientVerCode},
		"unix":            {strconv.FormatInt(now.UnixMilli(), 10)},
		"timezone_offset": {strconv.FormatInt(int64(offset), 10)},
		"sys_language":    {"zh"},
		"lang":            {"zh"},
		"device_id":       {"0"},
		"user_id":         {userID},
		"client":          {minimaxClientName},
		"region":          {minimaxRegion},
		"is_desktop":      {"1"},
	}
}

// minimaxClientPath 把客户端身份参数挂到业务路径后面，返回**带 query 的完整路径**。
//
// ⚠️ 返回值要同时用于两处：发请求的 URL，以及 `yy` 头里的 signedPath ——
//
//	两者必须逐字节一致，否则 yy 对不上。
func minimaxClientPath(path string, now time.Time, userID string) string {
	q := minimaxClientQuery(now, userID)
	if len(q) > 0 {
		return path + "&" + q.Encode()
	}
	return path
}

// minimaxSignHex 算网关签名：md5(秒级时间戳 + 盐 + 请求体)。
//
//	单独立出来是为了能对着独立算出的向量做数值验证 ——
//	公式一旦被"顺手重构"坏，上面的端到端测试只会看到 400，查不出哪一环错了。
func minimaxSignHex(sec, payload string) string {
	sum := md5.Sum([]byte(sec + minimaxSignSalt + payload))
	return hex.EncodeToString(sum[:])
}

// minimaxMavisHeaders 业务请求的头。
//
// ⚠️ `/mavis/*`（模型目录、推理）**只需 Bearer** —— 实测带不带签名都放行到鉴权层。
//
//	签名只属于 `/minimax-cloud/*` 那条网关（见 minimaxCloudHeaders）。
func minimaxMavisHeaders(c Credential) map[string]string {
	return map[string]string{"Authorization": "Bearer " + c.Text("accessToken", "access_token")}
}

// minimaxInferHeaders 推理请求的头。
//
// ⚠️ **不带 `anthropic-version`** —— 实测只带这三个头就是 200。
//
//	加未经验证的头是猜测：多一个头可能就被上游按"非官方客户端"处理。
func minimaxInferHeaders(c Credential) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + c.Text("accessToken", "access_token"),
		"Content-Type":  "application/json",
		"Accept":        "text/event-stream",
	}
}

// ── 小工具 ────────────────────────────────────────────────────────

// minimaxPKCE 生成 PKCE 的 verifier / challenge（S256）。
func minimaxPKCE() (string, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", errors.New("MiniMax Code 无法生成安全随机标识")
	}
	verifier := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func minimaxString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func minimaxInt(m map[string]any, keys ...string) int {
	if m == nil {
		return 0
	}
	for _, k := range keys {
		if n := Number(m[k]); n != nil && *n > 0 {
			return int(*n)
		}
	}
	return 0
}

func minimaxIntOf(v any) int {
	if n := Number(v); n != nil && *n > 0 {
		return int(*n)
	}
	return 0
}

func minimaxBool(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func minimaxHasEffort(efforts []string, value string) bool {
	for _, v := range efforts {
		if v == value {
			return true
		}
	}
	return false
}

func minimaxScopeHas(scope, want string) bool {
	for _, v := range strings.Fields(scope) {
		if v == want {
			return true
		}
	}
	return false
}

// minimaxTextOf 把一段内容压成纯文本。
func minimaxTextOf(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		parts := []string{}
		for _, item := range v {
			part := Object(item)
			if part["type"] == "text" {
				if s, ok := part["text"].(string); ok {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// minimaxExpiry 读凭据的过期时刻（毫秒）。
//
// ⚠️ access_token **不是 JWT**，所以这里只能读自己写进去的 expiresAt。
//
// ⚠️ 数值类型要**都认** —— 凭据正常落盘时是 float64（JSON 往返之后），
//
//	但适配器刚返回、还没落盘的那一刻可能是 int64。
//	只认一种会把"过期时间丢失"伪装成"永不过期"。
func minimaxExpiry(c Credential) int64 {
	// expiresAtMs 是桌面客户端令牌文件的字段名（毫秒）；凭据经备份导入
	// 或历史落盘时可能只有这一个别名，读不到它等于"永不过期"。
	for _, key := range []string{"expiresAt", "expiresAtMs", "expires_at", "expire_at"} {
		if t := minimaxMillis(c[key]); t > 0 {
			return t
		}
	}
	return 0
}

// minimaxMillis 把各种数值形态读成毫秒时间戳。
func minimaxMillis(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case float32:
		return int64(n)
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return int64(f)
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return int64(f)
		}
	}
	return 0
}

// minimaxJWTSub 从 JWT 里解 `sub`（账号标识）。
//
// ⚠️ 当前实测的 access_token **不是 JWT**，所以这条路径恒不命中；
//
//	保留它只为兼容上游将来改发 JWT —— 不要据此省略 expires_at 的写入。
func minimaxJWTSub(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(parts[1]) > 64*1024 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims map[string]any
	if json.Unmarshal(b, &claims) != nil {
		return ""
	}
	return minimaxString(claims, "sub")
}

// minimaxOAuthError 读 OAuth 标准形态的错误码。
func minimaxOAuthError(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if s, ok := payload["error"].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// minimaxHTTPError 把 HTTP 失败折成 APIError。
func minimaxHTTPError(status int, payload map[string]any) error {
	if status >= 200 && status < 300 {
		return nil
	}
	code := ""
	message := ""
	if payload != nil {
		switch v := payload["error"].(type) {
		case string:
			code = strings.TrimSpace(v)
			message = strings.TrimSpace(v)
		case map[string]any:
			code = minimaxString(v, "type", "code")
			message = minimaxString(v, "message")
		}
		if message == "" {
			message = minimaxString(payload, "error_description", "status_msg", "message")
		}
		if code == "" {
			code = minimaxString(payload, "code")
		}
	}
	if message == "" {
		message = "上游返回 HTTP " + strconv.Itoa(status)
	}
	// ⚠️ 凭据失效是**最常见**的一种失败，而上游给的是一句英文 ——
	//
	//	直接透给用户的话，页面上会冒出一句 "invalid access token"，
	//	而用户要做的只有一件事：重新登录。这里换成中文并说清该做什么。
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		message = "MiniMax Code 凭据已失效，请在 Credit 页重新登录"
	}
	return &APIError{Status: status, Code: code, Message: minimaxSafeText(message)}
}

// minimaxBaseError 认 `base_resp.status_code` 这条业务码。
//
// ⚠️ 这条上游的业务码**不在** `code` 里，而在 `base_resp.status_code`；
//
//	而且"时区参数非法"这类失败**也是 HTTP 200** —— 只看状态码会当成成功。
func minimaxBaseError(payload map[string]any) error {
	if payload == nil {
		return nil
	}
	base := Object(payload["base_resp"])
	code := Number(base["status_code"])
	if code == nil || *code == 0 {
		return nil
	}
	message := minimaxString(base, "status_msg")
	if message == "" {
		message = "MiniMax Code 上游业务请求失败"
	}
	return &APIError{Code: strconv.FormatInt(int64(*code), 10), Message: minimaxSafeText(message)}
}

// minimaxSafeText 把上游文案收拾成**可以安全展示**的一句话。
//
// ⚠️ 它会回到管理台页面，也会进车道错误里 —— 必须截断、去掉控制字符，
//
//	也不能带上凭据（令牌只从不通往这里的路径来）。
func minimaxSafeText(text string) string {
	text = strings.TrimSpace(text)
	text = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' {
			return -1
		}
		return r
	}, text)
	runes := []rune(text)
	if len(runes) > 200 {
		return string(runes[:200]) + "…"
	}
	return text
}
