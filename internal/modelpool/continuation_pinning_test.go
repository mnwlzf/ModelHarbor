package modelpool

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// Pin resolution is pure: rotation is ignored once the first turn recorded a
// host, a missing pin falls back to rotation, and a pin that is gone from the
// site's enabled endpoints must fail instead of silently changing hosts.
func TestContinuationProbeBasePinsRecordedEndpoint(t *testing.T) {
	rotating := domain.Site{BaseURL: "http://panel.test", SiteOptions: domain.SiteOptions{APIEndpoints: []domain.APIEndpoint{{URL: "http://a.test", Enabled: true}, {URL: "http://b.test", Enabled: true}}}}
	disabled := domain.Site{BaseURL: "http://panel.test", SiteOptions: domain.SiteOptions{APIEndpoints: []domain.APIEndpoint{{URL: "http://a.test", Enabled: true}, {URL: "http://b.test"}}}}
	direct := domain.Site{BaseURL: "http://only.test"}
	for _, tt := range []struct {
		name     string
		site     domain.Site
		pinned   string
		fallback string
		want     string
	}{
		{"pinned host wins over rotation", rotating, "http://b.test", "http://a.test", "http://b.test"},
		{"unpinned state rotates", rotating, "", "http://a.test", "http://a.test"},
		{"single endpoint stays pinned", direct, "http://only.test", "http://only.test", "http://only.test"},
		{"disabled pin is unavailable", disabled, "http://b.test", "http://a.test", ""},
		{"changed base url is unavailable", direct, "http://other.test", "http://other.test", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := continuationProbeBase(tt.site, tt.pinned, tt.fallback)
			if tt.want == "" {
				require.Error(t, err, "expected endpoint_unavailable, got %v", got)
				return
			}
			require.NoError(t, err, "%v %v", got, err)
			require.EqualValues(t, tt.want, got, "%v %v", got, err)
		})
	}
}

type probeEndpoint struct {
	id        string
	started   atomic.Int64
	followUps atomic.Int64
}

