// Package keyapi 提供分发 Key 生命周期、目录快照与来源树的管理端点
// （MH-SPEC-03 §4/§7、MH-SPEC-10 §3.3）。
//
// 端点（全部挂在 /api/v1/admin 前缀，管理员鉴权由外层负责，NFR-SEC-002）：
//
//	GET/POST        /downstream-keys           列表 / 签发（secret 只返回一次，FR-DK-001）
//	GET             /downstream-keys/{id}      单条策略
//	PUT/PATCH/DELETE /downstream-keys/{id}     更新（版本）/ 启停吊销 / 删除
//	GET             /downstream-keys/{id}/secret   明文（FR-DK-006）
//	POST            /downstream-keys/{id}/rotate   轮换（FR-DK-005）
//	POST            /downstream-keys/preview       草稿预览（FR-DK-033）
//	GET             /model-catalog             目录快照 + version（FR-DK-034）
//	GET             /key-sources               来源树 + 每 Key 倍率（FR-DK-035）
//
// 约定：
//   - 所有响应 Cache-Control: no-store（NFR-SEC-005）；
//   - 金额一律 int64 微单位（*int64，未知 nil），倍率是 float64 不是金额
//     （FR-DK-027、AGENTS.md §3 不变量 1/3）；
//   - 每次写操作调用 Catalog.Bump()，写库本身也会递增 catalog_version
//     （FR-DK-010）。
package keyapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// maxBodyBytes 是管理写请求体上限；KeyPolicy 的结构化字段远小于该值。
const maxBodyBytes = 1 << 20

// keyPolicyMessage 与 FR-DK-028 的提示语保持一致（create/update 共用）。
const keyPolicyMessage = "请配置名称、非负限流（0 表示无限制）和有效的来源/倍率/金额范围"

// Deps 是 keyapi 的显式依赖。全部由启动代码注入，包内没有全局可变状态。
type Deps struct {
	Store   *persistence.Store
	Vault   *secure.Vault
	Clock   *bizclock.Clock
	Catalog *catalog.Catalog
	Logger  *slog.Logger
}

// Mount 在 mux 上注册分发 Key 与目录端点（Go 1.22 方法+路径模式）。
func Mount(mux *http.ServeMux, d Deps) {
	a := &api{deps: d}
	mux.HandleFunc("GET /api/v1/admin/downstream-keys", a.list)
	mux.HandleFunc("POST /api/v1/admin/downstream-keys", a.create)
	mux.HandleFunc("POST /api/v1/admin/downstream-keys/preview", a.preview)
	mux.HandleFunc("GET /api/v1/admin/downstream-keys/{id}", a.get)
	mux.HandleFunc("PUT /api/v1/admin/downstream-keys/{id}", a.update)
	mux.HandleFunc("PATCH /api/v1/admin/downstream-keys/{id}", a.patchState)
	mux.HandleFunc("DELETE /api/v1/admin/downstream-keys/{id}", a.remove)
	mux.HandleFunc("GET /api/v1/admin/downstream-keys/{id}/secret", a.revealSecret)
	mux.HandleFunc("POST /api/v1/admin/downstream-keys/{id}/rotate", a.rotate)
	mux.HandleFunc("GET /api/v1/admin/model-catalog", a.modelCatalog)
	mux.HandleFunc("GET /api/v1/admin/key-sources", a.keySources)
}

type api struct {
	deps Deps
}

// now 统一走业务时钟（存储仍是 UTC，NFR-COMPAT-001）。
func (a *api) now() time.Time {
	if a.deps.Clock != nil {
		return a.deps.Clock.Now()
	}
	return time.Now().UTC()
}

// location 是操作员墙钟的解释时区（FR-DK-008）。
func (a *api) location() *time.Location {
	if a.deps.Clock != nil && a.deps.Clock.Location != nil {
		return a.deps.Clock.Location
	}
	return time.UTC
}

// bumpCatalog 让目录快照立即失效（FR-DK-010）；没有配置快照时什么也不做。
func (a *api) bumpCatalog() {
	if a.deps.Catalog != nil {
		a.deps.Catalog.Bump()
	}
}

func (a *api) logError(op string, err error) {
	if a.deps.Logger == nil {
		return
	}
	// 只记操作名与错误分类：不写请求体、不写凭证（NFR-SEC-010）。
	a.deps.Logger.Error("keyapi."+op, "error", err.Error())
}

// write 输出 JSON 并强制 no-store（NFR-SEC-005）。
func write(w http.ResponseWriter, status int, value any) {
	httpx.NoStore(w)
	httpx.WriteJSON(w, status, value)
}

