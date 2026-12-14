package protocol

import (
	"bytes"
	"encoding/json"

	"modelharbor/internal/domain"
)

// UsageSourceUpstream 标记"用量来自上游实报"（FR-RT-036）。
// 估算值一律不得写成本字段（FR-RT-033：不把估算 token 写成上游用量）。
const UsageSourceUpstream = "upstream_reported"

// usageWire 覆盖四个协议的 usage 字段命名：
// chat 用 prompt_tokens / completion_tokens，messages 与 responses 用
// input_tokens / output_tokens（MH-SPEC-06 §3.3 "usage 统计"）。
type usageWire struct {
	PromptTokens     *int64 `json:"prompt_tokens"`
	CompletionTokens *int64 `json:"completion_tokens"`
	TotalTokens      *int64 `json:"total_tokens"`
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
}

// geminiUsageWire 是 Gemini 的 usageMetadata（FR-RT-036 的 gemini 映射）。
type geminiUsageWire struct {
	PromptTokenCount     *int64 `json:"promptTokenCount"`
	CandidatesTokenCount *int64 `json:"candidatesTokenCount"`
	TotalTokenCount      *int64 `json:"totalTokenCount"`
}

// UsageFromResponse 从非流式响应提取 usage（FR-RT-036）；没有 usage 返回 nil。
//
// 未知不等于 0：缺字段就留 nil，由结算方保留预留（FR-RT-028），
// 绝不补 0 当作"免费"。
func UsageFromResponse(kind Kind, body []byte) *domain.Usage {
	switch kind {
	case KindChat, KindMessages, KindResponses:
		var env struct {
			Usage *usageWire `json:"usage"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			return nil
		}
		return usageFromWire(env.Usage)
	case KindGemini:
		var env struct {
			UsageMetadata *geminiUsageWire `json:"usageMetadata"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			return nil
		}
		return usageFromGemini(env.UsageMetadata)
	default:
		return nil
	}
}

// sseUsageEnvelope 覆盖四个协议的 usage 落点：
//   - chat:      顶层 usage（stream_options.include_usage 的最终块）
//   - messages:  message_start 的 message.usage / message_delta 的顶层 usage
//   - responses: response.completed 的 response.usage
//   - gemini:    每个 chunk 的 usageMetadata
type sseUsageEnvelope struct {
	Usage         *usageWire       `json:"usage"`
	UsageMetadata *geminiUsageWire `json:"usageMetadata"`
	Message       *struct {
		Usage *usageWire `json:"usage"`
	} `json:"message"`
	Response *struct {
		Usage *usageWire `json:"usage"`
	} `json:"response"`
}

// UsageFromSSE 从单条 SSE 事件提取用量（FR-RT-036）。
//
// 调用方式：每收到一条 SSE 事件调用一次（传整块事件或只传 data 后的 JSON 都行，
// 本函数会剥掉 event:/id:/retry: 行与多行 data 前缀）。返回 nil 表示该事件不含用量。
//
// 语义：返回事件里**当前上报值**，不是累加值。messages 的 message_start 给
// input_tokens、message_delta 给（累计的）output_tokens，调用方应按"后到覆盖"
// 合并，不要相加。
func UsageFromSSE(kind Kind, data []byte) *domain.Usage {
	payload := sseDataPayload(data)
	if len(payload) == 0 {
		return nil
	}
	if kind == KindGemini {
		var env struct {
			UsageMetadata *geminiUsageWire `json:"usageMetadata"`
		}
		if err := json.Unmarshal(payload, &env); err != nil {
			return nil
		}
		return usageFromGemini(env.UsageMetadata)
	}
	var env sseUsageEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil
	}
	switch kind {
	case KindMessages:
		// message_start 把 usage 放在 message 里；message_delta 放在事件顶层。
		if env.Message != nil && env.Message.Usage != nil {
			return usageFromWire(env.Message.Usage)
		}
		return usageFromWire(env.Usage)
	case KindResponses:
		// response.completed / response.incomplete 把 usage 放在 response 里。
		if env.Response != nil && env.Response.Usage != nil {
			return usageFromWire(env.Response.Usage)
		}
		return usageFromWire(env.Usage)
	default:
		return usageFromWire(env.Usage)
	}
}

// usageFromWire 归一化 prompt/completion：chat 用 prompt_tokens，其余协议用
// input_tokens；两者同时出现时以 prompt_tokens 为准（chat 口径）。
func usageFromWire(w *usageWire) *domain.Usage {
	if w == nil {
		return nil
	}
	prompt := firstNonNil(w.PromptTokens, w.InputTokens)
	completion := firstNonNil(w.CompletionTokens, w.OutputTokens)
	if prompt == nil && completion == nil && w.TotalTokens == nil {
		return nil
	}
	return &domain.Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      w.TotalTokens,
		Source:           UsageSourceUpstream,
	}
}

func usageFromGemini(w *geminiUsageWire) *domain.Usage {
	if w == nil {
		return nil
	}
	if w.PromptTokenCount == nil && w.CandidatesTokenCount == nil && w.TotalTokenCount == nil {
		return nil
	}
	return &domain.Usage{
		PromptTokens:     w.PromptTokenCount,
		CompletionTokens: w.CandidatesTokenCount,
		TotalTokens:      w.TotalTokenCount,
		Source:           UsageSourceUpstream,
	}
}

func firstNonNil(values ...*int64) *int64 {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// sseDataPayload 从一条 SSE 事件里取出 data 负载：
//   - 已经是裸 JSON（以 { 开头）时直接返回，方便调用方只截到 data 内容；
//   - 否则按行读取，跳过 event:/id:/retry:/注释行，拼接多行 data。
func sseDataPayload(data []byte) []byte {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' {
		return trimmed
	}
	var dataLines [][]byte
	for _, rawLine := range bytes.Split(trimmed, []byte("\n")) {
		line := bytes.TrimRight(rawLine, "\r")
		field, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			continue
		}
		if string(bytes.TrimSpace(field)) != "data" {
			continue
		}
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
		dataLines = append(dataLines, value)
	}
	if len(dataLines) == 0 {
		return nil
	}
	return bytes.TrimSpace(bytes.Join(dataLines, []byte("\n")))
}
