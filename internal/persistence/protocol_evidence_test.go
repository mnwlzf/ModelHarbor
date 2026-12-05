package persistence

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

func TestProtocolEvidenceIsFeatureKeyEndpointAndRevisionScoped(t *testing.T) {
	s, site, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, token := range []int64{one, two} {
		poolSetup(t, s, token, "chat")
		if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
			t.Fatal(err)
		}
		poolPass(t, s, token, "m", "chat", now)
	}
	snapshot, err := s.ProtocolSnapshot(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	save := func(status string, at time.Time) error {
		return s.SaveProtocolEvidence(ctx, one, "m", "messages", "chat", "tools", status, "test", "coding_probe", snapshot, at, time.Hour)
	}
	if err = save("passed", now); err != nil {
		t.Fatal(err)
	}
	check := func(token int64, client, feature, want string) {
		t.Helper()
		v, e := s.ProtocolEvidence(ctx, token, "m", client, "chat", feature)
		if e != nil || v.Status != want {
			t.Fatal(token, client, feature, want, v, e)
		}
	}
	check(one, "messages", "tools", "passed")
	check(one, "chat", "tools", "unverified")
	check(two, "messages", "tools", "unverified")
	check(one, "messages", "streaming", "unverified")
	if err = save("retry", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	check(one, "messages", "tools", "passed")
	if err = save("failed", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	check(one, "messages", "tools", "failed")
	if err = save("passed", now); err != nil {
		t.Fatal(err)
	}
	check(one, "messages", "tools", "failed") // late old success cannot resurrect a newer failure
	if err = save("passed", now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	opts, err := s.SiteOptions(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	opts.ParamOverride = map[string]any{"temperature": 0.1}
	if err = s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", opts); err != nil {
		t.Fatal(err)
	}
	check(one, "messages", "tools", "unverified")
	if err = save("passed", now.Add(4*time.Second)); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("old endpoint committed evidence", err)
	}
	snap, snapErr := s.ProtocolSnapshot(ctx, one)
	if snapErr != nil {
		t.Fatal(snapErr)
	}
	if ready, err := s.PoolProtocolReady(ctx, one, "m", "chat", snap.Endpoint); err != nil || ready {
		t.Fatal("old basic probe survived endpoint change", ready, err)
	}
}

func TestPassiveBusinessEvidenceRequiresMatchingToolResult(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, token, "chat")
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m", "chat", now)
	call := BusinessObservation{TokenID: token, KeyID: 91, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot, Features: []string{"tools"}, Calls: []string{"call-1"}, Reasoning: true}
	if err = s.SaveBusinessObservation(ctx, call, now); err != nil {
		t.Fatal(err)
	}
	e, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "tool_roundtrip")
	if err != nil || e.Status != "unverified" {
		t.Fatal("tool declaration/call must not prove roundtrip", e, err)
	}
	other := call
	other.KeyID = 92
	other.Results = []string{"call-1"}
	other.Calls = nil
	if err = s.SaveBusinessObservation(ctx, other, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	e, err = s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "tool_roundtrip")
	if err != nil || e.Status != "unverified" {
		t.Fatal("result from another downstream key accepted", e, err)
	}
	// A round-trip is only proven when the second turn really answered, so this
	// request replays the same tool result together with a reply that carries
	// text and visible thinking.
	call.Results = []string{"call-1"}
	call.Calls = nil
	call.Features = []string{"basic", "reasoning"}
	if err = s.SaveBusinessObservation(ctx, call, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	e, err = s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "tool_roundtrip")
	if err != nil || e.Status != "passed" {
		t.Fatal("matched call/result not observed", e, err)
	}
	e, err = s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "reasoning_tools")
	if err != nil || e.Status != "passed" {
		t.Fatal("reasoning tool closure not recorded", e, err)
	}
	var stored string
	if err = s.DB.QueryRow(`SELECT call_hash FROM passive_tool_calls LIMIT 1`).Scan(&stored); err != sql.ErrNoRows || stored == "call-1" {
		t.Fatal("raw tool identity persisted", stored, err)
	}
}

