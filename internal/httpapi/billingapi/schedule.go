package billingapi

import (
	"context"
	"errors"
	"net/http"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/observability"
)

// Pointer fields distinguish an explicit zero from an omitted or null field.
type scheduleInput struct {
	FirstReadDelaySeconds *int `json:"firstReadDelaySeconds"`
	PageIntervalSeconds   *int `json:"pageIntervalSeconds"`
	JitterSeconds         *int `json:"jitterSeconds"`
	RoundIntervalSeconds  *int `json:"roundIntervalSeconds"`
	AccountBudgetPerHour  *int `json:"accountBudgetPerHour"`
	OriginBudgetPerHour   *int `json:"originBudgetPerHour"`
}

func (h *handlers) handleGetBillingSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	schedule, err := h.store.GetBillingSchedule(ctx)
	if err != nil {
		h.writeScheduleFailure(w, r, "management.billing_schedule_read_failed", "读取账单采集设置失败", err)
		return
	}
	if schedule == nil {
		schedule = &h.scheduleFallback
	}
	h.writeJSON(w, schedule)
}

func (h *handlers) handlePutBillingSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	var input scheduleInput
	if err := httpx.Decode(w, r, &input, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "请求体必须是包含六个整数字段的 JSON 对象")
		return
	}
	if input.FirstReadDelaySeconds == nil || input.PageIntervalSeconds == nil || input.JitterSeconds == nil ||
		input.RoundIntervalSeconds == nil || input.AccountBudgetPerHour == nil || input.OriginBudgetPerHour == nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidBillingSchedule, "必须提供全部六个账单采集设置字段")
		return
	}
	schedule := domain.BillingSchedule{
		FirstReadDelaySeconds: *input.FirstReadDelaySeconds, PageIntervalSeconds: *input.PageIntervalSeconds,
		JitterSeconds: *input.JitterSeconds, RoundIntervalSeconds: *input.RoundIntervalSeconds,
		AccountBudgetPerHour: *input.AccountBudgetPerHour, OriginBudgetPerHour: *input.OriginBudgetPerHour,
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	if err := h.store.SetBillingSchedule(ctx, schedule); err != nil {
		var invalid *domain.ValidationError
		if errors.As(err, &invalid) {
			httpx.WriteError(w, http.StatusBadRequest, invalid.Code, invalid.Message)
			return
		}
		h.writeScheduleFailure(w, r, "management.billing_schedule_write_failed", "保存账单采集设置失败", err)
		return
	}
	h.writeJSON(w, schedule)
}

func (h *handlers) writeScheduleFailure(w http.ResponseWriter, r *http.Request, event, message string, err error) {
	if h.logger != nil {
		h.logger.Error(event, "request_id", httpx.RequestID(r), "error_class", observability.ErrorClass(err))
	}
	httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, message)
}
