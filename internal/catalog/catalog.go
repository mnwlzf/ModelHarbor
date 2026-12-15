// Package catalog 维护进程内的目录快照：它是"这把 Key 现在能看到哪些模型"的
// 唯一静态事实来源（FR-DK-010、FR-DK-022、FR-DK-031、FR-DK-034、FR-DK-036）。
//
// 设计约束：
//   - 请求路径零联网：模型列表、预览、准入都只读本包快照，不为拿目录访问上游
//     （NFR-PERF-001/002；AGENTS.md §3 不变量 4）。
//   - 写操作即失效：任何影响目录的写操作调用 Bump()；未 bump 的写入由 30s TTL 收敛
//     （FR-DK-010、NFR-PERF-003）。快照另与 Store.CatalogVersion 比对，覆盖"别的
//     包只写了库、没调用 Bump"的路径。
//   - 可见性只算静态条件：冷却、探测失败（健康）不参与过滤（FR-DK-031）。
//     本包因此不读 gateway_cooldowns，也不读 model_pool_probes 的 status。
//   - 未知不等于 0：倍率取不到就是 nil（未知），设了倍率窗口的 Key 会以
//     effective_rate_unknown 排除（FR-DK-023）。
package catalog

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/domain"
)

// DefaultTTL 是快照的兜底有效期。TTL 只是收敛手段，不是失效机制：漏掉 Bump 的
// 写入最迟在 TTL 后可见（FR-DK-010）。
const DefaultTTL = 30 * time.Second

// Store 是本包需要的持久层子集。声明为接口而非直接依赖 *persistence.Store，
// 使测试可以注入受控版本号与时钟（也避免 domain→persistence 方向依赖倒置）。
type Store interface {
	CatalogVersion(ctx context.Context) (int64, error)
	ListRoutes(ctx context.Context) ([]domain.Route, error)
	ListSites(ctx context.Context) ([]domain.Site, error)
	ListAccounts(ctx context.Context, siteID int64) ([]domain.Account, error)
	ListAllTokens(ctx context.Context) ([]domain.UpstreamToken, error)
	ListTokenModels(ctx context.Context, tokenID int64) ([]domain.TokenModel, error)
	GetTokenSettings(ctx context.Context, tokenID int64) (domain.TokenGatewaySettings, error)
	ListProtocolEvidence(ctx context.Context, tokenID int64) ([]domain.ProtocolEvidence, error)
}

// Clock 让测试推进时间；*bizclock.Clock 满足该接口。
type Clock interface {
	Now() time.Time
}

// EvidenceKey 是一条协议证据的身份：上游 Key + 模型 + 协议（同协议原生，
// MH-SPEC-04 §2.2）。M0 不做跨协议转换，因此只登记 client == upstream 的证据
// （GAP-M0-03）。
type EvidenceKey struct {
	TokenID  int64
	Model    string
	Protocol string
}

// TokenFacts 汇总一把上游 Key 的静态事实：Key 本身、父级启停与凭证。
type TokenFacts struct {
	Token          domain.UpstreamToken
	SiteEnabled    bool
	AccountEnabled bool
	HasCredential  bool
	// WindowRate / WindowRateSource 是快照构建时的倍率窗口只读判定（FR-DK-023/FR-DK-035）：
	// 24h 日志 → 人工锁定 → 快照 → 实际有效；仅用于展示与排查。
	// 可见性不读取上游健康状态（不变量 8），判定时按请求时刻重新求值（见 channelVerdict）。
	WindowRate       *float64
	WindowRateSource string
}

// Facts 是一次构建出来的不可变目录快照。字段全部只读；重建时整体替换。
type Facts struct {
	CatalogVersion int64
	BuiltAt        time.Time

	// Routes 含路由设置与渠道（含渠道设置），按 id 升序。
	Routes []domain.Route
	// Sites 与 Accounts 提供站点/账号启停与名称（来源树与预览复用）。
	Sites    []domain.Site
	Accounts map[int64]domain.Account
	// Tokens 按 id 索引；TokenIDs 是有序的 id 列表（输出稳定）。
	Tokens   map[int64]TokenFacts
	TokenIDs []int64

	// TokenModels 是每把上游 Key 的目录（token_models），按模型名索引。
	TokenModels map[int64]map[string]domain.TokenModel
	// TokenSettings 是每把上游 Key 的计费/容量设置（FR-UP-031）。
	TokenSettings map[int64]domain.TokenGatewaySettings
	// ProtocolSupport 只含"supported 且未过期"的 (Key, 模型, 协议) 证据
	// （FR-POOL-030/031；证据制，不因配置或文档放行）。
	ProtocolSupport map[EvidenceKey]bool

	routeIndex map[string]int
	siteIndex  map[int64]domain.Site
}

