package credit

import (
	"testing"
	"time"
)

// TestSumBalance 验证余额汇总：总额 / 剩余 / 累计已用。
func TestSumBalance(t *testing.T) {
	total, remaining, used, unit, known := sumBalance(&Credits{
		Balances: []Balance{
			{Name: "包 A", Total: ptr(100.0), Remaining: ptr(60.0), Used: ptr(40.0), Unit: "points"},
			{Name: "包 B", Total: ptr(50.0), Remaining: ptr(45.0), Used: ptr(5.0), Unit: "points"},
		},
	})
	if !known {
		t.Fatal("有余额就该是 known")
	}
	if total != 150 || remaining != 105 || used != 45 {
		t.Fatalf("汇总不对: total=%v remaining=%v used=%v", total, remaining, used)
	}
	if unit != "points" {
		t.Fatalf("单位不对: %q", unit)
	}

	// 没有余额 → 未知（不是 0）。
	_, _, _, _, known = sumBalance(&Credits{})
	if known {
		t.Fatal("没有余额该是 unknown")
	}
	_, _, _, _, known = sumBalance(nil)
	if known {
		t.Fatal("nil 余额该是 unknown")
	}
}

// TestDailyUsedIsDeltaFromBaseline 验证**今日消耗 = 累计已用 − 基线**。
//
// ⚠️ 上游只报**累计**已用，直接拿来当"今日消耗"会把过去所有消耗都算进来。
func TestDailyUsedIsDeltaFromBaseline(t *testing.T) {
	day := creditDay(time.Now())
	accounts := []storedAccount{
		{
			Account: Account{
				Provider: "minimax",
				Enabled:  true,
				Credits: &Credits{Balances: []Balance{
					{Name: "积分", Remaining: ptr(700.0), Used: ptr(300.0), Unit: "points"},
				}},
			},
			DailyBaseline: &dailyBaseline{Day: day, Used: 250.0},
		},
	}
	info := providerDaily(accounts, day)
	if info.UsedToday != 50 {
		t.Fatalf("今日消耗该是 300-250=50，实际 %v", info.UsedToday)
	}
	if info.Remaining != 700 {
		t.Fatalf("剩余该是 700，实际 %v", info.Remaining)
	}
	if info.Provider != "minimax" || info.ProviderName != "MiniMax Code" {
		t.Fatalf("渠道不对: %q / %q", info.Provider, info.ProviderName)
	}
	if info.Accounts != 1 || info.EnabledAccounts != 1 {
		t.Fatalf("账号数不对: %d / %d", info.Accounts, info.EnabledAccounts)
	}
}

// TestDailyUsedWithoutBaselineIsZero 验证**没有基线时今日消耗 = 0**。
//
// ⚠️ 刚加的账号没有基线 —— 报 0 比报一个假的巨大数字诚实。
func TestDailyUsedWithoutBaselineIsZero(t *testing.T) {
	day := creditDay(time.Now())
	accounts := []storedAccount{
		{
			Account: Account{
				Provider: "minimax",
				Credits: &Credits{Balances: []Balance{
					{Name: "积分", Remaining: ptr(700.0), Used: ptr(300.0), Unit: "points"},
				}},
			},
		},
	}
	info := providerDaily(accounts, day)
	if info.UsedToday != 0 {
		t.Fatalf("没有基线时今日消耗该是 0，实际 %v", info.UsedToday)
	}
}

// TestDailyUsedBaselineFromYesterdayIsIgnored 验证**跨天时基线失效**。
//
// ⚠️ 昨天的基线不能拿来算今天的消耗 —— 那样会把昨天的消耗算进今天。
func TestDailyUsedBaselineFromYesterdayIsIgnored(t *testing.T) {
	today := creditDay(time.Now())
	yesterday := creditDay(time.Now().AddDate(0, 0, -1))
	accounts := []storedAccount{
		{
			Account: Account{
				Provider: "minimax",
				Credits: &Credits{Balances: []Balance{
					{Name: "积分", Remaining: ptr(700.0), Used: ptr(300.0), Unit: "points"},
				}},
			},
			DailyBaseline: &dailyBaseline{Day: yesterday, Used: 100.0},
		},
	}
	info := providerDaily(accounts, today)
	if info.UsedToday != 0 {
		t.Fatalf("跨天的基线该被忽略，今日消耗该是 0，实际 %v", info.UsedToday)
	}
}

