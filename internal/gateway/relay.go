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
)

var errSSELineTooLarge = errors.New("upstream sse line too large")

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
// 失败切换边界（FR-RT-021）：只有 401/403/429（明确未执行）与 404/405（协议不存在）
// 返回 final=false；5xx、超时、网络错误、断流一律 final=true 且不重放。
func (g *Gateway) runAttempt(parent context.Context, w http.ResponseWriter, r *http.Request,
	reqID int64, seq int, meta requestMeta, cand domain.Candidate, timeout time.Duration) *attemptResult {

	switched := seq > 1
	scopes := ScopesFor(cand.TokenID, cand.AccountID, cand.ChannelID)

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

	upstreamReq := buildUpstreamRequest(meta, cand, r.Header)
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
		// FR-RT-026 / FR-POOL-032：404/405 = 该协议不存在 → 记 unsupported 证据，不冷却，换候选。
		g.recordUnsupportedEvidence(parent, meta, cand, status)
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

	usage := protocol.UsageFromResponse(meta.kind, body)
	settled, costSource := g.settle(cand, usage)
	out := protocol.RewriteModel(meta.kind, body, meta.model)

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
		g.touchTraffic(parent, cand, meta)
		return &attemptResult{final: true, wroteResponse: true, status: domain.RequestCancelled,
			settled: settled, usage: usage, costSource: costSource, errorCode: domain.ReasonRequestCancelled, httpStatus: statusClientClosed}
	}
	g.recordAttempt(parent, reqID, seq, meta, cand, switched, attemptSucceeded, attemptData)
	g.touchTraffic(parent, cand, meta)
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestSucceeded,
		settled: settled, usage: usage, costSource: costSource, httpStatus: resp.StatusCode}
}

// relayStream 中继 SSE（FR-PROTO-020 / FR-RT-029）：
//   - 上游不是 text/event-stream → 502 upstream_not_sse，M0 不换候选，按 5xx 处理；
//   - 提交后不切换、不重放；每行 flush；
//   - 逐事件累积 usage；[DONE] 或流正常结束 → 结算；
//   - 断流/读错误 → 写唯一的协议终止错误事件，请求 outcome_unknown、预留保留。
func (g *Gateway) relayStream(parent, attemptCtx context.Context, w http.ResponseWriter, reqID int64, seq int,
	meta requestMeta, cand domain.Candidate, switched bool, attemptStart time.Time, resp *http.Response) *attemptResult {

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
	g.touchTraffic(parent, cand, meta)
	return &attemptResult{final: true, wroteResponse: true, status: domain.RequestSucceeded,
		settled: settled, usage: usage, costSource: costSource, httpStatus: http.StatusOK}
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

// buildUpstreamRequest 构造原生上游请求（FR-PROTO-009）：
// 模型名改写为上游模型名、只带协议协商头（FR-PROTO-002），凭证由适配器注入。
func buildUpstreamRequest(meta requestMeta, cand domain.Candidate, clientHeader http.Header) platform.Request {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	if meta.stream {
		header.Set("Accept", "text/event-stream")
	} else {
		header.Set("Accept", "application/json")
	}
	platform.CopyNegotiationHeaders(header, clientHeader)
	return platform.Request{
		Method: http.MethodPost,
		Path:   upstreamPath(meta.kind, cand.UpstreamModel, meta.stream),
		Header: header,
		Body:   protocol.RewriteModel(meta.kind, meta.body, cand.UpstreamModel),
	}
}

// upstreamPath 返回上游原生路径（M0 不做跨协议转换，GAP-M0-03）。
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
	if data.UpstreamModel == "" {
		data.UpstreamModel = cand.UpstreamModel
	}
	if data.ClientProtocol == "" {
		data.ClientProtocol = string(meta.kind)
	}
	if data.UpstreamProtocol == "" {
		data.UpstreamProtocol = cand.UpstreamProtocol
		if data.UpstreamProtocol == "" {
			data.UpstreamProtocol = string(meta.kind)
		}
	}
	data.Converted = cand.Converted
	data.Switched = switched

	// 账单关联事实（MH-SPEC-07 FR-BILL-001）：只有真正发往上游的尝试才带 exchange；
	// 本地失败（缺站点/凭证、并发已满、候选耗尽）不带，upstreamSent=false 不入账单队。
	if ex := attemptExchangeFrom(parent); ex != nil {
		data.UpstreamSent = true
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

// recordUnsupportedEvidence 记录"(上游 Key, 模型, 协议) 不支持该协议"的证据
// （FR-POOL-032 / FR-RT-026），有效期 30 天，来源 runtime；不冷却。
func (g *Gateway) recordUnsupportedEvidence(parent context.Context, meta requestMeta, cand domain.Candidate, status int) {
	now := g.clock.Now()
	evidence := domain.ProtocolEvidence{
		TokenID:          cand.TokenID,
		Model:            cand.UpstreamModel,
		ClientProtocol:   string(meta.kind),
		UpstreamProtocol: string(meta.kind),
		Feature:          "basic",
		Status:           domain.SupportUnsupported,
		TestedAt:         now,
		ValidUntil:       now.Add(30 * 24 * time.Hour),
		ErrorCode:        domain.ReasonProtocolUnsupported,
		Source:           "runtime",
		Endpoint:         upstreamPath(meta.kind, cand.UpstreamModel, meta.stream),
		SiteID:           cand.SiteID,
	}
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	if err := g.store.UpsertProtocolEvidence(pctx, evidence); err != nil {
		g.log.Warn("gateway.evidence_persist_failed", "tokenId", cand.TokenID, "model", cand.UpstreamModel, "error", err)
	}
	g.log.Info("gateway.protocol_unsupported",
		"tokenId", cand.TokenID, "model", cand.UpstreamModel, "protocol", string(meta.kind), "httpStatus", status)
}

// touchTraffic 记录成功流量（供探测调度跳过主动探测，FR-POOL-016）。
func (g *Gateway) touchTraffic(parent context.Context, cand domain.Candidate, meta requestMeta) {
	model := cand.UpstreamModel
	if model == "" {
		model = meta.model
	}
	pctx, cancel := g.persistCtx(parent)
	defer cancel()
	if err := g.store.TouchTraffic(pctx, cand.TokenID, model, string(meta.kind), g.clock.Now()); err != nil {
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
