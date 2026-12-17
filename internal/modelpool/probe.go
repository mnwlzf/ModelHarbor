package modelpool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
)

// 探测请求形态（FR-POOL-009 基础档）：随机算术挑战，最多输出 32 tokens。
const (
	probeMaxOutputTokens = 32
	// probeBodyLimit 是判定用的临时捕获上限；探测正文绝不落库（FR-POOL-013）。
	probeBodyLimit = 2 << 20
)

// 失败归因三分类（FR-POOL-011）。
const (
	failureNone      = "none"
	failureAccount   = "account"
	failureModel     = "model"
	failureTransport = "transport"
)

// 本地错误码与 HTTP 状态分离：http_status=0 表示没拿到响应（FR-POOL-011）。
const (
	errUpstreamUnauthorized    = "upstream_unauthorized"
	errUpstreamPaymentRequired = "upstream_payment_required"
	errUpstreamForbidden       = "upstream_forbidden"
	errUpstreamRateLimited     = "upstream_rate_limited"
	errUpstreamBadRequest      = "upstream_bad_request"
	errUpstreamModelNotFound   = "upstream_model_not_found"
	errUpstreamUnprocessable   = "upstream_unprocessable"
	errUpstreamEndpointMissing = "upstream_unsupported_endpoint"
	errUpstreamServerError     = "upstream_server_error"
	errUpstreamClientError     = "upstream_client_error"
	errUpstreamTimeout         = "upstream_timeout"
	errUpstreamNetwork         = "upstream_network_error"
	errProbeEmptyResponse      = "probe_empty_response"
	errProbeShapeUnsupported   = "probe_request_unsupported"
	// 转换探测专用错误码（plan-m3 §3.3）：请求侧无法把挑战请求转成上游协议 / 2xx 响应无法转回客户端协议。
	errProbeConversionRequest  = "probe_conversion_request_unsupported"
	errProbeConversionResponse = "probe_conversion_response_unsupported"

	// featureBasic 是证据矩阵的基础对话维度（FR-POOL-023）。
	featureBasic = "basic"
	// evidenceSourceProbe 表示证据来自主动探测（不是配置声明，FR-POOL-005）。
	evidenceSourceProbe = "probe"
)

// permanentUntil 是协议支持通过的"永久"有效期（FR-POOL-030）。
var permanentUntil = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// conversionUnsupportedRetryAfter 是转换链"明确不可用"后的复审间隔（plan-m3 §3.1/§3.3）：
// 写 (C,P,basic)=unsupported 24h，行 failed + next_at=+24h。
// 与原生"端点不存在 = 30 天"（FR-POOL-031）不同：转换探测里的 404/405 表示这条链不通，
// 不是"该上游协议端点不存在"。
const conversionUnsupportedRetryAfter = 24 * time.Hour

// probeTask 是本轮要探测的一条链路。
// clientProtocol 非空表示转换链探测：probe.Protocol 记上游协议 P，clientProtocol 记客户端协议 C
// （plan-m3 §3.2/§3.3）；原生探测时为空串。
type probeTask struct {
	token          domain.UpstreamToken
	site           domain.Site
	cfg            domain.ModelPoolConfig
	probe          domain.Probe
	tier           string
	clientProtocol string
}

// probeOutcome 是一次探测的判定结果。
type probeOutcome struct {
	status       string
	failureClass string
	errorCode    string
	httpStatus   int
	durationMS   int64

	// 账单关联（MH-SPEC-07 FR-BILL-016 / docs/plan-m2.md §3.4）：
	// externalID 是上游响应头 X-Client-Request-ID 的原始值（不带 client: 前缀），
	// usage 是上游响应里解析出的用量。两者只用于探测事件与探测费用写回，
	// 不参与探测成败判定（探测判定逻辑不变）。
	externalID string
	usage      *domain.Usage
}

type challenge struct {
	A, B   int
	Answer int
	Prompt string
}

