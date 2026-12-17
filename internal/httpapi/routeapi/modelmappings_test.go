package routeapi

import (
	"net/http"
	"strconv"
	"testing"

	"modelharbor/internal/domain"
	"time"
)

// FR-POOL-036/037：模型名称映射管理端点契约。
func TestModelMappingsCRUDAndErrors(t *testing.T) {
	f := newAPIFixture(t, 1)

	rec := f.do(t, http.MethodGet, "/api/v1/admin/model-mappings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list empty status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	if body["total"] != float64(0) {
		t.Fatalf("empty total = %v, want 0", body["total"])
	}
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("empty items = %#v, want []", body["items"])
	}

	rec = f.do(t, http.MethodPost, "/api/v1/admin/model-mappings", map[string]any{
		"alias": " Vendor-GPT ", "target": " GPT-Test ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create status = %d, body=%s", rec.Code, rec.Body.String())
	}
	created := decodeEnvelope(t, rec)
	id := int64(created["id"].(float64))
	if id <= 0 || created["alias"] != "vendor-gpt" || created["target"] != "gpt-test" ||
		created["createdAt"] == "" || created["updatedAt"] == "" {
		t.Fatalf("created mapping = %#v", created)
	}
	if _, ok := created["createdAt"].(string); !ok {
		t.Fatalf("createdAt not RFC3339 string: %#v", created["createdAt"])
	}

	rec = f.do(t, http.MethodPost, "/api/v1/admin/model-mappings", map[string]any{
		"alias": "VENDOR-GPT", "target": "another",
	})
	expectError(t, rec, http.StatusConflict, domain.CodeDuplicateModelMapping)

	rec = f.do(t, http.MethodPost, "/api/v1/admin/model-mappings", map[string]any{
		"alias": "gpt-test", "target": "vendor-gpt",
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidModelMapping)

	rec = f.do(t, http.MethodPost, "/api/v1/admin/model-mappings", map[string]any{
		"alias": " ", "target": "gpt-test",
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidModelMapping)

	rec = f.do(t, http.MethodPut, "/api/v1/admin/model-mappings/"+strconv.FormatInt(id, 10), map[string]any{
		"alias": " Vendor-GPT-2 ", "target": " GPT-Test ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, body=%s", rec.Code, rec.Body.String())
	}
	updated := decodeEnvelope(t, rec)
	if updated["id"] != float64(id) || updated["alias"] != "vendor-gpt-2" || updated["target"] != "gpt-test" {
		t.Fatalf("updated mapping = %#v", updated)
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/model-mappings", nil)
	body = decodeEnvelope(t, rec)
	if body["total"] != float64(1) {
		t.Fatalf("list total = %v, want 1", body["total"])
	}
	items := body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["alias"] != "vendor-gpt-2" {
		t.Fatalf("list items = %#v", items)
	}

	rec = f.do(t, http.MethodPut, "/api/v1/admin/model-mappings/999999", map[string]any{
		"alias": "missing", "target": "gpt-test",
	})
	expectError(t, rec, http.StatusNotFound, domain.CodeModelMappingNotFound)

	rec = f.do(t, http.MethodPut, "/api/v1/admin/model-mappings/not-a-number", map[string]any{
		"alias": "bad", "target": "gpt-test",
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidID)

	rec = f.do(t, http.MethodDelete, "/api/v1/admin/model-mappings/"+strconv.FormatInt(id, 10), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body=%s", rec.Code, rec.Body.String())
	}
	deleted := decodeEnvelope(t, rec)
	if deleted["deleted"] != true || deleted["id"] != float64(id) {
		t.Fatalf("delete response = %#v", deleted)
	}
	rec = f.do(t, http.MethodDelete, "/api/v1/admin/model-mappings/"+strconv.FormatInt(id, 10), nil)
	expectError(t, rec, http.StatusNotFound, domain.CodeModelMappingNotFound)
}

// FR-POOL-036：模型池与探测流程按规范名聚合原始大小写变体，原始证据行不被改写。
func TestModelPoolAndProbeFlowGroupCaseVariants(t *testing.T) {
	f := newAPIFixture(t, 1)
	validUntil := f.now.Add(24 * time.Hour)
	if err := f.store.UpsertProbe(t.Context(), domain.Probe{
		TokenID: f.token.ID, Model: "GPT-Test", Protocol: domain.ProtocolChat,
		Status: domain.ProbePassed, TestedAt: &f.now, ValidUntil: &validUntil,
	}); err != nil {
		t.Fatalf("upsert raw upper probe: %v", err)
	}
	eventID, err := f.store.AddProbeEvent(t.Context(), f.token.ID, "GPT-Test", domain.ProtocolChat,
		"discovery", domain.ProbePassed, 200, "", "", 12, f.now)
	if err != nil || eventID <= 0 {
		t.Fatalf("add raw upper event = %d, %v", eventID, err)
	}

	rec := f.do(t, http.MethodGet, "/api/v1/admin/model-pools", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("model-pools status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	models, _ := body["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("model-pools models = %#v, want one canonical group", body["models"])
	}
	model := models[0].(map[string]any)
	if model["model"] != f.model || model["total"] != float64(2) || model["healthy"] != float64(2) {
		t.Fatalf("model-pools group = %#v, want canonical %q total/healthy=2", model, f.model)
	}
	// 搜索别名/大小写同样命中规范组。
	rec = f.do(t, http.MethodGet, "/api/v1/admin/model-pools?search=GPT-TEST", nil)
	if rec.Code != http.StatusOK || len(decodeEnvelope(t, rec)["models"].([]any)) != 1 {
		t.Fatalf("case-insensitive model-pools search failed: %s", rec.Body.String())
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/matrix", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("matrix status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rows, _ := decodeEnvelope(t, rec)["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("matrix rows = %#v, want one canonical row", rows)
	}
	row := rows[0].(map[string]any)
	if row["model"] != f.model || row["protocol"] != domain.ProtocolChat || row["total"] != float64(2) {
		t.Fatalf("matrix row = %#v, want canonical %q chat total=2", row, f.model)
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("timeline status = %d, body=%s", rec.Code, rec.Body.String())
	}
	items, _ := decodeEnvelope(t, rec)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("timeline items = %#v, want one event", items)
	}
	item := items[0].(map[string]any)
	if item["type"] != "event" || item["model"] != f.model {
		t.Fatalf("timeline item = %#v, want event model canonical %q", item, f.model)
	}
	// 数据库中的原始证据行仍保留大写原始模型名。
	probes, err := f.store.ListProbesByToken(t.Context(), f.token.ID)
	if err != nil {
		t.Fatalf("list probes: %v", err)
	}
	rawSeen := false
	for _, p := range probes {
		if p.Model == "GPT-Test" {
			rawSeen = true
		}
	}
	if !rawSeen {
		t.Fatalf("raw probe model was rewritten: %+v", probes)
	}
}
