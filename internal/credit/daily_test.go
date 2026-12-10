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
