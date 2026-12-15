package persistence

import (
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// T2 上游状态原因码矩阵测试（docs/plan-m4.md §5.4；FR-UP-016/038）。

type statusFixture struct {
	f       *mgmtFixture
	account domain.Account
	token   domain.UpstreamToken
}

func newStatusFixture(t *testing.T) *statusFixture {
	t.Helper()
	f := newMgmtFixture(t)
	acc := f.newAccount(t, "status-acc", "access-status")
	tok := f.newToken(t, acc.ID, "status-key", "sk-status", 0)
	return &statusFixture{f: f, account: acc, token: tok}
}

func statusGroup() domain.ManagementGroup {
	return domain.ManagementGroup{ID: 1, Name: "standard", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: mgmtF64(1.0)}
}

// save 用本账号的管理凭证保存快照（密钥固定 "sk-status"，与 statusFixture.token 匹配）。
func (s *statusFixture) save(t *testing.T, snap domain.ManagementSnapshot) {
	t.Helper()
	if _, err := s.f.store.SaveManagementSnapshot(s.f.ctx, s.account.ID, snap, "access-status", s.f.now); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
}

func (s *statusFixture) reason(t *testing.T, at time.Time) string {
	t.Helper()
	got, err := s.f.store.UpstreamStatusReason(s.f.ctx, s.token.ID, at)
	if err != nil {
		t.Fatalf("upstream status reason: %v", err)
	}
	return got
}

// statusSnapshot 构造单 Key 的基线快照（profile 42、单个分组 g、key 101 对应 sk-status）。
func statusSnapshot(profileStatus string, balance float64, g domain.ManagementGroup, key domain.ManagementKey) domain.ManagementSnapshot {
	if key.ID == 0 {
		key.ID = 101
	}
	if key.Name == "" {
		key.Name = "status-key"
	}
	if key.Status == "" {
		key.Status = "active"
	}
	if key.Secret == "" {
		key.Secret = "sk-status"
	}
	return domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 42, Username: "up-user", Status: profileStatus, Balance: mgmtF64(balance)},
		Groups:  []domain.ManagementGroup{g},
		Keys:    []domain.ManagementKey{key},
	}
}

