package persistence

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// The batch read is only a performance fix if it returns exactly what the
// single-key helpers return, so this test compares them field by field on a site
// with sibling endpoints, a disabled endpoint and an endpoint with a blank URL,
// and it feeds duplicate plus unknown ids through the same call.
func TestProtocolRoutesMatchSingleKeyReads(t *testing.T) {
	s, site, _, key, other := modelStore(t)
	ctx := context.Background()
	// Written directly: the site write path rejects a blank endpoint URL, but a
	// legacy row can still carry one and the hash enumeration must ignore it.
	options, err := json.Marshal(domain.SiteOptions{
		GlobalWeight: 3,
		APIEndpoints: []domain.APIEndpoint{
			{URL: "http://mirror-a.example.com", Enabled: true},
			{URL: "http://mirror-b.example.com", Enabled: true},
			{URL: "http://off.example.com", Enabled: false},
			{URL: "   ", Enabled: true},
		},
		CustomHeaders: []domain.CustomHeader{{Key: "X-Trace", Value: "1"}},
	})
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE sites SET options=? WHERE id=?`, string(options), site)
	require.NoError(t, err)
	routes, err := s.ProtocolRoutes(ctx, []int64{key, other, key, 987654})
	require.NoError(t, err)
	require.Len(t, routes, 2, "duplicate and unknown ids must not add entries")
	_, present := routes[987654]
	require.False(t, present, "an unknown id has no route")
	for _, token := range []int64{key, other} {
		want, err := s.ProtocolSnapshot(ctx, token)
		require.NoError(t, err)
		require.Equal(t, want, routes[token].Snapshot, "token %d snapshot", token)
		require.Equal(t, "http://example.com", routes[token].BaseURL)

		hashes, err := protocolEndpointHashes(ctx, s.DB, token)
		require.NoError(t, err)
		require.Equal(t, hashes, routes[token].EndpointHashes())

		bases, err := endpointBaseURLs(ctx, s.DB, token)
		require.NoError(t, err)
		got := make(map[string]string, len(routes[token].Endpoints))
		urls := make([]string, 0, len(routes[token].Endpoints))
		for _, endpoint := range routes[token].Endpoints {
			got[endpoint.Hash] = endpoint.URL
			urls = append(urls, endpoint.URL)
		}
		require.Equal(t, bases, got)
		require.Equal(t, []string{"http://example.com", "http://mirror-a.example.com", "http://mirror-b.example.com"}, urls,
			"the site base comes first and every enabled endpoint is listed once")

		for _, endpoint := range routes[token].Endpoints {
			wantBase, err := s.ProtocolSnapshotForBase(ctx, token, endpoint.URL)
			require.NoError(t, err)
			require.Equal(t, wantBase, routes[token].SnapshotForBase(endpoint.URL), endpoint.URL)
		}
	}
	// The credential is the sealed one evidence rows compare against.
	var credential string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, key).Scan(&credential))
	require.Equal(t, credential, routes[key].Snapshot.Credential)

	// Empty input is not a query and yields an empty result.
	empty, err := s.ProtocolRoutes(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
	snapshots, err := s.ProtocolSnapshots(ctx, []int64{})
	require.NoError(t, err)
	require.Empty(t, snapshots)

	// An unknown id still reports ErrNoRows from the single-key helpers.
	_, err = s.ProtocolSnapshot(ctx, 987654)
	require.True(t, errors.Is(err, sql.ErrNoRows), "%v", err)
	_, err = s.ProtocolSnapshotForBase(ctx, 987654, "http://example.com")
	require.True(t, errors.Is(err, sql.ErrNoRows), "%v", err)
	_, err = protocolEndpointHashes(ctx, s.DB, 987654)
	require.True(t, errors.Is(err, sql.ErrNoRows), "%v", err)

	// ProtocolSnapshots is the same read projected onto the snapshot.
	projected, err := s.ProtocolSnapshots(ctx, []int64{key, other})
	require.NoError(t, err)
	require.Len(t, projected, 2)
	for token, snapshot := range projected {
		require.Equal(t, routes[token].Snapshot, snapshot)
	}
}

// A rotated credential or an edited site must invalidate the snapshot exactly as
// before: the batch reports the new identity, the old snapshot stops matching,
// and the evidence writer rejects it. This is the "snapshot invalidation" rule
// the single-key path implemented, so the batch must not soften it.
func TestProtocolRoutesInvalidateOnRotation(t *testing.T) {
	s, site, _, key, _ := modelStore(t)
	ctx := context.Background()
	before, err := s.ProtocolRoutes(ctx, []int64{key})
	require.NoError(t, err)
	old := before[key].Snapshot

	// Credential rotation: same configuration, new secret.
	sealed, err := s.Vault.Seal("rotated-secret", fmt.Sprintf("token:%d", key))
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE account_tokens SET credential=? WHERE id=?`, sealed, key)
	require.NoError(t, err)
	after, err := s.ProtocolRoutes(ctx, []int64{key})
	require.NoError(t, err)
	rotated := after[key].Snapshot
	require.NotEqual(t, old.Credential, rotated.Credential)
	require.Equal(t, old.Config, rotated.Config, "a credential rotation is not a configuration change")
	require.False(t, snapshotMatches(rotated, old), "the pre-rotation snapshot must not match")
	require.True(t, snapshotMatches(rotated, ProtocolSnapshot{Credential: rotated.Credential}), "the same credential still matches")
	single, err := s.ProtocolSnapshot(ctx, key)
	require.NoError(t, err)
	require.Equal(t, single, rotated, "batch and single read must agree after a rotation")

	// A configuration edit changes the site fingerprint instead.
	require.NoError(t, s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{
		GlobalWeight:  1,
		CustomHeaders: []domain.CustomHeader{{Key: "X-Trace", Value: "2"}},
	}))
	edited, err := s.ProtocolRoutes(ctx, []int64{key})
	require.NoError(t, err)
	require.NotEqual(t, rotated.Config, edited[key].Snapshot.Config)
	require.False(t, snapshotMatches(edited[key].Snapshot, rotated), "the pre-edit snapshot must not match")

	// The real consumer: an evidence write bound to the pre-edit snapshot is
	// refused before any row is touched.
	err = s.SaveProtocolEvidence(ctx, key, "m", "chat", "chat", "basic", "passed", "", "test", rotated, time.Now(), time.Hour)
	require.True(t, errors.Is(err, ErrRouteConflict), "stale snapshot accepted: %v", err)
}

