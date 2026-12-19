package credit

import (
	"context"
	"time"
)

// **今日消耗** —— 用户自己的额度今天花了多少。
//
// ⚠️ **为什么不能直接用 `Balance.Used`** ——
//
//	`Used` 是上游报的**累计已用**（MiniMax 的 `consumed_amount`），
//	从账号创建那天算起，而且不同渠道的口径五花八门（有的不重置、
//	有的把赠送额度也算进去）。拿它当"今日消耗"经常是错的。
//
// ⚠️ **算法：剩余积分的日差值** ——
//
//	今日消耗 = 今天零点时的剩余积分 − 现在的剩余积分
//
//	每个账号存一个**基线**（今天零点那一刻的剩余积分）。
//	基线带日期：跨天时（日期不同）自动重置成当前剩余，
//	于是"今日消耗"从 0 开始重新累积。
//
//	基线的维护有三条路：
//
//	① **零点跨天** —— Run 的分钟循环发现换了日期就立刻刷一遍余额，
//	   刷新时的 syncDailyBaseline 把新一天第一次看到的剩余记成基准。
//	② **平时刷新** —— 同一天内基线不动，消耗 = 基线 − 当前剩余。
//	③ **领取修正** —— 自动/手动领取会**推高**剩余，
//	   不修正的话这笔领取会被算成"负消耗"再被钳成 0，
//	   把今天真实的花费也一起抹掉。所以领取成功后把增量补进基线。
//
// ⚠️ **基线缺失时今日消耗 = 0** ——
//
//	刚加的账号、刚升级的旧数据，都没有基线。
//	报 0 比报一个假的巨大数字诚实（0 = "从现在起记"）。
//
// ⚠️ **负差值钳成 0** ——
//
//	剩余不降反升（充值、上游补偿）而没有对应的领取记录时，
//	显示 0 比 显示负数合理。

// dailyBaseline 是一个账号的今日消耗基线。
type dailyBaseline struct {
	// Day 是基线所属的日期（UTC+8 的 "2006-01-02"）。
	Day string `json:"day"`
	// Remaining 是基线那一刻的**剩余**积分。
	//
	// ⚠️ 旧版这里存的是"累计已用"（JSON 键 `used`）——
	//   字段改名后旧值解析不出（落到 0），跨天时自然被重置，无需迁移。
	Remaining float64 `json:"remaining"`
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
//
// ⚠️ Provider / ProviderName 由调用方填（渠道表是权威）——
//
//	账号里的 provider 可能是历史遗留写法，不能拿它当显示名。
func providerDaily(accounts []storedAccount, day string) DailyUsedInfo {
	info := DailyUsedInfo{}
	var total, remaining, used float64
	var unit string
	known := false

	for _, a := range accounts {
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
		// 今日消耗 = 基线（零点时的剩余）− 当前剩余。
		if bl := baselineFor(a, day); bl != nil {
			if d := bl.Remaining - r; d > 0 {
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

// syncDailyBaseline 维护账号的今日消耗基线。
//
// ⚠️ **规则** ——
//
//	基线缺失        → 建立（记下当前剩余，今日消耗从 0 开始）
//	基线是今天的    → 保持不动（今日消耗 = 基线 − 当前剩余）
//	基线是昨天的    → 重置成当前剩余（跨天了，今日消耗从 0 开始）
//
// ⚠️ **在余额刷新后调用** ——
//
//	零点跨天时 Run 会立刻刷一遍余额，那时基线被重置成新一天
//	看到的剩余 —— 这就是"每天零点重置"的落地点。
//	平时（同一天）刷新不动基线，消耗才累积得起来。
func (m *Manager) syncDailyBaseline(a *storedAccount, c Credits) {
	_, remaining, _, _, known := sumBalance(&c)
	if !known {
		return
	}
	day := creditDay(time.Now())
	if a.DailyBaseline != nil && a.DailyBaseline.Day == day {
		// 同一天 —— 基线不动。
		return
	}
	// 新的一天（或第一次）：把当前剩余记成基线。
	a.DailyBaseline = &dailyBaseline{Day: day, Remaining: remaining}
}

// adjustBaselineForClaim 把**领取带来的余额增量**补进今日基线。
//
// ⚠️ 为什么要补 —— 今日消耗 = 基线 − 当前剩余，
//
//	领取推高了剩余，不补基线的话今天的花费会被冲掉（差值变负、钳成 0）。
//
// ⚠️ delta 用**领取前后两次余额查询的差**算出来（调用方负责），
//
//	不依赖上游回传"领了多少"，口径永远和剩余一致。
//
// ⚠️ 只在同一天且已有基线时生效 —— 跨天的领取由
//
//	syncDailyBaseline 直接把新剩余记成基线，天然正确。
func adjustBaselineForClaim(a *storedAccount, delta float64, day string) {
	if delta <= 0 || a.DailyBaseline == nil || a.DailyBaseline.Day != day {
		return
	}
	a.DailyBaseline.Remaining += delta
}

// DailyUsage 返回各渠道的今日消耗与剩余积分。
//
// ⚠️ **按渠道分开** —— 不同渠道的额度单位不合并、不换算。
//
// ⚠️ **四个渠道恒定出现** ——
//
//	渠道是系统提供的，用户没配账号不代表渠道不存在。
//	之前只列"有账号的渠道"，于是没登录的那个渠道在首页
//	连卡片都不显示 —— 用户会以为功能里没这个渠道。
//	现在没账号的渠道也给一行（known=false，界面显示"还没有账号"）。
func (m *Manager) DailyUsage() []DailyUsedInfo {
	m.mu.Lock()
	accounts := m.copyLocked().Accounts
	m.mu.Unlock()

	day := creditDay(time.Now())
	byProvider := map[string][]storedAccount{}
	for _, a := range accounts {
		byProvider[a.Provider] = append(byProvider[a.Provider], a)
	}

	out := make([]DailyUsedInfo, 0, len(allProviders()))
	for _, p := range allProviders() {
		info := providerDaily(byProvider[p.ID], day)
		// ⚠️ **显示名以渠道表为准** —— 账号里的 provider 可能是
		//   历史遗留的写法，不能拿它当显示名。
		info.Provider = p.ID
		info.ProviderName = p.Name
		out = append(out, info)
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
