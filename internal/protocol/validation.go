package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"modelharbor/internal/domain"
)

// ValidationError 是结构校验失败（FR-PROTO-006）：网关用 Code 调 ErrorResponse
// 输出该协议的唯一错误信封，Message 是给用户看的中文文案。
type ValidationError struct {
	Code    string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// 校验失败错误码。invalid_json 与 domain 的稳定码一致；invalid_request 用于
// "是合法 JSON 但结构不满足协议必需字段"，按 MH-SPEC-10 §5.2 的网关错误码登记。
const (
	CodeInvalidRequest = "invalid_request"
	CodeInvalidJSON    = domain.CodeInvalidJSON
)

func invalid(code, format string, args ...any) *ValidationError {
	return &ValidationError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// RequestInfo 是一次请求解析出的路由事实。
type RequestInfo struct {
	Kind   Kind
	Model  string
	Stream bool
	Body   []byte
}

// requestEnvelope 只取路由必需的字段；其余字段原样留在 RequestInfo.Body 里，
// 由转换器/中继按 FR-PROTO-010 使用独立副本处理。
type requestEnvelope struct {
	Model  *string `json:"model"`
	Stream *bool   `json:"stream"`
}

// ParseRequest 从请求体提取 model 与 stream（FR-PROTO-006 / MH-SPEC-06 §3.1）。
//
// Gemini 的模型名与流式标记都在路径里（见 ParseGeminiPath），因此这里只校验
// 请求体是 JSON 对象，Model 留空由调用方按路径补齐。
func ParseRequest(kind Kind, body []byte) (RequestInfo, error) {
	info := RequestInfo{Kind: kind, Body: body}
	if !isJSONObject(body) {
		return RequestInfo{}, invalid(CodeInvalidJSON, "请求体必须是 JSON 对象")
	}
	if kind == KindGemini {
		return info, nil
	}
	var env requestEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		// 是 JSON 对象但字段类型不对（如 model 是数字、stream 是字符串）。
		return RequestInfo{}, invalid(CodeInvalidRequest, "请求体字段类型非法：model 必须是字符串、stream 必须是布尔值")
	}
	if env.Model != nil {
		info.Model = strings.TrimSpace(*env.Model)
	}
	if env.Stream != nil {
		info.Stream = *env.Stream
	}
	return info, nil
}

// Validate 做各协议的最小结构校验（FR-PROTO-006）：
//   - chat：messages 为非空数组，逐项 role 合法、content 形状合法；
//   - messages：messages 为非空数组，逐项 role ∈ {user,assistant} 且 content 存在；
//   - responses：input 存在，且为字符串或非空数组（数组项为对象）；
//   - gemini：请求体为对象；contents / contents[].parts 存在时必须是数组。
//
// 非法请求返回 *ValidationError，网关据此回 4xx 且**不转发**（FR-PROTO-006 的
// "不转发" 是这条需求的核心：非法请求不能消耗上游额度）。
func Validate(kind Kind, body []byte) error {
	if !isJSONObject(body) {
		return invalid(CodeInvalidJSON, "请求体必须是 JSON 对象")
	}
	switch kind {
	case KindChat:
		return validateChat(body)
	case KindMessages:
		return validateMessages(body)
	case KindResponses:
		return validateResponses(body)
	case KindGemini:
		return validateGemini(body)
	default:
		return invalid(CodeInvalidRequest, "未知的下游协议")
	}
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// validChatRoles 是 OpenAI Chat 常见的 role 集合；未知 role 必须拒绝而不是透传。
var validChatRoles = map[string]bool{
	"system":    true,
	"developer": true,
	"user":      true,
	"assistant": true,
	"tool":      true,
	"function":  true,
}

func validateChat(body []byte) error {
	var req struct {
		Messages []chatMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return invalid(CodeInvalidRequest, "messages 必须是数组")
	}
	if len(req.Messages) == 0 {
		return invalid(CodeInvalidRequest, "messages 必须是非空数组")
	}
	for i, msg := range req.Messages {
		if msg.Role == "" {
			return invalid(CodeInvalidRequest, "messages[%d].role 缺失", i)
		}
		if !validChatRoles[msg.Role] {
			return invalid(CodeInvalidRequest, "messages[%d].role 非法：%s", i, msg.Role)
		}
		if len(msg.Content) > 0 && !validContentShape(msg.Content) {
			return invalid(CodeInvalidRequest, "messages[%d].content 必须是字符串、数组或 null", i)
		}
	}
	return nil
}

type anthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func validateMessages(body []byte) error {
	var req struct {
		Messages []anthropicMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return invalid(CodeInvalidRequest, "messages 必须是数组")
	}
	if len(req.Messages) == 0 {
		return invalid(CodeInvalidRequest, "messages 必须是非空数组")
	}
	for i, msg := range req.Messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			return invalid(CodeInvalidRequest, "messages[%d].role 只能是 user 或 assistant", i)
		}
		trimmed := bytes.TrimSpace(msg.Content)
		if len(trimmed) == 0 {
			return invalid(CodeInvalidRequest, "messages[%d].content 必须存在", i)
		}
		switch trimmed[0] {
		case '"', '[':
			// Anthropic 的 content 是 string 或 content block 数组。
		case 'n':
			return invalid(CodeInvalidRequest, "messages[%d].content 不能是 null", i)
		default:
			return invalid(CodeInvalidRequest, "messages[%d].content 必须是字符串或数组", i)
		}
	}
	return nil
}

func validateResponses(body []byte) error {
	var req struct {
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return invalid(CodeInvalidRequest, "input 结构非法")
	}
	raw := bytes.TrimSpace(req.Input)
	if len(raw) == 0 {
		return invalid(CodeInvalidRequest, "input 必须存在")
	}
	switch raw[0] {
	case '"':
		return nil // input 可以是纯文本字符串
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return invalid(CodeInvalidRequest, "input 必须是数组")
		}
		if len(items) == 0 {
			return invalid(CodeInvalidRequest, "input 不能是空数组")
		}
		for i, item := range items {
			item = bytes.TrimSpace(item)
			if len(item) == 0 || item[0] != '{' {
				return invalid(CodeInvalidRequest, "input[%d] 必须是对象", i)
			}
		}
		return nil
	default:
		return invalid(CodeInvalidRequest, "input 必须是字符串或数组")
	}
}

func validateGemini(body []byte) error {
	var req struct {
		Contents []struct {
			Parts json.RawMessage `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return invalid(CodeInvalidRequest, "contents 必须是数组")
	}
	// contents 由调用方按需校验；这里只保证请求体的粗结构（空对象=纯文本提示由
	// 上游决定，本函数不猜意图，避免误拒客户端请求）。
	for i := range req.Contents {
		parts := bytes.TrimSpace(req.Contents[i].Parts)
		if len(parts) == 0 {
			continue
		}
		if parts[0] != '[' {
			return invalid(CodeInvalidRequest, "contents[%d].parts 必须是数组", i)
		}
	}
	return nil
}

// isJSONObject 判断 body 是合法 JSON 对象；用于区分 invalid_json 与 invalid_request。
func isJSONObject(body []byte) bool {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	return json.Valid(trimmed)
}

// validContentShape 判断 content 是字符串、数组或 null 之一。
func validContentShape(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[0] {
	case '"', '[':
		return true
	case 'n':
		return bytes.Equal(trimmed, []byte("null"))
	default:
		return false
	}
}
