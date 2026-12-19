package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/billing"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
)

// requestMeta 是一次请求解析后的协议事实。
type requestMeta struct {
	kind   protocol.Kind
	model  string
	stream bool
	body   []byte
}

// attemptResult 是一次尝试的结论。
//
// final=false 表示"明确未执行、可换候选"（401/403/429/404/405/并发/凭证），
// 循环继续；final=true 表示这是本次请求的最终结论。
type attemptResult struct {
	final         bool
	status        string // 请求状态（MH-SPEC-05 §6）
	settled       *int64 // nil = 结果未知，保留预留（FR-RT-028）
	usage         *domain.Usage
	costSource    string
	errorCode     string
	httpStatus    int
	wroteResponse bool
}

const (
	// defaultLineLimit 是 SSE 单行上限默认值（FR-RT-029）。
	defaultLineLimit = int64(256 << 20)
	// defaultEventLines 是 SSE 单事件行数上限默认值（FR-RT-029）。
	defaultEventLines = 4096
)

var errSSELineTooLarge = errors.New("upstream sse line too large")

// 转换路径流式中继的内部哨兵：用于把"上游错误事件"、"客户端写失败"与
// "转换器拒绝（*protocol.ConversionError）"区分开（plan-m3 §5.5）。
var (
	errConvertedStreamUpstreamError = errors.New("upstream stream error event")
	errConvertedStreamClientWrite   = errors.New("client sse write failed")
)

// 转换诊断码（plan-m3 §2.3 / FR-PROTO-014）：只进尝试记录与日志，不进客户端错误信封。
const (
	diagRequestConversionPrefix               = "request_conversion_"
	diagRequestConversionFailed               = "request_conversion_failed"
	diagUpstreamResponseConversionFailed      = "upstream_response_conversion_failed"
	diagUpstreamResponseConversionReasoning   = "upstream_response_conversion_unsupported_reasoning"
	diagUpstreamResponseConversionToolArgs    = "upstream_response_conversion_invalid_tool_arguments"
	diagUpstreamResponseConversionCacheUsage  = "upstream_response_conversion_cache_usage_unrepresentable"
	diagUpstreamResponseConversionTerminal    = "upstream_response_conversion_terminal_state_unsupported"
	diagUpstreamResponseConversionSemantics   = "upstream_response_conversion_unsupported_semantics"
	diagUpstreamResponseConversionInvalidResp = "upstream_response_conversion_invalid_response"
)

// conversionErrorCodeMedia 是 ConversionError.Code 中"媒体/图片不可转换"的稳定细码（plan-m3 §2.2/§2.3）。
const conversionErrorCodeMedia = "media_unsupported"

// conversionEvidencePermanentUntil 是真实流量证明的转换链证据有效期：永久（plan-m3 §5.6）。
// 与 modelpool 的 permanentUntil 一致（FR-POOL-030）。
var conversionEvidencePermanentUntil = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// upstreamProtocolOf 返回候选实际使用的上游协议（plan-m3 §5.3）：空则回退客户端协议
// （原生路径）。上游协议来自规划器，是对应渠道 settings.protocols 中的一项。
func upstreamProtocolOf(cand domain.Candidate, client protocol.Kind) protocol.Kind {
	if kind := protocol.Kind(strings.TrimSpace(cand.UpstreamProtocol)); kind != "" {
		return kind
	}
	return client
}

// isConvertedPath 判断该候选是否走跨协议转换（FR-PROTO-013）：上游协议与客户端协议
// 不同，或规划器显式标记 converted。原生路径必须保持字节不变（DEC-001 D2）。
func isConvertedPath(cand domain.Candidate, client, upstream protocol.Kind) bool {
	return cand.Converted || upstream != client
}

// requestConversionDiagnosticCode 把请求侧转换错误映射为尝试诊断码（plan-m3 §2.3）：
// request_conversion_<ConversionError.Code>；非 ConversionError 兜底 request_conversion_failed。
func requestConversionDiagnosticCode(err error) string {
	if ce, ok := protocol.AsConversionError(err); ok && ce.Code != "" {
		return diagRequestConversionPrefix + ce.Code
	}
	return diagRequestConversionFailed
}

// requestConversionErrorCode 把请求侧转换错误映射为候选/尝试错误码（plan-m3 §2.3）：
// 媒体不可转换 → media_conversion_unsupported；其余 → protocol_conversion_unsupported。
func requestConversionErrorCode(err error) string {
	if ce, ok := protocol.AsConversionError(err); ok && (ce.Media || ce.Code == conversionErrorCodeMedia) {
		return domain.ReasonMediaConversionUnsupported
	}
	return domain.ReasonProtocolUnsupported
}

// responseConversionDiagnosticCode 把响应侧（非流/流式）转换错误映射为诊断码
// （plan-m3 §2.3 / FR-PROTO-014 表）。响应侧 Media 恒不适用，统一走 protocol 错误码。
func responseConversionDiagnosticCode(err error) string {
	ce, ok := protocol.AsConversionError(err)
	if !ok {
		return diagUpstreamResponseConversionFailed
	}
	switch ce.Code {
	case "reasoning_unsupported":
		return diagUpstreamResponseConversionReasoning
	case "tool_arguments_invalid":
		return diagUpstreamResponseConversionToolArgs
	case "cache_usage_unrepresentable":
		return diagUpstreamResponseConversionCacheUsage
	case "terminal_state_unsupported":
		return diagUpstreamResponseConversionTerminal
	case "unsupported_semantics":
		return diagUpstreamResponseConversionSemantics
	case "invalid_request", "invalid_response":
		return diagUpstreamResponseConversionInvalidResp
	default:
		// media_unsupported 与未知细码：响应侧媒体不适用，统一归 failed（plan-m3 §2.3）。
		return diagUpstreamResponseConversionFailed
	}
}

// attemptExchange 是一次"真正发往上游"的尝试在响应阶段捕获的账单关联事实
// （MH-SPEC-07 FR-BILL-001/002/006）。它通过 context 传给 recordAttempt，
// 避免改动既有调用签名（gateway.go 的并发/容量分支也调用 recordAttempt，
// 那些分支未发往上游，不应带 exchange）。
type attemptExchange struct {
	startedAt               time.Time
	upstreamStatus          int
	upstreamRequestID       string
	upstreamClientRequestID string
}

type attemptExchangeKey struct{}

// withAttemptExchange 把捕获到的上游关联事实挂到上下文；recordAttempt 读取后写入
// AttemptData（upstreamSent / startedAt / finishedAt / upstreamRequestId /
// upstreamClientRequestId）。持久层按 upstreamSent=true 播种账单（FR-BILL-001）。
func withAttemptExchange(ctx context.Context, ex *attemptExchange) context.Context {
	return context.WithValue(ctx, attemptExchangeKey{}, ex)
}

func attemptExchangeFrom(ctx context.Context) *attemptExchange {
	ex, _ := ctx.Value(attemptExchangeKey{}).(*attemptExchange)
	return ex
}

// correlationHeader 读取上游响应头里的关联 ID（FR-BILL-002/006）：
// 必须恰好一个值且通过平台层合法性校验（可见 ASCII、无空白/逗号、≤200 字符）；
// 多值/非法一律视为缺失（记 unmatchable 的 upstream_client_request_id_missing），
// 不拼接一个永远对不上的关联 ID。
func correlationHeader(header http.Header, name string) string {
	values := header.Values(name)
	if len(values) != 1 {
		return ""
	}
	if !platform.ValidCorrelationID(values[0]) {
		return ""
	}
	return values[0]
}

