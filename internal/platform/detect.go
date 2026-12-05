package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// SiteDetection reports the platform found from public endpoints plus a short
// human-readable reason when nothing matched. No credentials are sent.
type SiteDetection struct {
	Platform string `json:"platform"`
	Detail   string `json:"detail"`
}

type probeResult struct {
	status int
	err    error
	body   map[string]json.RawMessage
}

// DetectSite reads only public endpoints. It follows redirects (http→https is
// common) because no credential is attached to these requests.
func DetectSite(ctx context.Context, site domain.Site) SiteDetection {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client := SiteClient(site, &http.Client{Timeout: 6 * time.Second})
	defer client.CloseIdleConnections()
	// Public probes may legitimately redirect to the canonical host (usually
	// http→https or a panel hostname). Site custom headers are added per hop by
	// the transport, so a cross-origin hop must suppress them.
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			*req = *req.WithContext(context.WithValue(req.Context(), siteHeadersDisabled{}, true))
		}
		return nil
	}

	probe := func(path string) probeResult {
		result := probeResult{}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(site.BaseURL, "/")+path, nil)
		if err != nil {
			result.err = err
			return result
		}
		req.Header.Set("Accept", "application/json")
		res, err := diagnosticDo(client, req, "site_detection")
		if err != nil {
			result.err = err
			return result
		}
		defer res.Body.Close()
		result.status = res.StatusCode
		if res.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 8*1024))
			return result
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 512*1024+1))
		if err != nil || len(raw) > 512*1024 {
			result.err = fmt.Errorf("response too large")
			return result
		}
		if json.Unmarshal(raw, &result.body) != nil {
			result.err = fmt.Errorf("not json")
			result.body = nil
		}
		return result
	}

	var notes []string
	note := func(label string, r probeResult) {
		switch {
		case r.err != nil:
			notes = append(notes, label+" 无法访问")
		case r.status == http.StatusUnauthorized || r.status == http.StatusForbidden:
			notes = append(notes, fmt.Sprintf("%s 返回 %d（可能需要登录或被防护拦截）", label, r.status))
		case r.status != http.StatusOK:
			notes = append(notes, fmt.Sprintf("%s 返回 %d", label, r.status))
		default:
			notes = append(notes, label+" 响应不匹配已知特征")
		}
	}

	// Sub2API: public settings object with site metadata and registration flags.
	sub := probe("/api/v1/settings/public")
	if sub.body != nil {
		var code int
		var data map[string]json.RawMessage
		codeOK := sub.body["code"] != nil && json.Unmarshal(sub.body["code"], &code) == nil && code == 0
		if codeOK && json.Unmarshal(sub.body["data"], &data) == nil {
			if data["site_name"] != nil && (data["registration_enabled"] != nil || data["email_verify_enabled"] != nil || data["api_base_url"] != nil) {
				return SiteDetection{Platform: "sub2api", Detail: "识别到 Sub2API 公开设置接口"}
			}
		}
	}
	note("/api/v1/settings/public", sub)

	// New API / One API: /api/status exposes system_name and version publicly.
	for _, path := range []string{"/api/status", "/api/status/"} {
		st := probe(path)
		if st.body != nil {
			var success bool
			var data map[string]json.RawMessage
			ok := json.Unmarshal(st.body["success"], &success) == nil && success
			if ok && json.Unmarshal(st.body["data"], &data) == nil {
				var systemName, version string
				_ = json.Unmarshal(data["system_name"], &systemName)
				_ = json.Unmarshal(data["version"], &version)
				if strings.TrimSpace(systemName) != "" || (version != "" && data["quota_per_unit"] != nil) {
					return SiteDetection{Platform: "new-api", Detail: "识别到 New API /api/status 公开信息"}
				}
			}
		}
		note(path, st)
	}

	return SiteDetection{Platform: "unknown", Detail: strings.Join(notes, "；") + "。可手动选择平台，或填写站点代理/请求头后重试"}
}
