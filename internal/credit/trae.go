package credit

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	traeAgent        = "https://trae-api-cn.mchost.guru"
	traeOAuth        = "https://api.trae.com.cn"
	traeUG           = "https://api.trae.cn"
	traeCallback     = "http://127.0.0.1:18080/authorize"
	traeOAuthClient  = "en1oxy7wnw8j9n"
	traeExchangePath = "/cloudide/api/v3/trae/oauth/ExchangeToken"
	traeUserPath     = "/cloudide/api/v3/trae/GetUserInfo"
	traeModelsPath   = "/api/ide/v1/batch_get_detail_param"
	traeChatPath     = "/api/agent/v3/llm_utils_chat"
	traeUsagePath    = "/trae/api/v2/pay/ide_user_ent_usage"
	traeStatusPath   = "/trae/api/v2/ug/checkin_credits/status"
	traeClaimPath    = "/trae/api/v2/ug/checkin_credits/claim"
	traeCheckinID    = "daily-checkin"
	traeExpiryLead   = 60 * time.Second

	// solo 域（chat 网关 trae-api-cn.mchost.guru 只认这个域的令牌）：
	// PKCE 授权码 + ECDSA 设备密钥，与 IDE/com.cn 域（cloudide 管理 API）完全独立。
	// 实测：com.cn 域换出的令牌 GetUserInfo 200 但 mchost 1001。
	traeSoloClient       = "ono9krqynydwx5"
	traeSoloExchangePath = "/trae/api/v3/oauth/ExchangeToken"
	traeSoloVersion      = "3.4.0"
	// snssdk 设备注册（官方客户端同款流程）：裸 UUID 设备会被 chat 网关
	// 软限流（4011），注册出的数字 device_id 才有设备档案。
	traeDeviceRegister = "https://log.snssdk.com/service/2/desktop/device_register/"
	traeDeviceActivate = "https://log.snssdk.com/service/2/app_alert_check/"
)

// 客户端版本指纹默认取**实测抓包值**（2026-08 从官方客户端捕获），
// 但允许用环境变量即时覆盖 —— 上游一旦按版本门禁拒绝旧客户端，
// 改环境变量重启即可恢复，不必重新构建镜像。
//
// ⚠️ 内部版本号与官网营销版本（如 v3.4.17）是**两套编号**，
//
//	不要拿官网版本号填这里；新值要从官方客户端的流量里抓。
//	FMH_TRAE_VERSION / FMH_TRAE_VERSION_CODE / FMH_TRAE_PLUGIN_VERSION
var (
	traeVersion       = traeEnvOr("FMH_TRAE_VERSION", "0.1.52")
	traeVersionCode   = traeEnvOr("FMH_TRAE_VERSION_CODE", "20260811")
	traePluginVersion = traeEnvOr("FMH_TRAE_PLUGIN_VERSION", "2.3.62834")
)

func traeEnvOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// These are protocol function names, not a static model availability list.
var traeFunctions = []string{
	"ui_builder_v2", "solo_coder", "chat_v3", "solo_builder", "builder_v3", "builder", "chat", "inline_chat", "git_ai",
	"custom_agent_generation", "utils", "code_reviewer", "code_review_summary", "solo_agent", "solo_agent_remote",
	"solo_work_remote", "solo_agent_lite", "solo_work_lite", "solo_design_lite", "solo_design_remote", "multimodal", "system_diagnosis",
}
var traeChatFunctions = []string{
	"solo_agent", "solo_work_lite", "solo_agent_remote", "solo_work_remote", "solo_agent_lite", "chat_v3", "builder_v3",
	"solo_coder", "solo_design_lite", "solo_design_remote", "git_ai", "code_reviewer", "code_review_summary", "multimodal", "system_diagnosis",
}

type traeModelLimits struct{ context, output int }
type traeAdapter struct {
	client *http.Client
	mu     sync.RWMutex
	// Max limits are deliberately separate from Model's normal-mode limits.
	maxLimits map[string]map[string]traeModelLimits
}

// NewTrae uses only official endpoints. The caller owns persistence of rotated
// credentials; read-only operations never silently rotate a refresh token.
func NewTrae(client *http.Client) Adapter {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	// Do not forward credentials to a redirect destination (including another host).
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &traeAdapter{client: &copyClient, maxLimits: make(map[string]map[string]traeModelLimits)}
}

func traeRandom(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("TRAE 无法生成安全随机标识")
	}
	return hex.EncodeToString(b), nil
}

func traeRandomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, errors.New("TRAE 无法生成安全随机标识")
	}
	return b, nil
}

// traeNewUUID 生成标准小写 8-4-4-4-12 UUID。
func traeNewUUID() (string, error) {
	b, err := traeRandomBytes(16)
	if err != nil {
		return "", err
	}
	h := hex.EncodeToString(b)
	return traeUUID(h), nil
}

