package platform

import (
	"encoding/json"
	"errors"
	"math"
	"modelharbor/internal/domain"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"time"
)

var endpointRotation sync.Map

// ValidateSiteOptions restricts customization to transport and safe sampling options.
// Security/routing/billing fields are not accepted as arbitrary request overrides.
func ValidateSiteOptions(o domain.SiteOptions) (domain.SiteOptions, error) {
	if o.GlobalWeight == 0 {
		o.GlobalWeight = 1
	}
	if math.IsNaN(o.GlobalWeight) || math.IsInf(o.GlobalWeight, 0) || o.GlobalWeight < 0.01 || o.GlobalWeight > 100 {
		return o, errors.New("站点权重应为 0.01–100")
	}
	if len(o.APIEndpoints) > 20 || len(o.CustomHeaders) > 32 {
		return o, errors.New("端点或自定义请求头数量过多")
	}
	if o.ProxyURL != "" {
		u, e := url.Parse(o.ProxyURL)
		if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
			return o, errors.New("代理地址须为 HTTP(S) 或 SOCKS5 地址")
		}
		// Proxy credentials would be persisted in site options and returned by
		// every site listing, so they are not accepted at all.
		if u.User != nil {
			return o, errors.New("代理地址不能包含用户名或密码，请使用无需认证的代理")
		}
	}
	seen := map[string]bool{}
	for i, ep := range o.APIEndpoints {
		n, e := NormalizeURL(ep.URL)
		if e != nil || seen[n] {
			return o, errors.New("API 端点无效或重复")
		}
		seen[n] = true
		o.APIEndpoints[i].URL = n
	}
	seen = map[string]bool{}
	for i, h := range o.CustomHeaders {
		key := textproto.CanonicalMIMEHeaderKey(h.Key)
		if key == "" || key != strings.TrimSpace(key) || len(key) > 100 || len(h.Value) > 4096 || strings.ContainsAny(h.Value, "\r\n\x00") || seen[strings.ToLower(key)] {
			return o, errors.New("请求头名称、值或重复配置无效")
		}
		for _, c := range key {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
				return o, errors.New("请求头名称无效")
			}
		}
		lower := strings.ToLower(key)
		if forbiddenCustomHeader(lower) {
			// x-goog-api-key carries the Gemini credential, and the request-id
			// headers are our billing correlation keys; a custom header must not
			// be able to replace either.
			return o, errors.New("禁止覆盖鉴权、协议或逐跳请求头")
		}
		seen[lower] = true
		o.CustomHeaders[i].Key = key
	}
	if len(o.ParamOverride) > 8 {
		return o, errors.New("参数覆盖数量过多")
	}
	for key, v := range o.ParamOverride {
		raw, e := json.Marshal(v)
		if e != nil || len(raw) > 4096 {
			return o, errors.New("参数覆盖值无效")
		}
		var n float64
		if string(raw) == "null" || json.Unmarshal(raw, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return o, errors.New("参数覆盖仅支持数值采样参数")
		}
		switch key {
		case "temperature":
			if n < 0 || n > 2 {
				return o, errors.New("temperature 应为 0–2")
			}
		case "top_p":
			if n < 0 || n > 1 {
				return o, errors.New("top_p 应为 0–1")
			}
		case "frequency_penalty", "presence_penalty":
			if n < -2 || n > 2 {
				return o, errors.New("penalty 应为 -2–2")
			}
		case "top_k":
			if n < 1 || n > 1000 || math.Trunc(n) != n {
				return o, errors.New("top_k 应为 1–1000 整数")
			}
		default:
			return o, errors.New("只允许 temperature/top_p/top_k/frequency_penalty/presence_penalty；禁止改变模型、输出上限、工具、状态、流式及账务边界")
		}
	}
	if o.APIEndpoints == nil {
		o.APIEndpoints = []domain.APIEndpoint{}
	}
	if o.CustomHeaders == nil {
		o.CustomHeaders = []domain.CustomHeader{}
	}
	return o, nil
}

func InferenceBase(site domain.Site) (string, error) {
	if len(site.APIEndpoints) == 0 {
		return site.BaseURL, nil
	}
	enabled := []string{}
	for _, ep := range site.APIEndpoints {
		if ep.Enabled {
			enabled = append(enabled, ep.URL)
		}
	}
	if len(enabled) == 0 {
		return "", errors.New("站点所有 API 端点已禁用")
	}
	key := site.BaseURL
	v, _ := endpointRotation.LoadOrStore(key, &rotation{})
	r := v.(*rotation)
	r.mu.Lock()
	defer r.mu.Unlock()
	base := enabled[r.next%len(enabled)]
	r.next++
	return base, nil
}

type rotation struct {
	mu   sync.Mutex
	next int
}

