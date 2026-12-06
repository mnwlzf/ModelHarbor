package gateway

import (
	"context"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

// softCapabilityWindow bounds how long a rejected soft capability keeps a path
// out of rotation. No probe can re-establish an image or hosted-search path, so
// a permanent block would make a fixed channel unreachable forever. The durable
// attempt re-check uses the same window, so it is owned by the store.
const softCapabilityWindow = persistence.SoftCapabilityWindow

// softRequestFeatures keeps the requested capabilities that only real traffic
// can prove. They never become a hard gate: an unverified soft capability is
// allowed, because the prober deliberately never sends media or hosted search.
func softRequestFeatures(requested []string) []string {
	out := []string{}
	for _, feature := range requested {
		if feature == "multimodal" || feature == "web_search" {
			out = append(out, feature)
		}
	}
	return out
}

func requestFeatures(r protocolpkg.Requirements, continuation bool) []string {
	out := []string{"basic"}
	if r.Streaming {
		out = append(out, "streaming")
	}
	if r.Tools {
		out = append(out, "tools", "tool_roundtrip")
	}
	if r.Streaming && r.Tools {
		out = append(out, "streaming_tools")
	}
	if r.Reasoning {
		out = append(out, "reasoning")
		if r.Streaming {
			out = append(out, "streaming_reasoning")
		}
		if r.Tools {
			out = append(out, "reasoning_tools")
		}
	}
	// A stored Responses turn keeps server-side state and later continues it, so it
	// needs the continuation capability from the first turn on. The planner gates
	// the capability on evidence; without this flag the durable attempt re-check
	// never saw it and the gate applied to conversions only.
	if continuation {
		out = append(out, "continuation")
	}
	// Reported so a decision shows what the request needs, even though these two
	// dimensions are only ever gated on failure evidence.
	if r.Multimodal {
		out = append(out, "multimodal")
	}
	if r.WebSearch {
		out = append(out, "web_search")
	}
	return out
}

// softFailureFresh reports whether a failed soft-capability verdict is recent
// enough to keep blocking. An unparsable timestamp is treated as blocking so a
// corrupt row fails closed.
func softFailureFresh(testedAt string, now time.Time) bool {
	if testedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339, testedAt)
	if err != nil {
		return true
	}
	return now.Sub(at) < softCapabilityWindow
}

// Protocol choice is part of eligibility, not an operation performed after
// selecting a channel. Unsupported conversions must not hide another valid path.
func (e *Engine) candidateProtocol(ctx context.Context, c domain.Channel, s domain.ChannelGatewaySettings, client string, allowConversion bool, request *protocolpkg.PreparedRequest) (string, string, error) {
	protocols := []string{}
	if supportsProtocol(s, client) {
		protocols = append(protocols, client)
	}
	if allowConversion {
		values := s.Protocols
		if len(values) == 0 {
			values = []string{s.Protocol}
		}
		for _, p := range values {
			if p != client && protocolpkg.Supported(p) {
				protocols = append(protocols, p)
			}
		}
	}
	if len(protocols) == 0 {
		return "", "protocol_not_supported", nil
	}
	reason := "protocol_not_supported"
	// The native path is what the client actually asked for. A conversion candidate
	// that fails later must not replace its reason: the last write used to win, so a
	// route blocked by "model_probe_required" reported a 400 conversion error
	// instead of the real blocker.
	nativeReason := ""
	for _, upstream := range protocols {
		native := upstream == client
		fail := func(r string) {
			reason = r
			if native && nativeReason == "" {
				nativeReason = r
			}
		}
		if request != nil && request.Continuation && upstream != "responses" {
			fail("native_protocol_required")
			continue
		}
		if request != nil {
			if err := request.CanSend(upstream); err != nil {
				fail("protocol_conversion_unsupported")
				continue
			}
		}
		// Discovery and manual channel configuration are not probe evidence.
		// Gate every key-model path, including manually configured routes.
		ready, err := e.Store.ModelProtocolReady(ctx, c.TokenID, c.UpstreamModel, client, upstream)
		if err != nil {
			return "", "", err
		}
		if !ready {
			fail("model_probe_required")
			continue
		}
		// Auto-managed channels additionally need a valid pool membership; the
		// capability evidence below applies to every channel, because a legacy
		// hand-written route must not bypass the advanced capability gates.
		if c.AutoManaged {
			snapshot, snapErr := e.Store.ProtocolSnapshot(ctx, c.TokenID)
			if snapErr != nil {
				return "", "", snapErr
			}
			ready, err := e.Store.PoolProtocolReady(ctx, c.TokenID, c.UpstreamModel, upstream, snapshot.Endpoint)
			if err != nil {
				return "", "", err
			}
			if !ready {
				fail("model_probe_required")
				continue
			}
		}
		features := []string{}
		soft := []string{}
		if upstream != client {
			features = append(features, "basic")
		}
		if request != nil {
			r := request.Requirements
			if r.Streaming {
				features = append(features, "streaming")
			}
			if r.Tools {
				features = append(features, "tools", "tool_roundtrip")
			}
			if r.Streaming && r.Tools {
				features = append(features, "streaming_tools")
			}
			if r.Reasoning {
				features = append(features, "reasoning")
				if r.Streaming {
					features = append(features, "streaming_reasoning")
				}
				if r.Tools {
					features = append(features, "reasoning_tools")
				}
			}
			if r.Multimodal {
				soft = append(soft, "multimodal")
			}
			if r.WebSearch {
				soft = append(soft, "web_search")
			}
			if request.Continuation {
				features = append(features, "continuation")
			}
		}
		verified := true
		for _, feature := range features {
			v, err := e.Store.ProtocolEvidence(ctx, c.TokenID, c.UpstreamModel, client, upstream, feature)
			if err != nil {
				return "", "", err
			}
			if v.Status != "passed" {
				verified = false
				fail("request_capability_unverified")
				break
			}
		}
		if !verified {
			continue
		}
		// Soft dimensions are never gated on missing evidence, only on evidence
		// that this exact chain already rejected the request body.
		for _, feature := range soft {
			v, err := e.Store.ProtocolEvidence(ctx, c.TokenID, c.UpstreamModel, client, upstream, feature)
			if err != nil {
				return "", "", err
			}
			if v.Status == "failed" && softFailureFresh(v.TestedAt, time.Now()) {
				verified = false
				fail("request_capability_failed")
				break
			}
		}
		if !verified {
			continue
		}
		return upstream, "eligible", nil
	}
	if nativeReason != "" {
		// The client's own protocol is what it asked for; a later conversion
		// candidate's failure must not hide that reason from the caller.
		return "", nativeReason, nil
	}
	return "", reason, nil
}
