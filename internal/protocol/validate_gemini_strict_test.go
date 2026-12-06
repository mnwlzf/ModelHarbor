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

// A part is validated by its whole key set, not by whichever payload is matched
// first. Matching `text` and returning early let one empty string carry any
// sibling key past the whitelist, the media gate and the `parts` ban.
func TestGeminiPartSiblingKeysAreWhitelisted(t *testing.T) {
	cases := []struct {
		name string
		part string
		// model puts the part in a model turn instead of a user turn; only a
		// functionCall is a model-side payload.
		model bool
		bad   bool
	}{
		// The documented shapes keep working, including an empty text part.
		{name: "text-only", part: `{"text":"hi"}`},
		{name: "empty-text", part: `{"text":""}`},
		{name: "text-thought", part: `{"text":"hi","thought":true}`},
		{name: "text-signature", part: `{"text":"hi","thoughtSignature":"c2ln"}`},
		{name: "function-call", part: `{"functionCall":{"name":"f","args":{}}}`, model: true},
		{name: "function-response", part: `{"functionResponse":{"name":"f","response":{"ok":true}}}`},
		// `thought` only marks a part as reasoning. It is not a payload, so any
		// value but a bool is a shape this gateway does not understand.
		{name: "text-thought-string", part: `{"text":"hi","thought":"true"}`, bad: true},
		{name: "text-thought-number", part: `{"text":"hi","thought":1}`, bad: true},
		{name: "text-thought-object", part: `{"text":"hi","thought":{}}`, bad: true},
		// Part is a proto oneof: text, functionCall and functionResponse are
		// mutually exclusive. A mixed part used to convert with one payload
		// silently dropped, so it is refused instead.
		{name: "text-and-function-call", part: `{"text":"hi","functionCall":{"name":"f","args":{}}}`, model: true, bad: true},
		{name: "text-and-function-response", part: `{"text":"hi","functionResponse":{"name":"f","response":{"ok":true}}}`, bad: true},
		{name: "call-and-function-response", part: `{"functionCall":{"name":"f","args":{}},"functionResponse":{"name":"f","response":{"ok":true}}}`, model: true, bad: true},
		// Every media payload smuggled next to a text payload is refused, in both
		// protojson spellings.
		{name: "empty-text-inline-data", part: `{"text":"","inlineData":{"mimeType":"image/png","data":"AAA"}}`, bad: true},
		{name: "empty-text-inline-data-snake-case", part: `{"text":"","inline_data":{"mime_type":"image/png","data":"AAA"}}`, bad: true},
		{name: "text-file-data", part: `{"text":"hi","fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x"}}`, bad: true},
		{name: "text-video-metadata", part: `{"text":"hi","videoMetadata":{"fps":24}}`, bad: true},
		{name: "call-inline-data", part: `{"functionCall":{"name":"f","args":{}},"inlineData":{"mimeType":"image/png","data":"AAA"}}`, bad: true},
		{name: "text-unknown-key", part: `{"text":"hi","executableCode":{"language":"PYTHON"}}`, bad: true},
		// `parts` inside a functionResponse stays refused even when an empty text
		// sibling used to short-circuit the check.
		{name: "text-response-parts", part: `{"text":"","functionResponse":{"name":"f","response":{"ok":true},"parts":[{"text":"x"}]}}`, bad: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"f","args":{}}}]},{"role":"user","parts":[` + c.part + `]}]}`
			if c.model {
				body = `{"contents":[{"role":"model","parts":[` + c.part + `]},{"role":"user","parts":[{"text":"continue"}]}]}`
			}
			err := validateGeminiBody(t, body)
			if c.bad && err == nil {
				t.Fatalf("part with a foreign sibling accepted: %s", c.part)
			}
			if !c.bad && err != nil {
				t.Fatalf("documented part rejected: %v\npart: %s", err, c.part)
			}
		})
	}
}

// systemInstruction is forwarded verbatim on native passthrough, so it needs the
// same whitelist as a contents part: a text-only shape is the only one accepted.
func TestGeminiSystemInstructionIsValidated(t *testing.T) {
	cases := []struct {
		name string
		body string
		bad  bool
	}{
		{name: "text-parts", body: `{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "text-parts-with-role", body: `{"systemInstruction":{"role":"user","parts":[{"text":"sys"},{"text":"more"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "null", body: `{"systemInstruction":null,"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "inline-data-part", body: `{"systemInstruction":{"parts":[{"text":"sys"},{"inlineData":{"mimeType":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "inline-data-only-part", body: `{"systemInstruction":{"parts":[{"inline_data":{"mime_type":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "text-and-signature-part", body: `{"systemInstruction":{"parts":[{"text":"sys","thoughtSignature":"c2ln"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "function-call-part", body: `{"systemInstruction":{"parts":[{"functionCall":{"name":"f","args":{}}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "foreign-key", body: `{"systemInstruction":{"parts":[{"text":"sys"}],"cachedContent":"cachedContents/x"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "plain-string", body: `{"systemInstruction":"sys","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "empty-parts", body: `{"systemInstruction":{"parts":[]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateGeminiBody(t, c.body)
			if c.bad && err == nil {
				t.Fatalf("unsupported systemInstruction accepted\nbody: %s", c.body)
			}
			if !c.bad && err != nil {
				t.Fatalf("documented systemInstruction rejected: %v\nbody: %s", err, c.body)
			}
		})
	}
}

// ProtoJSON accepts system_instruction as the same field as systemInstruction,
// and native passthrough forwards whichever spelling the client sent. Validating
// only the camelCase key left a second, completely unchecked system instruction
// that could carry executableCode, functionCall, videoMetadata or an inline
// payload straight to the upstream.
func TestGeminiSystemInstructionSnakeCaseIsValidated(t *testing.T) {
	cases := []struct {
		name string
		body string
		bad  bool
	}{
		{name: "text-parts", body: `{"system_instruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "text-parts-with-role", body: `{"system_instruction":{"role":"system","parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "null", body: `{"system_instruction":null,"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "both-spellings", body: `{"systemInstruction":{"parts":[{"text":"a"}]},"system_instruction":{"parts":[{"text":"b"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "function-call-part", body: `{"system_instruction":{"parts":[{"functionCall":{"name":"f","args":{}}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "executable-code-part", body: `{"system_instruction":{"parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "video-metadata-part", body: `{"system_instruction":{"parts":[{"videoMetadata":{"fps":24}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "inline-data-part", body: `{"system_instruction":{"parts":[{"text":"sys"},{"inlineData":{"mimeType":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "foreign-key", body: `{"system_instruction":{"parts":[{"text":"sys"}],"cachedContent":"cachedContents/x"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "plain-string", body: `{"system_instruction":"sys","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
		{name: "empty-parts", body: `{"system_instruction":{"parts":[]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, bad: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateGeminiBody(t, c.body)
			if c.bad && err == nil {
				t.Fatalf("unsupported system_instruction accepted\nbody: %s", c.body)
			}
			if !c.bad && err != nil {
				t.Fatalf("documented system_instruction rejected: %v\nbody: %s", err, c.body)
			}
		})
	}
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