// runAttempt 执行一次尝试：构造上游请求 → 转发 → 判定响应/中继。
//
// 失败切换边界（FR-RT-021）：只有"明确未执行"（401/403/429、404/405、请求侧转换
// 失败）返回 final=false；5xx、超时、网络错误、断流、响应转换失败一律 final=true 且不重放。
func (g *Gateway) runAttempt(parent context.Context, w http.ResponseWriter, r *http.Request,
	reqID int64, seq int, meta requestMeta, cand domain.Candidate, timeout time.Duration) *attemptResult {

	switched := seq > 1
	scopes := ScopesFor(cand.TokenID, cand.AccountID, cand.ChannelID)
	upstreamKind := upstreamProtocolOf(cand, meta.kind)

	// 上游站点与凭证（凭证只在此解密，不落日志/不返回客户端，NFR-SEC-010）。
	site, err := g.store.GetSite(parent, cand.SiteID)
	if err != nil {
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			ErrorCode:  domain.ReasonRoutingUnavailable,
			ErrorClass: classStorage,
		})
		return &attemptResult{final: true, status: domain.RequestFailed, settled: microPtr(0),
			errorCode: domain.ReasonRoutingUnavailable, httpStatus: http.StatusServiceUnavailable}
	}
	token, err := g.store.GetToken(parent, cand.TokenID)
	if err != nil {
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			ErrorCode:  domain.CodeTokenNotFound,
			ErrorClass: classCredential,
		})
		return &attemptResult{final: false} // 未发出请求，可以换候选
	}
	credential, err := g.vault.Decrypt(token.Credential)
	if err != nil || strings.TrimSpace(credential) == "" {
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			ErrorCode:  domain.CodeInvalidCredential,
			ErrorClass: classCredential,
		})
		return &attemptResult{final: false}
	}

	// 请求构造（plan-m3 §5.3）：原生只有模型名改写、字节不变；转换走成对桥。
	// 请求侧转换失败（规划器已校验但兜底）：未发往上游，记 failed 尝试后换候选（安全）。
	upstreamReq, buildErr := buildUpstreamRequest(meta, cand, r.Header)
	if buildErr != nil {
		code := requestConversionErrorCode(buildErr)
		diag := requestConversionDiagnosticCode(buildErr)
		g.log.Warn("gateway.request_conversion_failed",
			"requestDbId", reqID, "sequence", seq, "upstreamProtocol", string(upstreamKind),
			"errorCode", code, "diagnosticCode", diag)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			ErrorCode: code, ErrorClass: classProtocol, DiagnosticCode: diag,
		})
		return &attemptResult{final: false} // 未发出请求，可以换候选（FR-RT-021）
	}
	attemptStart := g.clock.Now()

	// 整条请求受路由 timeoutSeconds 约束（FR-RT-030）。
	attemptCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	resp, err := g.adapter.Forward(attemptCtx, site, credential, upstreamReq)
	if err != nil {
		// 已发起上游调用（结果未知/未拿到响应）：入账单队后按
		// upstream_response_missing 归为 unmatchable（FR-BILL-001）；不重放。
		parent = withAttemptExchange(parent, &attemptExchange{startedAt: attemptStart})
		return g.handleForwardError(parent, attemptCtx, reqID, seq, meta, cand, switched, attemptStart, err)
	}

	// 真正发往上游并拿到响应：捕获关联 ID 与起止时间，供账单精确 ID 对账
	// （MH-SPEC-07 FR-BILL-001/002/006）。优先级：X-Client-Request-ID 是账本关联 ID，
	// X-Request-ID 是上游诊断 ID；两者都只接受合法单值。
	parent = withAttemptExchange(parent, &attemptExchange{
		startedAt:               attemptStart,
		upstreamStatus:          resp.StatusCode,
		upstreamRequestID:       correlationHeader(resp.Header, "X-Request-ID"),
		upstreamClientRequestID: correlationHeader(resp.Header, "X-Client-Request-ID"),
	})

	status := resp.StatusCode
	if status >= 200 && status < 300 {
		if meta.stream {
			return g.relayStream(parent, attemptCtx, w, reqID, seq, meta, cand, switched, attemptStart, resp)
		}
		return g.relayBody(parent, attemptCtx, w, reqID, seq, meta, cand, switched, attemptStart, resp)
	}

	// 非 2xx：先关响应体（不读取上游错误原文，NFR-SEC-010）。
	_ = resp.Body.Close()
	duration := g.clock.Now().Sub(attemptStart).Milliseconds()
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// FR-RT-021/FR-RT-023：只冷上游 Key，换候选。
		cooldown, _ := g.cooldowns.ApplyResponse(parent, status, "", scopes)
		code := CooldownReasonAuth
		if cooldown.Reason != "" {
			code = cooldown.Reason
		}
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			HTTPStatus: status, ErrorCode: code, ErrorClass: classAuth, DurationMS: duration,
		})
		return &attemptResult{final: false}

	case status == http.StatusTooManyRequests:
		// FR-RT-023 / R5：冷整个账号，遵守 Retry-After（上限 1h），换候选。
		cooldown, _ := g.cooldowns.ApplyResponse(parent, status, resp.Header.Get("Retry-After"), scopes)
		code := CooldownReasonRateLimit
		if cooldown.Reason != "" {
			code = cooldown.Reason
		}
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			HTTPStatus: status, ErrorCode: code, ErrorClass: classRateLimit, DurationMS: duration,
		})
		return &attemptResult{final: false}

	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		// FR-RT-026 / FR-POOL-032：404/405 = 该协议不存在 → 按**上游协议**记 unsupported 证据，
		// 不冷却，换候选（plan-m3 §5.6）。
		g.recordUnsupportedEvidence(parent, meta, cand, upstreamKind, status)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			HTTPStatus: status, ErrorCode: domain.ReasonProtocolUnsupported, ErrorClass: classProtocol, DurationMS: duration,
		})
		return &attemptResult{final: false}

	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		// FR-PROTO-028：上游明确拒绝，不重试；保留语义状态，不冷却（FR-PROTO-037）。
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			HTTPStatus: status, ErrorCode: codeUpstreamRequestRejected, ErrorClass: classUpstreamRejected, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestFailed, settled: microPtr(0),
			errorCode: codeUpstreamRequestRejected, httpStatus: status}

	case status >= 500 && status <= 599:
		// R4：5xx 不重放；通道冷却 15 秒；结果未知（FR-RT-021/FR-RT-028）。
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonUnavailable)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: status, ErrorCode: domain.ReasonUpstreamExecutionStopped, ErrorClass: classUpstreamError, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonUpstreamExecutionStopped, httpStatus: http.StatusBadGateway}

	case status >= 400 && status < 500:
		// 其余 4xx（402/409/413…）：上游明确拒绝，保留状态，不重试。
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			HTTPStatus: status, ErrorCode: codeUpstreamRequestRejected, ErrorClass: classUpstreamRejected, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestFailed, settled: microPtr(0),
			errorCode: codeUpstreamRequestRejected, httpStatus: status}

	default:
		// 1xx/3xx（适配器不跟随重定向）：无效响应，按未知处理。
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonInvalidReply)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: status, ErrorCode: domain.ReasonUpstreamExecutionStopped, ErrorClass: classInvalidResponse, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonUpstreamExecutionStopped, httpStatus: http.StatusBadGateway}
	}
}

// handleForwardError 分类 Forward 失败：客户端断开 / 路由超时 / 网络错误。
// 三者都不重放（FR-RT-021），网络与超时给通道 15 秒冷却（FR-RT-023）。
func (g *Gateway) handleForwardError(parent, attemptCtx context.Context, reqID int64, seq int,
	meta requestMeta, cand domain.Candidate, switched bool, attemptStart time.Time, err error) *attemptResult {

	duration := g.clock.Now().Sub(attemptStart).Milliseconds()
	scopes := ScopesFor(cand.TokenID, cand.AccountID, cand.ChannelID)

	if parent.Err() != nil {
		// 客户端断开：不重放、不冷却；预留保留（FR-RT-028）。
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptCancelled, domain.AttemptData{
			ErrorCode: domain.ReasonRequestCancelled, ErrorClass: classCancelled, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestCancelled, settled: nil,
			errorCode: domain.ReasonRequestCancelled, httpStatus: statusClientClosed}
	}

	if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonUnavailable)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			ErrorCode: domain.ReasonRequestDeadlineExceeded, ErrorClass: classTimeout, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonRequestDeadlineExceeded, httpStatus: http.StatusGatewayTimeout}
	}

	// 网络错误（连接失败/重置/无效响应）：不重放，通道冷却 15 秒。
	g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonUnavailable)
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
		ErrorCode: domain.ReasonUpstreamExecutionStopped, ErrorClass: classNetwork, DurationMS: duration,
	})
	return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
		errorCode: domain.ReasonUpstreamExecutionStopped, httpStatus: http.StatusBadGateway}
}

