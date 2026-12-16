// 站点列表的金额聚合（FR-UI-012）：余额与今日消耗取自各账号的上游管理快照。
//
// 约定（AGENTS §3.1/§3.3）：
//   - 未知 ≠ 0：站点下任一账号没有快照、或快照缺余额/今日消耗时，整站输出 null，
//     页面显示 —，不按 0 计入；
//   - 金额不走浮点：快照值本身是上游给的 float64，这里只用 big.Rat 做精确求和，
//     再输出十进制字符串（最多 6 位小数，四舍五入），页面按字符串展示；
//   - 只读本地库，不联网、不输出凭证。
package upstreamapi

import (
	"context"
	"math/big"
	"strings"

	"modelharbor/internal/domain"
)

// usdFractionDigits 是站点级金额的输出精度（美元小数位）。
const usdFractionDigits = 6

// siteListItem 是 GET /sites 的单行：domain.Site + 站点级上游金额聚合。
type siteListItem struct {
	domain.Site
	// Balance 是站点下所有账号上游快照余额之和（USD 十进制字符串）；未知为 null。
	Balance *string `json:"balance"`
	// TodayCost 是站点下所有账号上游快照今日实际消费之和（上游服务器口径，不是本地日账）；未知为 null。
	TodayCost *string `json:"todayCost"`
	// SnapshotSyncedAt 是参与合计的快照里最近的一次同步时间；未知省略。
	SnapshotSyncedAt *string `json:"snapshotSyncedAt,omitempty"`
}

// siteListItems 为每个站点补齐余额与今日消耗；聚合失败不影响列表本身（金额保持未知）。
func (h *handler) siteListItems(ctx context.Context, sites []domain.Site) []siteListItem {
	items := make([]siteListItem, 0, len(sites))
	for _, site := range sites {
		item := siteListItem{Site: site}
		item.Balance, item.TodayCost, item.SnapshotSyncedAt = h.siteTotals(ctx, site)
		items = append(items, item)
	}
	return items
}

// siteTotals 汇总站点下全部账号的上游快照金额；任一账号未知则整体未知。
func (h *handler) siteTotals(ctx context.Context, site domain.Site) (balance, todayCost, syncedAt *string) {
	// 管理快照只存在于 Sub2API；New API 站点没有该口径。
	if h.deps.Store == nil || site.Platform != domain.PlatformSub2API {
		return nil, nil, nil
	}
	accounts, err := h.deps.Store.ListAccounts(ctx, site.ID)
	if err != nil || len(accounts) == 0 {
		return nil, nil, nil
	}
	balanceSum, costSum := new(big.Rat), new(big.Rat)
	latest := ""
	for _, account := range accounts {
		state, stateErr := h.deps.Store.ManagementState(ctx, account.ID)
		if stateErr != nil || state.Snapshot == nil {
			return nil, nil, nil
		}
		profileBalance := state.Snapshot.Profile.Balance
		usageCost := state.Snapshot.Usage.TodayActualCost
		if profileBalance == nil || usageCost == nil {
			return nil, nil, nil
		}
		balancePart := new(big.Rat).SetFloat64(*profileBalance)
		costPart := new(big.Rat).SetFloat64(*usageCost)
		if balancePart == nil || costPart == nil {
			// NaN/Inf 不是金额，按未知处理。
			return nil, nil, nil
		}
		balanceSum.Add(balanceSum, balancePart)
		costSum.Add(costSum, costPart)
		if state.Snapshot.SyncedAt > latest {
			latest = state.Snapshot.SyncedAt
		}
	}
	balanceText := usdDecimalString(balanceSum)
	costText := usdDecimalString(costSum)
	if latest != "" {
		value := latest
		syncedAt = &value
	}
	return &balanceText, &costText, syncedAt
}

// usdDecimalString 把精确有理数格式化成美元十进制字符串：
// 四舍五入到 usdFractionDigits 位，去掉多余的尾随 0，但至少保留 2 位小数。
func usdDecimalString(sum *big.Rat) string {
	if sum == nil {
		return "0.00"
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(usdFractionDigits), nil)
	scaled := new(big.Int).Mul(sum.Num(), scale)
	quotient, remainder := new(big.Int).QuoRem(scaled, sum.Denom(), new(big.Int))
	// 四舍五入（远离零）：2|余数| >= 分母时进位。
	doubled := new(big.Int).Lsh(new(big.Int).Abs(remainder), 1)
	if doubled.Cmp(sum.Denom()) >= 0 {
		if scaled.Sign() >= 0 {
			quotient.Add(quotient, big.NewInt(1))
		} else {
			quotient.Sub(quotient, big.NewInt(1))
		}
	}
	negative := quotient.Sign() < 0
	digits := new(big.Int).Abs(quotient).String()
	if len(digits) <= usdFractionDigits {
		digits = strings.Repeat("0", usdFractionDigits+1-len(digits)) + digits
	}
	integerPart := digits[:len(digits)-usdFractionDigits]
	fraction := strings.TrimRight(digits[len(digits)-usdFractionDigits:], "0")
	if len(fraction) < 2 {
		fraction += strings.Repeat("0", 2-len(fraction))
	}
	text := integerPart + "." + fraction
	if negative {
		return "-" + text
	}
	return text
}
