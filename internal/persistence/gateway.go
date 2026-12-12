package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

var ErrBudget = errors.New("budget exceeded or unknown consumption remains reserved")
var ErrKeyDisabled = errors.New("downstream key disabled")
var ErrRPM = errors.New("downstream key rate limit exceeded")

// ErrKeyVersionConflict reports that a policy update echoed a version the stored
// key no longer carries: another page (or another operator) saved in between.
var ErrKeyVersionConflict = errors.New("downstream key policy version changed")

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
		// The client-key list asks for the last use of every key at once; without
		// this index that aggregate reads the whole request history.
		`CREATE INDEX IF NOT EXISTS idx_proxy_requests_key_started ON proxy_requests(key_id,started_at DESC)`,
		`CREATE TABLE IF NOT EXISTS proxy_attempts(request_id TEXT NOT NULL REFERENCES proxy_requests(id),sequence INTEGER NOT NULL,token_id INTEGER NOT NULL,channel_id INTEGER NOT NULL,status TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(request_id,sequence))`,
		`CREATE INDEX IF NOT EXISTS proxy_attempts_channel_idx ON proxy_attempts(channel_id)`,
		`CREATE TABLE IF NOT EXISTS gateway_cooldowns(scope TEXT PRIMARY KEY,until_at TEXT NOT NULL,reason TEXT NOT NULL)`,
		// Admission policy lives in a key/value row instead of a column so the
		// default (balanced) is "no row at all" and an operator rollback is a
		// single delete.
		`CREATE TABLE IF NOT EXISTS gateway_settings(name TEXT PRIMARY KEY,value TEXT NOT NULL)`,
		tokenLogRatesDDL,
		rateDriftGatesDDL,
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

// keyPrefixLength is how much of a client key the list and the request history
// show. It is the identity an operator recognises after handing the key out;
// the secret itself is never stored in clear.
const keyPrefixLength = 14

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
	plain, err := secure.ClientKey()
	if err != nil {
		return p, "", err
	}
	// Client keys select candidates dynamically, never pin route identities.
	p.RouteIDs = []int64{}
	p.FollowModelPool = false
	p.Models = keyPolicyModels(p.Models)
	// Every new key starts versioned so the first edit can be guarded; policies
	// written before the field existed simply keep the stored 0.
	p.Version = 1
	p.Prefix = plain[:keyPrefixLength]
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

