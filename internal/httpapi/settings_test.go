package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

const gatewaySettingsPath = "/api/v1/admin/settings/gateway"

// 路由由集成时在 server.go 注册；测试按同样的路径与鉴权包装复刻一份，让 GET/PUT
// 走真实的方法匹配和令牌校验，而不是直接调用 handler 绕过鉴权。
func settingsServer(t *testing.T) (http.Handler, *persistence.Store) {
	t.Helper()
	v, _ := secure.New(bytes.Repeat([]byte{9}, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "settings.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	srv := &Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+gatewaySettingsPath, srv.gatewaySettings)
	mux.HandleFunc("PUT "+gatewaySettingsPath, srv.gatewaySettings)
	return srv.auth(mux), store
}

func getGatewaySettings(t *testing.T, h http.Handler) gatewaySettingsView {
	t.Helper()
	w := request(h, http.MethodGet, gatewaySettingsPath, "", true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	var view gatewaySettingsView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view), w.Body.String())
	return view
}

func putGatewaySettings(t *testing.T, h http.Handler, body string) (*httptest.ResponseRecorder, gatewaySettingsView) {
	t.Helper()
	w := request(h, http.MethodPut, gatewaySettingsPath, body, true)
	var view gatewaySettingsView
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view), w.Body.String())
	}
	return w, view
}

// 默认值必须与文档一致：balanced、1h 熔断、7 天探测历史、60 分钟清理间隔。
func TestGatewaySettingsDefaults(t *testing.T) {
	// 两个只读项来自环境变量；清空以保证断言的是默认值而不是本机的环境。
	t.Setenv(persistence.ObsRetentionEnv, "")
	t.Setenv(disableWorkersEnv, "")
	h, _ := settingsServer(t)
	require.EqualValues(t, http.StatusUnauthorized, request(h, http.MethodGet, gatewaySettingsPath, "", false).Code)
	view := getGatewaySettings(t, h)
	require.Equal(t, persistence.GatePolicyBalanced, view.GatePolicy)
	require.Equal(t, "1h0m0s", view.CapabilitySoftTTL)
	require.EqualValues(t, 168, view.ProbeEventRetentionHours)
	require.EqualValues(t, 168, view.ProbeDecisionRetentionHours)
	require.EqualValues(t, 60, view.ProbePruneIntervalMinutes)
	require.EqualValues(t, persistence.ObsDefaultRetentionHours, view.ObservabilityRetentionHours)
	require.False(t, view.WorkersDisabled)
}

// PUT 改成 strict 后，响应、GET 与存储三方必须一致；空字符串恢复默认 balanced。
func TestGatewaySettingsPutGatePolicy(t *testing.T) {
	h, store := settingsServer(t)
	w, view := putGatewaySettings(t, h, `{"gatePolicy":"strict"}`)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, persistence.GatePolicyStrict, view.GatePolicy)
	require.Equal(t, persistence.GatePolicyStrict, getGatewaySettings(t, h).GatePolicy)
	policy, err := store.GatePolicy(context.Background())
	require.NoError(t, err)
	require.Equal(t, persistence.GatePolicyStrict, policy)

	w, view = putGatewaySettings(t, h, `{"gatePolicy":""}`)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, persistence.GatePolicyBalanced, view.GatePolicy)
	policy, err = store.GatePolicy(context.Background())
	require.NoError(t, err)
	require.Equal(t, persistence.GatePolicyBalanced, policy)
}

// duration 字符串按存储层的规范格式回显（2h -> 2h0m0s），前端不必自己格式化。
func TestGatewaySettingsPutSoftTTL(t *testing.T) {
	h, store := settingsServer(t)
	w, view := putGatewaySettings(t, h, `{"capabilitySoftTtl":"2h"}`)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "2h0m0s", view.CapabilitySoftTTL)
	require.Equal(t, "2h0m0s", getGatewaySettings(t, h).CapabilitySoftTTL)
	window, err := store.SoftCapabilityTTL(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2*time.Hour, window)
}

