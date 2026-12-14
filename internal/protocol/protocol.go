// Package protocol 实现 MH-SPEC-06「协议兼容与转换」中不依赖转换器的部分：
// 对外四协议（chat / messages / responses / gemini）的路径识别、请求解析与结构校验、
// 唯一的错误信封 / 流内错误事件、公开模型名回写、usage 提取与预占估算。
//
// 约定（FR-PROTO-020 / FR-PROTO-025）：
//   - 每个协议只有一个已文档化的错误形状，非流式与流式共用同一渲染器；
//     第二套形状会让只认文档格式的客户端无法解析。
//   - 上游错误原文不进入信封（只保留网关错误码与本包给出的文案），
//     见 FR-PROTO-025 与 NFR-SEC-010。
//   - 本包只做结构与形状，不联网、不读目录、不写库。
package protocol

import (
	"net/http"
	"strings"

	"modelharbor/internal/domain"
)

// Kind 是下游协议标识，取值与 domain.Protocol* 一一对应（MH-SPEC-06 §2）。
type Kind string

const (
	KindChat      Kind = domain.ProtocolChat
	KindMessages  Kind = domain.ProtocolMessages
	KindResponses Kind = domain.ProtocolResponses
	KindGemini    Kind = domain.ProtocolGemini
)

// 对外端点（MH-SPEC-06 §2）。不带 /v1 的路径不注册，/v1/models 与
// /v1/messages/count_tokens 不是请求转发协议，KindForPath 一律返回 ""。
const (
	PathChatCompletions  = "/v1/chat/completions"
	PathMessages         = "/v1/messages"
	PathResponses        = "/v1/responses"
	geminiModelPrefix    = "/v1beta/models/"
	geminiGenerate       = "generateContent"
	geminiStreamGenerate = "streamGenerateContent"
)

// KindForPath 按 MH-SPEC-06 §2 的固定路径识别协议；未注册路径返回 ""。
//
// 忽略查询串与尾部斜杠（Gemini 用 ?alt=sse 选择流式），不做前缀模糊匹配：
// "/v1/models"、"/v1/messages/count_tokens" 都返回 ""，由调用方按
// unsupported_endpoint / 模型列表端点分别处理（FR-PROTO-039）。
func KindForPath(path string) Kind {
	p := normalizePath(path)
	switch p {
	case PathChatCompletions:
		return KindChat
	case PathMessages:
		return KindMessages
	case PathResponses:
		return KindResponses
	}
	if _, _, ok := ParseGeminiPath(p); ok {
		return KindGemini
	}
	return ""
}

// ParseGeminiPath 解析 /v1beta/models/{model}:generateContent 或
// :streamGenerateContent（MH-SPEC-06 §2）；ok=false 表示不是转发端点。
//
// 模型名由路径给出（Gemini 请求体里没有 model 字段），因此调用方不需要
// 再从请求体里推断模型（FR-PROTO-006）。
func ParseGeminiPath(path string) (model string, stream bool, ok bool) {
	p := normalizePath(path)
	if !strings.HasPrefix(p, geminiModelPrefix) {
		return "", false, false
	}
	rest := strings.TrimPrefix(p, geminiModelPrefix)
	idx := strings.LastIndex(rest, ":")
	if idx <= 0 || idx == len(rest)-1 {
		return "", false, false
	}
	model = strings.TrimSpace(rest[:idx])
	if model == "" {
		return "", false, false
	}
	switch rest[idx+1:] {
	case geminiGenerate:
		return model, false, true
	case geminiStreamGenerate:
		return model, true, true
	default:
		return "", false, false
	}
}

// normalizePath 去掉查询串、片段与尾部斜杠；"Local" 时区等无关。
func normalizePath(path string) string {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	return path
}

// statusIsClientError 判断是否为 4xx；错误信封的 type/status 由它分档。
func statusIsClientError(status int) bool {
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError
}
