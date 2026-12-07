package gateway

import (
	"strings"

	"github.com/tidwall/gjson"
)

// Inline image limits for one downstream request.
//
// The 32 MiB body cap bounds the wire, not what the upstream has to ingest: a
// body well inside it can still carry eight full-resolution images, and a vision
// model pays for every one of them. These two limits are request-shape limits,
// so exceeding one is the caller's answer (`media_too_large`) and never a
// capability verdict about the model or the channel.
const (
	maxRequestImages    = 8
	maxImageBase64Bytes = 16 << 20
)

// imagePayloadBytes measures one inline image. A data URL is quoted in full, so
// its base64 payload is what the upstream must decode; a remote URL costs the
// upstream a fetch, not bytes in this request.
func imagePayloadBytes(url string) int64 {
	if !strings.HasPrefix(strings.ToLower(url), "data:") {
		return 0
	}
	if comma := strings.IndexByte(url, ','); comma >= 0 {
		return int64(len(url) - comma - 1)
	}
	return int64(len(url))
}

// chatImageURL reads the payload of a Chat/Responses image part. Chat documents
// `image_url` as an object, Responses as a plain string, and some clients send
// either shape to either endpoint; both spellings resolve to the same URL.
func chatImageURL(block gjson.Result) string {
	value := block.Get("image_url")
	if value.IsObject() {
		return value.Get("url").String()
	}
	return value.String()
}

// messagesImageURL renders a Messages `image` block as the URL the other
// dialects use: base64 sources become a data URL, url sources stay as they are.
func messagesImageURL(source gjson.Result) string {
	switch source.Get("type").String() {
	case "base64":
		media := source.Get("media_type").String()
		if media == "" {
			return source.Get("data").String()
		}
		return "data:" + media + ";base64," + source.Get("data").String()
	case "url":
		return source.Get("url").String()
	}
	return ""
}

// geminiInlineImage reads a Gemini `inlineData` / `inline_data` part. Both
// protojson spellings are documented, and a native passthrough forwards
// whichever the client sent.
func geminiInlineImage(part gjson.Result) (string, bool) {
	for _, key := range []string{"inlineData", "inline_data"} {
		inline := part.Get(key)
		if !inline.Exists() || !inline.IsObject() {
			continue
		}
		data := inline.Get("data").String()
		mime := inline.Get("mimeType").String()
		if mime == "" {
			mime = inline.Get("mime_type").String()
		}
		return "data:" + mime + ";base64," + data, true
	}
	return "", false
}

// geminiFileDataImage reports a Gemini `fileData` part that names an image. Only
// the mime type can tell an image from a document reference, and a missing one
// is not treated as an image: the request then keeps the generic input-media
// path instead of consuming an image slot it may not be.
func geminiFileDataImage(part gjson.Result) bool {
	for _, key := range []string{"fileData", "file_data"} {
		file := part.Get(key)
		if !file.Exists() || !file.IsObject() {
			continue
		}
		mime := file.Get("mimeType").String()
		if mime == "" {
			mime = file.Get("mime_type").String()
		}
		return strings.HasPrefix(strings.ToLower(mime), "image/")
	}
	return false
}

// inlineImageUsage counts the inline images one request carries and sums their
// base64 bytes, reading only the documented media positions of each dialect.
// Tool schemas, user text and tool results are never scanned.
func inlineImageUsage(protocol string, body gjson.Result) (count int, bytes int64) {
	add := func(url string) {
		count++
		bytes += imagePayloadBytes(url)
	}
	switch protocol {
	case "chat", "messages":
		for _, message := range body.Get("messages").Array() {
			for _, block := range message.Get("content").Array() {
				switch block.Get("type").String() {
				case "image_url", "input_image":
					add(chatImageURL(block))
				case "image":
					add(messagesImageURL(block.Get("source")))
				}
			}
		}
	case "responses":
		// A media part is either an input item of its own or a block inside a
		// message item, exactly like the requirement detector reads it.
		scanItem := func(item gjson.Result) {
			if item.Get("type").String() == "input_image" {
				add(chatImageURL(item))
			}
			for _, block := range item.Get("content").Array() {
				if block.Get("type").String() == "input_image" {
					add(chatImageURL(block))
				}
			}
		}
		for _, item := range body.Get("input").Array() {
			scanItem(item)
		}
	case "gemini":
		for _, content := range body.Get("contents").Array() {
			for _, part := range content.Get("parts").Array() {
				if url, ok := geminiInlineImage(part); ok {
					add(url)
					continue
				}
				if geminiFileDataImage(part) {
					add("")
				}
			}
		}
	}
	return count, bytes
}
