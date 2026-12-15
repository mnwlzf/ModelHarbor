package routing

import (
	"context"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// ----------------------------- M3 测试工具 -----------------------------

func farFuture() time.Time { return time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC) }

// reloadRoute 重新读取路由（渠道与设置可能刚被修改）。
func (f *fixture) reloadRoute(t *testing.T) {
	t.Helper()
	route, err := f.store.GetRoute(context.Background(), f.route.ID)
	if err != nil {
		t.Fatalf("reload route: %v", err)
	}
	f.route = route
}

// setStrategy 更新路由策略与 allowConversion（其它设置取默认值）。
func (f *fixture) setStrategy(t *testing.T, strategy string, allowConversion bool) {
	t.Helper()
	if _, err := f.store.UpdateRouteSettings(context.Background(), f.route.ID, domain.RouteGatewaySettings{
		Strategy: strategy, AllowConversion: allowConversion,
	}, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}
	f.reloadRoute(t)
}

func (f *fixture) newSite(t *testing.T, name string) domain.Site {
	t.Helper()
	site, err := f.store.CreateSite(context.Background(), domain.Site{
		Name: name, Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	return site
}

func (f *fixture) newAccount(t *testing.T, siteID int64, name string) domain.Account {
	t.Helper()
	account, err := f.store.CreateAccount(context.Background(), domain.Account{
		SiteID: siteID, Name: name, Credential: "cipher", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	return account
}

// newToken 建一个余额计费、目录含测试模型的普通上游 Key。
func (f *fixture) newToken(t *testing.T, accountID int64, name string) domain.UpstreamToken {
	t.Helper()
	ctx := context.Background()
	token, err := f.store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: accountID, Name: name, Credential: "cipher", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if err := f.store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance}); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
	if _, err := f.store.ReplaceTokenModels(ctx, token.ID, []string{f.model}); err != nil {
		t.Fatalf("replace token models: %v", err)
	}
	return token
}

// addEvidence 写一条 basic 协议证据；validUntil 传零值表示 2100 年（永久）。
func (f *fixture) addEvidence(t *testing.T, tokenID int64, client, upstream, status string, validUntil time.Time) {
	t.Helper()
	if validUntil.IsZero() {
		validUntil = farFuture()
	}
	if err := f.store.UpsertProtocolEvidence(context.Background(), domain.ProtocolEvidence{
		TokenID: tokenID, Model: f.model,
		ClientProtocol: client, UpstreamProtocol: upstream,
		Feature: "basic", Status: status, TestedAt: f.now, ValidUntil: validUntil,
		Source: domain.EvidenceSourceConversionProbe, SiteID: f.site.ID,
	}); err != nil {
		t.Fatalf("upsert evidence: %v", err)
	}
}

// addProbe 写一条模型探测记录；failed=true 时写失败探测（无有效期）。
func (f *fixture) addProbe(t *testing.T, tokenID int64, protocol string, failed bool) {
	t.Helper()
	probe := domain.Probe{
		TokenID: tokenID, Model: f.model, Protocol: protocol,
		Status: domain.ProbePassed, TestedAt: &f.now,
	}
	if failed {
		probe.Status = domain.ProbeFailed
		probe.ErrorCode = "upstream_model_not_found"
	} else {
		valid := f.now.Add(24 * time.Hour)
		due := f.now.Add(16 * time.Hour)
		probe.ValidUntil = &valid
		probe.DueAt = &due
		probe.NextAt = &due
	}
	if err := f.store.UpsertProbe(context.Background(), probe); err != nil {
		t.Fatalf("upsert probe: %v", err)
	}
}

// addChannel 给路由加一个渠道并写入设置，返回重新加载后的渠道。
func (f *fixture) addChannel(t *testing.T, tokenID int64, upstreamModel string, priority int, settings domain.ChannelGatewaySettings) domain.RouteChannel {
	t.Helper()
	ctx := context.Background()
	id, err := f.store.UpsertChannel(ctx, f.route.ID, tokenID, upstreamModel, priority)
	if err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if err := f.store.UpdateChannelSettings(ctx, id, settings); err != nil {
		t.Fatalf("update channel settings: %v", err)
	}
	f.reloadRoute(t)
	for _, channel := range f.route.Channels {
		if channel.ID == id {
			return channel
		}
	}
	t.Fatalf("channel %d missing after reload", id)
	return domain.RouteChannel{}
}

// chatChannelSettings 是带已知价格的 chat 原生渠道设置。
func chatChannelSettings(protocols ...string) domain.ChannelGatewaySettings {
	if len(protocols) == 0 {
		protocols = []string{domain.ProtocolChat}
	}
	return domain.ChannelGatewaySettings{
		Protocol:         protocols[0],
		Protocols:        protocols,
		InputPriceMicro:  i64ptr(1_000_000),
		OutputPriceMicro: i64ptr(2_000_000),
		PriceSource:      "manual",
	}
}

// seedAttempt 在指定渠道写一条历史尝试（供统计口径测试）。
// startedAt 以 f.now 为基准向前偏移 minutes，保证顺序稳定。
func (f *fixture) seedAttempt(t *testing.T, channel domain.RouteChannel, minutesAgo int,
	upstreamProtocol, upstreamModel, status, errorClass string, httpStatus, ttftMS int) {
	t.Helper()
	ctx := context.Background()
	started := f.now.Add(-time.Duration(minutesAgo+1) * time.Minute)
	finished := started.Add(time.Second)
	reqID, err := f.store.CreateRequest(ctx, domain.RequestRecord{
		KeyID: f.key.ID, RouteID: f.route.ID, StartedAt: started, Status: status,
		Data: domain.RequestData{Model: upstreamModel, Protocol: upstreamProtocol},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if err := f.store.AddAttempt(ctx, domain.Attempt{
		RequestID: reqID, Sequence: 1, TokenID: channel.TokenID, ChannelID: channel.ID,
		Status: status,
		Data: domain.AttemptData{
			SiteID: channel.SiteID, AccountID: channel.AccountID,
			ClientProtocol: upstreamProtocol, UpstreamProtocol: upstreamProtocol,
			UpstreamModel: upstreamModel, HTTPStatus: httpStatus, ErrorClass: errorClass,
			TTFTMS: int64(ttftMS), FinishedAt: &finished,
		},
	}); err != nil {
		t.Fatalf("add attempt: %v", err)
	}
}

func candidateReasons(candidates []domain.Candidate) []string {
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.Reason)
	}
	return out
}

func containsReason(candidates []domain.Candidate, reason string) bool {
	for _, c := range candidates {
		if c.Reason == reason {
			return true
		}
	}
	return false
}

// ----------------------------- 转换候选准入（plan-m3 §4.2） -----------------------------

// setupMessagesToChat 把基础夹具改成"渠道只声明 chat、客户端用 messages"的场景：
// 原生 chat 证据与探针已就绪，只差转换链证据与 allowConversion。
func setupMessagesToChat(t *testing.T, allowConversion bool) *fixture {
	t.Helper()
	f := newFixture(t)
	f.setStrategy(t, domain.StrategyPriority, allowConversion)
	// 渠道只声明 chat（基础夹具已写 chat 原生证据与探针）。
	return f
}

// TestPlanConversionCandidateAdmitted 覆盖 FR-PROTO-013 / FR-RT-013：
// allowConversion + 上游原生证据 + 转换链证据 supported + SupportedConversion + 请求体可转换 → 转换候选可用。
func TestPlanConversionCandidateAdmitted(t *testing.T) {
	// 不带请求体：只按协议对/证据判定（预演缺省语义，GAP-M3-05）。
	f := setupMessagesToChat(t, true)
	f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})

	in := f.input()
	in.ClientProtocol = domain.ProtocolMessages
	plan := f.plan(t, in)
	if len(plan.Candidates) != 1 {
		t.Fatalf("want 1 candidate, got %d (%v)", len(plan.Candidates), candidateReasons(plan.Candidates))
	}
	candidate := plan.Candidates[0]
	if candidate.Reason != domain.ReasonEligible {
		t.Fatalf("reason = %q, want eligible", candidate.Reason)
	}
	if candidate.UpstreamProtocol != domain.ProtocolChat || !candidate.Converted {
		t.Fatalf("conversion path wrong: upstream=%q converted=%v", candidate.UpstreamProtocol, candidate.Converted)
	}
	if candidate.ClientProtocol != domain.ProtocolMessages || candidate.PublicModel != f.model {
		t.Fatalf("candidate projection wrong: %+v", candidate)
	}
	if _, ok := plan.First(); !ok {
		t.Fatal("First() must return the conversion candidate")
	}

	// 带可转换请求体：messages → chat（基础对话）应通过。
	in.RequestBody = []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	plan = f.plan(t, in)
	if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonEligible {
		t.Fatalf("convertible body should stay eligible, got %v", candidateReasons(plan.Candidates))
	}
}

