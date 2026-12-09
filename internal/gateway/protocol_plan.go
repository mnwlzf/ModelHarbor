package gateway

import (
	"context"
	"errors"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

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

// softFailureFresh reports whether a failed capability verdict is recent enough
// to keep blocking. It is the same window the durable attempt re-check applies, so
// both paths age a rejection out at the same instant. An unparsable timestamp is
// treated as blocking so a corrupt row fails closed.
func softFailureFresh(testedAt string, now time.Time, window time.Duration) bool {
	if window <= 0 {
		window = persistence.SoftCapabilityWindow
	}
	if testedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339, testedAt)
	if err != nil {
		return true
	}
	return now.Sub(at) < window
}

// gatePolicy is the admission policy of one planning pass: `gate.policy` plus the
// capability fuse window (`capability.softTtl`).
// strict keeps the pre-redesign question — a candidate must be proven before it
// may carry traffic. The default (balanced) treats missing evidence as "unknown,
// allowed" and only vetoes evidence that is a *fresh failure*.
type gatePolicy struct {
	strict  bool
	softTTL time.Duration
}

// capabilityWindow is the fuse window for a failed capability verdict. A zero
// window means "not resolved", so the documented default applies.
func (p gatePolicy) capabilityWindow() time.Duration {
	if p.softTTL <= 0 {
		return persistence.SoftCapabilityWindow
	}
	return p.softTTL
}

// protocolPlan is the observable outcome of choosing an upstream protocol for one
// candidate. reason carries the planner's internal reason when no path is usable;
// evidence carries the contract evidence state (healthy / unknown / failed) so the
// gate.decision event can report why an admitted candidate was allowed.
type protocolPlan struct {
	upstream string
	reason   string
	evidence string
}

// evidenceFailureFresh reports whether a capability verdict is a failure the gate
// must still honour: `unverified` and `expired` are admitted, a `failed` verdict
// only until the capability fuse window runs out.
func evidenceFailureFresh(v domain.ProtocolEvidence, now time.Time, window time.Duration) bool {
	return persistence.EvidenceFailureFresh(v, now, window)
}

// Protocol choice is part of eligibility, not an operation performed after
// selecting a channel. Unsupported conversions must not hide another valid path.
func (e *Engine) candidateProtocol(ctx context.Context, c domain.Channel, s domain.ChannelGatewaySettings, client string, allowConversion bool, request *protocolpkg.PreparedRequest, policy ...gatePolicy) (string, string, error) {
	plan, err := e.planProtocol(ctx, nil, c, s, client, allowConversion, request, policy...)
	return plan.upstream, plan.reason, err
}

// candidateProtocolFrom is candidateProtocol for a caller that already holds a
// catalog snapshot and has no per-pass gate policy of its own. Passing the
// snapshot here is what keeps a model listing from reading the admission policy —
// and the whole holder — once per channel and dialect.
func (e *Engine) candidateProtocolFrom(ctx context.Context, facts *catalog.Facts, c domain.Channel, s domain.ChannelGatewaySettings, client string, allowConversion bool, request *protocolpkg.PreparedRequest) (string, string, error) {
	plan, err := e.planProtocol(ctx, facts, c, s, client, allowConversion, request)
	return plan.upstream, plan.reason, err
}

func (e *Engine) planProtocol(ctx context.Context, facts *catalog.Facts, c domain.Channel, s domain.ChannelGatewaySettings, client string, allowConversion bool, request *protocolpkg.PreparedRequest, policy ...gatePolicy) (protocolPlan, error) {
	admission := gatePolicy{}
	if len(policy) > 0 {
		admission = policy[0]
	} else if facts != nil {
		// The listing already holds a snapshot: its admission policy is the one the
		// same generation of channels was captured with, so no query is needed.
		strict, window := facts.Admission()
		admission = gatePolicy{strict: strict, softTTL: window}
	} else if strict, window, err := e.Store.AdmissionPolicy(ctx); err != nil {
		return protocolPlan{}, err
	} else {
		// Callers outside the planner (the model listing) get the configured policy,
		// so the advertised models never disagree with the admission decision.
		admission = gatePolicy{strict: strict, softTTL: window}
	}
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
		return protocolPlan{reason: "protocol_not_supported"}, nil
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
				// A media part this translator cannot express is our own limit, not
				// the model's: it keeps its own reason so the caller sees
				// "this protocol combination cannot carry images" instead of the
				// generic conversion failure, and it never becomes capability
				// evidence.
				if errors.Is(err, protocolpkg.ErrMediaConversionUnsupported) {
					fail("media_conversion_unsupported")
				} else {
					fail("protocol_conversion_unsupported")
				}
				continue
			}
		}
		// Discovery verdict: this key+model+endpoint is known not to speak the
		// protocol (404/405 from a probe or a real request). The channel rewrite by
		// reconcile lags behind that verdict, so the planner must not offer the
		// path in the meantime — this is also what makes an in-request protocol
		// failover pick a different protocol instead of the same dead one.
		if unsupported, err := e.Store.ProtocolUnsupported(ctx, c.TokenID, c.UpstreamModel, upstream, time.Now()); err != nil {
			return protocolPlan{}, err
		} else if unsupported {
			fail("protocol_unsupported")
			continue
		}
		// Discovery and manual channel configuration are not probe evidence.
		// Under gate.policy=strict every key-model path (including manually
		// configured routes) must still be proven before it may be planned.
		if admission.strict {
			ready, err := e.Store.StrictProtocolReady(ctx, c.TokenID, c.UpstreamModel, client, upstream, c.AutoManaged)
			if err != nil {
				return protocolPlan{}, err
			}
			if !ready {
				fail("model_probe_required")
				continue
			}
		}
		// Under the balanced policy no evidence is required at all: a brand-new key
		// is admitted on its first request (unknown → allowed) and only a fresh
		// failure vetoes a capability.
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
		now := time.Now()
		verified := true
		state := "healthy"
		for _, feature := range features {
			v, err := e.Store.ProtocolEvidence(ctx, c.TokenID, c.UpstreamModel, client, upstream, feature)
			if err != nil {
				return protocolPlan{}, err
			}
			if admission.strict {
				// strict: every required capability must still be proven.
				if v.Status != "passed" {
					verified = false
					state = "unknown"
					fail("request_capability_unverified")
					break
				}
				continue
			}
			// balanced: evidence only vetoes. A current failure excludes the path,
			// anything else (unverified / expired / passed) lets it through.
			if evidenceFailureFresh(v, now, admission.capabilityWindow()) {
				verified = false
				state = "failed"
				fail("evidence_failed")
				break
			}
			if v.Status != "passed" {
				state = "unknown"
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
				return protocolPlan{}, err
			}
			if v.Status == "failed" && softFailureFresh(v.TestedAt, now, admission.capabilityWindow()) {
				verified = false
				state = "failed"
				fail("request_capability_failed")
				break
			}
		}
		if !verified {
			continue
		}
		return protocolPlan{upstream: upstream, reason: "eligible", evidence: state}, nil
	}
	if nativeReason != "" {
		// The client's own protocol is what it asked for; a later conversion
		// candidate's failure must not hide that reason from the caller.
		return protocolPlan{reason: nativeReason}, nil
	}
	return protocolPlan{reason: reason}, nil
}
