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
	"画图", "绘图", "生图", "图片", "文生图", "图生图", "视频", "音频", "语音", "音乐",
	"向量", "嵌入", "重排", "审核",
	"image", "img", "draw", "paint", "midjourney", "dall", "flux", "sdxl", "stable-diffusion",
	"video", "sora", "veo", "kling", "audio", "speech", "tts", "asr", "whisper",
	"embedding", "embed", "rerank", "moderation",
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