// relayBody 中继非流式响应（≤64 MiB，FR-RT-029）：读全文 → 抽取 usage → 结算 →
// 回写公开模型名 → 透传状态/Content-Type（FR-PROTO-008）。
func (g *Gateway) relayBody(parent, attemptCtx context.Context, w http.ResponseWriter, reqID int64, seq int,
	meta requestMeta, cand domain.Candidate, switched bool, attemptStart time.Time, resp *http.Response) *attemptResult {

	defer resp.Body.Close()
	scopes := ScopesFor(cand.TokenID, cand.AccountID, cand.ChannelID)
	limit := int64(config.MaxResponseBytes)
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	duration := g.clock.Now().Sub(attemptStart).Milliseconds()
	if err != nil {
		if parent.Err() != nil {
			g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptCancelled, domain.AttemptData{
				HTTPStatus: resp.StatusCode, ErrorCode: domain.ReasonRequestCancelled, ErrorClass: classCancelled, DurationMS: duration,
			})
			return &attemptResult{final: true, status: domain.RequestCancelled, settled: nil,
				errorCode: domain.ReasonRequestCancelled, httpStatus: statusClientClosed}
		}
		if attemptCtx != nil && errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
			// 路由全程超时（FR-RT-030）：结果未知、不重放。
			g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonUnavailable)
			g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
				HTTPStatus: resp.StatusCode, ErrorCode: domain.ReasonRequestDeadlineExceeded, ErrorClass: classTimeout, DurationMS: duration,
			})
			return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
				errorCode: domain.ReasonRequestDeadlineExceeded, httpStatus: http.StatusGatewayTimeout}
		}
		// 已收到 2xx 但响应体读取失败：结果未知，不重放，通道短冷却。
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonInvalidReply)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: resp.StatusCode, ErrorCode: domain.ReasonUpstreamExecutionStopped, ErrorClass: classInvalidResponse, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonUpstreamExecutionStopped, httpStatus: http.StatusBadGateway}
	}
	if int64(len(body)) > limit || len(body) == 0 {
		// 非流响应超限或空体：无法交付，结果未知（保守不算 0，FR-RT-028）。
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonInvalidReply)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: resp.StatusCode, Bytes: int64(len(body)),
			ErrorCode: domain.ReasonUpstreamExecutionStopped, ErrorClass: classInvalidResponse, DurationMS: duration,
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonUpstreamExecutionStopped, httpStatus: http.StatusBadGateway}
	}

	upstreamKind := upstreamProtocolOf(cand, meta.kind)
	converted := isConvertedPath(cand, meta.kind, upstreamKind)
	// M3（plan-m3 §5.4 / FR-RT-035/036）：usage 按**上游协议**提取，结算口径不变。
	usage := protocol.UsageFromResponse(upstreamKind, body)
	settled, costSource := g.settle(cand, usage)
	var out []byte
	if converted {
		// 转换响应（FR-PROTO-013/014）：转换失败不重放，记诊断码后由 serve 写 502 信封。
		convertedBody, convErr := protocol.ConvertResponse(upstreamKind, meta.kind, body, meta.model)
		if convErr != nil {
			return g.responseConversionFailure(parent, reqID, seq, meta, cand, switched,
				attemptStart, resp.StatusCode, body, usage, convErr)
		}
		out = convertedBody
	} else {
		// 原生路径：字节不变，只回写公开模型名（DEC-001 D2 / FR-PROTO-008）。
		out = protocol.RewriteModel(meta.kind, body, meta.model)
	}

	w.Header().Set("Content-Type", contentType(resp, "application/json; charset=utf-8"))
	w.WriteHeader(resp.StatusCode)
	_, writeErr := w.Write(out)

	attemptData := domain.AttemptData{
		HTTPStatus: resp.StatusCode,
		DurationMS: duration,
		Bytes:      int64(len(out)),
		Usage:      usage,
		CostMicro:  settled,
	}
	if writeErr != nil {
		// 上游已产生完整响应（费用照记、流量证据成立），但客户端已断开：状态记为已取消。
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptCancelled, attemptData)
		g.touchTraffic(parent, cand, meta, upstreamKind)
		g.recordConversionSuccessEvidence(parent, meta, cand, upstreamKind)
		return &attemptResult{final: true, wroteResponse: true, status: domain.RequestCancelled,
			settled: settled, usage: usage, costSource: costSource, errorCode: domain.ReasonRequestCancelled, httpStatus: statusClientClosed}
	}
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptSucceeded, attemptData)
	g.touchTraffic(parent, cand, meta, upstreamKind)
	// 转换成功的真实流量证据（plan-m3 §5.6 / FR-POOL-024/026）；写失败只记日志。
	g.recordConversionSuccessEvidence(parent, meta, cand, upstreamKind)
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestSucceeded,
		settled: settled, usage: usage, costSource: costSource, httpStatus: resp.StatusCode}
}

// responseConversionFailure 处理非流式响应转换失败（plan-m3 §5.4 / FR-PROTO-014）：
// 上游已执行 → 不重放；请求与尝试记 outcome_unknown；usage 已知照常结算
// （FR-RT-035），未知保留预留（FR-RT-028）；客户端收 502 + protocol_conversion_unsupported。
func (g *Gateway) responseConversionFailure(parent context.Context, reqID int64, seq int,
	meta requestMeta, cand domain.Candidate, switched bool, attemptStart time.Time, upstreamStatus int,
	upstreamBody []byte, usage *domain.Usage, convErr error) *attemptResult {

	diag := responseConversionDiagnosticCode(convErr)
	settled, costSource := g.settle(cand, usage)
	duration := g.clock.Now().Sub(attemptStart).Milliseconds()
	g.log.Warn("gateway.response_conversion_failed",
		"requestDbId", reqID, "sequence", seq,
		"errorCode", domain.ReasonProtocolUnsupported, "diagnosticCode", diag)
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
		HTTPStatus: upstreamStatus, DurationMS: duration, Bytes: int64(len(upstreamBody)),
		Usage: usage, CostMicro: settled,
		ErrorCode: domain.ReasonProtocolUnsupported, ErrorClass: classInvalidResponse,
		DiagnosticCode: diag,
	})
	// wroteResponse=false：由 serve 写客户端协议的统一错误信封（FR-PROTO-025）；
	// 诊断码只进尝试记录与日志，不进信封（FR-PROTO-014）。
	return &attemptResult{final: true, status: domain.RequestUnknown, settled: settled,
		usage: usage, costSource: costSource,
		errorCode: domain.ReasonProtocolUnsupported, httpStatus: http.StatusBadGateway}
}

