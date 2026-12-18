// 账号列表的金额富化（MH-SPEC-10 §3.2，AGENTS §3.1/§3.3）：
// GET /sites/{id}/accounts 的每个账号补三项，取自该账号自己的上游管理快照。
//
// 约定：
//   - 未知 ≠ 0：账号没有管理快照、快照缺余额或今日消耗、值不是有限数、同步时间不可解析时，
//     balance / todayCost / costSyncedAt **三项全部为 null**，不按 0 计；
//   - 金额不走浮点：快照值本身是上游给的 float64，这里只用 big.Rat 做精确转换，
//     再输出十进制字符串（最多 6 位小数、四舍五入、至少 2 位），复用 site_totals.go 的
//     usdDecimalString，不另起一套格式；
//   - 只读本地库，不联网、不输出凭证；聚合失败不影响列表本身（金额保持未知）；
//   - 只对 Sub2API 平台做（New API 没有该口径），与 siteTotals 一致。
package upstreamapi

import (
	"context"
	"math/big"
	"time"

	"modelharbor/internal/domain"
)

// accountListItem 是 GET /sites/{id}/accounts 的单行：domain.Account + 账号级上游金额。
type accountListItem struct {
	domain.Account
	// Balance 是该账号自己的上游管理快照余额（USD 十进制字符串）；未知为 null。
	Balance *string `json:"balance"`
	// TodayCost 是该账号自己的上游快照今日实际消费（上游服务器口径，不是本地日账）；未知为 null。
	TodayCost *string `json:"todayCost"`
	// CostSyncedAt 是该快照的同步时间（RFC3339）；未知为 null。
	CostSyncedAt *string `json:"costSyncedAt"`
}

// accountListItems 为每个账号补齐余额、今日消耗与同步时间；读取失败不影响列表本身。
func (h *handler) accountListItems(ctx context.Context, site domain.Site, accounts []domain.Account) []accountListItem {
	items := make([]accountListItem, 0, len(accounts))
	for _, account := range accounts {
		item := accountListItem{Account: account}
		// 管理快照只存在于 Sub2API；New API 站点没有该口径，三项恒为 null。
		if h.deps.Store != nil && site.Platform == domain.PlatformSub2API {
			if state, err := h.deps.Store.ManagementState(ctx, account.ID); err == nil {
				item.Balance, item.TodayCost, item.CostSyncedAt = accountAmounts(state)
			}
		}
		items = append(items, item)
	}
	return items
}

// accountAmounts 把一个账号的管理状态换算成三项展示金额；任一来源缺失 → 三项全为 nil。
func accountAmounts(state domain.ManagementState) (balance, todayCost, costSyncedAt *string) {
	snapshot := state.Snapshot
	if snapshot == nil {
		return nil, nil, nil
	}
	profileBalance := snapshot.Profile.Balance
	usageCost := snapshot.Usage.TodayActualCost
	if profileBalance == nil || usageCost == nil {
		return nil, nil, nil
	}
	balancePart := new(big.Rat).SetFloat64(*profileBalance)
	costPart := new(big.Rat).SetFloat64(*usageCost)
	if balancePart == nil || costPart == nil {
		// NaN/Inf 不是金额，按未知处理。
		return nil, nil, nil
	}
	// 同步时间必须是可解析的 RFC3339；否则整行按未知处理，不给出没有时间戳的金额。
	synced, ok := parseStoredTime(snapshot.SyncedAt)
	if !ok {
		return nil, nil, nil
	}
	balanceText := usdDecimalString(balancePart)
	costText := usdDecimalString(costPart)
	syncedText := synced.UTC().Format(time.RFC3339)
	return &balanceText, &costText, &syncedText
}
