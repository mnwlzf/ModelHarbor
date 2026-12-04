package persistence

import (
	"context"
	"fmt"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestDeleteCascadePreservesEmptyManagedRoutes(t *testing.T) {
	for _, cascade := range []string{"account", "site"} {
		for _, enabled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/enabled=%t", cascade, enabled), func(t *testing.T) {
				s, site, account, token, _ := modelStore(t)
				ctx := context.Background()
				now := time.Now()
				const model = "shared"
				poolSetup(t, s, token, "chat")
				if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{model}, now); err != nil {
					t.Fatal(err)
				}
				poolPass(t, s, token, model, "chat", now)
				routes, err := s.Routes(ctx)
				if err != nil || len(routes) != 1 || !routes[0].Managed || len(routes[0].Channels) != 1 {
					t.Fatalf("initial managed route: %+v, %v", routes, err)
				}
				before := routes[0]
				if !enabled {
					if err := s.ChangeRouteState(ctx, before.ID, before.Version, &enabled); err != nil {
						t.Fatal(err)
					}
					before = currentRoute(t, s, before.ID)
				}
				legacyID, err := s.CreateRoute(ctx, domain.Route{Name: "legacy", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token, UpstreamModel: "legacy"}}})
				if err != nil {
					t.Fatal(err)
				}
				legacy := currentRoute(t, s, legacyID)

				var summary DeletionSummary
				if cascade == "account" {
					summary, err = s.DeleteAccountCascade(ctx, account)
				} else {
					summary, err = s.DeleteSiteCascade(ctx, site)
				}
				if err != nil {
					t.Fatal(err)
				}
				if summary.Accounts != 1 || summary.Keys != 2 || summary.Channels != 2 || summary.RoutesRetired != 1 {
					t.Fatalf("only the empty legacy route should retire: %+v", summary)
				}
				var deleted string
				if err := s.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, before.ID).Scan(&deleted); err != nil || deleted != "" {
					t.Fatalf("empty managed route archived: deleted_at=%q, %v", deleted, err)
				}
				empty := currentRoute(t, s, before.ID)
				if !empty.Managed || empty.Enabled != enabled || len(empty.Channels) != 0 || empty.Version != before.Version+1 {
					t.Fatalf("empty pool lost identity, enabled preference, or version: before=%+v after=%+v", before, empty)
				}
				if empty.Gateway == nil || len(empty.Gateway.Channels) != 0 {
					t.Fatalf("deleted source remains in gateway settings: %+v", empty.Gateway)
				}
				var legacyEnabled bool
				var legacyVersion int64
				if err := s.DB.QueryRow(`SELECT enabled,deleted_at,version FROM routes WHERE id=?`, legacyID).Scan(&legacyEnabled, &deleted, &legacyVersion); err != nil {
					t.Fatal(err)
				}
				if legacyEnabled || deleted == "" || legacyVersion != legacy.Version+1 {
					t.Fatalf("empty legacy route not archived: enabled=%t deleted_at=%q version=%d", legacyEnabled, deleted, legacyVersion)
				}
				if err := s.ReconcileModelPools(ctx, now); err != nil {
					t.Fatal(err)
				}
				if got := currentRoute(t, s, before.ID); got.Version != empty.Version || got.Enabled != enabled || len(got.Channels) != 0 {
					t.Fatalf("empty reconcile changed preserved pool: %+v", got)
				}

				// A genuinely new source must pass its own probe before rejoining the old route.
				replacementSite, err := s.CreateSite(ctx, domain.Site{Name: "replacement", Platform: "sub2api", BaseURL: "http://replacement.example.com", Enabled: true})
				if err != nil {
					t.Fatal(err)
				}
				replacementAccount, err := s.CreateAccount(ctx, domain.Account{SiteID: replacementSite, Name: "replacement", Enabled: true}, "")
				if err != nil {
					t.Fatal(err)
				}
				replacement, err := s.CreateAccountToken(ctx, replacementAccount, "replacement", "new-secret", false)
				if err != nil {
					t.Fatal(err)
				}
				poolSetup(t, s, replacement, "chat")
				if err := s.CommitPoolCatalog(ctx, poolJob(t, s, replacement), []string{model}, now); err != nil {
					t.Fatal(err)
				}
				if got := currentRoute(t, s, before.ID); len(got.Channels) != 0 {
					t.Fatalf("unprobed replacement published: %+v", got)
				}
				poolPass(t, s, replacement, model, "chat", now)
				if err := s.ReconcileModelPools(ctx, now); err != nil {
					t.Fatal(err)
				}
				recovered := currentRoute(t, s, before.ID)
				if recovered.Enabled != enabled || !recovered.Managed || recovered.Version <= empty.Version || len(recovered.Channels) != 1 || recovered.Channels[0].TokenID != replacement {
					t.Fatalf("verified replacement failed to reuse route and enabled preference: %+v", recovered)
				}
				if routes, err := s.Routes(ctx); err != nil || len(routes) != 1 || routes[0].ID != before.ID {
					t.Fatalf("replacement created another route: %+v, %v", routes, err)
				}

				// Explicit deletion is a tombstone, unlike temporary loss of all sources.
				if err := s.ChangeRouteState(ctx, recovered.ID, recovered.Version, nil); err != nil {
					t.Fatal(err)
				}
				var deletedVersion int64
				if err := s.DB.QueryRow(`SELECT deleted_at,version FROM routes WHERE id=?`, recovered.ID).Scan(&deleted, &deletedVersion); err != nil || deleted == "" {
					t.Fatalf("explicit deletion failed to leave tombstone: %q, %v", deleted, err)
				}
				poolPass(t, s, replacement, model, "chat", now.Add(time.Second))
				if err := s.ReconcileModelPools(ctx, now.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if routes, err := s.Routes(ctx); err != nil || len(routes) != 0 {
					t.Fatalf("explicitly deleted route resurrected: %+v, %v", routes, err)
				}
				var afterDeleted string
				var afterVersion int64
				if err := s.DB.QueryRow(`SELECT deleted_at,version FROM routes WHERE id=?`, recovered.ID).Scan(&afterDeleted, &afterVersion); err != nil {
					t.Fatal(err)
				}
				if afterDeleted != deleted || afterVersion != deletedVersion {
					t.Fatalf("probe/reconcile changed tombstone: deleted_at=%q version=%d", afterDeleted, afterVersion)
				}
			})
		}
	}
}

