package protocol

import "encoding/json"

// 预占估算（FR-RT-033 / FR-RT-038、FR-PROTO-036）：
// 没有可靠 tokenizer，只能按请求体尺寸做有上限的保守估计，且**绝不**把它写成上游用量。
const (
	// EstimateBytesPerToken 是保守的字节/token 比（偏小 → token 偏多 → 预留偏大）。
	EstimateBytesPerToken = 4
	// EstimateFixedOverheadTokens 是结构开销（JSON 键、角色标记等）的保守余量。
	EstimateFixedOverheadTokens = 64
	// DefaultOutputLimit 是客户端未给输出上限时的默认预留（4096，FR-PROTO-036）。
	DefaultOutputLimit = 4096
)

// EstimateInputTokens 以"请求体字节 / 4 + 64"保守估计输入 token（FR-RT-033/038）。
//
// kind 参数保留在签名里，是为了将来按协议区分图片/工具等体量差异时不再改调用点；
// 当前四个协议使用同一口径。
func EstimateInputTokens(kind Kind, body []byte) int64 {
	return int64(len(body))/EstimateBytesPerToken + EstimateFixedOverheadTokens
}

// OutputLimit 读取客户端声明的输出上限（FR-PROTO-036）：
//   - chat:       max_tokens，兼容新客户端的 max_completion_tokens
//   - messages:   max_tokens
//   - responses:  max_output_tokens
//   - gemini:     generationConfig.maxOutputTokens
//
// 缺省、非正整数或解析失败一律回 DefaultOutputLimit（4096），避免把"未声明"
// 当成 0 输出而低估费用。
func OutputLimit(kind Kind, body []byte) int64 {
	limit := int64(0)
	switch kind {
	case KindChat:
		var req struct {
			MaxTokens           *int64 `json:"max_tokens"`
			MaxCompletionTokens *int64 `json:"max_completion_tokens"`
		}
		if err := json.Unmarshal(body, &req); err == nil {
			limit = firstPositive(req.MaxTokens, req.MaxCompletionTokens)
		}
	case KindMessages:
		var req struct {
			MaxTokens *int64 `json:"max_tokens"`
		}
		if err := json.Unmarshal(body, &req); err == nil {
			limit = firstPositive(req.MaxTokens)
		}
	case KindResponses:
		var req struct {
			MaxOutputTokens *int64 `json:"max_output_tokens"`
		}
		if err := json.Unmarshal(body, &req); err == nil {
			limit = firstPositive(req.MaxOutputTokens)
		}
	case KindGemini:
		var req struct {
			GenerationConfig *struct {
				MaxOutputTokens *int64 `json:"maxOutputTokens"`
			} `json:"generationConfig"`
		}
		if err := json.Unmarshal(body, &req); err == nil && req.GenerationConfig != nil {
			limit = firstPositive(req.GenerationConfig.MaxOutputTokens)
		}
	}
	if limit <= 0 {
		return DefaultOutputLimit
	}
	return limit
}

// firstPositive 返回第一个 > 0 的候选值；都没有则 0。
func firstPositive(values ...*int64) int64 {
	for _, v := range values {
		if v != nil && *v > 0 {
			return *v
		}
	}
	return 0
}
