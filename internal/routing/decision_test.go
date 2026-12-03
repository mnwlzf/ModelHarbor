package routing

import (
	"modelharbor/internal/domain"
	"testing"
)

func TestExplainEligibilityAndStablePriority(t *testing.T) {
	r := domain.Route{ID: 1, Name: "claude", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{SiteID: 1, UpstreamModel: "a", Priority: 20}, {SiteID: 2, UpstreamModel: "b", Priority: 10}, {SiteID: 3, UpstreamModel: "c", Priority: 10}}}
	d := Explain(r, []domain.Site{{ID: 1, Enabled: true, HasCredential: true}, {ID: 2, Enabled: false, HasCredential: true}})
	if len(d.Candidates) != 3 || d.Candidates[0].SiteID != 2 || d.Candidates[1].SiteID != 3 || d.Candidates[0].Eligible || d.Candidates[1].Eligible || !d.Candidates[2].Eligible {
		t.Fatalf("bad eligibility/order: %+v", d)
	}
}
