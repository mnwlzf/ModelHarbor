package domain

type Site struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Platform      string `json:"platform"`
	BaseURL       string `json:"baseUrl"`
	Enabled       bool   `json:"enabled"`
	HasCredential bool   `json:"hasCredential"`
	CreatedAt     string `json:"createdAt"`
}

type Channel struct {
	ID            int64  `json:"id"`
	SiteID        int64  `json:"siteId"`
	UpstreamModel string `json:"upstreamModel"`
	Priority      int    `json:"priority"`
}

type Route struct {
	ID       int64     `json:"id"`
	Name     string    `json:"name"`
	Strategy string    `json:"strategy"`
	Enabled  bool      `json:"enabled"`
	Channels []Channel `json:"channels"`
}

type Candidate struct {
	SiteID        int64  `json:"siteId"`
	SiteName      string `json:"siteName"`
	Platform      string `json:"platform"`
	UpstreamModel string `json:"upstreamModel"`
	Priority      int    `json:"priority"`
	Eligible      bool   `json:"eligible"`
	Reason        string `json:"reason"`
}

type Decision struct {
	RouteID    int64       `json:"routeId"`
	Model      string      `json:"model"`
	Strategy   string      `json:"strategy"`
	Candidates []Candidate `json:"candidates"`
}
