package httpapi

import (
	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
	"net/http"
)

func (s *Server) detectSite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BaseURL string `json:"baseUrl"`
		domain.SiteOptions
	}
	if !decode(w, r, &in) {
		return
	}
	base, err := platform.NormalizeURL(in.BaseURL)
	if err != nil {
		problem(w, 400, "invalid_site_url", "主站点 URL 无效")
		return
	}
	options, err := platform.ValidateSiteOptions(in.SiteOptions)
	if err != nil {
		problem(w, 400, "invalid_site_options", err.Error())
		return
	}
	result := platform.DetectSite(r.Context(), domain.Site{BaseURL: base, SiteOptions: options})
	write(w, 200, map[string]string{"platform": result.Platform, "detail": result.Detail})
}
