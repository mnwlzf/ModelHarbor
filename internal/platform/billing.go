// 本文件实现 Sub2API 上游 Key 计费核验（FR-UP-031/032）。
//
// 契约见 docs/plan-m4.md §4：
//   - 先 GET `/api/v1/keys/{upstreamID}`，要求返回 id 匹配且 key 与本地调用密钥常量时间相等；
//     分组存在时给出 billingMode（standard→balance、subscription→subscription、未知→unknown）与 groupId/groupRate；
//   - 再尝试 GET `/v1/sub2api/billing`（Bearer 调用密钥）：只有 object=sub2api.key_billing、
//     schema_version=1、billing_scope=token 且 effective_rate_multiplier 有效时才采信实际倍率；
//     该端点缺失/非法/失败都不影响分组信息（不阻断核验）；
//   - 返回 BillingSource=sub2api_key_group；BillingValidUntil 由调用方按快照有效期设置；
//   - 不修改并发/RPM/人工倍率/快照倍率（由调用方合并保留）。
package platform

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"modelharbor/internal/domain"
)

// InspectSub2APIBilling 现场核验一个上游 Key 的计费模式与倍率（FR-UP-031）。
//
// 身份核验失败返回错误（不写回）；分组缺失、billing 端点缺失或返回非法时仍返回已确定的字段，
// 未知字段保持 nil（不补 0，AGENTS.md §3 不变量 1）。
func InspectSub2APIBilling(ctx context.Context, site domain.Site, management, key string, upstreamID int64) (domain.TokenGatewaySettings, error) {
	v := domain.TokenGatewaySettings{
		BillingMode:   domain.BillingUnknown,
		BillingSource: domain.BillingSourceInspection,
	}
	if upstreamID <= 0 {
		return v, errors.New("上游 Key 编号非法")
	}
	// 本地调用密钥为空时不能完成身份核验（也不能让空串与空响应"相等"）。
	if key == "" {
		return v, errors.New("本地调用密钥为空，无法核验 Key 身份")
	}
	c, err := newManagementClient(site)
	if err != nil {
		return v, errors.New("站点地址非法")
	}

	// 1) 管理凭证读取 Key 详情：校验 id 与完整密钥，再取分组/计费类型/基础倍率。
	detailData, err := c.getData(ctx, keyPath(upstreamID), management, false)
	if err != nil {
		return v, err
	}
	var detail struct {
		ID      int64  `json:"id"`
		Key     string `json:"key"`
		GroupID *int64 `json:"group_id"`
		Group   *struct {
			ID               int64    `json:"id"`
			SubscriptionType string   `json:"subscription_type"`
			Rate             *float64 `json:"rate_multiplier"`
		} `json:"group"`
	}
	if err := json.Unmarshal(detailData, &detail); err != nil {
		return v, errors.New("上游账单元数据格式非法")
	}
	if detail.ID != upstreamID || subtle.ConstantTimeCompare([]byte(detail.Key), []byte(key)) != 1 {
		return v, errors.New("上游 Key 身份未通过核验")
	}
	// 分组缺失或与 group_id 不一致：保持 unknown（没有证据就不猜计费类型）。
	if detail.Group == nil || detail.GroupID == nil || *detail.GroupID <= 0 || detail.Group.ID != *detail.GroupID {
		return v, nil
	}
	v.GroupID = strconv.FormatInt(detail.Group.ID, 10)
	switch detail.Group.SubscriptionType {
	case domain.ManagementSubscriptionStandard:
		v.BillingMode = domain.BillingBalance
	case domain.ManagementSubscriptionSubscription:
		v.BillingMode = domain.BillingSubscription
	}
	if domain.ValidManagementRate(detail.Group.Rate) {
		rate := *detail.Group.Rate
		v.GroupRate = &rate
	}

	// 2) 可选的调用 Key 倍率端点：失败/缺失/非法均不致命（FR-UP-031/032）。
	status, raw, err := c.do(ctx, http.MethodGet, "/v1/sub2api/billing", key, nil)
	if err != nil || status != http.StatusOK {
		return v, nil
	}
	var bill struct {
		Object    string   `json:"object"`
		Version   int      `json:"schema_version"`
		Scope     string   `json:"billing_scope"`
		Effective *float64 `json:"effective_rate_multiplier"`
		Group     *float64 `json:"group_rate_multiplier"`
	}
	if err := json.Unmarshal(raw, &bill); err != nil ||
		bill.Object != "sub2api.key_billing" || bill.Version != 1 || bill.Scope != "token" ||
		!domain.ValidManagementRate(bill.Effective) {
		return v, nil
	}
	effective := *bill.Effective
	v.EffectiveRate = &effective
	if domain.ValidManagementRate(bill.Group) {
		group := *bill.Group
		v.GroupRate = &group
	}
	return v, nil
}
