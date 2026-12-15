// 成对协议桥（FR-PROTO-013 / FR-PROTO-014）：chat / messages / responses / gemini
// 四个协议之间 12 个跨协议方向的请求、非流式响应转换。
//
// 约定：
//   - 只做"成对直连"：包内仅用受限规范结构做解码/编码（convert_common.go），
//     不引入跨包/全局 IR（DEC-001 D1、DEC-008）。
//   - 保真优先：源协议里任何无法表达或不在白名单内的语义都返回 *ConversionError，
//     绝不静默丢弃（FR-PROTO-014）。
//   - from == to 不重编码：只改 model / 公开模型名，其余字节原样保留（DEC-001 D2）。
//   - 纯数据：不联网、不读目录、不写库；时间戳只用于响应里的 created_at。
package protocol

import (
	"errors"
	"fmt"
)

// ConversionError.Code 的稳定取值（FR-PROTO-014 / docs/plan-m3.md §2.3）。
//
// 网关按 Code 映射诊断码：
//   - media_unsupported 请求侧映射 media_conversion_unsupported，其余请求侧映射 protocol_conversion_unsupported；
//   - 响应侧按 plan-m3 §2.3 的 upstream_response_conversion_* 映射。
const (
	ConversionCodeMediaUnsupported          = "media_unsupported"
	ConversionCodeReasoningUnsupported      = "reasoning_unsupported"
	ConversionCodeToolArgumentsInvalid      = "tool_arguments_invalid"
	ConversionCodeCacheUsageUnrepresentable = "cache_usage_unrepresentable"
	ConversionCodeTerminalStateUnsupported  = "terminal_state_unsupported"
	ConversionCodeUnsupportedSemantics      = "unsupported_semantics"
	ConversionCodeInvalidRequest            = "invalid_request"
	ConversionCodeInvalidResponse           = "invalid_response"
)

// ConversionError 说明一次成对转换为什么被拒绝（FR-PROTO-014 / plan-m3 §2.1）。
//
// 字段语义：
//   - Code：稳定细码，取值见 ConversionCode* 常量；
//   - Media：仅 Code == media_unsupported 时为 true（请求侧用于选 media_conversion_unsupported）；
//   - From / To：转换方向；
//   - Detail：仅供诊断/日志，不含用户数据（不写提示正文、工具参数、思考正文、图片 URL）。
type ConversionError struct {
	Code   string
	Media  bool
	From   Kind
	To     Kind
	Detail string
}

