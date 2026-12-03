package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"modelharbor/internal/domain"
)

// DetectSite only accepts explicit public platform markers; a generic JSON 200
// is not evidence of support. No credentials or inference requests are used.
func DetectSite(ctx context.Context, site domain.Site) string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client := SiteClient(site, &http.Client{Timeout: 4 * time.Second})
	defer client.CloseIdleConnections()
	read := func(path string) map[string]json.RawMessage {
		req, err := http.NewRequestWithContext(ctx, "GET", site.BaseURL+path, nil)
		if err != nil {
			return nil
		}
		res, err := client.Do(req)
		if err != nil {
			return nil
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 512*1024+1))
		if err != nil || len(raw) > 512*1024 {
			return nil
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		return m
	}
	if m := read("/api/v1/settings/public"); m != nil {
		var code int
		var data map[string]json.RawMessage
		if m["code"] != nil && json.Unmarshal(m["code"], &code) == nil && code == 0 && json.Unmarshal(m["data"], &data) == nil {
			// These are Sub2API's public settings contract, not a website title guess.
			if data["registration_enabled"] != nil && data["email_verify_enabled"] != nil && data["site_name"] != nil {
				return "sub2api"
			}
		}
	}
	if m := read("/api/status"); m != nil {
		var success bool
		var data map[string]json.RawMessage
		if json.Unmarshal(m["success"], &success) == nil && success && json.Unmarshal(m["data"], &data) == nil && data["version"] != nil && data["system_name"] != nil && data["quota_per_unit"] != nil {
			return "new-api"
		}
	}
	return "unknown"
}