// keyPolicyModels keeps the stored policy JSON on the string[] contract: a nil
// slice would marshal as null, and clients read models as a plain array.
func keyPolicyModels(models []string) []string {
	if models == nil {
		return []string{}
	}
	return models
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
	plain, err := secure.ClientKey()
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
	p.Prefix = plain[:keyPrefixLength]
	p.Models = keyPolicyModels(p.Models)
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

// UpdateDownstreamKeyPolicy rewrites only the mutable scope and limit fields of
// an existing key. The credential, its hash, the created time, the enabled/
// revoked state and the request history are owned by other operations: an
// operator narrowing a model scope must not be able to re-enable a key, revive
// a revoked one, or silently rotate the secret its tools are using.
//
// p.Version is the version the caller loaded, not a value being written: a
// non-zero version that no longer matches the stored policy is reported as
// ErrKeyVersionConflict so two editors cannot silently overwrite each other.
// Zero keeps the historical last-write-wins behaviour for clients that never
// learned about versions. The stored version advances on every successful write.
func (s *Store) UpdateDownstreamKeyPolicy(ctx context.Context, p domain.KeyPolicy) (domain.KeyPolicy, error) {
	var stored domain.KeyPolicy
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return stored, err
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT policy FROM downstream_keys WHERE id=? AND deleted_at=''", p.ID).Scan(&raw); err != nil {
		return stored, err
	}
	if err = json.Unmarshal([]byte(raw), &stored); err != nil {
		return stored, err
	}
	if p.Version != 0 && p.Version != stored.Version {
		return stored, ErrKeyVersionConflict
	}
	stored.Name = p.Name
	stored.Models = keyPolicyModels(p.Models)
	// Scope replaces the exact-name list when it is present: keeping both would
	// leave two sources of truth, and KeyPolicy.AllowsModel only reads Scope.
	stored.Scope = p.Scope
	stored.SiteIDs = p.SiteIDs
	stored.AccountIDs = p.AccountIDs
	stored.TokenIDs = p.TokenIDs
	stored.SourceRules = p.SourceRules
	stored.MinRate = p.MinRate
	stored.MaxRate = p.MaxRate
	stored.Strategy = p.Strategy
	stored.MaxRpm = p.MaxRpm
	stored.MaxInflight = p.MaxInflight
	stored.BudgetMicro = p.BudgetMicro
	stored.MaxRequestMicro = p.MaxRequestMicro
	stored.ExpiresAt = p.ExpiresAt
	stored.Version++
	// Route identities remain decoded for old clients only; they never grant
	// access, so an update clears them like creation does.
	stored.RouteIDs = []int64{}
	stored.FollowModelPool = false
	updated, err := json.Marshal(stored)
	if err != nil {
		return stored, err
	}
	res, err := tx.ExecContext(ctx, "UPDATE downstream_keys SET policy=? WHERE id=? AND deleted_at=''", string(updated), p.ID)
	if err != nil {
		return stored, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return stored, sql.ErrNoRows
	}
	return stored, tx.Commit()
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
		p.Models = keyPolicyModels(p.Models)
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
		p.Models = keyPolicyModels(p.Models)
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
	p.Models = keyPolicyModels(p.Models)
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
	var raw string
	var rate sql.NullFloat64
	var occurredAt, matchedAt sql.NullInt64
	// One row whatever exists: a key can carry a ledger rate without a settings
	// row (never synced, never inspected), and the request path must not need a
	// second query to find that out.
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(g.settings,''),l.rate,l.occurred_at,l.matched_at
	 FROM (SELECT ? AS token_id) k
	 LEFT JOIN token_gateway_settings g ON g.token_id=k.token_id
	 LEFT JOIN token_log_rates l ON l.token_id=k.token_id`, id).Scan(&raw, &rate, &occurredAt, &matchedAt)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	return decodeTokenSettings(raw, rate, occurredAt, matchedAt)
}

// decodeTokenSettings turns one stored settings row (plus the key's ledger rate
// row) into gateway settings. The single-key read and the bulk read share it so
// both answer the same question the same way — in particular, a key with no
// settings row stays unbounded (0) instead of looking capped at zero.
func decodeTokenSettings(raw string, rate sql.NullFloat64, occurredAt, matchedAt sql.NullInt64) (domain.TokenGatewaySettings, error) {
	var v domain.TokenGatewaySettings
	if raw == "" {
		// No stored settings means no operator-declared concurrency cap: 0 is the
		// documented "unlimited" value, so an unconfigured key must not be capped.
		v = domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "unverified", MaxAccountInflight: 0, MaxKeyInflight: 0}
	} else if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return v, err
	}
	applyTokenLogRate(&v, rate, occurredAt, matchedAt)
	return v, nil
}

// TokenGatewaySettingsAll returns the gateway settings of every stored upstream
// key in one read, keyed by token id. The source picker needs each key's rate
// basis to explain why a key is excluded by a rate window; asking per key would
// turn opening one dialog into the same N+1 storm KeySources exists to remove.
// Keys without a settings row are present with their default settings, so a
// caller never has to tell "no row" apart from "unconfigured".
func (s *Store) TokenGatewaySettingsAll(ctx context.Context) (map[int64]domain.TokenGatewaySettings, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id,COALESCE(g.settings,''),l.rate,l.occurred_at,l.matched_at
	 FROM account_tokens t
	 LEFT JOIN token_gateway_settings g ON g.token_id=t.id
	 LEFT JOIN token_log_rates l ON l.token_id=t.id
	 ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]domain.TokenGatewaySettings{}
	for rows.Next() {
		var (
			id                    int64
			raw                   string
			rate                  sql.NullFloat64
			occurredAt, matchedAt sql.NullInt64
		)
		if err = rows.Scan(&id, &raw, &rate, &occurredAt, &matchedAt); err != nil {
			return nil, err
		}
		settings, decodeErr := decodeTokenSettings(raw, rate, occurredAt, matchedAt)
		if decodeErr != nil {
			// One unreadable settings row must not blank the whole tree: the key
			// keeps its default settings, which read as "rate unknown".
			continue
		}
		out[id] = settings
	}
	return out, rows.Err()
}
func (s *Store) SetTokenGatewaySettings(ctx context.Context, id int64, v domain.TokenGatewaySettings) error {
	raw, err := marshalTokenSettings(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings", id, raw)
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

// Gate policies for the evidence gate (setting `gate.policy`).
//
// balanced (default): the redesign semantics — missing or expired evidence is not
// a reason to refuse traffic, only a live cooldown keeps a candidate out.
// strict: the pre-redesign semantics — a fresh `passed` row is required before a
// candidate may be used. It exists so an operator can fall back to the old
// behaviour without redeploying.
const (
	GatePolicyBalanced = "balanced"
	GatePolicyStrict   = "strict"

	gatePolicySetting = "gate.policy"
	// softCapabilityTTLSetting (`capability.softTtl`) is how long a *failed*
	// capability verdict keeps a path out. The redesign demoted capability
	// evidence from a gate to a veto (§3.8), so one rejection must stop mattering
	// quickly: a day-long window turned a single 400 into a lost channel. It
	// applies to every capability — tools, reasoning, streaming and the soft
	// dimensions (media, hosted search) — so both admission paths share one fuse.
	softCapabilityTTLSetting = "capability.softTtl"
)

// admissionPolicy is the resolved `gate.policy` plus the single exemption the
// all-cooling fallback of the redesign (§3.7) needs. AllowCooling is set only
// from a decision that was already written with Degraded=true, so a request that
// planned as a fallback is not refused again by the durable re-check.
type admissionPolicy struct {
	Strict       bool
	AllowCooling bool
}

// resolveGatePolicy maps the stored value onto the policy. Anything unknown, and
// the empty string, means balanced: the redesign default must not depend on an
// operator having written the setting.
func resolveGatePolicy(raw string) admissionPolicy {
	return admissionPolicy{Strict: strings.EqualFold(strings.TrimSpace(raw), GatePolicyStrict)}
}

// resolveSoftCapabilityTTL parses `capability.softTtl`. An absent, malformed or
// out-of-range value keeps the one-hour default: a typo must not silently extend a
// fuse to forever.
func resolveSoftCapabilityTTL(raw string) time.Duration {
	if strings.TrimSpace(raw) == "" {
		return SoftCapabilityWindow
	}
	window, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || window <= 0 || window > 7*24*time.Hour {
		return SoftCapabilityWindow
	}
	return window
}

// admissionSettings reads both admission settings in one statement: an absent row
// means the default, so a fresh database needs no seed data.
func admissionSettings(ctx context.Context, db queryRower) (strict bool, capabilityWindow time.Duration, err error) {
	values := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT name,value FROM gateway_settings WHERE name IN (?,?)`, gatePolicySetting, softCapabilityTTLSetting)
	if err != nil {
		return false, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err = rows.Scan(&name, &value); err != nil {
			return false, 0, err
		}
		values[name] = value
	}
	if err = rows.Err(); err != nil {
		return false, 0, err
	}
	return resolveGatePolicy(values[gatePolicySetting]).Strict, resolveSoftCapabilityTTL(values[softCapabilityTTLSetting]), nil
}

