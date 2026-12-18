package domain

// BillingSchedule is the global billing collection schedule; durations are in seconds.
type BillingSchedule struct {
	FirstReadDelaySeconds int `json:"firstReadDelaySeconds"`
	PageIntervalSeconds   int `json:"pageIntervalSeconds"`
	JitterSeconds         int `json:"jitterSeconds"`
	RoundIntervalSeconds  int `json:"roundIntervalSeconds"`
	AccountBudgetPerHour  int `json:"accountBudgetPerHour"`
	OriginBudgetPerHour   int `json:"originBudgetPerHour"`
}

// DefaultBillingSchedule returns the defaults documented in FR-BILL-003.
func DefaultBillingSchedule() BillingSchedule {
	return BillingSchedule{
		FirstReadDelaySeconds: 90, PageIntervalSeconds: 60, JitterSeconds: 20,
		RoundIntervalSeconds: 300, AccountBudgetPerHour: 12, OriginBudgetPerHour: 30,
	}
}

const CodeInvalidBillingSchedule = "invalid_billing_schedule"

// Validate rejects unsupported administrator overrides. Legacy environment values
// are read as configured and do not go through this validation.
func (s BillingSchedule) Validate() error {
	for _, f := range []struct {
		name            string
		value, min, max int
	}{
		{"firstReadDelaySeconds", s.FirstReadDelaySeconds, 0, 86400},
		{"pageIntervalSeconds", s.PageIntervalSeconds, 1, 86400},
		{"jitterSeconds", s.JitterSeconds, 1, 3600},
		{"roundIntervalSeconds", s.RoundIntervalSeconds, 1, 86400},
		{"accountBudgetPerHour", s.AccountBudgetPerHour, 1, 3600},
		{"originBudgetPerHour", s.OriginBudgetPerHour, 1, 3600},
	} {
		if f.value < f.min || f.value > f.max {
			return Invalid(CodeInvalidBillingSchedule, "%s 必须是 %d–%d 之间的整数", f.name, f.min, f.max)
		}
	}
	return nil
}
