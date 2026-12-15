package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/protocol"
	"modelharbor/internal/requestauth"
)

// 网关补充错误码（都在 MH-SPEC-06 FR-PROTO-026 语义内；其中
// invalid_request / request_too_large / upstream_request_rejected 需要在
// MH-SPEC-10 §5.2 登记，见交付说明的"待登记"清单）。
const (
	codeInvalidRequest          = "invalid_request"
	codeRequestTooLarge         = "request_too_large"
	codeUpstreamRequestRejected = "upstream_request_rejected"
	// statusClientClosed 是"客户端已断开"的内部状态；响应已无法送达。
	statusClientClosed = 499
)

// 尝试级分类（只进 proxy_attempts.data.errorClass，不进对外错误码表）。
const (
	classAuth             = "auth"
	classRateLimit        = "rate_limit"
	classProtocol         = "protocol_unsupported"
	classUpstreamRejected = "upstream_rejected"
	classUpstreamError    = "upstream_error"
	classNetwork          = "network"
	classTimeout          = "timeout"
	classCredential       = "credential"
	classCapacity         = "capacity"
	classInvalidResponse  = "invalid_response"
	classCancelled        = "cancelled"
	classStorage          = "storage"
)

// 尝试状态词表与请求状态一致（MH-SPEC-05 §6 / FR-PROTO-027）。
const (
	attemptSucceeded = "succeeded"
	attemptFailed    = "failed"
	attemptUnknown   = "outcome_unknown"
	attemptCancelled = "cancelled"
)

// costSourceRateDerived 表示费用由本地配置的最终单价 × 上游实报 token 推算
// （MH-SPEC-05 FR-RT-035）。
const costSourceRateDerived = "rate_derived"

// writeProtocolError 按下游协议写错误信封（FR-PROTO-025）。
// 只输出稳定错误码 + 安全文案：上游错误原文/凭证/请求正文一律不出现（NFR-SEC-010）。
func (g *Gateway) writeProtocolError(w http.ResponseWriter, kind protocol.Kind, status int, code, message string) {
	resolvedStatus, body, contentType := protocol.ErrorResponse(kind, status, code, message)
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resolvedStatus)
	_, _ = w.Write(body)
}

// writeAuthError 把 requestauth 的鉴权/准入错误映射为协议错误信封
// （FR-PROTO-001：凭证与管理员令牌完全独立，这里只反馈"Key 不可用"）。
func (g *Gateway) writeAuthError(w http.ResponseWriter, kind protocol.Kind, err error) {
	var invalid *domain.ValidationError
	if !errors.As(err, &invalid) {
		// 存储故障等非准入错误：5xx，不能伪装成 401（requestauth 契约）。
		g.writeProtocolError(w, kind, http.StatusInternalServerError, domain.CodeStorageError, messageFor(domain.CodeStorageError))
		return
	}
	status, code := http.StatusUnauthorized, domain.CodeUnauthorized
	message := "分发 Key 无效"
	switch invalid.Code {
	case domain.CodeUnauthorized:
		status, code, message = http.StatusUnauthorized, domain.CodeUnauthorized, "分发 Key 无效"
	case requestauth.CodeKeyDisabled:
		status, code, message = http.StatusForbidden, requestauth.CodeKeyDisabled, "分发 Key 已停用或吊销"
	case requestauth.CodeKeyExpired:
		status, code, message = http.StatusForbidden, requestauth.CodeKeyExpired, "分发 Key 已过期"
	default:
		// 未知准入错误按未授权处理，不泄漏内部细节。
		status, code, message = http.StatusUnauthorized, domain.CodeUnauthorized, "分发 Key 无效"
	}
	g.writeProtocolError(w, kind, status, code, message)
}

// authErrorCode 只用于日志（不含文案/凭证）。
func authErrorCode(err error) string {
	var invalid *domain.ValidationError
	if errors.As(err, &invalid) && invalid.Code != "" {
		return invalid.Code
	}
	return domain.CodeStorageError
}

