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
}
