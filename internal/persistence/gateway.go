package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

var ErrBudget = errors.New("budget exceeded or unknown consumption remains reserved")
var ErrKeyDisabled = errors.New("downstream key disabled")
var ErrRPM = errors.New("downstream key rate limit exceeded")

func canonicalRequestTime(raw string) (string, error) {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", err
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z"), nil
}

func (s *Store) migrateGateway() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS downstream_keys(id INTEGER PRIMARY KEY,key_hash TEXT NOT NULL UNIQUE,policy TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS token_gateway_settings(token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,settings TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS route_gateway_settings(route_id INTEGER PRIMARY KEY REFERENCES routes(id) ON DELETE CASCADE,settings TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS proxy_requests(id TEXT PRIMARY KEY,key_id INTEGER NOT NULL REFERENCES downstream_keys(id),route_id INTEGER NOT NULL,started_at TEXT NOT NULL,status TEXT NOT NULL,reserved_micro INTEGER NOT NULL DEFAULT 0,settled_micro INTEGER NOT NULL DEFAULT 0,data TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS proxy_requests_time_idx ON proxy_requests(started_at DESC,id DESC)`,
		`CREATE INDEX IF NOT EXISTS proxy_requests_key_time_idx ON proxy_requests(key_id,started_at)`,
		`CREATE TABLE IF NOT EXISTS proxy_attempts(request_id TEXT NOT NULL REFERENCES proxy_requests(id),sequence INTEGER NOT NULL,token_id INTEGER NOT NULL,channel_id INTEGER NOT NULL,status TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(request_id,sequence))`,
		`CREATE INDEX IF NOT EXISTS proxy_attempts_channel_idx ON proxy_attempts(channel_id)`,
		`CREATE TABLE IF NOT EXISTS gateway_cooldowns(scope TEXT PRIMARY KEY,until_at TEXT NOT NULL,reason TEXT NOT NULL)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// Soft delete keeps request history (proxy_requests references this table).
	// secret holds the client key sealed with the master key so an operator can
	// hand it to a downstream tool again; keys issued before this column existed
	// keep an empty value and can only be rotated.
	return s.requireColumns("downstream_keys", map[string]string{"deleted_at": "TEXT NOT NULL DEFAULT ''", "secret": "TEXT NOT NULL DEFAULT ''"})
}

// ErrKeySecretUnavailable marks a key whose secret was never stored, which is
// the case for every key issued before secrets became retrievable.
var ErrKeySecretUnavailable = errors.New("downstream key secret was never stored")

func downstreamKeyContext(id int64) string { return fmt.Sprintf("downstream-key:%d", id) }

// DeleteDownstreamKey retires a client key: it can no longer authenticate and
// is hidden from the list, while historical requests keep their reference.
func (s *Store) DeleteDownstreamKey(ctx context.Context, id int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRowContext(ctx, `SELECT policy FROM downstream_keys WHERE id=? AND deleted_at=''`, id).Scan(&raw); err != nil {
		return err
	}
	var p domain.KeyPolicy
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return err
	}
	p.Revoked = true
	p.Enabled = false
	updated, err := json.Marshal(p)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE downstream_keys SET policy=?,deleted_at=?,secret='' WHERE id=? AND deleted_at=''`, string(updated), time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func (s *Store) CreateDownstreamKey(ctx context.Context, p domain.KeyPolicy) (domain.KeyPolicy, string, error) {
	plain, err := secure.Token("mh_sk_")
	if err != nil {
		return p, "", err
	}
	// Client keys select candidates dynamically, never pin route identities.
	p.RouteIDs = []int64{}
	p.FollowModelPool = false
	p.Prefix = plain[:14]
	p.Enabled = true
	p.Revoked = false
	p.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return p, "", err
	}
	defer tx.Rollback()
	raw, _ := json.Marshal(p)
	r, err := tx.ExecContext(ctx, "INSERT INTO downstream_keys(key_hash,policy) VALUES(?,?)", secure.Hash(plain), string(raw))
	if err != nil {
		return p, "", err
	}
	p.ID, err = r.LastInsertId()
	if err != nil {
		return p, "", err
	}
	raw, _ = json.Marshal(p)
	sealed, err := sealDownstreamSecret(s.Vault, p.ID, plain)
	if err != nil {
		return p, "", err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE downstream_keys SET policy=?,secret=? WHERE id=?", string(raw), sealed, p.ID); err != nil {
		return p, "", err
	}
	return p, plain, tx.Commit()
}

// sealDownstreamSecret stores the key so it can be shown again. A store opened
// without a vault (tests, read-only tooling) keeps the key unrecoverable.
func sealDownstreamSecret(vault *secure.Vault, id int64, plain string) (string, error) {
	if vault == nil {
		return "", nil
	}
	return vault.Seal(plain, downstreamKeyContext(id))
}

// RevealDownstreamKey returns the stored client key. It is the same value the
// gateway authenticates, so what an operator copies is what a tool can use.
func (s *Store) RevealDownstreamKey(ctx context.Context, id int64) (string, error) {
	var sealed string
	if err := s.DB.QueryRowContext(ctx, "SELECT secret FROM downstream_keys WHERE id=? AND deleted_at=''", id).Scan(&sealed); err != nil {
		return "", err
	}
	if sealed == "" || s.Vault == nil {
		return "", ErrKeySecretUnavailable
	}
	return s.Vault.Open(sealed, downstreamKeyContext(id))
}

// RotateDownstreamKey issues a new secret for an existing policy. The previous
// secret stops authenticating immediately; limits, scope and history stay.
func (s *Store) RotateDownstreamKey(ctx context.Context, id int64) (domain.KeyPolicy, string, error) {
	var p domain.KeyPolicy
	plain, err := secure.Token("mh_sk_")
	if err != nil {
		return p, "", err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return p, "", err
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=? AND deleted_at=''", id).Scan(&raw); err != nil {
		return p, "", err
	}
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return p, "", err
	}
	sealed, err := sealDownstreamSecret(s.Vault, id, plain)
	if err != nil {
		return p, "", err
	}
	p.Prefix = plain[:14]
	updated, err := json.Marshal(p)
	if err != nil {
		return p, "", err
	}
	res, err := tx.ExecContext(ctx, "UPDATE downstream_keys SET key_hash=?,policy=?,secret=? WHERE id=? AND deleted_at=''", secure.Hash(plain), string(updated), sealed, id)
	if err != nil {
		return p, "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return p, "", sql.ErrNoRows
	}
	return p, plain, tx.Commit()
}

// DownstreamKeyRow is a listed key plus whether its secret can still be shown.
type DownstreamKeyRow struct {
	Policy    domain.KeyPolicy
	HasSecret bool
}

func (s *Store) DownstreamKeys(ctx context.Context) ([]DownstreamKeyRow, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT policy,secret<>'' FROM downstream_keys WHERE deleted_at='' ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DownstreamKeyRow{}
	for rows.Next() {
		var raw string
		var hasSecret bool
		var p domain.KeyPolicy
		if err = rows.Scan(&raw, &hasSecret); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		items = append(items, DownstreamKeyRow{Policy: p, HasSecret: hasSecret})
	}
	return items, rows.Err()
}

// KeyUsage is what a client key currently holds: every request counts, and the
// amount is the budget the gateway has reserved plus what it settled.
type KeyUsage struct {
	RequestCount int64
	UsedMicro    int64
}

func (s *Store) DownstreamKeyUsage(ctx context.Context) (map[int64]KeyUsage, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT key_id,COUNT(*),COALESCE(SUM(reserved_micro+settled_micro),0) FROM proxy_requests GROUP BY key_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	usage := map[int64]KeyUsage{}
	for rows.Next() {
		var id int64
		var v KeyUsage
		if err = rows.Scan(&id, &v.RequestCount, &v.UsedMicro); err != nil {
			return nil, err
		}
		usage[id] = v
	}
	return usage, rows.Err()
}
func (s *Store) DownstreamKey(ctx context.Context, id int64) (domain.KeyPolicy, error) {
	var p domain.KeyPolicy
	var raw string
	err := s.DB.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=?", id).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
	}
	return p, err
}
func (s *Store) AuthenticateDownstream(ctx context.Context, key string) (domain.KeyPolicy, error) {
	var raw string
	var p domain.KeyPolicy
	err := s.DB.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE key_hash=? AND deleted_at=''", secure.Hash(key)).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
	}
	if err == nil {
		err = checkPolicy(p)
	}
	return p, err
}
func checkPolicy(p domain.KeyPolicy) error {
	if !p.Enabled || p.Revoked {
		return ErrKeyDisabled
	}
	if p.ExpiresAt != "" {
		t, e := time.Parse(time.RFC3339, p.ExpiresAt)
		if e != nil || !time.Now().Before(t) {
			return ErrKeyDisabled
		}
	}
	return nil
}
func (s *Store) SetDownstreamState(ctx context.Context, id int64, enabled *bool, revoke bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	var p domain.KeyPolicy
	if err = tx.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=?", id).Scan(&raw); err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return err
	}
	if revoke {
		p.Revoked = true
		p.Enabled = false
	} else if enabled != nil {
		if p.Revoked && *enabled {
			return ErrKeyDisabled
		}
		p.Enabled = *enabled
	}
	rawBytes, _ := json.Marshal(p)
	if _, err = tx.ExecContext(ctx, "UPDATE downstream_keys SET policy=? WHERE id=?", string(rawBytes), id); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) TokenGatewaySettings(ctx context.Context, id int64) (domain.TokenGatewaySettings, error) {
	var v domain.TokenGatewaySettings
	var raw string
	err := s.DB.QueryRowContext(ctx, "SELECT settings FROM token_gateway_settings WHERE token_id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "unverified", MaxAccountInflight: 2, MaxKeyInflight: 2}, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &v)
	}
	return v, err
}
func (s *Store) SetTokenGatewaySettings(ctx context.Context, id int64, v domain.TokenGatewaySettings) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings", id, string(raw))
	return err
}
func (s *Store) RouteGatewaySettings(ctx context.Context, r domain.Route) (domain.RouteGatewaySettings, error) {
	routes, err := s.Routes(ctx)
	if err != nil {
		return domain.RouteGatewaySettings{}, err
	}
	for _, current := range routes {
		if current.ID == r.ID {
			return *current.Gateway, nil
		}
	}
	return domain.RouteGatewaySettings{}, sql.ErrNoRows
}
func (s *Store) SetRouteGatewaySettings(ctx context.Context, id int64, v domain.RouteGatewaySettings) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int64
	if err = tx.QueryRowContext(ctx, `SELECT version FROM routes WHERE id=? AND deleted_at=''`, id).Scan(&version); err != nil {
		return err
	}
	if v.Version < 1 || version != v.Version {
		return ErrRouteConflict
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,retired FROM route_channels WHERE route_id=?`, id)
	if err != nil {
		return err
	}
	live := map[int64]bool{}
	retired := map[int64]bool{}
	for rows.Next() {
		var id int64
		var wasRetired bool
		if err = rows.Scan(&id, &wasRetired); err != nil {
			rows.Close()
			return err
		}
		if wasRetired {
			retired[id] = true
		} else {
			live[id] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// Only live channels may be edited. Retired entries are preserved below so a
	// save from a page that cannot see them does not erase their settings, and a
	// payload that still carries one must not replace that preserved copy: that was
	// how a page could rewrite a channel which is no longer routable.
	incoming := make([]domain.ChannelGatewaySettings, 0, len(v.Channels))
	seen := map[int64]bool{}
	for _, c := range v.Channels {
		if retired[c.ChannelID] {
			continue
		}
		if !live[c.ChannelID] {
			return ErrRouteConflict
		}
		if seen[c.ChannelID] {
			// One settings entry per channel. A duplicate used to pass whenever the
			// payload also omitted another live channel, and the saved list then held
			// the same channel twice with the other one missing.
			return ErrRouteConflict
		}
		seen[c.ChannelID] = true
		var auto bool
		if err = tx.QueryRowContext(ctx, `SELECT auto_managed FROM route_channels WHERE id=?`, c.ChannelID).Scan(&auto); err != nil {
			return err
		}
		if auto {
			var raw string
			if err = tx.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, id).Scan(&raw); err != nil {
				return err
			}
			var old domain.RouteGatewaySettings
			if err = json.Unmarshal([]byte(raw), &old); err != nil {
				return err
			}
			matched := false
			for _, previous := range old.Channels {
				if previous.ChannelID == c.ChannelID && previous.Protocol == c.Protocol && slices.Equal(previous.Protocols, c.Protocols) {
					matched = true
					break
				}
			}
			if !matched {
				return ErrPoolManaged
			}
		}
		incoming = append(incoming, c)
	}
	if len(seen) != len(live) {
		return ErrRouteConflict
	}
	v.Channels = incoming
	// Merge preserved retired channel settings back into the saved list.
	var stored domain.RouteGatewaySettings
	var storedRaw string
	err = tx.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, id).Scan(&storedRaw)
	if err == nil {
		if err = json.Unmarshal([]byte(storedRaw), &stored); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	present := map[int64]bool{}
	for _, c := range v.Channels {
		present[c.ChannelID] = true
	}
	for _, c := range stored.Channels {
		if (retired[c.ChannelID] || live[c.ChannelID]) && !present[c.ChannelID] {
			v.Channels = append(v.Channels, c)
		}
	}
	if !routeStrategyValid(v.Strategy) {
		return ErrRouteChannel
	}
	v.Version = 0
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id,settings) VALUES(?,?) ON CONFLICT(route_id) DO UPDATE SET settings=excluded.settings`, id, string(raw)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routes SET scheduling_strategy=?,version=version+1 WHERE id=?`, v.Strategy, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) BeginProxyRequest(ctx context.Context, v domain.ProxyRequest) error {
	var stampErr error
	v.StartedAt, stampErr = canonicalRequestTime(v.StartedAt)
	if stampErr != nil {
		return stampErr
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var p domain.KeyPolicy
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=?", v.KeyID).Scan(&raw); err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return err
	}
	if err = checkPolicy(p); err != nil {
		return err
	}
	if p.BudgetMicro != nil {
		var used int64
		if err = tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(reserved_micro+settled_micro),0) FROM proxy_requests WHERE key_id=?", v.KeyID).Scan(&used); err != nil {
			return err
		}
		if used >= *p.BudgetMicro || v.ReservedMicro > *p.BudgetMicro-used {
			return ErrBudget
		}
	}
	// The RPM window is evaluated inside the same transaction that inserts the
	// admission row. A separate pre-check let concurrent requests all count the
	// old window and pass together. Requests admitted but never sent upstream
	// (no attempt) are excluded; a still-running admission counts so a burst
	// cannot slip past the limit while earlier requests are still planning.
	if p.MaxRpm > 0 {
		since, stampErr := canonicalRequestTime(time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano))
		if stampErr != nil {
			return stampErr
		}
		var recent int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM proxy_requests r WHERE r.key_id=? AND r.started_at>=? AND (r.status='running' OR EXISTS(SELECT 1 FROM proxy_attempts a WHERE a.request_id=r.id))`, v.KeyID, since).Scan(&recent); err != nil {
			return err
		}
		if recent >= p.MaxRpm {
			return ErrRPM
		}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,reserved_micro,data) VALUES(?,?,?,?,?,?,?)", v.ID, v.KeyID, v.RouteID, v.StartedAt, v.Status, v.ReservedMicro, string(data))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ReserveAttempt checks the full request reservation on every upstream attempt.
// Unknown earlier costs remain reserved; retries cannot reuse possibly spent funds.
func (s *Store) ReserveAttempt(ctx context.Context, requestID string, amount int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var keyID, old int64
	var status string
	if err = tx.QueryRowContext(ctx, "SELECT key_id,reserved_micro,status FROM proxy_requests WHERE id=?", requestID).Scan(&keyID, &old, &status); err != nil {
		return err
	}
	if status != "running" {
		return fmt.Errorf("request not running")
	}
	var raw string
	var p domain.KeyPolicy
	if err = tx.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=?", keyID).Scan(&raw); err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return err
	}
	if err = checkPolicy(p); err != nil {
		return err
	}
	// The budget is re-checked even when the reservation does not grow: a
	// zero-priced candidate reserves nothing, so gating on `amount > old` let it
	// through after the budget had been consumed by concurrent requests.
	if p.BudgetMicro != nil {
		var used int64
		if err = tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(reserved_micro+settled_micro),0) FROM proxy_requests WHERE key_id=?", keyID).Scan(&used); err != nil {
			return err
		}
		if used >= *p.BudgetMicro || amount-old > *p.BudgetMicro-used {
			return ErrBudget
		}
	}
	if amount > old {
		if _, err = tx.ExecContext(ctx, "UPDATE proxy_requests SET reserved_micro=? WHERE id=?", amount, requestID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ErrAttemptStale means the candidate stopped being eligible between planning
// and the durable attempt record. The caller should pick another candidate
// instead of sending the request.
var ErrAttemptStale = errors.New("candidate is no longer eligible")

// KeyBudgetUsed returns the reserved plus settled micro of a downstream key.
// Planning needs it to filter candidates that no longer fit the total budget.
func (s *Store) KeyBudgetUsed(ctx context.Context, keyID int64) (int64, error) {
	var used int64
	err := s.DB.QueryRowContext(ctx, "SELECT COALESCE(SUM(reserved_micro+settled_micro),0) FROM proxy_requests WHERE key_id=?", keyID).Scan(&used)
	return used, err
}

// AdjustRequestReserve shrinks a request's durable reservation after an attempt
// was proven to cost nothing, so retries do not double-count the amount.
func (s *Store) AdjustRequestReserve(ctx context.Context, requestID string, delta int64) error {
	if delta <= 0 {
		return nil
	}
	_, err := s.DB.ExecContext(ctx, "UPDATE proxy_requests SET reserved_micro=MAX(0,reserved_micro-?) WHERE id=? AND status='running'", delta, requestID)
	return err
}

// automaticRecoveryTx is Store.AutomaticRecovery evaluated inside an open
// transaction. The planner asks the same question outside the attempt
// transaction, so the durable record has to answer it from its own snapshot:
// reading it through s.DB would see a different (already committed) state and
// could re-admit the attempt the planner had just excluded.
func automaticRecoveryTx(ctx context.Context, tx *sql.Tx, token int64, model, protocol string) (bool, error) {
	if token <= 0 || model == "" || protocol == "" {
		return false, nil
	}
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*)>0 FROM model_pool_config c JOIN model_pool_probes p ON p.token_id=c.token_id JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE c.token_id=? AND p.model=? AND p.protocol=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND json_extract(c.config,'$.enabled')=1 AND json_extract(c.config,'$.autoProbe')=1 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=p.protocol)`, token, model, protocol).Scan(&enabled)
	return enabled, err
}

