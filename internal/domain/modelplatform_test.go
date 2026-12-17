package domain

import (
	"reflect"
	"testing"
)

func TestModelPlatformFor(t *testing.T) {
	cases := []struct {
		model string
		want  string
	}{
		{"DeepSeek-v4.1-flash", ModelPlatformDeepSeek},
		{"deepseek-ai/DeepSeek-V3", ModelPlatformDeepSeek},
		{"Kimi-K2-Instruct", ModelPlatformKimi},
		{"moonshotai/Kimi-K2", ModelPlatformKimi},
		{"moonshot-v1-128k", ModelPlatformKimi},
		{"gemini-2.5-pro", ModelPlatformGemini},
		{"models/gemini-2.5-flash", ModelPlatformGemini},
		{"google/gemma-3-27b", ModelPlatformGemini},
		{"gpt-5", ModelPlatformOpenAI},
		{"openai/gpt-4o-mini", ModelPlatformOpenAI},
		{"o3-mini", ModelPlatformOpenAI},
		{"o4-mini", ModelPlatformOpenAI},
		{"chatgpt-4o-latest", ModelPlatformOpenAI},
		{"claude-sonnet-4", ModelPlatformClaude},
		{"anthropic/claude-3.7-sonnet", ModelPlatformClaude},
		{"Qwen3-235B", ModelPlatformQwen},
		{"qwq-32b", ModelPlatformQwen},
		{"glm-4.5", ModelPlatformGLM},
		{"zhipu/glm-4-plus", ModelPlatformGLM},
		{"grok-4", ModelPlatformGrok},
		{"mistral-large-latest", ModelPlatformMistral},
		{"codestral-2501", ModelPlatformMistral},
		{"meta-llama/llama-4-maverick", ModelPlatformLlama},
		{"doubao-seed-1.6", ModelPlatformDoubao},
		{"minimax-m2", ModelPlatformMiniMax},
		{"ernie-4.5", ModelPlatformErnie},
		{"hunyuan-turbos", ModelPlatformHunyuan},
		{"step-2-16k", ModelPlatformStep},
		{"yi-large", ModelPlatformYi},
		{"baichuan4", ModelPlatformBaichuan},
		{"spark-max", ModelPlatformSpark},
		{"some-unknown-model", ModelPlatformOther},
		{"", ModelPlatformOther},
		{"   ", ModelPlatformOther},
	}
	for _, tc := range cases {
		if got := ModelPlatformFor(tc.model); got != tc.want {
			t.Errorf("ModelPlatformFor(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}

func TestKnownModelPlatforms(t *testing.T) {
	got := KnownModelPlatforms()
	want := []string{
		"deepseek", "kimi", "gemini", "openai", "claude", "qwen", "glm", "grok",
		"mistral", "llama", "doubao", "minimax", "ernie", "hunyuan", "step", "yi",
		"baichuan", "spark", "other",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("KnownModelPlatforms() = %v, want %v", got, want)
	}
	for _, id := range want {
		if !IsModelPlatform(id) || !IsModelPlatform(" "+id+" ") {
			t.Errorf("IsModelPlatform(%q) = false", id)
		}
	}
	for _, bad := range []string{"", "unknown", "deepseek-v4", "sub2api", "gemini-2.5-pro"} {
		if IsModelPlatform(bad) {
			t.Errorf("IsModelPlatform(%q) = true, want false", bad)
		}
	}
}