// traeDeviceSign 用登录时生成的 ECDSA P-256 设备私钥对刷新请求内容签名。
// 签名格式与官方客户端一致：SHA-256 摘要 + ASN.1 DER 编码 + base64。
func traeDeviceSign(privB64, content string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(privB64)
	if err != nil {
		return "", errors.New("TRAE 设备私钥格式无效")
	}
	key, err := x509.ParseECPrivateKey(der)
	if err != nil {
		return "", errors.New("TRAE 设备私钥解析失败")
	}
	digest := sha256.Sum256([]byte(content))
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		return "", errors.New("TRAE 设备签名失败")
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// traeTraceID 派生一次登录的关联 id：拼接串的后 16 字符，不足 16 时左补零。
func traeTraceID(machineID, deviceID string) string {
	joined := machineID + deviceID
	if len(joined) < 16 {
		return strings.Repeat("0", 16-len(joined)) + joined
	}
	return joined[len(joined)-16:]
}

func (a *traeAdapter) StartLogin(ctx context.Context, method string) (*Login, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if method != "" && method != "default" && method != "browser" {
		return nil, errors.New("TRAE 仅支持浏览器登录并手动粘贴回调 URL")
	}
	// solo 域登录（chat 网关唯一认的凭据域）：PKCE 授权码 + ECDSA 设备密钥。
	// 设备密钥保存在凭据里，刷新令牌时对 DeviceProof 签名。
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, errors.New("TRAE 无法生成设备密钥")
	}
	privDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, errors.New("TRAE 无法序列化设备密钥")
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, errors.New("TRAE 无法序列化设备公钥")
	}
	verifierBytes, err := traeRandomBytes(48)
	if err != nil {
		return nil, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	challenge := base64.RawURLEncoding.EncodeToString(sha256Bytes([]byte(verifier)))
	deviceID, err := traeNewUUID()
	if err != nil {
		return nil, err
	}
	traceID, err := traeNewUUID()
	if err != nil {
		return nil, err
	}
	machineIDBytes, err := traeRandomBytes(16)
	if err != nil {
		return nil, err
	}
	// machineId：随机 UUID 的 SHA-512 十六进制（与官方设备档案形状一致）
	sum := sha512.Sum512(machineIDBytes)
	machineID := hex.EncodeToString(sum[:])
	deviceInfo := map[string]any{
		"DeviceID": deviceID, "MachineID": machineID, "PlatformCode": "IDE_PC", "DeviceType": "PC",
		"DeviceName": "TraeRelay", "DeviceModel": "", "DeviceBrand": "", "DeviceCPU": "",
		"OSInfo": "Windows", "OSVersion": "", "ClientVersion": traeSoloVersion,
		"DevicePublicKey": "-----BEGIN PUBLIC KEY-----\n" + pemWrap(base64.StdEncoding.EncodeToString(pubDER)) + "\n-----END PUBLIC KEY-----",
	}
	di, _ := json.Marshal(deviceInfo)
	data := Credential{
		"clientId": traeSoloClient, "machineId": machineID, "deviceId": deviceID,
		"login_trace_id": traceID, "codeVerifier": verifier, "callbackURL": traeCallback,
		"deviceInfo": string(di), "devicePrivateKey": base64.StdEncoding.EncodeToString(privDER),
	}
	q := url.Values{
		"login_version": {"1"}, "auth_from": {"trae"}, "login_channel": {"native_ide"}, "plugin_version": {"2.3.90286"},
		"auth_type": {"local"}, "redirect": {"0"}, "client_id": {traeSoloClient}, "login_trace_id": {traceID},
		"auth_callback_url": {traeCallback}, "machine_id": {machineID}, "device_id": {deviceID},
		"x_machine_id": {machineID}, "x_device_id": {deviceID}, "x_app_version": {traeSoloVersion},
		"x_app_type": {"stable"}, "x_device_type": {"Windows"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	return &Login{ID: traceID, Provider: "trae", URL: "https://www.trae.cn/authorization?" + q.Encode(),
		State: "pending", ExpiresAt: time.Now().Add(10 * time.Minute).UnixMilli(), Interval: 2, Data: data,
		Message: "在浏览器授权后，将地址栏中的 http://127.0.0.1:18080/authorize 回调完整粘贴回来；无需本地监听，页面无法访问不影响登录。"}, nil
}

func sha256Bytes(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

// pemWrap 按 64 字符一行折叠 base64 公钥体。
func pemWrap(b64 string) string {
	var sb strings.Builder
	for i, r := 0, []rune(b64); i < len(r); i += 64 {
		end := i + 64
		if end > len(r) {
			end = len(r)
		}
		sb.WriteString(string(r[i:end]))
		if end < len(r) {
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func traeCallbackObject(raw string) (map[string]any, error) {
	if raw == "" {
		return map[string]any{}, nil
	}
	for attempt := 0; attempt < 2; attempt++ {
		var m map[string]any
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		if json.Valid([]byte(raw)) && d.Decode(&m) == nil && m != nil {
			return m, nil
		}
		decoded, err := url.PathUnescape(raw)
		if err != nil || decoded == raw {
			break
		}
		raw = decoded
	}
	return nil, errors.New("TRAE 回调 JSON 参数格式无效")
}

func (a *traeAdapter) PollLogin(ctx context.Context, login *Login, callback string) (Credential, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if login == nil || login.Provider != "trae" || login.Data.Text("machineId") == "" || login.Data.Text("deviceId") == "" {
		return nil, false, errors.New("TRAE 登录会话无效，请重新开始")
	}
	if login.ExpiresAt <= time.Now().UnixMilli() {
		return nil, false, errors.New("TRAE 登录会话已过期")
	}
	if strings.TrimSpace(callback) == "" {
		return nil, false, nil
	}
	if len(callback) > 128*1024 {
		return nil, false, errors.New("TRAE 回调 URL 过长")
	}
	u, err := url.Parse(strings.TrimSpace(callback))
	if err != nil || u.Scheme != "http" || (u.Host != "127.0.0.1:18080" && u.Host != "localhost:18080") || u.Path != "/authorize" || u.User != nil || u.Fragment != "" {
		return nil, false, errors.New("TRAE 回调地址必须是本地 18080 端口的 /authorize URL")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, false, errors.New("TRAE 回调 URL 参数编码无效")
	}
	for _, key := range []string{"login_trace_id", "loginTraceID", "client_id", "refreshToken", "userInfo", "userJwt", "authCodeInfo"} {
		if len(q[key]) > 1 {
			return nil, false, errors.New("TRAE 回调包含重复参数")
		}
	}
	if trace := q.Get("loginTraceID"); trace != "" && trace != login.Data.Text("login_trace_id") {
		return nil, false, errors.New("TRAE 回调不属于本次登录")
	}
	if trace := q.Get("login_trace_id"); trace != "" && trace != login.Data.Text("login_trace_id") {
		return nil, false, errors.New("TRAE 回调不属于本次登录")
	}
	if client := q.Get("client_id"); client != "" && client != login.Data.Text("clientId") {
		return nil, false, errors.New("TRAE 回调客户端与本次登录不匹配")
	}
	info, err := traeCallbackObject(q.Get("userInfo"))
	if err != nil {
		return nil, false, err
	}
	// solo 域回调：scope + authCodeInfo（JSON 含 AuthCode）。PKCE 授权码换令牌。
	if strings.TrimSpace(q.Get("authCodeInfo")) != "" {
		return a.pollLoginSolo(ctx, login, q, info)
	}
	jwt, err := traeCallbackObject(q.Get("userJwt"))
	if err != nil {
		return nil, false, err
	}
	c := login.Data.Clone()
	c["uid"] = traeString(info, "UserID", "userId", "uid")
	c["nickname"] = traeString(info, "ScreenName", "screenName")
	c["enterpriseId"] = traeString(info, "TenantID", "EnterpriseID")
	c["refreshToken"] = strings.TrimSpace(q.Get("refreshToken"))
	if c.Text("refreshToken") == "" {
		c["refreshToken"] = traeString(jwt, "RefreshToken", "refreshToken")
	}
	c["accessToken"] = traeString(jwt, "Token", "token", "accessToken")
	if c.Text("refreshToken", "accessToken") == "" {
		return nil, false, errors.New("TRAE 回调缺少 refreshToken 或 userJwt.Token")
	}
	if c.Text("refreshToken") != "" {
		c, err = a.exchange(ctx, c)
		if err != nil {
			return nil, false, err
		}
	} else {
		c["expiresAt"] = traeTokenExpiry(jwt, c.Text("accessToken"))
	}
	remote, fetchErr := a.post(ctx, traeOAuth+traeUserPath, traeOAuthHeaders(c.Text("accessToken")), map[string]any{"ReqSource": "IDE", "IDEVersion": traeVersion})
	if fetchErr == nil {
		r := traePayload(remote)
		uid := traeString(r, "UserID", "userId", "uid")
		if uid != "" && c.Text("uid") != "" && uid != c.Text("uid") {
			return nil, false, errors.New("TRAE 用户身份与回调不一致")
		}
		for dest, keys := range map[string][]string{"uid": {"UserID", "userId", "uid"}, "nickname": {"ScreenName", "screenName"},
			"enterpriseId": {"EnterpriseID", "enterpriseId"}, "phone": {"NonPlainTextMobile", "nonPlainTextMobile"}, "email": {"NonPlainTextEmail", "nonPlainTextEmail"}} {
			if value := traeString(r, keys...); value != "" {
				c[dest] = value
			}
		}
	}
	if c.Text("uid") == "" {
		return nil, false, errors.New("TRAE 无法从回调或 GetUserInfo 确定用户身份")
	}
	if err := a.Validate(c); err != nil {
		return c, false, err
	}
	if fetchErr != nil {
		c["warning"] = "GetUserInfo 查询失败，已保留回调用户信息"
	}
	return c, true, nil
}

// pollLoginSolo 处理 solo 域 PKCE 回调：授权码 → ExchangeToken → 设备注册 → 身份确认。
func (a *traeAdapter) pollLoginSolo(ctx context.Context, login *Login, q url.Values, info map[string]any) (Credential, bool, error) {
	if login.Data.Text("codeVerifier") == "" || login.Data.Text("devicePrivateKey") == "" {
		return nil, false, errors.New("TRAE 登录会话缺少 PKCE 凭据，请重新开始")
	}
	codeObj, err := traeCallbackObject(q.Get("authCodeInfo"))
	if err != nil {
		return nil, false, err
	}
	code := traeString(codeObj, "AuthCode", "authCode")
	if code == "" {
		return nil, false, errors.New("TRAE 授权码为空，请重新登录")
	}
	var deviceInfo map[string]any
	if err := json.Unmarshal([]byte(login.Data.Text("deviceInfo")), &deviceInfo); err != nil {
		return nil, false, errors.New("TRAE 设备档案无效，请重新登录")
	}
	raw, err := a.post(ctx, traeUG+traeSoloExchangePath, traeOAuthHeaders(""), map[string]any{
		"ClientID": traeSoloClient, "AuthCode": code, "CodeVerifier": login.Data.Text("codeVerifier"),
		"DeviceInfo": deviceInfo, "IDEVersion": traeSoloVersion,
	})
	if err != nil {
		return nil, false, err
	}
	r := traePayload(raw)
	token := traeString(r, "Token", "token", "accessToken")
	if token == "" {
		return nil, false, errors.New("TRAE solo 授权码兑换未返回访问凭据，请重新登录")
	}
	c := login.Data.Clone()
	c["realm"] = "solo"
	c["accessToken"] = token
	if refresh := traeString(r, "RefreshToken", "refreshToken"); refresh != "" {
		c["refreshToken"] = refresh
	}
	c["expiresAt"] = traeTokenExpiry(r, token)
	// 设备注册（best effort）：数字 device_id 进凭据；chat 网关对未注册设备软限流。
	if numeric, regErr := traeRegisterDevice(ctx, a, c.Text("deviceId")); regErr == nil && numeric != "" {
		c["deviceNumericId"] = numeric
	} else if regErr != nil {
		c["warning"] = "设备注册失败：" + regErr.Error() + "；chat 可能被软限流（4011）"
	}
	// GetUserInfo（api.trae.cn）确认身份，失败则回落回调里的 userInfo。
	remote, fetchErr := a.post(ctx, traeUG+traeUserPath, traeOAuthHeaders(token), map[string]any{"ReqSource": "IDE", "IDEVersion": traeSoloVersion})
	if fetchErr == nil {
		rr := traePayload(remote)
		if uid := traeString(rr, "UserID", "userId", "uid"); uid != "" {
			c["uid"] = uid
		}
		for dest, keys := range map[string][]string{"nickname": {"ScreenName", "screenName"},
			"enterpriseId": {"EnterpriseID", "enterpriseId"}, "phone": {"NonPlainTextMobile", "nonPlainTextMobile"},
			"email": {"NonPlainTextEmail", "nonPlainTextEmail"}} {
			if value := traeString(rr, keys...); value != "" {
				c[dest] = value
			}
		}
	}
	if uid := traeString(info, "UserID", "userId", "uid"); uid != "" && c.Text("uid") == "" {
		c["uid"] = uid
	}
	if c.Text("uid") == "" {
		return nil, false, errors.New("TRAE 无法从回调或 GetUserInfo 确定用户身份")
	}
	if nickname := traeString(info, "ScreenName", "screenName"); nickname != "" && c.Text("nickname") == "" {
		c["nickname"] = nickname
	}
	if err := a.Validate(c); err != nil {
		return c, false, err
	}
	return c, true, nil
}

// traeRegisterDevice 走官方 snssdk 设备注册（desktop/device_register + app_alert_check），
// 返回数字 device_id。请求/响应形状与官方客户端设备开档流程逐字段对齐。
func traeRegisterDevice(ctx context.Context, a *traeAdapter, pcUUID string) (string, error) {
	const osVersion = "10.0.22631"
	query := "?aid=787976&channel=stable&os=Windows&os_version=" + osVersion +
		"&device_platform=PC&version_code=" + traeSoloVersion + "&pc_uuid=" + url.QueryEscape(pcUUID) + "&pc_serial="
	body := map[string]any{
		"header": map[string]any{
			"device_id": 0, "install_id": 0, "aid": 787976, "os": "Windows", "device_platform": "PC",
			"mc": "02:11:22:33:44:55", "channel": "stable", "package": "com.trae.app", "language": "zh-CN",
			"app_version": traeSoloVersion, "os_version": osVersion, "device_model": "PC", "time_zone": 8,
			"tz_name": "Asia/Shanghai", "tz_offset": 28800, "app_region": "CN", "app_language": "zh-CN",
			"display_name": "Trae CN", "pc_uuid": pcUUID, "pc_serial": "",
		},
		"magic_tag": "ss_app_log",
		"_gen_time": time.Now().UnixMilli(),
	}
	headers := map[string]string{"Content-Type": "application/json", "User-Agent": "TraeClient/TTNet"}
	raw, err := a.post(ctx, traeDeviceRegister+query, headers, body)
	if err != nil {
		return "", err
	}
	r := traePayload(raw)
	deviceID := traeString(r, "device_id_str", "device_id")
	installID := traeString(r, "install_id_str", "install_id")
	if deviceID == "" || installID == "" {
		return "", errors.New("device_register 未返回有效设备 ID")
	}
	if _, err := a.get(ctx, traeDeviceActivate+query+"&app_name=Trae%20CN&device_id="+deviceID+"&iid="+installID, headers); err != nil {
		return deviceID, nil // 激活失败不阻塞：注册主体已成功
	}
	return deviceID, nil
}

func traeCredentialShape(c Credential) error {
	if c.Text("accessToken", "refreshToken") == "" {
		return errors.New("TRAE 缺少访问或刷新凭据")
	}
	for _, key := range []string{"uid", "machineId", "deviceId"} {
		if c.Text(key) == "" {
			return errors.New("TRAE 凭据缺少 uid、machineId 或 deviceId，请重新登录")
		}
	}
	for _, key := range []string{"accessToken", "refreshToken", "uid", "machineId", "deviceId", "clientId"} {
		if s, ok := c[key].(string); ok && strings.ContainsAny(s, "\r\n\x00") {
			return errors.New("TRAE 凭据字段包含无效字符")
		}
	}
	return nil
}

func (a *traeAdapter) Validate(c Credential) error {
	if err := traeCredentialShape(c); err != nil {
		return err
	}
	if c.Text("accessToken") == "" {
		return &APIError{Status: 401, Code: "token_expired", Message: "TRAE 需要先刷新访问凭据"}
	}
	if expiry := traeExpiry(c); expiry > 0 && expiry <= time.Now().Add(traeExpiryLead).UnixMilli() {
		return &APIError{Status: 401, Code: "token_expired", Message: "TRAE 访问凭据已过期或即将过期，请先刷新"}
	}
	return nil
}

// Refresh is explicit: even a token with a future exp may have been revoked early.
// Never modify the caller's map or replace stable device/account identities.
func (a *traeAdapter) Refresh(ctx context.Context, c Credential) (Credential, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := traeCredentialShape(c); err != nil {
		return nil, err
	}
	if c.Text("refreshToken") == "" {
		if err := a.Validate(c); err != nil {
			return nil, err
		}
		return c.Clone(), nil
	}
	if end := traeTime(c["refreshExpiresAt"]); end > 0 && end <= time.Now().UnixMilli() {
		return nil, errors.New("TRAE 刷新凭据已过期，请重新登录")
	}
	return a.exchange(ctx, c)
}

func (a *traeAdapter) exchange(ctx context.Context, c Credential) (Credential, error) {
	// solo 域凭据：带设备私钥的签名刷新（DeviceProof，官方客户端同款协议）。
	// realm 标记只在 pollLoginSolo 里写入 —— 同一会话若粘贴了旧域回调，
	// 令牌属于旧域，必须走旧域刷新。
	if c.Text("realm") == "solo" && c.Text("devicePrivateKey") != "" && c.Text("deviceInfo") != "" {
		return a.exchangeSolo(ctx, c)
	}
	clientID := c.Text("clientId")
	if clientID == "" {
		clientID = traeOAuthClient
	}
	raw, err := a.post(ctx, traeOAuth+traeExchangePath, traeOAuthHeaders(""), map[string]any{
		"ClientID": clientID, "RefreshToken": c.Text("refreshToken"), "ClientSecret": "-", "UserID": "",
	})
	if err != nil {
		return nil, err
	}
	r := traePayload(raw)
	token := traeString(r, "Token", "token", "accessToken")
	if token == "" {
		return nil, errors.New("TRAE ExchangeToken 未返回访问凭据，请重新登录")
	}
	next := c.Clone()
	next["accessToken"] = token
	// An omitted refresh field means no rotation; do not erase the usable token.
	if refresh := traeString(r, "RefreshToken", "refreshToken"); refresh != "" {
		next["refreshToken"] = refresh
	}
	next["expiresAt"] = traeTokenExpiry(r, token)
	if expiry := traeTime(traeValue(r, "RefreshExpireAt", "refreshExpireAt")); expiry > 0 {
		next["refreshExpiresAt"] = expiry
	}
	return next, nil
}

// exchangeSolo：solo 域刷新 —— 内容为 "POST\n<path>\n<client>\n<refreshToken>\n<stamp>\n<nonce>"
// 的 ECDSA-SHA256 设备签名，随 DeviceInfo/DeviceProof 一起提交。
func (a *traeAdapter) exchangeSolo(ctx context.Context, c Credential) (Credential, error) {
	stamp := time.Now().Unix()
	nonce, err := traeNewUUID()
	if err != nil {
		return nil, err
	}
	nonce = strings.ReplaceAll(nonce, "-", "")
	content := "POST\n" + traeSoloExchangePath + "\n" + traeSoloClient + "\n" + c.Text("refreshToken") + "\n" +
		strconv.FormatInt(stamp, 10) + "\n" + nonce
	signature, err := traeDeviceSign(c.Text("devicePrivateKey"), content)
	if err != nil {
		return nil, err
	}
	var deviceInfo map[string]any
	if err := json.Unmarshal([]byte(c.Text("deviceInfo")), &deviceInfo); err != nil {
		return nil, errors.New("TRAE 设备档案无效，请重新登录")
	}
	raw, err := a.post(ctx, traeUG+traeSoloExchangePath, traeOAuthHeaders(c.Text("accessToken")), map[string]any{
		"ClientID": traeSoloClient, "ClientSecret": "", "RefreshToken": c.Text("refreshToken"),
		"DeviceInfo": deviceInfo, "DeviceProof": map[string]any{"Signature": signature, "Timestamp": stamp, "Nonce": nonce},
		"IDEVersion": traeSoloVersion,
	})
	if err != nil {
		return nil, err
	}
	r := traePayload(raw)
	token := traeString(r, "Token", "token", "accessToken")
	if token == "" {
		return nil, errors.New("TRAE solo 刷新未返回访问凭据，请重新登录")
	}
	next := c.Clone()
	next["accessToken"] = token
	if refresh := traeString(r, "RefreshToken", "refreshToken"); refresh != "" {
		next["refreshToken"] = refresh
	}
	next["expiresAt"] = traeTokenExpiry(r, token)
	return next, nil
}

func traeTokenExpiry(r map[string]any, token string) int64 {
	expiry := traeTime(traeValue(r, "TokenExpireAt", "tokenExpireAt"))
	if expiry == 0 {
		if n := traeNumber(traeValue(r, "TokenExpireDuration", "tokenExpireDuration")); n != nil && *n > 0 && *n < 1e10 {
			expiry = time.Now().UnixMilli() + int64(*n*1000)
		}
	}
	return traeEarlier(expiry, traeJWTExpiry(token))
}
func traeExpiry(c Credential) int64 {
	return traeEarlier(traeTime(c["expiresAt"]), traeJWTExpiry(c.Text("accessToken")))
}
func traeEarlier(a, b int64) int64 {
	if a == 0 || (b > 0 && b < a) {
		return b
	}
	return a
}
func traeJWTExpiry(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(parts[1]) > 64*1024 {
		return 0
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var claims map[string]any
	if json.Unmarshal(b, &claims) != nil {
		return 0
	}
	return traeTime(claims["exp"])
}

func traeOAuthHeaders(token string) map[string]string {
	h := map[string]string{"Content-Type": "application/json", "Accept": "application/json", "User-Agent": "Trae/" + traeVersion}
	if token != "" {
		h["X-Cloudide-Token"] = token
	}
	return h
}
func traeAgentHeaders(c Credential, stream bool) (map[string]string, error) {
	request, err := traeRandom(16)
	if err != nil {
		return nil, err
	}
	// 请求头组与可用实现对齐（Trae-Relay ideHeaders，纯 HTTPS 通道实测）：
	// 设备指纹必须是 Windows 形状——此前 macos/Apple 指纹与 x-device-id 的
	// 形状约定相互矛盾，是直连被 4011 拒的原因之一。
	h := traeOAuthHeaders(c.Text("accessToken"))
	for k, v := range map[string]string{
		"Authorization": "Cloud-IDE-JWT " + c.Text("accessToken"), "X-Ide-Token": c.Text("accessToken"), "X-Uid": c.Text("uid"),
		"X-App-Id": "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8", "X-App-Version": "default", "X-Ide-Version": traeVersion,
		"X-Ide-Version-Code": traeVersionCode, "X-App-Version-Code": traeVersionCode, "X-Ide-Version-Type": "stable",
		"X-Device-Type": "windows", "X-OS-Version": "Windows 11 Pro", "X-Device-Brand": "83DG",
		"X-Device-Cpu": "AMD", "X-System-Type": "Windows", "Request-Traffic-Type": "prod",
		"X-Machine-Id": c.Text("machineId"),
		// 优先 snssdk 注册的数字设备 ID（有档案）；未注册时退回 UUID 设备 ID（会被 4011 软限流）。
		"X-Device-Id":  traeWireDeviceID(c),
		"X-Request-Id": traeUUID(request[:12] + "4" + request[13:16] + "8" + request[17:]),
	} {
		h[k] = v
	}
	if stream {
		h["Accept"] = "text/event-stream"
	}
	return h, nil
}

func traeUUID(hexID string) string {
	return hexID[:8] + "-" + hexID[8:12] + "-" + hexID[12:16] + "-" + hexID[16:20] + "-" + hexID[20:32]
}

// traeWireDeviceID 返回请求头 X-Device-Id 应用的设备标识：snssdk 注册的
// 数字 ID 优先（有官方设备档案）；未注册的 UUID 设备会被 chat 网关软限流。
func traeWireDeviceID(c Credential) string {
	if numeric := c.Text("deviceNumericId"); numeric != "" {
		return numeric
	}
	return c.Text("deviceId")
}

// traeSessionUUID 把会话 id 归一成上游要求的 UUID 形状：合法 UUID 原样保留，
// 其他输入（业务 id、空串）确定性派生，保证同一会话多次请求拿到同一 UUID，
// 上游的会话计费归属才稳定。
func traeSessionUUID(session string) (string, error) {
	const hexDigits = "0123456789abcdef"
	shape := func(s string) bool {
		if len(s) != 36 {
			return false
		}
		for i, r := range s {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				if r != '-' {
					return false
				}
				continue
			}
			if !strings.ContainsRune(hexDigits, unicode.ToLower(r)) {
				return false
			}
		}
		return true
	}
	if shape(session) {
		return strings.ToLower(session), nil
	}
	h := sha256.Sum256([]byte("trae.session.uuid:" + session))
	hexed := hex.EncodeToString(h[:16])
	return traeUUID(hexed), nil
}

func traeUGHeaders(c Credential) (map[string]string, error) {
	request, err := traeRandom(16)
	if err != nil {
		return nil, err
	}
	trace, err := traeRandom(8)
	if err != nil {
		return nil, err
	}
	request = request[:12] + "4" + request[13:16] + "8" + request[17:]
	// Domain-separated hashes provide stable, account-specific client metadata.
	identity := c.Text("uid")
	device := sha256.Sum256([]byte("trae.checkin.device:" + identity))
	market := sha256.Sum256([]byte("trae.checkin.market:" + identity))
	session := sha256.Sum256([]byte("trae.checkin.session:" + identity))
	digits := make([]byte, 15)
	for i := range digits {
		digits[i] = '0' + device[i]%10
	}
	market[6] = market[6]&15 | 64
	market[8] = market[8]&63 | 128
	// Leave Accept-Encoding to net/http so gzip is transparently decompressed.
	return map[string]string{
		"Content-Type": "application/json", "Accept": "*/*", "Accept-Language": "zh-CN", "User-Agent": "VSCode 1.107.1 (TRAE SOLO CN)",
		"Authorization": "Cloud-IDE-JWT " + c.Text("accessToken"), "X-Market-Client-Id": "VSCode 1.107.1",
		"X-Market-User-Id": traeUUID(hex.EncodeToString(market[:16])), "X-User-Region": "CN", "X-Device-Id": string(digits),
		"X-Lgw-Req-Sdk-Type": "3", "Package-Type": "stable_cn", "X-Lscbd-Aid": "787976", "X-Lscbd-Platform": "windows",
		"App-Version": traeVersion, "X-Tt-Trace-Id": "00-" + trace + "-01", "Vscode-Sessionid": hex.EncodeToString(session[:]),
		"X-Request-Id": traeUUID(request), "Sec-Fetch-Dest": "empty", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Site": "none",
	}, nil
}

func (a *traeAdapter) post(ctx context.Context, endpoint string, headers map[string]string, body any) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var raw json.RawMessage
	if err := JSONRequest(ctx, a.client, http.MethodPost, endpoint, headers, body, &raw); err != nil {
		return nil, err
	}
	var result map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if decoder.Decode(&result) != nil || result == nil {
		return nil, errors.New("TRAE 返回无效对象响应")
	}
	if err := traeBusinessError(result); err != nil {
		return nil, err
	}
	return result, nil
}

// get 与 post 同构的 GET 版（snssdk 设备激活等幂等接口）。
func (a *traeAdapter) get(ctx context.Context, endpoint string, headers map[string]string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var raw json.RawMessage
	if err := JSONRequest(ctx, a.client, http.MethodGet, endpoint, headers, nil, &raw); err != nil {
		return nil, err
	}
	var result map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if decoder.Decode(&result) != nil || result == nil {
		return nil, errors.New("TRAE 返回无效对象响应")
	}
	return result, nil
}

// Only known wrappers are inspected. Error bodies/messages may contain secrets;
// never surface them, even when a business failure arrived with HTTP 200.
func traeBusinessError(m map[string]any) error {
	for _, key := range []string{"code", "Code", "status_code", "StatusCode"} {
		if value, exists := m[key]; exists {
			n := traeNumber(value)
			if n == nil || *n != 0 {
				code := "upstream_error"
				message := "TRAE 上游业务请求失败"
				if n != nil && *n == math.Trunc(*n) && math.Abs(*n) < 1e9 {
					code = strconv.FormatInt(int64(*n), 10)
					message += "（code=" + code + "）"
				}
				return &APIError{Code: code, Message: message}
			}
		}
	}
	if success, ok := m["success"].(bool); ok && !success {
		return errors.New("TRAE 上游未确认请求成功")
	}
	for _, key := range []string{"ResponseMetadata", "Error", "error", "BaseResp", "base_resp", "Result", "result", "data"} {
		if child, ok := m[key].(map[string]any); ok && len(child) > 0 {
			if err := traeBusinessError(child); err != nil {
				return err
			}
			if key == "Error" || key == "error" {
				return errors.New("TRAE 上游返回业务错误")
			}
		}
	}
	return nil
}
func traePayload(m map[string]any) map[string]any {
	for i := 0; i < 4; i++ {
		var next map[string]any
		for _, key := range []string{"Result", "result", "data"} {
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
func traeValue(m map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
	}
	return nil
}
func traeString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		switch v := m[key].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case json.Number:
			return string(v)
		case float64:
			if !math.IsInf(v, 0) && !math.IsNaN(v) {
				return strconv.FormatFloat(v, 'f', -1, 64)
			}
		}
	}
	return ""
}
func traeNumber(v any) *float64 {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case json.Number:
		var err error
		f, err = n.Float64()
		if err != nil {
			return nil
		}
	case string:
		var err error
		f, err = strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return nil
		}
	default:
		return nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}
func traeTime(v any) int64 {
	if n := traeNumber(v); n != nil && *n > 0 && *n < 1e16 {
		if *n < 1e11 {
			return int64(*n * 1000)
		}
		return int64(*n)
	}
	return Timestamp(v)
}
func traeInt(v any) int {
	if n := traeNumber(v); n != nil && *n > 0 && *n < 1e9 {
		return int(*n)
	}
	return 0
}
func traeBool(v any) (bool, bool) {
	if b, ok := v.(bool); ok {
		return b, true
	}
	if s, ok := v.(string); ok {
		if s == "true" || s == "1" {
			return true, true
		}
		if s == "false" || s == "0" {
			return false, true
		}
	}
	if n := traeNumber(v); n != nil {
		if *n == 0 {
			return false, true
		}
		if *n == 1 {
			return true, true
		}
	}
	return false, false
}
func traeIsTrue(v any) bool  { b, ok := traeBool(v); return ok && b }
func traeIsFalse(v any) bool { b, ok := traeBool(v); return ok && !b }
func traeRank(function string) int {
	for i, f := range traeChatFunctions {
		if f == function {
			return i
		}
	}
	return -1
}

func (a *traeAdapter) Models(ctx context.Context, c Credential) ([]Model, error) {
	if err := a.Validate(c); err != nil {
		return nil, err
	}
	headers, err := traeAgentHeaders(c, false)
	if err != nil {
		return nil, err
	}
	raw, err := a.post(ctx, traeAgent+traeModelsPath, headers, map[string]any{
		"functions": traeFunctions, "agent_type": "", "current_config_info": map[string]any{"config_name": "", "is_custom_model": false},
		"mode_type": 0, "access_type": 0, "ab_force_vids": "", "ab_autotest_advanced_mode": 0, "show_custom_model": true,
	})
	if err != nil {
		return nil, err
	}
	groups, ok := traeValue(traePayload(raw), "function_configs", "FunctionConfigs").([]any)
	if !ok {
		return nil, errors.New("TRAE 动态模型目录格式无效；未启用静态兜底模型")
	}
	selected := make(map[string]Model)
	limits := make(map[string]traeModelLimits)
	for _, item := range groups {
		group := Object(item)
		function := traeString(group, "function", "Function")
		if traeRank(function) < 0 {
			continue
		}
		for _, config := range Array(traeValue(group, "config_info_list", "ConfigInfoList")) {
			m, max, valid := traeModel(Object(config), function)
			if !valid {
				continue
			}
			old, exists := selected[m.ID]
			if exists && (len(old.Efforts) > 0 && len(m.Efforts) == 0 || (len(old.Efforts) > 0) == (len(m.Efforts) > 0) && traeRank(old.Function) <= traeRank(m.Function)) {
				continue
			}
			selected[m.ID] = m
			limits[m.ID+"\x00"+m.Function] = max
		}
	}
	out := make([]Model, 0, len(selected))
	for _, m := range selected {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	a.mu.Lock()
	a.maxLimits[c.Text("uid")] = limits
	a.mu.Unlock()
	return out, nil
}

func traeModel(e map[string]any, function string) (Model, traeModelLimits, bool) {
	m := Model{ID: traeString(e, "config_name", "ConfigName"), Function: function,
		Provider: traeString(e, "provider", "Provider")}
	// config_source 缺省 = 预置模型（1）；目录给了就按目录值回传。
	if n := traeInt(traeValue(e, "config_source", "ConfigSource")); n > 0 {
		m.ConfigSource = n
	} else {
		m.ConfigSource = 1
	}
	display := Object(traeValue(e, "display_config", "DisplayConfig"))
	usage := traeString(e, "usage", "Usage")
	if m.ID == "" || usage != "" && usage != "chat_completion" || traeIsFalse(traeValue(e, "config_switch", "ConfigSwitch")) ||
		traeIsTrue(traeValue(e, "is_invisible_to_user", "IsInvisibleToUser")) || traeIsTrue(traeValue(display, "is_custom_model", "IsCustomModel")) || traeIsTrue(e["is_custom_model"]) {
		return m, traeModelLimits{}, false
	}
	m.Name = traeString(display, "display_name", "DisplayName")
	if m.Name == "" {
		m.Name = m.ID
	}
	m.Vision = traeIsTrue(traeValue(display, "multimodal", "Multimodal"))
	m.MaxMode = traeIsTrue(traeValue(display, "max_mode", "MaxMode"))
	windows := Object(traeValue(e, "context_window_tokens", "ContextWindowTokens"))
	m.ContextWindow = traeInt(traeValue(windows, "dev", "Dev"))
	max := traeModelLimits{context: traeInt(traeValue(windows, "max", "Max"))}
	for _, item := range Array(traeValue(e, "model_detail_list", "ModelDetailList")) {
		d := Object(item)
		name := traeString(d, "model_name", "ModelName")
		tokens := traeInt(traeValue(d, "max_tokens", "MaxTokens"))
		if strings.HasSuffix(name, "__max") {
			max.output = tokens
		} else if strings.HasSuffix(name, "__dev") || m.MaxOutput == 0 {
			m.MaxOutput = tokens
		}
	}
	r := Object(traeValue(e, "reasoning_effort_config", "ReasoningEffortConfig"))
	if !traeIsFalse(traeValue(r, "support_thinking", "SupportThinking")) {
		for _, v := range Array(traeValue(r, "options", "Options")) {
			s := strings.TrimSpace(Text(v))
			if s == "" {
				s = traeString(Object(v), "openclawLevel", "level", "Level")
			}
			if s != "" && !traeContains(m.Efforts, s) {
				m.Efforts = append(m.Efforts, s)
			}
		}
		m.Reasoning = traeIsTrue(traeValue(r, "support_thinking", "SupportThinking")) || len(m.Efforts) > 0
	}
	contact := traeValue(e, "display_contact_config", "DisplayContactConfig")
	if s, ok := contact.(string); ok {
		var object map[string]any
		if json.Unmarshal([]byte(s), &object) == nil {
			contact = object
		}
	}
	rate := Object(traeValue(Object(contact), "consumption_rate", "ConsumptionRate"))
	if !traeIsFalse(rate["enable"]) {
		if n := traeNumber(Object(traeValue(rate, "data", "Data"))["rate"]); n != nil && *n >= 0 {
			m.Multiplier = n
		}
	}
	return m, max, true
}
func traeContains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func (a *traeAdapter) ug(ctx context.Context, c Credential, path string, body any) (map[string]any, error) {
	h, err := traeUGHeaders(c)
	if err != nil {
		return nil, err
	}
	return a.post(ctx, traeUG+path, h, body)
}
func (a *traeAdapter) checkin(ctx context.Context, c Credential) (Campaign, error) {
	campaign := Campaign{ID: traeCheckinID, Name: "每日签到"}
	r, err := a.ug(ctx, c, traeStatusPath, map[string]any{})
	if err != nil {
		return campaign, err
	}
	p := traePayload(r)
	enabled, hasEnabled := traeBool(p["enable"])
	checked, hasChecked := traeBool(p["checked_in"])
	if !hasEnabled || !hasChecked {
		return campaign, errors.New("TRAE 签到状态字段缺失")
	}
	campaign.Claimable = enabled && !checked
	campaign.Claimed = checked
	campaign.Amount = traeNumber(p["credits"])
	campaign.ExpiresAt = traeTime(p["end_time"])
	return campaign, nil
}

func (a *traeAdapter) Credits(ctx context.Context, c Credential) (Credits, error) {
	out := Credits{Balances: []Balance{}, Campaigns: []Campaign{}, UpdatedAt: time.Now().UnixMilli()}
	if err := a.Validate(c); err != nil {
		return out, err
	}
	warnings := []string{}
	r, balanceErr := a.ug(ctx, c, traeUsagePath, map[string]any{"require_usage": true, "req_source": 2})
	if balanceErr == nil {
		packs, ok := traePayload(r)["user_entitlement_pack_list"].([]any)
		if !ok {
			balanceErr = errors.New("TRAE 额度包字段缺失")
		} else {
			// 一句警告按包数计数，不逐包 append：十几个包会把这条 Notice 撑成一堵
			// 重复文字的墙，真正该看的"有几个包算不出来"反而被埋掉。
			unknownTotal := 0
			for _, item := range packs {
				e, ok := item.(map[string]any)
				if !ok {
					warnings = append(warnings, "部分额度包格式无效")
					continue
				}
				base := Object(e["entitlement_base_info"])
				// ⚠️ `usage` 缺席是"这个包还没被消耗"，不是"用量未知"。依据是官方余额
				//    读数能对上：账号显示 1,054 = 10 个无 usage 的签到包 ×100
				//    + 54.3092（唯一带 usage 的签到包 100−45.6908）+ 0 + 0
				//    （新用户福利、每月登录赠送已用满）。当未知处理只会显示 54.3092，
				//    比官方少整整 1000 —— 那是把已知事实报成了未知。
				used := 0.0
				if v := traeNumber(Object(e["usage"])["credits_amount"]); v != nil {
					used = *v
				}
				total := traeNumber(Object(base["quota"])["credits_limit"])
				b := Balance{Name: traeString(base, "display_desc"), Unit: "credits", Total: total, Used: &used, ExpiresAt: traeTime(e["expire_time"])}
				if b.Name == "" {
					b.Name = traeString(e, "display_desc")
					if b.Name == "" {
						b.Name = "资源包"
					}
				}
				if b.ExpiresAt == 0 {
					b.ExpiresAt = traeTime(Object(e["base_info"])["end_time"])
				}
				if total != nil {
					remain := *total - used
					b.Remaining = &remain
				} else {
					// 拿不到总量才是真未知：没有基数，减不出剩余，也不许编。
					unknownTotal++
				}
				out.Balances = append(out.Balances, b)
			}
			if unknownTotal > 0 {
				warnings = append(warnings, strconv.Itoa(unknownTotal)+" 个额度包总量未知，未计入剩余")
			}
		}
	}
	campaign, statusErr := a.checkin(ctx, c)
	if statusErr == nil {
		out.Campaigns = append(out.Campaigns, campaign)
	}
	if balanceErr != nil {
		warnings = append(warnings, "额度查询失败："+balanceErr.Error())
	}
	if statusErr != nil {
		warnings = append(warnings, "签到状态查询失败："+statusErr.Error())
	}
	out.Warning = strings.Join(warnings, "；")
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if balanceErr != nil && statusErr != nil {
		return out, errors.New("TRAE 额度和签到状态均查询失败")
	}
	return out, nil
}

func (a *traeAdapter) Claim(ctx context.Context, c Credential, id string) (ClaimResult, error) {
	out := ClaimResult{ID: traeCheckinID, Name: "每日签到"}
	if id != "" && id != traeCheckinID {
		return out, errors.New("TRAE 不支持该领取项目")
	}
	if err := a.Validate(c); err != nil {
		return out, err
	}
	// A read before the single mutation distinguishes an already claimed day.
	before, beforeErr := a.checkin(ctx, c)
	if before.Claimed {
		out.AlreadyClaimed = true
		out.Amount = before.Amount
		out.Message = "今日已签到"
		return out, nil
	}
	if beforeErr == nil && !before.Claimable {
		out.Message = "TRAE 当前未开放签到领取"
		return out, errors.New(out.Message)
	}
	r, err := a.ug(ctx, c, traeClaimPath, map[string]any{})
	if err != nil {
		out.Message = "领取未确认成功，请先查询签到状态；未自动重试"
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "9074" {
			out.Message = "签到人数过多（9074），未重试或轮换设备"
		}
		return out, err
	}
	p := traePayload(r)
	// Claim must explicitly acknowledge success; an empty HTTP 200 is not success.
	ack := false
	for _, obj := range []map[string]any{r, p} {
		if n := traeNumber(traeValue(obj, "code", "Code")); n != nil && *n == 0 {
			ack = true
		}
	}
	if traeIsTrue(p["already_claimed"]) {
		out.AlreadyClaimed = true
		out.Message = "今日已签到"
		return out, nil
	}
	if !ack {
		out.Message = "TRAE 未确认领取结果，请查询签到状态"
		return out, errors.New(out.Message)
	}
	out.Claimed = true
	out.Amount = traeNumber(p["credits"])
	out.Message = "签到领取成功"
	if out.Amount == nil {
		after, statusErr := a.checkin(ctx, c)
		if statusErr == nil && after.Claimed {
			out.Amount = after.Amount
		}
		if out.Amount == nil {
			out.Message = "签到领取成功，奖励金额暂不可确认"
		}
	}
	return out, nil
}

func (a *traeAdapter) Prepare(ctx context.Context, c Credential, in Inference) (Prepared, error) {
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if err := a.Validate(c); err != nil {
		return Prepared{}, err
	}
	if in.Model.ID == "" || traeRank(in.Model.Function) < 0 {
		return Prepared{}, errors.New("TRAE 模型或 function 未获动态目录确认")
	}
	if in.MaxMode && !in.Model.MaxMode {
		return Prepared{}, errors.New("TRAE 当前模型未声明支持 Max 模式")
	}
	if in.Effort != "" && !traeContains(in.Model.Efforts, in.Effort) {
		return Prepared{}, errors.New("TRAE 当前模型未声明该推理档位")
	}
	if in.MaxTokens < 0 {
		return Prepared{}, errors.New("TRAE 输出 token 上限无效")
	}
	// JSON round-trip makes nested history/tool maps private to this request.
	encoded, err := json.Marshal(map[string]any{"messages": in.Messages, "tools": in.Tools})
	if err != nil {
		return Prepared{}, errors.New("TRAE 消息或工具定义不可序列化")
	}
	var source map[string]any
	if json.Unmarshal(encoded, &source) != nil {
		return Prepared{}, errors.New("TRAE 输入格式无效")
	}
	messages, err := traeMessages(Array(source["messages"]), in.Model.Vision)
	if err != nil {
		return Prepared{}, err
	}
	// llm_utils_chat 的最小可用形状（与 Trae-Relay 上游实现逐字段对齐）：
	// session/conversation 用 UUID 形状的个人会话 id；config_source/provider
	// 原样回传目录值；model 与 model_name 同值。此前直连被 4011 拒的原因
	// 就是缺 conversation_id/model_name/config_source/provider 这组字段。
	body := map[string]any{"model": in.Model.ID, "stream": true, "messages": messages}
	sessionUUID, err := traeSessionUUID(in.SessionID)
	if err != nil {
		return Prepared{}, err
	}
	body["session_id"] = sessionUUID
	body["conversation_id"] = sessionUUID
	body["config_name"] = in.Model.ID
	body["function"] = in.Model.Function
	// model/model_name 用内部模型名（config 名 + "__dev" 后缀，目录
	// model_detail_list 的真实名称）；config_name 用目录原名。实测裸
	// config 名会被上游判 4023 model unknown。
	modelWire := in.Model.ID + "__dev"
	body["model"] = modelWire
	body["model_name"] = modelWire
	// 持久化恢复的旧目录条目可能缺 config_source：归一到预置模型值 1。
	configSource := in.Model.ConfigSource
	if configSource <= 0 {
		configSource = 1
	}
	body["config_source"] = configSource
	body["is_custom_model"] = false
	body["provider"] = in.Model.Provider
	tools := Array(source["tools"])
	for _, item := range tools {
		tool := Object(item)
		fn, ok := tool["function"].(map[string]any)
		if tool["type"] != "function" || !ok || traeString(fn, "name") == "" {
			return Prepared{}, errors.New("TRAE 仅支持有效的 OpenAI function 工具定义")
		}
		if params, exists := fn["parameters"]; exists {
			if _, ok := params.(map[string]any); !ok {
				return Prepared{}, errors.New("TRAE 工具 parameters 必须是 JSON 对象")
			}
			// SOLO 线上规矩：parameters 是**字符串**；官方 chat body 是普通对象。
			b, _ := json.Marshal(params)
			fn["parameters"] = string(b)
		} else {
			fn["parameters"] = "{}"
		}
	}
	if len(tools) > 0 {
		body["tools"] = tools
		body["tool_choice"] = "auto"
	}
	if in.Effort != "" {
		body["reasoning_effort"] = in.Effort
	}
	// 正常模式不带 max_tokens——可用实现里上游 body 无此字段，输出预算由
	// 模型目录决定；Max 模式在下方显式声明完整预算组。
	if in.MaxMode {
		a.mu.RLock()
		limits, found := a.maxLimits[c.Text("uid")][in.Model.ID+"\x00"+in.Model.Function]
		a.mu.RUnlock()
		if !found || limits.context <= 0 {
			// Rehydrate metadata after process restart rather than inventing a 1M window.
			if _, err := a.Models(ctx, c); err != nil {
				return Prepared{}, err
			}
			a.mu.RLock()
			limits, found = a.maxLimits[c.Text("uid")][in.Model.ID+"\x00"+in.Model.Function]
			a.mu.RUnlock()
		}
		if !found || limits.context <= 0 {
			return Prepared{}, errors.New("TRAE 动态目录未提供此模型的 Max 上下文窗口")
		}
		output := in.MaxTokens
		if output <= 0 {
			output = limits.output
			if output <= 0 {
				output = 64000
			}
		}
		if limits.output > 0 && output > limits.output {
			output = limits.output
		}
		if output > 64000 {
			output = 64000
		}
		if output >= limits.context {
			return Prepared{}, errors.New("TRAE Max 输出预算必须小于上下文窗口")
		}
		body["model_auto_selection"] = map[string]any{"strategy": "max", "fallback_to_advance_model": nil, "entitlement_id": nil}
		body["model_selection_strategy"] = "max"
		body["mode_type"] = 1
		body["context_window_size"] = limits.context
		body["prompt_max_tokens"] = limits.context - output
		body["max_tokens"] = output
	}
	b, err := json.Marshal(body)
	if err != nil {
		return Prepared{}, errors.New("TRAE 请求不可序列化")
	}
	headers, err := traeAgentHeaders(c, true)
	if err != nil {
		return Prepared{}, err
	}
	return Prepared{URL: traeAgent + traeChatPath, Headers: headers, Body: b, Wire: "trae"}, nil
}

// Validate the tool-call state machine instead of silently dropping orphan calls
// or results. Parallel results stay contiguous; images in results are deferred
// until the entire tool-result group has finished.
func traeMessages(history []any, vision bool) ([]map[string]any, error) {
	if len(history) == 0 {
		return nil, errors.New("TRAE 消息列表不能为空")
	}
	out := make([]map[string]any, 0, len(history))
	pending := make(map[string]bool)
	seen := make(map[string]bool)
	deferredImages := []any{}
	for _, item := range history {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("TRAE 消息格式无效")
		}
		role := Text(m["role"])
		if role == "developer" {
			role = "system"
			m["role"] = role
		}
		if role != "system" && role != "user" && role != "assistant" && role != "tool" {
			return nil, errors.New("TRAE 不支持该消息角色")
		}
		if len(pending) > 0 && role != "tool" {
			return nil, errors.New("TRAE 工具调用后必须紧跟对应的工具结果")
		}
		parts, err := traeContent(m["content"], vision)
		if err != nil {
			return nil, err
		}
		if role == "tool" {
			id := Text(m["tool_call_id"])
			if !pending[id] {
				return nil, errors.New("TRAE 工具结果缺少对应的 tool_call_id")
			}
			delete(pending, id)
			textParts := []any{}
			for _, p := range parts {
				if Object(p)["type"] == "image_url" {
					deferredImages = append(deferredImages, p)
				} else {
					textParts = append(textParts, p)
				}
			}
			parts = textParts
		}
		if rawCalls, exists := m["tool_calls"]; exists && rawCalls != nil {
			calls, ok := rawCalls.([]any)
			if !ok || role != "assistant" {
				return nil, errors.New("TRAE tool_calls 必须属于 assistant 消息")
			}
			for _, item := range calls {
				call := Object(item)
				id := Text(call["id"])
				fn, ok := call["function"].(map[string]any)
				if !ok || id == "" || seen[id] || traeString(fn, "name") == "" || call["type"] != "function" {
					return nil, errors.New("TRAE 工具调用缺少唯一 ID 或函数名")
				}
				args, ok := fn["arguments"].(string)
				if !ok || !json.Valid([]byte(args)) {
					return nil, errors.New("TRAE 工具调用 arguments 必须是有效 JSON 字符串")
				}
				seen[id] = true
				pending[id] = true
				call["function_call"] = fn
				delete(call, "function")
			}
		}
		if m["content"] != nil || role != "assistant" {
			m["content"] = parts
		}
		out = append(out, m)
		if len(pending) == 0 && len(deferredImages) > 0 {
			out = append(out, map[string]any{"role": "user", "content": deferredImages})
			deferredImages = []any{}
		}
	}
	if len(pending) != 0 {
		return nil, errors.New("TRAE 历史中存在尚未提供结果的工具调用")
	}
	return out, nil
}

func traeContent(content any, vision bool) ([]any, error) {
	if content == nil {
		return []any{}, nil
	}
	if s, ok := content.(string); ok {
		return []any{map[string]any{"type": "text", "text": s}}, nil
	}
	parts, ok := content.([]any)
	if !ok {
		return nil, errors.New("TRAE content 必须为文本或 OpenAI 内容数组")
	}
	for _, p := range parts {
		part, ok := p.(map[string]any)
		if !ok {
			return nil, errors.New("TRAE 内容块格式无效")
		}
		switch part["type"] {
		case "text":
			if _, ok := part["text"].(string); !ok {
				return nil, errors.New("TRAE 文本块缺少 text")
			}
		case "image_url":
			if !vision {
				return nil, errors.New("TRAE 当前模型不支持图片")
			}
			image := traeString(Object(part["image_url"]), "url")
			if image == "" {
				return nil, errors.New("TRAE 图片块缺少 URL")
			}
			// Images are forwarded, never downloaded locally (no arbitrary URL fetch).
			if !strings.HasPrefix(image, "data:image/") && !strings.HasPrefix(image, "https://") && !strings.HasPrefix(image, "http://") {
				return nil, errors.New("TRAE 图片 URL 格式不支持")
			}
		default:
			return nil, errors.New("TRAE 仅支持文本与图片内容块")
		}
	}
	return parts, nil
}
