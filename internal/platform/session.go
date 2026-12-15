// 本文件实现 Sub2API 管理会话校验与续期（FR-UP-009/021~025）。
//
// 契约见 docs/plan-m4.md §4：
//   - VerifySub2APISession：GET /api/v1/auth/me 校验上游用户身份；
//   - RefreshSub2APISession：POST /api/v1/auth/refresh（不带 Authorization），轮换 Access/Refresh Token；
//   - 401 → ErrManagementUnauthorized；网络/5xx/畸形响应 → ErrSessionOutcomeUnknown
//     （调用方按"结果未知"处理，不得复用旧 Refresh Token，FR-UP-025）；
//   - 错误与返回值均不含 Refresh Token 明文或上游响应正文（NFR-SEC-010）。
package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"modelharbor/internal/domain"
)

var (
	// ErrManagementUnauthorized 表示管理凭证/会话被上游拒绝（HTTP 401）。
	ErrManagementUnauthorized = errors.New("management session unauthorized")
	// ErrSessionOutcomeUnknown 表示会话请求的网络/响应结果不可判定（可能已轮换）。
	ErrSessionOutcomeUnknown = errors.New("session request outcome unknown")
)

const (
	// maxSessionUsernameBytes 是会话资料中用户名的长度上限（防异常响应撑爆存储）。
	maxSessionUsernameBytes = 200
	// maxSessionExpiresInSeconds 是续期 expires_in 上限（365 天）。
	maxSessionExpiresInSeconds = 365 * 86400
)

// SessionProfile 是 `GET /api/v1/auth/me` 校验通过后的上游用户身份（FR-UP-009）。
type SessionProfile struct {
	ID       int64    `json:"id"`
	Username string   `json:"username"`
	Balance  *float64 `json:"balance"`
	Status   string   `json:"status"`
}

// RefreshedSession 是续期成功后的新会话凭据（FR-UP-022）。
// JSON 字段名按 docs/plan-m4.md §4 固定为 camelCase；上游 snake_case 响应由内部 wire 类型解码。
type RefreshedSession struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresIn    int64  `json:"expiresIn"`
	TokenType    string `json:"tokenType"`
}

// refreshedSessionWire 解码上游 `/api/v1/auth/refresh` 的 snake_case 响应。
type refreshedSessionWire struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

// ValidSessionSecret 校验管理会话令牌（Access/Refresh Token）的基本形态：
// 非空、≤8192 字节、无首尾空白、不含 CR/LF/NUL（FR-UP-025）。凭据本身不做日志输出。
func ValidSessionSecret(s string) bool {
	return s != "" && len(s) <= managementMaxSecretLen && strings.TrimSpace(s) == s &&
		!strings.ContainsAny(s, "\r\n\x00")
}

// sessionRequest 调用管理会话端点并解码 `{code:0,data}` 信封。
//
// 状态分类（FR-UP-025）：
//   - 401 → ErrManagementUnauthorized；
//   - 5xx、3xx（未跟随重定向）、网络/超时/读取失败、信封或 data 非法 → ErrSessionOutcomeUnknown；
//   - 其余 4xx（明确拒绝，未轮换）→ 一般错误。
func sessionRequest(ctx context.Context, site domain.Site, path, credential string, body any, out any) error {
	c, err := newManagementClient(site)
	if err != nil {
		return errors.New("管理会话站点地址非法")
	}
	method := http.MethodGet
	var rawBody []byte
	if body != nil {
		rawBody, err = json.Marshal(body)
		if err != nil {
			return errors.New("管理会话请求非法")
		}
		method = http.MethodPost
	}
	status, raw, err := c.do(ctx, method, "/api/v1"+path, credential, rawBody)
	if err != nil {
		// 网络/超时/超限/读取失败：请求可能已到达上游，按结果未知处理。
		return ErrSessionOutcomeUnknown
	}
	switch {
	case status == http.StatusUnauthorized:
		return ErrManagementUnauthorized
	case status >= 500:
		return ErrSessionOutcomeUnknown
	case status >= 300 && status < 400:
		// 不跟随重定向（NFR-SEC-006）；3xx 不是有效的会话结果，不能复用旧 Refresh Token。
		return ErrSessionOutcomeUnknown
	case status != http.StatusOK:
		return errors.New("管理会话请求被拒绝")
	}
	data, err := parseManagementData(raw)
	if err != nil {
		return ErrSessionOutcomeUnknown
	}
	// data 为 null 时没有可判定的会话结果（与参考实现一致，按结果未知处理）。
	if bytes.Equal(data, []byte("null")) {
		return ErrSessionOutcomeUnknown
	}
	if err := json.Unmarshal(data, out); err != nil {
		return ErrSessionOutcomeUnknown
	}
	return nil
}

// VerifySub2APISession 用管理 Access Token 调 `GET /api/v1/auth/me` 校验上游用户（FR-UP-009/023）。
// 校验失败的错误由调用方映射为 session_verification_failed；401 返回 ErrManagementUnauthorized。
func VerifySub2APISession(ctx context.Context, site domain.Site, access string) (SessionProfile, error) {
	var profile SessionProfile
	if !ValidSessionSecret(access) {
		return SessionProfile{}, errors.New("管理会话凭证非法")
	}
	if err := sessionRequest(ctx, site, "/auth/me", access, nil, &profile); err != nil {
		return SessionProfile{}, err
	}
	// username 允许为空（上游可只返回 id）；balance 必须存在且有限；status 只接受 active/disabled。
	if profile.ID <= 0 || len(profile.Username) > maxSessionUsernameBytes ||
		profile.Balance == nil || !finite(*profile.Balance) ||
		(profile.Status != "active" && profile.Status != "disabled") {
		return SessionProfile{}, errors.New("上游会话身份非法")
	}
	return profile, nil
}

// RefreshSub2APISession 用 Refresh Token 续期（FR-UP-022/025）：
// `POST /api/v1/auth/refresh` 请求体 `{"refresh_token": ...}`，不带 Authorization 头。
//
// 新 Access/Refresh 必须非空、`expires_in ∈ [1, 365d]`、`token_type` 为 Bearer；
// 任一校验失败或网络/5xx/畸形响应都返回 ErrSessionOutcomeUnknown（可能已轮换，禁止复用旧 Refresh Token）。
func RefreshSub2APISession(ctx context.Context, site domain.Site, refresh string) (RefreshedSession, error) {
	if !ValidSessionSecret(refresh) {
		return RefreshedSession{}, errors.New("Refresh Token 非法")
	}
	var wire refreshedSessionWire
	if err := sessionRequest(ctx, site, "/auth/refresh", "", map[string]string{"refresh_token": refresh}, &wire); err != nil {
		return RefreshedSession{}, err
	}
	if !ValidSessionSecret(wire.AccessToken) || !ValidSessionSecret(wire.RefreshToken) ||
		wire.ExpiresIn < 1 || wire.ExpiresIn > maxSessionExpiresInSeconds ||
		!strings.EqualFold(wire.TokenType, "Bearer") {
		return RefreshedSession{}, ErrSessionOutcomeUnknown
	}
	return RefreshedSession{
		AccessToken:  wire.AccessToken,
		RefreshToken: wire.RefreshToken,
		ExpiresIn:    wire.ExpiresIn,
		TokenType:    wire.TokenType,
	}, nil
}
