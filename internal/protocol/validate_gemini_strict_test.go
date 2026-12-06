package protocol

import (
	"encoding/json"
	"testing"
)

// validateGeminiBody runs the shared conversation validator over one Gemini
// body. It exercises ValidateRequest, the entry point the gateway and the
// converter both use, so the test pins observable behaviour.
func validateGeminiBody(t *testing.T, body string) error {
	t.Helper()
	payload := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("bad test body: %v\nbody: %s", err, body)
	}
	return ValidateRequest("gemini", payload)
}

// P1-8: a Gemini functionResponse must not carry `parts`. The gateway never
// inspects or converts them, so a multi-part response is refused instead of
// forwarded with an unchecked payload beside `response`.
func TestGeminiFunctionResponsePartsRejected(t *testing.T) {
	cases := []struct {
		name string
		body string
		bad  bool
	}{
		{
			name: "parts-with-inline-data",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true},"parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}}]}]}`,
			bad:  true,
		},
		{
			name: "parts-empty-array",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true},"parts":[]}}]}]}`,
			bad:  true,
		},
		{
			// Presence of the key is the request for the multi-part shape; an
			// explicit null still asks for a field this gateway does not carry.
			name: "parts-null",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true},"parts":null}}]}]}`,
			bad:  true,
		},
		{
			// The single-part shape stays valid, including its opaque `response`.
			name: "plain-response",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true,"file_id":"f"}}}]}]}`,
		},
		{
			name: "response-without-id",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"fetch","response":{"ok":true}}}]}]}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateGeminiBody(t, c.body)
			if c.bad && err == nil {
				t.Fatalf("multi-part functionResponse accepted\nbody: %s", c.body)
			}
			if !c.bad && err != nil {
				t.Fatalf("valid functionResponse rejected: %v\nbody: %s", err, c.body)
			}
		})
	}
}

// P1-8: a part whose only payload is a thoughtSignature must not carry any other
// opaque field. The signature is forwarded verbatim, so an inline payload beside
// it would reach the upstream without ever being validated or priced.
func TestGeminiThoughtSignatureSiblingKeys(t *testing.T) {
	cases := []struct {
		name string
		part string
		bad  bool
	}{
		// The documented shapes that legitimately hold a signature stay valid.
		{name: "signature-only", part: `{"thoughtSignature":"c2ln"}`},
		{name: "text-and-signature", part: `{"text":"hmm","thoughtSignature":"c2ln"}`},
		{name: "thought-and-signature", part: `{"thought":true,"thoughtSignature":"c2ln"}`},
		{name: "text-thought-signature", part: `{"text":"hmm","thought":true,"thoughtSignature":"c2ln"}`},
		{
			name: "function-call-and-signature",
			part: `{"functionCall":{"name":"f","args":{}},"thoughtSignature":"c2ln"}`,
		},
		// Everything else is refused: the gateway cannot validate an opaque
		// payload that rides along with the signature.
		{name: "inline-data-sibling", part: `{"thoughtSignature":"c2ln","inlineData":{"mimeType":"image/png","data":"AAA"}}`, bad: true},
		{name: "inline-data-snake-case-sibling", part: `{"thoughtSignature":"c2ln","inline_data":{"mime_type":"image/png","data":"AAA"}}`, bad: true},
		{name: "file-data-sibling", part: `{"thoughtSignature":"c2ln","fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x"}}`, bad: true},
		{name: "video-metadata-sibling", part: `{"thoughtSignature":"c2ln","videoMetadata":{"fps":24}}`, bad: true},
		{name: "non-string-signature", part: `{"thoughtSignature":42}`, bad: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := `{"contents":[{"role":"model","parts":[` + c.part + `]},{"role":"user","parts":[{"text":"continue"}]}]}`
			err := validateGeminiBody(t, body)
			if c.bad && err == nil {
				t.Fatalf("signature part with a foreign sibling accepted: %s", c.part)
			}
			if !c.bad && err != nil {
				t.Fatalf("documented signature part rejected: %v\npart: %s", err, c.part)
			}
		})
	}
}