// relayStream 中继 SSE（FR-PROTO-020 / FR-RT-029）：
//   - 上游不是 text/event-stream → 502 upstream_not_sse，M0 不换候选，按 5xx 处理；
//   - 提交后不切换、不重放；每行 flush；
//   - 逐事件累积 usage；[DONE] 或流正常结束 → 结算；
//   - 断流/读错误 → 写唯一的协议终止错误事件，请求 outcome_unknown、预留保留。
func (g *Gateway) relayStream(parent, attemptCtx context.Context, w http.ResponseWriter, reqID int64, seq int,
	meta requestMeta, cand domain.Candidate, switched bool, attemptStart time.Time, resp *http.Response) *attemptResult {

	// M3（plan-m3 §5.5 / FR-PROTO-013）：转换路径走事件驱动的转换中继；原生路径保持
	// 既有逐行字节级中继不变（DEC-001 D2）。
	upstreamKind := upstreamProtocolOf(cand, meta.kind)
	if isConvertedPath(cand, meta.kind, upstreamKind) {
		return g.relayConvertedStream(parent, attemptCtx, w, reqID, seq, meta, cand, switched, attemptStart, resp, upstreamKind)
	}

	defer resp.Body.Close()
	scopes := ScopesFor(cand.TokenID, cand.AccountID, cand.ChannelID)

	if !isEventStream(resp.Header.Get("Content-Type")) {
		// 上游未按 SSE 返回：M0 不换候选（已收到 2xx），按 5xx 处理（结果未知）。
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonInvalidReply)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: resp.StatusCode, ErrorCode: domain.ReasonUpstreamNotSSE, ErrorClass: classInvalidResponse,
			DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(),
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonUpstreamNotSSE, httpStatus: http.StatusBadGateway}
	}

	// 提交响应：之后不得切换/重放（FR-RT-021）。
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	lineLimit := g.cfg.SSEMaxLineBytes
	if lineLimit <= 0 {
		lineLimit = defaultLineLimit
	}
	totalLimit := int64(config.MaxSSEBytes)

	reader := bufio.NewReaderSize(resp.Body, 64<<10)
	var (
		eventBuf    bytes.Buffer
		usage       *domain.Usage
		totalBytes  int64
		firstByteAt time.Time
		sawDone     bool
		sawError    bool
		sawTerminal bool
	)

	flushEvent := func() {
		if eventBuf.Len() == 0 {
			return
		}
		raw := append([]byte(nil), eventBuf.Bytes()...)
		eventBuf.Reset()
		if u := protocol.UsageFromSSE(meta.kind, raw); u != nil {
			usage = mergeUsage(usage, u)
		}
		if isStreamErrorEvent(meta.kind, raw) {
			sawError = true
		}
	}

	for {
		line, err := readSSELine(reader, lineLimit)
		if len(line) > 0 {
			totalBytes += int64(len(line))
			if totalBytes > totalLimit {
				// FR-RT-029：SSE 总读取上限。
				return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
					attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamIncomplete)
			}
			if firstByteAt.IsZero() {
				firstByteAt = g.clock.Now()
			}
			out := rewriteSSEDataLine(meta.kind, line, meta.model)
			if _, werr := w.Write(out); werr != nil {
				return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
			}
			if flusher != nil {
				flusher.Flush()
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				flushEvent()
			} else {
				eventBuf.Write(line)
				if isDoneLine(trimmed) {
					sawDone = true
				}
				if streamTerminalLine(meta.kind, trimmed) {
					sawTerminal = true
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				flushEvent()
				break // 正常结束（FR-PROTO-020：读到 [DONE] 或结束即正常结算）
			}
			if errors.Is(err, errSSELineTooLarge) {
				return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
					attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamLineTooBig)
			}
			if parent.Err() != nil {
				return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
			}
			return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
				attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamIncomplete)
		}
	}

	duration := g.clock.Now().Sub(attemptStart).Milliseconds()
	ttft := int64(0)
	if !firstByteAt.IsZero() {
		ttft = firstByteAt.Sub(attemptStart).Milliseconds()
	}
	if sawError {
		// 上游在流内报告了错误（客户端已经看到错误事件）：请求失败；有 usage 才结算。
		settled, costSource := g.settle(cand, usage)
		if settled == nil {
			settled = microPtr(0) // 上游明确报错，未执行完成
		}
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
			HTTPStatus: resp.StatusCode, DurationMS: duration, TTFTMS: ttft, Bytes: totalBytes,
			Usage: usage, CostMicro: settled, ErrorCode: codeUpstreamRequestRejected, ErrorClass: classUpstreamError,
		})
		return &attemptResult{final: true, wroteResponse: true, status: domain.RequestFailed,
			settled: settled, usage: usage, costSource: costSource,
			errorCode: codeUpstreamRequestRejected, httpStatus: http.StatusOK}
	}
	// 协议终止标记缺失 = 断流（FR-PROTO-027）：已提交后不重放，写终止错误事件、结果未知。
	if meta.kind != protocol.KindGemini && !sawDone && !sawTerminal {
		return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
			attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamIncomplete)
	}

	settled, costSource := g.settle(cand, usage)
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptSucceeded, domain.AttemptData{
		HTTPStatus: resp.StatusCode, DurationMS: duration, TTFTMS: ttft, Bytes: totalBytes,
		Usage: usage, CostMicro: settled,
	})
	g.touchTraffic(parent, cand, meta, upstreamKind)
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestSucceeded,
		settled: settled, usage: usage, costSource: costSource, httpStatus: http.StatusOK}
}