// AdmissionPolicy returns the planner-side admission settings: whether the
// pre-redesign evidence gate is on, and how long a failed capability keeps a path
// out. Read once per planning pass, not once per candidate.
func (s *Store) AdmissionPolicy(ctx context.Context) (bool, time.Duration, error) {
	return admissionSettings(ctx, s.DB)
}

// GatePolicy returns the configured admission policy (balanced/strict).
func (s *Store) GatePolicy(ctx context.Context) (string, error) {
	strict, _, err := admissionSettings(ctx, s.DB)
	if err != nil {
		return "", err
	}
	if strict {
		return GatePolicyStrict, nil
	}
	return GatePolicyBalanced, nil
}

// SoftCapabilityTTL returns the configured capability fuse window, defaulting to
// SoftCapabilityWindow (one hour).
func (s *Store) SoftCapabilityTTL(ctx context.Context) (time.Duration, error) {
	_, window, err := admissionSettings(ctx, s.DB)
	return window, err
}

// SetGatePolicy stores the admission policy. Only the two documented values are
// accepted; an empty policy restores the default.
func (s *Store) SetGatePolicy(ctx context.Context, policy string) error {
	policy = strings.TrimSpace(policy)
	switch {
	case policy == "" || strings.EqualFold(policy, GatePolicyBalanced):
		_, err := s.DB.ExecContext(ctx, `DELETE FROM gateway_settings WHERE name=?`, gatePolicySetting)
		return err
	case strings.EqualFold(policy, GatePolicyStrict):
		_, err := s.DB.ExecContext(ctx, `INSERT INTO gateway_settings(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, gatePolicySetting, GatePolicyStrict)
		return err
	}
	return fmt.Errorf("unknown gate policy %q", policy)
}

// SetSoftCapabilityTTL stores the capability fuse window. A non-positive window
// restores the one-hour default.
func (s *Store) SetSoftCapabilityTTL(ctx context.Context, window time.Duration) error {
	if window <= 0 {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM gateway_settings WHERE name=?`, softCapabilityTTLSetting)
		return err
	}
	if window > 7*24*time.Hour {
		return fmt.Errorf("capability fuse window out of range: %s", window)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO gateway_settings(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, softCapabilityTTLSetting, window.String())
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
	// The all-cooling fallback plans with Degraded=true and admits the single
	// healthiest candidate while every scope is still cooling. Re-reading the
	// policy from the decision keeps that exemption exactly as wide as the
	// planner made it: a normal request never carries it.
	strict, capabilityWindow, policyErr := admissionSettings(ctx, tx)
	if policyErr != nil {
		return policyErr
	}
	policy := admissionPolicy{Strict: strict, AllowCooling: a.Decision.Degraded}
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
			if policy.AllowCooling {
				// Degraded fallback: the cooling scope is why this candidate was
				// chosen, not a reason to refuse it a second time.
				continue
			}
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
	if expiredCooldown && !policy.AllowCooling {
		pending, err := automaticRecoveryTx(ctx, tx, a.TokenID, a.UpstreamModel, a.UpstreamProtocol)
		if err != nil {
			return err
		}
		if pending {
			return ErrAttemptStale
		}
	}
	// Readiness can change between planning and the durable attempt (a probe
	// revokes it, the credential or endpoint rotates). Re-check it in the same
	// transaction that records the attempt. Under the balanced policy this is
	// "not cooling", so a key with no probe evidence at all is admitted.
	ready, err := modelProtocolReadyTx(ctx, tx, a.TokenID, a.UpstreamModel, a.Protocol, a.UpstreamProtocol, now, autoManaged != 0, policy)
	if err != nil {
		return err
	}
	if !ready {
		return ErrAttemptStale
	}
	// Advanced capabilities (streaming, tools, reasoning, continuation) used to
	// require a fresh `passed` verdict. The redesign demotes capability evidence
	// from a gate to a veto: only a failure that is still current excludes the
	// attempt, so `unverified` and `expired` are admitted exactly like the
	// planner does. gate.policy=strict keeps the pre-redesign question.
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
			if policy.Strict {
				if evidence.Status != "passed" {
					return ErrAttemptStale
				}
				continue
			}
			if EvidenceFailureFresh(evidence, now, capabilityWindow) {
				return ErrAttemptStale
			}
		}
	}
	// The planner blocks a soft dimension (media, hosted search) that this exact
	// chain rejected inside the capability fuse window. That evidence can also be
	// written between planning and this record, so the re-check applies the same
	// rule — and the same configured window — instead of skipping soft dimensions
	// entirely.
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
			if evidence.Status == "failed" && softFailureFresh(evidence.TestedAt, now, capabilityWindow) {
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

// SoftCapabilityWindow is the default window of the capability fuse — how long a
// *failed* capability verdict keeps one chain out of rotation. It is configurable
// as `capability.softTtl` (default one hour); this constant is what an absent or
// unusable setting resolves to. The planner and the durable attempt re-check must
// agree, so both read it from the same setting.
const SoftCapabilityWindow = time.Hour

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

// softFailureFresh reports whether a failed verdict is recent enough to keep
// blocking: the fuse is `window` long. An unparsable timestamp blocks, so a corrupt
// row fails closed. A missing window falls back to the documented default.
func softFailureFresh(testedAt string, now time.Time, window time.Duration) bool {
	if window <= 0 {
		window = SoftCapabilityWindow
	}
	if testedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339, testedAt)
	if err != nil {
		return true
	}
	return now.Sub(at) < window
}

