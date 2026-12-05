package platform

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
)

type Capability struct {
	Platform      string `json:"platform"`
	Models        bool   `json:"models"`
	LogCollection bool   `json:"logCollection"`
	Reserved      bool   `json:"reserved,omitempty"`
}

func Capabilities() []Capability {
	return []Capability{{Platform: "sub2api", Models: true}, {Platform: "new-api", Models: true}, {Platform: "one-api", Reserved: true}}
}

func NormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("请填写不含用户信息、查询参数或片段的 HTTP(S) 根地址")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(u.Path, "/v1") {
		return "", fmt.Errorf("站点地址不能以 /v1 结尾，请填写根地址")
	}
	return u.String(), nil
}

func Models(ctx context.Context, base, key string) ([]string, error) {
	return ModelsForSite(ctx, domain.Site{BaseURL: base}, key)
}

// A key may belong to an OpenAI-compatible gateway, an Anthropic-native
// endpoint or Gemini. Each exposes the catalog at a different path with
// different authentication, so the standard list is tried first and the native
// shapes are used only when that path is not served for this credential.
type modelCatalogAttempt struct {
	path  string
	setup func(*http.Request)
	parse func([]byte) ([]string, error)
}

func ModelsForSite(ctx context.Context, site domain.Site, key string) ([]string, error) {
	base, err := InferenceBase(site)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client := SiteClient(site, &http.Client{Timeout: 20 * time.Second})
	defer client.CloseIdleConnections()
	attempts := []modelCatalogAttempt{
		{
			path:  "/v1/models",
			setup: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) },
			parse: parseDataModels,
		},
		{
			// Anthropic defaults to 20 entries; 1000 is its documented maximum.
			path: "/v1/models?limit=1000",
			setup: func(r *http.Request) {
				r.Header.Set("x-api-key", key)
				r.Header.Set("anthropic-version", "2023-06-01")
			},
			parse: parseDataModels,
		},
		{
			path:  "/v1beta/models?pageSize=1000",
			setup: func(r *http.Request) { r.Header.Set("x-goog-api-key", key) },
			parse: parseGeminiModels,
		},
	}
	var lastErr error
	sawEmpty := false
	for _, attempt := range attempts {
		if ctx.Err() != nil {
			break
		}
		items, status, err := readModelCatalog(ctx, client, base, attempt)
		if err == nil {
			if len(items) == 0 {
				// An empty 200 from /v1/models can mean the credential speaks a
				// different catalog protocol; try the native shapes before
				// concluding the key really has no models.
				sawEmpty = true
				lastErr = nil
				continue
			}
			return items, nil
		}
		lastErr = err
		// A transport failure, throttling or server error means the endpoint is
		// unhealthy, not that the credential speaks another protocol. A 200 with
		// an unexpected body shape, however, means this path did not serve the
		// catalog; try the native protocol shapes before failing.
		if !catalogFallbackStatus(status) && status != http.StatusOK {
			return nil, err
		}
	}
	if sawEmpty {
		return []string{}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("无法连接上游，请检查地址、网络与证书")
	}
	return nil, lastErr
}

func catalogFallbackStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	}
	return false
}

func readModelCatalog(ctx context.Context, client *http.Client, base string, attempt modelCatalogAttempt) ([]string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+attempt.path, nil)
	if err != nil {
		return nil, 0, err
	}
	attempt.setup(req)
	req.Header.Set("Accept", "application/json")
	// Never forward credentials across redirects, including same-host hops.
	res, err := diagnosticDo(client, req, "models_catalog")
	if err != nil {
		return nil, 0, fmt.Errorf("无法连接上游，请检查地址、网络与证书")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 8*1024))
		return nil, res.StatusCode, fmt.Errorf("上游模型接口返回 HTTP %d；请检查站点地址与调用凭证", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4*1024*1024+1))
	if err != nil || len(raw) > 4*1024*1024 {
		return nil, res.StatusCode, fmt.Errorf("上游模型响应过大或读取失败")
	}
	items, err := attempt.parse(raw)
	if err != nil {
		return nil, res.StatusCode, err
	}
	return items, res.StatusCode, nil
}

func parseDataModels(raw []byte) ([]string, error) {
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := jsonsafe.Unmarshal(raw, &body); err != nil || body.Data == nil {
		return nil, fmt.Errorf("上游模型列表格式不兼容，预期 data 数组")
	}
	ids := make([]string, 0, len(body.Data))
	for _, m := range body.Data {
		ids = append(ids, m.ID)
	}
	return normalizeModelIDs(ids)
}

func parseGeminiModels(raw []byte) ([]string, error) {
	var body struct {
		Models []struct {
			Name                       string   `json:"name"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := jsonsafe.Unmarshal(raw, &body); err != nil || body.Models == nil {
		return nil, fmt.Errorf("上游 Gemini 模型列表格式不兼容，预期 models 数组")
	}
	ids := make([]string, 0, len(body.Models))
	for _, m := range body.Models {
		// supportedGenerationMethods is optional in older responses; when present
		// it is the authority on whether the model can generate text at all.
		if len(m.SupportedGenerationMethods) > 0 {
			conversational := false
			for _, method := range m.SupportedGenerationMethods {
				if method == "generateContent" || method == "streamGenerateContent" {
					conversational = true
					break
				}
			}
			if !conversational {
				continue
			}
		}
		// Gemini returns resource names such as "models/gemini-2.5-pro".
		ids = append(ids, strings.TrimPrefix(strings.TrimSpace(m.Name), "models/"))
	}
	return normalizeModelIDs(ids)
}

func normalizeModelIDs(ids []string) ([]string, error) {
	seen := map[string]bool{}
	items := []string{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("上游模型列表存在空模型 ID")
		}
		if !seen[id] {
			seen[id] = true
			items = append(items, id)
		}
	}
	sort.Strings(items)
	return items, nil
}