// relayConvertedStream 在跨协议转换路径上逐事件中继 SSE（plan-m3 §5.5 / FR-PROTO-020）：
//   - 按空行切分上游事件；`[DONE]` 由网关识别、不喂转换器，其余事件交 StreamConverter.Push；
//   - 上游错误事件不喂转换器，改写为客户端协议的 StreamErrorEvent（upstream_request_rejected）；
//   - 转换器拒绝（*protocol.ConversionError，如签名思考/非法工具参数）发生在已提交之后：
//     不重放，写客户端 protocol_conversion_unsupported 错误事件，状态 outcome_unknown，
//     按已累积 usage 结算（缺失则保留预留）；
//   - usage 按上游协议从原始事件累积（FR-RT-036），后到覆盖先到；chat 上游流式
//     由 buildUpstreamRequest 注入 stream_options.include_usage=true 促使其上报；
//   - 上游终止标记按上游协议判定（chat [DONE]、messages message_stop、
//     responses response.completed/incomplete、gemini 以 EOF 为准）；缺失即断流；
//   - 正常结束后调用 conv.End() 补客户端终止帧（chat `[DONE]` 恰好一次，FR-PROTO-020）。
func (g *Gateway) relayConvertedStream(parent, attemptCtx context.Context, w http.ResponseWriter, reqID int64, seq int,
	meta requestMeta, cand domain.Candidate, switched bool, attemptStart time.Time, resp *http.Response,
	upstreamKind protocol.Kind) *attemptResult {

	defer resp.Body.Close()
	scopes := ScopesFor(cand.TokenID, cand.AccountID, cand.ChannelID)

	if !isEventStream(resp.Header.Get("Content-Type")) {
		// 已收到 2xx 但不是 SSE：与原生路径同语义，不换候选，按无效响应处理（FR-PROTO-020）。
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonInvalidReply)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: resp.StatusCode, ErrorCode: domain.ReasonUpstreamNotSSE, ErrorClass: classInvalidResponse,
			DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(),
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonUpstreamNotSSE, httpStatus: http.StatusBadGateway}
	}

	conv, err := protocol.NewStreamConverter(upstreamKind, meta.kind, meta.model)
	if err != nil {
		// 转换器构造失败：尚未提交响应；但上游已收到请求（可能已生成）→ 不重放、结果未知。
		diag := responseConversionDiagnosticCode(err)
		g.log.Warn("gateway.stream_converter_unavailable",
			"requestDbId", reqID, "sequence", seq,
			"errorCode", domain.ReasonProtocolUnsupported, "diagnosticCode", diag)
		g.cooldowns.ApplyNetwork(parent, scopes, CooldownReasonInvalidReply)
		g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
			HTTPStatus: resp.StatusCode, ErrorCode: domain.ReasonProtocolUnsupported, ErrorClass: classInvalidResponse,
			DiagnosticCode: diag, DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(),
		})
		return &attemptResult{final: true, status: domain.RequestUnknown, settled: nil,
			errorCode: domain.ReasonProtocolUnsupported, httpStatus: http.StatusBadGateway}
	}

	// 提交响应：之后不得切换/重放（FR-RT-021）。
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	// 单行/单事件/总字节上限沿用 FR-RT-029。
	lineLimit := g.cfg.SSEMaxLineBytes
	if lineLimit <= 0 {
		lineLimit = defaultLineLimit
	}
	eventLimit := g.cfg.SSEMaxEventBytes
	if eventLimit <= 0 {
		eventLimit = defaultLineLimit
	}
	eventLineLimit := g.cfg.SSEMaxEventLines
	if eventLineLimit <= 0 {
		eventLineLimit = defaultEventLines
	}
	totalLimit := int64(config.MaxSSEBytes)

	reader := bufio.NewReaderSize(resp.Body, 64<<10)
	var (
		eventBuf    bytes.Buffer // 当前事件：行以 \n 连接、不含结尾空行（StreamConverter 契约）
		eventLines  int
		usage       *domain.Usage
		totalBytes  int64
		firstByteAt time.Time
		sawDone     bool
		sawTerminal bool
		stop        bool
	)

	// flushEvent 消费一个完整事件块：先按上游协议提取 usage（FR-RT-036），再判错误事件，
	// 最后交转换器；帧逐条写出并 flush。
	flushEvent := func() error {
		if eventBuf.Len() == 0 {
			return nil
		}
		raw := append([]byte(nil), eventBuf.Bytes()...)
		eventBuf.Reset()
		eventLines = 0
		if u := protocol.UsageFromSSE(upstreamKind, raw); u != nil {
			usage = mergeUsage(usage, u)
		}
		if isStreamErrorEvent(upstreamKind, raw) {
			// 上游错误事件不喂转换器：由调用方写客户端协议的唯一错误事件。
			return errConvertedStreamUpstreamError
		}
		frames, pushErr := conv.Push(raw)
		if pushErr != nil {
			return pushErr
		}
		for _, frame := range frames {
			if _, werr := w.Write(frame); werr != nil {
				return errConvertedStreamClientWrite
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		return nil
	}

	// handleFlushError 统一处理事件级终止；nil 表示继续读取。
	handleFlushError := func(flushErr error) *attemptResult {
		switch {
		case flushErr == nil:
			return nil
		case errors.Is(flushErr, errConvertedStreamClientWrite):
			return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
		case errors.Is(flushErr, errConvertedStreamUpstreamError):
			return g.convertedStreamUpstreamError(parent, w, flusher, reqID, seq, meta, cand, switched,
				attemptStart, firstByteAt, totalBytes, usage, resp.StatusCode)
		default:
			return g.convertedStreamConversionFailure(parent, w, flusher, reqID, seq, meta, cand, switched,
				attemptStart, firstByteAt, totalBytes, usage, resp.StatusCode, flushErr)
		}
	}

	for {
		line, readErr := readSSELine(reader, lineLimit)
		if len(line) > 0 {
			totalBytes += int64(len(line))
			if totalBytes > totalLimit {
				// FR-RT-029：SSE 总读取上限。
				return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
					attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamIncomplete)
			}
			if firstByteAt.IsZero() {
				firstByteAt = g.clock.Now()
			}
			trimmed := bytes.TrimSpace(line)
			switch {
			case len(trimmed) == 0:
				// 空行 = 事件边界：消费事件并写出转换后的帧。
				if res := handleFlushError(flushEvent()); res != nil {
					return res
				}
				if sawDone || sawTerminal {
					// 上游已给终止标记：不再等待连接关闭（避免上游不关连接时挂到超时）。
					stop = true
				}
			case isDoneLine(trimmed):
				// [DONE] 由网关识别、不喂转换器（plan-m3 §2.1）；chat 上游的终止标记。
				sawDone = true
			default:
				// 单事件字节/行数上限（FR-RT-029）；超限与单行超限同码。
				text := bytes.TrimRight(line, "\r\n")
				if int64(eventBuf.Len())+int64(len(text))+1 > eventLimit || eventLines >= eventLineLimit {
					return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
						attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamLineTooBig)
				}
				if eventBuf.Len() > 0 {
					eventBuf.WriteByte('\n')
				}
				eventBuf.Write(text)
				eventLines++
				if streamTerminalLine(upstreamKind, trimmed) {
					sawTerminal = true
				}
			}
		}
		if stop {
			break
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				// 正常结束：冲刷最后一个没有空行结尾的事件。
				if res := handleFlushError(flushEvent()); res != nil {
					return res
				}
				break
			}
			if errors.Is(readErr, errSSELineTooLarge) {
				return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
					attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamLineTooBig)
			}
			if parent.Err() != nil {
				return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
			}
			return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
				attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamIncomplete)
		}
	}

	// 上游终止标记缺失 = 断流（FR-PROTO-027）：已提交不重放，写错误事件、结果未知。
	// 终止判定按**上游协议**：chat [DONE]、messages message_stop、
	// responses response.completed/incomplete、gemini 以 EOF 为准（plan-m3 §5.5）。
	if upstreamKind != protocol.KindGemini && !sawDone && !sawTerminal {
		return g.streamFailure(parent, attemptCtx, w, flusher, reqID, seq, meta, cand, switched,
			attemptStart, firstByteAt, totalBytes, domain.ReasonUpstreamStreamIncomplete)
	}
	if parent.Err() != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}

	// 收尾帧：End 幂等，chat 的 `[DONE]` 只出现一次、messages 补 message_stop 等（plan-m3 §2.1）。
	endFrames, endErr := conv.End()
	if endErr != nil {
		return g.convertedStreamConversionFailure(parent, w, flusher, reqID, seq, meta, cand, switched,
			attemptStart, firstByteAt, totalBytes, usage, resp.StatusCode, endErr)
	}
	for _, frame := range endFrames {
		if _, werr := w.Write(frame); werr != nil {
			return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
		}
		if flusher != nil {
			flusher.Flush()
		}
	}

	settled, costSource := g.settle(cand, usage)
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptSucceeded, domain.AttemptData{
		HTTPStatus: resp.StatusCode, DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(),
		TTFTMS: ttftMillis(attemptStart, firstByteAt), Bytes: totalBytes,
		Usage: usage, CostMicro: settled,
	})
	g.touchTraffic(parent, cand, meta, upstreamKind)
	// 转换流式成功同样写 runtime 证据（plan-m3 §5.6 / FR-POOL-024/026）。
	g.recordConversionSuccessEvidence(parent, meta, cand, upstreamKind)
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestSucceeded,
		settled: settled, usage: usage, costSource: costSource, httpStatus: http.StatusOK}
}

// convertedStreamUpstreamError 处理上游流内错误事件（plan-m3 §5.5）：
// 不喂转换器；写客户端协议唯一的 StreamErrorEvent(client, upstream_request_rejected)；
// 尝试 failed、请求 failed；settled 按已累积 usage（缺失则 nil，不强写 0）。
func (g *Gateway) convertedStreamUpstreamError(parent context.Context, w http.ResponseWriter, flusher http.Flusher,
	reqID int64, seq int, meta requestMeta, cand domain.Candidate, switched bool,
	attemptStart, firstByteAt time.Time, totalBytes int64, usage *domain.Usage, upstreamStatus int) *attemptResult {

	if parent.Err() != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}
	event := protocol.StreamErrorEvent(meta.kind, codeUpstreamRequestRejected, messageFor(codeUpstreamRequestRejected))
	if _, err := w.Write(event); err != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}
	if flusher != nil {
		flusher.Flush()
	}
	settled, costSource := g.settle(cand, usage)
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptFailed, domain.AttemptData{
		HTTPStatus: upstreamStatus, DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(),
		TTFTMS: ttftMillis(attemptStart, firstByteAt), Bytes: totalBytes,
		Usage: usage, CostMicro: settled,
		ErrorCode: codeUpstreamRequestRejected, ErrorClass: classUpstreamError,
	})
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestFailed,
		settled: settled, usage: usage, costSource: costSource,
		errorCode: codeUpstreamRequestRejected, httpStatus: http.StatusOK}
}

