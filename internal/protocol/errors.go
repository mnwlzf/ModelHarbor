package protocol

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

// ContentTypeJSON 是网关错误响应与 JSON 响应的统一 Content-Type。
const ContentTypeJSON = "application/json; charset=utf-8"

// 各协议唯一的非流式错误信封（FR-PROTO-025 / MH-SPEC-06 §3.5）。
//
// 字段顺序按文档固定：客户端与测试都按"逐字节"核对形状（FR-PROTO-020）。
type chatErrorBody struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

type chatErrorEnvelope struct {
	Error chatErrorBody `json:"error"`
}

type messagesErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type messagesErrorEnvelope struct {
	Type  string            `json:"type"`
	Error messagesErrorBody `json:"error"`
}

type responsesErrorEnvelope struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type geminiErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

type geminiErrorEnvelope struct {
	Error geminiErrorBody `json:"error"`
}

// ErrorResponse 返回该协议唯一的文档化错误信封（FR-PROTO-025）。
//
// 只生成响应、不写 http.ResponseWriter：由网关按统一的提交策略决定头与状态
// （已提交 SSE 响应后再回非流式错误会破坏协议）。返回值顺序是
// (status, body, contentType)。
//
// 四种形状（逐字节固定）：
//   - chat:      {"error":{"message","type","code"}}
//   - messages:  {"type":"error","error":{"type":"api_error","message"}}
//   - responses: {"type":"error","code","message"}
//   - gemini:    {"error":{"code":<httpStatus>,"message","status"}}
func ErrorResponse(kind Kind, httpStatus int, code, message string) (status int, body []byte, contentType string) {
	status = httpStatus
	if status <= 0 {
		status = http.StatusInternalServerError
	}
	switch kind {
	case KindMessages:
		body = marshalNoEscape(messagesErrorEnvelope{
			Type:  "error",
			Error: messagesErrorBody{Type: "api_error", Message: message},
		})
	case KindResponses:
		body = marshalNoEscape(responsesErrorEnvelope{
			Type:    "error",
			Code:    code,
			Message: message,
		})
	case KindGemini:
		body = marshalNoEscape(geminiErrorEnvelope{
			Error: geminiErrorBody{
				Code:    status,
				Message: message,
				Status:  geminiStatus(status),
			},
		})
	default:
		// chat：type 区分客户端错误与服务端错误；未知协议也退回这条最通用的形状。
		body = marshalNoEscape(chatErrorEnvelope{
			Error: chatErrorBody{
				Message: message,
				Type:    chatErrorType(status),
				Code:    code,
			},
		})
	}
	return status, body, ContentTypeJSON
}

// StreamErrorEvent 返回该协议唯一的流内终止错误事件（FR-PROTO-020）。
//
// 返回完整 SSE 字节，已包含协议自己的包装（`event: error` 行或 `data:` 前缀）
// 与结尾空行；调用方直接写给下游，不得再套一层。
// Gemini 的流内错误沿用其非流式信封（数字 code + status），因为 Gemini 客户端
// 只认这一种错误对象（FR-PROTO-025）。
func StreamErrorEvent(kind Kind, code, message string) []byte {
	switch kind {
	case KindMessages:
		return sseWire("event: error\ndata: ", marshalNoEscape(messagesErrorEnvelope{
			Type:  "error",
			Error: messagesErrorBody{Type: "api_error", Message: message},
		}))
	case KindResponses:
		return sseWire("event: error\ndata: ", marshalNoEscape(responsesErrorEnvelope{
			Type:    "error",
			Code:    code,
			Message: message,
		}))
	case KindGemini:
		// 流已中断时不可知最终状态，按 503 UNAVAILABLE 表达"上游暂不可用"。
		return sseWire("data: ", marshalNoEscape(geminiErrorEnvelope{
			Error: geminiErrorBody{
				Code:    http.StatusServiceUnavailable,
				Message: message,
				Status:  "UNAVAILABLE",
			},
		}))
	default:
		// chat：流内错误沿用非流式信封（同一个渲染器，FR-PROTO-020）。
		return sseWire("data: ", marshalNoEscape(chatErrorEnvelope{
			Error: chatErrorBody{Message: message, Type: "api_error", Code: code},
		}))
	}
}

// sseWire 组装一条完整 SSE 事件：前缀 + JSON + 空行。
func sseWire(prefix string, payload []byte) []byte {
	var b strings.Builder
	b.Grow(len(prefix) + len(payload) + 2)
	b.WriteString(prefix)
	b.Write(payload)
	b.WriteString("\n\n")
	return []byte(b.String())
}

// chatErrorType 按状态分档：4xx 是调用方请求问题，其余按上游/服务端错误。
func chatErrorType(status int) string {
	if statusIsClientError(status) {
		return "invalid_request_error"
	}
	return "api_error"
}

// geminiStatus 把 HTTP 状态映射到 Gemini 的 google.rpc.Status 名；
// 只使用文档允许的三个取值（FR-PROTO-025）。
func geminiStatus(status int) string {
	switch {
	case statusIsClientError(status):
		return "INVALID_ARGUMENT"
	case status == http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		return "INTERNAL"
	}
}

// marshalNoEscape 序列化并去掉编码器追加的换行；不转义 HTML 字符，
// 使错误文案里的 < > & 保持可读（NFR-OPS-003 的错误可解释性）。
func marshalNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("{}")
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}
