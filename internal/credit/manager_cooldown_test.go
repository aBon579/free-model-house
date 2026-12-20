package credit

import (
	"errors"
	"testing"
)

// 本地推理冷却已废除：失败只把上游判决记到账号错误字段上，
// 候选挑选不再读冷却字段 —— 上游拒绝才是唯一的判决。
// 遗留字段（旧版本写入数据库的冷却值）不许拦截候选，
// 并由 RecordSuccess / Reset 清掉。
func TestFailureRecordsErrorWithoutBlocking(t *testing.T) {
	db, vault := newTestStore(t)
	// cooldownUntil / modelCooldowns 模拟旧版本遗留的、尚未到期的冷却值。
	sealState(t, db, vault, `{"accounts":[{"id":"t1","provider":"trae","name":"TRAE","enabled":true,`+
		`"models":[{"id":"glm-5.3-flash","name":"GLM-5.3-Flash"}],`+
		`"cooldownUntil":4102444800000,"modelCooldowns":{"previous":4102444800000}}],"lastAutoClaim":{}}`)
	m := openManager(t, db, vault)

	if got := m.Candidates("trae", "glm-5.3-flash", ""); len(got) != 1 {
		t.Fatalf("遗留冷却值不应拦截候选：%d", len(got))
	}

	m.RecordFailure("t1", "glm-5.3-flash", errors.New("额度用尽"))
	if got := m.Candidates("trae", "glm-5.3-flash", ""); len(got) != 1 {
		t.Fatalf("失败不应本地拦截候选：%d", len(got))
	}
	if got := m.Snapshot().Accounts[0].Error; got != "额度用尽" {
		t.Fatalf("失败应记进账号错误字段：%q", got)
	}

	m.RecordSuccess("t1", "glm-5.3-flash")
	a := m.Snapshot().Accounts[0]
	if a.Error != "" || a.CooldownUntil != 0 || len(a.ModelCooldowns) != 0 {
		t.Fatalf("成功应清掉错误与遗留冷却：%+v", a)
	}
}
