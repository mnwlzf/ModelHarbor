package platform

import (
	"context"
	"fmt"
	"io"
	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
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
func ModelsForSite(ctx context.Context, site domain.Site, key string) ([]string, error) {
	base, err := InferenceBase(site)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	// Never forward bearer credentials across redirects, including same-host hops.
	client := SiteClient(site, &http.Client{Timeout: 20 * time.Second})
	defer client.CloseIdleConnections()
	res, err := diagnosticDo(client, req, "models_catalog")
	if err != nil {
		return nil, fmt.Errorf("无法连接上游，请检查地址、网络与证书")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("上游模型接口返回 HTTP %d；请检查站点地址与调用凭证", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4*1024*1024+1))
	if err != nil || len(raw) > 4*1024*1024 {
		return nil, fmt.Errorf("上游模型响应过大或读取失败")
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err = jsonsafe.Unmarshal(raw, &body); err != nil || body.Data == nil {
		return nil, fmt.Errorf("上游模型列表格式不兼容，预期 data 数组")
	}
	seen := map[string]bool{}
	items := []string{}
	for _, m := range body.Data {
		id := strings.TrimSpace(m.ID)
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
