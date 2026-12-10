package httpapi

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"modelharbor/internal/persistence"
)

// maxSoftCapabilityTTL 与 persistence.SetSoftCapabilityTTL 的上限保持一致：管理端先
// 自己判一次，才能给出 invalid_soft_ttl 这种可读的 400，而不是落到存储层报 500。
const maxSoftCapabilityTTL = 7 * 24 * time.Hour

// disableWorkersEnv 只用于展示后台循环是否被关闭；真正的开关仍由 config 在启动时判定。
const disableWorkersEnv = "MODELHARBOR_DISABLE_WORKERS"

// gatewaySettingsView 是 GET /settings/gateway 的完整响应，也是 PUT 的返回体：
// 前端一次请求就能刷新整块表单，不必再发一次 GET。
type gatewaySettingsView struct {
	GatePolicy                  string `json:"gatePolicy"`
	CapabilitySoftTTL           string `json:"capabilitySoftTtl"`
	ProbeEventRetentionHours    int64  `json:"probeEventRetentionHours"`
	ProbeDecisionRetentionHours int64  `json:"probeDecisionRetentionHours"`
	ProbePruneIntervalMinutes   int64  `json:"probePruneIntervalMinutes"`
	ObservabilityRetentionHours int64  `json:"observabilityRetentionHours"`
	WorkersDisabled             bool   `json:"workersDisabled"`
}

// gatewaySettings 是「全局策略设置」的唯一入口。可改的只有两项（gate.policy、
// capability.softTtl）；保留期来自环境变量、要重启进程才生效，所以这里只读展示，
// PUT 静默忽略这些字段而不是报错，避免旧前端带着整块表单提交时被拒绝。
func (s *Server) gatewaySettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		var in struct {
			GatePolicy        *string `json:"gatePolicy"`
			CapabilitySoftTTL *string `json:"capabilitySoftTtl"`
			// 只读字段允许回传但被忽略：它们来自环境变量、要重启进程才生效。
			// 接受整块表单，前端就能把 GET 的结果原样 PUT 回来，而不会被本包的
			// 严格解码（DisallowUnknownFields）挡成 invalid_json。
			ProbeEventRetentionHours    *int64 `json:"probeEventRetentionHours"`
			ProbeDecisionRetentionHours *int64 `json:"probeDecisionRetentionHours"`
			ProbePruneIntervalMinutes   *int64 `json:"probePruneIntervalMinutes"`
			ObservabilityRetentionHours *int64 `json:"observabilityRetentionHours"`
			WorkersDisabled             *bool  `json:"workersDisabled"`
		}
		// 指针区分「未提交」和「提交了空值」；空 body 与 {} 等价，两个可写字段都
		// 省略时就是一次幂等读，返回当前值。
		if !decodeOptional(w, r, &in, true) {
			return
		}
		policy, window := "", time.Duration(0)
		if in.GatePolicy != nil {
			policy = strings.ToLower(strings.TrimSpace(*in.GatePolicy))
			// 空值等于恢复默认 balanced，与 SetGatePolicy 的语义一致。
			if policy != "" && policy != persistence.GatePolicyBalanced && policy != persistence.GatePolicyStrict {
				problem(w, 400, "invalid_gate_policy", "证据门策略只支持 balanced 或 strict，留空恢复默认 balanced")
				return
			}
		}
		if in.CapabilitySoftTTL != nil {
			parsed, err := time.ParseDuration(strings.TrimSpace(*in.CapabilitySoftTTL))
			if err != nil || parsed <= 0 || parsed > maxSoftCapabilityTTL {
				problem(w, 400, "invalid_soft_ttl", "软能力熔断时长应为 1ns–168h 的 Go duration，例如 30m 或 2h")
				return
			}
			window = parsed
		}
		// 两个字段先全部校验再落库：否则一个合法的 gatePolicy 会先写进去，紧接着
		// 一个非法的 softTtl 返回 400，管理端看到的就是「报错了但值变了」。
		if in.GatePolicy != nil {
			if err := s.Store.SetGatePolicy(r.Context(), policy); err != nil {
				s.internal(w, err)
				return
			}
		}
		if in.CapabilitySoftTTL != nil {
			if err := s.Store.SetSoftCapabilityTTL(r.Context(), window); err != nil {
				s.internal(w, err)
				return
			}
		}
	}
	view, err := s.gatewaySettingsState(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, view)
}

// gatewaySettingsState 读当前生效值。gatePolicy/softTtl 走数据库（未设置时由
// persistence 回落到默认），保留期由配置/环境变量解析，展示与清理循环读的是同一份。
func (s *Server) gatewaySettingsState(ctx context.Context) (gatewaySettingsView, error) {
	policy, err := s.Store.GatePolicy(ctx)
	if err != nil {
		return gatewaySettingsView{}, err
	}
	window, err := s.Store.SoftCapabilityTTL(ctx)
	if err != nil {
		return gatewaySettingsView{}, err
	}
	retention := s.Store.ProbeRetentionPolicy()
	return gatewaySettingsView{
		GatePolicy:                  policy,
		CapabilitySoftTTL:           window.String(),
		ProbeEventRetentionHours:    retention.EventHours,
		ProbeDecisionRetentionHours: retention.DecisionHours,
		ProbePruneIntervalMinutes:   int64(retention.PruneInterval / time.Minute),
		ObservabilityRetentionHours: persistence.ObservabilityRetentionHours(),
		WorkersDisabled:             workersDisabled(),
	}, nil
}

// workersDisabled 沿用 config.boolean 的取值集合，但把无法识别的值当作 false：这是
// 只读展示，启动时那种「拼错就拒绝启动」的严格性不该搬到查询接口上。
func workersDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(disableWorkersEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