// Error 实现 error；Format 只含方向、稳定码与诊断说明，不含上游原文。
func (e *ConversionError) Error() string {
	if e == nil {
		return "protocol conversion failed"
	}
	msg := fmt.Sprintf("protocol conversion %s -> %s: %s", e.From, e.To, e.Code)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// AsConversionError 从错误链里取出 *ConversionError；可穿透 %w 包装。
func AsConversionError(err error) (*ConversionError, bool) {
	if err == nil {
		return nil, false
	}
	var ce *ConversionError
	if errors.As(err, &ce) {
		return ce, true
	}
	return nil, false
}

// cvValidKind 报告是否为四个受支持协议之一。
func cvValidKind(k Kind) bool {
	switch k {
	case KindChat, KindMessages, KindResponses, KindGemini:
		return true
	default:
		return false
	}
}

// SupportedConversion 报告 from→to 是否存在成对桥（FR-PROTO-013）。
//
// from == to 返回 true（原生直通）；四个协议两两之间（含 12 个跨协议方向）全部返回 true；
// 未知协议返回 false。桥存在 ≠ 可用：可用性另由 allowConversion 与转换链证据决定（FR-PROTO-033）。
func SupportedConversion(from, to Kind) bool {
	return cvValidKind(from) && cvValidKind(to)
}

// ConvertRequest 把下游 from 协议请求体转换为上游 to 协议请求体，model 写为 upstreamModel。
//
// from == to 时不得重编码（FR-PROTO-010 / DEC-001 D2）：返回只改写顶层 model 的原体
// （gemini 的模型名在路径里，故原样返回副本）；未知字段字节保留。
//
// 跨协议时做白名单解码：非空未知字段、服务端工具、结构化输出、cache_control、
// 签名/加密思考、非 data-URL 媒体等一律返回 *ConversionError（FR-PROTO-014），
// 由调用方决定换候选而不是静默丢弃。
func ConvertRequest(from, to Kind, body []byte, upstreamModel string) ([]byte, error) {
	dir := cvDir{from: from, to: to}
	if !cvValidKind(from) || !cvValidKind(to) {
		return nil, dir.invalidRequest("unsupported protocol pair")
	}
	if from == to {
		return cvConvertSameRequest(dir, body, upstreamModel)
	}
	obj, ok := cvDecodeObject(body)
	if !ok {
		return nil, dir.invalidRequest("request body must be a JSON object")
	}
	req, err := cvDecodeRequest(dir, from, obj)
	if err != nil {
		return nil, err
	}
	req.Model = upstreamModel
	out, err := cvEncodeRequest(dir, to, req)
	if err != nil {
		return nil, err
	}
	return cvMarshal(out), nil
}

// cvConvertSameRequest 处理 from == to 的请求：只改顶层 model，其余字节原样保留。
func cvConvertSameRequest(dir cvDir, body []byte, upstreamModel string) ([]byte, error) {
	if _, ok := cvDecodeObject(body); !ok {
		return nil, dir.invalidRequest("request body must be a JSON object")
	}
	// gemini 请求体没有 model 字段（模型名在路径里），只返回独立副本（FR-PROTO-010）。
	if upstreamModel == "" || dir.from == KindGemini {
		return append([]byte(nil), body...), nil
	}
	return cvRewriteTopLevel(body, upstreamModel, "model"), nil
}

// ConvertResponse 把上游 from 协议响应体转换为下游 to 协议响应体，公开模型名写为 publicModel。
//
// from == to 时只回写公开模型名、不重编码：chat/messages 改 model，responses 改 model/modelVersion，
// gemini 改 modelVersion（FR-PROTO-008）；其余字节原样保留。
//
// 跨协议时：文本、明文思考、函数工具调用、usage、终止原因、ID 按字段矩阵互转；
// 签名/加密/redacted/Gemini thought、非法工具参数、无法表达的缓存写入、无法映射的终止原因、
// 服务端工具块等返回 *ConversionError（FR-PROTO-014/016/031）。
func ConvertResponse(from, to Kind, body []byte, publicModel string) ([]byte, error) {
	dir := cvDir{from: from, to: to}
	if !cvValidKind(from) || !cvValidKind(to) {
		return nil, dir.invalidResponse("unsupported protocol pair")
	}
	if from == to {
		return cvConvertSameResponse(dir, body, publicModel)
	}
	obj, ok := cvDecodeObject(body)
	if !ok {
		return nil, dir.invalidResponse("response body must be a JSON object")
	}
	resp, err := cvDecodeResponse(dir, from, obj)
	if err != nil {
		return nil, err
	}
	resp.Model = publicModel
	out, err := cvEncodeResponse(dir, to, resp)
	if err != nil {
		return nil, err
	}
	return cvMarshal(out), nil
}

// cvConvertSameResponse 处理 from == to 的响应：只回写公开模型名，其余字节原样保留。
func cvConvertSameResponse(dir cvDir, body []byte, publicModel string) ([]byte, error) {
	if _, ok := cvDecodeObject(body); !ok {
		return nil, dir.invalidResponse("response body must be a JSON object")
	}
	if publicModel == "" {
		return append([]byte(nil), body...), nil
	}
	switch dir.from {
	case KindChat, KindMessages:
		return cvRewriteTopLevel(body, publicModel, "model"), nil
	case KindResponses:
		return cvRewriteTopLevel(body, publicModel, "model", "modelVersion"), nil
	case KindGemini:
		// FR-PROTO-008 / plan-m3 §2.1：gemini 响应的公开模型名在 modelVersion。
		return cvRewriteTopLevel(body, publicModel, "modelVersion"), nil
	}
	return append([]byte(nil), body...), nil
}
