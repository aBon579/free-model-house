package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aBon579/free-model-house/internal/lane"
)

// **检查更新** —— 问 GitHub 有没有比当前版本新的 release。
//
// ⚠️ **为什么放后端而不是前端** ——
//
//	浏览器直连 api.github.com 会被 CORS 挡住（GitHub 的 API 不给
//	任意来源发 Access-Control-Allow-Origin），而且管理台可能在
//	没有外网的局域网里 —— 那时"检查更新"必然失败。
//	后端有代理出口（用户自己配的），能出去就查得到。
//
// ⚠️ **失败必须静默** ——
//
//	查不到不是错误，是"现在不知道"。页面要显示"检查失败"，
//	不能弹错误框吓人。

// updateRepo 是要检查的仓库。
const updateRepo = "aBon579/free-model-house"

// updateCheckTimeout 是整个检查流程（含镜像回退）的总超时。
//
// ⚠️ **要给足** —— 镜像链逐个试，慢的时候十几秒也不算异常。
const updateCheckTimeout = 25 * time.Second

// updateAttemptTimeout 是单个源的尝试超时。
const updateAttemptTimeout = 8 * time.Second

// updateSources 按序尝试的 release 查询端点。GitHub API 在国内直连
// 常被墙，镜像（ghproxy 系前缀代理）对 api.github.com 做透明转发，
// 返回同样的 JSON。环境变量 FMH_UPDATE_API 可整体替换这套列表
// （如自建反代），填官方原样地址。
//
// ⚠️ **镜像站的可用性会变** —— 实测（2026-12）：
//
//	ghfast.top      → 403（已挂）
//	gh-proxy.com    → ✅ 正常
//	ghproxy.net     → 证书过期
//	ghproxy.cn      → 返回 HTML 错误页，不是 JSON
//
//	所以列表要**多备几个**，且每个源失败都往下一个试；
//	单个镜像挂掉不能变成"检查更新整体不可用"。
//
// ⚠️ **是变量不是函数** —— 测试要能把它换成假源。
var updateSources = defaultUpdateSources

func defaultUpdateSources() []string {
	if custom := strings.TrimSpace(os.Getenv("FMH_UPDATE_API")); custom != "" {
		return []string{strings.TrimRight(custom, "/") + "/repos/" + updateRepo + "/releases/latest"}
	}
	api := "https://api.github.com/repos/" + updateRepo + "/releases/latest"
	return []string{
		api,
		"https://gh-proxy.com/" + api,
		"https://ghfast.top/" + api,
		"https://ghproxy.net/" + api,
	}
}

// updateCheckResponse 是检查更新的结果。
type updateCheckResponse struct {
	// Current 是当前版本。
	Current string `json:"current"`
	// Latest 是 GitHub 上的最新版（查不到时为空）。
	Latest string `json:"latest,omitempty"`
	// UpdateAvailable = true 表示有新版。
	UpdateAvailable bool `json:"updateAvailable"`
	// URL 是新版的 release 页。
	URL string `json:"url,omitempty"`
	// PublishedAt 是新版发布时间（epoch 秒）。
	PublishedAt int64 `json:"publishedAt,omitempty"`
	// Notes 是新版的发布说明（首几行）。
	Notes string `json:"notes,omitempty"`
	// Error 是检查失败的原因（成功时为空）。
	Error string `json:"error,omitempty"`
}

// handleUpdateCheck 检查有没有新版本。
func (a *Admin) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "只支持 GET / POST"})
		return
	}
	out := a.checkUpdate(r.Context())
	writeJSON(w, http.StatusOK, out)
}

// checkUpdate 查最新 release 并与当前版本比较：官方 API 优先，
// 失败则逐个尝试国内镜像，全部失败才报错（附最后一个原因）。
//
// ⚠️ **必须走代理出口** ——
//
//	用户在管理台配了代理，语义就是"所有出站流量走它"；
//	检查更新却用一个**裸 client**（直连），等于绕过了用户自己的配置 ——
//	NAS 在墙内时它必然连不上，而同一台 NAS 配了代理却是能出去的。
func (a *Admin) checkUpdate(ctx context.Context) updateCheckResponse {
	res := updateCheckResponse{Current: Version}

	ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()

	// ⚠️ **不要用裸 client** —— 它直连，绕过用户配的代理出口。
	//
	//	lane.Transport() 拿的是**当前生效**的共享 transport，
	//	代理开关一改就跟着换；每个源单独限时，
	//	免得一个卡死的镜像把整条链的时间预算吃掉。
	base := lane.Transport()
	for _, endpoint := range updateSources() {
		rel, err := fetchRelease(ctx, base, endpoint)
		if err == nil {
			return applyRelease(res, rel)
		}
	}
	// 面向用户的文案保持一句话；具体失败原因留给服务端日志，不塞进管理台。
	//
	// ⚠️ **要提示代理** —— 国内最常见的原因就是"这台机器出不去"，
	// 而用户在「出口代理」页配过代理却不知道要检查那里。
	res.Error = "暂时连接不上 GitHub，请稍后重试；若已配置出口代理，请确认它连通"
	return res
}

// fetchRelease 从一个端点拉取 latest release JSON。
func fetchRelease(ctx context.Context, base *http.Client, endpoint string) (releaseInfo, error) {
	// 每个源单独限时 —— 一个慢镜像不能把整条链拖死。
	ctx, cancel := context.WithTimeout(ctx, updateAttemptTimeout)
	defer cancel()
	client := *base
	client.Timeout = updateAttemptTimeout
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "free-model-house")

	resp, err := client.Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("%s 返回 HTTP %d", endpoint, resp.StatusCode)
	}
	var rel releaseInfo
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return releaseInfo{}, errors.New("解析响应失败：" + err.Error())
	}
	if rel.Draft || rel.Prerelease {
		return releaseInfo{}, errors.New("没有正式版本可对比")
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return releaseInfo{}, errors.New("响应缺少 tag_name")
	}
	return rel, nil
}

// releaseInfo 是 latest release 接口的关注字段。
type releaseInfo struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
}

// applyRelease 把 release 信息折进检查结果。
func applyRelease(res updateCheckResponse, rel releaseInfo) updateCheckResponse {
	latest := strings.TrimSpace(rel.TagName)
	res.Latest = latest
	res.URL = rel.HTMLURL
	res.Notes = firstLines(rel.Body, 6)
	if t, err := time.Parse(time.RFC3339, rel.PublishedAt); err == nil {
		res.PublishedAt = t.Unix()
	}
	res.UpdateAvailable = newerVersion(latest, Version)
	return res
}

// newerVersion 判断 a 是否比 b 新（按语义化版本的数字段比较）。
//
// ⚠️ **只比数字段** —— `v0.1.4` 与 `0.1.4` 都认；
//
//	`v0.1.4-rc1` 这种预发布标记**不比**（GitHub 的 latest 接口
//	本来就不会返回预发布版）。
func newerVersion(a, b string) bool {
	an := versionParts(a)
	bn := versionParts(b)
	for i := 0; i < 3; i++ {
		if an[i] != bn[i] {
			return an[i] > bn[i]
		}
	}
	return false
}

// versionParts 从版本串里取出 [主, 次, 补丁]。
func versionParts(v string) [3]int {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	var out [3]int
	for i, part := range strings.SplitN(v, ".", 3) {
		if i > 2 {
			break
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			continue
		}
		out[i] = n
	}
	return out
}

// firstLines 取正文的前几行（去掉空行）。
func firstLines(s string, n int) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, n)
	for _, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
		if len(out) >= n {
			break
		}
	}
	return strings.Join(out, "\n")
}
