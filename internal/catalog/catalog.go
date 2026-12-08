// Package catalog holds the routing facts that decide "which models can this
// key reach", cached in memory and invalidated by an explicit version bump.
//
// The gateway used to re-read token settings, model settings and protocol
// evidence for every channel of every model on every /v1/models call: about
// forty SQL statements per request at today's two routes, and thousands once
// the catalog grows. Nothing in that data changes per request — it changes when
// an operator edits a route, a token or a model switch — so it is read once and
// kept until something says otherwise.
//
// TTL is a safety net, not the mechanism: a writer that forgets to Bump still
// converges within ttl, and a reader that hits a stale value never blocks.
package catalog

import (
	"context"
	"errors"
	"sync"
	"time"

	"modelharbor/internal/domain"
)

// DefaultTTL bounds how long a facts snapshot may survive without a bump. It is
// deliberately short: the cache exists to remove per-request queries, not to
// delay an operator's change.
const DefaultTTL = 30 * time.Second

// Store is the subset of persistence.Store the snapshot needs. It is declared
// here rather than imported so this package stays usable from tests with a fake.
type Store interface {
	Routes(ctx context.Context) ([]domain.Route, error)
	TokenGatewaySettings(ctx context.Context, id int64) (domain.TokenGatewaySettings, error)
	ModelSetting(ctx context.Context, tokenID int64, name string) (domain.TokenModel, error)
	ProtocolEvidence(ctx context.Context, token int64, model, client, upstream, feature string) (domain.ProtocolEvidence, error)
	AdmissionPolicy(ctx context.Context) (bool, time.Duration, error)
}

// EvidenceKey identifies one capability proof. It mirrors the primary key of the
// evidence table: (token, model, client protocol, upstream protocol, feature).
type EvidenceKey struct {
	TokenID  int64
	Model    string
	Client   string
	Upstream string
	Feature  string
}

// Facts is an immutable snapshot of the routing catalog plus read-through caches
// for the per-channel settings it needs on demand. Routes are captured at build
// time; everything else is filled lazily and stays until the next build.
type Facts struct {
	Version uint64
	BuiltAt time.Time
	Routes  []domain.Route

	AdmissionStrict bool
	AdmissionWindow time.Duration

	store Store

	mu              sync.Mutex
	tokenSettings   map[int64]domain.TokenGatewaySettings
	tokenMissing    map[int64]bool
	modelSettings   map[int64]map[string]domain.TokenModel
	modelMissing    map[int64]map[string]bool
	evidence        map[EvidenceKey]domain.ProtocolEvidence
	evidenceMissing map[EvidenceKey]bool
}

// errRecordMissing is returned for rows this snapshot has already proven absent.
// It exists so a cached miss behaves exactly like the store returning "no rows":
// callers keep the same error branches, only the query disappears.
var errRecordMissing = errors.New("catalog: record is not present")

// TokenSettings returns the gateway settings of one upstream token, reading them
// once and caching the result (including "missing") for the life of this Facts.
func (f *Facts) TokenSettings(ctx context.Context, tokenID int64) (domain.TokenGatewaySettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokenMissing[tokenID] {
		return domain.TokenGatewaySettings{}, errRecordMissing
	}
	if settings, ok := f.tokenSettings[tokenID]; ok {
		return settings, nil
	}
	settings, err := f.store.TokenGatewaySettings(ctx, tokenID)
	if err != nil {
		// A missing row is a fact worth caching: a channel without settings stays
		// ineligible until the next build, instead of being re-queried per model.
		f.tokenMissing[tokenID] = true
		return domain.TokenGatewaySettings{}, err
	}
	f.tokenSettings[tokenID] = settings
	return settings, nil
}

// ModelSetting answers "is this upstream model enabled and still present" for
// one token. A missing row keeps returning an error, so a caller that treats
// "no setting" as ineligible cannot accidentally read the zero value as valid.
func (f *Facts) ModelSetting(ctx context.Context, tokenID int64, name string) (domain.TokenModel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.modelMissing[tokenID] != nil && f.modelMissing[tokenID][name] {
		return domain.TokenModel{}, errRecordMissing
	}
	if byName := f.modelSettings[tokenID]; byName != nil {
		if setting, ok := byName[name]; ok {
			return setting, nil
		}
	}
	setting, err := f.store.ModelSetting(ctx, tokenID, name)
	if err != nil {
		if f.modelMissing[tokenID] == nil {
			f.modelMissing[tokenID] = map[string]bool{}
		}
		f.modelMissing[tokenID][name] = true
		return domain.TokenModel{}, err
	}
	if f.modelSettings[tokenID] == nil {
		f.modelSettings[tokenID] = map[string]domain.TokenModel{}
	}
	f.modelSettings[tokenID][name] = setting
	return setting, nil
}

