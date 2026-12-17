package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
)

// FR-POOL-036/037：端到端验证大小写/别名统一路由、规范公开名写回、上游仍收到原始渠道名。
func TestGatewayModelNameMappingEndToEnd(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	ctx := env.ctx
	now := env.clock.Now()
	validUntil := now.Add(24 * time.Hour)
	const canonical = "deepseek-v4.1-flash"

	route, err := env.store.CreateRoute(ctx, "DeepSeek-V4.1-Flash", domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create canonical route: %v", err)
	}
	if route.Name != canonical {
		t.Fatalf("route name = %q, want %q", route.Name, canonical)
	}
	raws := []string{"DeepSeek-V4.1-Flash", canonical}
	channelIDs := make([]int64, len(raws))
	for i, raw := range raws {
		cipher, err := env.vault.Encrypt(testGoodUpstreamKey)
		if err != nil {
			t.Fatalf("encrypt credential: %v", err)
		}
		token, err := env.store.CreateToken(ctx, domain.UpstreamToken{
			AccountID: env.accountID, Name: fmt.Sprintf("mapped-token-%d", i), Credential: cipher, Enabled: true,
		})
		if err != nil {
			t.Fatalf("create token: %v", err)
		}
		if _, err := env.store.ReplaceTokenModels(ctx, token.ID, []string{raw}); err != nil {
			t.Fatalf("replace models: %v", err)
		}
		if err := env.store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil,
		}); err != nil {
			t.Fatalf("put settings: %v", err)
		}
		if err := env.store.UpsertProbe(ctx, domain.Probe{
			TokenID: token.ID, Model: raw, Protocol: domain.ProtocolChat,
			Status: domain.ProbePassed, TestedAt: &now, ValidUntil: &validUntil,
		}); err != nil {
			t.Fatalf("upsert probe: %v", err)
		}
		if err := env.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: raw, ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportSupported, TestedAt: now, ValidUntil: validUntil,
			Source: "probe", SiteID: env.siteID,
		}); err != nil {
			t.Fatalf("upsert evidence: %v", err)
		}
		id, err := env.store.UpsertChannel(ctx, route.ID, token.ID, raw, i)
		if err != nil {
			t.Fatalf("upsert channel: %v", err)
		}
		if err := env.store.UpdateChannelSettings(ctx, id, domain.ChannelGatewaySettings{
			ChannelID: id, Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
			InputPriceMicro: microPtr(testInputPriceMicro), OutputPriceMicro: microPtr(testOutputPriceMicro),
			PriceSource: "manual",
		}); err != nil {
			t.Fatalf("update channel: %v", err)
		}
		channelIDs[i] = id
	}
	mapping, err := env.store.CreateModelMapping(ctx, "DS-V4-Flash", "DeepSeek-V4.1-Flash")
	if err != nil {
		t.Fatalf("create mapping: %v", err)
	}
	if mapping.Alias != "ds-v4-flash" || mapping.Target != canonical {
		t.Fatalf("mapping normalized = %+v", mapping)
	}

	// 1) 下游用大写原始名请求：路由到规范路由，上游收到该渠道原始大小写，响应写回规范名。
	rec := env.post(t, "/v1/chat/completions",
		`{"model":"DeepSeek-V4.1-Flash","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("upper-case request status = %d, body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeChatSuccess(t, rec)
	if payload["model"] != canonical {
		t.Fatalf("response model = %v, want canonical %q", payload["model"], canonical)
	}
	if sent := upstream.LastRequest(); !strings.Contains(string(sent.Body), `"model":"DeepSeek-V4.1-Flash"`) {
		t.Fatalf("upstream did not receive raw upper-case model: %s", sent.Body)
	}

	// 2) 停用大写渠道后，用别名请求：仍命中同一规范路由，上游收到小写渠道原始名。
	if err := env.store.SetChannelEnabled(ctx, channelIDs[0], false); err != nil {
		t.Fatalf("disable upper channel: %v", err)
	}
	rec = env.post(t, "/v1/chat/completions",
		`{"model":"ds-v4-flash","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("alias request status = %d, body=%s", rec.Code, rec.Body.String())
	}
	payload = decodeChatSuccess(t, rec)
	if payload["model"] != canonical {
		t.Fatalf("alias response model = %v, want canonical %q", payload["model"], canonical)
	}
	if sent := upstream.LastRequest(); !strings.Contains(string(sent.Body), `"model":"`+canonical+`"`) {
		t.Fatalf("upstream did not receive channel raw lower-case model: %s", sent.Body)
	}

	records := env.requests(t)
	if len(records) != 2 {
		t.Fatalf("requests = %d, want 2", len(records))
	}
	for _, record := range records {
		if record.Status != domain.RequestSucceeded || record.Data.Model != canonical {
			t.Fatalf("request record model/status = %q/%q, want %q/succeeded", record.Data.Model, record.Status, canonical)
		}
		attempts := env.attempts(t, record.ID)
		if len(attempts) != 1 || attempts[0].Data.UpstreamModel == "" {
			t.Fatalf("attempt missing raw upstream model: %+v", attempts)
		}
		if attempts[0].Data.UpstreamModel != "DeepSeek-V4.1-Flash" && attempts[0].Data.UpstreamModel != canonical {
			t.Fatalf("attempt upstreamModel = %q, want one raw channel spelling", attempts[0].Data.UpstreamModel)
		}
	}

	// 3) /v1/models 只暴露一个规范名，不暴露大小写变体或映射别名。
	modelsRec := env.get(t, "/v1/models")
	if modelsRec.Code != http.StatusOK {
		t.Fatalf("models status = %d", modelsRec.Code)
	}
	body := modelsRec.Body.String()
	if strings.Count(body, `"id":"`+canonical+`"`) != 1 {
		t.Fatalf("models should contain canonical once: %s", body)
	}
	for _, hidden := range []string{"DeepSeek-V4.1-Flash", "DS-V4-Flash", "ds-v4-flash"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("models leaked non-canonical spelling %q: %s", hidden, body)
		}
	}
}
