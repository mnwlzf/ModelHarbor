// Package requestauth 负责下游分发 Key 的鉴权与"这把 Key 能看到哪些模型"
// （FR-PROTO-001、FR-DK-001/010/031、NFR-SEC-002/004）。
//
// 两种凭证严格隔离：管理员令牌只用于 /api/v1/admin/*，分发 Key 只用于 /v1/* 与
// /v1beta/*，本包只处理后者（NFR-SEC-002）。
//
// 无全局状态：Store / Catalog 等依赖由调用方（gateway）显式传入，便于测试与
// 多实例；包级函数只是薄封装。
package requestauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// 鉴权错误码（FR-PROTO-001）。未命中/无凭证统一 unauthorized，避免用错误码
// 枚举出"哪些 Key 存在"（NFR-SEC-004）。
const (
	// CodeKeyDisabled 表示分发 Key 已停用或已吊销（FR-DK-004）。
	CodeKeyDisabled = "key_disabled"
	// CodeKeyExpired 表示分发 Key 已到期（FR-DK-008）。
	CodeKeyExpired = "key_expired"
)

// Authenticate 从请求中取分发 Key，校验其状态并返回策略（FR-PROTO-001、
// FR-DK-004/008）。
//
// 凭证来源按协议约定依次读取：Authorization: Bearer、x-api-key、x-goog-api-key；
// 同一个请求里出现多处时，值必须一致，否则拒绝。
//
// 返回：命中且状态合法 → (policy, nil)；无凭证/未命中 → *domain.ValidationError
// 且 Code=domain.CodeUnauthorized；已吊销/停用 → Code=CodeKeyDisabled；已到期 →
// Code=CodeKeyExpired。存储故障原样返回（调用方映射 5xx，不能当成 401）。
//
// 这里只做 Key 级准入（启用/吊销/到期）；RPM、并发、预算、来源/模型范围由
// gateway 用返回的 policy 继续判定（FR-DK-021/024/025）。
func Authenticate(store *persistence.Store, r *http.Request) (domain.KeyPolicy, error) {
	if store == nil {
		return domain.KeyPolicy{}, authError(domain.CodeUnauthorized, "服务未配置分发 Key 存储")
	}
	secret, ok := credential(r)
	if !ok || secret == "" {
		return domain.KeyPolicy{}, authError(domain.CodeUnauthorized, "缺少分发 Key：请在 Authorization 头使用 Bearer sk-…")
	}
	// 只存哈希：库里没有明文可比（FR-DK-001 / NFR-SEC-004）。
	policy, err := store.GetKeyByHash(r.Context(), secure.Hash(secret))
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			return domain.KeyPolicy{}, authError(domain.CodeUnauthorized, "分发 Key 无效")
		}
		return domain.KeyPolicy{}, fmt.Errorf("requestauth: load key: %w", err)
	}
	if policy.Revoked || !policy.Enabled {
		return domain.KeyPolicy{}, authError(CodeKeyDisabled, "分发 Key 已停用")
	}
	if policy.ExpiresAt != nil && !policy.ExpiresAt.After(time.Now()) {
		return domain.KeyPolicy{}, authError(CodeKeyExpired, "分发 Key 已到期")
	}
	return policy, nil
}

// VisibleModels 返回该 Key 静态可见的路由名（字典序升序，输出稳定），供
// /v1/models 与 /v1beta/models 渲染（FR-PROTO-004、FR-DK-031）。
//
// 可见性只算静态条件：冷却与探测失败不参与（FR-DK-031，AGENTS.md §3 不变量 8）。
func VisibleModels(cat *catalog.Catalog, key domain.KeyPolicy, now time.Time) ([]string, error) {
	if cat == nil {
		return nil, errors.New("requestauth: catalog is nil")
	}
	return cat.VisibleAt(context.Background(), key, now)
}

// KeyStateProblem 报告 Key 自身的生命周期是否允许请求（FR-DK-004/008），
// 返回 (ok, code)。gateway 在做长时间转发前可以复查一次（FR-RT 的 key_disabled_during_request）。
func KeyStateProblem(policy domain.KeyPolicy, now time.Time) (bool, string) {
	switch {
	case policy.Revoked || !policy.Enabled:
		return false, CodeKeyDisabled
	case policy.ExpiresAt != nil && !policy.ExpiresAt.After(now):
		return false, CodeKeyExpired
	default:
		return true, ""
	}
}

func authError(code, message string) *domain.ValidationError {
	return &domain.ValidationError{Code: code, Message: message}
}

// credential 按 FR-PROTO-001 取一个分发 Key：
//   - Authorization 必须是唯一的 "Bearer <token>"；
//   - x-api-key / x-goog-api-key 各自至多一个值；
//   - 多个来源同时出现时值必须一致（不同则拒绝，避免"用 A 头鉴权、按 B 头计费"）。
func credential(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	found := ""
	set := func(raw string) bool {
		token := strings.TrimSpace(raw)
		if token == "" || len(token) > 8192 {
			return false
		}
		for _, ru := range token {
			if ru < 33 || ru > 126 || ru == ',' {
				return false
			}
		}
		if found != "" && found != token {
			return false
		}
		found = token
		return true
	}
	if value, present, ok := singleHeader(r.Header, "Authorization"); !ok {
		return "", false
	} else if present {
		const bearer = "Bearer "
		if len(value) < len(bearer) || !strings.EqualFold(value[:len(bearer)], bearer) {
			return "", false
		}
		if !set(value[len(bearer):]) {
			return "", false
		}
	}
	for _, name := range []string{"x-api-key", "x-goog-api-key"} {
		value, present, ok := singleHeader(r.Header, name)
		if !ok {
			return "", false
		}
		if present && !set(value) {
			return "", false
		}
	}
	return found, found != ""
}

// singleHeader 大小写不敏感地读一个头；重复出现或出现空值都视为非法。
func singleHeader(h http.Header, name string) (value string, present bool, ok bool) {
	values := make([]string, 0, 1)
	for key, list := range h {
		if !strings.EqualFold(key, name) {
			continue
		}
		if len(list) == 0 {
			return "", true, false
		}
		values = append(values, list...)
	}
	if len(values) == 0 {
		return "", false, true
	}
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" {
		return "", true, false
	}
	return values[0], true, true
}
