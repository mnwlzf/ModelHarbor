package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"modelharbor/internal/domain"
)

const profitRulesKey = "profit.rules"
const profitDSNKey = "profit.dsn"

// FR-BILL-036: 凭证与报表规则原子更新；读取设置不解密凭证。
func (s *Store) ProfitSettings(ctx context.Context) (domain.ProfitSettings, string, error) {
	settings := domain.ProfitSettings{ProfitRules: domain.ProfitRules{
		GroupIDs: []string{}, ExcludedGroupIDs: []string{}, ExcludedUsers: []domain.ProfitGroupUser{},
	}}
	var rules, cipher string
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT value FROM gateway_settings WHERE name=?), ''),
		COALESCE((SELECT value FROM gateway_settings WHERE name=?), '')`, profitRulesKey, profitDSNKey).Scan(&rules, &cipher)
	if err != nil {
		return settings, "", err
	}
	if rules != "" {
		if err := json.Unmarshal([]byte(rules), &settings.ProfitRules); err != nil {
			return settings, "", err
		}
	}
	settings.Configured = cipher != ""
	return settings, cipher, nil
}

func (s *Store) OpenProfitDSN(cipher string) (string, error) { return s.decrypt(cipher) }

func (s *Store) PutProfitSettings(ctx context.Context, rules domain.ProfitRules, dsn *string) (domain.ProfitSettings, error) {
	var view domain.ProfitSettings
	raw, err := json.Marshal(rules)
	if err != nil {
		return view, err
	}
	var cipher string
	if dsn != nil {
		cipher, err = s.encrypt(*dsn)
		if err != nil {
			return view, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	const upsert = `INSERT INTO gateway_settings(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`
	if _, err = tx.ExecContext(ctx, upsert, profitRulesKey, string(raw)); err != nil {
		return view, err
	}
	if dsn != nil {
		if _, err = tx.ExecContext(ctx, upsert, profitDSNKey, cipher); err != nil {
			return view, err
		}
	} else if err = tx.QueryRowContext(ctx, `SELECT value FROM gateway_settings WHERE name=?`, profitDSNKey).Scan(&cipher); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return view, err
	}
	return domain.ProfitSettings{Configured: cipher != "", ProfitRules: rules}, tx.Commit()
}

// ProfitCosts includes unseeded and unsupported attempts instead of silently omitting them.
// Cost observations are attributed by attempt time (request start is the legacy fallback).
func (s *Store) ProfitCosts(ctx context.Context, f ReportFilter, loc *time.Location) (map[string]*string, error) {
	start, end, err := reportWindowRange(f, loc)
	if err != nil {
		return nil, err
	}
	days, err := reportDayList(f, loc)
	if err != nil {
		return nil, err
	}
	probe, err := s.reportProbeConsumption(ctx, f, loc, start, end)
	if err != nil {
		return nil, err
	}
	totals := make(map[string]*big.Rat, len(days))
	unknown := make(map[string]bool)
	for _, day := range days {
		totals[day] = new(big.Rat)
		if p := probe.days[day]; p != nil {
			if p.actualOf() != nil {
				totals[day].Set(p.actualOf())
			}
			unknown[day] = p.view().Unpriced > 0
		}
	}
	// Request starts give the indexed upper bound; attempts from a prior request
	// can still start inside this window, including across a business-day boundary.
	rows, err := s.db.QueryContext(ctx, `SELECT r.started_at, a.status, a.data, COALESCE(p.status,''), COALESCE(p.billing,'{}')
		FROM proxy_requests r JOIN proxy_attempts a ON a.request_id=r.id
		LEFT JOIN billing_pending p ON p.request_id=a.request_id AND p.sequence=a.sequence
		WHERE r.started_at < ? AND (p.day BETWEEN ? AND ? OR
		COALESCE(json_extract(a.data,'$.startedAt'), r.started_at) >= ?)
		AND (p.request_id IS NOT NULL OR a.status='running' OR json_extract(a.data,'$.upstreamSent')=1)`,
		end.Format("2006-01-02T15:04:05"), f.Start, f.End, start.Format("2006-01-02T15:04:05"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var requestStart, attemptStatus, attemptJSON, status, billingJSON string
		if err := rows.Scan(&requestStart, &attemptStatus, &attemptJSON, &status, &billingJSON); err != nil {
			return nil, err
		}
		var data domain.AttemptData
		if err := json.Unmarshal([]byte(attemptJSON), &data); err != nil {
			return nil, err
		}
		at := reportParseTime(requestStart)
		if data.StartedAt != nil && !data.StartedAt.IsZero() {
			at = *data.StartedAt
		}
		if at.Before(start) || !at.Before(end) {
			continue
		}
		day := at.In(loc).Format("2006-01-02")
		if status == domain.BillingStatusNotApplicable || (status == "" && attemptStatus != "running" && data.HTTPStatus >= 400 && data.HTTPStatus < 500) {
			continue
		}
		var billing domain.UpstreamBilling
		if err := json.Unmarshal([]byte(billingJSON), &billing); err != nil {
			return nil, err
		}
		amount := reportAmount(billing.ActualCostUSD)
		if attemptStatus == "running" || status != domain.BillingStatusMatched || billing.CostSource != domain.CostSourceActual || amount == nil {
			unknown[day] = true
			continue
		}
		totals[day].Add(totals[day], amount)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]*string, len(days))
	for _, day := range days {
		if !unknown[day] {
			out[day] = reportRatText(totals[day])
		}
	}
	return out, nil
}