// 非法值一律 400 且整条请求不落库：合法的 gatePolicy 不能因为同请求里 softTtl 非法
// 而先被写进去，否则管理端会看到「报错了但值变了」。
func TestGatewaySettingsRejectsInvalidValues(t *testing.T) {
	h, store := settingsServer(t)
	require.EqualValues(t, http.StatusOK, request(h, http.MethodPut, gatewaySettingsPath, `{"gatePolicy":"strict","capabilitySoftTtl":"2h"}`, true).Code)
	for _, sample := range []struct{ body, code string }{
		{`{"gatePolicy":"yolo"}`, "invalid_gate_policy"},
		{`{"capabilitySoftTtl":"0s"}`, "invalid_soft_ttl"},
		{`{"capabilitySoftTtl":"-1h"}`, "invalid_soft_ttl"},
		{`{"capabilitySoftTtl":"999h"}`, "invalid_soft_ttl"},
		{`{"capabilitySoftTtl":"soon"}`, "invalid_soft_ttl"},
		{`{"gatePolicy":"balanced","capabilitySoftTtl":"0s"}`, "invalid_soft_ttl"},
	} {
		w := request(h, http.MethodPut, gatewaySettingsPath, sample.body, true)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s -> %s", sample.body, w.Body.String())
		require.Contains(t, w.Body.String(), sample.code, sample.body)
		view := getGatewaySettings(t, h)
		require.Equal(t, persistence.GatePolicyStrict, view.GatePolicy, sample.body)
		require.Equal(t, "2h0m0s", view.CapabilitySoftTTL, sample.body)
	}
	policy, err := store.GatePolicy(context.Background())
	require.NoError(t, err)
	require.Equal(t, persistence.GatePolicyStrict, policy)
	window, err := store.SoftCapabilityTTL(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2*time.Hour, window)
}

// 两个字段都省略时是幂等读：{} 和空 body 都返回 200 与当前值。
func TestGatewaySettingsEmptyPutIsIdempotent(t *testing.T) {
	h, _ := settingsServer(t)
	require.EqualValues(t, http.StatusOK, request(h, http.MethodPut, gatewaySettingsPath, `{"gatePolicy":"strict"}`, true).Code)
	for _, body := range []string{`{}`, ``} {
		w, view := putGatewaySettings(t, h, body)
		require.EqualValues(t, http.StatusOK, w.Code, "%q -> %s", body, w.Body.String())
		require.Equal(t, persistence.GatePolicyStrict, view.GatePolicy, body)
		require.Equal(t, "1h0m0s", view.CapabilitySoftTTL, body)
	}
}

// 保留期来自配置/环境变量，管理端只能看：整块表单回传时被忽略，值保持不变。
func TestGatewaySettingsRetentionIsReadOnly(t *testing.T) {
	t.Setenv(persistence.ObsRetentionEnv, "")
	t.Setenv(disableWorkersEnv, "")
	h, store := settingsServer(t)
	store.SetProbeRetention(persistence.ProbeRetention{EventHours: 24, DecisionHours: 48, PruneInterval: 15 * time.Minute})
	view := getGatewaySettings(t, h)
	require.EqualValues(t, 24, view.ProbeEventRetentionHours)
	require.EqualValues(t, 48, view.ProbeDecisionRetentionHours)
	require.EqualValues(t, 15, view.ProbePruneIntervalMinutes)

	w, view := putGatewaySettings(t, h, `{"gatePolicy":"strict","probeEventRetentionHours":1,"probeDecisionRetentionHours":1,"probePruneIntervalMinutes":1,"observabilityRetentionHours":1,"workersDisabled":true}`)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, persistence.GatePolicyStrict, view.GatePolicy)
	require.EqualValues(t, 24, view.ProbeEventRetentionHours)
	require.EqualValues(t, 48, view.ProbeDecisionRetentionHours)
	require.EqualValues(t, 15, view.ProbePruneIntervalMinutes)
	require.EqualValues(t, persistence.ObsDefaultRetentionHours, view.ObservabilityRetentionHours)
	require.False(t, view.WorkersDisabled)
}

// workersDisabled 只读展示 MODELHARBOR_DISABLE_WORKERS，取值集合与 config.boolean 一致；
// 无法识别的值按 false 展示（启动时那种严格校验不搬到查询接口上）。
func TestGatewaySettingsWorkersDisabledFollowsEnv(t *testing.T) {
	h, _ := settingsServer(t)
	for _, sample := range []struct {
		raw  string
		want bool
	}{{"", false}, {"0", false}, {"off", false}, {"TRUE", true}, {"yes", true}, {"on", true}, {"1", true}, {"maybe", false}} {
		t.Setenv(disableWorkersEnv, sample.raw)
		require.Equal(t, sample.want, getGatewaySettings(t, h).WorkersDisabled, sample.raw)
	}
}