// readBody 读取下游请求体，上限 32 MiB（FR-PROTO-005 / FR-RT-029）。
// ok=false 表示已写出错误响应。
func (g *Gateway) readBody(w http.ResponseWriter, r *http.Request, kind protocol.Kind) ([]byte, bool) {
	maxBytes := int64(config.MaxRequestBodyBytes)
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			g.writeProtocolError(w, kind, http.StatusRequestEntityTooLarge, codeRequestTooLarge, "请求体超过 32 MiB 上限")
			return nil, false
		}
		g.writeProtocolError(w, kind, http.StatusBadRequest, codeInvalidRequest, "请求体读取失败")
		return nil, false
	}
	if len(body) == 0 {
		g.writeProtocolError(w, kind, http.StatusBadRequest, codeInvalidRequest, "请求体为空")
		return nil, false
	}
	return body, true
}

// parseRequest 解析协议/模型/流式标记并做结构校验；非法请求不转发（FR-PROTO-006）。
func (g *Gateway) parseRequest(w http.ResponseWriter, kind protocol.Kind, body []byte, target *geminiTarget) (requestMeta, bool) {
	meta := requestMeta{kind: kind, body: body}
	if target != nil {
		// Gemini 的模型与流式标记在路径上（FR-PROTO-006 / MH-SPEC-06 §2）。
		meta.model, meta.stream = target.model, target.stream
	} else {
		info, err := protocol.ParseRequest(kind, body)
		if err != nil {
			g.writeProtocolError(w, kind, http.StatusBadRequest, codeInvalidRequest, "请求体无法解析")
			return meta, false
		}
		meta.model, meta.stream = strings.TrimSpace(info.Model), info.Stream
	}
	if err := protocol.Validate(kind, body); err != nil {
		// 校验错误码沿用 protocol 的稳定码与安全文案（FR-PROTO-006）；不回显请求内容。
		status, code, message := http.StatusBadRequest, codeInvalidRequest, "请求体不符合协议要求"
		var invalid *protocol.ValidationError
		if errors.As(err, &invalid) && invalid.Code != "" {
			code = invalid.Code
			if invalid.Message != "" {
				message = invalid.Message
			}
		}
		g.writeProtocolError(w, kind, status, code, message)
		return meta, false
	}
	if meta.model == "" {
		g.writeProtocolError(w, kind, http.StatusBadRequest, codeInvalidRequest, "请求缺少 model")
		return meta, false
	}
	return meta, true
}

// messageFor 是错误码对应的安全中文文案（不含上游原文）。
func messageFor(code string) string {
	switch code {
	case domain.ReasonNoEligibleUpstream:
		return "没有可用的上游候选"
	case domain.ReasonCandidateRetryExhausted:
		return "候选已用尽"
	case domain.ReasonRoutingUnavailable:
		return "路由规划暂不可用"
	case domain.ReasonProtocolUnsupported:
		return "该链路不支持请求协议"
	case domain.ReasonEvidenceFailed:
		return "转换链路尚未通过验证"
	case domain.ReasonCostRequiresKnownPrice:
		return "成本优先需要已知价格"
	case domain.ReasonCostReliabilityBelowFloor:
		return "上游成功率低于成本优先门槛"
	case domain.ReasonMediaConversionUnsupported:
		return "媒体字段无法转换"
	case domain.ReasonKeyLimitOrBudgetExceeded:
		return "分发 Key 限额已超"
	case domain.ReasonUpstreamExecutionStopped:
		return "上游执行中断，结果未知"
	case domain.ReasonRequestDeadlineExceeded:
		return "请求超过路由超时"
	case domain.ReasonRequestCancelled:
		return "请求已取消"
	case domain.ReasonKeyDisabledDuringRequest:
		return "分发 Key 在请求期间被停用"
	case domain.ReasonUpstreamStreamIncomplete:
		return "上游流式响应不完整"
	case domain.ReasonUpstreamNotSSE:
		return "上游未返回 text/event-stream"
	case domain.ReasonUpstreamStreamLineTooBig:
		return "上游 SSE 单行超过上限"
	case domain.ReasonUnsupportedEndpoint:
		return "未实现该端点"
	case domain.ReasonCostOverflow:
		return "费用计算溢出"
	case domain.CodeStorageError:
		return "请求记录不可用"
	case domain.CodeInternalError:
		return "网关内部错误"
	case codeInvalidRequest:
		return "请求体不符合协议要求"
	case codeRequestTooLarge:
		return "请求体超过上限"
	case codeUpstreamRequestRejected:
		return "上游拒绝了本次请求"
	default:
		return "网关拒绝本次请求"
	}
}

// writeJSON 输出网关成功响应（模型列表等）；不缓存。
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
}