// checkAttemptEligible re-validates the candidate inside the attempt transaction.
// Everything the planner checked outside a transaction can change in between.
func checkAttemptEligible(ctx context.Context, tx *sql.Tx, a domain.ProxyAttempt, now time.Time) error {
	var disabled, retired, routeEnabled, autoManaged int
	var deleted string
	err := tx.QueryRowContext(ctx, `SELECT rc.disabled,rc.retired,r.enabled,r.deleted_at,rc.auto_managed FROM route_channels rc JOIN routes r ON r.id=rc.route_id WHERE rc.id=?`, a.ChannelID).Scan(&disabled, &retired, &routeEnabled, &deleted, &autoManaged)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAttemptStale
	}
	if err != nil {
		return err
	}
	if disabled != 0 || retired != 0 || routeEnabled != 1 || deleted != "" {
		return ErrAttemptStale
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND t.enabled=1 AND t.credential<>'' AND acc.enabled=1 AND s.enabled=1
		FROM token_models m JOIN account_tokens t ON t.id=m.token_id JOIN accounts acc ON acc.id=t.account_id JOIN sites s ON s.id=acc.site_id
		WHERE m.token_id=? AND m.name=?`, a.TokenID, a.UpstreamModel).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAttemptStale
	}
	if err != nil {
		return err
	}
	if !active {
		return ErrAttemptStale
	}
	// Cooldown instants are compared in Go. until_at is stored as RFC3339Nano
	// with variable-arity fractions, so a string comparison both accepted live
	// cooldowns with fractional seconds and rejected expired whole-second ones.
	//
	// A cooldown that is still running blocks the attempt outright. An expired
	// one is not a free pass either: while the paid recovery probe is enabled the
	// planner keeps the candidate out of rotation as upstream_recovery_pending
	// until a probe proves the cooldown cleared. That decision is taken outside
	// this transaction, so a cooldown that expired - or an autoProbe that was
	// switched on - between planning and this record used to admit a business
	// request without the probe ever running. The probe has its own path and never
	// calls RecordAttemptStart, so re-asking the question inside this transaction
	// cannot block recovery; with autoProbe disabled the expired cooldown keeps its
	// old meaning (ordinary scheduling) and the attempt is admitted.
	rows, err := tx.QueryContext(ctx, `SELECT scope,until_at FROM gateway_cooldowns WHERE scope IN (?,?,?)`,
		fmt.Sprintf("account:%d", a.AccountID), fmt.Sprintf("token:%d", a.TokenID), fmt.Sprintf("channel:%d", a.ChannelID))
	if err != nil {
		return err
	}
	expiredCooldown := false
	for rows.Next() {
		var scope, until string
		if err = rows.Scan(&scope, &until); err != nil {
			rows.Close()
			return err
		}
		at, parseErr := time.Parse(time.RFC3339Nano, until)
		if parseErr != nil || now.Before(at) {
			rows.Close()
			return ErrAttemptStale
		}
		expiredCooldown = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if expiredCooldown {
		pending, err := automaticRecoveryTx(ctx, tx, a.TokenID, a.UpstreamModel, a.UpstreamProtocol)
		if err != nil {
			return err
		}
		if pending {
			return ErrAttemptStale
		}
	}
	// Capability evidence can change between planning and the durable attempt
	// (a probe revokes it, the credential or endpoint rotates). Re-check it in
	// the same transaction that records the attempt.
	ready, err := modelProtocolReadyTx(ctx, tx, a.TokenID, a.UpstreamModel, a.Protocol, a.UpstreamProtocol, now, autoManaged != 0)
	if err != nil {
		return err
	}
	if !ready {
		return ErrAttemptStale
	}
	// The planner also gates advanced capabilities (streaming, tools, reasoning,
	// continuation) on per-feature evidence. That evidence is read outside this
	// transaction, so a probe that revokes a capability in between must not let
	// the request reach the upstream with a capability it can no longer serve.
	features := attemptCapabilities(a)
	if len(features) > 0 {
		snapshot, err := protocolSnapshot(ctx, tx, a.TokenID)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, feature := range features {
			if seen[feature] {
				continue
			}
			seen[feature] = true
			evidence, err := protocolEvidence(ctx, tx, a.TokenID, a.UpstreamModel, a.Protocol, a.UpstreamProtocol, feature, snapshot, now)
			if err != nil {
				return err
			}
			if evidence.Status != "passed" {
				return ErrAttemptStale
			}
		}
	}
	// The planner blocks a soft dimension (media, hosted search) that this exact
	// chain rejected within the last day. That evidence can also be written between
	// planning and this record, so the re-check applies the same rule instead of
	// skipping soft dimensions entirely.
	if soft := attemptSoftCapabilities(a); len(soft) > 0 {
		snapshot, err := protocolSnapshot(ctx, tx, a.TokenID)
		if err != nil {
			return err
		}
		for _, feature := range soft {
			evidence, err := protocolEvidence(ctx, tx, a.TokenID, a.UpstreamModel, a.Protocol, a.UpstreamProtocol, feature, snapshot, now)
			if err != nil {
				return err
			}
			if evidence.Status == "failed" && softFailureFresh(evidence.TestedAt, now) {
				return ErrAttemptStale
			}
		}
	}
	var settings string
	err = tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, a.TokenID).Scan(&settings)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAttemptStale
	}
	if err != nil {
		return err
	}
	var ts domain.TokenGatewaySettings
	if json.Unmarshal([]byte(settings), &ts) != nil {
		return ErrAttemptStale
	}
	until, parseErr := time.Parse(time.RFC3339, ts.ValidUntil)
	if parseErr != nil || !now.Before(until) || ts.BillingMode != "balance" {
		return ErrAttemptStale
	}
	if reason, e := upstreamStatusReason(ctx, tx, a.TokenID, now); e != nil {
		return e
	} else if reason != "" {
		return ErrAttemptStale
	}
	return nil
}

// attemptCapabilities returns the capability evidence the decision required, in
// the same terms the planner used. `basic` is only an evidence feature for a
// converted request (a native path is covered by model/pool readiness), and the
// soft dimensions (multimodal, web_search) are never gated on missing evidence
// because the prober deliberately never sends media or hosted search.
func attemptCapabilities(a domain.ProxyAttempt) []string {
	out := []string{}
	for _, feature := range a.Decision.RequiredCapabilities {
		switch feature {
		case "basic":
			if a.Protocol == a.UpstreamProtocol {
				continue
			}
		case "multimodal", "web_search":
			continue
		}
		if validFeature(feature) {
			out = append(out, feature)
		}
	}
	return out
}

// SoftCapabilityWindow is how long a rejected soft capability (media, hosted
// search) keeps one chain out of rotation. The planner and the durable attempt
// re-check must use the same window, so it lives here.
const SoftCapabilityWindow = 24 * time.Hour

// attemptSoftCapabilities returns the soft dimensions the decision required. They
// are never gated on missing evidence, because the prober deliberately sends text
// only; they are gated on a fresh rejection.
func attemptSoftCapabilities(a domain.ProxyAttempt) []string {
	out := []string{}
	for _, feature := range a.Decision.RequiredCapabilities {
		if feature == "multimodal" || feature == "web_search" {
			out = append(out, feature)
		}
	}
	return out
}

// softFailureFresh reports whether a failed soft verdict is recent enough to keep
// blocking. An unparsable timestamp blocks, so a corrupt row fails closed.
func softFailureFresh(testedAt string, now time.Time) bool {
	if testedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339, testedAt)
	if err != nil {
		return true
	}
	return now.Sub(at) < SoftCapabilityWindow
}

// poolProtocolReadyTx is PoolProtocolReady evaluated inside an open transaction.
// It accepts every endpoint hash the site currently exposes: a site with custom
// apiEndpoints probes those URLs, so matching only the primary base URL made every
// attempt look stale and failed 100% of requests on such sites.
func poolProtocolReadyTx(ctx context.Context, tx *sql.Tx, token int64, model, protocol string, endpoints []string, now time.Time) (bool, error) {
	filter, filterArgs := endpointAllowedSQL("x.endpoint", endpoints)
	args := []any{token, model, protocol, now.Unix()}
	args = append(args, filterArgs...)
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes x JOIN model_pool_config c ON c.token_id=x.token_id JOIN account_tokens t ON t.id=x.token_id WHERE x.credential=t.credential AND x.token_id=? AND x.model=? AND x.protocol=? AND x.status IN ('passed','retry') AND x.valid_until>? AND json_extract(c.config,'$.enabled')=1 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol)`+filter, args...).Scan(&count)
	return count > 0, err
}

