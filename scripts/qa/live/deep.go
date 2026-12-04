package main

import (
	"bytes"
	"encoding/json"
	"strings"
)

func runDeep(s Source) {
	if s.ID != 1 && s.ID != 2 && s.ID != 6 {
		return
	}
	model := "gpt-6.1-sol"
	if s.ID == 2 {
		model = "deepseek-v4.1-flash"
	}
	// Long synthetic log triage validates retrieval beyond a one-line prompt.
	logs := strings.Repeat("INFO warehouse batch healthy; latency_ms=12; payment_retries=0.\n", 180) + "INCIDENT marker=INC-4821 error=duplicate-charge cause=idempotency-key-changed\n" + strings.Repeat("INFO warehouse batch healthy; latency_ms=11; payment_retries=0.\n", 180)
	p := payload(model, "Analyze these synthetic service logs. Return a JSON object containing incident_marker, root_cause, and two mitigation steps. Do not include unrelated INFO details.\n"+logs, false)
	r, b := request(s, model, "chat", "long_context_triage", p, false)
	r.Checks["incident_found"] = strings.Contains(content(b), "INC-4821")
	r.Checks["cause_found"] = strings.Contains(strings.ToLower(content(b)), "idempotency")
	save(r)
	for _, target := range []string{"chat", "messages", "responses"} {
		p = payload(model, "Call lookup_ticket for synthetic ticket INC-4821. Do not answer without the tool result.", true)
		p["tools"], _ = json.Marshal([]any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup_ticket", "description": "Fetch synthetic ticket status", "parameters": map[string]any{"type": "object", "properties": map[string]any{"ticket": map[string]string{"type": "string"}}, "required": []string{"ticket"}}}}})
		r, b = request(s, model, target, "streaming_tools", p, true)
		r.Checks["tool_delta_observed"] = bytes.Contains(b, []byte("tool_calls"))
		r.Checks["terminal"] = bytes.Contains(b, []byte("[DONE]"))
		save(r)
	}
}
