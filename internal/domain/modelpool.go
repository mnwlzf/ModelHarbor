package domain

import "time"

type ModelPoolConfig struct {
	Version   int64 `json:"version"`
	Enabled   bool  `json:"enabled"`
	AutoProbe bool  `json:"autoProbe"`
	// Advanced probes are an explicit opt-in and share the existing visit budget.
	ProbeProfile         string   `json:"probeProfile"` // empty/basic, coding
	ProbeReasoning       bool     `json:"probeReasoning"`
	ProbeContinuation    bool     `json:"probeContinuation"`
	ProbeClientProtocols []string `json:"probeClientProtocols"`
	RefreshMinutes       int      `json:"refreshMinutes"`
	// ProbeDailyLimit is a safety valve, not a discovery quota: it only stops a
	// runaway loop. New models are bounded by DiscoveryDailyLimit instead, so a
	// catalog larger than the old 12-per-day cap can still be verified.
	ProbeDailyLimit    int `json:"probeDailyLimit"`
	ProbeValidityHours int `json:"probeValidityHours"`
	// ProbeRatePerMinute throttles new probes for the whole site origin; the
	// accounts sharing that origin take turns under it.
	ProbeRatePerMinute int `json:"probeRatePerMinute"`
	// DiscoveryDailyLimit bounds how many never-verified models one key may
	// probe per business day. Expiry re-checks are never counted against it.
	DiscoveryDailyLimit int `json:"discoveryDailyLimit"`
	// RevalidateBeforeHours is how long before valid_until a passed probe is
	// re-checked. Zero keeps the automatic validity/3 lead time.
	RevalidateBeforeHours int `json:"revalidateBeforeHours"`
	// TrafficFreshMinutes is how long a successful real request keeps this key's
	// channels "proven by live traffic": inside that window the scheduler parks the
	// synthetic probe instead of paying for it. Real traffic is the stronger
	// evidence — it carries the real downstream body — so a channel that just served
	// a request does not need a probe.
	//
	// 0 means "the caller predates this knob" and resolves to
	// DefaultTrafficFreshMinutes; a negative value turns the gate (and the traffic
	// veto) off, which is the documented way back to the pre-gate scheduler.
	TrafficFreshMinutes int      `json:"trafficFreshMinutes"`
	Protocols           []string `json:"protocols"`
	Strategy            string   `json:"strategy"`
	// BudgetResetAt is the last manual probe-budget reset (RFC3339, business
	// zone). Today's probe spend is counted from max(business midnight, this), so
	// an operator can resume probing immediately instead of waiting for the day
	// rollover. It is deliberately not part of the scheduling version: resetting a
	// counter must not invalidate a visit that is already in flight.
	BudgetResetAt      string `json:"budgetResetAt"`
	NextRefresh        string `json:"nextRefresh"`
	LastRefresh        string `json:"lastRefresh"`
	LastError          string `json:"lastError"`
	TodayProbeRequests int    `json:"todayProbeRequests"`
}

// Defaults for the scheduling knobs. They are duplicated in persistence so a
// configuration stored before these fields existed keeps working: an absent
// value is normalised to the default instead of zero (which would read as
// "never probe").
const (
	DefaultProbeRatePerMinute  = 2
	DefaultDiscoveryDailyLimit = 12
	// DefaultTrafficFreshMinutes mirrors persistence.DefaultTrafficFreshMinutes for
	// the callers that only import the domain package.
	DefaultTrafficFreshMinutes = 10
	// MinProbeDailySafetyLimit is the floor of the total probe safety valve.
	MinProbeDailySafetyLimit = 48
)

// Protocol support verdicts. Support answers "does this key+model+endpoint speak
// this protocol at all"; it is not health, and it is learned once.
const (
	SupportSupported   = "supported"
	SupportUnsupported = "unsupported"
	SupportUnknown     = "unknown"
)

const (
	// SupportPermanentUntil is the instant a supported path stays usable until:
	// protocol support does not expire. Health is proven by real traffic (the
	// gateway fails over and records a failure) or by a recovery probe after a
	// failure, which is the only scheduled probe left.
	SupportPermanentUntil int64 = 4102444800 // 2100-01-01T00:00:00Z
	// SupportRecheckHours is how long an "unsupported" verdict (the endpoint does
	// not exist on this upstream) is trusted before it is retried once. It keeps
	// an OpenAI-only site from spending a probe per model per day on /v1/messages,
	// while still discovering an upstream that later adds the endpoint.
	SupportRecheckHours = 720 // 30 days
)

// SupportRecheckDelay is SupportRecheckHours as a duration.
const SupportRecheckDelay = SupportRecheckHours * time.Hour