// TestDailyUsedResetsNextDay 验证**今日消耗第二天清零**。
//
// ⚠️ 完整走一遍真实流程：
//
//	今天第一次刷新余额 → 建基线（累计 100，今日消耗 0）
//	今天消耗到累计 150        → 今日消耗 50
//	跨天（第二天）刷新余额     → 基线重置为 150，今日消耗归零
//	第二天又消耗到累计 180     → 今日消耗 30（只算第二天的）
//
// 这是"只记录当天消耗"的核心保证。
func TestDailyUsedResetsNextDay(t *testing.T) {
	m := &Manager{}
	today := creditDay(time.Now())
	yesterday := creditDay(time.Now().AddDate(0, 0, -1))
	_ = yesterday

	a := storedAccount{}

	// ① 今天第一次刷新：累计已用 100 → 建基线。
	m.syncDailyBaseline(&a, Credits{Balances: []Balance{
		{Name: "积分", Used: ptr(100.0), Unit: "points"},
	}})
	if a.DailyBaseline == nil || a.DailyBaseline.Day != today {
		t.Fatalf("该建立今天的基线: %+v", a.DailyBaseline)
	}

	// ② 今天消耗到 150：基线不动，今日消耗 = 50。
	a.Credits = &Credits{Balances: []Balance{
		{Name: "积分", Remaining: ptr(850.0), Used: ptr(150.0), Unit: "points"},
	}}
	m.syncDailyBaseline(&a, *a.Credits)
	accounts := []storedAccount{a}
	info := providerDaily(accounts, today)
	if info.UsedToday != 50 {
		t.Fatalf("今日消耗该是 150-100=50，实际 %v", info.UsedToday)
	}

	// ③ 跨天：基线的日期是昨天 → 今日消耗为 0（不把昨天的算进今天）。
	a.DailyBaseline.Day = yesterday
	accounts = []storedAccount{a}
	info = providerDaily(accounts, today)
	if info.UsedToday != 0 {
		t.Fatalf("跨天后今日消耗该清零，实际 %v", info.UsedToday)
	}

	// ④ 第二天第一次刷新余额：基线重置成当前累计（150）。
	m.syncDailyBaseline(&a, *a.Credits)
	if a.DailyBaseline.Day != today || a.DailyBaseline.Used != 150 {
		t.Fatalf("跨天后该把基线重置成当前累计: %+v", a.DailyBaseline)
	}
	accounts = []storedAccount{a}
	info = providerDaily(accounts, today)
	if info.UsedToday != 0 {
		t.Fatalf("跨天后重新起算，今日消耗该是 0，实际 %v", info.UsedToday)
	}

	// ⑤ 第二天又消耗到 180：今日消耗 = 30（只算第二天的）。
	a.Credits = &Credits{Balances: []Balance{
		{Name: "积分", Remaining: ptr(820.0), Used: ptr(180.0), Unit: "points"},
	}}
	m.syncDailyBaseline(&a, *a.Credits)
	accounts = []storedAccount{a}
	info = providerDaily(accounts, today)
	if info.UsedToday != 30 {
		t.Fatalf("第二天今日消耗该是 180-150=30，实际 %v", info.UsedToday)
	}
}

// TestDailyUsedStaleBaselineWithoutRefresh 验证**跨天但没刷新余额**时今日消耗为 0。
//
// ⚠️ 这个边界很重要 ——
//
//	网关重启、上游挂了、账号被停用 —— 都可能让"跨天后一次余额都没刷新"。
//	这时基线还停在昨天，但**今天的消耗确实已经发生了**。
//
//	显示 0 是诚实的（"从现在起重新记"），
//	下一次余额刷新会把基线重置，消耗从那时开始累积。
func TestDailyUsedStaleBaselineWithoutRefresh(t *testing.T) {
	today := creditDay(time.Now())
	accounts := []storedAccount{
		{
			Account: Account{
				Provider: "minimax",
				Credits: &Credits{Balances: []Balance{
					{Name: "积分", Remaining: ptr(500.0), Used: ptr(500.0), Unit: "points"},
				}},
			},
			// 基线是昨天的，且**没有**跨天后的刷新。
			DailyBaseline: &dailyBaseline{Day: "2000-01-01", Used: 400.0},
		},
	}
	info := providerDaily(accounts, today)
	if info.UsedToday != 0 {
		t.Fatalf("过期的基线该被忽略，今日消耗该是 0，实际 %v", info.UsedToday)
	}
	// 剩余积分照常显示 —— 那是当前真值。
	if info.Remaining != 500 {
		t.Fatalf("剩余该是 500，实际 %v", info.Remaining)
	}
}