// newChallenge 生成随机算术挑战：a,b ∈ [10,99]（FR-POOL-009）。
func newChallenge() challenge {
	a := 10 + rand.IntN(90)
	b := 10 + rand.IntN(90)
	return challenge{A: a, B: b, Answer: a + b, Prompt: fmt.Sprintf("Reply with only the number: %d+%d", a, b)}
}

// runProbe 执行一次探测并落库判定结果；正文只在内存里用于判定。
func (w *Worker) runProbe(ctx context.Context, task probeTask) error {
	// 清理动作不能被请求取消打断，否则租约要等 5 分钟自然过期。
	cleanup := context.WithoutCancel(ctx)
	defer func() {
		if err := w.store.ReleasePoolLease(cleanup, task.token.ID); err != nil {
			w.logger.Warn("model pool lease release failed", "tokenId", task.token.ID, "error", err.Error())
		}
	}()

	now := w.clock.Now()
	credential, err := w.vault.Decrypt(task.token.Credential)
	if err != nil || credential == "" {
		// 凭证不可用不是上游事实，不能伪造证据（FR-POOL-005）；只记决策。
		w.logger.Warn("model pool probe skipped: credential unavailable", "tokenId", task.token.ID)
		return w.recordDecision(ctx, task.token.ID, decisionSkipped, reasonCredential, task.tier, now)
	}

	// 先扣预算再联网，失败也计次（FR-POOL-010）。
	if err := w.store.AddOriginRead(ctx, siteOriginKey(task.site.ID), kindProbe, now, 1); err != nil {
		return err
	}
	// 主动探测不再有原生 discovery 档（pending 归首探队列，FR-POOL-038），
	// 转换探测也不占发现额度（plan-m3 §3.2）：这里不再写 kindDiscovery 计数。

	ch := newChallenge()
	if task.clientProtocol != "" {
		// 转换链探测：C 协议挑战请求 → 转成上游协议 P 发送 → 响应转回 C 再判定（plan-m3 §3.3）。
		return w.runConversionProbe(ctx, task, ch, credential, now)
	}
	req, err := buildProbeRequest(task.probe.Protocol, task.probe.Model, ch.Prompt, probeMaxOutputTokens)
	if err != nil {
		// 请求形状不支持：保持未确认（retry），不摘路由、不写协议不支持（FR-POOL-027）。
		return w.applyOutcome(ctx, task, probeOutcome{
			status:       domain.ProbeRetry,
			failureClass: failureTransport,
			errorCode:    errProbeShapeUnsupported,
		}, now)
	}

	// 单次访问超时 45 秒（FR-POOL-010）。
	forwardCtx, cancel := context.WithTimeout(ctx, w.opts.Timeout)
	defer cancel()
	started := time.Now()
	resp, err := w.adapter.Forward(forwardCtx, task.site, credential, req)
	durationMS := time.Since(started).Milliseconds()
	if err != nil {
		return w.applyOutcome(ctx, task, probeOutcome{
			status:       domain.ProbeRetry,
			failureClass: failureTransport,
			errorCode:    transportErrorCode(err),
			durationMS:   durationMS,
		}, now)
	}
	defer resp.Body.Close()

	// 上游关联 ID（MH-SPEC-07 FR-BILL-016）：探测也是真实计费调用，响应头里的
	// X-Client-Request-ID 是账本关联 ID，命中后实报金额会写回这条事件。
	// 多值/非法/缺失一律留空（不建探测对账任务，也不猜测关联关系）。
	externalID := probeClientRequestID(resp.Header)

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, probeBodyLimit))
	if readErr != nil {
		return w.applyOutcome(ctx, task, probeOutcome{
			status:       domain.ProbeRetry,
			failureClass: failureTransport,
			errorCode:    errUpstreamNetwork,
			httpStatus:   resp.StatusCode,
			durationMS:   durationMS,
			externalID:   externalID,
		}, now)
	}

	outcome := classify(task.probe.Protocol, resp.StatusCode, body)
	outcome.durationMS = durationMS
	outcome.externalID = externalID
	// 已解析用量（上游响应里报的 token）；没有 usage 保持 nil，不补 0（AGENTS.md §3）。
	outcome.usage = protocol.UsageFromResponse(protocol.Kind(task.probe.Protocol), body)
	return w.applyOutcome(ctx, task, outcome, now)
}