// fail 把内部错误映射为稳定错误码（MH-SPEC-10 §5.1）。
// 分发 Key 的仓储错误统一按 key_not_found / version_conflict / key_state_conflict /
// secret_unavailable 输出；其它存储错误不泄漏细节。
func (a *api) fail(w http.ResponseWriter, op string, err error) {
	var invalid *domain.ValidationError
	if errors.As(err, &invalid) {
		status := http.StatusBadRequest
		switch invalid.Code {
		case domain.CodeVersionConflict, domain.CodeKeyStateConflict,
			domain.CodeSecretUnavailable, domain.CodeDuplicateRecord:
			status = http.StatusConflict
		case domain.CodeUnauthorized:
			status = http.StatusUnauthorized
		case domain.CodeDatabaseUnavailable:
			status = http.StatusServiceUnavailable
		}
		httpx.WriteError(w, status, invalid.Code, invalid.Message)
		return
	}
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, domain.CodeKeyNotFound, "分发 Key 不存在或已删除")
	case errors.Is(err, persistence.ErrVersionConflict):
		httpx.WriteError(w, http.StatusConflict, domain.CodeVersionConflict, "这个 Key 已被别人修改，请刷新后重试")
	case errors.Is(err, persistence.ErrKeyStateConflict):
		httpx.WriteError(w, http.StatusConflict, domain.CodeKeyStateConflict, "已吊销的 Key 无法恢复")
	case errors.Is(err, persistence.ErrSecretUnavailable):
		httpx.WriteError(w, http.StatusConflict, domain.CodeSecretUnavailable, "该 Key 签发时没有保存密钥，无法找回；请轮换后重新分发")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		httpx.WriteError(w, http.StatusGatewayTimeout, domain.CodeStorageError, "请求已取消")
	default:
		a.logError(op, err)
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储操作失败")
	}
}

// decodeJSON 严格解码，非法请求统一 400 invalid_json（MH-SPEC-10 §1.2/§7）。
func (a *api) decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := httpx.Decode(w, r, dst, maxBodyBytes); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, err.Error())
		return false
	}
	return true
}

// pathID 解析 {id}；非法 id → 400 invalid_id。
func (a *api) pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidID, "路径 ID 非法")
		return 0, false
	}
	return id, true
}

// snapshot 读取目录快照；读失败映射为 database_unavailable（请求路径不访问上游）。
func (a *api) snapshot(ctx context.Context) (*catalog.Facts, error) {
	if a.deps.Catalog == nil {
		return nil, domain.Invalid(domain.CodeDatabaseUnavailable, "目录快照不可用")
	}
	return a.deps.Catalog.Snapshot(ctx)
}

// keyRequest 在 HTTP 边界处理 expiresAt（FR-DK-008）：domain.KeyPolicy 的
// *time.Time 只吃 RFC3339，而操作员可以按业务时区墙钟输入（2027-01-01 00:00:00）。
// 外层字段比嵌入字段更浅，JSON 解码时优先生效。
//
// routeIds / followModelPool 是已弃用字段（FR-DK-013 / MH-SPEC-03 §3）：只为解码
// 兼容保留，入口一律忽略，不参与授权；缺失也不报错。
type keyRequest struct {
	domain.KeyPolicy
	ExpiresAtText             *string         `json:"expiresAt"`
	DeprecatedRouteIDs        json.RawMessage `json:"routeIds"`
	DeprecatedFollowModelPool json.RawMessage `json:"followModelPool"`
}

// policy 把请求体转换为策略；墙钟时间按业务时区解析并存 UTC。
func (a *api) policy(req *keyRequest) (domain.KeyPolicy, error) {
	p := req.KeyPolicy
	p.ExpiresAt = nil
	if req.ExpiresAtText != nil && strings.TrimSpace(*req.ExpiresAtText) != "" {
		parsed, err := a.parseOperatorTime(strings.TrimSpace(*req.ExpiresAtText))
		if err != nil {
			return p, domain.Invalid(domain.CodeInvalidExpiry, "到期时间无效：请使用 RFC3339 或 2027-01-01 00:00:00（业务时区）")
		}
		p.ExpiresAt = &parsed
	}
	return p, nil
}

func (a *api) parseOperatorTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, a.location()); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid operator time")
}

