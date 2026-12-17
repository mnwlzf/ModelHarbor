package httpapi

import (
	"net/http"
	"testing"

	"modelharbor/internal/domain"
)

// 全局探测策略端点（FR-POOL-038/039；DEC-014）：GET 返回默认值、PUT 接受子集、
// 非法值明确拒绝（invalid_probe_settings），不静默夹紧。

func TestProbeSettingsGetDefaults(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodGet, "/api/v1/admin/settings/probe", requestOptions{auth: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings/probe = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
	}
	got := decode[domain.ProbeSettings](t, rec)
	if got != domain.DefaultProbeSettings() {
		t.Fatalf("未保存过设置时必须返回默认值：%+v", got)
	}
}

func TestProbeSettingsPutPartialKeepsOtherFields(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodPut, "/api/v1/admin/settings/probe", requestOptions{
		auth: true,
		body: `{"trafficDelayMinutes":0,"firstConcurrency":5,"firstEnabled":false}`,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /settings/probe = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
	}
	got := decode[domain.ProbeSettings](t, rec)
	if got.TrafficDelayMinutes != 0 || got.FirstConcurrency != 5 || got.FirstEnabled {
		t.Fatalf("PUT 未按请求生效：%+v", got)
	}
	if got.FirstSiteRatePerMinute != domain.DefaultProbeSettings().FirstSiteRatePerMinute {
		t.Fatalf("未提供的字段必须保持原值：%+v", got)
	}

	// 显式 0 必须能保存并读回（0 = 关闭延迟），不能被当成"未提供"。
	rec = env.do(t, env.root(), http.MethodGet, "/api/v1/admin/settings/probe", requestOptions{auth: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	again := decode[domain.ProbeSettings](t, rec)
	if again.TrafficDelayMinutes != 0 || again.FirstEnabled {
		t.Fatalf("读回与保存不一致：%+v", again)
	}
}

func TestProbeSettingsRejectsInvalidValues(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		name string
		body string
		code string
	}{
		{"越界", `{"firstConcurrency":99}`, "invalid_probe_settings"},
		{"负数", `{"trafficDelayMinutes":-1}`, "invalid_probe_settings"},
		{"每小时小于每分钟", `{"firstSiteRatePerMinute":30,"firstSiteRatePerHour":10}`, "invalid_probe_settings"},
		{"没有可更新字段", `{}`, "invalid_json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.do(t, env.root(), http.MethodPut, "/api/v1/admin/settings/probe", requestOptions{
				auth: true, body: tc.body,
			})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d，期望 400（body=%s）", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.code {
				t.Fatalf("错误码 = %q，期望 %q", code, tc.code)
			}
		})
	}

	// 被拒绝的请求不得落库。
	rec := env.do(t, env.root(), http.MethodGet, "/api/v1/admin/settings/probe", requestOptions{auth: true})
	got := decode[domain.ProbeSettings](t, rec)
	if got != domain.DefaultProbeSettings() {
		t.Fatalf("非法请求不应改变设置：%+v", got)
	}
}

func TestProbeSettingsRequiresAdmin(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodGet, "/api/v1/admin/settings/probe", requestOptions{})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无令牌 GET = %d，期望 401", rec.Code)
	}
}
