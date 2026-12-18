package credit

import (
	"testing"
	"time"
)

// TestDailyUsageIncludesAllProviders 验证**每个渠道都出现在汇总里**。
//
// ⚠️ 用户报的现象：「积分额度没有 Qoder 中国版的卡片」。
//
//	根因：DailyUsage 之前只列"有账号的渠道"——
//	渠道是系统提供的，用户没配账号不代表渠道不存在。
//	现在**四个渠道恒定出现**（没账号的 known=false，界面显示"还没有账号"）。
func TestDailyUsageIncludesAllProviders(t *testing.T) {
	m := &Manager{}
	day := creditDay(time.Now())

	// ⚠️ **只给两个渠道配账号** —— 另外两个没账号也必须出现。
	for _, p := range []string{"qoder", "minimax"} {
		acc := storedAccount{
			Account: Account{
				ID:       "id-" + p,
				Provider: p,
				Name:     p,
				Enabled:  true,
				Credits: &Credits{Balances: []Balance{
					{Name: "余额", Remaining: ptr(100.0), Used: ptr(50.0), Unit: "credits"},
				}},
			},
			DailyBaseline: &dailyBaseline{Day: day, Remaining: 110.0},
		}
		m.state.Accounts = append(m.state.Accounts, acc)
	}

	out := m.DailyUsage()
	// 四个渠道，一个不少。
	if len(out) != 4 {
		t.Fatalf("该有 4 个渠道，实际 %d 个", len(out))
	}
	byID := map[string]DailyUsedInfo{}
	for _, o := range out {
		byID[o.Provider] = o
		if o.ProviderName == "" || o.ProviderName == o.Provider {
			t.Errorf("渠道 %s 没有显示名（%q）", o.Provider, o.ProviderName)
		}
	}
	// Qoder 中国版**没有账号也要有卡片**。
	cn, ok := byID["qodercn"]
	if !ok {
		t.Fatal("Qoder 中国版没出现在汇总里")
	}
	if cn.Accounts != 0 {
		t.Fatalf("Qoder 中国版不该有账号，实际 %d", cn.Accounts)
	}
	if cn.Known {
		t.Fatal("没有账号时不该声称已知余额")
	}
	// 配了账号的两个渠道：数据要对。
	q := byID["qoder"]
	if q.UsedToday != 10 {
		t.Fatalf("Qoder 今日消耗该是 110-100=10，实际 %v", q.UsedToday)
	}
	if q.Remaining != 100 {
		t.Fatalf("Qoder 剩余该是 100，实际 %v", q.Remaining)
	}
	// TRAE 同样没账号，但要有卡片。
	if _, ok := byID["trae"]; !ok {
		t.Fatal("TRAE 没出现在汇总里")
	}
}

// TestDailyUsageIgnoresStrayProvider 验证**账号里的 provider 写法不对时不串渠道**。
//
// ⚠️ 历史上 Qoder 中国版的 id 可能被写成 `qoder-cn`（带连字符）。
//
//	那种账号不该让渠道表多出一张卡，也不该被算进 Qoder。
func TestDailyUsageIgnoresStrayProvider(t *testing.T) {
	m := &Manager{}
	m.state.Accounts = append(m.state.Accounts, storedAccount{
		Account: Account{
			ID:       "old",
			Provider: "qoder-cn", // 旧写法
			Name:     "旧账号",
			Enabled:  true,
		},
	})
	out := m.DailyUsage()
	if len(out) != 4 {
		t.Fatalf("渠道表该固定 4 个，实际 %d 个（不该多出 qoder-cn）", len(out))
	}
	for _, o := range out {
		if o.Provider == "qoder-cn" {
			t.Fatal("不该出现 qoder-cn 这张卡")
		}
		if o.Provider == "qoder" && o.Accounts != 0 {
			t.Fatalf("旧写法的账号不该算进 Qoder，实际 %d 个", o.Accounts)
		}
	}
}
