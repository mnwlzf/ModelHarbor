package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsServerToolType(t *testing.T) {
	for _, name := range []string{"web_search", "web_search_preview", "web_search_20250305", "google_search", "deepseek_web_search", "deepseek_read_url"} {
		if !IsServerToolType(name) {
			t.Fatalf("%s not recognized", name)
		}
	}
	for _, name := range []string{"function", "custom", "", "unknown_tool"} {
		if IsServerToolType(name) {
			t.Fatalf("%s wrongly recognized", name)
		}
	}
}

func TestPassbackRequiredByVendor(t *testing.T) {
	for _, model := range []string{"deepseek-v4-pro", "kimi-k2", "glm-5", "gpt-6.1-sol", ""} {
		if !PassbackRequired(model) {
			t.Fatalf("%s should require stripping", model)
		}
	}
	// Anthropic first-party, proxy aliases and Bedrock/Vertex regional IDs all
	// carry signatures that must survive a replay.
	for _, model := range []string{
		"claude-sonnet-4-6", "Claude-Opus-5",
		"anthropic/claude-sonnet-4-5", "anthropic.claude-sonnet-4-5",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0",
		"eu.anthropic.claude-3-7-sonnet-20250219-v1:0",
		"apac.anthropic.claude-3-5-haiku-20241022-v1:0",
	} {
		if PassbackRequired(model) {
			t.Fatalf("%s must keep provider blocks", model)
		}
	}
	// OpenAI Responses-native models keep their own web_search_call items.
	for _, model := range []string{"gpt-5", "gpt-5.6", "o3", "o3-mini", "o4-mini"} {
		if PassbackRequired(model) {
			t.Fatalf("%s must keep native Responses search items", model)
		}
	}
	// The gpt-4o/gpt-4.1 families, the chatgpt-* aliases, the codex-* endpoints,
	// namespaced openai/* ids and the Vertex publisher path for Claude are all
	// Responses/Anthropic-native: they accept their own hosted-tool items.
	for _, model := range []string{
		"gpt-4o", "gpt-4o-mini", "gpt-4.1", "gpt-4.1-nano",
		"chatgpt-4o-latest", "codex-mini-latest", "openai/gpt-4o",
		"publishers/anthropic/models/claude-sonnet-4@20250514",
		"publishers/anthropic/models/claude-3-5-sonnet-v2@20241022",
		// Vertex also serves the same models under the fully qualified path. The
		// prefix match used to miss it, so its signed blocks were stripped.
		"projects/my-project/locations/us-central1/publishers/anthropic/models/claude-sonnet-4@20250514",
	} {
		if PassbackRequired(model) {
			t.Fatalf("%s must keep its own provider blocks", model)
		}
	}
}

