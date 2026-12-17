package modelpool

import (
	"context"
	"testing"
)

// FR-POOL-036/037：探测通过后的路由使用规范名，渠道保留各 Key 的原始上游模型名。
func TestOnPassedCanonicalRouteKeepsRawUpstreamChannels(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", Options{})
	ctx := context.Background()
	if err := h.worker.OnPassed(ctx, h.token, "DeepSeek-V4.1-Flash", "chat"); err != nil {
		t.Fatalf("OnPassed upper-case raw: %v", err)
	}
	if err := h.worker.OnPassed(ctx, h.token, "deepseek-v4.1-flash", "chat"); err != nil {
		t.Fatalf("OnPassed lower-case raw: %v", err)
	}
	if _, err := h.store.CreateModelMapping(ctx, "vendor-flash", "DeepSeek-v4.1-flash"); err != nil {
		t.Fatalf("create mapping: %v", err)
	}
	if err := h.worker.OnPassed(ctx, h.token, "Vendor-Flash", "chat"); err != nil {
		t.Fatalf("OnPassed mapped alias: %v", err)
	}

	routes, err := h.store.ListRoutes(ctx)
	if err != nil {
		t.Fatalf("list routes: %v", err)
	}
	if len(routes) != 1 || routes[0].Name != "deepseek-v4.1-flash" {
		t.Fatalf("routes = %+v, want single canonical route", routes)
	}
	if len(routes[0].Channels) != 3 {
		t.Fatalf("channels = %+v, want 3 raw upstream variants on one route", routes[0].Channels)
	}
	raw := map[string]bool{}
	for _, ch := range routes[0].Channels {
		raw[ch.UpstreamModel] = true
	}
	for _, want := range []string{"DeepSeek-V4.1-Flash", "deepseek-v4.1-flash", "Vendor-Flash"} {
		if !raw[want] {
			t.Fatalf("raw upstream channel %q missing: %+v", want, routes[0].Channels)
		}
	}
}