// runConversionProbe 执行一次转换链探测（docs/plan-m3.md §3.3；FR-POOL-024/025）：
//
//	buildProbeRequest(C, model, prompt) 得到 C 协议最小挑战体
//	→ protocol.ConvertRequest(C, P, body, model) 得到上游 P 协议体
//	→ 用 buildProbeRequest(P, ...) 的路径/头发送（Body 换成转换体）
//	→ 2xx 后 protocol.ConvertResponse(P, C, respBody, model) 成功且 probeBodyHasContent(C, converted) 为真才通过。
//
// 失败归因沿用三分类（FR-POOL-011）：401/403/429 → account；5xx/网络/超时 → transport；
// 400/404/405/422、2xx 但响应不可转换/为空 → model（写 unsupported 链证据 24h）。
// 探测通过**不**调用 OnPassed：不建路由/渠道（渠道的 protocols 仍只表示原生支持集合）。
func (w *Worker) runConversionProbe(ctx context.Context, task probeTask, ch challenge, credential string, now time.Time) error {
	client := task.clientProtocol
	upstream := task.probe.Protocol
	model := task.probe.Model

	// 1) C 协议挑战请求体（与原生探测同一最小形态，FR-POOL-009）。
	clientReq, err := buildProbeRequest(client, model, ch.Prompt, probeMaxOutputTokens)
	if err != nil {
		return w.applyConversionOutcome(ctx, task, probeOutcome{
			status: domain.ConversionProbeFailed, failureClass: failureModel, errorCode: errProbeShapeUnsupported,
		}, now)
	}
	// 2) 上游 P 协议的路径/头（buildProbeRequest 已按 P 设置 Content-Type/Accept/anthropic-version）。
	upstreamReq, err := buildProbeRequest(upstream, model, ch.Prompt, probeMaxOutputTokens)
	if err != nil {
		return w.applyConversionOutcome(ctx, task, probeOutcome{
			status: domain.ConversionProbeFailed, failureClass: failureModel, errorCode: errProbeShapeUnsupported,
		}, now)
	}
	// 3) 请求侧转换：C 协议体 → P 协议体（模型名写成被测模型）。
	convertedBody, convErr := protocol.ConvertRequest(protocol.Kind(client), protocol.Kind(upstream), clientReq.Body, model)
	if convErr != nil {
		// 连最小挑战请求都无法转换：这条链对基础对话不成立 → 明确失败，不重试（写 unsupported 24h）。
		return w.applyConversionOutcome(ctx, task, probeOutcome{
			status: domain.ConversionProbeFailed, failureClass: failureModel, errorCode: errProbeConversionRequest,
		}, now)
	}
	upstreamReq.Body = convertedBody

	// 单次访问超时 45 秒（FR-POOL-010）。
	forwardCtx, cancel := context.WithTimeout(ctx, w.opts.Timeout)
	defer cancel()
	started := time.Now()
	resp, err := w.adapter.Forward(forwardCtx, task.site, credential, upstreamReq)
	durationMS := time.Since(started).Milliseconds()
	if err != nil {
		return w.applyConversionOutcome(ctx, task, probeOutcome{
			status: domain.ConversionProbeRetry, failureClass: failureTransport,
			errorCode: transportErrorCode(err), durationMS: durationMS,
		}, now)
	}
	defer resp.Body.Close()

	// 上游关联 ID（FR-BILL-016）：转换探测同样是真实计费调用，关联 ID 写回事件。
	externalID := probeClientRequestID(resp.Header)
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, probeBodyLimit))
	if readErr != nil {
		return w.applyConversionOutcome(ctx, task, probeOutcome{
			status: domain.ConversionProbeRetry, failureClass: failureTransport,
			errorCode: errUpstreamNetwork, httpStatus: resp.StatusCode,
			durationMS: durationMS, externalID: externalID,
		}, now)
	}

	// 已解析用量（按上游协议 P 解析；没有 usage 保持 nil，不补 0，AGENTS.md §3）。
	usage := protocol.UsageFromResponse(protocol.Kind(upstream), body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		outcome := probeOutcome{httpStatus: resp.StatusCode, durationMS: durationMS, externalID: externalID, usage: usage}
		convertedResp, convErr := protocol.ConvertResponse(protocol.Kind(upstream), protocol.Kind(client), body, model)
		switch {
		case convErr != nil:
			// 2xx 但上游响应无法转回客户端协议 → 链对客户端协议不可用（model 类明确失败）。
			outcome.status, outcome.failureClass, outcome.errorCode = domain.ConversionProbeFailed, failureModel, errProbeConversionResponse
		case !probeBodyHasContent(client, convertedResp):
			// 2xx 且转换成功但客户端协议下没有可用内容 → 同样不能记为通过（model 类明确失败）。
			outcome.status, outcome.failureClass, outcome.errorCode = domain.ConversionProbeFailed, failureModel, errProbeEmptyResponse
		default:
			outcome.status, outcome.failureClass, outcome.errorCode = domain.ConversionProbePassed, failureNone, ""
		}
		return w.applyConversionOutcome(ctx, task, outcome, now)
	}

	// 非 2xx：状态码三分类沿用原生 classify（2xx 分支已单独处理，协议参数不影响结果）。
	outcome := classify(upstream, resp.StatusCode, body)
	outcome.durationMS = durationMS
	outcome.externalID = externalID
	outcome.usage = usage
	return w.applyConversionOutcome(ctx, task, outcome, now)
}