// EvidenceFailureFresh reports whether a capability verdict is a failure the
// admission gate must still honour. The redesign turned capability evidence from
// a gate into a veto (§3.8): a `passed` row is not required, `unverified` and
// `expired` are admitted, and only a `failed` verdict that is still current
// excludes the candidate.
//
// "Still current" ends at the earlier of the row's own validity and the fuse
// window (`capability.softTtl`, default one hour after the failure). Business
// traffic writes its verdicts with the probe validity (a day), so without the fuse
// a single 400 would keep a healthy channel out for a day. A row with no readable
// window is treated as current, so a corrupt record keeps vetoing instead of
// silently admitting.
func EvidenceFailureFresh(v domain.ProtocolEvidence, now time.Time, window time.Duration) bool {
	if v.Status != "failed" {
		return false
	}
	if v.ValidUntil != "" {
		if until, err := time.Parse(time.RFC3339, v.ValidUntil); err == nil && !now.Before(until) {
			return false
		}
	}
	return softFailureFresh(v.TestedAt, now, window)
}

// liveCooldownScopes returns the cooling scopes (account:/token:/channel:) whose
// until_at is still in the future. Instants are compared in Go because until_at
// is RFC3339Nano with variable-arity fractions.
func liveCooldownScopes(ctx context.Context, db queryRower, now time.Time, scopes ...string) (map[string]string, error) {
	live := map[string]string{}
	if len(scopes) == 0 {
		return live, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT scope,until_at FROM gateway_cooldowns WHERE scope IN (`+placeholders(len(scopes))+`)`, stringsToAny(scopes)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var scope, until string
		if err = rows.Scan(&scope, &until); err != nil {
			return nil, err
		}
		at, parseErr := time.Parse(time.RFC3339Nano, until)
		if parseErr != nil || now.Before(at) {
			// An unparsable instant fails closed: a corrupt row keeps blocking.
			live[scope] = until
		}
	}
	return live, rows.Err()
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// poolProtocolReady answers pool readiness for one (channel, protocol) path.
//
// strict: the pre-redesign question — a fresh `passed`/`retry` row, bound to the
// credential and to an endpoint the site currently exposes, must exist. It
// accepts every endpoint hash the site currently exposes: a site with custom
// apiEndpoints probes those URLs, so matching only the primary base URL made every
// attempt look stale and failed 100% of requests on such sites.
//
// balanced: missing evidence is not unavailability, so the only thing that keeps a
// path out is a cooldown that is still running (account:/token: scope; the caller
// owns the channel scope and the degraded-fallback exemption).
func poolProtocolReady(ctx context.Context, db queryRower, token int64, model, protocol string, endpoints []string, now time.Time, policy admissionPolicy) (bool, error) {
	if token <= 0 || model == "" || protocol == "" {
		return false, nil
	}
	if !policy.Strict {
		if policy.AllowCooling {
			return true, nil
		}
		var accountID int64
		if err := db.QueryRowContext(ctx, `SELECT account_id FROM account_tokens WHERE id=?`, token).Scan(&accountID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		live, err := liveCooldownScopes(ctx, db, now, fmt.Sprintf("account:%d", accountID), fmt.Sprintf("token:%d", token))
		if err != nil {
			return false, err
		}
		return len(live) == 0, nil
	}
	filter, filterArgs := endpointAllowedSQL("x.endpoint", endpoints)
	args := []any{token, model, protocol, now.Unix()}
	args = append(args, filterArgs...)
	var count int
	// A pass writes a permanent validity horizon, so this question still means
	// "was this protocol discovered for this credential and endpoint"; an endpoint
	// the upstream does not serve is status='unsupported' and fails the status
	// filter instead of waiting out a 24-hour lease.
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes x JOIN model_pool_config c ON c.token_id=x.token_id JOIN account_tokens t ON t.id=x.token_id WHERE x.credential=t.credential AND x.token_id=? AND x.model=? AND x.protocol=? AND x.status IN ('passed','retry') AND x.valid_until>? AND json_extract(c.config,'$.enabled')=1 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol)`+filter, args...).Scan(&count)
	return count > 0, err
}

