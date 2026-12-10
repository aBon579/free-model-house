package credit

import (
	"context"
	"testing"
	"time"
)

// 重新登录（"重新登录"按钮）必须**替换**原来那个账号，而不是新增一个。
//
// ⚠️ 有些上游不一定回传稳定的用户标识 ——
//
//	MiniMax Code 的访问令牌实测不是 JWT，解不出 uid。
//	拿不到 uid 时"同一个身份"的判据永远不命中，
//	于是重新登录会**新增**一个账号，而旧的那个还留在池子里 ——
//	用户看到的是"我的号怎么变成两个了"。
//
// 这一档用假适配器跑：真适配器会去拉远端目录，那是**网络**，
// 而这里要验的是**状态机**。

type fakeReloginAdapter struct{}

func (fakeReloginAdapter) StartLogin(context.Context, string) (*Login, error) {
	return nil, nil
}
func (fakeReloginAdapter) PollLogin(context.Context, *Login, string) (Credential, bool, error) {
	return nil, false, nil
}
func (fakeReloginAdapter) Validate(Credential) error { return nil }
func (fakeReloginAdapter) Refresh(_ context.Context, c Credential) (Credential, error) {
	return c, nil
}
func (fakeReloginAdapter) Models(context.Context, Credential) ([]Model, error) {
	return []Model{{ID: "m", Name: "M"}}, nil
}
func (fakeReloginAdapter) Credits(context.Context, Credential) (Credits, error) {
	return Credits{}, nil
}
func (fakeReloginAdapter) Claim(context.Context, Credential, string) (ClaimResult, error) {
	return ClaimResult{}, nil
}
func (fakeReloginAdapter) Prepare(context.Context, Credential, Inference) (Prepared, error) {
	return Prepared{}, nil
}

// reloginManager 起一个只带假适配器的管理器。
func reloginManager(t *testing.T, seed string) *Manager {
	t.Helper()
	db, vault := newTestStore(t)
	sealState(t, db, vault, seed)
	m := openManager(t, db, vault)
	m.adapters["minimax"] = fakeReloginAdapter{}
	return m
}

// pendingJob 造一个"为某个账号重新登录"的登录会话。
func pendingJob(m *Manager, id, provider, targetID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[id] = &loginJob{Login: Login{ID: id, Provider: provider, State: "pending"}, targetID: targetID}
}

// ⚠️ 拿不到稳定 uid 时，重新登录要**替换**原账号。
func TestReLoginReplacesAccountWithoutStableUID(t *testing.T) {
	m := reloginManager(t, `{"accounts":[`+
		`{"id":"m1","provider":"minimax","name":"旧号","enabled":false,"credential":{"accessToken":"old"},"models":[]}],`+
		`"lastAutoClaim":{}}`)
	if got := len(m.Snapshot().Accounts); got != 1 {
		t.Fatalf("种子该有 1 个账号，实际 %d", got)
	}
	pendingJob(m, "job1", "minimax", "m1")
	account, err := m.add(context.Background(), "minimax", "", Credential{"accessToken": "new"}, "job1")
	if err != nil {
		t.Fatalf("重新登录失败：%v", err)
	}
	if account.ID != "m1" {
		t.Fatalf("该沿用原账号 id，实际 %q", account.ID)
	}
	accounts := m.Snapshot().Accounts
	if len(accounts) != 1 {
		t.Fatalf("重新登录不该新增账号，实际有 %d 个：%#v", len(accounts), accounts)
	}
	// ⚠️ 用户之前把这个号停用了 —— 重新登录**不该**偷偷把它启用。
	if accounts[0].Enabled {
		t.Fatal("重新登录不该改回启用状态")
	}
}

// 有稳定 uid 时，重新登录同样要替换同一个账号（不能变成两个）。
func TestReLoginReplacesAccountWithStableUID(t *testing.T) {
	m := reloginManager(t, `{"accounts":[`+
		`{"id":"m1","provider":"minimax","name":"旧号","enabled":true,"uid":"u-1","credential":{"accessToken":"old","uid":"u-1"},"models":[]}],`+
		`"lastAutoClaim":{}}`)
	pendingJob(m, "job1", "minimax", "m1")
	if _, err := m.add(context.Background(), "minimax", "", Credential{"accessToken": "new", "uid": "u-1"}, "job1"); err != nil {
		t.Fatalf("重新登录失败：%v", err)
	}
	accounts := m.Snapshot().Accounts
	if len(accounts) != 1 {
		t.Fatalf("重新登录不该新增账号，实际有 %d 个：%#v", len(accounts), accounts)
	}
	if accounts[0].ID != "m1" {
		t.Fatalf("该沿用原账号 id，实际 %q", accounts[0].ID)
	}
}