// Evidence reports whether a capability proof exists in this snapshot. The
// boolean is false both for "no row" and for a read error: the caller's decision
// is the same (do not advertise the capability), and a transient storage error
// must not fail a model listing.
func (f *Facts) Evidence(ctx context.Context, key EvidenceKey) (domain.ProtocolEvidence, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.evidenceMissing[key] {
		return domain.ProtocolEvidence{}, false
	}
	if evidence, ok := f.evidence[key]; ok {
		return evidence, true
	}
	evidence, err := f.store.ProtocolEvidence(ctx, key.TokenID, key.Model, key.Client, key.Upstream, key.Feature)
	if err != nil {
		f.evidenceMissing[key] = true
		return domain.ProtocolEvidence{}, false
	}
	f.evidence[key] = evidence
	return evidence, true
}

// Admission returns the gate policy captured at build time.
func (f *Facts) Admission() (bool, time.Duration) {
	return f.AdmissionStrict, f.AdmissionWindow
}

// Route returns the captured route with this id, if it is still in the snapshot.
func (f *Facts) Route(id int64) (domain.Route, bool) {
	for _, route := range f.Routes {
		if route.ID == id {
			return route, true
		}
	}
	return domain.Route{}, false
}

// Holder owns the current snapshot and its version. Readers never block on a
// writer: a bump simply makes the next Current rebuild.
type Holder struct {
	store Store
	ttl   time.Duration
	now   func() time.Time

	mu       sync.Mutex
	facts    *Facts
	version  uint64
	lastErr  error
	building chan struct{}
}

// NewHolder starts a holder with the default TTL.
func NewHolder(store Store) *Holder {
	return &Holder{store: store, ttl: DefaultTTL, now: time.Now}
}

// WithTTL overrides the safety-net TTL (tests use a short one).
func (h *Holder) WithTTL(ttl time.Duration) *Holder {
	h.ttl = ttl
	return h
}

// Current returns a usable snapshot, rebuilding it when it is missing, expired
// or was invalidated by Bump. Concurrent callers share one build.
func (h *Holder) Current(ctx context.Context) (*Facts, error) {
	h.mu.Lock()
	if h.facts != nil && h.now().Sub(h.facts.BuiltAt) < h.ttl {
		facts := h.facts
		h.mu.Unlock()
		return facts, nil
	}
	if h.building != nil {
		done := h.building
		h.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		h.mu.Lock()
		facts, err := h.facts, h.lastErr
		h.mu.Unlock()
		if facts == nil {
			if err == nil {
				err = ctx.Err()
			}
			return nil, err
		}
		return facts, nil
	}
	done := make(chan struct{})
	h.building = done
	h.mu.Unlock()

	facts, err := h.build(ctx)

	h.mu.Lock()
	h.building = nil
	h.lastErr = err
	if facts != nil {
		h.facts = facts
		h.version++
	}
	current, currentErr := h.facts, err
	h.mu.Unlock()
	close(done)
	if current == nil {
		if currentErr == nil {
			currentErr = errMissingFacts
		}
		return nil, currentErr
	}
	return current, nil
}

var errMissingFacts = errorString("catalog: no snapshot available")

type errorString string

func (e errorString) Error() string { return string(e) }

func (h *Holder) build(ctx context.Context) (*Facts, error) {
	routes, err := h.store.Routes(ctx)
	if err != nil {
		return nil, err
	}
	strict, window, err := h.store.AdmissionPolicy(ctx)
	if err != nil {
		// The gate policy has a documented default; a read failure must not take
		// the whole listing down.
		strict, window = false, 0
	}
	return &Facts{
		Version:         h.version + 1,
		BuiltAt:         h.now(),
		Routes:          routes,
		AdmissionStrict: strict,
		AdmissionWindow: window,
		store:           h.store,
		tokenSettings:   map[int64]domain.TokenGatewaySettings{},
		tokenMissing:    map[int64]bool{},
		modelSettings:   map[int64]map[string]domain.TokenModel{},
		modelMissing:    map[int64]map[string]bool{},
		evidence:        map[EvidenceKey]domain.ProtocolEvidence{},
		evidenceMissing: map[EvidenceKey]bool{},
	}, nil
}

// Bump invalidates the snapshot. The next Current rebuilds; nothing is computed
// on the writer's path, so an admin write stays as fast as it was.
func (h *Holder) Bump() {
	h.mu.Lock()
	h.facts = nil
	h.mu.Unlock()
}

// Version is the sequence number of the last successful build. It is 0 before
// the first build and changes whenever the catalog is rebuilt, which is what the
// model-listing memo keys on.
func (h *Holder) Version() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.version
}