// A failed re-probe must not keep showing the HTTP status and token usage of
// the older successful run.
func TestFailedProbeClearsPreviousObservation(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, token, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	observed := BusinessObservation{
		TokenID: token, KeyID: 7, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot,
		Features:    []string{"tools"},
		Observation: domain.ProtocolProbeObservation{PoolObservation: domain.PoolObservation{HTTPStatus: 200, DurationMs: 123}, Usage: domain.Usage{Input: gatewayInt(11), Output: gatewayInt(4)}},
	}
	if err = s.SaveBusinessObservation(ctx, observed, now); err != nil {
		t.Fatal(err)
	}
	e, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "tools")
	if err != nil || e.Status != "passed" || e.Usage.Input == nil || e.PoolObservation.HTTPStatus != 200 {
		t.Fatalf("business observation not stored: %+v %v", e, err)
	}
	if err = s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "failed", "probe_failed", "coding_probe", snapshot, now.Add(time.Second), time.Hour); err != nil {
		t.Fatal(err)
	}
	e, err = s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "tools")
	if err != nil || e.Status != "failed" {
		t.Fatalf("failure not stored: %+v %v", e, err)
	}
	if e.Usage.Input != nil || e.Usage.Output != nil || e.PoolObservation.HTTPStatus != 0 || e.PoolObservation.DurationMs != 0 {
		t.Fatalf("stale observation survived a failed probe: %+v", e)
	}
}

func TestProtocolMigrationFrom12IsRepeatableAndKeepsOldBasicEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(path, vault)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	site, err := s.CreateSite(ctx, domain.Site{Name: "kept", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "kept", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "kept", "test-only", true)
	if err != nil {
		t.Fatal(err)
	}
	poolSetup(t, s, token, "chat")
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m", "chat", now)
	for _, q := range []string{`DROP TABLE protocol_evidence`, `DROP TABLE protocol_probe_turns`, `DELETE FROM schema_migrations WHERE name='protocol_evidence_v1'`, `PRAGMA user_version=12`} {
		if _, err = s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.DB.Close()
	for i := 0; i < 2; i++ {
		s, err = Open(path, vault)
		if err != nil {
			t.Fatal(err)
		}
		status, err := s.PoolStatus(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		if len(status.Probes) != 1 || status.Probes[0].Capabilities.Basic != "passed" || status.Probes[0].Capabilities.Streaming != "unverified" || status.Config.ProbeProfile != "" {
			t.Fatal("migration invented capability or enabled paid profile", status)
		}
		var version int
		if err = s.DB.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 16 {
			t.Fatal(version, err)
		}
		s.DB.Close()
	}
}

func TestCodingVisitConsumesOneBudgetAndCannotOverrideNewConfig(t *testing.T) {
	s, _, _, one, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	cfg := poolSetup(t, s, one, "chat")
	cfg.ProbeProfile = "coding"
	cfg.RefreshMinutes = 1440
	if err := s.SetPoolConfig(ctx, one, cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, one, "m", "chat", now)
	rate := 1.0
	if err := s.SetTokenGatewaySettings(ctx, one, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := s.ReservePoolWork(ctx, one, "http://example.com", now)
	if err != nil || !ok || job.Feature != "streaming" {
		t.Fatal(job, ok, err)
	}
	if _, ok, err = s.ReservePoolWork(ctx, one, "http://example.com", now); err != nil || ok {
		t.Fatal("uncommitted visit bypassed lease", ok, err)
	}
	cfg, err = s.PoolConfig(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TodayProbeRequests != 1 {
		t.Fatal("capability visit not budgeted", cfg)
	}
	cfg.Enabled = false
	if err = s.SetPoolConfig(ctx, one, cfg); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitCodingProbe(ctx, job, "passed", "", nil, now); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("stale worker wrote after disable", err)
	}
	v, err := s.ProtocolEvidence(ctx, one, "m", "chat", "chat", "streaming")
	if err != nil || v.Status != "unverified" {
		t.Fatal(v, err)
	}
}
