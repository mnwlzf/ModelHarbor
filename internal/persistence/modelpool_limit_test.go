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