// modelProtocolReadyTx mirrors ModelProtocolReady (pool membership for native
// paths, then basic protocol evidence) without leaving the attempt transaction.
//
// An auto-managed channel is owned by the pool, so it must satisfy pool membership
// here exactly as the planner required it: falling through to basic protocol
// evidence let a key whose probe was just reset (or failed) still pass on evidence
// the reset had invalidated.
func modelProtocolReadyTx(ctx context.Context, tx *sql.Tx, token int64, model, client, upstream string, now time.Time, autoManaged bool) (bool, error) {
	if client == "" || upstream == "" || model == "" {
		return false, nil
	}
	snapshot, err := protocolSnapshot(ctx, tx, token)
	if err != nil {
		return false, err
	}
	if client == upstream || autoManaged {
		endpoints, hashErr := protocolEndpointHashes(ctx, tx, token)
		if hashErr != nil {
			return false, hashErr
		}
		ready, readyErr := poolProtocolReadyTx(ctx, tx, token, model, upstream, endpoints, now)
		if readyErr != nil || ready {
			return ready, readyErr
		}
		if autoManaged {
			return false, nil
		}
	}
	evidence, err := protocolEvidence(ctx, tx, token, model, client, upstream, "basic", snapshot, now)
	if err != nil {
		return false, err
	}
	return evidence.Status == "passed", nil
}

