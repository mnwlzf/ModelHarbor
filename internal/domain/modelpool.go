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

// RouteAllowed no longer binds client credentials to route identities. Routes
// describe model pools; source, rate and budget restrictions are applied to each
// candidate at request time. Legacy routeIds/followModelPool fields are ignored.
func (p KeyPolicy) RouteAllowed(r Route) bool { return true }
