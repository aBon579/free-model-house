package credit

import (
	"context"
	"strings"
	"time"
)

// **今日消耗** —— 用户自己的额度今天花了多少。
//
// ⚠️ **为什么不能直接用 `Balance.Used`** ——
//
//	`Used` 是上游报的**累计已用**（MiniMax 的 `consumed_amount`），
//	从账号创建那天算起。拿它当"今日消耗"会把过去所有消耗都算到今天头上。
//
// ⚠️ **正确算法：累计已用的日差值** ——
//
//	今日消耗 = 今天的累计已用 − 今天零点时的累计已用
//
//	所以每个账号要存一个**基线**（今天零点那一刻的累计已用）。
//	基线带日期：跨天时（日期不同）自动重置成当前累计已用，
//	于是"今日消耗"从 0 开始重新累积。
//
// ⚠️ **基线缺失时今日消耗 = 0** ——
//
//	刚加的账号、刚升级的旧数据，都没有基线。
//	报 0 比报一个假的巨大数字诚实（0 = "从现在起记"）。

// dailyBaseline 是一个账号的今日消耗基线。
type dailyBaseline struct {
	// Day 是基线所属的日期（UTC+8 的 "2006-01-02"）。
	Day string `json:"day"`
	// Used 是基线那一刻的**累计**已用量。
	Used float64 `json:"used"`
}

// DailyUsedInfo 是一个渠道的今日消耗与剩余积分。
type DailyUsedInfo struct {
	// Provider 是渠道 id（qoder / qoder-cn / trae / minimax）。
	Provider string `json:"provider"`
	// ProviderName 是渠道名（显示用）。
	ProviderName string `json:"providerName"`
	// UsedToday 是今日消耗（单位与 Remaining 一致）。
	UsedToday float64 `json:"usedToday"`
	// Remaining 是剩余积分（各包剩余之和）。
	Remaining float64 `json:"remaining"`
	// Total 是总额（上游报得出才有）。
	Total float64 `json:"total"`
	// Unit 是单位（points / credits …）。
	Unit string `json:"unit"`
	// Accounts 是这个渠道下的账号数。
	Accounts int `json:"accounts"`
	// EnabledAccounts 是其中启用的账号数。
	EnabledAccounts int `json:"enabledAccounts"`
	// Known 是"这个渠道有可算的余额数据"吗。
	//
	// ⚠️ false = 上游没给余额（没配账号 / 查询失败）——
	//   页面要显示"未知"而不是 0。
	Known bool `json:"known"`
}

// creditDay 返回当前日期（UTC+8）。
//
// ⚠️ **为什么固定 UTC+8** ——
//
//	签到时刻、每日领取都按 UTC+8 结算（见 AutoClaimAt 的定义）。
//	"今天"必须跟"领取日"用同一个时区，否则凌晨那一小时会算错天。
func creditDay(t time.Time) string {
	return t.In(time.FixedZone("UTC+8", 8*3600)).Format("2006-01-02")
}

// sumBalance 把一个账号的余额包汇总成 (总额, 剩余, 累计已用, 单位)。
//
// ⚠️ **单位不同不能相加** —— 不同渠道的"1,000"不是一种东西。
//
//	这里只在**同一个渠道内**汇总；跨渠道在调用方分开呈现。
func sumBalance(c *Credits) (total, remaining, used float64, unit string, known bool) {
	if c == nil || len(c.Balances) == 0 {
		return 0, 0, 0, "", false
	}
	known = true
	for i, b := range c.Balances {
		if b.Total != nil {
			total += *b.Total
		}
		if b.Remaining != nil {
			remaining += *b.Remaining
		}
		if b.Used != nil {
			used += *b.Used
		}
		if i == 0 && b.Unit != "" {
			unit = b.Unit
		}
	}
	return
}

// baselineFor 取账号的今日基线；没有或过期就返回 nil。
func baselineFor(a storedAccount, day string) *dailyBaseline {
	if a.DailyBaseline == nil {
		return nil
	}
	if a.DailyBaseline.Day != day {
		return nil
	}
	return a.DailyBaseline
}

