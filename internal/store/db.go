package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	// ⚠️ 纯 Go 的 SQLite 驱动 —— 能进 scratch 镜像。
	// mattn/go-sqlite3 需要 CGO，会破坏静态编译。
	// ⚠️ 用 ncruces（SQLite 编译成 WASM）而不是 modernc.org/sqlite：
	//   modernc 是把 C 转译成 Go，**依赖树 292 MB / 5000+ 文件** ——
	//   构建时要下载 360 MB，在 NAS 上能卡十几分钟。
	//   ncruces 只有 **20 MB**，性能实测持平。
	// ⚠️ **不要**再 import `.../embed` —— 那个包已废弃，
	//   import 它会在启动时打一行警告到 stderr。
	_ "github.com/ncruces/go-sqlite3/driver"

	"github.com/aBon579/free-model-house/internal/lane"
)

// 本文件是**持久化**层。
// 用 SQLite（纯 Go 的 ncruces/go-sqlite3 —— 能进 scratch 镜像，
// 而 mattn/go-sqlite3 需要 CGO，不行）。
// 存什么：
//	settings   键值设置（本机 Key、LAN Key、开关…）
//	secrets    密封的上游凭据
//	sessions   seed → 上游 session id 的稳定映射
//	throttle   限流账本
//	probes     探测结论
//	usage      用量明细与按天聚合
// ⚠️ **只存元数据，不存提示词与回答**（隐私）。

// DB 是持久化句柄。
type DB struct {
	db *sql.DB
	// mu 保护迁移。
	mu   sync.Mutex
	path string
}

// Open 打开（或创建）数据库。
func Open(dataDir string) (*DB, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "fmh.db")
	// ⚠️ WAL 模式：读写并发更好，NAS 上也更不容易卡。
	// ⚠️ DSN 有两处跟 modernc 不同：
	//   ① 必须带 `file:` 前缀 —— ncruces 用 URI 模式解析查询参数。
	//   ② 驱动名是 "sqlite3"（modernc 叫 "sqlite"）。
	//     ncruces 可以用 -ldflags 改名，但没必要。
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite 不适合高并发写 —— 限制连接数。
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	d := &DB{db: db, path: path}
	if err := d.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

// Close 关闭数据库。
func (d *DB) Close() error { return d.db.Close() }

// OpenMemory 打开一个**内存数据库**并跑真实迁移。
//
// ⚠️ 只给测试用 —— 进程退出数据就没了。
//
//	它的存在是为了让「迁移 + 用量聚合」这类逻辑能在**没有可写文件系统**
//	的环境里被真实覆盖（本机 Windows 虚拟盘上的文件型 SQLite 不落盘）。
func OpenMemory() (*DB, error) {
	raw, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, err
	}
	// ⚠️ 必须单连接 —— 否则 database/sql 为每个连接开一个独立的
	//    `:memory:` 数据库，表就"时有时无"。
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)
	d := &DB{db: raw, path: ":memory:"}
	if err := d.migrate(); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return d, nil
}

// Path 返回数据库文件路径。
func (d *DB) Path() string { return d.path }

