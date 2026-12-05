package persistence

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

type evidenceKey struct{ model, client, upstream, feature string }
type evidenceView map[evidenceKey]domain.ProtocolEvidence
type queryRows interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Pages load only selected models and do not issue a query for every capability
// badge. The per-Key detail view is bounded by the model directory limit.
func loadEvidenceView(ctx context.Context, db queryRows, token int64, models []string, snapshot ProtocolSnapshot, now time.Time) (evidenceView, error) {
	out := evidenceView{}
	if len(models) == 0 {
		return out, nil
	}
	args := []any{token, snapshot.Credential, ProtocolEvidenceVersion, snapshot.Config, snapshot.Config}
	marks := make([]string, len(models))
	for i, model := range models {
		marks[i] = "?"
		args = append(args, model)
	}
	rows, err := db.QueryContext(ctx, `SELECT model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,observation FROM protocol_evidence WHERE token_id=? AND credential=? AND version=? AND (config='' OR ?='' OR config=?) AND model IN (`+strings.Join(marks, ",")+`) ORDER BY tested_at ASC`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var model, observation string
		var v domain.ProtocolEvidence
		var tested, valid int64
		if err = rows.Scan(&model, &v.ClientProtocol, &v.UpstreamProtocol, &v.Feature, &v.Status, &tested, &valid, &v.ErrorCode, &v.Source, &observation); err != nil {
			return out, err
		}
		v, err = finishProtocolEvidence(v, tested, valid, observation, now)
		if err != nil {
			return out, err
		}
		out[evidenceKey{model, v.ClientProtocol, v.UpstreamProtocol, v.Feature}] = v
	}
	return out, rows.Err()
}

func (v evidenceView) get(model, client, upstream, feature string) domain.ProtocolEvidence {
	if item, ok := v[evidenceKey{model, client, upstream, feature}]; ok {
		return item
	}
	return domain.ProtocolEvidence{ClientProtocol: client, UpstreamProtocol: upstream, Feature: feature, Status: "unverified"}
}