// convertedStreamConversionFailure 处理已提交后的流式转换失败（Push/End 返回错误，
// plan-m3 §5.5 / FR-PROTO-014）：不重放；写客户端协议唯一的错误事件
// StreamErrorEvent(client, protocol_conversion_unsupported)（FR-PROTO-020）；
// 尝试与请求记 outcome_unknown，按已累积 usage 结算（缺失保留预留），并记录诊断码。
func (g *Gateway) convertedStreamConversionFailure(parent context.Context, w http.ResponseWriter, flusher http.Flusher,
	reqID int64, seq int, meta requestMeta, cand domain.Candidate, switched bool,
	attemptStart, firstByteAt time.Time, totalBytes int64, usage *domain.Usage, upstreamStatus int,
	convErr error) *attemptResult {

	if parent.Err() != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}
	diag := responseConversionDiagnosticCode(convErr)
	g.log.Warn("gateway.stream_conversion_failed",
		"requestDbId", reqID, "sequence", seq,
		"errorCode", domain.ReasonProtocolUnsupported, "diagnosticCode", diag)
	event := protocol.StreamErrorEvent(meta.kind, domain.ReasonProtocolUnsupported, messageFor(domain.ReasonProtocolUnsupported))
	if _, err := w.Write(event); err != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}
	if flusher != nil {
		flusher.Flush()
	}
	settled, costSource := g.settle(cand, usage)
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
		HTTPStatus: upstreamStatus, DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(),
		TTFTMS: ttftMillis(attemptStart, firstByteAt), Bytes: totalBytes,
		Usage: usage, CostMicro: settled,
		ErrorCode: domain.ReasonProtocolUnsupported, ErrorClass: classInvalidResponse,
		DiagnosticCode: diag,
	})
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestUnknown,
		settled: settled, usage: usage, costSource: costSource,
		errorCode: domain.ReasonProtocolUnsupported, httpStatus: http.StatusOK}
}

// ttftMillis 计算首字节时间相对尝试开始的毫秒数（未收到任何字节时为 0）。
func ttftMillis(attemptStart, firstByteAt time.Time) int64 {
	if firstByteAt.IsZero() {
		return 0
	}
	return firstByteAt.Sub(attemptStart).Milliseconds()
}

// streamFailure 在已提交响应后处理断流/超限：写唯一的协议终止错误事件，
// 请求结果未知、预留保留（FR-PROTO-020/FR-RT-028）。
func (g *Gateway) streamFailure(parent, attemptCtx context.Context, w http.ResponseWriter, flusher http.Flusher,
	reqID int64, seq int, meta requestMeta, cand domain.Candidate, switched bool,
	attemptStart time.Time, firstByteAt time.Time, totalBytes int64, code string) *attemptResult {

	duration := g.clock.Now().Sub(attemptStart).Milliseconds()
	ttft := int64(0)
	if !firstByteAt.IsZero() {
		ttft = firstByteAt.Sub(attemptStart).Milliseconds()
	}
	if parent.Err() != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}
	failureCode := code
	if attemptCtx != nil && errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
		failureCode = domain.ReasonRequestDeadlineExceeded
	}
	// 已提交后只写一条终止错误事件（FR-PROTO-020）；写失败说明客户端已走。
	if _, err := w.Write(protocol.StreamErrorEvent(meta.kind, failureCode, messageFor(failureCode))); err != nil {
		return g.streamClientGone(parent, reqID, seq, meta, cand, switched, attemptStart, totalBytes)
	}
	if flusher != nil {
		flusher.Flush()
	}
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptUnknown, domain.AttemptData{
		DurationMS: duration, TTFTMS: ttft, Bytes: totalBytes,
		ErrorCode: failureCode, ErrorClass: classInvalidResponse,
	})
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestUnknown, settled: nil,
		errorCode: failureCode, httpStatus: http.StatusOK}
}

// streamClientGone 处理"客户端已断开"：不重放、不写错误事件、预留保留。
func (g *Gateway) streamClientGone(parent context.Context, reqID int64, seq int, meta requestMeta,
	cand domain.Candidate, switched bool, attemptStart time.Time, totalBytes int64) *attemptResult {
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptCancelled, domain.AttemptData{
		DurationMS: g.clock.Now().Sub(attemptStart).Milliseconds(), Bytes: totalBytes,
		ErrorCode: domain.ReasonRequestCancelled, ErrorClass: classCancelled,
	})
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestCancelled, settled: nil,
		errorCode: domain.ReasonRequestCancelled, httpStatus: statusClientClosed}
}

// buildUpstreamRequest 构造上游请求（plan-m3 §5.3 / FR-PROTO-009）：
//   - 原生路径：模型名改写为上游模型名、其余字节不变（DEC-001 D2），只带协议协商头
//     （FR-PROTO-002）；凭证由适配器注入；
//   - 转换路径：用成对桥 ConvertRequest 生成上游协议请求体，路径按**上游协议**
//     选择（upstreamPath），messages 上游缺少 anthropic-version 时补默认值；
//     流式到 chat 上游时注入 stream_options.include_usage=true 以保证 usage 实报。
//
// 请求侧转换失败返回 error（可能为 *protocol.ConversionError），由调用方记 failed
// 尝试并换候选，绝不发往上游（FR-PROTO-011/014）。
func buildUpstreamRequest(meta requestMeta, cand domain.Candidate, clientHeader http.Header) (platform.Request, error) {
	upstreamKind := upstreamProtocolOf(cand, meta.kind)
	converted := isConvertedPath(cand, meta.kind, upstreamKind)

	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	if meta.stream {
		header.Set("Accept", "text/event-stream")
	} else {
		header.Set("Accept", "application/json")
	}
	platform.CopyNegotiationHeaders(header, clientHeader)
	// Anthropic Messages 上游要求 anthropic-version；客户端未带时补稳定默认值
	// （仍在 FR-PROTO-002 的白名单内）。转换到 messages 上游最常见于 chat 客户端。
	if upstreamKind == protocol.KindMessages && header.Get("anthropic-version") == "" {
		header.Set("anthropic-version", "2023-06-01")
	}

	var body []byte
	if converted {
		requestBody, err := conversionRequestBody(meta)
		if err != nil {
			return platform.Request{}, err
		}
		body, err = protocol.ConvertRequest(meta.kind, upstreamKind, requestBody, cand.UpstreamModel)
		if err != nil {
			return platform.Request{}, err
		}
		// 转换流式到 chat 上游：注入 stream_options.include_usage=true，让上游在流末尾
		// 上报 usage 供结算（FR-RT-035/036）；否则 chat 流式默认不报 usage，转换流式请求
		// 会长期 settled=nil、保留预留（FR-RT-028）。原生 chat 路径不注入（保持客户端语义
		// 与请求字节不变）；非流式不注入。
		if meta.stream && upstreamKind == protocol.KindChat {
			body = injectChatStreamUsage(body)
		}
	} else {
		// 原生路径：只改写模型名，保持其余字节不变（DEC-001 D2 / FR-PROTO-009）。
		body = protocol.RewriteModel(meta.kind, meta.body, cand.UpstreamModel)
	}
	return platform.Request{
		Method: http.MethodPost,
		Path:   upstreamPath(upstreamKind, cand.UpstreamModel, meta.stream),
		Header: header,
		Body:   body,
	}, nil
}

// injectChatStreamUsage 在**转换路径**的 chat 上游请求体副本上合并
// `"stream_options":{"include_usage":true}`（Lead 决策 / plan §5.5 / FR-RT-036）：
//   - 仅由 buildUpstreamRequest 在 `converted && meta.stream && upstreamKind == chat`
//     时调用；原生 chat 路径与非流式不经过这里；
//   - 已有 stream_options 对象时保留其它键，只把 include_usage 置为 true（计费需实报
//     usage；客户端经转换时并不直接携带 chat stream_options）；
//   - 解析失败或非对象时原样返回（不因注入失败破坏已经成功的转换）。
func injectChatStreamUsage(body []byte) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body
	}
	options := map[string]json.RawMessage{}
	if raw, ok := obj["stream_options"]; ok && len(raw) > 0 {
		var existing map[string]json.RawMessage
		if err := json.Unmarshal(raw, &existing); err == nil && existing != nil {
			options = existing
		}
	}
	options["include_usage"] = json.RawMessage("true")
	encodedOptions, err := json.Marshal(options)
	if err != nil {
		return body
	}
	obj["stream_options"] = encodedOptions
	encoded, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return encoded
}