// TestPlanConversionNativeTierPreferred 覆盖 FR-RT-013：
// 原生层全部可用时，转换层即使优先级更靠前（priority 更小）也排在原生层之后。
func TestPlanConversionNativeTierPreferred(t *testing.T) {
	f := newFixture(t)
	// 渠道 1：messages 原生（priority=0）。
	f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolMessages, domain.SupportSupported, time.Time{})
	f.addProbe(t, f.token.ID, domain.ProtocolMessages, false)
	if err := f.store.UpdateChannelSettings(context.Background(), f.channel.ID, domain.ChannelGatewaySettings{
		Protocol: domain.ProtocolMessages, Protocols: []string{domain.ProtocolMessages},
		InputPriceMicro: i64ptr(1_000_000), OutputPriceMicro: i64ptr(2_000_000),
		PriceSource: "manual",
	}); err != nil {
		t.Fatalf("update channel 1 settings: %v", err)
	}
	// 渠道 2：只有 chat 原生，通过转换承载 messages；priority=-1 让它按 priority 应排更前。
	token2 := f.newToken(t, f.account.ID, "key-2")
	f.addEvidence(t, token2.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	f.addProbe(t, token2.ID, domain.ProtocolChat, false)
	f.addEvidence(t, token2.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	ch2 := f.addChannel(t, token2.ID, f.model, -1, chatChannelSettings(domain.ProtocolChat))
	f.setStrategy(t, domain.StrategyPriority, true)

	in := f.input()
	in.ClientProtocol = domain.ProtocolMessages
	in.RequestBody = []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	plan := f.plan(t, in)

	first, ok := plan.First()
	if !ok {
		t.Fatalf("no eligible candidate: %v", candidateReasons(plan.Candidates))
	}
	if first.ChannelID != f.channel.ID || first.Converted || first.UpstreamProtocol != domain.ProtocolMessages {
		t.Fatalf("native candidate must win over higher-priority conversion candidate: %+v", first)
	}
	if len(plan.Candidates) != 2 {
		t.Fatalf("want 2 candidates (native + conversion), got %v", candidateReasons(plan.Candidates))
	}
	if plan.Candidates[0].ChannelID != f.channel.ID || plan.Candidates[0].Converted {
		t.Fatalf("native tier must precede conversion tier: %+v", plan.Candidates[0])
	}
	if plan.Candidates[1].ChannelID != ch2.ID || !plan.Candidates[1].Converted ||
		plan.Candidates[1].UpstreamProtocol != domain.ProtocolChat {
		t.Fatalf("conversion candidate wrong: %+v", plan.Candidates[1])
	}
	if plan.Candidates[1].Reason != domain.ReasonEligible {
		t.Fatalf("conversion candidate reason = %q, want eligible", plan.Candidates[1].Reason)
	}
}

// TestPlanConversionEvidenceGate 覆盖 FR-POOL-024/025 的转换证据门槛与原因优先级。
func TestPlanConversionEvidenceGate(t *testing.T) {
	t.Run("allowConversion=false yields protocol_conversion_unsupported", func(t *testing.T) {
		f := setupMessagesToChat(t, false)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		if got := f.planReason(t, in); got != domain.ReasonProtocolUnsupported {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonProtocolUnsupported)
		}
	})

	t.Run("missing conversion evidence", func(t *testing.T) {
		f := setupMessagesToChat(t, true)
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		plan := f.plan(t, in)
		if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonProtocolUnsupported {
			t.Fatalf("got %v, want single protocol_conversion_unsupported", candidateReasons(plan.Candidates))
		}
	})

	t.Run("valid unsupported conversion evidence yields evidence_failed", func(t *testing.T) {
		f := setupMessagesToChat(t, true)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportUnsupported, f.now.Add(24*time.Hour))
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		if got := f.planReason(t, in); got != domain.ReasonEvidenceFailed {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonEvidenceFailed)
		}
	})

	t.Run("expired unsupported evidence counts as no evidence", func(t *testing.T) {
		f := setupMessagesToChat(t, true)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportUnsupported, f.now.Add(-time.Hour))
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		if got := f.planReason(t, in); got != domain.ReasonProtocolUnsupported {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonProtocolUnsupported)
		}
	})

	t.Run("conversion evidence without native upstream evidence", func(t *testing.T) {
		// 上游必须原生会说 P：只有转换链证据不够（FR-POOL-024 不能用原生通过推断转换通过）。
		f := setupMessagesToChat(t, true)
		if err := f.store.DeleteProbesByModel(context.Background(), f.token.ID, f.model); err != nil {
			t.Fatalf("delete probes: %v", err)
		}
		// 仅写转换链证据，不写 chat 原生证据 → 上游 chat 是否原生可用未知。
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		if got := f.planReason(t, in); got != domain.ReasonProtocolUnsupported {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonProtocolUnsupported)
		}
	})

	t.Run("native probe failure yields evidence_failed", func(t *testing.T) {
		f := newFixture(t)
		f.addProbe(t, f.token.ID, domain.ProtocolChat, true)
		if got := f.planReason(t, f.input()); got != domain.ReasonEvidenceFailed {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonEvidenceFailed)
		}
	})
}

