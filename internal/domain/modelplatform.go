package domain

import "strings"

// 请求日志的「模型平台」：按公开模型名归类的厂商家族，用于日志筛选。
//
// 它与接入类型 sites.platform（sub2api/new-api）和上游协议 protocol 无关，
// 也不参与路由、价格或账本口径；只作只读展示维度，因此历史记录无需迁移。
const (
	ModelPlatformDeepSeek = "deepseek"
	ModelPlatformKimi     = "kimi"
	ModelPlatformGemini   = "gemini"
	ModelPlatformOpenAI   = "openai"
	ModelPlatformClaude   = "claude"
	ModelPlatformQwen     = "qwen"
	ModelPlatformGLM      = "glm"
	ModelPlatformGrok     = "grok"
	ModelPlatformMistral  = "mistral"
	ModelPlatformLlama    = "llama"
	ModelPlatformDoubao   = "doubao"
	ModelPlatformMiniMax  = "minimax"
	ModelPlatformErnie    = "ernie"
	ModelPlatformHunyuan  = "hunyuan"
	ModelPlatformStep     = "step"
	ModelPlatformYi       = "yi"
	ModelPlatformBaichuan = "baichuan"
	ModelPlatformSpark    = "spark"
	ModelPlatformOther    = "other"
)

// KnownModelPlatforms 返回筛选器支持的模型平台（固定顺序，other 最后）。
func KnownModelPlatforms() []string {
	return []string{
		ModelPlatformDeepSeek,
		ModelPlatformKimi,
		ModelPlatformGemini,
		ModelPlatformOpenAI,
		ModelPlatformClaude,
		ModelPlatformQwen,
		ModelPlatformGLM,
		ModelPlatformGrok,
		ModelPlatformMistral,
		ModelPlatformLlama,
		ModelPlatformDoubao,
		ModelPlatformMiniMax,
		ModelPlatformErnie,
		ModelPlatformHunyuan,
		ModelPlatformStep,
		ModelPlatformYi,
		ModelPlatformBaichuan,
		ModelPlatformSpark,
		ModelPlatformOther,
	}
}

// IsModelPlatform 判断筛选值是否属于已知模型平台（大小写不敏感）。
func IsModelPlatform(raw string) bool {
	value := strings.ToLower(strings.TrimSpace(raw))
	for _, id := range KnownModelPlatforms() {
		if value == id {
			return true
		}
	}
	return false
}

// ModelPlatformFor 从公开模型名归类模型平台；空值或无法识别归入 other。
// 先取最后一个 `/` 后的模型段，兼容 openai/gpt-5、deepseek-ai/DeepSeek-V3 等带命名空间的名称。
func ModelPlatformFor(model string) string {
	name := NormalizeModelName(model)
	if name == "" {
		return ModelPlatformOther
	}
	if slash := strings.LastIndexByte(name, '/'); slash >= 0 && slash+1 < len(name) {
		name = name[slash+1:]
	}
	switch {
	case hasModelNamePrefix(name, "deepseek"):
		return ModelPlatformDeepSeek
	case hasModelNamePrefix(name, "kimi", "moonshot"):
		return ModelPlatformKimi
	case hasModelNamePrefix(name, "gemini", "gemma", "google", "palm"):
		return ModelPlatformGemini
	case hasModelNamePrefix(name, "openai", "gpt", "chatgpt", "o1", "o3", "o4", "codex", "text-embedding", "dall-e", "whisper", "tts", "sora"):
		return ModelPlatformOpenAI
	case hasModelNamePrefix(name, "claude", "anthropic"):
		return ModelPlatformClaude
	case hasModelNamePrefix(name, "qwen", "qwq", "tongyi"):
		return ModelPlatformQwen
	case hasModelNamePrefix(name, "glm", "chatglm", "zhipu", "codegeex"):
		return ModelPlatformGLM
	case hasModelNamePrefix(name, "grok", "xai"):
		return ModelPlatformGrok
	case hasModelNamePrefix(name, "mistral", "mixtral", "codestral", "magistral", "devstral", "pixtral"):
		return ModelPlatformMistral
	case hasModelNamePrefix(name, "llama", "meta-llama", "codellama"):
		return ModelPlatformLlama
	case hasModelNamePrefix(name, "doubao", "seed-oss", "seed-1", "seed-2"):
		return ModelPlatformDoubao
	case hasModelNamePrefix(name, "minimax", "abab"):
		return ModelPlatformMiniMax
	case hasModelNamePrefix(name, "ernie", "wenxin"):
		return ModelPlatformErnie
	case hasModelNamePrefix(name, "hunyuan"):
		return ModelPlatformHunyuan
	case hasModelNamePrefix(name, "step-", "stepfun"):
		return ModelPlatformStep
	case hasModelNamePrefix(name, "yi-"):
		return ModelPlatformYi
	case hasModelNamePrefix(name, "baichuan"):
		return ModelPlatformBaichuan
	case hasModelNamePrefix(name, "spark", "xinghuo"):
		return ModelPlatformSpark
	default:
		return ModelPlatformOther
	}
}

func hasModelNamePrefix(name string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