// applyConversionOutcome 落库一次转换探测结果（docs/plan-m3.md §3.1/§3.3）：
//
//   - 通过：行 passed；写 (C,P,basic)=supported 永久（source=conversion_probe）；不调用 OnPassed；
//   - model 类明确失败（400/404/405/422、2xx 但转换/内容失败）：行 failed、next_at=+24h、
//     fail_count+1；写 (C,P,basic)=unsupported，valid_until=now+24h；
//   - account 类（401/403/429）：行 retry、next_at=+15m、账号退避 15m，不写链证据；
//   - transport 类（5xx/网络/超时）：行 retry、退避阶梯 10→20→40→60m + 站点短退避，不写链证据。
//
// 探测正文与凭证永不落库（FR-POOL-013）；事件记 protocol=P、client_protocol=C（FR-POOL-034）。
func (w *Worker) applyConversionOutcome(ctx context.Context, task probeTask, outcome probeOutcome, now time.Time) error {
	client := task.clientProtocol
	upstream := task.probe.Protocol
	model := task.probe.Model

	row := domain.ConversionProbe{
		TokenID:          task.token.ID,
		Model:            model,
		ClientProtocol:   client,
		UpstreamProtocol: upstream,
		TestedAt:         &now,
		FailCount:        task.probe.FailCount,
		ErrorCode:        outcome.errorCode,
	}
	writeEvidence := false
	evidenceStatus := ""
	var evidenceValidUntil time.Time

	switch outcome.failureClass {
	case failureNone:
		row.Status = domain.ConversionProbePassed
		row.FailCount = 0
		row.ErrorCode = ""
		writeEvidence = true
		evidenceStatus = domain.SupportSupported
		evidenceValidUntil = permanentUntil
	case failureAccount:
		// 只退该账号 15 分钟；不写链证据（plan-m3 §3.3 / FR-POOL-011）。
		next := now.Add(accountBackoff)
		row.Status = domain.ConversionProbeRetry
		row.NextAt = &next
		row.FailCount = task.probe.FailCount + 1
		if err := w.store.SetAccountBackoff(ctx, task.token.AccountID, next, outcome.errorCode); err != nil {
			return err
		}
	case failureTransport:
		// 退避阶梯 10→20→40→60 分钟 + 站点级短退避；不写链证据（FR-POOL-017/027）。
		next := now.Add(transportBackoff(task.probe.FailCount))
		row.Status = domain.ConversionProbeRetry
		row.NextAt = &next
		row.FailCount = task.probe.FailCount + 1
		if err := w.store.SetGate(ctx, siteOriginKey(task.site.ID), now.Add(transportGateBackoff)); err != nil {
			return err
		}
	default: // failureModel：明确不可用，24h 后复审
		next := now.Add(conversionUnsupportedRetryAfter)
		row.Status = domain.ConversionProbeFailed
		row.NextAt = &next
		row.FailCount = task.probe.FailCount + 1
		writeEvidence = true
		evidenceStatus = domain.SupportUnsupported
		evidenceValidUntil = next
	}

	if err := w.store.UpsertConversionProbe(ctx, row); err != nil {
		return err
	}
	if writeEvidence {
		if err := w.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID:          task.token.ID,
			Model:            model,
			ClientProtocol:   client,
			UpstreamProtocol: upstream,
			Feature:          featureBasic,
			Status:           evidenceStatus,
			TestedAt:         now,
			ValidUntil:       evidenceValidUntil,
			ErrorCode:        outcome.errorCode,
			Source:           domain.EvidenceSourceConversionProbe,
			SiteID:           task.site.ID,
		}); err != nil {
			return err
		}
	}

	// 探测事件（FR-POOL-034）：protocol=P、client_protocol=C；正文与凭证永不落库（FR-POOL-013）。
	event := persistence.ProbeBillingEvent{
		TokenID:        task.token.ID,
		AccountID:      task.token.AccountID,
		Model:          model,
		Protocol:       upstream,
		ClientProtocol: client,
		Tier:           task.tier,
		Status:         row.Status,
		HTTPStatus:     outcome.httpStatus,
		ErrorCode:      outcome.errorCode,
		FailureClass:   outcome.failureClass,
		DurationMS:     outcome.durationMS,
		At:             now,
		ExternalID:     outcome.externalID,
	}
	if outcome.usage != nil {
		// 未知 token 保持 nil（列可空），不写 0 冒充"未消耗"。
		event.InputTokens = outcome.usage.PromptTokens
		event.OutputTokens = outcome.usage.CompletionTokens
	}
	if _, err := w.store.AddProbeBillingEvent(ctx, event); err != nil {
		return err
	}
	return w.recordDecision(ctx, task.token.ID, decisionProbed, row.Status, task.tier, now)
}