// TestPlanConversionRequestBodyGate 覆盖请求体可转换性判定与原因优先级（plan-m3 §4.2.5）。
func TestPlanConversionRequestBodyGate(t *testing.T) {
	validBody := []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)

	t.Run("unsupported body yields protocol_conversion_unsupported", func(t *testing.T) {
		f := setupMessagesToChat(t, true)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		// metadata 不在 messages 白名单内 → unsupported_semantics，不静默丢弃。
		in.RequestBody = []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"u1"}}`)
		plan := f.plan(t, in)
		if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonProtocolUnsupported {
			t.Fatalf("got %v, want single protocol_conversion_unsupported", candidateReasons(plan.Candidates))
		}
	})

	t.Run("media body yields media_conversion_unsupported", func(t *testing.T) {
		f := setupMessagesToChat(t, true)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		// 外链图片不是 data URL → media_unsupported（Media=true）。
		in.RequestBody = []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`)
		plan := f.plan(t, in)
		if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonMediaConversionUnsupported {
			t.Fatalf("got %v, want single media_conversion_unsupported", candidateReasons(plan.Candidates))
		}
	})

	t.Run("media failure outranks evidence_failed across paths", func(t *testing.T) {
		// 同一渠道声明 chat + responses 两个上游协议：
		//   chat 链证据 supported 但请求体含外链图片（media）；
		//   responses 链证据 unsupported 且在有效期（evidence_failed）。
		f := newFixture(t)
		f.addEvidence(t, f.token.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addProbe(t, f.token.ID, domain.ProtocolChat, false)
		f.addEvidence(t, f.token.ID, domain.ProtocolResponses, domain.ProtocolResponses, domain.SupportSupported, time.Time{})
		f.addProbe(t, f.token.ID, domain.ProtocolResponses, false)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolResponses, domain.SupportUnsupported, f.now.Add(24*time.Hour))
		f.addChannel(t, f.token.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat, domain.ProtocolResponses))
		f.setStrategy(t, domain.StrategyPriority, true)

		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		in.RequestBody = []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`)
		plan := f.plan(t, in)
		if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonMediaConversionUnsupported {
			t.Fatalf("got %v, want media_conversion_unsupported", candidateReasons(plan.Candidates))
		}
	})

	t.Run("evidence_failed outranks protocol_conversion_unsupported across paths", func(t *testing.T) {
		// chat 链：证据 supported，但请求体的 metadata 不可转换（protocol 失败）；
		// responses 链：转换证据 unsupported 且在有效期内（evidence_failed）。
		f := newFixture(t)
		f.addEvidence(t, f.token.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addProbe(t, f.token.ID, domain.ProtocolChat, false)
		f.addEvidence(t, f.token.ID, domain.ProtocolResponses, domain.ProtocolResponses, domain.SupportSupported, time.Time{})
		f.addProbe(t, f.token.ID, domain.ProtocolResponses, false)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolResponses, domain.SupportUnsupported, f.now.Add(24*time.Hour))
		f.addChannel(t, f.token.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat, domain.ProtocolResponses))
		f.setStrategy(t, domain.StrategyPriority, true)

		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		in.RequestBody = []byte(`{"model":"gpt-test","max_tokens":16,"messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"u1"}}`)
		plan := f.plan(t, in)
		if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonEvidenceFailed {
			t.Fatalf("got %v, want evidence_failed", candidateReasons(plan.Candidates))
		}
	})

	t.Run("empty body skips request conversion check", func(t *testing.T) {
		// 预演缺省 body：只按协议对/证据判定，即使请求体本会不可转换也给出 eligible。
		f := setupMessagesToChat(t, true)
		f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		in := f.input()
		in.ClientProtocol = domain.ProtocolMessages
		in.RequestBody = validBody
		if got := f.planReason(t, in); got != domain.ReasonEligible {
			t.Fatalf("valid body reason = %q, want eligible", got)
		}
		in.RequestBody = nil
		if got := f.planReason(t, in); got != domain.ReasonEligible {
			t.Fatalf("nil body reason = %q, want eligible", got)
		}
	})
}