// SiteClient never uses the process/system proxy configuration. Authenticated
// callers keep their protocol headers; only validated non-security headers vary.
func SiteClient(site domain.Site, original *http.Client) *http.Client {
	c := http.Client{}
	if original != nil {
		c = *original
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if original != nil {
		if t, ok := original.Transport.(*http.Transport); ok {
			transport = t.Clone()
			transport.Proxy = nil
		}
	}
	if site.ProxyURL != "" {
		u, _ := url.Parse(site.ProxyURL)
		transport.Proxy = http.ProxyURL(u)
	}
	c.Transport = &siteTransport{base: transport, options: site.SiteOptions}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

type siteTransport struct {
	base    *http.Transport
	options domain.SiteOptions
}

// siteHeadersDisabled marks a redirect hop whose origin differs from the site
// address. Site-specific custom headers must not follow it.
type siteHeadersDisabled struct{}

func (t *siteTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

// forbiddenCustomHeader reports headers a site override must never set: they
// carry authentication, protocol negotiation, hop-by-hop semantics or our own
// billing correlation. Validation rejects them at save time and the transport
// re-checks at send time, because options persisted before this rule existed
// still reach the wire.
func forbiddenCustomHeader(lower string) bool {
	switch lower {
	case "authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key",
		"x-request-id", "x-client-request-id", "host", "cookie", "set-cookie", "connection",
		"keep-alive", "proxy-authenticate", "te", "trailer", "transfer-encoding", "upgrade",
		"content-length", "content-type", "accept", "anthropic-version", "expect", "forwarded":
		return true
	}
	return strings.HasPrefix(lower, "x-forwarded-")
}

func (t *siteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	copy.Header = req.Header.Clone()
	if disabled, _ := req.Context().Value(siteHeadersDisabled{}).(bool); !disabled {
		for _, h := range t.options.CustomHeaders {
			if forbiddenCustomHeader(strings.ToLower(strings.TrimSpace(h.Key))) {
				continue
			}
			if t.options.CustomHeadersOverrideRequestHeaders || copy.Header.Get(h.Key) == "" {
				copy.Header.Set(h.Key, h.Value)
			}
		}
	}
	return t.base.RoundTrip(copy)
}

// ApplyParamOverride keeps the historical two-argument shape for standalone
// tooling. It guesses Gemini from payload fields, which a malicious body can
// forge (a Chat request carrying `generationConfig: null`); gateway traffic must
// use ApplyParamOverrideFor with the negotiated protocol instead.
func ApplyParamOverride(payload map[string]json.RawMessage, options domain.SiteOptions) map[string]json.RawMessage {
	protocol := "chat"
	if payload["contents"] != nil {
		protocol = "gemini"
	}
	return ApplyParamOverrideFor(protocol, payload, options)
}

// ApplyParamOverrideFor merges the site's sampling overrides into the outgoing
// body for one explicit protocol. Each protocol accepts a different subset:
// Messages rejects presence/frequency penalties, Responses only takes
// temperature/top_p, and Gemini nests camelCase names inside generationConfig.
func ApplyParamOverrideFor(protocol string, payload map[string]json.RawMessage, options domain.SiteOptions) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(payload)+len(options.ParamOverride))
	for k, v := range payload {
		out[k] = v
	}
	if len(options.ParamOverride) == 0 {
		return out
	}
	if protocol == "gemini" {
		config := map[string]any{}
		// ProtoJSON accepts both spellings of every field. Reading only
		// generationConfig meant a snake_case body kept its own sampling values
		// while the override went into a second object, so the provider could pick
		// either; the same body also carried two output limits. One object is read
		// and exactly that spelling is written back.
		configKey, snake := "generationConfig", false
		source := payload["generationConfig"]
		if source == nil || string(source) == "null" {
			if raw := payload["generation_config"]; raw != nil && string(raw) != "null" {
				configKey, snake, source = "generation_config", true, raw
			}
		}
		if source != nil && string(source) != "null" {
			// `null` unmarshals into a nil map, and writing that nil map panics.
			if err := json.Unmarshal(source, &config); err != nil || config == nil {
				config = map[string]any{}
			}
		}
		topP, topK := "topP", "topK"
		if snake {
			topP, topK = "top_p", "top_k"
		}
		applied := false
		for k, v := range options.ParamOverride {
			switch k {
			case "temperature":
				config["temperature"] = v
				// Gemini reads sampling values only from the generation config. A
				// top-level copy the client sent is not part of the schema and would
				// compete with the override, so the override wins and the stray copy
				// goes.
				delete(out, "temperature")
				applied = true
			case "top_p":
				config[topP] = v
				// Only the sibling spelling is dropped: deleting the key just
				// written removed the override again.
				if snake {
					delete(config, "topP")
				} else {
					delete(config, "top_p")
				}
				delete(out, "top_p")
				delete(out, "topP")
				applied = true
			case "top_k":
				config[topK] = v
				if snake {
					delete(config, "topK")
				} else {
					delete(config, "top_k")
				}
				delete(out, "top_k")
				delete(out, "topK")
				applied = true
			}
		}
		// Only one spelling may survive: two siblings send two values for one
		// field and let the provider pick either.
		delete(out, "generationConfig")
		delete(out, "generation_config")
		if !applied || len(config) == 0 {
			// Nothing to override (or nothing that Gemini accepts): never write an
			// empty generationConfig, which some upstreams reject outright. The
			// client's own object is passed through untouched.
			if source != nil {
				out[configKey] = source
			}
			return out
		}
		if encoded, err := json.Marshal(config); err == nil {
			out[configKey] = encoded
		}
		return out
	}
	allowed := map[string]bool{"temperature": true, "top_p": true}
	switch protocol {
	case "messages":
		allowed["top_k"] = true
	case "responses":
		// Responses accepts neither penalties nor top_k.
	default:
		// Chat has no top_k in its schema: injecting one made strict upstreams reject
		// an otherwise valid request.
		allowed["frequency_penalty"], allowed["presence_penalty"] = true, true
	}
	for k, v := range options.ParamOverride {
		if !allowed[k] {
			continue
		}
		out[k], _ = json.Marshal(v)
	}
	return out
}
func ManagementClient(site domain.Site) *http.Client {
	return SiteClient(site, &http.Client{Timeout: 15 * time.Second})
}
