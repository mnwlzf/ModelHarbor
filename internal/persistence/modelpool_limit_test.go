package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

// 每日探测额度不再是可配置项：旧库里写死的 48/12 必须一次性清零（0 = 不限），
// 否则界面上已经没有地方能改它，探测却会在当天被静默停掉。迁移只做一次，
// 之后操作员通过接口显式写的数值不能被覆盖。
func TestProbeDailyLimitMigrationClearsLegacyCaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe-limit.db")
	vault, _ := secure.New(make([]byte, 32))
	ctx := context.Background()
	s, err := Open(path, vault)
	require.NoError(t, err)
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "k", "sk-limit", true)
	require.NoError(t, err)
	legacy := defaultPoolConfig()
	legacy.ProbeDailyLimit = 48
	encoded, err := json.Marshal(legacy)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,config) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET config=excluded.config`, token, string(encoded))
	require.NoError(t, err)
	s.DB.Close()

	reopened, err := Open(path, vault)
	require.NoError(t, err)
	got, err := reopened.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.Equal(t, 0, got.ProbeDailyLimit, "旧库的每日上限必须清零（0 = 不限）")

	// 操作员之后显式写回 100；再次打开数据库不能被迁移覆盖。
	got.ProbeDailyLimit = 100
	require.NoError(t, reopened.SetPoolConfig(ctx, token, got))
	reopened.DB.Close()
	again, err := Open(path, vault)
	require.NoError(t, err)
	defer again.DB.Close()
	final, err := again.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.Equal(t, 100, final.ProbeDailyLimit, "迁移只做一次，不能覆盖操作员的显式设置")
}

// 默认配置不携带任何探测额度：频率、发现配额、每日额度与两个站点级常量都是 0（不限）。
// 任何一项被悄悄补回默认值，「没设过上限」的 Key 又会被看不见的闸门挡住。
func TestDefaultPoolConfigCarriesNoProbeLimits(t *testing.T) {
	cfg := defaultPoolConfig()
	require.Zero(t, cfg.ProbeRatePerMinute, "默认频率必须是 0（不限）")
	require.Zero(t, cfg.DiscoveryDailyLimit, "默认发现配额必须是 0（不限）")
	require.Zero(t, cfg.ProbeDailyLimit, "默认每日额度必须是 0（不限）")
	require.Zero(t, originHourlyProbeLimit, "站点每小时闸门必须是 0（不限）")
	require.Zero(t, originMinuteProbeLimit, "站点每分钟闸门必须是 0（不限）")
}

// 迁移 probe_limits_off_v1 把存量配置里的频率、发现配额与每日额度一起清零（上一版只清了
// 每日额度，频率 2 与发现 12 还留在每一行旧配置里）。它用 schema_migrations 记名、只做
// 一次：操作员之后显式写回的数值不能被覆盖。
func TestProbeLimitsOffMigrationClearsLegacyRateAndDiscovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe-limits-off.db")
	vault, _ := secure.New(make([]byte, 32))
	ctx := context.Background()
	s, err := Open(path, vault)
	require.NoError(t, err)
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "k", "sk-limits", true)
	require.NoError(t, err)
	legacy := defaultPoolConfig()
	legacy.ProbeRatePerMinute, legacy.DiscoveryDailyLimit, legacy.ProbeDailyLimit = 2, 12, 48
	encoded, err := json.Marshal(legacy)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,config) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET config=excluded.config`, token, string(encoded))
	require.NoError(t, err)
	// 模拟升级前的旧库：这条迁移的标记还不存在。
	_, err = s.DB.ExecContext(ctx, `DELETE FROM schema_migrations WHERE name='probe_limits_off_v1'`)
	require.NoError(t, err)
	s.DB.Close()

	reopened, err := Open(path, vault)
	require.NoError(t, err)
	got, err := reopened.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.Zero(t, got.ProbeRatePerMinute, "旧库的频率必须清零（0 = 不限）")
	require.Zero(t, got.DiscoveryDailyLimit, "旧库的发现配额必须清零（0 = 不限）")
	require.Zero(t, got.ProbeDailyLimit, "旧库的每日额度必须清零（0 = 不限）")

	// 操作员之后显式写回 7 / 3 / 100；再次打开数据库不能被迁移覆盖。
	got.ProbeRatePerMinute, got.DiscoveryDailyLimit, got.ProbeDailyLimit = 7, 3, 100
	require.NoError(t, reopened.SetPoolConfig(ctx, token, got))
	reopened.DB.Close()
	again, err := Open(path, vault)
	require.NoError(t, err)
	defer again.DB.Close()
	final, err := again.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.Equal(t, 7, final.ProbeRatePerMinute, "迁移只做一次，不能覆盖操作员的显式设置")
	require.Equal(t, 3, final.DiscoveryDailyLimit, "迁移只做一次，不能覆盖操作员的显式设置")
	require.Equal(t, 100, final.ProbeDailyLimit, "迁移只做一次，不能覆盖操作员的显式设置")
}
