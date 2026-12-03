package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) sessionSite(ctx context.Context, id int64) (domain.Site, error) {
	sites, err := s.Store.Sites(ctx)
	if err != nil {
		return domain.Site{}, err
	}
	for _, site := range sites {
		if site.ID == id {
			if site.Platform != "sub2api" {
				return site, errSyncUnsupported
			}
			return site, nil
		}
	}
	return domain.Site{}, sql.ErrNoRows
}
func (s *Server) verifySessionAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		AccessToken string `json:"accessToken"`
	}
	if !decode(w, r, &in) {
		return
	}
	site, err := s.sessionSite(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	p, err := platform.VerifySub2APISession(r.Context(), site, in.AccessToken)
	if err != nil {
		problem(w, 400, "session_verification_failed", "管理会话验证失败，请使用有效的 Sub2API 管理 Access Token")
		return
	}
	write(w, 200, p)
}
func (s *Server) connectSessionAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name           string `json:"name"`
		AccessToken    string `json:"accessToken"`
		RefreshToken   string `json:"refreshToken"`
		TokenExpiresAt *int64 `json:"tokenExpiresAt"`
		SkipModelFetch bool   `json:"skipModelFetch"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if len(in.Name) > 200 || !platform.ValidSessionSecret(in.AccessToken) || in.RefreshToken != "" && !platform.ValidSessionSecret(in.RefreshToken) || in.TokenExpiresAt != nil && (*in.TokenExpiresAt <= 0 || *in.TokenExpiresAt > 253402300799000) {
		problem(w, 400, "invalid_session_account", "名称、会话凭证或毫秒过期时间无效")
		return
	}
	site, err := s.sessionSite(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	// skipModelFetch is never permission to bypass authentication.
	p, err := platform.VerifySub2APISession(r.Context(), site, in.AccessToken)
	if err != nil {
		problem(w, 400, "session_verification_failed", "管理会话验证失败，未创建账号")
		return
	}
	if in.Name == "" {
		in.Name = strings.TrimSpace(p.Username)
		if in.Name == "" {
			in.Name = "账号 #" + strconv.FormatInt(p.ID, 10)
		}
	}
	if p.Status != "active" {
		problem(w, 400, "session_account_disabled", "上游用户已停用，未创建本地账号")
		return
	}
	userID := p.ID
	accountID, err := s.Store.CreateSessionAccount(r.Context(), id, in.Name, in.AccessToken, in.RefreshToken, in.TokenExpiresAt, &userID)
	if err != nil {
		if errors.Is(err, persistence.ErrSessionAccountDuplicate) {
			problem(w, 409, "duplicate_session_account", "同站点已存在此上游用户或凭证，请使用原账号")
			return
		}
		s.internal(w, err)
		return
	}
	result := map[string]any{"id": accountID, "initialized": false, "modelFetchSkipped": in.SkipModelFetch}
	if err = s.SyncManagement(r.Context(), accountID); err != nil {
		result["warning"] = "账号已创建，但上游数据初始化未完成，请在账号中重试同步；不要重复创建"
	} else {
		result["initialized"] = true
		if !in.SkipModelFetch {
			tokens, listErr := s.Store.AccountTokens(r.Context(), accountID)
			if listErr != nil {
				result["warning"] = "账号已创建，上游数据同步成功但模型目录初始化未完成"
			} else {
				for index, token := range tokens {
					if ctx.Err() != nil || index >= 100 {
						result["warning"] = "账号已创建，本次模型初始化达到时间或数量上限；其余请手动刷新"
						break
					}
					keySite, _, _, key, readErr := s.Store.TokenCredential(r.Context(), token.ID)
					if readErr == nil {
						var models []string
						models, readErr = platform.ModelsForSite(r.Context(), keySite, key)
						if readErr == nil {
							_, readErr = s.Store.RefreshTokenModels(r.Context(), token.ID, models)
						}
					}
					if readErr != nil {
						result["warning"] = "账号已创建，部分 Key 模型目录读取失败；可稍后手动刷新"
					}
				}
			}
		}
	}
	// Directory reads never send completion requests or enable discovered models.
	write(w, 201, result)
}
func (s *Server) accountSession(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	v, err := s.Store.AccountSession(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	write(w, 200, v)
}