// conversionRequestBody 返回交给 ConvertRequest 的请求体副本。
//
// Gemini 的流式标记在路径上、请求体没有 stream 字段；转换器需要知道是否流式才能给
// chat/messages/responses 目标体写出 stream（T1 集成约定：gemini 源允许可选布尔
// stream 作为桥内部载体）。这里只在副本上注入，绝不修改 meta.body（原生路径字节
// 不变，FR-PROTO-010）。
func conversionRequestBody(meta requestMeta) ([]byte, error) {
	if meta.kind != protocol.KindGemini {
		return meta.body, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(meta.body, &obj); err != nil || obj == nil {
		// 非对象由转换器报 invalid_request；这里不掩盖错误、原样交给转换器。
		return meta.body, nil
	}
	obj["stream"] = json.RawMessage(strconv.FormatBool(meta.stream))
	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

// upstreamPath 返回上游协议对应的原生路径（plan-m3 §5.3；Gemini 流式必须显式 alt=sse）。
func upstreamPath(kind protocol.Kind, upstreamModel string, stream bool) string {
	switch kind {
	case protocol.KindChat:
		return "/v1/chat/completions"
	case protocol.KindMessages:
		return "/v1/messages"
	case protocol.KindResponses:
		return "/v1/responses"
	case protocol.KindGemini:
		model := url.PathEscape(strings.TrimSpace(upstreamModel))
		if stream {
			// Gemini 流式必须显式 alt=sse（MH-SPEC-06 §2）。
			return "/v1beta/models/" + model + ":streamGenerateContent?alt=sse"
		}
		return "/v1beta/models/" + model + ":generateContent"
	default:
		return "/v1/chat/completions"
	}
}

// settle 用上游实报 usage × 渠道最终单价计算结算金额（FR-RT-035）。
// usage 缺失、价格未知或溢出 → nil（保留预留，FR-RT-028）。
func (g *Gateway) settle(cand domain.Candidate, usage *domain.Usage) (*int64, string) {
	if usage == nil || usage.PromptTokens == nil || usage.CompletionTokens == nil {
		return nil, ""
	}
	prices := billing.Prices{
		InputPerMillionMicro:  cand.InputPriceMicro,
		OutputPerMillionMicro: cand.OutputPriceMicro,
	}
	settled, err := billing.Settle(*usage, prices, g.clock.Now())
	if err != nil {
		// ErrPriceUnknown / ErrCostOverflow：未知费用保留预留（FR-RT-028）。
		return nil, ""
	}
	return settled, costSourceRateDerived
}

// recordAttempt 写一条代理尝试（FR-RT-032：尝试链、切换标记、用量与费用）。
func (g *Gateway) recordAttempt(parent context.Context, reqID int64, seq int, meta requestMeta,
	cand domain.Candidate, switched bool, status string, data domain.AttemptData) {

	if data.SiteID == 0 {
		data.SiteID = cand.SiteID
	}
	if data.AccountID == 0 {
		data.AccountID = cand.AccountID
	}
	// 管理代次（FR-UP-012 / plan-m4 §8）：候选携带准入时的账号代次；调用方显式给出
	// 非零代次时保留（例如按候选快照重放的路径），缺省 0 不伪造代次。
	if data.ManagementEpoch == 0 {
		data.ManagementEpoch = cand.ManagementEpoch
	}
	if data.UpstreamModel == "" {
		data.UpstreamModel = cand.UpstreamModel
	}
	upstreamKind := upstreamProtocolOf(cand, meta.kind)
	// 请求详情协议字段写全（plan-m3 §5.7 / FR-PROTO-014/027）：客户端协议、上游协议、
	// 转换标记；DiagnosticCode 由调用方传入并原样保留。账单关联字段沿用下方逻辑。
	data.ClientProtocol = string(meta.kind)
	data.UpstreamProtocol = string(upstreamKind)
	data.Converted = isConvertedPath(cand, meta.kind, upstreamKind)
	data.Switched = switched

	// 账单关联事实（MH-SPEC-07 FR-BILL-001）：只有真正发往上游的尝试才带 exchange；
	// 本地失败（缺站点/凭证、并发已满、候选耗尽）不带，upstreamSent=false 不入账单队。
	if ex := attemptExchangeFrom(parent); ex != nil {
		data.UpstreamSent = true
		data.GroupRate = cand.GroupRate
		if data.StartedAt == nil && !ex.startedAt.IsZero() {
			started := ex.startedAt
			data.StartedAt = &started
		}
		finished := g.clock.Now()
		data.FinishedAt = &finished
		if data.UpstreamRequestID == "" {
			data.UpstreamRequestID = ex.upstreamRequestID
		}
		if data.UpstreamClientRequestID == "" {
			data.UpstreamClientRequestID = ex.upstreamClientRequestID
		}
		// 流式失败等分支只记"结果未知"没带状态码：补上已收到的上游状态，
		// 让播种能区分"有响应但没带关联 ID"与"没有响应"（FR-BILL-001）。
		if data.HTTPStatus == 0 && ex.upstreamStatus > 0 {
			data.HTTPStatus = ex.upstreamStatus
		}
	}

	// 落库用与请求生命周期解耦的上下文，避免客户端断连时丢尝试记录。
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	attempt := domain.Attempt{
		RequestID: reqID,
		Sequence:  seq,
		TokenID:   cand.TokenID,
		ChannelID: cand.ChannelID,
		Status:    status,
		Data:      data,
	}
	if err := g.store.AddAttempt(pctx, attempt); err != nil {
		g.log.Warn("gateway.attempt_persist_failed", "requestDbId", reqID, "sequence", seq, "error", err)
	}
}

// recordUnsupportedEvidence 记录"(上游 Key, 模型, 上游协议) 不支持该上游协议"的证据
// （plan-m3 §5.6 / FR-POOL-032 / FR-RT-026），有效期 30 天，来源 runtime；不冷却。
//
// M3：证据身份按**上游协议**写 (token, model, upstream, upstream, basic)=unsupported ——
// 404/405 说明上游不会说该协议（而不是客户端→上游转换链不可用）；原生路径
// upstream == client，与 M0 行为一致。
func (g *Gateway) recordUnsupportedEvidence(parent context.Context, meta requestMeta, cand domain.Candidate,
	upstreamKind protocol.Kind, status int) {

	now := g.clock.Now()
	evidence := domain.ProtocolEvidence{
		TokenID:          cand.TokenID,
		Model:            cand.UpstreamModel,
		ClientProtocol:   string(upstreamKind),
		UpstreamProtocol: string(upstreamKind),
		Feature:          "basic",
		Status:           domain.SupportUnsupported,
		TestedAt:         now,
		ValidUntil:       now.Add(30 * 24 * time.Hour),
		ErrorCode:        domain.ReasonProtocolUnsupported,
		Source:           domain.EvidenceSourceRuntime,
		Endpoint:         upstreamPath(upstreamKind, cand.UpstreamModel, meta.stream),
		SiteID:           cand.SiteID,
	}
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	if err := g.store.UpsertProtocolEvidence(pctx, evidence); err != nil {
		g.log.Warn("gateway.evidence_persist_failed", "tokenId", cand.TokenID, "model", cand.UpstreamModel, "error", err)
	}
	g.log.Info("gateway.protocol_unsupported",
		"tokenId", cand.TokenID, "model", cand.UpstreamModel, "protocol", string(upstreamKind), "httpStatus", status)
}

// recordConversionSuccessEvidence 记录真实流量证明的转换链证据（plan-m3 §5.6 /
// FR-POOL-024/026）：(token, model, client, upstream, basic)=supported，source=runtime，
// 永久有效（2100-01-01）。原生路径（client == upstream）不写；写失败只记日志，不影响响应。
func (g *Gateway) recordConversionSuccessEvidence(parent context.Context, meta requestMeta, cand domain.Candidate,
	upstreamKind protocol.Kind) {

	if !isConvertedPath(cand, meta.kind, upstreamKind) {
		return
	}
	now := g.clock.Now()
	evidence := domain.ProtocolEvidence{
		TokenID:          cand.TokenID,
		Model:            cand.UpstreamModel,
		ClientProtocol:   string(meta.kind),
		UpstreamProtocol: string(upstreamKind),
		Feature:          "basic",
		Status:           domain.SupportSupported,
		TestedAt:         now,
		ValidUntil:       conversionEvidencePermanentUntil,
		Source:           domain.EvidenceSourceRuntime,
		Endpoint:         upstreamPath(upstreamKind, cand.UpstreamModel, meta.stream),
		SiteID:           cand.SiteID,
	}
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	if err := g.store.UpsertProtocolEvidence(pctx, evidence); err != nil {
		// 证据写失败不影响已成功的响应（plan-m3 §5.6）；只记日志（不含正文/凭证）。
		g.log.Warn("gateway.conversion_evidence_persist_failed",
			"tokenId", cand.TokenID, "model", cand.UpstreamModel,
			"clientProtocol", string(meta.kind), "upstreamProtocol", string(upstreamKind), "error", err)
	}
}

// touchTraffic 记录成功流量（供探测调度跳过主动探测，FR-POOL-016）。
// M3（plan-m3 §5.6）：协议记**上游协议**（流量新鲜期按上游 Key + 上游协议聚合）。
func (g *Gateway) touchTraffic(parent context.Context, cand domain.Candidate, meta requestMeta, upstreamKind protocol.Kind) {
	model := cand.UpstreamModel
	if model == "" {
		model = meta.model
	}
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	if err := g.store.TouchTraffic(pctx, cand.TokenID, model, string(upstreamKind), g.clock.Now()); err != nil {
		g.log.Warn("gateway.traffic_persist_failed", "tokenId", cand.TokenID, "model", model, "error", err)
	}
}

// createRequest 建 proxy_requests 行（status=running，含预占与决策快照）。
func (g *Gateway) createRequest(parent context.Context, record domain.RequestRecord) (int64, error) {
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	return g.store.CreateRequest(pctx, record)
}

// finishRequest 落库请求结论：状态、结算金额、usage、错误码、耗时与决策快照
// （FR-RT-032/034/035）。
func (g *Gateway) finishRequest(parent context.Context, reqID int64, startedAt time.Time,
	data *domain.RequestData, res *attemptResult) {

	data.Usage = res.usage
	data.CostSource = res.costSource
	data.ErrorCode = res.errorCode
	data.HTTPStatus = res.httpStatus
	data.DurationMS = g.clock.Now().Sub(startedAt).Milliseconds()

	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	// FR-RT-032：请求快照保存每次尝试链；persistence 的 switched 过滤与
	// /requests/summary 读的是 data.attempts（GetRequest 另有表合并），
	// 因此这里在所有 AddAttempt 之后回填一次。
	if attempts, err := g.store.ListAttempts(pctx, reqID); err == nil {
		data.Attempts = attempts
	} else {
		g.log.Warn("gateway.attempt_snapshot_failed", "requestDbId", reqID, "error", err)
	}
	if err := g.store.FinishRequest(pctx, reqID, res.status, res.settled, *data); err != nil {
		g.log.Error("gateway.request_finish_failed", "requestDbId", reqID, "error", err)
	}
}

// persistCtx 让落库与请求上下文解耦（客户端断开也要留下记录），但仍有上限。
func (g *Gateway) persistCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
}

// contentType 透传上游 Content-Type，缺失时用回退值。
func contentType(resp *http.Response, fallback string) string {
	if value := strings.TrimSpace(resp.Header.Get("Content-Type")); value != "" {
		return value
	}
	return fallback
}

func isEventStream(contentType string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "text/event-stream")
}