var countedDriverSeq int64

// statementCounter separates reads from writes so a test can prove the batch is
// read-only, not just short.
type statementCounter struct{ queries, execs int64 }

func (c *statementCounter) reset() {
	atomic.StoreInt64(&c.queries, 0)
	atomic.StoreInt64(&c.execs, 0)
}

// countedDriver wraps the sqlite driver to count statements. sqlmock is not in
// the offline module cache, and the single-connection store is exactly what made
// the per-key reads pathological.
type countedDriver struct {
	inner   driver.Driver
	counter *statementCounter
}

func (d *countedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &countedConn{Conn: conn, counter: d.counter}, nil
}

type countedConn struct {
	driver.Conn
	counter *statementCounter
}

func (c *countedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	atomic.AddInt64(&c.counter.queries, 1)
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *countedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	atomic.AddInt64(&c.counter.execs, 1)
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// countedStore is a migrated store whose statements are counted.
func countedStore(t *testing.T) (*Store, *statementCounter) {
	t.Helper()
	vault, _ := secure.New(make([]byte, 32))
	path := filepath.Join(t.TempDir(), "counted.db")
	s, err := Open(path, vault)
	require.NoError(t, err)
	base, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	counter := &statementCounter{}
	name := fmt.Sprintf("counted-sqlite-%d", atomic.AddInt64(&countedDriverSeq, 1))
	sql.Register(name, &countedDriver{inner: base.Driver(), counter: counter})
	counted, err := sql.Open(name, path)
	require.NoError(t, err)
	counted.SetMaxOpenConns(1)
	old := s.DB
	s.DB = counted
	require.NoError(t, old.Close())
	t.Cleanup(func() {
		counted.Close()
		base.Close()
	})
	return s, counter
}

// TestProtocolRoutesUseOneStatementPerBatch is the O(1) guard: the whole matrix
// read is one statement no matter how many keys or enabled endpoints it covers,
// the single-key helpers reuse that same batch, and the only growth left is the
// chunking SQLite's parameter budget forces.
func TestProtocolRoutesUseOneStatementPerBatch(t *testing.T) {
	s, counter := countedStore(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "counted", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "counted", Enabled: true}, "")
	require.NoError(t, err)
	ids := make([]int64, 0, 3)
	for i := 0; i < 3; i++ {
		token, err := s.CreateAccountToken(ctx, account, fmt.Sprintf("counted-%d", i), "secret", i == 0)
		require.NoError(t, err)
		ids = append(ids, token)
	}
	require.NoError(t, s.UpdateSiteConfiguration(ctx, site, "counted", "http://example.com", domain.SiteOptions{
		APIEndpoints: []domain.APIEndpoint{
			{URL: "http://mirror-a.example.com", Enabled: true},
			{URL: "http://mirror-b.example.com", Enabled: true},
		},
	}))

	// Reference cost of the matrix read this replaced: one snapshot statement per
	// key plus one ProtocolSnapshotForBase per enabled endpoint per key.
	counter.reset()
	for _, id := range ids {
		_, err = s.ProtocolSnapshot(ctx, id)
		require.NoError(t, err)
		for _, endpoint := range []string{"http://mirror-a.example.com", "http://mirror-b.example.com"} {
			_, err = s.ProtocolSnapshotForBase(ctx, id, endpoint)
			require.NoError(t, err)
		}
	}
	perKey := atomic.LoadInt64(&counter.queries)
	require.EqualValues(t, 9, perKey, "the old path issued 1+E statements per key: 3 keys x (1+2)")

	counter.reset()
	routes, err := s.ProtocolRoutes(ctx, ids)
	require.NoError(t, err)
	require.Len(t, routes, 3)
	batched := atomic.LoadInt64(&counter.queries)
	require.EqualValues(t, 1, batched, "3 keys with 3 endpoints each must be one statement")
	require.Less(t, batched, perKey, "the batch must beat the per-key path: batch=%d per-key=%d", batched, perKey)
	require.EqualValues(t, 0, atomic.LoadInt64(&counter.execs), "the batch must not write")
	// The single statement really did carry every enabled sibling endpoint.
	for _, id := range ids {
		require.Len(t, routes[id].Endpoints, 3, "token %d", id)
	}

	// The single-key helpers reuse the same batch: still exactly one statement.
	counter.reset()
	_, err = s.ProtocolSnapshot(ctx, ids[0])
	require.NoError(t, err)
	require.EqualValues(t, 1, atomic.LoadInt64(&counter.queries))

	counter.reset()
	_, err = s.ProtocolSnapshots(ctx, ids)
	require.NoError(t, err)
	require.EqualValues(t, 1, atomic.LoadInt64(&counter.queries))

	// Above the parameter budget the read is chunked, not per key.
	wide := make([]int64, 0, protocolRouteBatch*2+1)
	for i := 0; i < protocolRouteBatch*2+1; i++ {
		wide = append(wide, int64(1_000_000+i))
	}
	counter.reset()
	wideRoutes, err := s.ProtocolRoutes(ctx, wide)
	require.NoError(t, err)
	require.Empty(t, wideRoutes, "none of the padded ids exist")
	require.EqualValues(t, 3, atomic.LoadInt64(&counter.queries), "%d ids must be 3 chunks, not one statement per id", len(wide))

	// Empty input is not a statement at all.
	counter.reset()
	_, err = s.ProtocolRoutes(ctx, nil)
	require.NoError(t, err)
	require.EqualValues(t, 0, atomic.LoadInt64(&counter.queries))
}
