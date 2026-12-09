package persistence

import (
	"context"
	"database/sql"
	"time"

	"modelharbor/internal/domain"
)

// Protocol support is a discovery verdict, not a health sample.
//
// A probe that passes proves the key+model+endpoint really speaks that protocol.
// That fact does not change minute to minute: the only things that can revoke it
// are a credential or endpoint change (the evidence no longer names a target the
// key uses), the upstream removing the endpoint (a real request gets 404/405), or
// an operator reset. This is why a supported protocol never expires and the
// scheduler no longer revalidates healthy channels: the request that fails is
// itself the probe, and the gateway fails the request over to another protocol.
//
// Health stays separate: a supported path can still be `failed` (401/5xx) and is
// then recovered by the failure-driven recovery ladder, which is the only
// scheduled probe left besides first contact.

// migrateProtocolSupport adds the support columns and backfills them once from
// the old "passed" semantics:
//
//   - a passed or retry row was usable evidence, so it becomes `supported`;
//   - a passed row also stops expiring, so its planned re-check is retired;
//   - a retry row keeps its retry slot: it was a transient failure, not a
//     discovery result.
//
// It also expands the historical single-protocol default (["chat"]) to the three
// text protocols once, so first contact discovers Messages and Responses. An
// operator who deselected a protocol after this migration keeps that choice; the
// schema_migrations marker makes the expansion a one-time event.
func (s *Store) migrateProtocolSupport() error {
	if err := s.requireColumns("model_pool_probes", map[string]string{
		"support_status": "TEXT NOT NULL DEFAULT 'unknown'",
		"support_until":  "INTEGER NOT NULL DEFAULT 0",
	}); err != nil {
		return err
	}
	var done int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='model_pool_support_v1'`).Scan(&done); err != nil {
		return err
	}
	if done != 0 {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	permanent := domain.SupportPermanentUntil
	if _, err = tx.Exec(`UPDATE model_pool_probes SET support_status='supported', support_until=?, valid_until=CASE WHEN status='passed' THEN ? ELSE valid_until END, next_at=CASE WHEN status='passed' THEN ? ELSE next_at END, due_at=CASE WHEN status='passed' THEN ? ELSE due_at END WHERE status IN ('passed','retry')`, permanent, permanent, permanent, permanent); err != nil {
		return err
	}
	// A row that was already judged unsupported (endpoint absent) keeps its own
	// verified_at semantics; only rows with a real verdict are touched above.
	if _, err = tx.Exec(`UPDATE model_pool_config SET config=json_set(config,'$.protocols',json_array('chat','messages','responses')) WHERE json_type(config,'$.protocols')='array' AND json_array_length(config,'$.protocols')=1 AND json_extract(config,'$.protocols[0]')='chat'`); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('model_pool_support_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkProtocolUnsupported records that this key+model+endpoint does not speak the
// protocol. It is written from the request path (a 404/405 on the endpoint) and
// from a first-contact probe, so the next planning pass stops choosing it.
//
// The verdict is a discovery result, not a failure: it is not scheduled for the
// recovery ladder. It is retried once SupportRecheckDelay later by the ordinary
// re-check band, which is how an upstream that later adds the endpoint comes back
// without a per-day cost.
func (s *Store) MarkProtocolUnsupported(ctx context.Context, token int64, model, protocol string, now time.Time) error {
	return s.markProtocolUnsupported(ctx, s.DB, token, model, protocol, now)
}

// ProtocolUnsupported reports whether this path is currently known not to speak
// the protocol. It is the planner veto: a protocol that is absent must not be
// chosen merely because the last reconcile has not rewritten the channel yet.
func (s *Store) ProtocolUnsupported(ctx context.Context, token int64, model, protocol string, now time.Time) (bool, error) {
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=? AND support_status='unsupported' AND support_until>?`, token, model, protocol, now.Unix()).Scan(&count)
	return count > 0, err
}

func (s *Store) markProtocolUnsupported(ctx context.Context, db execer, token int64, model, protocol string, now time.Time) error {
	until := now.Add(domain.SupportRecheckDelay)
	_, err := db.ExecContext(ctx, insertUnsupportedProbe, token, model, protocol, until.Unix(), now.Unix(), until.Unix(), until.Unix())
	return err
}

// execer is the subset of *sql.DB and *sql.Tx the support writes need.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

const insertUnsupportedProbe = `INSERT INTO model_pool_probes(token_id,model,protocol,status,support_status,support_until,tested_at,next_at,due_at,error_code)
 VALUES(?,?,?,'unsupported','unsupported',?,?,?,?,'protocol_unsupported')
 ON CONFLICT(token_id,model,protocol) DO UPDATE SET status='unsupported',support_status='unsupported',support_until=excluded.support_until,tested_at=excluded.tested_at,next_at=excluded.next_at,due_at=excluded.due_at,error_code='protocol_unsupported'`