func TestUpstreamStatusReasonMatrix(t *testing.T) {
	baseKey := func() domain.ManagementKey {
		return domain.ManagementKey{ID: 101, GroupID: mgmtI64(1), Status: "active", Secret: "sk-status"}
	}

	t.Run("non sub2api is empty", func(t *testing.T) {
		f := newMgmtFixture(t)
		ctx := f.ctx
		site, err := f.store.CreateSite(ctx, domain.Site{
			Name: "newapi", Platform: domain.PlatformNewAPI, BaseURL: "https://newapi.example.com", Enabled: true,
		})
		if err != nil {
			t.Fatalf("create site: %v", err)
		}
		cipher, _ := f.vault.Encrypt("access-na")
		acc, err := f.store.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "na", Credential: cipher, Enabled: true})
		if err != nil {
			t.Fatalf("create account: %v", err)
		}
		tok := f.newToken(t, acc.ID, "na-key", "sk-na", 0)
		got, err := f.store.UpstreamStatusReason(ctx, tok.ID, f.now)
		if err != nil || got != "" {
			t.Fatalf("non-sub2api reason = %q, %v; want empty", got, err)
		}
	})

	t.Run("local unbound without snapshot is empty", func(t *testing.T) {
		s := newStatusFixture(t)
		if got := s.reason(t, s.f.now); got != "" {
			t.Fatalf("unbound local key reason = %q, want empty", got)
		}
	})

	t.Run("bound key without snapshot is unverified", func(t *testing.T) {
		f := newMgmtFixture(t)
		acc := f.newAccount(t, "acc", "access-x")
		tok := f.newToken(t, acc.ID, "bound-key", "sk-bound", 101)
		got, err := f.store.UpstreamStatusReason(f.ctx, tok.ID, f.now)
		if err != nil || got != domain.ReasonUpstreamStatusUnverified {
			t.Fatalf("reason = %q, %v; want %s", got, err, domain.ReasonUpstreamStatusUnverified)
		}
	})

	t.Run("active standard key is usable", func(t *testing.T) {
		s := newStatusFixture(t)
		s.save(t, statusSnapshot("active", 25, statusGroup(), baseKey()))
		if got := s.reason(t, s.f.now); got != "" {
			t.Fatalf("healthy reason = %q, want empty", got)
		}
	})

	t.Run("snapshot ttl follows interval and expires", func(t *testing.T) {
		s := newStatusFixture(t)
		s.save(t, statusSnapshot("active", 25, statusGroup(), baseKey()))
		// 默认 15 分钟 → 30 分钟窗口。
		if got := s.reason(t, s.f.now.Add(29*time.Minute)); got != "" {
			t.Fatalf("within ttl reason = %q, want empty", got)
		}
		if got := s.reason(t, s.f.now.Add(31*time.Minute)); got != domain.ReasonUpstreamStatusExpired {
			t.Fatalf("expired reason = %q, want %s", got, domain.ReasonUpstreamStatusExpired)
		}
		// 间隔改为 60 → 120 分钟窗口（对已存在快照立即生效）。
		if err := s.f.store.SetManagementSettings(s.f.ctx, s.account.ID, domain.ManagementSettings{IntervalMinutes: 60}, s.f.now); err != nil {
			t.Fatalf("set interval: %v", err)
		}
		if got := s.reason(t, s.f.now.Add(90*time.Minute)); got != "" {
			t.Fatalf("after interval change within ttl reason = %q, want empty", got)
		}
		if got := s.reason(t, s.f.now.Add(121*time.Minute)); got != domain.ReasonUpstreamStatusExpired {
			t.Fatalf("after interval change expired reason = %q, want %s", got, domain.ReasonUpstreamStatusExpired)
		}
		// 快照时间在未来（时钟偏差）也视为过期。
		if got := s.reason(t, s.f.now.Add(-3*time.Minute)); got != domain.ReasonUpstreamStatusExpired {
			t.Fatalf("future syncedAt reason = %q, want %s", got, domain.ReasonUpstreamStatusExpired)
		}
	})

	t.Run("account unavailable and balance exhausted", func(t *testing.T) {
		s := newStatusFixture(t)
		s.save(t, statusSnapshot("disabled", 25, statusGroup(), baseKey()))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamAccountUnavailable {
			t.Fatalf("disabled account reason = %q", got)
		}
		// 账号恢复 active 但余额为 0。
		s.save(t, statusSnapshot("active", 0, statusGroup(), baseKey()))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamBalanceExhausted {
			t.Fatalf("zero balance reason = %q", got)
		}
		s.save(t, statusSnapshot("active", 0.000001, statusGroup(), baseKey()))
		if got := s.reason(t, s.f.now); got != "" {
			t.Fatalf("positive balance reason = %q, want empty", got)
		}
	})

	t.Run("key unavailable and expired", func(t *testing.T) {
		s := newStatusFixture(t)
		key := baseKey()
		key.Status = "inactive"
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamKeyUnavailable {
			t.Fatalf("inactive key reason = %q", got)
		}
		key = baseKey()
		key.ExpiresAt = s.f.now.Add(-time.Hour).Format(time.RFC3339)
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamKeyExpired {
			t.Fatalf("expired key reason = %q", got)
		}
		key = baseKey()
		key.ExpiresAt = s.f.now.Add(time.Hour).Format(time.RFC3339)
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != "" {
			t.Fatalf("future expiry reason = %q, want empty", got)
		}
	})

	t.Run("quota exhausted", func(t *testing.T) {
		s := newStatusFixture(t)
		key := baseKey()
		key.Quota = mgmtF64(10)
		key.QuotaUsed = mgmtF64(10)
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamQuotaExhausted {
			t.Fatalf("quota exhausted reason = %q", got)
		}
		key.QuotaUsed = mgmtF64(9.5)
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != "" {
			t.Fatalf("quota remaining reason = %q, want empty", got)
		}
	})

	t.Run("group unavailable subscription unknown or missing", func(t *testing.T) {
		s := newStatusFixture(t)
		// 分组非 active。
		g := statusGroup()
		g.Status = "disabled"
		s.save(t, statusSnapshot("active", 25, g, baseKey()))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamGroupUnavailable {
			t.Fatalf("inactive group reason = %q", got)
		}
		// Key 引用了快照里不存在的分组。
		key := baseKey()
		key.GroupID = mgmtI64(9)
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamGroupUnavailable {
			t.Fatalf("missing group reason = %q", got)
		}
		// 订阅分组。
		g = statusGroup()
		g.SubscriptionType = "subscription"
		s.save(t, statusSnapshot("active", 25, g, baseKey()))
		if got := s.reason(t, s.f.now); got != domain.ReasonSubscriptionNotSupported {
			t.Fatalf("subscription group reason = %q", got)
		}
		// 未知订阅类型。
		g = statusGroup()
		g.SubscriptionType = ""
		s.save(t, statusSnapshot("active", 25, g, baseKey()))
		if got := s.reason(t, s.f.now); got != domain.ReasonBillingUnverified {
			t.Fatalf("unknown subscription reason = %q", got)
		}
		// Key 不属于任何分组。
		key = baseKey()
		key.GroupID = nil
		s.save(t, statusSnapshot("active", 25, statusGroup(), key))
		if got := s.reason(t, s.f.now); got != domain.ReasonBillingUnverified {
			t.Fatalf("key without group reason = %q", got)
		}
	})

	t.Run("key missing from snapshot", func(t *testing.T) {
		f := newMgmtFixture(t)
		acc := f.newAccount(t, "acc", "access-m")
		target := f.newToken(t, acc.ID, "target", "sk-target", 101)
		f.newToken(t, acc.ID, "other", "sk-other", 0)
		// 快照 Key 101 的密钥匹配的是另一把本地 Key，target 不在快照 Key 项里。
		snap := statusSnapshot("active", 25, statusGroup(), domain.ManagementKey{ID: 101, GroupID: mgmtI64(1), Status: "active", Secret: "sk-other"})
		if _, err := f.store.SaveManagementSnapshot(f.ctx, acc.ID, snap, "access-m", f.now); err != nil {
			t.Fatalf("save snapshot: %v", err)
		}
		got, err := f.store.UpstreamStatusReason(f.ctx, target.ID, f.now)
		if err != nil || got != domain.ReasonUpstreamKeyMissing {
			t.Fatalf("missing snapshot key reason = %q, %v; want %s", got, err, domain.ReasonUpstreamKeyMissing)
		}
	})

	t.Run("identity mismatch between local upstream id and snapshot key", func(t *testing.T) {
		s := newStatusFixture(t)
		s.save(t, statusSnapshot("active", 25, statusGroup(), baseKey()))
		if got := s.reason(t, s.f.now); got != "" {
			t.Fatalf("baseline reason = %q, want empty", got)
		}
		// 本地 upstream_id 与快照 Key ID 不一致。
		if _, err := s.f.store.db.ExecContext(s.f.ctx, `UPDATE account_tokens SET upstream_id=999 WHERE id=?`, s.token.ID); err != nil {
			t.Fatalf("tamper upstream id: %v", err)
		}
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamKeyIdentityUnverified {
			t.Fatalf("mismatched upstream id reason = %q", got)
		}
		// 本地 upstream_id 丢失（0）同样视为未验证。
		if _, err := s.f.store.db.ExecContext(s.f.ctx, `UPDATE account_tokens SET upstream_id=0 WHERE id=?`, s.token.ID); err != nil {
			t.Fatalf("clear upstream id: %v", err)
		}
		if got := s.reason(t, s.f.now); got != domain.ReasonUpstreamKeyIdentityUnverified {
			t.Fatalf("zero upstream id reason = %q", got)
		}
	})

	t.Run("missing token returns not found", func(t *testing.T) {
		s := newStatusFixture(t)
		if _, err := s.f.store.UpstreamStatusReason(s.f.ctx, 9999, s.f.now); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing token err = %v, want ErrNotFound", err)
		}
	})
}