// readSSELine 读一行（含换行符），单行上限 limit；超限返回 errSSELineTooLarge。
// 容量按需增长，不预分配上限大小（FR-RT-029）。
func readSSELine(reader *bufio.Reader, limit int64) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(chunk) > 0 {
			if int64(buf.Len())+int64(len(chunk)) > limit {
				return nil, errSSELineTooLarge
			}
			buf.Write(chunk)
		}
		switch {
		case err == nil:
			return buf.Bytes(), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if buf.Len() == 0 {
				return nil, io.EOF
			}
			return buf.Bytes(), nil
		default:
			return buf.Bytes(), err
		}
	}
}

// rewriteSSEDataLine 把 `data:` 行里的 model 回写为公开模型名（FR-PROTO-008）；
// 解析失败或 [DONE] 时原样返回。
func rewriteSSEDataLine(kind protocol.Kind, line []byte, publicModel string) []byte {
	trimmed := strings.TrimSpace(string(line))
	if !strings.HasPrefix(trimmed, "data:") {
		return line
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return line
	}
	rewritten := protocol.RewriteModel(kind, []byte(payload), publicModel)
	if bytes.Equal(rewritten, []byte(payload)) {
		return line
	}
	return append(append([]byte("data: "), rewritten...), '\n')
}

func isDoneLine(trimmed []byte) bool {
	text := strings.TrimSpace(string(trimmed))
	return text == "data: [DONE]" || text == "data:[DONE]"
}

// streamTerminalLine 判断该行是否是协议的流终止标记（FR-PROTO-020）：
//   - messages:  event: message_stop
//   - responses: event: response.completed / response.incomplete
//   - chat:      data: [DONE]（由 isDoneLine 判定）
//   - gemini:    无终止事件，以流结束为准
func streamTerminalLine(kind protocol.Kind, trimmed []byte) bool {
	text := strings.ToLower(strings.TrimSpace(string(trimmed)))
	switch kind {
	case protocol.KindMessages:
		return text == "event: message_stop"
	case protocol.KindResponses:
		return text == "event: response.completed" || text == "event: response.incomplete"
	default:
		return false
	}
}

// isStreamErrorEvent 识别流内错误事件，只用于落库状态判定，不改写/不透传原文。
func isStreamErrorEvent(kind protocol.Kind, event []byte) bool {
	text := string(event)
	if kind == protocol.KindMessages || kind == protocol.KindResponses {
		for _, line := range strings.Split(text, "\n") {
			trimmed := strings.ToLower(strings.TrimSpace(line))
			if strings.HasPrefix(trimmed, "event:") && strings.Contains(trimmed, "error") {
				return true
			}
		}
	}
	idx := strings.Index(text, "data:")
	if idx < 0 {
		return false
	}
	payload := strings.TrimSpace(text[idx+len("data:"):])
	if cut := strings.IndexByte(payload, '\n'); cut >= 0 {
		payload = strings.TrimSpace(payload[:cut])
	}
	if payload == "" || payload == "[DONE]" {
		return false
	}
	var probe struct {
		Error json.RawMessage `json:"error"`
		Type  string          `json:"type"`
	}
	if err := json.Unmarshal([]byte(payload), &probe); err != nil {
		return false
	}
	if len(probe.Error) > 0 && string(probe.Error) != "null" {
		return true
	}
	return probe.Type == "error"
}

// mergeUsage 合并逐事件累积的 usage：后到的非空字段覆盖先前的（SSE 常只在
// 末尾事件给完整用量，FR-RT-036）。
func mergeUsage(dst, src *domain.Usage) *domain.Usage {
	if src == nil {
		return dst
	}
	if dst == nil {
		dst = &domain.Usage{Source: src.Source}
	}
	if src.PromptTokens != nil {
		dst.PromptTokens = src.PromptTokens
	}
	if src.CompletionTokens != nil {
		dst.CompletionTokens = src.CompletionTokens
	}
	if src.TotalTokens != nil {
		dst.TotalTokens = src.TotalTokens
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.Source == "" {
		dst.Source = "upstream_reported"
	}
	return dst
}
