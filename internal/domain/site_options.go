package domain

type APIEndpoint struct {
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
}
type CustomHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
type SiteOptions struct {
	ProxyURL                            string         `json:"proxyUrl"`
	APIEndpoints                        []APIEndpoint  `json:"apiEndpoints"`
	CustomHeaders                       []CustomHeader `json:"customHeaders"`
	CustomHeadersOverrideRequestHeaders bool           `json:"customHeadersOverrideRequestHeaders"`
	ParamOverride                       map[string]any `json:"paramOverride"`
	GlobalWeight                        float64        `json:"globalWeight"`
	// AutoProbeDefault decides whether a key created on this site starts with
	// automatic model discovery and probing enabled. Nil keeps the gateway
	// default (enabled); set false to opt this site out. It is scheduling policy,
	// not part of the endpoint identity, so changing it never invalidates probe
	// evidence.
	AutoProbeDefault *bool `json:"autoProbeDefault,omitempty"`
}
