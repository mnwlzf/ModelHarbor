package persistence

import (
	"context"
	"time"
)

// CapabilitySiteCounts is one site's tally for a capability: how many of its
// (key, model, protocol) chains proved it, refuted it, or carry no verdict yet.
// It backs the per-site aggregation of the model pool and the observability read
// side; the verdict semantics themselves are unchanged.
type CapabilitySiteCounts struct {
	SiteID     int64 `json:"siteId"`
	Passed     int   `json:"passed"`
	Failed     int   `json:"failed"`
	Unverified int   `json:"unverified"`
}

// CapabilityBySite groups the evidence of one (model, upstream protocol,
// feature) by site. Rows written before site_id existed carry the documented
// default of 0 and stay in their own bucket instead of being attributed to an
// arbitrary site.
func (s *Store) CapabilityBySite(ctx context.Context, model, upstream, feature string) ([]CapabilitySiteCounts, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT site_id,status,COUNT(*) FROM protocol_evidence WHERE model=? AND upstream_protocol=? AND feature=? GROUP BY site_id,status ORDER BY site_id`, model, upstream, feature)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CapabilitySiteCounts{}
	index := map[int64]int{}
	for rows.Next() {
		var site int64
		var status string
		var n int
		if err = rows.Scan(&site, &status, &n); err != nil {
			return nil, err
		}
		at, ok := index[site]
		if !ok {
			at = len(out)
			index[site] = at
			out = append(out, CapabilitySiteCounts{SiteID: site})
		}
		// `retry` is the state machine's "undecided, re-check" verdict, so it is
		// counted as unverified rather than as a refutation.
		switch status {
		case "passed":
			out[at].Passed += n
		case "failed":
			out[at].Failed += n
		default:
			out[at].Unverified += n
		}
	}
	return out, rows.Err()
}

// SiteImageEvidence reports whether another key on the same site holds a live
// proof that this model accepts images on this upstream protocol.
//
// It is only a ranking hint. The token's own failure is applied as eligibility by
// the planner before any ranking runs, so a sibling's pass can never revive a
// chain that itself refuted the capability, and it can never make an excluded
// candidate eligible.
func (s *Store) SiteImageEvidence(ctx context.Context, siteID, tokenID int64, model, upstream string, now time.Time) (bool, error) {
	if siteID == 0 {
		// A row migrated from an older schema has no site: it can hint nothing.
		return false, nil
	}
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_evidence WHERE site_id=? AND token_id<>? AND model=? AND upstream_protocol=? AND feature='multimodal' AND status='passed' AND valid_until>?`, siteID, tokenID, model, upstream, now.Unix()).Scan(&n)
	return n > 0, err
}