// migrate 建表。
// ⚠️ 用 `CREATE TABLE IF NOT EXISTS` —— 迁移是**幂等**的，
// 所以启动时无条件跑一遍就行，不需要版本号。
func (d *DB) migrate() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	stmts := []string{
		// 键值设置。
		`CREATE TABLE IF NOT EXISTS settings (
			key        TEXT PRIMARY KEY,
			value      TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		// 密封的上游凭据。
		// ⚠️ 存的是**密文**，明文只在内存里存在。
		`CREATE TABLE IF NOT EXISTS secrets (
			name       TEXT PRIMARY KEY,
			sealed     TEXT NOT NULL,
			hint       TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		)`,
		// 上游 session 映射。
		// ⚠️ 必须持久化 —— 重启后复用同一个 session，
		// prompt cache 才不会每次冷启动。
		`CREATE TABLE IF NOT EXISTS sessions (
			seed       TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		// 限流账本。
		`CREATE TABLE IF NOT EXISTS throttle (
			model          TEXT PRIMARY KEY,
			throttled_at   INTEGER NOT NULL DEFAULT 0,
			cooldown_until INTEGER NOT NULL DEFAULT 0,
			last_ok        INTEGER NOT NULL DEFAULT 0,
			episodes       TEXT NOT NULL DEFAULT '[]'
		)`,
		// 探测结论。
		`CREATE TABLE IF NOT EXISTS probes (
			model     TEXT PRIMARY KEY,
			state     TEXT NOT NULL,
			detail    TEXT NOT NULL DEFAULT '',
			latency   INTEGER NOT NULL DEFAULT 0,
			ttft      INTEGER NOT NULL DEFAULT 0,
			probed_at INTEGER NOT NULL
		)`,
		// 用量明细（每行一个物理请求）。
		`CREATE TABLE IF NOT EXISTS usage (
			id            INTEGER PRIMARY KEY AUTOINCREMENT,
			at            INTEGER NOT NULL,
			day           TEXT NOT NULL,
			lane          TEXT NOT NULL DEFAULT '',
			model         TEXT NOT NULL DEFAULT '',
			actual_model  TEXT NOT NULL DEFAULT '',
			client        TEXT NOT NULL DEFAULT '',
			key_label     TEXT NOT NULL DEFAULT '',
			requests      INTEGER NOT NULL DEFAULT 1,
			turns         INTEGER NOT NULL DEFAULT 0,
			attempts      INTEGER NOT NULL DEFAULT 1,
			input_tokens  INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			reasoning_tokens INTEGER NOT NULL DEFAULT 0,
			failed        INTEGER NOT NULL DEFAULT 0,
			recovered     INTEGER NOT NULL DEFAULT 0,
			cost_usd      REAL NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS usage_day ON usage(day)`,
		`CREATE INDEX IF NOT EXISTS usage_model ON usage(model)`,
		// 用量按天聚合（快查）。
		`CREATE TABLE IF NOT EXISTS usage_daily (
			day            TEXT PRIMARY KEY,
			requests       INTEGER NOT NULL DEFAULT 0,
			turns          INTEGER NOT NULL DEFAULT 0,
			attempts       INTEGER NOT NULL DEFAULT 0,
			input_tokens   INTEGER NOT NULL DEFAULT 0,
			output_tokens  INTEGER NOT NULL DEFAULT 0,
			failed         INTEGER NOT NULL DEFAULT 0,
			cost_usd       REAL NOT NULL DEFAULT 0
		)`,
		// 模型开关（用户禁用了哪些模型）。
		`CREATE TABLE IF NOT EXISTS model_toggles (
			model   TEXT PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 1
		)`,
		// ⚠️ **多把调用 Key** —— 之前只有一把 `lan_key`（存在 settings 表）。
		//
		// 需求是"不一样的设备用不一样的 Key"：
		//   - 每把 Key 一个命名标签（≤6 字），认得出是哪台设备
		//   - 每把 Key 独立的档位（light / standard / deep）
		//   - 每把 Key 独立的启停（收走某台设备的权限不用动别的）
		//
		// ⚠️ **限流模型** —— 两层：
		//
		//	网关级（gateway_tier，settings 表）：off / light / standard / deep
		//	  off           = 不做网关级限制 → 各 Key 按自己的 tier 限
		//	  light/deep/…  = 所有 Key **强制跟随**，单 Key 档位锁定
		//	单 Key 级（本表 tier 列）：light / standard / deep
		//	  只在网关级为 off 时生效；
		//	  锁定期间**设置保留**，网关级回 off 后自动恢复生效。
		//
		// ⚠️ **id 是公开的**（前端要拿着它改标签/档位/删除），
		//   key 本体才是凭据 —— 两者分开。
		`CREATE TABLE IF NOT EXISTS api_keys (
			id         TEXT PRIMARY KEY,
			key        TEXT NOT NULL UNIQUE,
			label      TEXT NOT NULL DEFAULT '',
			tier       TEXT NOT NULL DEFAULT 'deep',
			enabled    INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		)`,
		// ⚠️ **运行日志** —— 按类目记录，界面上可按类目开关。
		//   关掉某个类目后**不再写入**新日志；历史数据保留在表里，
		//   但日志页不再显示（见 server 层的过滤逻辑）。
		`CREATE TABLE IF NOT EXISTS logs (
			id       INTEGER PRIMARY KEY AUTOINCREMENT,
			at       INTEGER NOT NULL,
			category TEXT NOT NULL,
			message  TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS logs_at ON logs(at)`,
		`CREATE INDEX IF NOT EXISTS logs_category ON logs(category)`,
	}
	for _, stmt := range stmts {
		if _, err := d.db.Exec(stmt); err != nil {
			return fmt.Errorf("建表失败: %w", err)
		}
	}

	// ⚠️ **加列** ——
	// `CREATE TABLE IF NOT EXISTS` **不会**给已存在的表加新列，
	// 所以老数据库必须显式 `ALTER TABLE ADD COLUMN`。
	// ⚠️ 加列在 SQLite 里**不幂等** —— 重复加会报 `duplicate column name: xxx`，
	//   所以这里把"列已存在"**当成功**处理。
	//   不用 `PRAGMA table_info` 先查一遍：那要多一次查询，
	//   而错误信息本身已经够明确（匹配两种措辞，不同 SQLite 版本不一样）。
	// ⚠️ 为什么用 REAL 而不是 INTEGER：
	//   钱不能只按整数记 —— 一次免费调用可能是 $0.0000043。
	for _, col := range []struct {
		table string
		name  string
		def   string
	}{
		{"usage", "cost_usd", "REAL NOT NULL DEFAULT 0"},
		{"usage_daily", "cost_usd", "REAL NOT NULL DEFAULT 0"},
		// ⚠️ **key_label** 是这次调用用的那把 FMH 调用 Key 的**标签**
		//   （Key Hub 里给 Key 起的名字，比如「主 Key」）。
		//   老数据没有这一列 —— 默认空串，界面上显示「—」。
		{"usage", "key_label", "TEXT NOT NULL DEFAULT ''"},
		// ⚠️ **key_id / key_hint** —— 标签不是唯一标识：
		//   两把 Key 可以同名，也可以都不起名字。
		//   只按标签聚合会把它们的用量混成一行（看起来像"全都记在主 Key 上"）。
		//   按 key_id 分组才是"跟着实际命中的那把 Key"。
		{"usage", "key_id", "TEXT NOT NULL DEFAULT ''"},
		{"usage", "key_hint", "TEXT NOT NULL DEFAULT ''"},
	} {
		_, err := d.db.Exec(fmt.Sprintf(
			`ALTER TABLE %s ADD COLUMN %s %s`, col.table, col.name, col.def))
		if err != nil && !isDuplicateColumn(err) {
			return fmt.Errorf("加列失败 %s.%s: %w", col.table, col.name, err)
		}
	}
	return nil
}

