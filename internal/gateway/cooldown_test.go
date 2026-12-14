package gateway

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// TestCooldownFor 覆盖 FR-RT-023/FR-PROTO-037 的作用域与时长规则。
func TestCooldownFor(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	scopes := ScopesFor(11, 22, 33)

	cases := []struct {
		name       string
		status     int
		retryAfter string
		wantOK     bool
		wantScope  string
		wantDelta  time.Duration
		wantReason string
	}{
		{"401 只冷上游 Key", http.StatusUnauthorized, "", true, "token:11", 60 * time.Second, CooldownReasonAuth},
		{"403 只冷上游 Key", http.StatusForbidden, "", true, "token:11", 60 * time.Second, CooldownReasonAuth},
		{"429 冷整个账号（默认 60s）", http.StatusTooManyRequests, "", true, "account:22", 60 * time.Second, CooldownReasonRateLimit},
		{"429 遵守 Retry-After", http.StatusTooManyRequests, "5", true, "account:22", 5 * time.Second, CooldownReasonRateLimit},
		{"429 Retry-After 上限 1h", http.StatusTooManyRequests, "7200", true, "account:22", time.Hour, CooldownReasonRateLimit},
		{"429 非法 Retry-After 用默认值", http.StatusTooManyRequests, "soon", true, "account:22", 60 * time.Second, CooldownReasonRateLimit},
		{"429 负值用默认值", http.StatusTooManyRequests, "-3", true, "account:22", 60 * time.Second, CooldownReasonRateLimit},
		{"5xx 冷通道 15s", http.StatusBadGateway, "", true, "channel:33", 15 * time.Second, CooldownReasonUnavailable},
		{"503 冷通道 15s", http.StatusServiceUnavailable, "", true, "channel:33", 15 * time.Second, CooldownReasonUnavailable},
		{"404 不冷却", http.StatusNotFound, "", false, "", 0, ""},
		{"405 不冷却", http.StatusMethodNotAllowed, "", false, "", 0, ""},
		{"400 不冷却", http.StatusBadRequest, "", false, "", 0, ""},
		{"422 不冷却", http.StatusUnprocessableEntity, "", false, "", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cooldown, ok := CooldownFor(tc.status, tc.retryAfter, scopes, now)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if cooldown.Scope != tc.wantScope {
				t.Fatalf("scope = %q, want %q", cooldown.Scope, tc.wantScope)
			}
			if got := cooldown.UntilAt.Sub(now); got != tc.wantDelta {
				t.Fatalf("时长 = %v, want %v", got, tc.wantDelta)
			}
			if cooldown.Reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", cooldown.Reason, tc.wantReason)
			}
		})
	}
}

func TestScopeKeys(t *testing.T) {
	scopes := ScopesFor(1, 2, 3)
	if scopes.Token() != "token:1" || scopes.Account() != "account:2" || scopes.Channel() != "channel:3" {
		t.Fatalf("作用域键 = %q/%q/%q", scopes.Token(), scopes.Account(), scopes.Channel())
	}
	empty := ScopesFor(0, 0, 0)
	if empty.Token() != "" || empty.Account() != "" || empty.Channel() != "" {
		t.Fatalf("0 应为空作用域")
	}
	// 作用域不完整时对应层的冷却不写。
	if _, ok := CooldownFor(http.StatusUnauthorized, "", ScopesFor(0, 2, 3), time.Now()); ok {
		t.Fatalf("缺 token 作用域时不应写 401 冷却")
	}
	if _, ok := CooldownFor(http.StatusTooManyRequests, "", ScopesFor(1, 0, 3), time.Now()); ok {
		t.Fatalf("缺 account 作用域时不应写 429 冷却")
	}
	if _, ok := CooldownFor(http.StatusBadGateway, "", ScopesFor(1, 2, 0), time.Now()); ok {
		t.Fatalf("缺 channel 作用域时不应写 5xx 冷却")
	}
}

// TestNetworkCooldown 覆盖网络错误/超时的通道冷却。
func TestNetworkCooldown(t *testing.T) {
	now := time.Now().UTC()
	cooldown, ok := NetworkCooldown(ScopesFor(1, 2, 3), now, "")
	if !ok || cooldown.Scope != "channel:3" || cooldown.Reason != CooldownReasonUnavailable {
		t.Fatalf("network cooldown = %+v ok=%v", cooldown, ok)
	}
	if got := cooldown.UntilAt.Sub(now); got != ChannelCooldown {
		t.Fatalf("network cooldown 时长 = %v, want %v", got, ChannelCooldown)
	}
	if _, ok := NetworkCooldown(ScopesFor(1, 2, 0), now, ""); ok {
		t.Fatalf("缺 channel 作用域时不应写网络冷却")
	}
}

// TestCooldownsApplyAndList 覆盖写入/读取 gateway_cooldowns（FR-RT-023/024）。
func TestCooldownsApplyAndList(t *testing.T) {
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	clock := bizclock.New(time.UTC)
	manager := NewCooldowns(store, clock, nil)

	ctx := context.Background()
	cooldown, ok := manager.ApplyResponse(ctx, http.StatusTooManyRequests, "120", ScopesFor(1, 2, 3))
	if !ok {
		t.Fatalf("429 应写冷却")
	}
	if cooldown.Scope != "account:2" {
		t.Fatalf("scope = %q", cooldown.Scope)
	}
	active, err := manager.Active(ctx)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	stored, ok := active["account:2"]
	if !ok {
		t.Fatalf("冷却未落库: %+v", active)
	}
	if stored.Reason != CooldownReasonRateLimit {
		t.Fatalf("reason = %q", stored.Reason)
	}
	if delta := stored.UntilAt.Sub(clock.Now()); delta < 110*time.Second || delta > 130*time.Second {
		t.Fatalf("冷却时长异常: %v", delta)
	}

	// 已过期的冷却读取时被清理。
	if err := store.SetCooldown(ctx, "channel:9", clock.Now().Add(-time.Second), CooldownReasonUnavailable); err != nil {
		t.Fatalf("set expired cooldown: %v", err)
	}
	active, err = manager.Active(ctx)
	if err != nil {
		t.Fatalf("active after expired: %v", err)
	}
	if _, ok := active["channel:9"]; ok {
		t.Fatalf("过期冷却未被清理")
	}
	if _, ok := active["account:2"]; !ok {
		t.Fatalf("有效冷却被误删")
	}
	// domain.Cooldown 的 scope 前缀常量用于页面/诊断，不应漂移。
	if ScopeTokenPrefix != "token:" || ScopeAccountPrefix != "account:" || ScopeChannelPrefix != "channel:" {
		t.Fatalf("作用域前缀漂移")
	}
	if domain.ReasonCooldownActive != "cooldown_active" {
		t.Fatalf("reason 常量漂移")
	}
}