// RecordAttemptStart atomically persists the budget reservation, request
// progress, and attempt snapshot before the first byte can reach upstream.
func (s *Store) RecordAttemptStart(ctx context.Context, request domain.ProxyRequest, attempt domain.ProxyAttempt, amount int64) error {
	if amount < 0 || attempt.RequestID != request.ID || attempt.Sequence != request.AttemptCount {
		return fmt.Errorf("invalid attempt identity")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkBillingEpoch(ctx, tx, BillingTask{AccountID: attempt.AccountID, AccountEpoch: attempt.ManagementEpoch}); err != nil {
		return err
	}
	var keyID, old int64
	var status string
	if err = tx.QueryRowContext(ctx, "SELECT key_id,reserved_micro,status FROM proxy_requests WHERE id=?", request.ID).Scan(&keyID, &old, &status); err != nil {
		return err
	}
	if status != "running" || keyID != request.KeyID {
		return fmt.Errorf("request not running")
	}
	var rawPolicy string
	var p domain.KeyPolicy
	if err = tx.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=?", keyID).Scan(&rawPolicy); err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(rawPolicy), &p); err != nil {
		return err
	}
	if err = checkPolicy(p); err != nil {
		return err
	}
	if amount < old {
		return fmt.Errorf("reservation cannot decrease during execution")
	}
	// Same rule as ReserveAttempt: a zero-priced attempt still needs the budget to
	// be unexhausted, otherwise concurrent requests can spend it between planning
	// and this record and the attempt proceeds with no headroom at all.
	if p.BudgetMicro != nil {
		var used int64
		if err = tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(reserved_micro+settled_micro),0) FROM proxy_requests WHERE key_id=?", keyID).Scan(&used); err != nil {
			return err
		}
		if used >= *p.BudgetMicro || amount-old > *p.BudgetMicro-used {
			return ErrBudget
		}
	}
	if err = checkAttemptEligible(ctx, tx, attempt, time.Now()); err != nil {
		return err
	}
	request.ReservedMicro = amount
	request.Status = "running"
	attempt.Status = "running"
	requestJSON, err := json.Marshal(request)
	if err != nil {
		return err
	}
	attemptJSON, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE proxy_requests SET reserved_micro=?,data=? WHERE id=? AND status='running'", amount, string(requestJSON), request.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES(?,?,?,?,?,?)`, attempt.RequestID, attempt.Sequence, attempt.TokenID, attempt.ChannelID, attempt.Status, string(attemptJSON)); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) SaveAttempt(ctx context.Context, v domain.ProxyAttempt) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES(?,?,?,?,?,?) ON CONFLICT(request_id,sequence) DO UPDATE SET status=excluded.status,data=excluded.data`, v.RequestID, v.Sequence, v.TokenID, v.ChannelID, v.Status, string(raw))
	return err
}
func (s *Store) FinishProxyRequest(ctx context.Context, v domain.ProxyRequest, reserveRemaining, settled int64) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, "UPDATE proxy_requests SET status=?,reserved_micro=?,settled_micro=?,data=? WHERE id=? AND status='running'", v.Status, reserveRemaining, settled, string(raw), v.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return fmt.Errorf("request already finalized or missing")
	}
	return nil
}

