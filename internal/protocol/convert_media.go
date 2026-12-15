package protocol

import "strings"

// 媒体转换辅助（FR-PROTO-021 / FR-PROTO-022 / plan-m3 §2.2）：
//
// 跨协议只承载"内联 data-URL（base64）图片"：chat image_url、messages image(base64 source)、
// responses input_image、gemini inlineData 之间互转。外链 URL、非 data URL、文件引用、
// 音频/视频/文档等一律拒绝为 media_unsupported（Media=true），绝不在协议间悄悄丢弃或代取。

// cvMediaTypes 是没有规范形态、且属于媒体/文件类的 content block 类型（按 media_unsupported 拒绝）。
// image_url / input_image / inlineData 由各自协议分支显式处理，不依赖此表；
// 裸 "image"（messages 响应块、responses 输出项等）也按媒体拒绝。
var cvMediaTypes = map[string]bool{
	"image":        true,
	"image_url":    true,
	"input_image":  true,
	"document":     true,
	"file":         true,
	"input_file":   true,
	"file_data":    true,
	"audio":        true,
	"input_audio":  true,
	"output_audio": true,
	"video":        true,
	"input_video":  true,
}

// cvSplitDataURL 把 base64 data URL 拆成媒体类型与负载。
// 非 data URL、非 base64、缺媒体类型或空负载都返回 false（调用方按 media_unsupported 拒绝）。
func cvSplitDataURL(url string) (mime, data string, ok bool) {
	if !strings.HasPrefix(strings.ToLower(url), "data:") {
		return "", "", false
	}
	comma := strings.IndexByte(url, ',')
	if comma < 0 {
		return "", "", false
	}
	header, payload := url[len("data:"):comma], url[comma+1:]
	semicolon := strings.IndexByte(header, ';')
	if semicolon <= 0 {
		return "", "", false
	}
	if !strings.Contains(strings.ToLower(header[semicolon+1:]), "base64") {
		return "", "", false
	}
	mime = strings.TrimSpace(header[:semicolon])
	if mime == "" || payload == "" {
		return "", "", false
	}
	return mime, payload, true
}

// cvDataURL 组装 base64 data URL。
func cvDataURL(mime, data string) string { return "data:" + mime + ";base64," + data }

// cvImageURL 校验规范形态图片必须是 base64 data URL 并返回原 URL；
// 用于 chat / responses 目标（它们都直接放 data URL），非 data URL 以 media_unsupported 拒绝。
func cvImageURL(d cvDir, img cvImage) (string, error) {
	if _, _, ok := cvSplitDataURL(img.URL); !ok {
		return "", d.mediaUnsupported("only inline base64 data URLs can be converted")
	}
	return img.URL, nil
}

// cvChatImageURL 读取 chat `image_url` 字段（字符串或 {"url": "..."} 对象）并校验为 data URL。
// 对象里的其它字段（如 detail）没有跨协议等价物，按 unsupported_semantics 拒绝。
func cvChatImageURL(d cvDir, raw any) (string, error) {
	var url string
	switch v := raw.(type) {
	case string:
		url = v
	case map[string]any:
		if bad := cvUnknownField(v, "url"); bad != "" {
			return "", d.unsupported("image_url field cannot be translated: " + bad)
		}
		s, ok := cvAsString(v["url"])
		if !ok || s == "" {
			return "", d.invalidRequest("image_url.url must be a non-empty string")
		}
		url = s
	default:
		return "", d.invalidRequest("image_url must be a string or object")
	}
	if url == "" {
		return "", d.invalidRequest("image part must carry a url")
	}
	if _, _, ok := cvSplitDataURL(url); !ok {
		return "", d.mediaUnsupported("only inline base64 data URLs can be converted")
	}
	return url, nil
}

// cvMessagesImageURL 读取 messages `image` 块的 source：
//   - type=base64 → data URL；
//   - type=url → 仅接受 data URL，外链一律 media_unsupported；
//   - 其它 source 类型 → media_unsupported。
func cvMessagesImageURL(d cvDir, source any) (string, error) {
	src, ok := cvAsMap(source)
	if !ok {
		return "", d.invalidRequest("image block requires a source object")
	}
	// 先按 source 类型分档：base64/url 是图片；file/其它引用是媒体不可转换；
	// 只有 base64/url 才继续检查未知字段（例如 cache_control 或 file_id 混入）。
	typ, _ := cvAsString(src["type"])
	switch typ {
	case "base64", "url":
	case "":
		return "", d.invalidRequest("messages image source requires a type")
	default:
		return "", d.mediaUnsupported("unsupported messages image source type")
	}
	if bad := cvUnknownField(src, "type", "media_type", "data", "url"); bad != "" {
		return "", d.unsupported("image source field cannot be translated: " + bad)
	}
	switch typ {
	case "base64":
		mime, _ := cvAsString(src["media_type"])
		data, _ := cvAsString(src["data"])
		if mime == "" || data == "" {
			return "", d.invalidRequest("messages base64 image requires media_type and data")
		}
		return cvDataURL(mime, data), nil
	case "url":
		url, _ := cvAsString(src["url"])
		if url == "" {
			return "", d.invalidRequest("messages image url source requires url")
		}
		if _, _, ok := cvSplitDataURL(url); !ok {
			return "", d.mediaUnsupported("remote image URLs cannot be converted")
		}
		return url, nil
	}
	return "", d.mediaUnsupported("unsupported messages image source type")
}

// cvResponsesImagePart 读取 responses 的 input_image 字段：
// image_url 可以是字符串或 {"url"} 对象；file_id（上游文件引用）按 media_unsupported 拒绝，
// detail 等无法跨协议表达的字段按 unsupported_semantics 拒绝。
func cvResponsesImagePart(d cvDir, part map[string]any) (string, error) {
	if part["file_id"] != nil {
		return "", d.mediaUnsupported("response file references cannot be converted")
	}
	if bad := cvUnknownField(part, "type", "image_url", "file_id"); bad != "" {
		return "", d.unsupported("input_image field cannot be translated: " + bad)
	}
	return cvChatImageURL(d, part["image_url"])
}

// cvGeminiInlineImage 读取 gemini inlineData / inline_data（两种 proto JSON 拼写）；
// 返回 data URL。未知字段或缺失 mime/data 时返回错误。
func cvGeminiInlineImage(d cvDir, part map[string]any) (string, error) {
	var (
		inline map[string]any
		ok     bool
	)
	for _, key := range []string{"inlineData", "inline_data"} {
		v, exists := part[key]
		if !exists || v == nil {
			continue
		}
		inline, ok = cvAsMap(v)
		if !ok {
			return "", d.invalidRequest("Gemini inlineData must be an object")
		}
		break
	}
	if inline == nil {
		return "", d.invalidRequest("Gemini inlineData is required")
	}
	if bad := cvUnknownField(inline, "mimeType", "mime_type", "data"); bad != "" {
		return "", d.unsupported("inlineData field cannot be translated: " + bad)
	}
	mime, _ := cvAsString(inline["mimeType"])
	if mime == "" {
		mime, _ = cvAsString(inline["mime_type"])
	}
	data, _ := cvAsString(inline["data"])
	if mime == "" || data == "" {
		return "", d.invalidRequest("Gemini inlineData requires mimeType and data")
	}
	return cvDataURL(mime, data), nil
}
