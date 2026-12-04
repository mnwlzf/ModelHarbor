package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strconv"
	"time"

	"modelharbor/internal/domain"
)

// initializeImportedKeyDefaults is only for newly imported, secret-bearing keys
// after SaveManagementSnapshot has verified the management credential and account
// identity. It neither fetches upstream data nor stores the invocation secret.
// Existing settings, including explicit pool disablement, are never overwritten.
type skipFirstPoolKey struct{}

// WithSkipFirstPool suppresses the one-time asynchronous first-check lane for
// imports whose caller explicitly requested skipping model fetch.
func WithSkipFirstPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipFirstPoolKey{}, true)
}

func initializeImportedKeyDefaults(ctx context.Context, tx *sql.Tx, tokenID int64, key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time) error {
	cfg := defaultPoolConfig()
	cfg.Enabled, cfg.AutoProbe = true, true
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,version,config) VALUES(?,?,?) ON CONFLICT(token_id) DO NOTHING`, tokenID, cfg.Version, string(raw)); err != nil {
		return err
	}
	billing := importedKeyBilling(key, snapshot, now)
	raw, err = json.Marshal(billing)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO NOTHING`, tokenID, string(raw)); err != nil {
		return err
	}
	status := "pending"
	if skip, _ := ctx.Value(skipFirstPoolKey{}).(bool); skip {
		status = "skipped"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO model_pool_first_queue(token_id,credential,status,expires_at) SELECT id,credential,?,? FROM account_tokens WHERE id=? AND credential<>'' ON CONFLICT(token_id) DO NOTHING`, status, now.Add(24*time.Hour).Unix(), tokenID)
	return err
}

func importedKeyBilling(key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time) domain.TokenGatewaySettings {
	v := domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "sub2api_management_import", MaxAccountInflight: 2, MaxKeyInflight: 2}
	if snapshot.Source != "sub2api-management" || snapshot.Profile.ID <= 0 || snapshot.Profile.Status != "active" || key.ID <= 0 || key.Status != "active" || key.GroupID == nil || *key.GroupID <= 0 {
		return v
	}
	until := now.Add(time.Hour)
	if key.ExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339, key.ExpiresAt)
		if err != nil || !now.Before(expires) {
			return v
		}
		if expires.Before(until) {
			until = expires
		}
	}
	var group *domain.ManagementGroup
	for i := range snapshot.Groups {
		if snapshot.Groups[i].ID == *key.GroupID {
			if group != nil { // Ambiguous group identity must not authorize probes.
				return v
			}
			group = &snapshot.Groups[i]
		}
	}
	if group == nil || group.Status != "active" {
		return v
	}
	v.GroupID = strconv.FormatInt(group.ID, 10)
	switch group.SubscriptionType {
	case "standard":
		v.BillingMode = "balance"
	case "subscription":
		v.BillingMode = "subscription"
	default:
		return v
	}
	if group.Rate != nil && !math.IsNaN(*group.Rate) && !math.IsInf(*group.Rate, 0) && *group.Rate >= 0 && *group.Rate <= 100000 {
		rate := *group.Rate
		v.GroupRate = &rate
	}
	// Account-specific and peak multipliers are not token billing evidence.
	// Leave EffectiveRate unknown rather than manufacturing an effective price.
	v.ValidUntil = until.UTC().Format(time.RFC3339)
	return v
}