// probeClientRequestID 读取探测响应头里的 X-Client-Request-ID：
// 必须恰好一个值且通过平台层合法性校验；否则返回空串（不建对账任务）。
func probeClientRequestID(header http.Header) string {
	values := header.Values("X-Client-Request-ID")
	if len(values) != 1 || !platform.ValidCorrelationID(values[0]) {
		return ""
	}
	return values[0]
}

func transportErrorCode(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errUpstreamTimeout
	}
	return errUpstreamNetwork
}

// buildProbeRequest 按上游协议构造最小可验证请求（FR-POOL-009 基础档）。
// maxTokens 是挑战请求的输出上限：主动探测用 probeMaxOutputTokens，
// 首探队列用 probe_settings.firstMaxOutputTokens（FR-POOL-038）。
func buildProbeRequest(protocol, model, prompt string, maxTokens int) (platform.Request, error) {
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json")

	req := platform.Request{Method: http.MethodPost, Header: header}
	var payload any
	switch protocol {
	case domain.ProtocolChat:
		req.Path = "/v1/chat/completions"
		payload = map[string]any{
			"model":       model,
			"messages":    []map[string]any{{"role": "user", "content": prompt}},
			"max_tokens":  maxTokens,
			"temperature": 0,
		}
	case domain.ProtocolMessages:
		req.Path = "/v1/messages"
		// Anthropic 兼容入口要求版本头（MH-SPEC-06 FR-PROTO-001）。
		header.Set("anthropic-version", "2023-06-01")
		payload = map[string]any{
			"model":      model,
			"max_tokens": maxTokens,
			"messages": []map[string]any{{
				"role":    "user",
				"content": []map[string]any{{"type": "text", "text": prompt}},
			}},
		}
	case domain.ProtocolResponses:
		req.Path = "/v1/responses"
		payload = map[string]any{
			"model":             model,
			"input":             []map[string]any{{"role": "user", "content": []map[string]any{{"type": "input_text", "text": prompt}}}},
			"max_output_tokens": maxTokens,
			"store":             false,
		}
	case domain.ProtocolGemini:
		req.Path = "/v1beta/models/" + url.PathEscape(model) + ":generateContent"
		payload = map[string]any{
			"contents": []map[string]any{{
				"role":  "user",
				"parts": []map[string]any{{"text": prompt}},
			}},
			"generationConfig": map[string]any{
				"maxOutputTokens": maxTokens,
				"temperature":     0,
			},
		}
	default:
		return platform.Request{}, fmt.Errorf("unsupported probe protocol %q", protocol)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return platform.Request{}, err
	}
	req.Body = raw
	return req, nil
}