// TestDailyUsedIncludesDisabledAccounts 验证**停用的账号也算进渠道汇总**。
//
// ⚠️ 停用只影响"能不能调用"，不影响"额度花了多少" ——
//
//	停用前消耗掉的积分仍然是那个渠道消耗的。
func TestDailyUsedIncludesDisabledAccounts(t *testing.T) {
	today := creditDay(time.Now())
	accounts := []storedAccount{
		{
			Account: Account{
				Provider: "minimax",
				Enabled:  false,
				Credits: &Credits{Balances: []Balance{
					{Name: "积分", Remaining: ptr(400.0), Used: ptr(600.0), Unit: "points"},
				}},
			},
			DailyBaseline: &dailyBaseline{Day: today, Used: 550.0},
		},
	}
	info := providerDaily(accounts, today)
	if info.UsedToday != 50 {
		t.Fatalf("停用账号的消耗也要算，今日消耗该是 50，实际 %v", info.UsedToday)
	}
	if info.Accounts != 1 || info.EnabledAccounts != 0 {
		t.Fatalf("账号数不对: %d / %d", info.Accounts, info.EnabledAccounts)
	}
}

// TestSyncDailyBaseline 验证基线的建立与保持。
func TestSyncDailyBaseline(t *testing.T) {
	m := &Manager{}
	today := creditDay(time.Now())

	// ① 第一次：建立基线。
	a := storedAccount{}
	m.syncDailyBaseline(&a, Credits{Balances: []Balance{
		{Name: "积分", Used: ptr(100.0), Unit: "points"},
	}})
	if a.DailyBaseline == nil {
		t.Fatal("第一次该建立基线")
	}
	if a.DailyBaseline.Used != 100 || a.DailyBaseline.Day != today {
		t.Fatalf("基线不对: %+v", a.DailyBaseline)
	}

	// ② 同一天再刷新：基线不动（否则今日消耗永远是 0）。
	m.syncDailyBaseline(&a, Credits{Balances: []Balance{
		{Name: "积分", Used: ptr(160.0), Unit: "points"},
	}})
	if a.DailyBaseline.Used != 100 {
		t.Fatalf("同一天的基线不该被改，实际 %v", a.DailyBaseline.Used)
	}

	// ③ 跨天：重置成当前累计。
	a.DailyBaseline.Day = creditDay(time.Now().AddDate(0, 0, -1))
	m.syncDailyBaseline(&a, Credits{Balances: []Balance{
		{Name: "积分", Used: ptr(300.0), Unit: "points"},
	}})
	if a.DailyBaseline.Used != 300 || a.DailyBaseline.Day != today {
		t.Fatalf("跨天该重置基线，实际 %+v", a.DailyBaseline)
	}
}

// TestCreditDayIsUTCPlus8 验证"今天"按 UTC+8 算。
//
// ⚠️ 签到时刻也按 UTC+8 —— 两者必须同一个时区，
//
//	否则凌晨那一小时会算错天。
func TestCreditDayIsUTCPlus8(t *testing.T) {
	// UTC 的 2026-01-01 16:30 = UTC+8 的 2026-01-02 00:30。
	utc := time.Date(2026, 1, 1, 16, 30, 0, 0, time.UTC)
	if got := creditDay(utc); got != "2026-01-02" {
		t.Fatalf("UTC+8 的日期该是 2026-01-02，实际 %q", got)
	}
	// UTC 的 2026-01-01 15:30 = UTC+8 的 2026-01-01 23:30。
	utc2 := time.Date(2026, 1, 1, 15, 30, 0, 0, time.UTC)
	if got := creditDay(utc2); got != "2026-01-01" {
		t.Fatalf("UTC+8 的日期该是 2026-01-01，实际 %q", got)
	}
}

func ptr[T any](v T) *T { return &v }