func (s *Store) UpdateProxyProgress(ctx context.Context, v domain.ProxyRequest) error {
	v.Status = "running"
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "UPDATE proxy_requests SET data=? WHERE id=? AND status='running'", string(raw), v.ID)
	return err
}
func (s *Store) RecoverProxyRequests(ctx context.Context) error {
	// A previous process may have sent the upstream request. Never replay it or
	// release its money merely because the process restarted.
	rows, err := s.DB.QueryContext(ctx, "SELECT data,reserved_micro FROM proxy_requests WHERE status='running'")
	if err != nil {
		return err
	}
	items := []domain.ProxyRequest{}
	for rows.Next() {
		var raw string
		var v domain.ProxyRequest
		var reserved int64
		if err = rows.Scan(&raw, &reserved); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(raw), &v); err != nil {
			rows.Close()
			return err
		}
		v.ReservedMicro = reserved
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, v := range items {
		v.Status = "interrupted"
		v.CostMicro = nil
		v.CostSource = "unknown"
		v.ErrorCode = "process_restarted_outcome_unknown"
		v.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if started, err := time.Parse(time.RFC3339Nano, v.StartedAt); err == nil {
			v.DurationMs = time.Since(started).Milliseconds()
		}
		raw, _ := json.Marshal(v)
		if _, err = s.DB.ExecContext(ctx, "UPDATE proxy_requests SET status='interrupted',data=? WHERE id=? AND status='running'", string(raw), v.ID); err != nil {
			return err
		}
		detail, err := s.ProxyRequestDetail(ctx, v.ID)
		if err != nil {
			return err
		}
		for _, a := range detail.Attempts {
			if a.Status == "running" {
				a.Status = "interrupted"
				a.Reason = "process_restarted_outcome_unknown"
				a.FinishedAt = v.FinishedAt
				if started, err := time.Parse(time.RFC3339Nano, a.StartedAt); err == nil {
					a.DurationMs = time.Since(started).Milliseconds()
				}
				if err = s.SaveAttempt(ctx, a); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func (s *Store) RecentAccepted(ctx context.Context, keyID int64, since string) ([]time.Time, error) {
	canonical, err := canonicalRequestTime(since)
	if err != nil {
		return nil, err
	}
	since = canonical
	rows, err := s.DB.QueryContext(ctx, "SELECT started_at FROM proxy_requests WHERE key_id=? AND started_at>=? ORDER BY started_at", keyID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []time.Time{}
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		v, e := time.Parse(time.RFC3339Nano, raw)
		if e != nil {
			return nil, e
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

// RequestFilter narrows the request list. Every field is optional; upstream
// dimensions (site / account / key) match a request when any of its attempts
// used that upstream, so a switched request stays visible under every source
// it touched.
type RequestFilter struct {
	Model, From, To string
	Switched        bool
	Protocol        string
	Stream          *bool
	SiteID          int64
	AccountID       int64
	TokenID         int64
	ErrorCode       string
	// Billing matches an attempt reconciliation row. "none" selects requests
	// that have no reconciliation row at all (never attempted upstream, or not
	// queued yet); every other value is a billing_pending.status.
	Billing string
	// Query is a substring of the request ID or of any attempt's upstream /
	// client request ID.
	Query string
}

func (s *Store) ProxyRequestPage(ctx context.Context, page, size int, keyID int64, status string, filters ...RequestFilter) (domain.RequestPage, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return domain.RequestPage{}, fmt.Errorf("invalid pagination")
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return domain.RequestPage{}, err
	}
	defer tx.Rollback()
	result := domain.RequestPage{Items: []domain.ProxyRequest{}, Page: page, PageSize: size}
	where := "WHERE 1=1"
	args := []any{}
	if keyID > 0 {
		where += " AND key_id=?"
		args = append(args, keyID)
	}
	if status != "" {
		where += " AND status=?"
		args = append(args, status)
	}
	if len(filters) > 0 {
		f := filters[0]
		if f.Model != "" {
			where += " AND json_extract(data,'$.model')=?"
			args = append(args, f.Model)
		}
		if f.From != "" {
			where += " AND started_at>=?"
			args = append(args, f.From)
		}
		if f.To != "" {
			where += " AND started_at<?"
			args = append(args, f.To)
		}
		if f.Switched {
			where += " AND json_extract(data,'$.attemptCount')>1"
		}
		if f.Protocol != "" {
			where += " AND json_extract(data,'$.protocol')=?"
			args = append(args, f.Protocol)
		}
		if f.Stream != nil {
			// json_extract turns a JSON boolean into 1 / 0.
			stream := 0
			if *f.Stream {
				stream = 1
			}
			where += " AND json_extract(data,'$.stream')=?"
			args = append(args, stream)
		}
		if f.ErrorCode != "" {
			where += " AND json_extract(data,'$.errorCode')=?"
			args = append(args, f.ErrorCode)
		}
		if f.SiteID > 0 || f.AccountID > 0 || f.TokenID > 0 {
			// token_id is a column; account and site resolve through the live
			// rows, so a request whose upstream was deleted is not matched.
			upstream := "EXISTS(SELECT 1 FROM proxy_attempts a JOIN account_tokens t ON t.id=a.token_id JOIN accounts c ON c.id=t.account_id WHERE a.request_id=proxy_requests.id"
			if f.TokenID > 0 {
				upstream += " AND a.token_id=?"
				args = append(args, f.TokenID)
			}
			if f.AccountID > 0 {
				upstream += " AND t.account_id=?"
				args = append(args, f.AccountID)
			}
			if f.SiteID > 0 {
				upstream += " AND c.site_id=?"
				args = append(args, f.SiteID)
			}
			where += " AND " + upstream + ")"
		}
		if f.Billing == "none" {
			where += " AND NOT EXISTS(SELECT 1 FROM billing_pending b WHERE b.request_id=proxy_requests.id)"
		} else if f.Billing != "" {
			where += " AND EXISTS(SELECT 1 FROM billing_pending b WHERE b.request_id=proxy_requests.id AND b.status=?)"
			args = append(args, f.Billing)
		}
		if f.Query != "" {
			// instr avoids LIKE wildcards, so a pasted ID is matched literally.
			where += " AND (instr(id,?)>0 OR EXISTS(SELECT 1 FROM proxy_attempts a WHERE a.request_id=proxy_requests.id AND (instr(COALESCE(json_extract(a.data,'$.upstreamRequestId'),''),?)>0 OR instr(COALESCE(json_extract(a.data,'$.upstreamClientRequestId'),''),?)>0)))"
			args = append(args, f.Query, f.Query, f.Query)
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM proxy_requests "+where, args...).Scan(&result.Total); err != nil {
		return result, err
	}
	args = append(args, size, (page-1)*size)
	rows, err := tx.QueryContext(ctx, "SELECT data FROM proxy_requests "+where+" ORDER BY started_at DESC,id DESC LIMIT ? OFFSET ?", args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var v domain.ProxyRequest
		if err = rows.Scan(&raw); err != nil {
			return result, err
		}
		if err = json.Unmarshal([]byte(raw), &v); err != nil {
			return result, err
		}
		result.Items = append(result.Items, v)
	}
	if err = rows.Err(); err != nil {
		return result, err
	}
	rows.Close()
	if err = tx.Commit(); err != nil {
		return result, err
	}
	for i := range result.Items {
		detail, err := s.ProxyRequestDetail(ctx, result.Items[i].ID)
		if err != nil {
			return result, err
		}
		result.Items[i].Billing = detail.Request.Billing
		if len(detail.Attempts) > 0 {
			a := detail.Attempts[len(detail.Attempts)-1]
			result.Items[i].LastAttempt = &domain.RequestAttemptSummary{
				SiteName: a.SiteName, AccountName: a.AccountName, TokenName: a.TokenName,
				UpstreamModel: a.UpstreamModel, UpstreamProtocol: a.UpstreamProtocol,
				DurationMs: a.DurationMs, TTFTMs: a.TTFTMs, Usage: a.Usage, Billing: a.Billing,
			}
		}
	}
	return result, nil
}
func (s *Store) ProxyRequestDetail(ctx context.Context, id string) (domain.RequestDetail, error) {
	v := domain.RequestDetail{Attempts: []domain.ProxyAttempt{}}
	var raw string
	if err := s.DB.QueryRowContext(ctx, "SELECT data FROM proxy_requests WHERE id=?", id).Scan(&raw); err != nil {
		return v, err
	}
	if err := json.Unmarshal([]byte(raw), &v.Request); err != nil {
		return v, err
	}
	rows, err := s.DB.QueryContext(ctx, "SELECT data FROM proxy_attempts WHERE request_id=? ORDER BY sequence", id)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var a domain.ProxyAttempt
		if err = rows.Scan(&raw); err != nil {
			return v, err
		}
		if err = json.Unmarshal([]byte(raw), &a); err != nil {
			return v, err
		}
		v.Attempts = append(v.Attempts, a)
	}
	if err = rows.Err(); err != nil {
		return v, err
	}
	rows.Close()
	err = s.AttachBilling(ctx, &v)
	return v, err
}

// AttemptStat is the minimal projection routing needs. The full attempt payload
// embeds the whole decision snapshot, so unmarshalling it per candidate per
// request cost megabytes of JSON allocation for four numbers.
type AttemptStat struct {
	Protocol      string
	UpstreamModel string
	Status        string
	HTTPStatus    int
	TTFTMs        *int64
}

func (s *Store) ChannelHistoryStats(ctx context.Context, id int64) ([]AttemptStat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(json_extract(data,'$.protocol'),''),COALESCE(json_extract(data,'$.upstreamModel'),''),status,COALESCE(json_extract(data,'$.httpStatus'),0),json_extract(data,'$.ttftMs') FROM proxy_attempts WHERE channel_id=? AND status<>'running' ORDER BY rowid DESC LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AttemptStat{}
	for rows.Next() {
		var v AttemptStat
		var ttft sql.NullInt64
		if err = rows.Scan(&v.Protocol, &v.UpstreamModel, &v.Status, &v.HTTPStatus, &ttft); err != nil {
			return nil, err
		}
		if ttft.Valid {
			n := ttft.Int64
			v.TTFTMs = &n
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) ChannelHistory(ctx context.Context, id int64) ([]domain.ProxyAttempt, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT data FROM proxy_attempts WHERE channel_id=? AND status<>'running' ORDER BY rowid DESC LIMIT 100", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.ProxyAttempt{}
	for rows.Next() {
		var raw string
		var a domain.ProxyAttempt
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &a); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}
func (s *Store) Cooldown(ctx context.Context, scope string) (string, string, error) {
	var until, reason string
	err := s.DB.QueryRowContext(ctx, "SELECT until_at,reason FROM gateway_cooldowns WHERE scope=?", scope).Scan(&until, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return until, reason, err
}
func (s *Store) SetCooldown(ctx context.Context, scope, reason string, until time.Time) error {
	// Serialize compare/write rather than comparing RFC3339 strings: fractional
	// second precision may differ in existing records. A later temporary failure
	// must not shorten an active Retry-After or authentication cooldown.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	kind, rawID, ok := strings.Cut(scope, ":")
	id, parseErr := strconv.ParseInt(rawID, 10, 64)
	if !ok || parseErr != nil || id <= 0 {
		return ErrRouteChannel
	}
	table := ""
	switch kind {
	case "account":
		table = "accounts"
	case "token":
		table = "account_tokens"
	case "channel":
		table = "route_channels"
	default:
		return ErrRouteChannel
	}
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE id=?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return tx.Commit()
	}
	var previous string
	err = tx.QueryRowContext(ctx, "SELECT until_at FROM gateway_cooldowns WHERE scope=?", scope).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if existing, e := time.Parse(time.RFC3339Nano, previous); e == nil && existing.After(until) {
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?) ON CONFLICT(scope) DO UPDATE SET until_at=excluded.until_at,reason=excluded.reason", scope, until.UTC().Format(time.RFC3339Nano), reason)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AccountManagementCredential(ctx context.Context, id int64) (string, error) {
	var raw string
	if err := s.DB.QueryRowContext(ctx, "SELECT credential FROM accounts WHERE id=?", id).Scan(&raw); err != nil {
		return "", err
	}
	if raw == "" {
		return "", fmt.Errorf("management credential missing")
	}
	return s.Vault.Open(raw, fmt.Sprintf("account:%d", id))
}

// AccountConcurrencyLimit applies to every route referencing this account.
// The most restrictive positive sibling-key declaration wins; zero means
// unlimited, while unconfigured keys retain the conservative default of 2.
func (s *Store) AccountConcurrencyLimit(ctx context.Context, id int64) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(g.settings,'') FROM account_tokens t LEFT JOIN token_gateway_settings g ON g.token_id=t.id WHERE t.account_id=?`, id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	limit := 0
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return 0, err
		}
		n := 2
		if raw != "" {
			var v domain.TokenGatewaySettings
			if err = json.Unmarshal([]byte(raw), &v); err != nil {
				return 0, err
			}
			n = v.MaxAccountInflight
		}
		if n > 0 && (limit == 0 || n < limit) {
			limit = n
		}
	}
	return limit, rows.Err()
}
