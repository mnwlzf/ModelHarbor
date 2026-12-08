package gateway

import "strings"

// capacityHints are the phrases a gateway or queue in front of the model uses
// when it refuses a call because no worker was free. They all describe the same
// fact — the request was never executed — which is what makes a retry safe.
//
// Bare "busy" is deliberately absent: it also shows up in prompt content echoed
// back by an upstream and in unrelated errors, so it would turn an ordinary 502
// into a replay. "rate limit" is absent too: 429 has its own path and its own
// Retry-After semantics.
var capacityHints = []string{
	"channel busy",
	"channels are busy",
	"no available channel",
	"overloaded",
	"over capacity",
	"capacity exceeded",
	"queue full",
	// Generic "temporarily unavailable" / "try again later" are deliberately
	// absent: they do not prove the request was never executed, so a retry could
	// double-charge the upstream. They keep the ordinary non-retryable 5xx path.
}

// classifyCapacity reports whether an upstream error body names a capacity
// refusal rather than a generic failure. It is only consulted for 502/503, and
// it never leaves the relay: the body itself is neither stored nor forwarded,
// only the resulting code.
func classifyCapacity(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	// Whitespace is collapsed so "Channel\nbusy" or "Channel  busy: waited
	// 1500ms" still match, while the punctuation that separates JSON fields stays
	// in place: a body with a "channel" field and a "busy" value is not a match.
	text := strings.Join(strings.Fields(strings.ToLower(string(body))), " ")
	for _, hint := range capacityHints {
		if strings.Contains(text, hint) {
			return true
		}
	}
	return false
}
