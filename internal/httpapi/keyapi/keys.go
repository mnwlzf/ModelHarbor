package keyapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
)

// ----------------------------- 列表 / 单条 -----------------------------

// sourcesSummaryView 是列表里的"来源覆盖"计数（FR-DK-002）。
type sourcesSummaryView struct {
	Sites    int `json:"sites"`
	Accounts int `json:"accounts"`
	Tokens   int `json:"tokens"`
}

// keyItem 是列表/单条输出的策略视图：附带可见模型数与摘要，但绝不包含任何密钥
// （明文、密文、哈希都不返回，FR-DK-002）。
type keyItem struct {
	domain.KeyPolicy
	VisibleModelCount int                `json:"visibleModelCount"`
	ModelsSummary     string             `json:"modelsSummary"`
	SourcesSummary    sourcesSummaryView `json:"sourcesSummary"`
}

func (a *api) keyItem(p domain.KeyPolicy, facts *catalog.Facts, now time.Time) keyItem {
	return keyItem{
		KeyPolicy:         p,
		VisibleModelCount: len(facts.Visible(p, now)),
		ModelsSummary:     modelsSummary(p),
		SourcesSummary:    sourcesSummary(p, facts),
	}
}

// list 返回全部策略（FR-DK-002）；字段 version/lastUsedAt 由 Store 读出。
func (a *api) list(w http.ResponseWriter, r *http.Request) {
	keys, err := a.deps.Store.ListKeys(r.Context())
	if err != nil {
		a.fail(w, "list_keys", err)
		return
	}
	facts, err := a.snapshot(r.Context())
	if err != nil {
		a.fail(w, "list_keys_catalog", err)
		return
	}
	now := a.now()
	items := make([]keyItem, 0, len(keys))
	for _, key := range keys {
		items = append(items, a.keyItem(key, facts, now))
	}
	write(w, http.StatusOK, items)
}

// get 返回单条策略。这里刻意只回 policy 本身（不含列表摘要），因为 MH-SPEC-10 §7
// 要求 PUT 能接受 GET 的完整对象原样回传；摘要字段是列表专用视图。
func (a *api) get(w http.ResponseWriter, r *http.Request) {
	id, ok := a.pathID(w, r)
	if !ok {
		return
	}
	key, err := a.deps.Store.GetKey(r.Context(), id)
	if err != nil {
		a.fail(w, "get_key", err)
		return
	}
	write(w, http.StatusOK, keyResponse{Key: key})
}

// ----------------------------- 签发 -----------------------------

type createResponse struct {
	Key    domain.KeyPolicy `json:"key"`
	Secret string           `json:"secret"`
}

type keyResponse struct {
	Key domain.KeyPolicy `json:"key"`
}

// create 签发一把新 Key（FR-DK-001）：响应里的 secret 是唯一一次出现的明文。
func (a *api) create(w http.ResponseWriter, r *http.Request) {
	var req keyRequest
	if !a.decodeJSON(w, r, &req) {
		return
	}
	policy, err := a.policy(&req)
	if err != nil {
		a.fail(w, "create_key", err)
		return
	}
	// id/prefix/revoked/createdAt 是生命周期字段，签发时忽略（拒绝回传整对象，
	// 避免旧表单把另一把 Key 的生命周期写进来）。
	if policy.ID != 0 || policy.Prefix != "" || policy.Revoked || !policy.CreatedAt.IsZero() {
		a.fail(w, "create_key", domain.Invalid(domain.CodeInvalidKeyPolicy, keyPolicyMessage))
		return
	}
	if err := a.preparePolicy(r.Context(), &policy, a.now()); err != nil {
		a.fail(w, "create_key", err)
		return
	}
	secret, prefix, hash, cipher, err := a.newSecret()
	if err != nil {
		a.fail(w, "create_key", err)
		return
	}
	policy.Prefix = prefix
	created, err := a.deps.Store.CreateKey(r.Context(), policy, hash, cipher)
	if err != nil {
		a.fail(w, "create_key", err)
		return
	}
	a.bumpCatalog() // FR-DK-010
	write(w, http.StatusCreated, createResponse{Key: created, Secret: secret})
}

// ----------------------------- 更新 -----------------------------

// update 替换策略（FR-DK-003）：密钥、前缀、签发时间、启停/吊销状态与历史请求保留。
// 带 version 时做乐观锁；不带 version 保持 last-write-wins。
func (a *api) update(w http.ResponseWriter, r *http.Request) {
	id, ok := a.pathID(w, r)
	if !ok {
		return
	}
	var req keyRequest
	if !a.decodeJSON(w, r, &req) {
		return
	}
	current, err := a.deps.Store.GetKey(r.Context(), id)
	if err != nil {
		a.fail(w, "update_key", err)
		return
	}
	policy, err := a.policy(&req)
	if err != nil {
		a.fail(w, "update_key", err)
		return
	}
	// 生命周期字段只能通过 PATCH 修改；回传整对象（GET 原样）则允许，因为值相同。
	if policy.Revoked != current.Revoked {
		a.fail(w, "update_key", domain.Invalid(domain.CodeKeyStateConflict, "吊销状态只能通过 PATCH 修改"))
		return
	}
	if err := a.preparePolicy(r.Context(), &policy, a.now()); err != nil {
		a.fail(w, "update_key", err)
		return
	}
	policy.ID = id
	updated, err := a.deps.Store.UpdateKeyPolicy(r.Context(), id, policy)
	if err != nil {
		a.fail(w, "update_key", err)
		return
	}
	a.bumpCatalog() // FR-DK-010
	write(w, http.StatusOK, keyResponse{Key: updated})
}

