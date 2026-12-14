// Package platform 定义上游适配器契约与 URL/请求构造的公共约束。
// 需求编号：MH-SPEC-02 §3.1、MH-SPEC-06 FR-PROTO-001/002、NFR-SEC-006/007。
package platform

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"modelharbor/internal/domain"
)

// Request 是发往上游的调用面请求。Path 以 `/` 开头（例如 `/v1/chat/completions`）。
// Header 只应包含协议协商头与 Content-Type；调用方凭证由适配器统一注入。
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// Adapter 是唯一的出网入口。实现必须：
//   - 不自动跟随重定向（NFR-SEC-006）；
//   - 只把凭证放在 Authorization 头，不拼进 URL；
//   - 对跨源/自定义头做白名单校验（NFR-SEC-007/008）。
type Adapter interface {
	// ListModels 读取上游模型目录（FR-UP-028），失败返回错误分类。
	ListModels(ctx context.Context, site domain.Site, credential string) ([]string, error)
	// Forward 发送一次推理/探测请求；调用方负责关闭响应体。
	Forward(ctx context.Context, site domain.Site, credential string, req Request) (*http.Response, error)
}

// ValidateSiteURL 校验站点根地址（FR-UP-001 / NFR-SEC-006）：
// 仅 HTTP(S)；禁止 URL 内凭证、查询参数、片段；返回去掉尾部斜杠的规范地址。
func ValidateSiteURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("站点地址不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("站点地址非法：%v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("站点地址只允许 HTTP(S)")
	}
	if u.User != nil {
		return "", fmt.Errorf("站点地址不能包含内嵌凭证")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("站点地址不能包含查询参数或片段")
	}
	if u.Host == "" {
		return "", fmt.Errorf("站点地址缺少主机名")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// JoinURL 拼接站点根地址与调用路径，保留根地址的子路径前缀。
func JoinURL(baseURL, path string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("站点地址非法：%v", err)
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	base.Path = strings.TrimRight(base.Path, "/") + path
	base.RawQuery = ""
	base.Fragment = ""
	return base.String(), nil
}

// IsAuthHeader 用于站点自定义头黑名单（NFR-SEC-007）。
func IsAuthHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key":
		return true
	default:
		return false
	}
}

// NegotiationHeader 是唯一允许从客户端透传到上游的头（FR-PROTO-002）。
func NegotiationHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "anthropic-version", "anthropic-beta", "openai-beta":
		return true
	default:
		return false
	}
}

// CopyNegotiationHeaders 只复制协议协商头；重复/超长/含换行的值不转发。
func CopyNegotiationHeaders(dst, src http.Header) {
	for name, values := range src {
		if !NegotiationHeader(name) || len(values) != 1 {
			continue
		}
		v := values[0]
		if len(v) > 1024 || strings.ContainsAny(v, "\r\n") {
			continue
		}
		dst.Set(name, v)
	}
}
