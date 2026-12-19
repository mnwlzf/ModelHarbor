package domain

// FR-BILL-036: 下游 PostgreSQL ID 使用字符串，避免浏览器丢失 bigint 精度。
type ProfitRules struct {
	GroupIDs         []string          `json:"groupIds"`
	ExcludedGroupIDs []string          `json:"excludedGroupIds"`
	ExcludedUsers    []ProfitGroupUser `json:"excludedUsers"`
}

type ProfitGroupUser struct {
	GroupID string `json:"groupId"`
	UserID  string `json:"userId"`
}

type ProfitSettings struct {
	Configured bool `json:"configured"`
	ProfitRules
}

type ProfitAmounts struct {
	RevenueUSD *string `json:"revenueUsd"`
	CostUSD    *string `json:"costUsd"`
	ProfitUSD  *string `json:"profitUsd"`
}

type ProfitDay struct {
	Day string `json:"day"`
	ProfitAmounts
}

type ProfitGroup struct {
	GroupID    string  `json:"groupId"`
	GroupName  string  `json:"groupName"`
	RevenueUSD *string `json:"revenueUsd"`
	Excluded   bool    `json:"excluded"`
}

type ProfitReport struct {
	Status string            `json:"status"`
	Window ConsumptionWindow `json:"window"`
	ProfitAmounts
	ExcludedByGroupUSD *string       `json:"excludedByGroupUsd"`
	ExcludedByUserUSD  *string       `json:"excludedByUserUsd"`
	Days               []ProfitDay   `json:"days"`
	Groups             []ProfitGroup `json:"groups"`
}
