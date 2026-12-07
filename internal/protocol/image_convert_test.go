package protocol

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// convertMedia runs one conversion and returns the result as JSON, which is the
// shape the upstream receives.
func convertMedia(t *testing.T, from, to, body string) gjson.Result {
	t.Helper()
	payload := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	out, err := ConvertRequest(from, to, payload)
	require.NoError(t, err, "conversion %s → %s failed: %s", from, to, body)
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	return gjson.ParseBytes(raw)
}

const (
	chatDataURL = `data:image/png;base64,QUJD`
	chatImage   = `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"` + chatDataURL + `"}}]}]}`
)

// Chat image_url and Messages image{source} are the same thing in two envelopes:
// a data URL becomes media_type + data, a remote URL stays a url source.
func TestImageConvertsBetweenChatAndMessages(t *testing.T) {
	out := convertMedia(t, "chat", "messages", chatImage)
	blocks := out.Get("messages.0.content").Array()
	require.Len(t, blocks, 2, out.Raw)
	require.EqualValues(t, "text", blocks[0].Get("type").String())
	require.EqualValues(t, "what is this", blocks[0].Get("text").String())
	require.EqualValues(t, "image", blocks[1].Get("type").String())
	require.EqualValues(t, "base64", blocks[1].Get("source.type").String())
	require.EqualValues(t, "image/png", blocks[1].Get("source.media_type").String())
	require.EqualValues(t, "QUJD", blocks[1].Get("source.data").String())

	// The reverse direction reassembles the same data URL.
	back := convertMedia(t, "messages", "chat", out.Raw)
	parts := back.Get("messages.0.content").Array()
	require.Len(t, parts, 2, back.Raw)
	require.EqualValues(t, "image_url", parts[1].Get("type").String())
	require.EqualValues(t, chatDataURL, parts[1].Get("image_url.url").String())

	remote := `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}]}`
	out = convertMedia(t, "chat", "messages", remote)
	require.EqualValues(t, "url", out.Get("messages.0.content.0.source.type").String())
	require.EqualValues(t, "https://x.test/a.png", out.Get("messages.0.content.0.source.url").String())
	back = convertMedia(t, "messages", "chat", out.Raw)
	require.EqualValues(t, "https://x.test/a.png", back.Get("messages.0.content.0.image_url.url").String())
}

// Gemini carries inline bytes only, so a base64 image maps onto inlineData and
// comes back as a data URL.
func TestImageConvertsBetweenChatAndGemini(t *testing.T) {
	out := convertMedia(t, "chat", "gemini", chatImage)
	parts := out.Get("contents.0.parts").Array()
	require.Len(t, parts, 2, out.Raw)
	require.EqualValues(t, "what is this", parts[0].Get("text").String())
	require.EqualValues(t, "image/png", parts[1].Get("inlineData.mimeType").String())
	require.EqualValues(t, "QUJD", parts[1].Get("inlineData.data").String())

	back := convertMedia(t, "gemini", "chat", out.Raw)
	require.EqualValues(t, chatDataURL, back.Get("messages.0.content.1.image_url.url").String())

	// A Gemini document reference has no neutral form and must not be dropped.
	files := `{"contents":[{"role":"user","parts":[{"text":"what"},{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x.pdf"}}]}]}`
	_, err := ConvertRequest("gemini", "chat", map[string]json.RawMessage{"contents": json.RawMessage(`[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x.pdf"}}]}]`)})
	require.ErrorIs(t, err, ErrMediaConversionUnsupported, files)
}

// A Responses image is either a part of a message item or an input item of its
// own; both map onto a Chat image part.
func TestResponsesImageConvertsToChat(t *testing.T) {
	part := `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"what"},{"type":"input_image","image_url":"` + chatDataURL + `"}]}]}`
	out := convertMedia(t, "responses", "chat", part)
	require.EqualValues(t, "what", out.Get("messages.0.content.0.text").String())
	require.EqualValues(t, "image_url", out.Get("messages.0.content.1.type").String())
	require.EqualValues(t, chatDataURL, out.Get("messages.0.content.1.image_url.url").String())

	standalone := `{"model":"m","input":[{"type":"input_image","image_url":"https://x.test/a.png"}]}`
	out = convertMedia(t, "responses", "chat", standalone)
	require.EqualValues(t, "image_url", out.Get("messages.0.content.0.type").String())
	require.EqualValues(t, "https://x.test/a.png", out.Get("messages.0.content.0.image_url.url").String())

	// And Chat back to Responses keeps the same URL.
	forward := convertMedia(t, "chat", "responses", chatImage)
	require.EqualValues(t, "input_text", forward.Get("input.0.content.0.type").String())
	require.EqualValues(t, "input_image", forward.Get("input.0.content.1.type").String())
	require.EqualValues(t, chatDataURL, forward.Get("input.0.content.1.image_url").String())
}

// An image-only turn keeps its position: the text part is optional, the image is
// not silently merged into it.
func TestImageOnlyTurnSurvivesConversion(t *testing.T) {
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + chatDataURL + `"}}]}]}`
	out := convertMedia(t, "chat", "messages", body)
	blocks := out.Get("messages.0.content").Array()
	require.Len(t, blocks, 1, out.Raw)
	require.EqualValues(t, "image", blocks[0].Get("type").String())
}