// A stripped message decides its own placeholder. Once one message was stripped,
// the shared flag made every later message with an empty `content: []` gain a
// "[provider search results omitted]" text block it never had.
func TestStripServerToolHistoryPlaceholderIsPerMessage(t *testing.T) {
	payload := map[string]json.RawMessage{
		"messages": json.RawMessage(`[
			{"role":"assistant","content":[{"type":"server_tool_use","id":"x","name":"web_search","input":{}}]},
			{"role":"user","content":[]},
			{"role":"assistant","content":[]},
			{"role":"assistant","content":[{"type":"web_fetch_tool_result","tool_use_id":"t","content":{}}]}
		]`),
	}
	changed, err := StripServerToolHistory(payload, "messages", "glm-5")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(payload["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	// Messages 0 and 3 lost their only block, so each needs its own placeholder.
	for _, i := range []int{0, 3} {
		var blocks []map[string]any
		if err := json.Unmarshal(messages[i]["content"], &blocks); err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 1 || blocks[0]["type"] != "text" {
			t.Fatalf("message %d lost its placeholder: %+v", i, blocks)
		}
	}
	// Messages 1 and 2 were empty to begin with and must stay empty.
	for _, i := range []int{1, 2} {
		var blocks []map[string]any
		if err := json.Unmarshal(messages[i]["content"], &blocks); err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 0 {
			t.Fatalf("message %d gained a placeholder it never had: %+v", i, blocks)
		}
	}
}

// P1-9: a native Responses model's web_search_call item must not be stripped
// from replayed input, while an Anthropic-compatible third party still needs it
// removed. Bedrock/Vertex Claude keeps its signed search result block.
func TestStripServerToolHistoryKeepsNativeSearchByModelFamily(t *testing.T) {
	responses := func() map[string]json.RawMessage {
		return map[string]json.RawMessage{"input": json.RawMessage(`[{"role":"user","content":"hi"},{"type":"web_search_call","id":"ws_1"}]`)}
	}
	for _, model := range []string{"gpt-5", "o3-mini"} {
		payload := responses()
		changed, err := StripServerToolHistory(payload, "responses", model)
		if err != nil || changed {
			t.Fatalf("%s: native search item stripped: changed=%v err=%v", model, changed, err)
		}
	}
	payload := responses()
	if changed, err := StripServerToolHistory(payload, "responses", "deepseek-v4-pro"); err != nil || !changed {
		t.Fatalf("compatible upstream kept search item: changed=%v err=%v", changed, err)
	}

	bedrock := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"assistant","content":[{"type":"web_search_tool_result","tool_use_id":"t","content":[],"signature":"sig"}]}]`)}
	for _, model := range []string{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "eu.anthropic.claude-3-7-sonnet-20250219-v1:0"} {
		payload := bedrock
		changed, err := StripServerToolHistory(payload, "messages", model)
		if err != nil || changed {
			t.Fatalf("%s: signed search block stripped: changed=%v err=%v", model, changed, err)
		}
	}
}

func TestStripServerToolHistoryMessages(t *testing.T) {
	payload := map[string]json.RawMessage{
		"messages": json.RawMessage(`[
			{"role":"user","content":"今天天气"},
			{"role":"assistant","content":[
				{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"天气"}},
				{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]},
				{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_2","content":{"type":"web_fetch_result"},"signature":"abc"},
				{"type":"text","text":"多云"}
			]},
			{"role":"user","content":"谢谢"}
		]`),
	}
	changed, err := StripServerToolHistory(payload, "messages", "deepseek-v4-pro")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(payload["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	var blocks []map[string]any
	if err := json.Unmarshal(messages[1]["content"], &blocks); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0]["type"] != "text" || blocks[0]["text"] != "多云" {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}
}

func TestStripServerToolHistoryKeepsAnthropicBlocks(t *testing.T) {
	original := `[{"role":"assistant","content":[{"type":"web_fetch_tool_result","tool_use_id":"t","signature":"sig"}]}]`
	payload := map[string]json.RawMessage{"messages": json.RawMessage(original)}
	changed, err := StripServerToolHistory(payload, "messages", "claude-sonnet-4-6")
	if err != nil || changed {
		t.Fatalf("anthropic blocks must be kept: changed=%v err=%v", changed, err)
	}
	if string(payload["messages"]) != original {
		t.Fatal("payload mutated for anthropic model")
	}
}

func TestStripServerToolHistoryInsertsPlaceholder(t *testing.T) {
	payload := map[string]json.RawMessage{
		"messages": json.RawMessage(`[{"role":"assistant","content":[{"type":"server_tool_use","id":"x","name":"web_search","input":{}}]}]`),
	}
	if changed, err := StripServerToolHistory(payload, "messages", "glm-5"); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(payload["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	var blocks []map[string]any
	if err := json.Unmarshal(messages[0]["content"], &blocks); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0]["type"] != "text" {
		t.Fatalf("placeholder missing: %+v", blocks)
	}
}

func TestStripServerToolHistoryResponsesInput(t *testing.T) {
	payload := map[string]json.RawMessage{
		"input": json.RawMessage(`[{"role":"user","content":"hi"},{"type":"web_search_call","id":"ws_1"},{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"}]`),
	}
	if changed, err := StripServerToolHistory(payload, "responses", "deepseek-v4-pro"); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	var items []map[string]any
	if err := json.Unmarshal(payload["input"], &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[1]["type"] != "function_call" {
		t.Fatalf("unexpected items: %+v", items)
	}
}

// A replayed input made only of provider tool blocks used to be returned
// unchanged, so the upstream received the very blocks this function removes and
// rejected the whole conversation. It degrades to a placeholder instead.
func TestStripServerToolHistoryResponsesAllStrippedKeepsPlaceholder(t *testing.T) {
	payload := map[string]json.RawMessage{
		"input": json.RawMessage(`[{"type":"web_search_call","id":"ws_1"}]`),
	}
	changed, err := StripServerToolHistory(payload, "responses", "deepseek-v4-pro")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if strings.Contains(string(payload["input"]), "web_search_call") {
		t.Fatalf("provider block survived the strip: %s", payload["input"])
	}
	var items []map[string]any
	if err := json.Unmarshal(payload["input"], &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["type"] != "message" || items[0]["role"] != "user" {
		t.Fatalf("placeholder item missing: %+v", items)
	}
	content, _ := items[0]["content"].([]any)
	if len(content) != 1 || object(content[0])["type"] != "input_text" || !strings.Contains(str(object(content[0])["text"]), "omitted") {
		t.Fatalf("placeholder content missing: %+v", content)
	}
	// A body that still has real history keeps it and is not replaced.
	payload = map[string]json.RawMessage{
		"input": json.RawMessage(`[{"role":"user","content":"hi"},{"type":"web_search_call","id":"ws_1"}]`),
	}
	if changed, err = StripServerToolHistory(payload, "responses", "deepseek-v4-pro"); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if err = json.Unmarshal(payload["input"], &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["role"] != "user" {
		t.Fatalf("real history was replaced: %+v", items)
	}
}

func TestValidateToolsAcceptsServerTools(t *testing.T) {
	chat := map[string]json.RawMessage{
		"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`),
		"tools":    json.RawMessage(`[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}},{"type":"web_search"}]`),
	}
	if err := ValidateRequest("chat", chat); err != nil {
		t.Fatalf("chat server tool rejected: %v", err)
	}
	responses := map[string]json.RawMessage{
		"input": json.RawMessage(`[{"role":"user","content":"hi"}]`),
		"tools": json.RawMessage(`[{"type":"web_search"}]`),
	}
	if err := ValidateRequest("responses", responses); err != nil {
		t.Fatalf("responses server tool rejected: %v", err)
	}
	bad := map[string]json.RawMessage{
		"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`),
		"tools":    json.RawMessage(`[{"type":"not_a_tool"}]`),
	}
	if err := ValidateRequest("chat", bad); err == nil {
		t.Fatal("unknown tool type accepted")
	}
}
