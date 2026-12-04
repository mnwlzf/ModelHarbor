package domain

type ModelPoolConfig struct {
	Version   int64 `json:"version"`
	Enabled   bool  `json:"enabled"`
	AutoProbe bool  `json:"autoProbe"`
	// Advanced probes are an explicit opt-in and share the existing visit budget.
	ProbeProfile         string   `json:"probeProfile"` // empty/basic, coding
	ProbeReasoning       bool     `json:"probeReasoning"`
	ProbeContinuation    bool     `json:"probeContinuation"`
	ProbeClientProtocols []string `json:"probeClientProtocols"`
	EnableNew            bool     `json:"enableNew"`
	RefreshMinutes       int      `json:"refreshMinutes"`
	ProbeDailyLimit      int      `json:"probeDailyLimit"`
	ProbeValidityHours   int      `json:"probeValidityHours"`
	Protocols            []string `json:"protocols"`
	Strategy             string   `json:"strategy"`
	NextRefresh          string   `json:"nextRefresh"`
	LastRefresh          string   `json:"lastRefresh"`
	LastError            string   `json:"lastError"`
	TodayProbeRequests   int      `json:"todayProbeRequests"`
}

type ModelPoolProbe struct {
	PoolObservation
	RouteState    string                `json:"routeState"`
	Model         string                `json:"model"`
	Protocol      string                `json:"protocol"`
	Status        string                `json:"status"`
	TestedAt      string                `json:"testedAt"`
	ValidUntil    string                `json:"validUntil"`
	NextAt        string                `json:"nextAt"`
	ErrorCode     string                `json:"errorCode"`
	Input         *int64                `json:"input"`
	Output        *int64                `json:"output"`
	Capabilities  ModelPoolCapabilities `json:"capabilities"`
	Compatibility []ProtocolEvidence    `json:"compatibility"`
	Evidence      []ProtocolEvidence    `json:"evidence"`
}

// ModelPoolCapabilities deliberately uses separate statuses. A successful
// short text request proves only basic conversation; it does not prove a
// streaming or tool round-trip path.
type ModelPoolCapabilities struct {
	Basic              string `json:"basic"` // passed, failed, unverified
	Streaming          string `json:"streaming"`
	Tools              string `json:"tools"`
	StreamingTools     string `json:"streamingTools"`
	ToolRoundtrip      string `json:"toolRoundtrip"`
	Reasoning          string `json:"reasoning"`
	StreamingReasoning string `json:"streamingReasoning"`
	Continuation       string `json:"continuation"`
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
}

// RouteAllowed preserves explicit route grants and optionally follows future
// automatically managed model pools; it never grants manual routes implicitly.
func (p KeyPolicy) RouteAllowed(r Route) bool {
	for _, id := range p.RouteIDs {
		if id == r.ID {
			return true
		}
	}
	return p.FollowModelPool && r.Managed
}
