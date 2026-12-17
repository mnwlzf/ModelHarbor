package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"modelharbor/internal/domain"
)

func mustMap(t *testing.T, values ...any) {
	t.Helper()
	for i, v := range values {
		if err, ok := v.(error); ok && err != nil {
			t.Fatalf("arg %d: %v", i, err)
		}
	}
}

func seedMappingToken(t *testing.T, s *Store, name string) (domain.Site, domain.UpstreamToken) {
	t.Helper()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site-" + name, Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true})
	mustMap(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "account-" + name, Credential: "enc", Enabled: true})
	mustMap(t, err)
	token, err := s.CreateToken(ctx, domain.UpstreamToken{AccountID: account.ID, Name: "token-" + name, Credential: "enc", Enabled: true})
	mustMap(t, err)
	return site, token
}

func TestModelNameMappingCRUDAndValidation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	before, err := s.CatalogVersion(ctx)
	mustMap(t, err)

	m, err := s.CreateModelMapping(ctx, " Vendor-Flash ", " DeepSeek-V4.1-Flash ")
	mustMap(t, err)
	if m.ID <= 0 || m.Alias != "vendor-flash" || m.Target != "deepseek-v4.1-flash" ||
		m.CreatedAt.IsZero() || m.UpdatedAt.IsZero() {
		t.Fatalf("created mapping = %+v", m)
	}
	after, err := s.CatalogVersion(ctx)
	mustMap(t, err)
	if after <= before {
		t.Fatalf("catalog version = %d, want > %d", after, before)
	}
	resolver, err := s.ModelNameResolver(ctx)
	mustMap(t, err)
	if got := resolver.Canonical("VENDOR-FLASH"); got != "deepseek-v4.1-flash" {
		t.Fatalf("Canonical = %q", got)
	}

	if _, err := s.CreateModelMapping(ctx, "VENDOR-FLASH", "other"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate alias error = %v, want ErrDuplicate", err)
	}
	if _, err := s.CreateModelMapping(ctx, "", "x"); err == nil {
		t.Fatal("empty alias should be rejected")
	} else {
		var invalid *domain.ValidationError
		if !errors.As(err, &invalid) || invalid.Code != domain.CodeInvalidModelMapping {
			t.Fatalf("empty alias error = %v", err)
		}
	}

	chain, err := s.CreateModelMapping(ctx, "vendor-legacy", "Vendor-Flash")
	mustMap(t, err)
	resolver, err = s.ModelNameResolver(ctx)
	mustMap(t, err)
	if got := resolver.Canonical("vendor-legacy"); got != "deepseek-v4.1-flash" {
		t.Fatalf("chain Canonical = %q, want deepseek-v4.1-flash", got)
	}
	if _, err := s.CreateModelMapping(ctx, "deepseek-v4.1-flash", "vendor-legacy"); err == nil {
		t.Fatal("cycle should be rejected")
	}
	if _, err := s.UpdateModelMapping(ctx, m.ID, "vendor-flash", "vendor-legacy"); err == nil {
		t.Fatal("update creating cycle should be rejected")
	}
	if _, err := s.UpdateModelMapping(ctx, chain.ID, "VENDOR-FLASH", "vendor-flash"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("update duplicate alias error = %v, want ErrDuplicate", err)
	}
	updated, err := s.UpdateModelMapping(ctx, chain.ID, " Legacy-Name ", "Vendor-Flash")
	mustMap(t, err)
	if updated.Alias != "legacy-name" || updated.Target != "vendor-flash" || !updated.CreatedAt.Equal(chain.CreatedAt) {
		t.Fatalf("updated mapping = %+v", updated)
	}
	if _, err := s.UpdateModelMapping(ctx, 999999, "a", "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing error = %v, want ErrNotFound", err)
	}
	// 自映射允许保存，但不改变解析结果。
	self, err := s.CreateModelMapping(ctx, "Self-Alias", "self-alias")
	mustMap(t, err)
	resolver, err = s.ModelNameResolver(ctx)
	mustMap(t, err)
	if got := resolver.Canonical("SELF-ALIAS"); got != "self-alias" {
		t.Fatalf("self mapping canonical = %q", got)
	}
	mustMap(t, s.DeleteModelMapping(ctx, self.ID))
	mustMap(t, s.DeleteModelMapping(ctx, chain.ID))
	if err := s.DeleteModelMapping(ctx, chain.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing error = %v, want ErrNotFound", err)
	}
	resolver, err = s.ModelNameResolver(ctx)
	mustMap(t, err)
	if got := resolver.Canonical("legacy-name"); got != "legacy-name" {
		t.Fatalf("deleted mapping still active: %q", got)
	}
	items, err := s.ListModelMappings(ctx)
	mustMap(t, err)
	if len(items) != 1 || items[0].Alias != "vendor-flash" {
		t.Fatalf("mappings after deletes = %+v", items)
	}
}