// encodeProbeAnswer writes one completed responses-protocol answer, the shape the
// probe decodes as a finished turn.
func encodeProbeAnswer(w http.ResponseWriter, id, text string) {
	json.NewEncoder(w).Encode(map[string]any{"id": id, "object": "response", "status": "completed", "output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}}, "usage": map[string]any{"input_tokens": 10, "output_tokens": 3}})
}

// newProbeEndpoint serves one inference host. It answers only the response ids it
// issued itself, so a follow-up sent to a sibling endpoint is rejected exactly
// like a real "response <id> not found".
func newProbeEndpoint(id string) (*probeEndpoint, *httptest.Server) {
	ep := &probeEndpoint{id: id}
	var mu sync.Mutex
	remembered := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
			return
		case "/v1/responses":
		default:
			w.WriteHeader(404)
			return
		}
		var o map[string]any
		if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
			w.WriteHeader(400)
			return
		}
		previous, _ := o["previous_response_id"].(string)
		if previous == "" {
			ep.started.Add(1)
			input, _ := o["input"].(string)
			mu.Lock()
			remembered = strings.TrimSuffix(strings.TrimPrefix(input, "Remember this exact code: "), ". Reply OK.")
			mu.Unlock()
			encodeProbeAnswer(w, ep.id, "OK")
			return
		}
		ep.followUps.Add(1)
		mu.Lock()
		known := remembered
		mu.Unlock()
		if previous != ep.id || known == "" {
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"response %q not found"}}`, previous)
			return
		}
		encodeProbeAnswer(w, ep.id, known)
	}))
	return ep, server
}

type pinFixture struct {
	store      *persistence.Store
	worker     *Worker
	token      int64
	a, b       *probeEndpoint
	urlA, urlB string
	now        time.Time
	ctx        context.Context
}

// newPinFixture builds a key on a site with two enabled apiEndpoints, so the
// platform rotation really can move a second visit to the sibling host.
func newPinFixture(t *testing.T) *pinFixture {
	t.Helper()
	f := &pinFixture{ctx: context.Background(), now: time.Now()}
	var upA, upB *httptest.Server
	f.a, upA = newProbeEndpoint("resp-a")
	f.b, upB = newProbeEndpoint("resp-b")
	f.urlA, f.urlB = upA.URL, upB.URL
	t.Cleanup(upA.Close)
	t.Cleanup(upB.Close)
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "pin.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	f.store = store
	site, err := store.CreateSite(f.ctx, domain.Site{Name: "multi", Platform: "sub2api", BaseURL: upA.URL, Enabled: true})
	require.NoError(t, err)
	err = store.UpdateSiteConfiguration(f.ctx, site, "multi", upA.URL, domain.SiteOptions{GlobalWeight: 1, APIEndpoints: []domain.APIEndpoint{{URL: upA.URL, Enabled: true}, {URL: upB.URL, Enabled: true}}})
	require.NoError(t, err)
	account, err := store.CreateAccount(f.ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	f.token, err = store.CreateAccountToken(f.ctx, account, "key", "test-only", true)
	require.NoError(t, err)
	_, err = store.RefreshTokenModels(f.ctx, f.token, []string{"m"})
	require.NoError(t, err)
	cfg, err := store.PoolConfig(f.ctx, f.token)
	require.NoError(t, err)
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeContinuation = true, true, true
	cfg.ProbeProfile, cfg.RefreshMinutes, cfg.ProbeDailyLimit = "coding", 1440, 30
	cfg.Protocols = []string{"responses"}
	err = store.SetPoolConfig(f.ctx, f.token, cfg)
	require.NoError(t, err)
	f.worker = New(store)
	return f
}

// visit reserves and runs one probe turn. It drives the probe lane directly so a
// test does not replay the whole capability chain; the visit itself is still
// reserved, budgeted and committed through the store.
func (f *pinFixture) visit(t *testing.T, feature string, at time.Time) persistence.PoolWork {
	t.Helper()
	job, ok, err := f.store.ReservePoolWork(f.ctx, f.token, f.a.id, at)
	require.NoError(t, err)
	require.True(t, ok, "no visit reserved for %s", feature)
	job.Model, job.Protocol, job.Feature, job.ClientProtocol = "m", "responses", feature, "responses"
	err = f.worker.execute(f.ctx, f.token, job, at)
	require.NoError(t, err)
	return job
}

// The follow-up visit must reach the host that created the upstream response id,
// not the endpoint the rotation happens to return next.
func TestContinuationFollowupUsesPinnedEndpoint(t *testing.T) {
	f := newPinFixture(t)
	start := f.visit(t, "continuation_start", f.now)
	state, err := f.store.ProbeResponseState(f.ctx, start, f.now)
	require.NoError(t, err)
	require.False(t, state.ID != f.a.id && state.ID != f.b.id, "first turn recorded no usable upstream id: %+v", state)
	require.False(t, state.BaseURL != f.urlA && state.BaseURL != f.urlB, "first turn did not record its endpoint: %+v", state)
	f.visit(t, "continuation", f.now.Add(2*time.Minute))
	if got := f.a.followUps.Load() + f.b.followUps.Load(); got != 1 {
		require.EqualValues(t, 1, got, "expected exactly one follow-up turn, got %d", got)
	}
	require.False(t, state.BaseURL == f.urlA && f.b.followUps.Load() != 0, "follow-up followed endpoint rotation instead of the pinned host (pinned=%s a=%d b=%d)", state.BaseURL, f.a.followUps.Load(), f.b.followUps.Load())
	require.False(t, state.BaseURL == f.urlB && f.a.followUps.Load() != 0, "follow-up followed endpoint rotation instead of the pinned host (pinned=%s a=%d b=%d)", state.BaseURL, f.a.followUps.Load(), f.b.followUps.Load())
	evidence, err := f.store.ProtocolEvidence(f.ctx, f.token, "m", "responses", "responses", "continuation")
	require.NoError(t, err, "pinned follow-up did not verify the stored context: %+v %v", evidence, err)
	require.EqualValues(t, "passed", evidence.Status, "pinned follow-up did not verify the stored context: %+v %v", evidence, err)
}

// A pinned host that is no longer an enabled endpoint ends the visit with
// endpoint_unavailable: no request is sent to the sibling host, the unusable
// first-turn context is dropped, and the capability is not marked failed.
func TestContinuationPinnedEndpointGoneNeverSwitchesHost(t *testing.T) {
	f := newPinFixture(t)
	f.visit(t, "continuation_start", f.now)
	require.EqualValues(t, 1, f.a.started.Load()+f.b.started.Load(), "first turn did not run")
	// Simulate the pinned endpoint going away while the recorded first-turn
	// context still matches this credential and endpoint snapshot.
	if _, err := f.store.DB.Exec(`UPDATE protocol_probe_states SET base_url='http://gone.test' WHERE token_id=?`, f.token); err != nil {
		require.NoError(t, err)
	}
	f.visit(t, "continuation", f.now.Add(2*time.Minute))
	if got := f.a.followUps.Load() + f.b.followUps.Load(); got != 0 {
		require.EqualValues(t, 0, got, "follow-up was sent to another host: %d", got)
	}
	var states int
	require.NoError(t, f.store.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_states WHERE token_id=?`, f.token).Scan(&states))
	require.EqualValues(t, 0, states, "unusable first-turn context retained")
	var lastError string
	require.NoError(t, f.store.DB.QueryRow(`SELECT last_error FROM model_pool_config WHERE token_id=?`, f.token).Scan(&lastError))
	require.EqualValues(t, "endpoint_unavailable", lastError, "wrong failure code for a vanished pin: %q", lastError)
	evidence, err := f.store.ProtocolEvidence(f.ctx, f.token, "m", "responses", "responses", "continuation")
	require.NoError(t, err)
	require.NotEqualValues(t, "failed", evidence.Status, "a vanished endpoint must not disprove the capability: %+v", evidence)
}