// TestPlanSameChannelMultiPathAlreadyAttempted 覆盖 FR-RT-016 / FR-POOL-032：
// 同一渠道的多条协议路径按 (channelID, upstreamProtocol) 分别判定已尝试与回退。
func TestPlanSameChannelMultiPathAlreadyAttempted(t *testing.T) {
	f := newFixture(t)
	// 渠道可承载 chat（原生）与 messages（转换到原生 messages）。
	f.addEvidence(t, f.token.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	f.addProbe(t, f.token.ID, domain.ProtocolChat, false)
	f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolMessages, domain.SupportSupported, time.Time{})
	f.addProbe(t, f.token.ID, domain.ProtocolMessages, false)
	f.addEvidence(t, f.token.ID, domain.ProtocolChat, domain.ProtocolMessages, domain.SupportSupported, time.Time{})
	f.addChannel(t, f.token.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat, domain.ProtocolMessages))
	f.setStrategy(t, domain.StrategyPriority, true)

	in := f.input()
	in.ClientProtocol = domain.ProtocolChat
	plan := f.plan(t, in)
	if len(plan.Candidates) != 2 {
		t.Fatalf("want 2 path candidates, got %v", candidateReasons(plan.Candidates))
	}
	if plan.Candidates[0].Converted || plan.Candidates[0].Reason != domain.ReasonEligible {
		t.Fatalf("native path should be first and eligible: %+v", plan.Candidates[0])
	}
	if !plan.Candidates[1].Converted || plan.Candidates[1].UpstreamProtocol != domain.ProtocolMessages ||
		plan.Candidates[1].Reason != domain.ReasonEligible {
		t.Fatalf("conversion path should be eligible: %+v", plan.Candidates[1])
	}

	// 原生路径已尝试：同渠道转换路径仍可选（回退），原生路径标 already_attempted。
	in.Attempted = map[string]bool{domain.CandidateKey(f.channel.ID, domain.ProtocolChat): true}
	plan = f.plan(t, in)
	first, ok := plan.First()
	if !ok {
		t.Fatalf("conversion fallback must stay eligible: %v", candidateReasons(plan.Candidates))
	}
	if first.ChannelID != f.channel.ID || !first.Converted || first.UpstreamProtocol != domain.ProtocolMessages {
		t.Fatalf("fallback candidate wrong: %+v", first)
	}
	if !containsReason(plan.Candidates, domain.ReasonAlreadyAttempted) {
		t.Fatalf("native path must be reported already_attempted: %v", candidateReasons(plan.Candidates))
	}
	var attempted *domain.Candidate
	for i := range plan.Candidates {
		if plan.Candidates[i].Reason == domain.ReasonAlreadyAttempted {
			attempted = &plan.Candidates[i]
		}
	}
	if attempted == nil || attempted.Converted || attempted.UpstreamProtocol != domain.ProtocolChat {
		t.Fatalf("already_attempted candidate should be the native path: %+v", attempted)
	}

	// 两条路径都尝试过：只产出一条 already_attempted，无 eligible。
	in.Attempted = map[string]bool{
		domain.CandidateKey(f.channel.ID, domain.ProtocolChat):     true,
		domain.CandidateKey(f.channel.ID, domain.ProtocolMessages): true,
	}
	plan = f.plan(t, in)
	if len(plan.Candidates) != 1 || plan.Candidates[0].Reason != domain.ReasonAlreadyAttempted {
		t.Fatalf("all attempted should yield single already_attempted: %v", candidateReasons(plan.Candidates))
	}
	if _, ok := plan.First(); ok {
		t.Fatal("no candidate should be eligible when all paths were attempted")
	}
}

