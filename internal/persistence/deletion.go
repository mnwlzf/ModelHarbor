package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// DeletionSummary reports what a cascade delete removed or rebuilt.
type DeletionSummary struct {
	Accounts      int `json:"accounts"`
	Keys          int `json:"keys"`
	Channels      int `json:"channels"`
	RoutesRetired int `json:"routesRetired"`
}

// DeleteAccountCascade removes a local account, its keys and the route channels
// that referenced them. Empty managed pools retain their identity and enabled
// preference so verified replacement sources can rejoin. No upstream API is called.
func (s *Store) DeleteAccountCascade(ctx context.Context, accountID int64) (DeletionSummary, error) {
	unlock, err := s.LockAccount(ctx, accountID)
	if err != nil {
		return DeletionSummary{}, err
	}
	defer unlock()
	return s.deleteCascade(ctx, `id=?`, []any{accountID}, "")
}

// DeleteSiteCascade removes a site with all of its accounts and keys, then
// rebuilds the affected routes the same way.
func (s *Store) DeleteSiteCascade(ctx context.Context, siteID int64) (DeletionSummary, error) {
	unlock, err := s.LockAccount(ctx, -siteID)
	if err != nil {
		return DeletionSummary{}, err
	}
	defer unlock()
	accounts, err := s.Accounts(ctx, siteID)
	if err != nil {
		return DeletionSummary{}, err
	}
	for _, account := range accounts {
		unlock, e := s.LockAccount(ctx, account.ID)
		if e != nil {
			return DeletionSummary{}, e
		}
		defer unlock()
	}
	return s.deleteCascade(ctx, `site_id=?`, []any{siteID}, `site`)
}

func (s *Store) deleteCascade(ctx context.Context, accountWhere string, args []any, siteDelete string) (DeletionSummary, error) {
	summary := DeletionSummary{}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return summary, err
	}
	defer tx.Rollback()
	var siteID int64
	if siteDelete != "" {
		if err = tx.QueryRowContext(ctx, `SELECT id FROM sites WHERE id=?`, args[0]).Scan(&siteID); err != nil {
			return summary, err
		}
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE `+accountWhere, args...).Scan(&summary.Accounts); err != nil {
		return summary, err
	}
	if summary.Accounts == 0 && siteDelete == "" {
		return summary, sql.ErrNoRows
	}
	accountIDs := `SELECT id FROM accounts WHERE ` + accountWhere
	tokenIDs := `SELECT id FROM account_tokens WHERE account_id IN (` + accountIDs + `)`
	accountRows, err := tx.QueryContext(ctx, accountIDs, args...)
	if err != nil {
		return summary, err
	}
	ids := []int64{}
	for accountRows.Next() {
		var id int64
		if err = accountRows.Scan(&id); err != nil {
			accountRows.Close()
			return summary, err
		}
		ids = append(ids, id)
	}
	err = accountRows.Err()
	accountRows.Close()
	if err != nil {
		return summary, err
	}
	for _, id := range ids {
		if err = detachAccountBilling(ctx, tx, id, "account_deleted"); err != nil {
			return summary, err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=?`, fmt.Sprintf("account:%d", id)); err != nil {
			return summary, err
		}
	}

	type channelRef struct {
		id      int64
		routeID int64
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,route_id FROM route_channels WHERE token_id IN (`+tokenIDs+`)`, args...)
	if err != nil {
		return summary, err
	}
	refs := []channelRef{}
	for rows.Next() {
		var ref channelRef
		if err = rows.Scan(&ref.id, &ref.routeID); err != nil {
			rows.Close()
			return summary, err
		}
		refs = append(refs, ref)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return summary, err
	}
	summary.Channels = len(refs)
	removedByRoute := map[int64][]int64{}
	for _, ref := range refs {
		removedByRoute[ref.routeID] = append(removedByRoute[ref.routeID], ref.id)
		if _, err = tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=?`, fmt.Sprintf("channel:%d", ref.id)); err != nil {
			return summary, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM route_channels WHERE token_id IN (`+tokenIDs+`)`, args...); err != nil {
		return summary, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for routeID, removed := range removedByRoute {
		var remaining int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM route_channels WHERE route_id=? AND retired=0`, routeID).Scan(&remaining); err != nil {
			return summary, err
		}
		if err = pruneRouteSettings(ctx, tx, routeID, removed); err != nil {
			return summary, err
		}
		var managed bool
		if err = tx.QueryRowContext(ctx, `SELECT managed FROM routes WHERE id=?`, routeID).Scan(&managed); err != nil {
			return summary, err
		}
		if remaining == 0 && !managed {
			res, e := tx.ExecContext(ctx, `UPDATE routes SET enabled=0,deleted_at=?,version=version+1 WHERE id=? AND deleted_at=''`, now, routeID)
			if e != nil {
				return summary, e
			}
			if n, _ := res.RowsAffected(); n > 0 {
				summary.RoutesRetired++
			}
		} else {
			// Removing a source is not an explicit route deletion. Keep an empty
			// automatic pool and its switch state, but invalidate loaded drafts.
			if _, err = tx.ExecContext(ctx, `UPDATE routes SET version=version+1 WHERE id=? AND deleted_at=''`, routeID); err != nil {
				return summary, err
			}
		}
		// Preserve immutable reset audit rows with their original IDs.
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope IN (SELECT 'token:'||id FROM account_tokens WHERE account_id IN (`+accountIDs+`))`, args...); err != nil {
		return summary, err
	}
	// billing_options references accounts without ON DELETE CASCADE.
	for _, stmt := range []string{
		`DELETE FROM billing_options WHERE account_id IN (` + accountIDs + `)`,
		`DELETE FROM billing_tasks WHERE account_id IN (` + accountIDs + `)`,
	} {
		if _, err = tx.ExecContext(ctx, stmt, args...); err != nil {
			return summary, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM account_tokens WHERE account_id IN (`+accountIDs+`)`, args...)
	if err != nil {
		return summary, err
	}
	keys, _ := res.RowsAffected()
	summary.Keys = int(keys)
	if _, err = tx.ExecContext(ctx, `DELETE FROM accounts WHERE `+accountWhere, args...); err != nil {
		return summary, err
	}
	if siteDelete != "" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM sites WHERE id=?`, siteID); err != nil {
			return summary, err
		}
	}
	return summary, tx.Commit()
}

// pruneRouteSettings drops removed channel entries so the stored gateway
// settings never reference a deleted candidate.
func pruneRouteSettings(ctx context.Context, tx *sql.Tx, routeID int64, removed []int64) error {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, routeID).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg domain.RouteGatewaySettings
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return nil
	}
	drop := map[int64]bool{}
	for _, id := range removed {
		drop[id] = true
	}
	kept := make([]domain.ChannelGatewaySettings, 0, len(cfg.Channels))
	for _, channel := range cfg.Channels {
		if !drop[channel.ChannelID] {
			kept = append(kept, channel)
		}
	}
	cfg.Channels = kept
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE route_gateway_settings SET settings=? WHERE route_id=?`, string(data), routeID)
	return err
}

func placeholders(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func anySlice(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

var _ = fmt.Sprintf
