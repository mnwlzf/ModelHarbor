package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// A key-level runtime reason ("upstream account disabled", "status expired",
// ...) explains why a source cannot serve, but it must never make an old probe
// look like a verified capability on the current credential. The overview keeps
// such a source at "probe_required" so the card says 未验证 instead of 已验证.
func TestOverviewDoesNotDisguiseStaleProbeAsVerified(t *testing.T) {
	s, _, account, one, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := s.RefreshTokenModels(ctx, one, []string{"shared"}, true); err != nil {
		t.Fatal(err)
	}
	poolSetup(t, s, one, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, one, "shared", "chat", now)
	if _, err := s.DB.Exec(`UPDATE model_pool_probes SET valid_until=? WHERE token_id=? AND model='shared' AND protocol='chat'`, now.Add(-time.Minute).Unix(), one); err != nil {
		t.Fatal(err)
	}
	snapshot, err := json.Marshal(domain.ManagementSnapshot{
		Profile:  domain.ManagementProfile{ID: 77, Status: "disabled"},
		SyncedAt: now.UTC().Format(time.RFC3339Nano),
		Source:   "sub2api-management",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO account_management(account_id,snapshot,settings) VALUES(?,?,?) ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot,settings=excluded.settings`, account, string(snapshot), `{"autoSync":false,"intervalMinutes":30,"notes":""}`); err != nil {
		t.Fatal(err)
	}
	view := func() (string, string, string) {
		t.Helper()
		page, err := s.ModelPoolOverview(ctx, 1, 20, "shared")
		if err != nil {
			t.Fatal(err)
		}
		reason := ""
		for _, src := range page.Sources {
			if src.TokenID == one {
				reason = src.RuntimeReason
			}
		}
		for _, m := range page.Models {
			for _, src := range m.Sources {
				for _, p := range src.Protocols {
					if m.Name == "shared" && p.Protocol == "chat" {
						return p.RouteState, p.Capabilities.Basic, reason
					}
				}
			}
		}
		t.Fatalf("probe missing from overview: %+v", page.Models)
		return "", "", ""
	}
	state, basic, reason := view()
	if reason != "upstream_account_unavailable" {
		t.Fatalf("source reason not reported: %q", reason)
	}
	if state != "probe_required" {
		t.Fatalf("stale probe relabelled by the source reason: %s", state)
	}
	if basic == "passed" {
		t.Fatal("stale probe reported a verified basic capability")
	}
	// A fresh probe proves the capability; the blocked state is then shown next
	// to a verified capability, which is the "已验证但受阻" case.
	poolPass(t, s, one, "shared", "chat", now)
	state, basic, reason = view()
	if reason != "upstream_account_unavailable" {
		t.Fatalf("source reason lost after re-probe: %q", reason)
	}
	if state != "upstream_account_unavailable" {
		t.Fatalf("blocked source not explained after a fresh probe: %s", state)
	}
	if basic != "passed" {
		t.Fatalf("fresh probe not reported as verified: %s", basic)
	}
}
