package modelpool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
)

// requestBytes re-encodes a decoded request body so a fake upstream can look for
// the challenge prompt without depending on the protocol shape.
func requestBytes(body map[string]json.RawMessage) []byte {
	raw, _ := json.Marshal(body)
	return raw
}

// challengeQuestionPattern matches the arithmetic question in a challenge
// prompt. The prompt is JSON encoded, but operands and the operator survive
// verbatim, and the few-shot answers ("A: 8") never contain "= ?", so the last
// match is always the question being asked.
var challengeQuestionPattern = regexp.MustCompile(`(\d+)\s*([+-])\s*(\d+)\s*=\s*\?`)

// challengeExpectedAnswer reports the number a fake upstream must print to pass
// the channel challenge, and whether this request is a challenge at all.
func challengeExpectedAnswer(body []byte) (string, bool) {
	if !bytes.Contains(body, []byte("ONLY the number")) {
		return "", false
	}
	matches := challengeQuestionPattern.FindAllSubmatch(body, -1)
	if len(matches) == 0 {
		return "0", true
	}
	last := matches[len(matches)-1]
	a, _ := strconv.Atoi(string(last[1]))
	b, _ := strconv.Atoi(string(last[3]))
	if string(last[2]) == "+" {
		return strconv.Itoa(a + b), true
	}
	if b > a {
		a, b = b, a
	}
	return strconv.Itoa(a - b), true
}

// writeChallengeStream answers a challenge with the minimal streaming reply of
// the given protocol. Every shape carries one text delta, one usage frame and a
// terminal frame, which is exactly what the probe records as evidence.
func writeChallengeStream(w http.ResponseWriter, protocol, answer string) {
	w.Header().Set("Content-Type", "text/event-stream")
	switch protocol {
	case "chat":
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", answer)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":64,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	case "messages":
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\"}\n\n")
		fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", answer)
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":64,\"output_tokens\":2}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	case "responses":
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"probe\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n")
		fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", answer)
		// The terminal frame has to be a complete response: the stream machine
		// decodes it to recover the finish reason and the usage.
		fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"probe\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}],\"usage\":{\"input_tokens\":64,\"output_tokens\":2}}}\n\n", answer)
	case "gemini":
		fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%q}]},\"finishReason\":\"STOP\"}]}\n\n", answer)
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[]}}],\"usageMetadata\":{\"promptTokenCount\":64,\"candidatesTokenCount\":2}}\n\n")
	}
}
