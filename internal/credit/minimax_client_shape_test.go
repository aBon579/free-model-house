package credit

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// ── 客户端凭据形状：能原样吃下去 ──────────────────────────────────
//
// 桌面客户端的令牌文件（auth.json）里，凭据的**过期时间叫 expiresAtMs**
// （毫秒），scope 是**数组**。用户从客户端复制这份文件粘进导入框时，
// 归一必须把它认成能用的凭据 —— 否则过期时间落盘为 0，
// "到期前主动刷新"从不触发，令牌静默过期后所有请求撞 401。
//
// （客户端令牌文件的真实形状，2026-12 实测 MiniMax 桌面客户端 3.1.26：
//
//	{
//	  "schemaVersion": 1,
//	  "records": {
//	    "com.minimax.mcode.oauth.prod.cn\u0000<hash>": {
//	      "accessToken": "mmoat_…",
//	      "refreshToken": "mmort_…",
//	      "tokenType": "Bearer",
//	      "scopes": ["agent.default"],
//	      "audience": "agent-backend",
//	      "expiresAtMs": 1797656303653
//	    }
//	  }
//	}
// )

// 客户端 record 形状的凭据必须被认出来，且过期时间要落到 expiresAt。
func TestMinimaxClientRecordCredentialIsUsable(t *testing.T) {
	expiry := time.Now().Add(time.Hour).UnixMilli()
	record := Credential{
		"accessToken":  "mmoat_client",
		"refreshToken": "mmort_client",
		"tokenType":    "Bearer",
		"scopes":       []any{"agent.default"},
		"expiresAtMs":  float64(expiry),
	}
	normalized := normalizeCredential(record)
	if got := normalized.Text("accessToken"); got != "mmoat_client" {
		t.Fatalf("accessToken 没认出: %q", got)
	}
	if got := normalized.Text("refreshToken"); got != "mmort_client" {
		t.Fatalf("refreshToken 没认出: %q", got)
	}
	if got := Timestamp(normalized["expiresAt"]); got != expiry {
		t.Fatalf("expiresAtMs 别名没生效，expiresAt=%d", got)
	}
}

// 直接走导入：客户端 record 形状导入后，账号必须拿到过期时间。
//
// ⚠️ **过期时间必须取「未来的相对值」** ——
//
//	写成固定时间戳的话，测试跑的时间一旦越过它，
//	适配器的 Validate 就以「凭据已过期」把导入拒掉 ——
//	而且是在**未来**某天才炸（本仓库就踩过：
//	12-19 写的测试，12-20 的 CI 就红了）。
func TestMinimaxImportClientRecordCarriesExpiry(t *testing.T) {
	db, vault := newTestStore(t)
	m := openManager(t, db, vault)
	m.adapters = map[string]Adapter{"minimax": &minimaxAdapter{client: &http.Client{}}}

	expiry := time.Now().Add(time.Hour).UnixMilli()
	_, err := m.Import(context.Background(), []BackupAccount{{
		Provider: "minimax",
		Name:     "客户端号",
		Credential: Credential{
			"accessToken":  "mmoat_client",
			"refreshToken": "mmort_client",
			"expiresAtMs":  float64(expiry),
		},
	}})
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}
	a := m.state.Accounts[0]
	if a.ExpiresAt != expiry {
		t.Fatalf("导入后账号过期时间不对: %d", a.ExpiresAt)
	}
	if a.Credential.Text("accessToken") != "mmoat_client" {
		t.Fatalf("导入后 accessToken 不对: %q", a.Credential.Text("accessToken"))
	}
}
