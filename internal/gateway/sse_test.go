package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"modelharbor/internal/domain"
)

// A single very large event (whole tool-argument block, inline media) must pass:
// earlier caps truncated these streams at 1 MiB and later at 16 MiB.
func TestLargeStreamLineIsForwarded(t *testing.T) {
	big := strings.Repeat("a", 24<<20)
	wire := "data: " + `{"model":"actual","choices":[{"delta":{"content":"` + big + `"}}]}` + "\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":5}}\n\n" +
		"data: [DONE]\n\n"
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, wire)
	}, 1)
	body := `{"model":"public","max_tokens":30,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	res := invoke(e, key, "/v1/chat/completions", body)
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	detail := lastDetail(t, e)
	if detail.Request.Status != "succeeded" || detail.Request.ErrorCode != "" {
		t.Fatalf("large line rejected: %+v", detail.Request)
	}
	if detail.Attempts[0].Usage.Output == nil || *detail.Attempts[0].Usage.Output != 5 {
		t.Fatalf("usage lost: %+v", detail.Attempts[0].Usage)
	}
}

// The event budget is the real defense: many small lines without a blank
// separator must be refused instead of forwarded forever.
func TestOversizedEventIsRejectedWithFramingCode(t *testing.T) {
	previousBytes, previousLines := sseEventMaxBytes, sseEventMaxLines
	sseEventMaxBytes, sseEventMaxLines = 4096, defaultSSEEventMaxLines
	t.Cleanup(func() { sseEventMaxBytes, sseEventMaxLines = previousBytes, previousLines })

	var wire strings.Builder
	for i := 0; i < 200; i++ {
		wire.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n")
	}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, wire.String())
	}, 1)
	body := `{"model":"public","max_tokens":30,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	res := invoke(e, key, "/v1/chat/completions", body)
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d", res.Code)
	}
	detail := lastDetail(t, e)
	if detail.Request.ErrorCode != "upstream_stream_line_too_large" {
		t.Fatalf("code=%q status=%q", detail.Request.ErrorCode, detail.Request.Status)
	}
	if !strings.Contains(res.Body.String(), "upstream_stream_line_too_large") {
		t.Fatalf("client not told about framing limit: %s", res.Body.String())
	}
}

// Many events that each stay inside the budget must still stream normally.
func TestManySmallEventsStillStream(t *testing.T) {
	var wire strings.Builder
	for i := 0; i < 500; i++ {
		wire.WriteString(fmt.Sprintf("data: {\"model\":\"actual\",\"choices\":[{\"delta\":{\"content\":\"%d \"}}]}\n\n", i))
	}
	wire.WriteString("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7}}\n\n")
	wire.WriteString("data: [DONE]\n\n")
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, wire.String())
	}, 1)
	body := `{"model":"public","max_tokens":30,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	res := invoke(e, key, "/v1/chat/completions", body)
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d", res.Code)
	}
	detail := lastDetail(t, e)
	if detail.Request.Status != "succeeded" {
		t.Fatalf("many events failed: %+v", detail.Request)
	}
	var frames int
	for _, line := range strings.Split(res.Body.String(), "\n") {
		if strings.HasPrefix(line, "data: ") && !strings.Contains(line, "[DONE]") {
			frames++
		}
	}
	if frames < 500 {
		t.Fatalf("only %d frames forwarded", frames)
	}
}

func TestParseUsageMatchesParsedObject(t *testing.T) {
	raw := []byte(`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":10}}}`)
	fromBytes := ParseUsage(raw, "chat", domain.Usage{})
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	fromObject := parseUsageObject(object, "chat", domain.Usage{})
	if fromBytes.Input == nil || fromObject.Input == nil || *fromBytes.Input != *fromObject.Input {
		t.Fatalf("mismatch %+v %+v", fromBytes, fromObject)
	}
	if *fromBytes.Output != *fromObject.Output || *fromBytes.CacheRead != *fromObject.CacheRead {
		t.Fatalf("mismatch %+v %+v", fromBytes, fromObject)
	}
}