func TestDeleteCascadeBumpsAffectedLiveRouteVersions(t *testing.T) {
	for _, cascade := range []string{"account", "site"} {
		t.Run(cascade, func(t *testing.T) {
			s, site, account, token, _ := modelStore(t)
			ctx := context.Background()
			otherSite, err := s.CreateSite(ctx, domain.Site{Name: "other", Platform: "sub2api", BaseURL: "http://other.example.com", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			otherAccount, err := s.CreateAccount(ctx, domain.Account{SiteID: otherSite, Name: "other", Enabled: true}, "")
			if err != nil {
				t.Fatal(err)
			}
			other, err := s.CreateAccountToken(ctx, otherAccount, "other", "other-secret", false)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			for _, source := range []int64{token, other} {
				poolSetup(t, s, source, "chat")
				if err := s.CommitPoolCatalog(ctx, poolJob(t, s, source), []string{"shared"}, now); err != nil {
					t.Fatal(err)
				}
				poolPass(t, s, source, "shared", "chat", now)
			}
			routes, err := s.Routes(ctx)
			if err != nil || len(routes) != 1 {
				t.Fatalf("initial managed route: %+v, %v", routes, err)
			}
			managed := routes[0]
			legacyID, err := s.CreateRoute(ctx, domain.Route{Name: "legacy", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token, UpstreamModel: "legacy"}, {TokenID: other, UpstreamModel: "legacy"}}})
			if err != nil {
				t.Fatal(err)
			}
			legacy := currentRoute(t, s, legacyID)
			tombstoneID, err := s.CreateRoute(ctx, domain.Route{Name: "deleted", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token, UpstreamModel: "deleted"}}})
			if err != nil {
				t.Fatal(err)
			}
			tombstone := currentRoute(t, s, tombstoneID)
			if err := s.ChangeRouteState(ctx, tombstoneID, tombstone.Version, nil); err != nil {
				t.Fatal(err)
			}
			var deleted string
			var deletedVersion int64
			if err := s.DB.QueryRow(`SELECT deleted_at,version FROM routes WHERE id=?`, tombstoneID).Scan(&deleted, &deletedVersion); err != nil {
				t.Fatal(err)
			}
			if cascade == "account" {
				_, err = s.DeleteAccountCascade(ctx, account)
			} else {
				_, err = s.DeleteSiteCascade(ctx, site)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, before := range []domain.Route{managed, legacy} {
				got := currentRoute(t, s, before.ID)
				if got.Version != before.Version+1 || got.Enabled != before.Enabled || len(got.Channels) != 1 || got.Channels[0].TokenID != other {
					t.Fatalf("affected nonempty route must retain survivor and bump version once: before=%+v after=%+v", before, got)
				}
			}
			var afterDeleted string
			var afterVersion int64
			if err := s.DB.QueryRow(`SELECT deleted_at,version FROM routes WHERE id=?`, tombstoneID).Scan(&afterDeleted, &afterVersion); err != nil {
				t.Fatal(err)
			}
			if afterDeleted != deleted || afterVersion != deletedVersion {
				t.Fatalf("cascade changed already-deleted route: deleted_at=%q version=%d", afterDeleted, afterVersion)
			}
		})
	}
}
