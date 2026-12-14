// 本文件实现 platform.Adapter（Sub2API / OpenAI 兼容）。
//
// 需求编号：MH-SPEC-02 FR-UP-001/002/028、FR-UP-007/008；MH-SPEC-06 FR-PROTO-001/002/003；
// NFR-SEC-006/007/010。契约定义见 platform.go（已冻结，不修改）。
package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"modelharbor/internal/domain"
)

const (
	// adapterUserAgent 是出网请求的固定 UA（便于上游识别，不携带版本/主机信息）。
	adapterUserAgent = "modelharbor"

	// maxCatalogBytes 是目录响应上限（FR-UP-015：单响应 4 MiB）。
	maxCatalogBytes = 4 << 20

	// maxDetectBytes 是公开探测响应上限（FR-UP-002：512 KiB）。
	maxDetectBytes = 512 << 10

	// maxModelNameRunes 是模型名长度上限，防止异常目录撑爆 token_models（FR-UP-028）。
	maxModelNameRunes = 256

	// forwardResponseHeaderTimeout 只限制"等待响应头"，不断开长流式响应；
	// 因此不设置 http.Client.Timeout（MH-SPEC-05 / MH-SPEC-06 FR-PROTO-020）。
	forwardResponseHeaderTimeout = 60 * time.Second
	dialTimeout                  = 10 * time.Second
	tlsHandshakeTimeout          = 10 * time.Second

	// 公开探测：8 秒总超时、6 秒单请求超时、最多 5 跳（FR-UP-002）。
	detectTotalTimeout   = 8 * time.Second
	detectRequestTimeout = 6 * time.Second
	detectMaxRedirects   = 5
)

// Sub2API 实现 platform.Adapter。
//
// 命名表示主要目标平台是 Sub2API；调用面统一按 OpenAI 兼容处理，模型目录按
// `/v1/models` → Anthropic 原生 → Gemini 原生 的顺序回退（FR-UP-028）。
// 该类型无状态，可并发使用。
type Sub2API struct{}

// New 返回默认上游适配器。
func New() *Sub2API { return &Sub2API{} }

// UpstreamError 是分类后的上游 HTTP 失败。
//
// Error() 文本以 "upstream <status>" 结尾，便于上层按状态码分类
// （404/405 = 端点不存在，可回退或换协议；401/403 = 凭证；5xx = 上游故障）。
// 按 NFR-SEC-010，错误不携带上游响应正文。
type UpstreamError struct {
	Op     string
	Status int
}

func (e *UpstreamError) Error() string {
	if e.Op == "" {
		return fmt.Sprintf("upstream %d", e.Status)
	}
	return fmt.Sprintf("%s: upstream %d", e.Op, e.Status)
}

var (
	transportOnce    sync.Once
	forwardTransport *http.Transport
)

