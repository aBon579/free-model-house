package credit

import (
	"errors"
	"testing"
	"time"
)

func TestInferenceCooldownScope(t *testing.T) {
	db, vault := newTestStore(t)
	sealState(t, db, vault, `{"accounts":[{"id":"t1","provider":"trae","name":"TRAE","enabled":true,`+
		`"models":[{"id":"previous","name":"Previous"},{"id":"glm-5.3-flash","name":"GLM-5.3-Flash"}]}],"lastAutoClaim":{}}`)
	m := openManager(t, db, vault)

	m.RecordFailure("t1", "previous", errors.New("套餐不包含这个模型"), time.Minute, false)
	if got := m.Candidates("trae", "previous", ""); len(got) != 0 {
		t.Fatalf("出错模型仍可被选中：%d", len(got))
	}
	if got := m.Candidates("trae", "glm-5.3-flash", ""); len(got) != 1 {
		t.Fatalf("手动切换其他模型被阻断：%d", len(got))
	}
	account := m.Snapshot().Accounts[0]
	if account.CooldownUntil != 0 || account.ModelCooldowns["previous"] <= time.Now().UnixMilli() {
		t.Fatalf("模型级失败不应冻结账号：%+v", account)
	}

	reloaded := openManager(t, db, vault)
	if got := reloaded.Candidates("trae", "previous", ""); len(got) != 0 {
		t.Fatalf("模型冷却没有跨重启保留：%d", len(got))
	}
	reloaded.RecordSuccess("t1", "glm-5.3-flash")
	if got := reloaded.Candidates("trae", "previous", ""); len(got) != 0 {
		t.Fatalf("其他模型成功不应解除原模型冷却：%d", len(got))
	}

	reloaded.RecordFailure("t1", "glm-5.3-flash", errors.New("账号额度用尽"), time.Minute, true)
	if got := reloaded.Candidates("trae", "previous", ""); len(got) != 0 {
		t.Fatalf("账号级冷却应阻断所有模型：%d", len(got))
	}
	if got := reloaded.Candidates("trae", "glm-5.3-flash", ""); len(got) != 0 {
		t.Fatalf("账号级冷却应阻断出错模型：%d", len(got))
	}

	if err := reloaded.Reset("t1"); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Candidates("trae", "previous", ""); len(got) != 1 {
		t.Fatalf("重置后应恢复模型候选：%d", len(got))
	}
	account = reloaded.Snapshot().Accounts[0]
	if account.CooldownUntil != 0 || len(account.ModelCooldowns) != 0 {
		t.Fatalf("重置应解除两套推理冷却：%+v", account)
	}
}