// classify 把上游表现映射为状态 + 归因分类（FR-POOL-011）。
func classify(protocol string, status int, body []byte) probeOutcome {
	out := probeOutcome{httpStatus: status}
	switch {
	case status >= 200 && status < 300:
		if probeBodyHasContent(protocol, body) {
			out.status = domain.ProbePassed
			out.failureClass = failureNone
			return out
		}
		// 2xx 但没有可用内容：不算通过，也不能算"明确失败"（不摘路由）。
		out.status = domain.ProbeRetry
		out.failureClass = failureTransport
		out.errorCode = errProbeEmptyResponse
	case status == http.StatusUnauthorized:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureAccount, errUpstreamUnauthorized
	case status == http.StatusPaymentRequired:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureAccount, errUpstreamPaymentRequired
	case status == http.StatusForbidden:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureAccount, errUpstreamForbidden
	case status == http.StatusTooManyRequests:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureAccount, errUpstreamRateLimited
	case status == http.StatusBadRequest:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureModel, errUpstreamBadRequest
	case status == http.StatusNotFound:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureModel, errUpstreamModelNotFound
	case status == http.StatusMethodNotAllowed:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureModel, errUpstreamEndpointMissing
	case status == http.StatusUnprocessableEntity:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureModel, errUpstreamUnprocessable
	case status >= 500:
		// 5xx 是上游暂时性故障：不摘证据、按传输类退避（FR-POOL-011/027）。
		out.status, out.failureClass, out.errorCode = domain.ProbeRetry, failureTransport, errUpstreamServerError
	default:
		out.status, out.failureClass, out.errorCode = domain.ProbeFailed, failureModel, errUpstreamClientError
	}
	return out
}