// transport 返回进程内共享的传输层配置。所有超时都在传输层，避免截断流式响应。
func transport() *http.Transport {
	transportOnce.Do(func() {
		forwardTransport = &http.Transport{
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ResponseHeaderTimeout: forwardResponseHeaderTimeout,
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	})
	return forwardTransport
}

// newForwardClient 不跟随重定向（NFR-SEC-006），且不设 Client.Timeout。
func newForwardClient() *http.Client {
	return &http.Client{
		Transport: transport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ListModels 读取上游模型目录（FR-UP-028）：
//
//	GET {base}/v1/models                      OpenAI 兼容
//	GET {base}/v1/models?limit=1000           Anthropic 原生（仅前一步 404/405 时）
//	GET {base}/v1beta/models?pageSize=1000    Gemini 原生（仅前两步 404/405 时）
//
// 401/403/5xx/网络错误不回退（避免把鉴权失败当成"端点不存在"）。
func (s *Sub2API) ListModels(ctx context.Context, site domain.Site, credential string) ([]string, error) {
	if _, err := ValidateSiteURL(site.BaseURL); err != nil {
		return nil, fmt.Errorf("站点地址非法: %w", err)
	}
	attempts := []struct {
		path  string
		parse func([]byte) ([]string, error)
	}{
		{path: "/v1/models", parse: parseOpenAIModelIDs},
		{path: "/v1/models?limit=1000", parse: parseAnthropicModelIDs},
		{path: "/v1beta/models?pageSize=1000", parse: parseGeminiModelNames},
	}
	var lastErr error
	for _, attempt := range attempts {
		names, err := s.fetchModelCatalog(ctx, site.BaseURL, attempt.path, credential, attempt.parse)
		if err == nil {
			return names, nil
		}
		lastErr = err
		var upstream *UpstreamError
		if !errors.As(err, &upstream) ||
			(upstream.Status != http.StatusNotFound && upstream.Status != http.StatusMethodNotAllowed) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (s *Sub2API) fetchModelCatalog(ctx context.Context, baseURL, path, credential string,
	parse func([]byte) ([]string, error)) ([]string, error) {
	u, err := joinURLWithQuery(baseURL, path)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("构造目录请求失败: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+credential)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", adapterUserAgent)

	resp, err := newForwardClient().Do(req)
	if err != nil {
		// 不把 URL 写进错误文本（NFR-SEC-010）；网络错误统一为目录读取失败。
		return nil, fmt.Errorf("读取上游模型目录失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := readLimited(resp.Body, maxCatalogBytes)
	if err != nil {
		return nil, fmt.Errorf("读取上游模型目录失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &UpstreamError{Op: "list models", Status: resp.StatusCode}
	}
	return parse(body)
}

// joinURLWithQuery 拼接路径与查询串。platform.JoinURL 只接受路径，会把 "?" 转义。
func joinURLWithQuery(baseURL, pathWithQuery string) (string, error) {
	path, query, _ := strings.Cut(pathWithQuery, "?")
	joined, err := JoinURL(baseURL, path)
	if err != nil {
		return "", err
	}
	if query == "" {
		return joined, nil
	}
	return joined + "?" + query, nil
}

func readLimited(r io.Reader, max int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > max {
		return nil, fmt.Errorf("响应超过 %d 字节上限", max)
	}
	return body, nil
}

// parseOpenAIModelIDs 解析 `{"data":[{"id":"..."}]}`（OpenAI 兼容）。
func parseOpenAIModelIDs(body []byte) ([]string, error) {
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("上游模型列表响应非法: %w", err)
	}
	names := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		names = append(names, item.ID)
	}
	return normalizeModelNames(names)
}

// parseAnthropicModelIDs 解析 Anthropic 原生目录（同样使用 data[].id）。
func parseAnthropicModelIDs(body []byte) ([]string, error) {
	return parseOpenAIModelIDs(body)
}

// parseGeminiModelNames 解析 `{"models":[{"name":"models/gemini-..."}]}`。
func parseGeminiModelNames(body []byte) ([]string, error) {
	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("上游模型列表响应非法: %w", err)
	}
	names := make([]string, 0, len(payload.Models))
	for _, item := range payload.Models {
		names = append(names, strings.TrimPrefix(item.Name, "models/"))
	}
	return normalizeModelNames(names)
}

// normalizeModelNames 去空白、去重、校验长度与控制字符；空目录视为失败，
// 避免用一次异常响应清空本地目录（FR-UP-029 的"保留历史策略"前提是目录有效）。
func normalizeModelNames(raw []string) ([]string, error) {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if name == "" {
			continue
		}
		if len([]rune(name)) > maxModelNameRunes {
			return nil, fmt.Errorf("上游模型名过长（上限 %d 字符）", maxModelNameRunes)
		}
		invalid := false
		for _, r := range name {
			if unicode.IsControl(r) {
				invalid = true
				break
			}
		}
		if invalid {
			return nil, fmt.Errorf("上游模型名包含控制字符")
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("上游未返回任何模型")
	}
	return out, nil
}

// Forward 发送一次调用面/探测请求（FR-PROTO-001/002/003）：
//   - URL 用 joinURLWithQuery 拼接，保留站点根地址的子路径前缀，并允许 Path 携带
//     查询串（Gemini 流式原生路径 `/v1beta/models/{m}:streamGenerateContent?alt=sse`）；
//   - 默认 POST，复制调用方给的协议头；
//   - 统一注入 Authorization: Bearer <credential> 与 UA；
//   - 应用站点自定义头，但鉴权类头直接拒绝（NFR-SEC-007）；
//   - 不跟随重定向（NFR-SEC-006）。
func (s *Sub2API) Forward(ctx context.Context, site domain.Site, credential string, req Request) (*http.Response, error) {
	if _, err := ValidateSiteURL(site.BaseURL); err != nil {
		return nil, fmt.Errorf("站点地址非法: %w", err)
	}
	u, err := joinURLWithQuery(site.BaseURL, req.Path)
	if err != nil {
		return nil, err
	}
	method := req.Method
	if method == "" {
		method = http.MethodPost
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("构造上游请求失败: %w", err)
	}
	for name, values := range req.Header {
		for _, value := range values {
			httpReq.Header.Add(name, value)
		}
	}
	httpReq.Header.Set("User-Agent", adapterUserAgent)
	if err := ApplyCustomHeaders(httpReq.Header, site.Options.CustomHeaders); err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+credential)

	resp, err := newForwardClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("上游请求失败: %w", err)
	}
	return resp, nil
}

// ApplyCustomHeaders 应用站点自定义头（FR-UP-007 / FR-PROTO-003）。
// 鉴权类头命中黑名单时返回错误而不是静默跳过，避免"配置了却没生效"。
func ApplyCustomHeaders(header http.Header, custom map[string]string) error {
	for name, value := range custom {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return fmt.Errorf("站点自定义请求头名称不能为空")
		}
		if IsAuthHeader(trimmed) {
			return fmt.Errorf("站点自定义请求头不能覆盖鉴权头 %q", trimmed)
		}
		if strings.ContainsAny(trimmed, " \t\r\n:") || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("站点自定义请求头 %q 非法", trimmed)
		}
		header.Set(trimmed, value)
	}
	return nil
}

// DetectResult 是平台探测诊断结果（FR-UP-002：unknown + 逐条中文原因）。
type DetectResult struct {
	Platform string   `json:"platform"`
	Reasons  []string `json:"reasons,omitempty"`
}

// Detect 只读公开端点判断平台，不发送任何凭证（FR-UP-001/002）。
// 顺序：Sub2API 公开设置 → New API 状态端点；均不匹配返回 unknown + 原因。
func (s *Sub2API) Detect(ctx context.Context, baseURL string) DetectResult {
	base, err := ValidateSiteURL(baseURL)
	if err != nil {
		return DetectResult{Platform: "unknown", Reasons: []string{"站点地址非法：" + err.Error()}}
	}
	totalCtx, cancel := context.WithTimeout(ctx, detectTotalTimeout)
	defer cancel()

	client := &http.Client{
		Transport: transport(),
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= detectMaxRedirects {
				return errors.New("公开探测重定向过多")
			}
			return nil
		},
	}
	reasons := make([]string, 0, 4)

	// 1) Sub2API：/api/v1/settings/public
	body, status, err := getPublicEndpoint(totalCtx, client, base, "/api/v1/settings/public")
	switch {
	case err != nil:
		reasons = append(reasons, "Sub2API 公开设置读取失败："+err.Error())
	case isSub2APIPublicSettings(body):
		return DetectResult{Platform: domain.PlatformSub2API}
	default:
		reasons = append(reasons, fmt.Sprintf("Sub2API 公开设置不匹配（HTTP %d）", status))
	}

	// 2) New API：/api/status 与 /api/status/
	for _, path := range []string{"/api/status", "/api/status/"} {
		body, status, err = getPublicEndpoint(totalCtx, client, base, path)
		if err != nil {
			reasons = append(reasons, "New API 状态端点读取失败："+err.Error())
			continue
		}
		if isNewAPIStatus(body) {
			return DetectResult{Platform: domain.PlatformNewAPI}
		}
		reasons = append(reasons, fmt.Sprintf("New API 状态端点不匹配（HTTP %d）", status))
	}
	return DetectResult{Platform: "unknown", Reasons: reasons}
}

