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
	// The caller may pass a whole catalog (the overview computes every model's
	// reach before it pages), so the IN list is chunked to stay inside SQLite's
	// bound-parameter budget.
	for start := 0; start < len(models); start += poolNameChunk {
		chunk := models[start:min(start+poolNameChunk, len(models))]
		args := []any{token, snapshot.Credential, ProtocolEvidenceVersion, snapshot.Config, snapshot.Config}
		marks := make([]string, len(chunk))
		for i, model := range chunk {
			marks[i] = "?"
			args = append(args, model)
		}
		rows, err := db.QueryContext(ctx, `SELECT model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,observation FROM protocol_evidence WHERE token_id=? AND credential=? AND version=? AND (config='' OR ?='' OR config=?) AND model IN (`+strings.Join(marks, ",")+`) ORDER BY tested_at ASC`, args...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var model, observation string
			var v domain.ProtocolEvidence
			var tested, valid int64
			if err = rows.Scan(&model, &v.ClientProtocol, &v.UpstreamProtocol, &v.Feature, &v.Status, &tested, &valid, &v.ErrorCode, &v.Source, &observation); err != nil {
				rows.Close()
				return out, err
			}
			v, err = finishProtocolEvidence(v, tested, valid, observation, now)
			if err != nil {
				rows.Close()
				return out, err
			}
			out[evidenceKey{model, v.ClientProtocol, v.UpstreamProtocol, v.Feature}] = v
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (v evidenceView) get(model, client, upstream, feature string) domain.ProtocolEvidence {
	if item, ok := v[evidenceKey{model, client, upstream, feature}]; ok {
		return item
	}
	return domain.ProtocolEvidence{ClientProtocol: client, UpstreamProtocol: upstream, Feature: feature, Status: "unverified"}
}