// preparePolicy 校验并规范化可写策略字段（FR-DK-001/011/013/014/019/020/028）。
// 写路径（签发/更新）共用，避免两个入口的规则漂移。
func (a *api) preparePolicy(ctx context.Context, p *domain.KeyPolicy, now time.Time) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
		return domain.Invalid(domain.CodeInvalidExpiry, "到期时间必须晚于当前时刻")
	}
	// domain 层静态校验：名称、限额、倍率、金额、策略名、scope、来源规则、旧 models 语法。
	if err := p.Validate(); err != nil {
		return err
	}
	// FR-DK-013：scope 与旧 models 不会同时存；也顺手做去空白。
	ruleLayers := []*[]string{&p.SourceRules.Site, &p.SourceRules.Account, &p.SourceRules.Token}
	for _, layer := range ruleLayers {
		*layer = domain.TrimSpaceAll(*layer)
	}
	if p.Scope != nil {
		scope := p.Scope.Normalize()
		if err := scope.Validate(); err != nil {
			return err
		}
		p.Scope = &scope
		p.Models = []string{}
	} else {
		p.Models = normalizeModelList(p.Models)
	}
	facts, err := a.snapshot(ctx)
	if err != nil {
		return err
	}
	// FR-DK-014：旧 models 名单里的每个名字必须属于已存在的路由（停用路由也接受）。
	if p.Scope == nil {
		if err := checkModelsExist(p.Models, facts); err != nil {
			return err
		}
	}
	// FR-DK-019/020：三级 ID 必须存在，父级覆盖的子级裁剪掉。
	return normalizeSourceIDs(p, facts)
}

// normalizeModelList 去空白、大小写不敏感去重，保持输入顺序。
func normalizeModelList(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	out := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, raw := range models {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	return out
}

// checkModelsExist 校验旧 models 名单（FR-DK-014）。
func checkModelsExist(models []string, facts *catalog.Facts) error {
	if len(models) == 0 {
		return nil
	}
	known := make(map[string]bool, len(facts.Routes))
	for _, route := range facts.Routes {
		known[strings.ToLower(route.Name)] = true
	}
	for _, name := range models {
		if !known[strings.ToLower(name)] {
			return domain.Invalid(domain.CodeInvalidModels,
				"模型「%s」不存在于任何路由，请先在路由中配置该模型", truncateRunes(name, 64))
		}
	}
	return nil
}

// normalizeSourceIDs 校验三级来源 ID 并做规范化裁剪（FR-DK-019/020）：
// 勾了站点就不必再列它的账号/Key；裁剪不改变授权集合，只让存的策略不过时。
func normalizeSourceIDs(p *domain.KeyPolicy, facts *catalog.Facts) error {
	siteSelected := make(map[int64]bool, len(p.SiteIDs))
	for _, id := range p.SiteIDs {
		if _, ok := facts.Site(id); !ok {
			return domain.Invalid(domain.CodeInvalidScope, "权限范围包含不存在或重复的记录")
		}
		siteSelected[id] = true
	}
	keptAccounts := make([]int64, 0, len(p.AccountIDs))
	accountSelected := make(map[int64]bool, len(p.AccountIDs))
	for _, id := range p.AccountIDs {
		account, ok := facts.Account(id)
		if !ok {
			return domain.Invalid(domain.CodeInvalidScope, "权限范围包含不存在或重复的记录")
		}
		if siteSelected[account.SiteID] {
			continue // 父级站点已覆盖
		}
		accountSelected[id] = true
		keptAccounts = append(keptAccounts, id)
	}
	keptTokens := make([]int64, 0, len(p.TokenIDs))
	for _, id := range p.TokenIDs {
		token, ok := facts.Token(id)
		if !ok {
			return domain.Invalid(domain.CodeInvalidScope, "权限范围包含不存在或重复的记录")
		}
		if siteSelected[token.Token.SiteID] || accountSelected[token.Token.AccountID] {
			continue // 父级已覆盖
		}
		keptTokens = append(keptTokens, id)
	}
	p.AccountIDs = nonEmptyIDs(keptAccounts)
	p.TokenIDs = nonEmptyIDs(keptTokens)
	return nil
}

// nonEmptyIDs 让 nil 与空列表的输出形状稳定（omitempty 时二者都不输出）。
func nonEmptyIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	return ids
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}

// newSecret 生成一把分发 Key 的明文、前缀、哈希与加密副本（FR-DK-001）。
// 明文只存在于本次响应；库里只有 key_hash 与密文（NFR-SEC-004）。
func (a *api) newSecret() (secret, prefix, hash, cipher string, err error) {
	if a.deps.Vault == nil {
		return "", "", "", "", errors.New("keyapi: vault is not configured")
	}
	// FR-DK-001 / FR-DK-005：仅分发 Key 使用固定 64 位十六进制后缀。
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", "", "", err
	}
	secret = "sk-" + hex.EncodeToString(raw[:])
	prefix = secretPrefix(secret)
	cipher, err = a.deps.Vault.Encrypt(secret)
	if err != nil {
		return "", "", "", "", err
	}
	return secret, prefix, secure.Hash(secret), cipher, nil
}

// secretPrefix 取展示前缀；secret 全为 ASCII，按字节截取即可。
func secretPrefix(secret string) string {
	if len(secret) <= 10 {
		return secret
	}
	return secret[:10]
}
