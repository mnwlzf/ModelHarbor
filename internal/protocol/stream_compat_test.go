package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func frameJSON(t *testing.T, frame string) Obj {
	t.Helper()
	var data string
	for _, line := range strings.Split(frame, "\n") {
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	var event Obj
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		t.Fatalf("frame is not JSON: %q (%v)", frame, err)
	}
	return event
}

func TestMessagesStartCarriesUsageZeroCounters(t *testing.T) {
	stream := NewStream("chat", "messages", "m")
	frames, err := stream.Push(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) == 0 {
		t.Fatal("no frames")
	}
	var start Obj
	for _, frame := range frames {
		event := frameJSON(t, frame)
		if event["type"] == "message_start" {
			start = event
			break
		}
	}
	if start == nil {
		t.Fatalf("message_start missing: %v", frames)
	}
	message := object(start["message"])
	usage := object(message["usage"])
	if usage == nil {
		t.Fatalf("message_start.usage missing: %v", message)
	}
	for _, key := range []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		if _, ok := usage[key]; !ok {
			t.Fatalf("message_start.usage.%s missing: %v", key, usage)
		}
	}
	if number(usage["output_tokens"]) != 0 {
		t.Fatalf("message_start usage must start at zero: %v", usage)
	}
}

func TestResponsesStreamStartsWithCreatedAtAndInProgress(t *testing.T) {
	stream := NewStream("chat", "responses", "m")
	frames, err := stream.Push(`{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) < 2 {
		t.Fatalf("expected created + in_progress + delta, got %v", frames)
	}
	created := frameJSON(t, frames[0])
	inProgress := frameJSON(t, frames[1])
	if created["type"] != "response.created" || inProgress["type"] != "response.in_progress" {
		t.Fatalf("unexpected first events: %v %v", created, inProgress)
	}
	if _, ok := object(created["response"])["created_at"]; !ok {
		t.Fatalf("response.created missing created_at: %v", created)
	}
	if _, ok := object(inProgress["response"])["created_at"]; !ok {
		t.Fatalf("response.in_progress missing created_at: %v", inProgress)
	}
}

func TestEncodeResponsesCarriesCreatedAt(t *testing.T) {
	encoded, err := EncodeResponse("responses", Response{ID: "r1", Model: "m", Text: "hi", Finish: "stop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := encoded["created_at"]; !ok {
		t.Fatalf("response missing created_at: %v", encoded)
	}
}
