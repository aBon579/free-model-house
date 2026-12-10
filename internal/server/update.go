package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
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

// updateCheckTimeout 是查询 GitHub 的超时。
//
// ⚠️ **要给足** —— 用户在 NAS 上，出口可能绕了节点，
//
//	慢的时候十几秒也不算异常。
const updateCheckTimeout = 15 * time.Second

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

// checkUpdate 查 GitHub 的最新 release 并与当前版本比较。
func (a *Admin) checkUpdate(ctx context.Context) updateCheckResponse {
	res := updateCheckResponse{Current: Version}

	ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.github.com/repos/"+updateRepo+"/releases/latest", nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "free-model-house")

	client := &http.Client{Timeout: updateCheckTimeout}
	resp, err := client.Do(req)
	if err != nil {
		res.Error = "连不上 GitHub：" + err.Error()
		return res
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		res.Error = fmt.Sprintf("GitHub 返回 HTTP %d", resp.StatusCode)
		return res
	}

	var rel struct {
		TagName     string `json:"tag_name"`
		HTMLURL     string `json:"html_url"`
		Body        string `json:"body"`
		PublishedAt string `json:"published_at"`
		Draft       bool   `json:"draft"`
		Prerelease  bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		res.Error = "解析 GitHub 响应失败：" + err.Error()
		return res
	}
	if rel.Draft || rel.Prerelease {
		res.Error = "没有正式版本可对比"
		return res
	}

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