// Route 按名称取路由（大小写不敏感兜底，模型规则本身大小写不敏感，FR-DK-012）。
func (f *Facts) Route(name string) (domain.Route, bool) {
	if idx, ok := f.routeIndex[name]; ok {
		return f.Routes[idx], true
	}
	for _, route := range f.Routes {
		if strings.EqualFold(route.Name, name) {
			return route, true
		}
	}
	return domain.Route{}, false
}

// Site 按 id 取站点；不存在返回 false（FR-DK-020 的存在性校验用）。
func (f *Facts) Site(id int64) (domain.Site, bool) {
	site, ok := f.siteIndex[id]
	return site, ok
}

// Account 按 id 取账号。
func (f *Facts) Account(id int64) (domain.Account, bool) {
	account, ok := f.Accounts[id]
	return account, ok
}

// Token 按 id 取上游 Key 事实。
func (f *Facts) Token(id int64) (TokenFacts, bool) {
	token, ok := f.Tokens[id]
	return token, ok
}

// Source 返回一把上游 Key 的来源事实（FR-DK-017）。
func (f *Facts) Source(tokenID int64) (domain.Source, bool) {
	tf, ok := f.Tokens[tokenID]
	if !ok {
		return domain.Source{}, false
	}
	return domain.Source{
		SiteID:      tf.Token.SiteID,
		AccountID:   tf.Token.AccountID,
		TokenID:     tf.Token.ID,
		SiteName:    tf.Token.SiteName,
		AccountName: tf.Token.AccountName,
		TokenName:   tf.Token.Name,
	}, true
}

// WindowRate 返回倍率窗口的判定依据（FR-DK-023/FR-DK-035）：与可见性共用
// TokenGatewaySettings.WindowRate 的取值顺序（24h 日志 → 人工锁定 → 快照 → 实际有效）。
// 无证据时返回 (nil, "unknown")：未知不是"在范围内"（不变量 1）。
func (f *Facts) WindowRate(tokenID int64) (*float64, string) {
	token, ok := f.Tokens[tokenID]
	if !ok || token.WindowRateSource == "" {
		return nil, "unknown"
	}
	return token.WindowRate, token.WindowRateSource
}

// ModelCount 返回一把上游 Key 的目录模型数量（来源树展示用，FR-DK-035）。
func (f *Facts) ModelCount(tokenID int64) int {
	return len(f.TokenModels[tokenID])
}

// Catalog 持有当前快照。读路径不因写路径阻塞：Bump 只标脏，下一次 Snapshot 重建。
type Catalog struct {
	store Store
	clock Clock
	ttl   time.Duration

	mu      sync.Mutex
	facts   *Facts
	dirty   bool
	lastErr error
}