// TestPlanAllCoolingFallbackKeepsConversionPath 覆盖 FR-RT-018 与转换候选的组合：
// 转换是唯一可用路径且渠道冷却时，全冷却兜底候选仍带转换路径投影（upstreamProtocol/converted），
// 网关降级放行时会按正确的上游协议转换转发，而不是退回原生协议。
func TestPlanAllCoolingFallbackKeepsConversionPath(t *testing.T) {
	f := setupMessagesToChat(t, true)
	f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	if err := f.store.SetCooldown(context.Background(), "channel:"+strconv.FormatInt(f.channel.ID, 10),
		f.now.Add(10*time.Minute), "upstream_temporary_failure"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	in := f.input()
	in.ClientProtocol = domain.ProtocolMessages
	plan := f.plan(t, in)
	if len(plan.Candidates) != 1 {
		t.Fatalf("want 1 candidate, got %v", candidateReasons(plan.Candidates))
	}
	candidate := plan.Candidates[0]
	if candidate.Reason != domain.ReasonAllCoolingFallback || !plan.Degraded {
		t.Fatalf("want all_cooling_fallback degraded plan, got reason=%q degraded=%v", candidate.Reason, plan.Degraded)
	}
	if candidate.UpstreamProtocol != domain.ProtocolChat || !candidate.Converted {
		t.Fatalf("fallback must keep conversion path projection: %+v", candidate)
	}
	if _, ok := plan.First(); ok {
		t.Fatal("fallback candidate must not be reported as eligible")
	}
}

// TestPlanAttemptedKeyUsesUpstreamProtocol 验证已尝试键是 (channelID, upstreamProtocol)
// 而不是只看 channelID：转换路径的键是目标上游协议。
func TestPlanAttemptedKeyUsesUpstreamProtocol(t *testing.T) {
	f := setupMessagesToChat(t, true)
	f.addEvidence(t, f.token.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	in := f.input()
	in.ClientProtocol = domain.ProtocolMessages
	// 用 (channel, messages) 作键不应阻塞到 chat 的转换路径。
	in.Attempted = map[string]bool{domain.CandidateKey(f.channel.ID, domain.ProtocolMessages): true}
	if got := f.planReason(t, in); got != domain.ReasonEligible {
		t.Fatalf("attempted with wrong protocol key should not block conversion: %q", got)
	}
	in.Attempted = map[string]bool{domain.CandidateKey(f.channel.ID, domain.ProtocolChat): true}
	if got := f.planReason(t, in); got != domain.ReasonAlreadyAttempted {
		t.Fatalf("attempted conversion path reason = %q, want already_attempted", got)
	}
}
