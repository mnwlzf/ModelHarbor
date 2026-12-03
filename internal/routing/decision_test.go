package routing

import (
	"modelharbor/internal/domain"
	"testing"
)

func TestExplainEligibilityAndStablePriority(t *testing.T) {
	r := domain.Route{ID: 1, Name: "claude", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: 1, AccountID: 10, SiteID: 100, SiteName: "Site", AccountName: "A", TokenName: "Primary", Platform: "sub2api", SiteEnabled: true, AccountEnabled: true, TokenEnabled: true, HasKey: true, UpstreamModel: "a", Priority: 20}, {TokenID: 2, AccountID: 10, SiteID: 100, SiteName: "Site", AccountName: "A", TokenName: "Backup", Platform: "sub2api", SiteEnabled: true, AccountEnabled: true, TokenEnabled: false, HasKey: true, UpstreamModel: "b", Priority: 10}, {TokenID: 3, AccountID: 11, SiteID: 101, SiteName: "Other", AccountName: "B", TokenName: "Key", Platform: "new-api", SiteEnabled: false, AccountEnabled: true, TokenEnabled: true, HasKey: true, UpstreamModel: "c", Priority: 10}}}
	d := Explain(r)
	if len(d.Candidates) != 3 || d.Candidates[0].TokenID != 2 || d.Candidates[1].TokenID != 3 || d.Candidates[0].Eligible || d.Candidates[1].Eligible || !d.Candidates[2].Eligible {
		t.Fatalf("bad eligibility/order: %+v", d)
	}
}