// isDuplicateColumn 判断错误是不是"列已存在"。
// ⚠️ 不同 SQLite 版本的措辞不一样：
//
//	"duplicate column name: xxx"
//	"column xxx already exists"
func isDuplicateColumn(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") ||
		strings.Contains(msg, "already exists")
}

// GetSetting 读一个设置。
func (d *DB) GetSetting(key string) (string, bool, error) {
	var value string
	err := d.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// SetSetting 写一个设置。
func (d *DB) SetSetting(key, value string) error {
	_, err := d.db.Exec(
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, time.Now().UnixMilli())
	return err
}

// GetBool 读一个布尔设置。
func (d *DB) GetBool(key string, fallback bool) bool {
	v, ok, err := d.GetSetting(key)
	if err != nil || !ok {
		return fallback
	}
	return v == "1" || v == "true"
}

// GetAutoModelSwitch 读「自动跨模型调用」开关，**带旧键迁移**。
//
// ⚠️ 旧键是 `cross_lane_fallback`（"跨车道回落"）。
//
//	老实例的设置存在那个键里 —— 这里读一次就迁过去，
//	免得"升级之后开关自己变回关闭"。
//
// ⚠️ **新键优先** —— 一旦用户在新版本里改过，就不再被旧键覆盖。
func (d *DB) GetAutoModelSwitch(fallback bool) bool {
	if v, ok, err := d.GetSetting(SettingAutoModelSwitch); err == nil && ok {
		return v == "1" || v == "true"
	}
	// 新键还没有 → 看旧键。
	if v, ok, err := d.GetSetting(SettingCrossLane); err == nil && ok {
		migrated := v == "1" || v == "true"
		// 迁移：写到新键。
		_ = d.SetSetting(SettingAutoModelSwitch, boolToDB(migrated))
		return migrated
	}
	return fallback
}

// boolToDB 把 bool 转成设置里存的字符串。
func boolToDB(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// GetInt 读一个整数设置。
func (d *DB) GetInt(key string, fallback int) int {
	v, ok, err := d.GetSetting(key)
	if err != nil || !ok {
		return fallback
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return fallback
	}
	return n
}

// GetString 读一个字符串设置。
func (d *DB) GetString(key, fallback string) string {
	v, ok, err := d.GetSetting(key)
	if err != nil || !ok {
		return fallback
	}
	return v
}

// PutSecret 存一个密封的上游凭据。
func (d *DB) PutSecret(name, sealed, hint string) error {
	_, err := d.db.Exec(
		`INSERT INTO secrets (name, sealed, hint, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET sealed = excluded.sealed, hint = excluded.hint, updated_at = excluded.updated_at`,
		name, sealed, hint, time.Now().UnixMilli())
	return err
}

// GetSecret 取一个密封的上游凭据。
func (d *DB) GetSecret(name string) (sealed string, hint string, found bool, err error) {
	err = d.db.QueryRow(`SELECT sealed, hint FROM secrets WHERE name = ?`, name).Scan(&sealed, &hint)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return sealed, hint, true, nil
}

// DeleteSecret 删一个密封凭据。
func (d *DB) DeleteSecret(name string) error {
	_, err := d.db.Exec(`DELETE FROM secrets WHERE name = ?`, name)
	return err
}

// PutSession 存一个 session 映射。
func (d *DB) PutSession(seed, sessionID string) error {
	_, err := d.db.Exec(
		`INSERT INTO sessions (seed, session_id, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(seed) DO UPDATE SET session_id = excluded.session_id, updated_at = excluded.updated_at`,
		seed, sessionID, time.Now().UnixMilli())
	return err
}

// LoadSessions 读全部 session 映射。
func (d *DB) LoadSessions() (map[string]string, error) {
	rows, err := d.db.Query(`SELECT seed, session_id FROM sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var seed, id string
		if err := rows.Scan(&seed, &id); err != nil {
			return nil, err
		}
		out[seed] = id
	}
	return out, rows.Err()
}

// ThrottleRow 是限流账本里的一行。
// ⚠️ 这是 `lane.ThrottleRow` 的别名 —— 避免两份形状。
type ThrottleRow = lane.ThrottleRow

// PutThrottle 写一条限流记录。
func (d *DB) PutThrottle(row ThrottleRow) error {
	_, err := d.db.Exec(
		`INSERT INTO throttle (model, throttled_at, cooldown_until, last_ok, episodes)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(model) DO UPDATE SET
		   throttled_at = excluded.throttled_at,
		   cooldown_until = excluded.cooldown_until,
		   last_ok = excluded.last_ok,
		   episodes = excluded.episodes`,
		row.Model, row.ThrottledAt, row.CooldownUntil, row.LastOK, row.Episodes)
	return err
}

// LoadThrottle 读全部限流记录。
func (d *DB) LoadThrottle() (map[string]ThrottleRow, error) {
	rows, err := d.db.Query(`SELECT model, throttled_at, cooldown_until, last_ok, episodes FROM throttle`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ThrottleRow{}
	for rows.Next() {
		var r ThrottleRow
		if err := rows.Scan(&r.Model, &r.ThrottledAt, &r.CooldownUntil, &r.LastOK, &r.Episodes); err != nil {
			return nil, err
		}
		out[r.Model] = r
	}
	return out, rows.Err()
}

// ProbeRow 是探测结论的一行。
type ProbeRow struct {
	Model    string `json:"model"`
	State    string `json:"state"`
	Detail   string `json:"detail,omitempty"`
	Latency  int64  `json:"latency,omitempty"`
	TTFT     int64  `json:"ttft,omitempty"`
	ProbedAt int64  `json:"probedAt"`
}

// PutProbe 写一条探测结论。
func (d *DB) PutProbe(row ProbeRow) error {
	_, err := d.db.Exec(
		`INSERT INTO probes (model, state, detail, latency, ttft, probed_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(model) DO UPDATE SET
		   state = excluded.state, detail = excluded.detail,
		   latency = excluded.latency, ttft = excluded.ttft, probed_at = excluded.probed_at`,
		row.Model, row.State, row.Detail, row.Latency, row.TTFT, row.ProbedAt)
	return err
}

// LoadProbes 读全部探测结论。
func (d *DB) LoadProbes() (map[string]ProbeRow, error) {
	rows, err := d.db.Query(`SELECT model, state, detail, latency, ttft, probed_at FROM probes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ProbeRow{}
	for rows.Next() {
		var r ProbeRow
		if err := rows.Scan(&r.Model, &r.State, &r.Detail, &r.Latency, &r.TTFT, &r.ProbedAt); err != nil {
			return nil, err
		}
		out[r.Model] = r
	}
	return out, rows.Err()
}

// SetModelEnabled 启停一个模型。
func (d *DB) SetModelEnabled(model string, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	_, err := d.db.Exec(
		`INSERT INTO model_toggles (model, enabled) VALUES (?, ?)
		 ON CONFLICT(model) DO UPDATE SET enabled = excluded.enabled`,
		model, v)
	return err
}

// LoadModelToggles 读全部模型开关。
// ⚠️ 只需要**被显式关掉**的 —— 没记录的就是开着的。
func (d *DB) LoadModelToggles() (map[string]bool, error) {
	rows, err := d.db.Query(`SELECT model, enabled FROM model_toggles`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var model string
		var enabled int
		if err := rows.Scan(&model, &enabled); err != nil {
			return nil, err
		}
		out[model] = enabled != 0
	}
	return out, rows.Err()
}

// UsageRecord 是一次请求的用量记录。
// ⚠️ 这是 `lane.UsageRecord` 的别名 ——
// 避免两份形状不一样的定义（那样迟早会记错字段）。
type UsageRecord = lane.UsageRecord

// ApiKeyRow 是一把调用 Key。
type ApiKeyRow struct {
	// ID 是公开标识（前端拿着它改标签/档位/删除）。
	ID string `json:"id"`
	// Key 是 Key 本体 —— **只在创建/轮换那一刻回显**。
	Key string `json:"-"`
	// Label 是命名标签（≤6 个字符）。
	Label string `json:"label"`
	// Tier 是这把 Key 的限流档位（light / standard / deep）。
	//
	// ⚠️ 只在网关级为 off 时生效 —— 网关级限着时全部强制跟随网关。
	Tier string `json:"tier"`
	// Enabled 是这把 Key 的开关。
	Enabled bool `json:"enabled"`
	// CreatedAt 是创建时间（epoch ms）。
	CreatedAt int64 `json:"createdAt"`
}

// PutApiKey 写一把 Key（新建或更新）。
//
// ⚠️ **不做 label 长度校验** —— 那是管理面的职责（要给用户报错文案）；
//
//	存储层只管存取。
func (d *DB) PutApiKey(row ApiKeyRow) error {
	v := 0
	if row.Enabled {
		v = 1
	}
	_, err := d.db.Exec(
		`INSERT INTO api_keys (id, key, label, tier, enabled, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   label = excluded.label, tier = excluded.tier, enabled = excluded.enabled`,
		row.ID, row.Key, row.Label, row.Tier, v, row.CreatedAt)
	return err
}

// ListApiKeys 读全部 Key（按创建时间排）。
func (d *DB) ListApiKeys() ([]ApiKeyRow, error) {
	rows, err := d.db.Query(`SELECT id, key, label, tier, enabled, created_at
		 FROM api_keys ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ApiKeyRow{}
	for rows.Next() {
		var r ApiKeyRow
		var enabled int
		if err := rows.Scan(&r.ID, &r.Key, &r.Label, &r.Tier, &enabled, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetApiKeyByID 按 id 取一把 Key。
func (d *DB) GetApiKeyByID(id string) (ApiKeyRow, bool, error) {
	var r ApiKeyRow
	var enabled int
	err := d.db.QueryRow(`SELECT id, key, label, tier, enabled, created_at
		 FROM api_keys WHERE id = ?`, id).
		Scan(&r.ID, &r.Key, &r.Label, &r.Tier, &enabled, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ApiKeyRow{}, false, nil
	}
	if err != nil {
		return ApiKeyRow{}, false, err
	}
	r.Enabled = enabled != 0
	return r, true, nil
}

// GetApiKeyByKey 按 Key 本体取（鉴权路径 —— 每个请求都要走）。
func (d *DB) GetApiKeyByKey(key string) (ApiKeyRow, bool, error) {
	var r ApiKeyRow
	var enabled int
	err := d.db.QueryRow(`SELECT id, key, label, tier, enabled, created_at
		 FROM api_keys WHERE key = ?`, key).
		Scan(&r.ID, &r.Key, &r.Label, &r.Tier, &enabled, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ApiKeyRow{}, false, nil
	}
	if err != nil {
		return ApiKeyRow{}, false, err
	}
	r.Enabled = enabled != 0
	return r, true, nil
}

// DeleteApiKey 删一把 Key。
func (d *DB) DeleteApiKey(id string) error {
	_, err := d.db.Exec(`DELETE FROM api_keys WHERE id = ?`, id)
	return err
}

// CountApiKeys 数有几把 Key。
func (d *DB) CountApiKeys() (int, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&n)
	return n, err
}

// PutUsage 记一次用量。
// ⚠️ 明细与按天聚合一并写 —— 聚合是为了快查，
// 明细是为了"哪个模型/客户端用了多少"。
func (d *DB) PutUsage(r lane.UsageRecord) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.Exec(
		`INSERT INTO usage (at, day, lane, model, actual_model, client, key_label, key_id, key_hint,
		   requests, turns, attempts, input_tokens, output_tokens, reasoning_tokens, failed, recovered, cost_usd)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.At, r.Day, r.Lane, r.Model, r.ActualModel, r.Client, r.KeyLabel, r.KeyID, r.KeyHint,
		r.Requests, r.Turns, r.Attempts, r.InputTokens, r.OutputTokens, r.ReasoningTokens, r.Failed, r.Recovered, r.CostUSD)
	if err != nil {
		return err
	}

	_, err = tx.Exec(
		`INSERT INTO usage_daily (day, requests, turns, attempts, input_tokens, output_tokens, failed, cost_usd)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(day) DO UPDATE SET
		   requests = usage_daily.requests + excluded.requests,
		   turns = usage_daily.turns + excluded.turns,
		   attempts = usage_daily.attempts + excluded.attempts,
		   input_tokens = usage_daily.input_tokens + excluded.input_tokens,
		   output_tokens = usage_daily.output_tokens + excluded.output_tokens,
		   failed = usage_daily.failed + excluded.failed,
		   cost_usd = usage_daily.cost_usd + excluded.cost_usd`,
		r.Day, r.Requests, r.Turns, r.Attempts, r.InputTokens, r.OutputTokens, r.Failed, r.CostUSD)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DailyUsage 是一天的聚合。
type DailyUsage struct {
	Day          string `json:"day"`
	Requests     int    `json:"requests"`
	Turns        int    `json:"turns"`
	Attempts     int    `json:"attempts"`
	InputTokens  int    `json:"inputTokens"`
	OutputTokens int    `json:"outputTokens"`
	Failed       int    `json:"failed"`
	// CostUSD 是这天的总花费（美元）。
	CostUSD float64 `json:"costUsd"`
}

// DailyUsageRange 读一段日期的按天聚合。
func (d *DB) DailyUsageRange(from, to string) ([]DailyUsage, error) {
	rows, err := d.db.Query(
		`SELECT day, requests, turns, attempts, input_tokens, output_tokens, failed, cost_usd
		 FROM usage_daily WHERE day >= ? AND day <= ? ORDER BY day`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyUsage{}
	for rows.Next() {
		var u DailyUsage
		if err := rows.Scan(&u.Day, &u.Requests, &u.Turns, &u.Attempts,
			&u.InputTokens, &u.OutputTokens, &u.Failed, &u.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ModelUsage 是一个模型的汇总。
type ModelUsage struct {
	Model string `json:"model"`
	Lane  string `json:"lane"`
	// ActualModel 是**实际服务**的模型。
	// ⚠️ 它可能与 Model 不同 —— 故障转移是静默的，
	// UI 要能解释"我请求 A 为什么得到了 B"。
	ActualModel string `json:"actualModel"`
	// KeyLabel 是这次调用用的 FMH 调用 Key 的**标签**（Key Hub 里起的名字）。
	// ⚠️ 老数据没有这一维 —— 空串，界面显示「—」。
	KeyLabel string `json:"keyLabel"`
	// KeyID / KeyHint 是命中那把 Key 的稳定标识与指纹。
	//
	// ⚠️ 标签相同或为空的两把 Key，只有靠 KeyID 才能区分开。
	KeyID        string `json:"keyId"`
	KeyHint      string `json:"keyHint"`
	Requests     int    `json:"requests"`
	Turns        int    `json:"turns"`
	InputTokens  int    `json:"inputTokens"`
	OutputTokens int    `json:"outputTokens"`
	Failed       int    `json:"failed"`
	// LastUsedAt 是这个模型**最近一次被调用**的时间（epoch ms）。
	// ⚠️ 取分组里最新的那条 —— 前端把"最近在用的模型"排在最上面。
	LastUsedAt int64 `json:"lastUsedAt"`
	// CostUSD 是这个模型累计花的美元。
	// ⚠️ **只有 OpenRouter 报** —— 免密车道永远是 0。
	CostUSD float64 `json:"costUsd"`
}

// 用量页「按模型」这张表的窗口与条数规则。
const (
	// UsageSessionGap 是一段调用允许的最大空档：隔得比它久就算下一段。
	UsageSessionGap = 10 * time.Minute
	// UsageSessionLimit 是这张表最多返回多少条记录（按最近调用倒序取）。
	UsageSessionLimit = 1000
	// UsageSessionDays 是这张表往回看多少天（含今天）。
	UsageSessionDays = 30
)

// ModelUsageSessions 把明细切成一条条调用记录。
//
// 一条记录 = 同一条车道、同一把 Key 上**连续**的一段调用。连续性断开的两种情况：
// 相邻两次调用之间空了 gap 以上；或者这一段之后请求的模型换了
// （实际应答的模型变了也算换，故障转移要在记录里看得见）。
// 因此同名模型如果在表里出现多次，那是它被分成了几段，不是重复行。
//
// ⚠️ 分组带 Key —— 两台设备同时打同一个模型，不该互相把对方那段拉长成"一直在用"。
// 老数据没有 key_id，退化成按标签分组（与旧聚合的 CASE 一致）。
//
// 结果按最近一次调用降序，最多 limit 条（limit ≤ 0 不限）；
// 第二个返回值说明是否**因为撞上条数上限而砍掉了更早的记录**。
func (d *DB) ModelUsageSessions(sinceDay string, gap time.Duration, limit int) ([]ModelUsage, bool, error) {
	rows, err := d.db.Query(
		`SELECT at, lane, model, actual_model, key_id, key_label, key_hint,
		        requests, turns, input_tokens, output_tokens, failed, cost_usd
		 FROM usage WHERE day >= ?
		 ORDER BY lane, key_id, CASE WHEN key_id = '' THEN key_label ELSE '' END, at`, sinceDay)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	// 每条 (车道, Key) 流各自记着"当前这条记录到哪了"。
	type stream struct {
		idx       int    // 当前记录在 out 里的下标；-1 = 还没开过
		lastAt    int64  // 上一次调用时间，用来算空档
		lastModel string // 上一次的请求模型
		lastAct   string // 上一次实际应答的模型
	}
	out := []ModelUsage{}
	streams := map[string]*stream{}
	gapMS := gap.Milliseconds()

	for rows.Next() {
		var (
			at                                     int64
			laneID, model, actual, keyID, label    string
			hint                                   string
			requests, turns, inTok, outTok, failed int
			cost                                   float64
		)
		if err := rows.Scan(&at, &laneID, &model, &actual, &keyID, &label, &hint,
			&requests, &turns, &inTok, &outTok, &failed, &cost); err != nil {
			return nil, false, err
		}
		id := keyID
		if id == "" {
			id = "label:" + label
		}
		// ⚠️ 分隔符不能省：车道名与 Key 直接拼的话，
		// `zen`+`/a` 和 `zen/`+`a` 会撞成同一条流。
		key := laneID + "\x00" + id
		s := streams[key]
		if s == nil {
			s = &stream{idx: -1}
			streams[key] = s
		}
		if s.idx >= 0 && at-s.lastAt <= gapMS && model == s.lastModel && actual == s.lastAct {
			u := &out[s.idx]
			u.Requests += requests
			u.Turns += turns
			u.InputTokens += inTok
			u.OutputTokens += outTok
			u.Failed += failed
			u.CostUSD += cost
			u.LastUsedAt = at
			// 标签与指纹取**最近一次非空**的值 —— Key 改过名之后，
			// 这段调用该显示它现在的名字，而不是段首那个。
			if label != "" {
				u.KeyLabel = label
			}
			if hint != "" {
				u.KeyHint = hint
			}
		} else {
			out = append(out, ModelUsage{
				Model: model, Lane: laneID, ActualModel: actual,
				KeyLabel: label, KeyID: keyID, KeyHint: hint,
				Requests: requests, Turns: turns,
				InputTokens: inTok, OutputTokens: outTok,
				Failed: failed, LastUsedAt: at, CostUSD: cost,
			})
			s.idx = len(out) - 1
		}
		s.lastAt, s.lastModel, s.lastAct = at, model, actual
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].LastUsedAt != out[j].LastUsedAt {
			return out[i].LastUsedAt > out[j].LastUsedAt
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].KeyID < out[j].KeyID
	})
	capped := limit > 0 && len(out) > limit
	if capped {
		out = out[:limit]
	}
	return out, capped, nil
}

// TotalUsage 是总量汇总。
type TotalUsage struct {
	Requests     int `json:"requests"`
	Turns        int `json:"turns"`
	Attempts     int `json:"attempts"`
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
	Failed       int `json:"failed"`
	Recovered    int `json:"recovered"`
	// CostUSD 是总花费（美元）—— **只有 OpenRouter 报**。
	CostUSD float64 `json:"costUsd"`
}

// Total 读总量汇总。
func (d *DB) Total(since string) (TotalUsage, error) {
	var t TotalUsage
	err := d.db.QueryRow(
		`SELECT COALESCE(SUM(requests),0), COALESCE(SUM(turns),0), COALESCE(SUM(attempts),0),
		        COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		        COALESCE(SUM(failed),0), COALESCE(SUM(recovered),0),
		        COALESCE(SUM(cost_usd),0)
		 FROM usage WHERE day >= ?`, since).Scan(
		&t.Requests, &t.Turns, &t.Attempts, &t.InputTokens, &t.OutputTokens, &t.Failed, &t.Recovered,
		&t.CostUSD)
	return t, err
}

// timeNowUnixNano 是可注入的时钟。
var timeNowUnixNano = func() int64 { return time.Now().UnixNano() }

const (
	// SettingLocalKey 是本机推理 Key。
	SettingLocalKey = "local_key"
	SettingLanKey   = "lan_key"
	// SettingLanEnabled 是局域网推理的开关。
	SettingLanEnabled = "lan_enabled"
	// SettingLanTier 是局域网访问档位（off / limited / lan）。
	//
	// ⚠️ 它**取代** `SettingLanEnabled` —— 那个布尔开关粒度太粗
	//   （要么全开要么全关）。`SettingLanEnabled` 保留只为兼容旧数据。
	SettingLanTier = "lan_tier"
	// SettingLanPerMinute 是 "limited" 档的每分钟请求上限（<= 0 = 不限）。
	SettingLanPerMinute = "lan_per_minute"
	// SettingLanMaxConcurrent 是 "limited" 档的并发上限（<= 0 = 不限）。
	SettingLanMaxConcurrent = "lan_max_concurrent"
	// SettingGatewayTier 是**网关级限流档位**（off / light / standard / deep）。
	//
	// ⚠️ 与单 Key 档位（api_keys.tier）的关系：
	//
	//	off    —— 网关不限流，各 Key 按自己的 tier 限
	//	light / standard / deep —— 所有 Key **强制跟随**这个档位，
	//	          单 Key 的设置**保留**但被锁定；
	//	          回到 off 后自动恢复生效。
	//
	// ⚠️ **旧键 `lan_tier` 迁移** —— 旧版只有一个网关级档位，
	//   升级后它的值直接搬过来（旧 light/standard/deep → 同名；
	//   旧数据没有"off"这个概念，一律映射到 off，让单 Key 接管）。
	SettingGatewayTier = "gateway_tier"
	// SettingLanPort 是局域网推理的端口。
	SettingLanPort = "lan_port"
	// SettingAutoModelSwitch 是「自动跨模型调用」的开关。
	//
	// ⚠️ **语义**：
	//
	//	关闭 —— 只重试**当前模型**。重试仍失败就**直接报错**，
	//	        **绝不**换成别的模型。
	//	开启 —— 允许换模型。优先级：
	//	        ① Kilo ↔ Zen（都是免密的，不花任何人的钱）
	//	        ② 两条免密车道都没有可用模型了 → OpenRouter
	//
	// ⚠️ **为什么改名**：旧名"跨车道回落"说的是"换一条车道"，
	//   但实际语义已经是**模型级别**的（同一车道内也能换模型）。
	//   新名字说的是用户真正想要的东西：「自动换个模型试试」。
	SettingAutoModelSwitch = "auto_model_switch"
	// SettingCrossLane 是**旧键名** —— 只用于迁移。
	//
	// ⚠️ 保留是因为老实例的设置存在这个键里。
	//   迁移完就没人读它了，但**不删** —— 删了会让"降级再升级"丢设置。
	SettingCrossLane = "cross_lane_fallback"
	// SettingProbeEnabled 是自动探测的开关。
	SettingProbeEnabled = "probe_enabled"
	// SettingProbeIntervalMin 是自动探测的间隔（分钟）。
	SettingProbeIntervalMin = "probe_interval_min"
	// ⚠️ **没有 SettingProbeBatchSize** —— 探测是**全量**的。
	//   每 10 分钟把每个免费模型都探一遍，没有"每轮探几个"的概念。
	//   而且用用户自己 Key 的车道不参与自动探测，
	//   所以全量探测只花匿名共享池的额度。
	// SettingLaneEnabled 是"某条车道开不开"的开关。
	// ⚠️ 存的是**车道 id → 1/0** 的组合，比如 "zen:1,openrouter:0"。
	//   用一个键存所有车道，比每个车道一个键好扩展。
	SettingLaneEnabled = "lane_enabled"
	// ⚠️ **没有 SettingConformanceIntervalMin** —— 合规检查功能已砍掉。
	//   它每次检查 = 一次真实推理，而用户从"闸门拒绝"的现象里
	//   已经能自己判断了（模型清单上全是"出口被风控"/"未探测"）。
	// SettingAdaptiveProbe 是"探测批量自适应"的开关。
	// ⚠️ 上游越拥挤，探得越少 —— 免密车道的配额是全局共享的，
	//   高峰期继续按正常节奏探测就是拿额度去撞限流墙。
	SettingAdaptiveProbe = "adaptive_probe"
	// SettingSecretOpenRouter 是 OpenRouter 凭据的密封存储名。
	SettingSecretOpenRouter = "openrouter_api_key"
	// SettingModelTogglesApplied 标记模型开关是否已应用过。
	SettingModelTogglesApplied = "model_toggles_applied"
	// SettingProxyConfig 是代理出口的配置（JSON）。
	//
	// ⚠️ **没有用户名/密码字段** —— 局域网内的代理工具普遍不开认证；
	//   要认证的代理也不该暴露给整个局域网。
	// ⚠️ **全局一个入口** —— 不按车道分（上游按出口 IP 记账，
	//   多出口会分散额度而不是解禁）。
	SettingProxyConfig = "proxy_config"
	// SettingPlanModels 是**计划性调用列表**（最多 3 个模型 id，按优先级）。
	//
	// ⚠️ 生效要**两个开关都开** —— 见 `SettingPlanModelsEnabled`：
	//   「自动跨模型调用」关时候选链压根没有"别的模型"，槽位无从谈起；
	//   这个列表自己的开关关时，回落走车道优先级（Kilo ↔ Zen → OpenRouter）。
	// ⚠️ 槽位内容**不受开关影响** —— 关掉任何一个开关都不清空这里。
	SettingPlanModels = "plan_models"
	// SettingPlanModelsEnabled 是**计划性调用列表自己的**开关。
	//
	// ⚠️ **默认关闭**：升级后原有的槽位内容保留，但不再自动生效 ——
	//   计划槽位能越过车道优先级（包括点到要花用户额度的车道），
	//   这种"绕过保守规则"的权力必须由用户显式授予。
	// ⚠️ 与 `SettingAutoModelSwitch` **各存各的**：关掉自动跨模型调用
	//   不许把这个值改写成 0，否则重新开启时用户的设置已经没了。
	SettingPlanModelsEnabled = "plan_models_enabled"
	// SettingCustomProviders 是**Key Hub 自定义 OpenAI 兼容端点**的元数据（JSON）。
	//
	// ⚠️ **Key 本身不在这里** —— key 存进加密的 secrets 表
	//   （名字是 `custom_key:<id>`），这里只有 id/名称/BaseURL/模型清单。
	SettingCustomProviders = "custom_providers"
)

// PutJSON 存一个 JSON 值（给设置用）。
func (d *DB) PutJSON(key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return d.SetSetting(key, string(data))
}

// GetJSON 读一个 JSON 值。
func (d *DB) GetJSON(key string, out any) (bool, error) {
	raw, ok, err := d.GetSetting(key)
	if err != nil || !ok {
		return false, err
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return false, err
	}
	return true, nil
}