// providerDaily 汇总一个渠道下所有账号的今日消耗与剩余积分。
func providerDaily(accounts []storedAccount, day string) DailyUsedInfo {
	info := DailyUsedInfo{Provider: "", ProviderName: ""}
	var total, remaining, used float64
	var unit string
	known := false

	for _, a := range accounts {
		if info.Provider == "" {
			info.Provider = a.Provider
			info.ProviderName = providerName(a.Provider)
		}
		info.Accounts++
		if a.Enabled {
			info.EnabledAccounts++
		}
		t, r, u, un, k := sumBalance(a.Credits)
		if !k {
			continue
		}
		known = true
		total += t
		remaining += r
		used += u
		if unit == "" {
			unit = un
		}
		// 今日消耗 = 累计已用 − 基线。
		if bl := baselineFor(a, day); bl != nil {
			if d := used - bl.Used; d > 0 {
				info.UsedToday += d
			}
		}
	}
	info.Total = total
	info.Remaining = remaining
	info.Unit = unit
	info.Known = known
	return info
}

// providerName 给渠道 id 一个显示名。
//
// ⚠️ **id 必须与 Credit.tsx 的 channels 对齐** ——
//
//	Qoder 中国版的 id 是 `qodercn`（无连字符），写成 `qoder-cn`
//	会让中国版在首页显示成 id 原文。
func providerName(id string) string {
	switch strings.ToLower(id) {
	case "qoder":
		return "Qoder"
	case "qodercn":
		return "Qoder 中国版"
	case "trae":
		return "TRAE"
	case "minimax":
		return "MiniMax Code"
	default:
		return id
	}
}

// syncDailyBaseline 维护账号的今日消耗基线。
//
// ⚠️ **规则** ——
//
//	基线缺失        → 建立（记下当前累计已用，今日消耗从 0 开始）
//	基线是今天的    → 保持不动（今日消耗 = 当前累计 − 基线）
//	基线是昨天的    → 重置成当前累计（跨天了，今日消耗从 0 开始）
//
// ⚠️ **只在这个账号的余额被刷新时调用** ——
//
//	基线的意义是"今天零点那一刻的累计值"，而余额只在刷新时才更新。
//	不在刷新时维护，基线会和实际余额对不上。
func (m *Manager) syncDailyBaseline(a *storedAccount, c Credits) {
	_, _, used, _, known := sumBalance(&c)
	if !known {
		return
	}
	day := creditDay(time.Now())
	if a.DailyBaseline != nil && a.DailyBaseline.Day == day {
		// 同一天 —— 基线不动。
		return
	}
	// 新的一天（或第一次）：把当前累计已用记成基线。
	a.DailyBaseline = &dailyBaseline{Day: day, Used: used}
}

// DailyUsage 返回各渠道的今日消耗与剩余积分。
//
// ⚠️ **按渠道分开** —— 不同渠道的额度单位不合并、不换算。
func (m *Manager) DailyUsage() []DailyUsedInfo {
	m.mu.Lock()
	accounts := m.copyLocked().Accounts
	m.mu.Unlock()

	day := creditDay(time.Now())
	byProvider := map[string][]storedAccount{}
	var order []string
	for _, a := range accounts {
		if _, seen := byProvider[a.Provider]; !seen {
			order = append(order, a.Provider)
		}
		byProvider[a.Provider] = append(byProvider[a.Provider], a)
	}
	out := make([]DailyUsedInfo, 0, len(order))
	for _, p := range order {
		out = append(out, providerDaily(byProvider[p], day))
	}
	return out
}

// RefreshBalancesNow 立刻刷新所有启用账号的余额。
//
// ⚠️ **给"打开首页时刷新一次"用** ——
//
//	后台每 10 分钟刷一次，但用户可能刚在别处用掉了积分、
//	回来看首页却还是旧的数字。打开首页时立刻查一次，
//	数字才跟得上他的直觉。
//
// ⚠️ **同步执行** —— 调用方（HTTP handler）要等它返回，
//
//	这样前端拿到响应时余额已经是新的。
//
// ⚠️ **不产生推理请求、不消耗额度** —— 只是查余额。
func (m *Manager) RefreshBalancesNow(ctx context.Context) {
	m.refreshBalances(ctx)
}
