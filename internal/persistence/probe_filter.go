package persistence

import (
	"strings"

	"modelharbor/internal/domain"
)

// probeGroupExclusions lists group-name and platform fragments that never
// belong to a text chat probe. Image, video, audio, TTS, embedding, rerank and
// moderation groups are billed per item rather than per token, so probing them
// would spend real money outside the token accounting this gateway performs.
var probeGroupExclusions = []string{
	"画图", "绘图", "生图", "图片", "图像", "绘画", "作图", "文生图", "图生图", "视频", "音频", "语音", "音乐",
	"向量", "嵌入", "重排", "审核",
	"image", "img", "draw", "paint", "midjourney", "dall", "flux", "sdxl", "stable-diffusion", "imagen", "seedream",
	"video", "sora", "veo", "kling", "audio", "speech", "tts", "asr", "whisper",
	"embedding", "embed", "rerank", "moderation",
}

// probeModelExclusions are model-id fragments for non-text modalities. A group
// can be labelled generically ("综合分组") and still contain image, video, audio,
// embedding or rerank models; probing those spends per-item money outside token
// accounting. The catalog remains usable manually, only automatic probing is
// suppressed.
var probeModelExclusions = []string{
	"dall-e", "gpt-image", "image-1", "gpt-4o-image", "gemini-2.5-flash-image", "gemini-2.0-flash-image",
	"imagen", "seedream", "seedance", "sdxl", "stable-diffusion", "midjourney", "flux",
	"sora", "veo", "kling", "runway",
	"tts", "whisper", "speech", "audio", "transcribe", "realtime-audio",
	"text-embedding", "embedding", "embed-", "bge-", "gte-", "jina-embed",
	"rerank", "moderation",
}

// modelModalityClause returns a SQL predicate that rejects non-text model names.
// It uses the same word list as ProbeModelExcluded so the model-pool page and the
// probe scheduler can never disagree about what counts as a text model.
func modelModalityClause(column string) string {
	parts := make([]string, 0, len(probeModelExclusions))
	for _, word := range probeModelExclusions {
		escaped := strings.ReplaceAll(word, "'", "''")
		parts = append(parts, "instr(lower("+column+"),'"+escaped+"')=0")
	}
	return "(" + strings.Join(parts, " AND ") + ")"
}

// ProbeModelExcluded reports whether a discovered model id belongs to a
// non-text modality and therefore must not be auto-probed.
func ProbeModelExcluded(model string) (bool, string) {
	name := strings.ToLower(strings.TrimSpace(model))
	if name == "" {
		return true, "invalid_model"
	}
	for _, word := range probeModelExclusions {
		if strings.Contains(name, word) {
			return true, "non_text_model"
		}
	}
	return false, ""
}

// ProbeGroupExcluded reports whether a management group must be excluded from
// automatic discovery and paid probes, with a short machine-readable reason.
// Operators can still import the key and use it explicitly; only automatic
// probing is suppressed.
func ProbeGroupExcluded(group domain.ManagementGroup) (bool, string) {
	if group.Status != "" && group.Status != "active" {
		return true, "group_inactive"
	}
	name := strings.ToLower(strings.TrimSpace(group.Name))
	platform := strings.ToLower(strings.TrimSpace(group.Platform))
	for _, word := range probeGroupExclusions {
		if strings.Contains(name, word) || strings.Contains(platform, word) {
			return true, "non_text_group"
		}
	}
	return false, ""
}
