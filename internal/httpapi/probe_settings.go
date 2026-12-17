package httpapi

import (
	"net/http"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/observability"
)

// 全局探测策略（FR-POOL-038/039；DEC-014）：
//   - GET  /api/v1/admin/settings/probe  返回完整对象（未保存过返回默认值）
//   - PUT  /api/v1/admin/settings/probe  接受任意子集（未提供的字段保持不变），返回完整对象
//
// 非法值一律 400 invalid_probe_settings，不静默夹紧到边界（AGENTS §3.3）。

// probeSettingsInput 用指针区分"未提供"与"显式取值"；0 与 false 都是合法取值。
type probeSettingsInput struct {
	TrafficDelayMinutes *int  `json:"trafficDelayMinutes"`
	FirstEnabled        *bool `json:"firstEnabled"`

	FirstIntervalSeconds   *int `json:"firstIntervalSeconds"`
	FirstConcurrency       *int `json:"firstConcurrency"`
	FirstTimeoutSeconds    *int `json:"firstTimeoutSeconds"`
	FirstSiteRatePerMinute *int `json:"firstSiteRatePerMinute"`
	FirstSiteRatePerHour   *int `json:"firstSiteRatePerHour"`
	FirstKeyDailyLimit     *int `json:"firstKeyDailyLimit"`
	FirstQueueTTLHours     *int `json:"firstQueueTtlHours"`
	FirstMaxAttempts       *int `json:"firstMaxAttempts"`
	FirstRetryDelayMinutes *int `json:"firstRetryDelayMinutes"`
	FirstMaxOutputTokens   *int `json:"firstMaxOutputTokens"`
	FirstValidityHours     *int `json:"firstValidityHours"`
}

const (
	codeInvalidProbeSettings = "invalid_probe_settings"
)

func (c *Core) handleGetProbeSettings(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil {
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储未初始化")
		return
	}
	settings, err := c.Store.GetProbeSettings(r.Context())
	if err != nil {
		if c.Logger != nil {
			c.Logger.Error("management.probe_settings_read_failed", "error_class", observability.ErrorClass(err))
		}
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测策略失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, settings)
}

func (c *Core) handlePutProbeSettings(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil {
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储未初始化")
		return
	}
	var in probeSettingsInput
	if err := httpx.Decode(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "请求体非法："+err.Error())
		return
	}
	current, err := c.Store.GetProbeSettings(r.Context())
	if err != nil {
		if c.Logger != nil {
			c.Logger.Error("management.probe_settings_read_failed", "error_class", observability.ErrorClass(err))
		}
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测策略失败")
		return
	}

	provided := false
	applyInt := func(target *int, value *int) {
		if value != nil {
			*target = *value
			provided = true
		}
	}
	applyInt(&current.TrafficDelayMinutes, in.TrafficDelayMinutes)
	if in.FirstEnabled != nil {
		current.FirstEnabled = *in.FirstEnabled
		provided = true
	}
	applyInt(&current.FirstIntervalSeconds, in.FirstIntervalSeconds)
	applyInt(&current.FirstConcurrency, in.FirstConcurrency)
	applyInt(&current.FirstTimeoutSeconds, in.FirstTimeoutSeconds)
	applyInt(&current.FirstSiteRatePerMinute, in.FirstSiteRatePerMinute)
	applyInt(&current.FirstSiteRatePerHour, in.FirstSiteRatePerHour)
	applyInt(&current.FirstKeyDailyLimit, in.FirstKeyDailyLimit)
	applyInt(&current.FirstQueueTTLHours, in.FirstQueueTTLHours)
	applyInt(&current.FirstMaxAttempts, in.FirstMaxAttempts)
	applyInt(&current.FirstRetryDelayMinutes, in.FirstRetryDelayMinutes)
	applyInt(&current.FirstMaxOutputTokens, in.FirstMaxOutputTokens)
	applyInt(&current.FirstValidityHours, in.FirstValidityHours)

	if !provided {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "没有可更新的字段")
		return
	}
	if message := validateProbeSettings(current); message != "" {
		httpx.WriteError(w, http.StatusBadRequest, codeInvalidProbeSettings, message)
		return
	}
	if err := c.Store.PutProbeSettings(r.Context(), current); err != nil {
		if c.Logger != nil {
			c.Logger.Error("management.probe_settings_write_failed", "error_class", observability.ErrorClass(err))
		}
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "保存探测策略失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, current)
}

// validateProbeSettings 返回第一条越界说明；全部合法时返回空串。
func validateProbeSettings(s domain.ProbeSettings) string {
	type bound struct {
		name     string
		value    int
		min, max int
	}
	checks := []bound{
		{"trafficDelayMinutes", s.TrafficDelayMinutes, domain.ProbeTrafficDelayMin, domain.ProbeTrafficDelayMax},
		{"firstIntervalSeconds", s.FirstIntervalSeconds, domain.ProbeFirstIntervalMin, domain.ProbeFirstIntervalMax},
		{"firstConcurrency", s.FirstConcurrency, domain.ProbeFirstConcurrencyMin, domain.ProbeFirstConcurrencyMax},
		{"firstTimeoutSeconds", s.FirstTimeoutSeconds, domain.ProbeFirstTimeoutMin, domain.ProbeFirstTimeoutMax},
		{"firstSiteRatePerMinute", s.FirstSiteRatePerMinute, domain.ProbeFirstRatePerMinuteMin, domain.ProbeFirstRatePerMinuteMax},
		{"firstSiteRatePerHour", s.FirstSiteRatePerHour, domain.ProbeFirstRatePerHourMin, domain.ProbeFirstRatePerHourMax},
		{"firstKeyDailyLimit", s.FirstKeyDailyLimit, 0, domain.ProbeFirstKeyDailyLimitMax},
		{"firstQueueTtlHours", s.FirstQueueTTLHours, domain.ProbeFirstQueueTTLMin, domain.ProbeFirstQueueTTLMax},
		{"firstMaxAttempts", s.FirstMaxAttempts, domain.ProbeFirstMaxAttemptsMin, domain.ProbeFirstMaxAttemptsMax},
		{"firstRetryDelayMinutes", s.FirstRetryDelayMinutes, domain.ProbeFirstRetryDelayMin, domain.ProbeFirstRetryDelayMax},
		{"firstMaxOutputTokens", s.FirstMaxOutputTokens, domain.ProbeFirstMaxOutputTokensMin, domain.ProbeFirstMaxOutputTokensMax},
		{"firstValidityHours", s.FirstValidityHours, domain.ProbeFirstValidityMin, domain.ProbeFirstValidityMax},
	}
	for _, check := range checks {
		if check.value < check.min || check.value > check.max {
			return check.name + " 超出允许范围"
		}
	}
	if s.FirstSiteRatePerHour < s.FirstSiteRatePerMinute {
		return "firstSiteRatePerHour 不能小于 firstSiteRatePerMinute"
	}
	return ""
}