// probeBodyHasContent 判定响应体是否有可用内容（FR-POOL-009/011）。
// 解析失败时退化为"2xx 且有内容即通过"，避免把合法但形状不同的响应误判为失败。
func probeBodyHasContent(protocol string, body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false
	}
	var root map[string]any
	parsed := json.Unmarshal(trimmed, &root) == nil && root != nil
	if !parsed {
		// 不是 JSON（或不是对象）：2xx 且有内容即视为可通。
		return len(trimmed) > 2
	}
	switch protocol {
	case domain.ProtocolChat:
		if choices, ok := root["choices"].([]any); ok {
			for _, item := range choices {
				choice, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if msg, ok := choice["message"].(map[string]any); ok && anyText(msg["content"]) != "" {
					return true
				}
				if anyText(choice["text"]) != "" {
					return true
				}
			}
		}
	case domain.ProtocolMessages:
		if anyText(root["content"]) != "" || anyText(root["completion"]) != "" {
			return true
		}
	case domain.ProtocolResponses:
		if anyText(root["output_text"]) != "" || anyText(root["output"]) != "" {
			return true
		}
	case domain.ProtocolGemini:
		if anyText(root["candidates"]) != "" {
			return true
		}
	}
	return false
}

// anyText 从字符串/数组/对象里抽取文本；只认 "text" 键，不猜测语义。
func anyText(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		for _, item := range v {
			if s := anyText(item); s != "" {
				return s
			}
		}
	case map[string]any:
		// 逐层下钻常见的两条链路：{"text": ...} 与 {"content": ...}。
		for _, key := range []string{"text", "content", "parts"} {
			if s := anyText(v[key]); s != "" {
				return s
			}
		}
	}
	return ""
}

// applyOutcome 落库：健康证据、协议证据、路由/渠道、执行事件与调度决策。
func (w *Worker) applyOutcome(ctx context.Context, task probeTask, outcome probeOutcome, now time.Time) error {
	probe := task.probe
	probe.TestedAt = &now
	probe.HTTPStatus = outcome.httpStatus
	probe.FailureClass = outcome.failureClass
	probe.ErrorCode = outcome.errorCode

	validity := validityOf(task.cfg)
	unsupportedEndpoint := false

	switch outcome.failureClass {
	case failureNone:
		validUntil := now.Add(validity)
		dueAt := validUntil.Add(-validity / 3) // FR-POOL-017：有效期 2/3 处复审
		probe.Status = domain.ProbePassed
		probe.ValidUntil = &validUntil
		probe.DueAt = &dueAt
		probe.NextAt = &dueAt
		probe.FailCount = 0
		probe.ErrorCode = ""
	case failureAccount:
		// 只退该账号；不写站点门、不占同源共享额度（FR-POOL-011）。
		next := now.Add(accountBackoff)
		probe.Status = domain.ProbeFailed
		probe.ValidUntil, probe.DueAt = nil, nil
		probe.NextAt = &next
		probe.FailCount = task.probe.FailCount + 1
		if err := w.store.SetAccountBackoff(ctx, task.token.AccountID, next, outcome.errorCode); err != nil {
			return err
		}
	case failureModel:
		// 只退 (token, model, protocol)；同账号其他模型继续（FR-POOL-006）。
		probe.Status = domain.ProbeFailed
		probe.ValidUntil, probe.DueAt = nil, nil
		probe.FailCount = task.probe.FailCount + 1
		if isConvertibleProtocol(task.probe.Protocol) && (outcome.httpStatus == http.StatusNotFound || outcome.httpStatus == http.StatusMethodNotAllowed) {
			// 端点不存在 → 协议不支持，30 天后复审一次（FR-POOL-031）。
			next := now.Add(unsupportedRetryAfter)
			probe.NextAt = &next
			unsupportedEndpoint = true
		} else {
			next := now.Add(modelBackoff)
			probe.NextAt = &next
		}
	case failureTransport:
		// 结果不可用但不应摘除证据：退避阶梯 10→20→40→60 分钟（FR-POOL-017）。
		// 传输类失败是暂时性的，保留同来源仍在有效期内的成功证据（FR-POOL-027）。
		next := now.Add(transportBackoff(task.probe.FailCount))
		probe.Status = domain.ProbeRetry
		probe.NextAt = &next
		probe.FailCount = task.probe.FailCount + 1
		if err := w.store.SetGate(ctx, siteOriginKey(task.site.ID), now.Add(transportGateBackoff)); err != nil {
			return err
		}
	}

	if err := w.store.UpsertProbe(ctx, probe); err != nil {
		return err
	}

	switch {
	case probe.Status == domain.ProbePassed:
		if err := recordSupportedEvidence(ctx, w.store, task.token.ID, task.probe.Model,
			task.probe.Protocol, task.site.ID, now); err != nil {
			return err
		}
		if err := w.OnPassed(ctx, task.token, task.probe.Model, task.probe.Protocol); err != nil {
			return err
		}
	case unsupportedEndpoint:
		if err := recordUnsupportedEvidence(ctx, w.store, task.token.ID, task.probe.Model,
			task.probe.Protocol, task.site.ID, outcome, now); err != nil {
			return err
		}
	}

	// 单次执行记录（FR-POOL-034）：正文与凭证永不落库（FR-POOL-013）；
	// 账单关联字段（account_id / external_id / 模型 / 用量 token）随事件写入，
	// 拿到合法 client id 时由持久层建/续探测对账任务（MH-SPEC-07 FR-BILL-016）。
	event := persistence.ProbeBillingEvent{
		TokenID:      task.token.ID,
		AccountID:    task.token.AccountID,
		Model:        task.probe.Model,
		Protocol:     task.probe.Protocol,
		Tier:         task.tier,
		Status:       probe.Status,
		HTTPStatus:   outcome.httpStatus,
		ErrorCode:    outcome.errorCode,
		FailureClass: outcome.failureClass,
		DurationMS:   outcome.durationMS,
		At:           now,
		ExternalID:   outcome.externalID,
	}
	if outcome.usage != nil {
		// 未知 token 保持 nil（列可空），不写 0 冒充"未消耗"。
		event.InputTokens = outcome.usage.PromptTokens
		event.OutputTokens = outcome.usage.CompletionTokens
	}
	if _, err := w.store.AddProbeBillingEvent(ctx, event); err != nil {
		return err
	}
	return w.recordDecision(ctx, task.token.ID, decisionProbed, probe.Status, task.tier, now)
}