type ModelPoolProbe struct {
	PoolObservation
	RouteState string `json:"routeState"`
	Model      string `json:"model"`
	Protocol   string `json:"protocol"`
	Status     string `json:"status"`
	// SupportStatus is the discovered protocol support of this (key, model,
	// protocol) path: "supported", "unsupported" or "unknown". It is deliberately
	// separate from Status (health): support is learned once and stays valid until
	// the endpoint, credential or configuration changes, or a real request proves
	// the protocol absent. A supported path never expires, so no scheduled
	// revalidation is needed.
	SupportStatus string `json:"supportStatus"`
	// SupportUntil is when an unsupported verdict is worth re-discovering. A
	// supported verdict uses SupportPermanentUntil.
	SupportUntil string `json:"supportUntil"`
	TestedAt     string `json:"testedAt"`
	ValidUntil   string `json:"validUntil"`
	// DueAt is the planned re-check of this proof: validUntil minus the
	// revalidation lead time. NextAt also covers retry slots.
	DueAt     string `json:"dueAt"`
	NextAt    string `json:"nextAt"`
	ErrorCode string `json:"errorCode"`
	// Traffic* describe the most recent real request this (key, model, protocol)
	// served. The probe fields above answer "what did the prober see"; these
	// answer "what did live traffic see", and the two are allowed to disagree
	// (a channel can pass a probe and still 429 the next real request).
	TrafficAt         string                `json:"trafficAt"`
	TrafficHTTPStatus int                   `json:"trafficHttpStatus"`
	TrafficStatus     string                `json:"trafficStatus"`
	TrafficDurationMs int64                 `json:"trafficDurationMs"`
	TrafficErrorCode  string                `json:"trafficErrorCode"`
	Input             *int64                `json:"input"`
	Output            *int64                `json:"output"`
	Capabilities      ModelPoolCapabilities `json:"capabilities"`
	Compatibility     []ProtocolEvidence    `json:"compatibility"`
	Evidence          []ProtocolEvidence    `json:"evidence"`
}

// ModelPoolCapabilities deliberately uses separate statuses. A successful
// short text request proves only basic conversation; it does not prove a
// streaming or tool round-trip path.
//
// Multimodal and WebSearch are soft dimensions: the prober sends text only, so
// their status comes from real traffic and "unverified" never blocks a request.
type ModelPoolCapabilities struct {
	Basic              string `json:"basic"` // passed, failed, unverified
	Streaming          string `json:"streaming"`
	Tools              string `json:"tools"`
	StreamingTools     string `json:"streamingTools"`
	ToolRoundtrip      string `json:"toolRoundtrip"`
	Reasoning          string `json:"reasoning"`
	StreamingReasoning string `json:"streamingReasoning"`
	ReasoningTools     string `json:"reasoningTools"`
	Continuation       string `json:"continuation"`
	Multimodal         string `json:"multimodal"`
	WebSearch          string `json:"webSearch"`
}

type ProtocolEvidence struct {
	PoolObservation
	Usage            Usage  `json:"usage"`
	ClientProtocol   string `json:"clientProtocol"`
	UpstreamProtocol string `json:"upstreamProtocol"`
	Feature          string `json:"feature"`
	Status           string `json:"status"`
	TestedAt         string `json:"testedAt"`
	ValidUntil       string `json:"validUntil"`
	ErrorCode        string `json:"errorCode"`
	Source           string `json:"source"`
	// FailCount counts consecutive unsuccessful attempts for this capability. The
	// capability cooldown grows with it, so a permanently rejected capability stops
	// consuming the paid probe budget on every maintenance pass.
	FailCount int `json:"failCount"`
	// SiteID is the site the evidence was written for, derived from
	// token → account → site. It is a dimension used for aggregation and for the
	// same-site hint; it is not part of the evidence identity, and a row migrated
	// from an older schema carries the documented default of 0.
	SiteID int64 `json:"siteId"`
}

type ProtocolProbeObservation struct {
	PoolObservation
	Usage Usage `json:"usage"`
}

type PoolObservation struct {
	HTTPStatus              int    `json:"httpStatus"`
	DurationMs              int64  `json:"durationMs"`
	UpstreamRequestID       string `json:"upstreamRequestId"`
	UpstreamClientRequestID string `json:"upstreamClientRequestId"`
}

type ModelPoolStatus struct {
	Config ModelPoolConfig  `json:"config"`
	Probes []ModelPoolProbe `json:"probes"`
	// Active reports whether the site, account and key behind this pool are all
	// enabled and the key still has a credential. A manual re-probe is pointless
	// otherwise, so the page can disable the action instead of failing silently.
	Active bool `json:"active"`
}

// RouteAllowed reports whether a client key may reach a route. Legacy
// routeIds/followModelPool bindings are still ignored: a key's scope is model
// names, not route identities, so an operator can grant deepseek access without
// pinning the request to one upstream token. An empty Models list is
// unrestricted, which keeps policies written before model-level authorization
// working unchanged.
func (p KeyPolicy) RouteAllowed(r Route) bool { return p.AllowsModel(r.Name) }

// AllowsModel reports whether this key may call a model. A stored Scope wins; a
// policy written before patterns existed falls back to the exact-name list where
// an empty list still means "unrestricted".
func (p KeyPolicy) AllowsModel(name string) bool {
	if p.Scope != nil {
		return p.Scope.Allows(name)
	}
	if len(p.Models) == 0 {
		return true
	}
	for _, allowed := range p.Models {
		if allowed == name {
			return true
		}
	}
	return false
}