// modelProtocolReadyTx mirrors ModelProtocolReady without leaving the attempt
// transaction. Under `gate.policy=strict` an auto-managed channel must satisfy
// pool membership here exactly as the planner required it: falling through to
// basic protocol evidence let a key whose probe was just reset (or failed) still
// pass on evidence the reset had invalidated. Under the balanced policy an
// auto-managed channel is owned by the pool but not hostage to it: the absence of
// a probe row is the new normal (§3.1), so the answer is "not cooling".
func modelProtocolReadyTx(ctx context.Context, tx *sql.Tx, token int64, model, client, upstream string, now time.Time, autoManaged bool, policy admissionPolicy) (bool, error) {
	if client == "" || upstream == "" || model == "" {
		return false, nil
	}
	if !policy.Strict {
		return poolProtocolReady(ctx, tx, token, model, upstream, nil, now, policy)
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
		ready, readyErr := poolProtocolReady(ctx, tx, token, model, upstream, endpoints, now, policy)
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

// StrictProtocolReady is the planner-side strict question: may this candidate be
// used without relying on the redesign's fail-open default? gate.policy=strict
// keeps the pre-redesign behaviour of the planner through this method.
func (s *Store) StrictProtocolReady(ctx context.Context, token int64, model, client, upstream string, autoManaged bool) (bool, error) {
	if client == "" || upstream == "" || model == "" {
		return false, nil
	}
	now := time.Now()
	if client == upstream || autoManaged {
		endpoints, hashErr := protocolEndpointHashes(ctx, s.DB, token)
		if hashErr != nil {
			return false, hashErr
		}
		ready, err := poolProtocolReady(ctx, s.DB, token, model, upstream, endpoints, now, admissionPolicy{Strict: true})
		if err != nil || ready {
			return ready, err
		}
		if autoManaged {
			return false, nil
		}
	}
	snapshot, err := protocolSnapshot(ctx, s.DB, token)
	if err != nil {
		return false, err
	}
	evidence, err := protocolEvidence(ctx, s.DB, token, model, client, upstream, "basic", snapshot, now)
	return evidence.Status == "passed", err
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
	if _, err = s.DB.ExecContext(ctx, `INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES(?,?,?,?,?,?) ON CONFLICT(request_id,sequence) DO UPDATE SET status=excluded.status,data=excluded.data`, v.RequestID, v.Sequence, v.TokenID, v.ChannelID, v.Status, string(raw)); err != nil {
		return err
	}
	s.recordAttemptTraffic(ctx, v)
	return nil
}

// recordAttemptTraffic rolls one finished attempt into model_pool_traffic, the
// "real traffic proves this channel" evidence the scheduler reads.
//
// proxy_attempts only ever holds business traffic: a probe calls gateway.Relay
// directly and never reaches SaveAttempt, so every row written here is a real
// downstream request that just proved (or disproved) one
// Key × model × upstream-protocol channel. That is exactly the boundary the
// table needs — feeding probe results back in would let the gate close itself.
//
// A failed rollup write is swallowed: the attempt itself is already durable and
// the rollup is only a scheduling hint, so letting its error escape would report
// a served request as failed (and change SaveAttempt's contract).
func (s *Store) recordAttemptTraffic(ctx context.Context, v domain.ProxyAttempt) {
	traffic, ok := poolTrafficFromAttempt(v)
	if !ok {
		return
	}
	if err := s.RecordPoolTraffic(ctx, traffic); err != nil {
		diagnostics.Log(ctx, slog.LevelDebug, "gateway.attempt_traffic_unrecorded", "request_id", v.RequestID, "attempt", v.Sequence, "token_id", v.TokenID, "model", v.UpstreamModel, "upstream_protocol", v.UpstreamProtocol, "status", v.Status, "error_class", diagnostics.ErrorClass(err))
	}
}

// poolTrafficFromAttempt decides whether a finished attempt is an upstream
// conclusion at all, and which one. Only two answers say something about the
// channel:
//
//   - succeeded: a real request got a complete reply — the strongest proof that
//     the channel works right now.
//   - upstream_error / failed: the upstream refused or the transport broke — a
//     definite "did not serve". The gateway currently spells this upstream_error;
//     failed is kept for older rows and other writers so a vocabulary change
//     cannot silently drop a real failure.
//
// Every other status is deliberately not recorded, because none of them is the
// upstream's verdict on the channel, and a wrong failure row is worse than a
// missing one (it makes the scheduler spend a probe on a healthy channel):
//
//   - running: not finished yet (attempts are persisted as running at start);
//   - cancelled: the client or the gateway gave up; the upstream may never have
//     been asked, so it is not evidence about the channel;
//   - interrupted / outcome_unknown: the process restarted, the outcome is
//     unknown, so there is nothing to conclude;
//   - invalid_request: the request could not even be built locally;
//   - rejected: a content or capability decision the gateway explicitly handles
//     as "healthy channel, bad request" (content_blocked and friends);
//   - stream_interrupted: the stream broke mid-flight and it cannot be attributed
//     to the upstream rather than to a downstream cancel.
func poolTrafficFromAttempt(v domain.ProxyAttempt) (PoolTraffic, bool) {
	succeeded := false
	switch v.Status {
	case "succeeded":
		succeeded = true
	case "upstream_error", "failed":
		// The failure branch is the zero value on purpose.
	default:
		return PoolTraffic{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, v.FinishedAt)
	if err != nil {
		// A missing timestamp must not cost the fact itself; the attempt is
		// terminal either way, so "now" is the only honest approximation.
		at = time.Now()
	}
	// An attempt always carries the upstream protocol it was dispatched with;
	// without one there is no channel to attribute the outcome to and
	// RecordPoolTraffic treats the row as a no-op.
	return PoolTraffic{TokenID: v.TokenID, Model: v.UpstreamModel, Protocol: v.UpstreamProtocol, At: at, Succeeded: succeeded, HTTPStatus: v.HTTPStatus, ErrorCode: v.Reason}, true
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
	// Vendor 按模型名前缀归组（openai / deepseek / kimi …），与 Model 互不影响：
	// 厂商是筛选维度，不是精确模型匹配。
	Vendor    string
	Switched  bool
	Protocol  string
	Stream    *bool
	SiteID    int64
	AccountID int64
	TokenID   int64
	ErrorCode string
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
	filter := RequestFilter{}
	if len(filters) > 0 {
		filter = filters[0]
	}
	where, args := requestWhere(keyID, status, filter)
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

// requestWhere builds the WHERE clause the request list and its summary share.
// The two views must narrow identically: a summary computed over a different set
// of rows would quietly disagree with the table printed below it.
//
// status accepts one value or a comma-separated list. Blank items are skipped
// and duplicates collapse, so one value keeps the single `status=?` comparison
// it always had.
func requestWhere(keyID int64, status string, filter RequestFilter) (string, []any) {
	where := "WHERE 1=1"
	args := []any{}
	if keyID > 0 {
		where += " AND key_id=?"
		args = append(args, keyID)
	}
	if statuses := splitRequestStatuses(status); len(statuses) == 1 {
		where += " AND status=?"
		args = append(args, statuses[0])
	} else if len(statuses) > 1 {
		where += " AND status IN (" + placeholders(len(statuses)) + ")"
		args = append(args, stringsToAny(statuses)...)
	}
	f := filter
	if f.Model != "" {
		where += " AND json_extract(data,'$.model')=?"
		args = append(args, f.Model)
	}
	if f.Vendor != "" {
		// 模型名统一转小写再按前缀归组：目录里 DeepSeek-V4-Pro 与账本里的
		// deepseek-v4-pro 必须落到同一个厂商。空前缀绝不会被追加，未知厂商由 HTTP
		// 层挡掉，所以这里不会出现「无条件放行」。
		prefixes := domain.VendorPrefixes(f.Vendor)
		if len(prefixes) > 0 {
			parts := make([]string, 0, len(prefixes))
			for _, prefix := range prefixes {
				parts = append(parts, "LOWER(json_extract(data,'$.model')) LIKE ?")
				args = append(args, prefix+"%")
			}
			where += " AND (" + strings.Join(parts, " OR ") + ")"
		}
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
	return where, args
}

// splitRequestStatuses reads the status filter shared by the request list and
// its summary: a comma-separated list whose blank items are skipped and whose
// duplicates collapse, keeping the order the caller asked for. It never invents
// a value, so an unknown status simply matches no row; rejecting it is the HTTP
// layer's job.
func splitRequestStatuses(status string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range strings.Split(status, ",") {
		if strings.TrimSpace(raw) == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		out = append(out, raw)
	}
	return out
}

// ProxyRequestSummary aggregates the same filtered window the list shows: how
// many requests ended in each status, where the failures came from, which models
// dominated, how long they took and how many tokens upstreams reported. It reads
// only local rows, so opening the traffic page never touches an upstream.
func (s *Store) ProxyRequestSummary(ctx context.Context, keyID int64, status string, filters ...RequestFilter) (domain.RequestSummary, error) {
	out := domain.RequestSummary{
		ByStatus: []domain.RequestSummaryBucket{},
		Reasons:  []domain.RequestSummaryBucket{},
		Models:   []domain.RequestSummaryBucket{},
	}
	filter := RequestFilter{}
	if len(filters) > 0 {
		filter = filters[0]
	}
	where, args := requestWhere(keyID, status, filter)
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	// Usage is summed only where the upstream reported it; the count of the
	// reporting requests travels alongside so an unknown never reads as zero.
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN json_extract(data,'$.attemptCount')>1 THEN 1 ELSE 0 END),0),
		COALESCE(SUM(COALESCE(json_extract(data,'$.usage.input'),0)),0),
		COALESCE(SUM(COALESCE(json_extract(data,'$.usage.output'),0)),0),
		COALESCE(SUM(COALESCE(json_extract(data,'$.usage.cacheRead'),0)),0),
		COALESCE(SUM(COALESCE(json_extract(data,'$.usage.cacheWrite'),0)),0),
		COALESCE(SUM(CASE WHEN json_extract(data,'$.usage.source')='upstream_reported' THEN 1 ELSE 0 END),0)
		FROM proxy_requests `+where, args...).Scan(
		&out.Total, &out.Switched,
		&out.Usage.Input, &out.Usage.Output, &out.Usage.CacheRead, &out.Usage.CacheCreation,
		&out.Usage.Reported,
	); err != nil {
		return out, err
	}
	buckets := func(query string) ([]domain.RequestSummaryBucket, error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []domain.RequestSummaryBucket{}
		for rows.Next() {
			var item domain.RequestSummaryBucket
			if err = rows.Scan(&item.Name, &item.Count); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, rows.Err()
	}
	if out.ByStatus, err = buckets("SELECT status, COUNT(*) FROM proxy_requests " + where + " GROUP BY status ORDER BY COUNT(*) DESC, status"); err != nil {
		return out, err
	}
	// Only real reason codes belong in the failure breakdown: an empty code is a
	// successful request, not a mystery reason.
	if out.Reasons, err = buckets("SELECT json_extract(data,'$.errorCode'), COUNT(*) FROM proxy_requests " + where + " AND COALESCE(json_extract(data,'$.errorCode'),'')<>'' GROUP BY 1 ORDER BY COUNT(*) DESC, 1 LIMIT 5"); err != nil {
		return out, err
	}
	if out.Models, err = buckets("SELECT COALESCE(json_extract(data,'$.model'),''), COUNT(*) FROM proxy_requests " + where + " GROUP BY 1 ORDER BY COUNT(*) DESC, 1 LIMIT 5"); err != nil {
		return out, err
	}
	// Percentiles are computed over the finished requests only: a running row has
	// no meaningful final duration, and folding it in would drag P50 toward zero.
	rows, err := tx.QueryContext(ctx, "SELECT json_extract(data,'$.durationMs') FROM proxy_requests "+where+" AND status<>'running' AND json_extract(data,'$.durationMs') IS NOT NULL ORDER BY 1", args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	durations := []int64{}
	for rows.Next() {
		var ms int64
		if err = rows.Scan(&ms); err != nil {
			return out, err
		}
		durations = append(durations, ms)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.DurationMs = requestPercentiles(durations)
	if err = tx.Commit(); err != nil {
		return out, err
	}
	return out, nil
}

// requestPercentiles uses the nearest-rank definition, the same reading the
// console prints: P95 is the smallest duration at or above 95% of the samples.
func requestPercentiles(sorted []int64) domain.RequestSummaryPercentiles {
	out := domain.RequestSummaryPercentiles{Sampled: len(sorted)}
	if len(sorted) == 0 {
		return out
	}
	rank := func(p float64) int64 {
		index := int(math.Ceil(p/100*float64(len(sorted)))) - 1
		if index < 0 {
			index = 0
		}
		if index >= len(sorted) {
			index = len(sorted) - 1
		}
		return sorted[index]
	}
	out.P50, out.P95 = rank(50), rank(95)
	out.Max = sorted[len(sorted)-1]
	return out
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
	// FinishedAt is the attempt's recorded completion instant. The all-cooling
	// fallback ranks candidates by "most recently succeeded", which only real
	// attempt history can answer.
	FinishedAt string
}

func (s *Store) ChannelHistoryStats(ctx context.Context, id int64) ([]AttemptStat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(json_extract(data,'$.protocol'),''),COALESCE(json_extract(data,'$.upstreamModel'),''),status,COALESCE(json_extract(data,'$.httpStatus'),0),json_extract(data,'$.ttftMs'),COALESCE(json_extract(data,'$.finishedAt'),'') FROM proxy_attempts WHERE channel_id=? AND status<>'running' ORDER BY rowid DESC LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AttemptStat{}
	for rows.Next() {
		var v AttemptStat
		var ttft sql.NullInt64
		if err = rows.Scan(&v.Protocol, &v.UpstreamModel, &v.Status, &v.HTTPStatus, &ttft, &v.FinishedAt); err != nil {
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
		n := 0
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