// 同一个身份（provider + uid）在**新登录**（没有指定目标账号）时也要合并。
func TestAddMergesSameIdentity(t *testing.T) {
	m := reloginManager(t, `{"accounts":[`+
		`{"id":"m1","provider":"minimax","name":"旧号","enabled":true,"uid":"u-1","credential":{"accessToken":"old","uid":"u-1"},"models":[]}],`+
		`"lastAutoClaim":{}}`)
	if _, err := m.add(context.Background(), "minimax", "", Credential{"accessToken": "new", "uid": "u-1"}, ""); err != nil {
		t.Fatalf("添加失败：%v", err)
	}
	accounts := m.Snapshot().Accounts
	if len(accounts) != 1 {
		t.Fatalf("同一个身份不该新增账号，实际有 %d 个", len(accounts))
	}
	if accounts[0].ID != "m1" {
		t.Fatalf("该沿用原账号 id，实际 %q", accounts[0].ID)
	}
}

// 指向一个**别的渠道**的账号时必须拒绝 —— 否则会把凭据写到错的渠道去。
func TestReLoginRejectsForeignAccount(t *testing.T) {
	m := reloginManager(t, `{"accounts":[`+
		`{"id":"q1","provider":"qoder","name":"Q 号","enabled":true,"credential":{}}],`+
		`"lastAutoClaim":{}}`)
	pendingJob(m, "job1", "minimax", "q1")
	if _, err := m.add(context.Background(), "minimax", "", Credential{"accessToken": "new"}, "job1"); err == nil {
		t.Fatal("给别的渠道的账号重新授权必须被拒绝")
	}
}

// deviceAdapter 是一份"设备码"形状的假适配器：
// 第一次轮询就交出凭据。
type deviceAdapter struct {
	fakeReloginAdapter
	polls int
}

func (d *deviceAdapter) StartLogin(context.Context, string) (*Login, error) {
	return &Login{
		Provider:  "minimax",
		URL:       "https://account.minimax.cn/oauth-authorize?user_code=TEST-CODE",
		State:     "pending",
		Code:      "TEST-CODE",
		ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli(),
		Interval:  1,
		Data:      Credential{"deviceCode": "dc", "codeVerifier": "cv"},
	}, nil
}

func (d *deviceAdapter) PollLogin(context.Context, *Login, string) (Credential, bool, error) {
	d.polls++
	return Credential{"accessToken": "mmoat_live", "refreshToken": "mmort_live"}, true, nil
}

// 整套登录流程：发起 → 框架自己轮询 → 凭据落成账号。
//
// ⚠️ 这一条盯的是**框架**那一侧：发起登录之后**谁**去轮询、
// 轮询到凭据之后**谁**去落盘 —— 中间少一环，页面上就是"登录转圈转到过期"。
func TestManagerLoginPipelineCompletes(t *testing.T) {
	m := reloginManager(t, `{"accounts":[],"lastAutoClaim":{}}`)
	adapter := &deviceAdapter{}
	m.adapters["minimax"] = adapter

	login, err := m.StartLogin(context.Background(), "minimax", "default", "")
	if err != nil {
		t.Fatalf("发起登录失败: %v", err)
	}
	if login.URL == "" || login.Code != "TEST-CODE" {
		t.Fatalf("登录会话没有带上授权链接与用户码: %#v", login)
	}
	// ⚠️ **状态可能是 pending 也可能是 success** ——
	//
	//	StartLogin 内部已经把轮询跑起来了，而这里的假适配器
	//	第一次 PollLogin 就交出凭据。goroutine 抢在 StartLogin
	//	返回之前跑完时，login.State 已经是 "success"。
	//
	//	所以这里**不能**断言状态是 pending —— 那是在赌调度顺序，
	//	在快机器上会随机失败（实测 linux/amd64 与 darwin/arm64 上失败）。
	//	"会话有效"这件事由上面两行（URL + 用户码）保证就够了。
	if login.State != "pending" && login.State != "success" {
		t.Fatalf("登录会话状态不对: %q", login.State)
	}

	// 框架自己会轮询（除 TRAE 那一档，它走手工粘贴回调）。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		accounts := m.Snapshot().Accounts
		if len(accounts) == 1 {
			if accounts[0].Provider != "minimax" {
				t.Fatalf("账号渠道不对: %q", accounts[0].Provider)
			}
			if accounts[0].Hint == "" {
				t.Fatal("账号该有凭据指纹")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("登录流程没有落成账号（轮询了 %d 次）", adapter.polls)
}