func TestReconcileModelNamesMergesCaseVariantRoutes(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	_, tok1 := seedMappingToken(t, s, "one")
	_, tok2 := seedMappingToken(t, s, "two")
	now := nowString()

	// 模拟升级前的旧库：routes.name 大小写不同、各有一条原始模型名渠道。
	res, err := s.db.ExecContext(ctx, `INSERT INTO routes(name,strategy,enabled,created_at) VALUES(?,?,?,?)`,
		"DeepSeek-v4.1-Flash", domain.StrategyRoundRobin, 0, now)
	mustMap(t, err)
	upperRouteID, _ := res.LastInsertId()
	_, err = s.db.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id,settings,version) VALUES(?,?,1)`,
		upperRouteID, `{"strategy":"round_robin","maxAttempts":5,"timeoutSeconds":60,"allowConversion":true}`)
	mustMap(t, err)
	res, err = s.db.ExecContext(ctx, `INSERT INTO routes(name,strategy,enabled,created_at) VALUES(?,?,?,?)`,
		"deepseek-v4.1-flash", domain.StrategyPriority, 1, now)
	mustMap(t, err)
	lowerRouteID, _ := res.LastInsertId()
	_, err = s.db.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id,settings,version) VALUES(?,?,1)`,
		lowerRouteID, `{"strategy":"priority","maxAttempts":7,"timeoutSeconds":90,"allowConversion":false}`)
	mustMap(t, err)
	upperSettings := `{"inputPriceMicro":111000,"outputPriceMicro":222000,"priceSource":"manual"}`
	lowerSettings := `{"inputPriceMicro":333000,"outputPriceMicro":444000,"priceSource":"manual"}`
	_, err = s.db.ExecContext(ctx, `INSERT INTO route_channels(route_id,token_id,upstream_model,priority,enabled,settings) VALUES(?,?,?,?,1,?)`,
		upperRouteID, tok1.ID, "DeepSeek-v4.1-Flash", 2, upperSettings)
	mustMap(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO route_channels(route_id,token_id,upstream_model,priority,enabled,settings) VALUES(?,?,?,?,1,?)`,
		lowerRouteID, tok2.ID, "deepseek-v4.1-flash", 1, lowerSettings)
	mustMap(t, err)

	before, err := s.CatalogVersion(ctx)
	mustMap(t, err)
	mustMap(t, s.ReconcileModelNames(ctx))
	routes, err := s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 {
		t.Fatalf("routes after reconcile = %d, want 1: %+v", len(routes), routes)
	}
	route := routes[0]
	if route.ID != lowerRouteID || route.Name != "deepseek-v4.1-flash" {
		t.Fatalf("survivor route = %+v, want existing canonical route %d", route, lowerRouteID)
	}
	if route.Settings.MaxAttempts != 7 || route.Settings.Strategy != domain.StrategyPriority {
		t.Fatalf("survivor route settings changed: %+v", route.Settings)
	}
	if len(route.Channels) != 2 {
		t.Fatalf("channels after merge = %+v, want 2", route.Channels)
	}
	byRaw := map[string]domain.RouteChannel{}
	for _, ch := range route.Channels {
		byRaw[ch.UpstreamModel] = ch
	}
	up, ok := byRaw["DeepSeek-v4.1-Flash"]
	if !ok || up.TokenID != tok1.ID || up.Priority != 2 || up.Settings.InputPriceMicro == nil || *up.Settings.InputPriceMicro != 111000 {
		t.Fatalf("moved channel lost raw name/priority/price: %+v", up)
	}
	low, ok := byRaw["deepseek-v4.1-flash"]
	if !ok || low.TokenID != tok2.ID || low.Priority != 1 || low.Settings.InputPriceMicro == nil || *low.Settings.InputPriceMicro != 333000 {
		t.Fatalf("survivor channel changed: %+v", low)
	}
	after, err := s.CatalogVersion(ctx)
	mustMap(t, err)
	if after <= before {
		t.Fatalf("reconcile catalog version = %d, want > %d", after, before)
	}
	// 幂等：再次执行不新增版本、不再改路由。
	mustMap(t, s.ReconcileModelNames(ctx))
	again, err := s.CatalogVersion(ctx)
	mustMap(t, err)
	if again != after {
		t.Fatalf("idempotent reconcile bumped version %d -> %d", after, again)
	}
	routes, err = s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 || len(routes[0].Channels) != 2 {
		t.Fatalf("routes after second reconcile = %+v", routes)
	}
	// 模型目录与原始渠道名保持原样。
	models, err := s.ListTokenModels(ctx, tok1.ID)
	mustMap(t, err)
	if len(models) != 0 {
		t.Fatalf("unexpected token models: %+v", models)
	}
}

func TestModelMappingWritesMergeAndResplitRoutes(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	_, tok1 := seedMappingToken(t, s, "one")
	_, tok2 := seedMappingToken(t, s, "two")

	routeT, err := s.CreateRoute(ctx, "DeepSeek-V4.1-Flash", domain.StrategyPriority)
	mustMap(t, err)
	if routeT.Name != "deepseek-v4.1-flash" {
		t.Fatalf("created route name = %q, want canonical lowercase", routeT.Name)
	}
	chT, err := s.UpsertChannel(ctx, routeT.ID, tok1.ID, "DeepSeek-v4.1-Flash", 0)
	mustMap(t, err)
	err = s.UpdateChannelSettings(ctx, chT, domain.ChannelGatewaySettings{InputPriceMicro: ptrInt64(100000), OutputPriceMicro: ptrInt64(200000)})
	mustMap(t, err)

	routeV, err := s.CreateRoute(ctx, "Vendor-Flash", domain.StrategyPriority)
	mustMap(t, err)
	settings := domain.DefaultRouteSettings()
	settings.Strategy = domain.StrategyRoundRobin
	settings.MaxAttempts = 5
	_, err = s.UpdateRouteSettings(ctx, routeV.ID, settings, 0)
	mustMap(t, err)
	chV, err := s.UpsertChannel(ctx, routeV.ID, tok2.ID, "Vendor-Flash", 3)
	mustMap(t, err)
	err = s.UpdateChannelSettings(ctx, chV, domain.ChannelGatewaySettings{InputPriceMicro: ptrInt64(300000), OutputPriceMicro: ptrInt64(400000)})
	mustMap(t, err)

	m, err := s.CreateModelMapping(ctx, "vendor-flash", "deepseek-v4.1-flash")
	mustMap(t, err)
	routes, err := s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 || routes[0].Name != "deepseek-v4.1-flash" {
		t.Fatalf("routes after mapping = %+v, want one merged canonical route", routes)
	}
	if len(routes[0].Channels) != 2 {
		t.Fatalf("merged channels = %+v, want 2", routes[0].Channels)
	}
	for _, ch := range routes[0].Channels {
		switch ch.UpstreamModel {
		case "DeepSeek-v4.1-Flash":
			if ch.TokenID != tok1.ID || ch.Priority != 0 || *ch.Settings.InputPriceMicro != 100000 {
				t.Fatalf("target channel changed: %+v", ch)
			}
		case "Vendor-Flash":
			if ch.TokenID != tok2.ID || ch.Priority != 3 || *ch.Settings.InputPriceMicro != 300000 {
				t.Fatalf("moved channel changed: %+v", ch)
			}
		default:
			t.Fatalf("unexpected channel raw name: %+v", ch)
		}
	}
	// 再写一个链式映射，仍归同一目标。
	legacy, err := s.CreateModelMapping(ctx, "vendor-legacy", "Vendor-Flash")
	mustMap(t, err)
	if r, err := s.GetRouteByName(ctx, "VENDOR-LEGACY"); err != nil || r.Name != "deepseek-v4.1-flash" {
		t.Fatalf("GetRouteByName via chain = %+v, %v", r, err)
	}
	mustMap(t, s.DeleteModelMapping(ctx, legacy.ID))
	mustMap(t, s.DeleteModelMapping(ctx, m.ID))
	routes, err = s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 2 {
		t.Fatalf("routes after deleting mapping = %+v, want 2", routes)
	}
	byName := map[string]domain.Route{}
	for _, r := range routes {
		byName[r.Name] = r
	}
	lowerRoute, ok1 := byName["deepseek-v4.1-flash"]
	vendorRoute, ok2 := byName["vendor-flash"]
	if !ok1 || !ok2 || len(lowerRoute.Channels) != 1 || len(vendorRoute.Channels) != 1 {
		t.Fatalf("resplit routes = %+v", routes)
	}
	if lowerRoute.Channels[0].UpstreamModel != "DeepSeek-v4.1-Flash" || lowerRoute.Channels[0].Priority != 0 {
		t.Fatalf("resplit lower channel = %+v", lowerRoute.Channels[0])
	}
	if vendorRoute.Channels[0].UpstreamModel != "Vendor-Flash" || vendorRoute.Channels[0].Priority != 3 {
		t.Fatalf("resplit vendor channel = %+v", vendorRoute.Channels[0])
	}
}

func TestModelMappingReconcileTombstones(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	route, err := s.CreateRoute(ctx, "Alt-Old", domain.StrategyPriority)
	mustMap(t, err)
	mustMap(t, s.DeleteRoute(ctx, route.ID))
	if tomb, err := s.IsRouteTombstoned(ctx, "alt-old"); err != nil || !tomb {
		t.Fatalf("tombstone before mapping = %v, %v", tomb, err)
	}
	m, err := s.CreateModelMapping(ctx, "Alt-Old", "DeepSeek-v4.1-Flash")
	mustMap(t, err)
	if tomb, err := s.IsRouteTombstoned(ctx, "ALT-OLD"); err != nil || !tomb {
		t.Fatalf("tombstone via alias after mapping = %v, %v", tomb, err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM route_tombstones WHERE name='deepseek-v4.1-flash'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("canonical tombstone count = %d, err=%v", n, err)
	}
	mustMap(t, s.DeleteModelMapping(ctx, m.ID))
	// 删除映射后墓碑仍是规范名，不会因别名消失而复活。
	if tomb, err := s.IsRouteTombstoned(ctx, "Alt-Old"); err != nil || !tomb {
		t.Fatalf("tombstone after mapping delete = %v, %v", tomb, err)
	}
}

func TestModelMappingRetargetRemovesOldEmptyRoute(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	_, tok := seedMappingToken(t, s, "retarget")
	route, err := s.CreateRoute(ctx, "Vendor-Flash", domain.StrategyPriority)
	mustMap(t, err)
	_, err = s.UpsertChannel(ctx, route.ID, tok.ID, "Vendor-Flash", 2)
	mustMap(t, err)

	m, err := s.CreateModelMapping(ctx, "vendor-flash", "deepseek-v4.1-flash")
	mustMap(t, err)
	routes, err := s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 || routes[0].Name != "deepseek-v4.1-flash" || len(routes[0].Channels) != 1 {
		t.Fatalf("routes after first mapping = %+v", routes)
	}
	// 修改目标：渠道随原始名迁到新目标；旧目标已无渠道，不应留下空路由。
	updated, err := s.UpdateModelMapping(ctx, m.ID, "vendor-flash", "other-model")
	mustMap(t, err)
	if updated.Target != "other-model" {
		t.Fatalf("updated target = %q", updated.Target)
	}
	routes, err = s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 || routes[0].Name != "other-model" || len(routes[0].Channels) != 1 ||
		routes[0].Channels[0].UpstreamModel != "Vendor-Flash" || routes[0].Channels[0].Priority != 2 {
		t.Fatalf("routes after retarget = %+v, want only other-model with raw channel", routes)
	}
	// 删除映射后按小写基础名重新拆分，渠道设置仍在。
	mustMap(t, s.DeleteModelMapping(ctx, m.ID))
	routes, err = s.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 || routes[0].Name != "vendor-flash" || len(routes[0].Channels) != 1 ||
		routes[0].Channels[0].UpstreamModel != "Vendor-Flash" || routes[0].Channels[0].Priority != 2 {
		t.Fatalf("routes after delete retargeted mapping = %+v", routes)
	}
}

func TestOpenReconcilesLegacyModelRoutesIdempotently(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	mustMap(t, err)
	_, tok := seedMappingToken(t, s, "legacy")
	now := nowString()
	res, err := s.db.ExecContext(ctx, `INSERT INTO routes(name,strategy,enabled,created_at) VALUES(?,?,1,?)`,
		"DeepSeek-v4.1-Flash", domain.StrategyPriority, now)
	mustMap(t, err)
	upperID, _ := res.LastInsertId()
	_, err = s.db.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id,settings,version) VALUES(?,?,1)`,
		upperID, `{"strategy":"priority","maxAttempts":3,"timeoutSeconds":300}`)
	mustMap(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO route_channels(route_id,token_id,upstream_model,priority,enabled,settings) VALUES(?,?,?,0,1,'{}')`,
		upperID, tok.ID, "DeepSeek-v4.1-Flash")
	mustMap(t, err)
	mustMap(t, s.Close())

	reopened, err := Open(path)
	mustMap(t, err)
	routes, err := reopened.ListRoutes(ctx)
	mustMap(t, err)
	if len(routes) != 1 || routes[0].Name != "deepseek-v4.1-flash" || len(routes[0].Channels) != 1 ||
		routes[0].Channels[0].UpstreamModel != "DeepSeek-v4.1-Flash" {
		t.Fatalf("routes after reopen = %+v, want merged canonical route with raw channel", routes)
	}
	version, err := reopened.CatalogVersion(ctx)
	mustMap(t, err)
	mustMap(t, reopened.Close())
	// 再次打开已归一的库：不重复改名/迁移，不额外递增目录版本。
	again, err := Open(path)
	mustMap(t, err)
	defer again.Close()
	after, err := again.CatalogVersion(ctx)
	mustMap(t, err)
	if after != version {
		t.Fatalf("idempotent reopen bumped catalog version %d -> %d", version, after)
	}
}

func TestModelMappingAppliesToHistoricalRequestsAndReports(t *testing.T) {
	ctx := context.Background()
	f := newReportFixture(t)
	seed := f.seedDefault()
	_, err := f.store.CreateModelMapping(ctx, "Vendor-Flash", "DeepSeek-V4.1-Flash")
	mustMap(t, err)
	const canonical = "deepseek-v4.1-flash"
	day := "2026-12-15"
	at := FormatTime(f.now)

	req1 := f.newRequest(seed.keyID)
	req2 := f.newRequest(seed.keyID)
	for i, raw := range []string{"DeepSeek-v4.1-flash", "Vendor-Flash"} {
		reqID := req1
		if i == 1 {
			reqID = req2
		}
		f.insertBilling(rptBillingRow{
			requestID: reqID, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
			model: raw, day: day, status: domain.BillingStatusMatched, matchedAt: at,
			billing: rptMatchedBilling("1", "1.2", "0.5", "0.3", "0", "0", "1", "10", "5", "0", "0"),
		})
	}
	f.insertChannel(seed.tokenID, "Vendor-Flash", domain.ChannelGatewaySettings{
		InputPriceMicro: rptI64(1000000), OutputPriceMicro: rptI64(2000000),
	})
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "DeepSeek-V4.1-Flash", at: at,
		costUSD: rptStr("0.25"), costSource: domain.CostSourceActual, input: rptI64(10), output: rptI64(5),
	})
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "Vendor-Flash", at: at,
		costUSD: rptStr("0.5"), costSource: domain.CostSourceActual, input: rptI64(20), output: rptI64(10),
	})

	filter := ReportFilter{Start: day, End: day, Model: "VENDOR-FLASH"}
	cons, err := f.store.ConsumptionReport(ctx, filter, f.now, f.loc)
	mustMap(t, err)
	if len(cons.Models) != 1 || cons.Models[0].Name != canonical {
		t.Fatalf("consumption models = %+v, want one %q", cons.Models, canonical)
	}
	m := cons.Models[0]
	if m.Matched != 2 || m.Requests != 2 || m.Probe.Calls != 2 || m.Probe.Input != 30 || m.Probe.Output != 15 {
		t.Fatalf("consumption group merged counts = %+v", m.ConsumptionTotals)
	}
	if m.CombinedActualUSD == nil || *m.CombinedActualUSD != "2.75" {
		t.Fatalf("combined actual = %v, want 2.75 (2 business + 0.75 probe)", m.CombinedActualUSD)
	}
	records, err := f.store.ConsumptionRecords(ctx, filter, f.now, f.loc, 1, 20)
	mustMap(t, err)
	if records.Total != 2 || len(records.Items) != 2 {
		t.Fatalf("consumption records total/items = %d/%d, want 2/2", records.Total, len(records.Items))
	}
	for _, rec := range records.Items {
		if rec.Model != canonical {
			t.Fatalf("record model = %q, want %q", rec.Model, canonical)
		}
	}

	price, err := f.store.PricingReport(ctx, filter, f.now, f.loc)
	mustMap(t, err)
	if len(price.Models) != 1 || price.Models[0].Model != canonical || price.Models[0].Rows != 2 {
		t.Fatalf("pricing models = %+v, want one canonical group with 2 rows", price.Models)
	}
	if len(price.Upstreams) != 1 || price.Upstreams[0].Model != canonical {
		t.Fatalf("pricing upstreams = %+v", price.Upstreams)
	}
	if price.Upstreams[0].Configured == nil || price.Upstreams[0].Configured.Status != domain.PricingConfigOK {
		t.Fatalf("configured price did not match canonical model: %+v", price.Upstreams[0].Configured)
	}
	series, err := f.store.PricingSeries(ctx, filter, f.now, f.loc)
	mustMap(t, err)
	if series.Model != canonical || len(series.Levels) == 0 {
		t.Fatalf("pricing series model = %q, levels=%d, want %q with levels", series.Model, len(series.Levels), canonical)
	}
	recordsPage, err := f.store.PricingRecords(ctx, filter, f.now, f.loc, 1, 20)
	mustMap(t, err)
	if recordsPage.Total != 2 {
		t.Fatalf("pricing records total = %d, want 2", recordsPage.Total)
	}
	for _, rec := range recordsPage.Items {
		if rec.Model != canonical {
			t.Fatalf("pricing record model = %q, want %q", rec.Model, canonical)
		}
	}

	cache, err := f.store.CacheReport(ctx, filter, f.now, f.loc)
	mustMap(t, err)
	if len(cache.Models) != 1 || cache.Models[0].Name != canonical {
		t.Fatalf("cache models = %+v, want one %q", cache.Models, canonical)
	}

	// 历史请求记录：原始大小写/别名在读取与筛选时统一为规范名。
	for _, raw := range []string{"DeepSeek-v4.1-flash", "Vendor-Flash"} {
		data, _ := json.Marshal(domain.RequestData{Model: raw, Decision: domain.Decision{Candidates: []domain.Candidate{{PublicModel: raw}}}})
		_, err := f.store.db.ExecContext(ctx, `INSERT INTO proxy_requests(key_id,started_at,status,data) VALUES(?,?,?,?)`,
			seed.keyID, at, domain.RequestSucceeded, string(data))
		mustMap(t, err)
	}
	reqs, err := f.store.ListRequests(ctx, domain.RequestFilter{Model: "vendor-flash", Page: 1, PageSize: 20})
	mustMap(t, err)
	if len(reqs) != 2 {
		t.Fatalf("filtered historical requests = %d, want 2", len(reqs))
	}
	for _, rec := range reqs {
		if rec.Data.Model != canonical {
			t.Fatalf("historical request model = %q, want %q", rec.Data.Model, canonical)
		}
		if len(rec.Data.Decision.Candidates) != 1 || rec.Data.Decision.Candidates[0].PublicModel != canonical {
			t.Fatalf("historical candidate public model not canonical: %+v", rec.Data.Decision.Candidates)
		}
	}
	summary, err := f.store.SummarizeRequests(ctx, domain.RequestFilter{Model: "DeepSeek-v4.1-flash"})
	mustMap(t, err)
	if summary.Total != 2 || summary.Models[canonical] != 2 || len(summary.Models) != 1 {
		t.Fatalf("request summary models = %+v, want one canonical key with 2", summary.Models)
	}
}