// recordSupportedEvidence 写"协议支持=通过"的永久证据（FR-POOL-030 / FR-POOL-024）。
// 身份包含客户端协议与上游协议：原生探测两者相同。主动探测与首探队列共用这一写入。
func recordSupportedEvidence(ctx context.Context, store *persistence.Store,
	tokenID int64, model, protocol string, siteID int64, now time.Time) error {
	return store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID:          tokenID,
		Model:            model,
		ClientProtocol:   protocol,
		UpstreamProtocol: protocol,
		Feature:          featureBasic,
		Status:           domain.SupportSupported,
		TestedAt:         now,
		ValidUntil:       permanentUntil,
		Source:           evidenceSourceProbe,
		SiteID:           siteID,
	})
}

// recordUnsupportedEvidence 写"端点不存在"的证据，30 天后复审（FR-POOL-031）。
func recordUnsupportedEvidence(ctx context.Context, store *persistence.Store,
	tokenID int64, model, protocol string, siteID int64, outcome probeOutcome, now time.Time) error {
	return store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID:          tokenID,
		Model:            model,
		ClientProtocol:   protocol,
		UpstreamProtocol: protocol,
		Feature:          featureBasic,
		Status:           domain.SupportUnsupported,
		TestedAt:         now,
		ValidUntil:       now.Add(unsupportedRetryAfter),
		ErrorCode:        outcome.errorCode,
		Source:           evidenceSourceProbe,
		SiteID:           siteID,
	})
}

// isConvertibleProtocol 返回"需要转换链才可能可用"的协议：
// 它们对应独立端点，端点不存在就能确定该协议不支持；chat 是基准端点，不在此列。
func isConvertibleProtocol(protocol string) bool {
	switch protocol {
	case domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini:
		return true
	}
	return false
}