// ----------------------------- 启停 / 吊销 -----------------------------

// patchState 处理启停与吊销（FR-DK-004）：两者都缺 → 400；已吊销不可恢复 → 409。
func (a *api) patchState(w http.ResponseWriter, r *http.Request) {
	id, ok := a.pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
		Revoke  *bool `json:"revoke"`
	}
	if !a.decodeJSON(w, r, &in) {
		return
	}
	revoke := in.Revoke != nil && *in.Revoke
	if in.Enabled == nil && !revoke {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidState, "请提供启停或吊销操作")
		return
	}
	current, err := a.deps.Store.GetKey(r.Context(), id)
	if err != nil {
		a.fail(w, "patch_key", err)
		return
	}
	if in.Enabled != nil && *in.Enabled && current.Revoked {
		httpx.WriteError(w, http.StatusConflict, domain.CodeKeyStateConflict, "已吊销的 Key 无法恢复")
		return
	}
	var revokePtr *bool
	if revoke {
		revokePtr = &revoke
	}
	updated, err := a.deps.Store.SetKeyState(r.Context(), id, in.Enabled, revokePtr)
	if err != nil {
		a.fail(w, "patch_key", err)
		return
	}
	a.bumpCatalog() // FR-DK-010
	write(w, http.StatusOK, keyResponse{Key: updated})
}

// ----------------------------- 删除 -----------------------------

// remove 删除策略（FR-DK-007）；不存在 → 404 key_not_found。
func (a *api) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := a.pathID(w, r)
	if !ok {
		return
	}
	if err := a.deps.Store.DeleteKey(r.Context(), id); err != nil {
		a.fail(w, "delete_key", err)
		return
	}
	a.bumpCatalog() // FR-DK-010
	write(w, http.StatusOK, map[string]bool{"ok": true})
}

// ----------------------------- 明文 / 轮换 -----------------------------

// revealSecret 返回明文副本（FR-DK-006）；未保存副本 → 409 secret_unavailable。
func (a *api) revealSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := a.pathID(w, r)
	if !ok {
		return
	}
	cipher, err := a.deps.Store.GetKeySecret(r.Context(), id)
	if err != nil {
		a.fail(w, "reveal_key_secret", err)
		return
	}
	if a.deps.Vault == nil {
		a.fail(w, "reveal_key_secret", errors.New("keyapi: vault is not configured"))
		return
	}
	plain, err := a.deps.Vault.Decrypt(cipher)
	if err != nil {
		a.fail(w, "reveal_key_secret", fmt.Errorf("decrypt key secret: %w", err))
		return
	}
	write(w, http.StatusOK, map[string]string{"secret": plain})
}

// rotate 重新生成密钥（FR-DK-005）：旧密钥立即失效，策略/历史/预算不变。
func (a *api) rotate(w http.ResponseWriter, r *http.Request) {
	id, ok := a.pathID(w, r)
	if !ok {
		return
	}
	if _, err := a.deps.Store.GetKey(r.Context(), id); err != nil {
		a.fail(w, "rotate_key", err)
		return
	}
	secret, prefix, hash, cipher, err := a.newSecret()
	if err != nil {
		a.fail(w, "rotate_key", err)
		return
	}
	if err := a.deps.Store.RotateKey(r.Context(), id, hash, cipher); err != nil {
		a.fail(w, "rotate_key", err)
		return
	}
	// prefix 只是展示值；轮换后应立即反映新密钥。Store.RotateKey 不改 policy，
	// 因此这里带 version 回写（版本已变则放弃，避免覆盖别人的并发编辑）。
	if refreshed, err := a.deps.Store.GetKey(r.Context(), id); err == nil {
		refreshed.Prefix = prefix
		if _, err := a.deps.Store.UpdateKeyPolicy(r.Context(), id, refreshed); err != nil {
			a.logError("rotate_key_prefix", err)
		}
	}
	a.bumpCatalog() // FR-DK-010
	write(w, http.StatusOK, map[string]string{"secret": secret})
}

// ----------------------------- 摘要 -----------------------------

// modelsSummary 渲染模型授权的短标签（FR-DK-002），让列表能区分"不限"与"两条规则"。
func modelsSummary(p domain.KeyPolicy) string {
	if p.Scope != nil {
		parts := make([]string, 0, 2)
		if p.Scope.Mode == "all" {
			parts = append(parts, "全部模型")
		} else {
			parts = append(parts, fmt.Sprintf("%d 条允许", len(p.Scope.Allow)))
		}
		if len(p.Scope.Exclude) > 0 {
			parts = append(parts, fmt.Sprintf("%d 条排除", len(p.Scope.Exclude)))
		}
		return strings.Join(parts, " · ")
	}
	if len(p.Models) == 0 {
		return "全部模型"
	}
	return fmt.Sprintf("%d 条允许", len(p.Models))
}

// sourcesSummary 统计策略实际覆盖的站点/账号/Key（FR-DK-002/017）：
// 与调度用同一个 SourceSet 判定，计数不会和真实授权不一致。
func sourcesSummary(p domain.KeyPolicy, facts *catalog.Facts) sourcesSummaryView {
	set, err := domain.NewSourceSet(p)
	if err != nil {
		return sourcesSummaryView{}
	}
	sites := make(map[int64]bool)
	accounts := make(map[int64]bool)
	tokens := 0
	for _, tokenID := range facts.TokenIDs {
		source, ok := facts.Source(tokenID)
		if !ok || !set.Allows(source) {
			continue
		}
		tokens++
		accounts[source.AccountID] = true
		sites[source.SiteID] = true
	}
	return sourcesSummaryView{Sites: len(sites), Accounts: len(accounts), Tokens: tokens}
}
