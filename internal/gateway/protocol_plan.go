package gateway

import (
	"context"

	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
)

func requestFeatures(r protocolpkg.Requirements) []string {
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
	return out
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
	for _, upstream := range protocols {
		if request != nil && request.Continuation && upstream != "responses" {
			reason = "native_protocol_required"
			continue
		}
		if request != nil {
			if err := request.CanSend(upstream); err != nil {
				reason = "protocol_conversion_unsupported"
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
			reason = "model_probe_required"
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
				reason = "model_probe_required"
				continue
			}
		}
		features := []string{}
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
				reason = "request_capability_unverified"
				break
			}
		}
		if !verified {
			continue
		}
		return upstream, "eligible", nil
	}
	return "", reason, nil
}