// New 创建快照持有者；clock 为 nil 时使用系统时钟（便于测试注入假时钟）。
func New(store Store, clock Clock) *Catalog {
	if clock == nil {
		clock = systemClock{}
	}
	return &Catalog{store: store, clock: clock, ttl: DefaultTTL}
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// NewDefault 用系统时钟与 DefaultTTL 创建快照持有者（启动代码最常用的形式）。
func NewDefault(store Store) *Catalog { return New(store, nil) }

// WithTTL 覆盖兜底有效期（测试用；生产保持 DefaultTTL）。
func (c *Catalog) WithTTL(ttl time.Duration) *Catalog {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	c.ttl = ttl
	return c
}

// TTL 返回当前兜底有效期。
func (c *Catalog) TTL() time.Duration { return c.ttl }

func (c *Catalog) now() time.Time { return c.clock.Now() }

// Snapshot 返回可用快照。以下任一条件成立时重建（FR-DK-010）：
//   - 还没有快照；
//   - Bump 标记为脏；
//   - 超过 TTL；
//   - Store.CatalogVersion 与快照记录的不一致（别的包直接写库、漏了 Bump）。
//
// 存储不可读时：TTL 内仍返回内存中的旧快照（请求路径不应因一次读失败而丢失
// 已有事实），否则返回错误。
func (c *Catalog) Snapshot(ctx context.Context) (*Facts, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	version, versionErr := c.store.CatalogVersion(ctx)
	now := c.now()
	if c.facts != nil && !c.dirty && now.Sub(c.facts.BuiltAt) < c.ttl {
		// 读不到版本号时，TTL 内的内存快照仍然可信（请求路径不应因一次读失败而中断）。
		if versionErr != nil || c.facts.CatalogVersion == version {
			return c.facts, nil
		}
	}
	if versionErr != nil {
		return nil, versionErr
	}
	facts, err := c.build(ctx, version, now)
	if err != nil {
		c.lastErr = err
		return nil, err
	}
	c.facts = facts
	c.dirty = false
	c.lastErr = nil
	return facts, nil
}

// Bump 让快照失效；下一次 Snapshot 重建。写操作后必须调用（FR-DK-010）。
func (c *Catalog) Bump() {
	c.mu.Lock()
	c.dirty = true
	c.mu.Unlock()
}

// LastError 返回最近一次构建失败（诊断用，不参与准入）。
func (c *Catalog) LastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

func (c *Catalog) build(ctx context.Context, version int64, now time.Time) (*Facts, error) {
	routes, err := c.store.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	sites, err := c.store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	siteIndex := make(map[int64]domain.Site, len(sites))
	accounts := make(map[int64]domain.Account)
	for _, site := range sites {
		siteIndex[site.ID] = site
		list, err := c.store.ListAccounts(ctx, site.ID)
		if err != nil {
			return nil, err
		}
		for _, account := range list {
			accounts[account.ID] = account
		}
	}
	tokens, err := c.store.ListAllTokens(ctx)
	if err != nil {
		return nil, err
	}
	tokenFacts := make(map[int64]TokenFacts, len(tokens))
	tokenIDs := make([]int64, 0, len(tokens))
	tokenModels := make(map[int64]map[string]domain.TokenModel, len(tokens))
	tokenSettings := make(map[int64]domain.TokenGatewaySettings, len(tokens))
	protocolSupport := make(map[EvidenceKey]bool)
	for _, token := range tokens {
		models, err := c.store.ListTokenModels(ctx, token.ID)
		if err != nil {
			return nil, err
		}
		byName := make(map[string]domain.TokenModel, len(models))
		for _, model := range models {
			byName[model.Name] = model
		}
		tokenModels[token.ID] = byName

		settings, err := c.store.GetTokenSettings(ctx, token.ID)
		if err != nil {
			return nil, err
		}
		tokenSettings[token.ID] = settings
		// 倍率窗口的只读展示值（FR-DK-023/FR-DK-035）：与可见性共用同一取值顺序；
		// 快照构建后 TTL 内复用（GetTokenSettings 已回填 24h 内日志倍率）。
		windowRate, windowSource := settings.WindowRate(now)

		evidence, err := c.store.ListProtocolEvidence(ctx, token.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range evidence {
			if e.ClientProtocol != e.UpstreamProtocol {
				continue // M0 只做同协议原生转发（GAP-M0-03）
			}
			if !e.Supported(now) {
				continue // 证据制：过期或 unsupported 都不算可用（FR-POOL-030）
			}
			protocolSupport[EvidenceKey{TokenID: token.ID, Model: e.Model, Protocol: e.ClientProtocol}] = true
		}

		site := siteIndex[token.SiteID]
		account, hasAccount := accounts[token.AccountID]
		tokenFacts[token.ID] = TokenFacts{
			Token:            token,
			SiteEnabled:      site.Enabled,
			AccountEnabled:   hasAccount && account.Enabled,
			HasCredential:    token.Credential != "",
			WindowRate:       windowRate,
			WindowRateSource: windowSource,
		}
		tokenIDs = append(tokenIDs, token.ID)
	}
	sort.Slice(tokenIDs, func(i, j int) bool { return tokenIDs[i] < tokenIDs[j] })

	routeIndex := make(map[string]int, len(routes))
	for i, route := range routes {
		routeIndex[route.Name] = i
	}
	return &Facts{
		CatalogVersion:  version,
		BuiltAt:         now,
		Routes:          routes,
		Sites:           sites,
		Accounts:        accounts,
		Tokens:          tokenFacts,
		TokenIDs:        tokenIDs,
		TokenModels:     tokenModels,
		TokenSettings:   tokenSettings,
		ProtocolSupport: protocolSupport,
		routeIndex:      routeIndex,
		siteIndex:       siteIndex,
	}, nil
}