// DetectPlatform 是 FR-UP-002 的强制入口：无法识别时返回错误（调用方仍可手工选平台）。
func (s *Sub2API) DetectPlatform(ctx context.Context, baseURL string) (string, error) {
	result := s.Detect(ctx, baseURL)
	if result.Platform == "" || result.Platform == "unknown" {
		return "unknown", fmt.Errorf("无法识别上游平台：%s", strings.Join(result.Reasons, "；"))
	}
	return result.Platform, nil
}

// getPublicEndpoint 请求公开端点：单请求 6 秒超时、响应上限 512 KiB、不发送凭证。
func getPublicEndpoint(ctx context.Context, client *http.Client, baseURL, path string) ([]byte, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, detectRequestTimeout)
	defer cancel()
	u, err := joinURLWithQuery(baseURL, path)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("构造公开端点请求失败")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", adapterUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("请求公开端点失败")
	}
	defer resp.Body.Close()
	body, err := readLimited(resp.Body, maxDetectBytes)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

// isSub2APIPublicSettings 实现 FR-UP-002 的识别规则：
// code==0 且 data.site_name 非空，且包含 registration_enabled/email_verify_enabled/api_base_url 之一。
func isSub2APIPublicSettings(body []byte) bool {
	var payload struct {
		Code json.RawMessage            `json:"code"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	if !isJSONZero(payload.Code) || len(payload.Data) == 0 {
		return false
	}
	var siteName string
	if raw, ok := payload.Data["site_name"]; ok {
		_ = json.Unmarshal(raw, &siteName)
	}
	if strings.TrimSpace(siteName) == "" {
		return false
	}
	for _, key := range []string{"registration_enabled", "email_verify_enabled", "api_base_url"} {
		if _, ok := payload.Data[key]; ok {
			return true
		}
	}
	return false
}

// isNewAPIStatus 实现 FR-UP-002 的识别规则：
// success==true 且 data.system_name 非空；或 version 非空且响应含 quota_per_unit。
func isNewAPIStatus(body []byte) bool {
	var payload struct {
		Success *bool                      `json:"success"`
		Version string                     `json:"version"`
		Data    map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	if payload.Success != nil && *payload.Success {
		var systemName string
		if raw, ok := payload.Data["system_name"]; ok {
			_ = json.Unmarshal(raw, &systemName)
		}
		if strings.TrimSpace(systemName) != "" {
			return true
		}
	}
	return strings.TrimSpace(payload.Version) != "" && bytes.Contains(body, []byte("quota_per_unit"))
}

// isJSONZero 接受数字 0 或字符串 "0"（不同上游版本的 code 类型不一致）。
func isJSONZero(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return number.String() == "0"
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return strings.TrimSpace(text) == "0"
	}
	return false
}
