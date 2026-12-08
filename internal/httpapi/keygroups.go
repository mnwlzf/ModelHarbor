package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

type keyGroupStatus struct {
	GroupID      int64    `json:"groupId"`
	Name         string   `json:"name"`
	Platform     string   `json:"platform"`
	Status       string   `json:"status"`
	Rate         *float64 `json:"rate"`
	Subscription string   `json:"subscriptionType"`
	KeyCount     int      `json:"keyCount"`
}

// accountKeyGroups lists upstream groups with how many keys already exist, so
// the operator can see at once which groups are still unbound.
func (s *Server) accountKeyGroups(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	site, _, err := s.Store.TokenOwnerByAccount(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	if site.Platform != "sub2api" {
		problem(w, 409, "unsupported_platform", "按分组创建仅适配 Sub2API；当前平台请手动录入 Key")
		return
	}
	state, err := s.Store.ManagementState(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	out := map[string]any{"groups": []keyGroupStatus{}, "requiresSync": true, "syncedAt": ""}
	if state.Snapshot == nil {
		write(w, 200, out)
		return
	}
	counts := map[int64]int{}
	for _, key := range state.Snapshot.Keys {
		if key.GroupID != nil {
			counts[*key.GroupID]++
		}
	}
	groups := []keyGroupStatus{}
	for _, group := range state.Snapshot.Groups {
		rate := group.Rate
		if group.UserRate != nil {
			rate = group.UserRate
		}
		groups = append(groups, keyGroupStatus{GroupID: group.ID, Name: group.Name, Platform: group.Platform, Status: group.Status, Rate: rate, Subscription: group.SubscriptionType, KeyCount: counts[group.ID]})
	}
	out["groups"] = groups
	out["requiresSync"] = false
	out["syncedAt"] = state.Snapshot.SyncedAt
	write(w, 200, out)
}

type bulkCreateResult struct {
	Created      []map[string]any `json:"created"`
	Failed       []map[string]any `json:"failed"`
	Skipped      []string         `json:"skipped"`
	EnabledLocal int              `json:"enabledLocal"`
	SyncWarning  string           `json:"syncWarning,omitempty"`
}

func (s *Server) createAccountKeysByGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		GroupIDs      []int64 `json:"groupIds"`
		CreateMissing bool    `json:"createMissing"`
		NamePrefix    string  `json:"namePrefix"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.NamePrefix = strings.TrimSpace(in.NamePrefix)
	if len(in.NamePrefix) > 60 || strings.ContainsAny(in.NamePrefix, "\r\n") {
		problem(w, 400, "invalid_prefix", "名称前缀过长或包含非法字符")
		return
	}
	if !in.CreateMissing && len(in.GroupIDs) == 0 {
		problem(w, 400, "invalid_selection", "请选择要创建的分组，或使用一键创建缺失")
		return
	}
	if len(in.GroupIDs) > 20 {
		problem(w, 400, "invalid_selection", "单次最多创建 20 个分组")
		return
	}
	site, account, _, err := s.Store.AccountConnection(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	if site.Platform != "sub2api" {
		problem(w, 409, "unsupported_platform", "按分组创建仅适配 Sub2API")
		return
	}
	if !site.Enabled || !account.Enabled || !account.HasManagementToken {
		problem(w, 409, "management_session_required", "请启用站点与账号并配置管理凭证")
		return
	}
	state, err := s.Store.ManagementState(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	if state.Snapshot == nil {
		problem(w, 409, "sync_required", "请先同步上游数据，读取分组与已有 Key 后再创建")
		return
	}
	counts := map[int64]int{}
	for _, key := range state.Snapshot.Keys {
		if key.GroupID != nil {
			counts[*key.GroupID]++
		}
	}
	byID := map[int64]domain.ManagementGroup{}
	for _, group := range state.Snapshot.Groups {
		byID[group.ID] = group
	}
	targets := []domain.ManagementGroup{}
	excluded := []string{}
	if in.CreateMissing {
		for _, group := range state.Snapshot.Groups {
			if counts[group.ID] > 0 {
				continue
			}
			// Image/video/audio/embedding groups are billed per item, not per
			// token; creating keys there would spend real money outside the token
			// accounting this gateway performs.
			if skip, _ := persistence.ProbeGroupExcluded(group); skip {
				excluded = append(excluded, group.Name)
				continue
			}
			targets = append(targets, group)
		}
	} else {
		seen := map[int64]bool{}
		for _, groupID := range in.GroupIDs {
			group, exists := byID[groupID]
			if !exists || seen[groupID] {
				problem(w, 400, "invalid_selection", "分组不存在或重复")
				return
			}
			seen[groupID] = true
			targets = append(targets, group)
		}
	}
	result := bulkCreateResult{Created: []map[string]any{}, Failed: []map[string]any{}, Skipped: excluded}
	if len(targets) == 0 {
		write(w, 200, result)
		return
	}
	createdIDs := []int64{}
	createdGroups := map[int64]bool{}
	skippedSeen := map[int64]bool{}
	failedSeen := map[int64]bool{}
	// A group whose creation failed in the first round is never retried: the retry
	// exists to replace a 401-rejected credential, and repeating a creation whose
	// outcome is unknown can create the same key twice upstream.
	failedGroups := map[int64]bool{}
	if s.Auth == nil {
		s.Auth = managementauth.New(s.Store)
	}
	err = s.Auth.Do(r.Context(), id, func(managementSite domain.Site, access string) error {
		for _, group := range targets {
			if createdGroups[group.ID] {
				// Created earlier in this same request (a 401 refresh re-runs the
				// callback). It is already reported under created; listing it as
				// skipped as well described the same group twice and made a
				// successful retry look like it had been left alone.
				continue
			}
			if counts[group.ID] > 0 {
				// The group already had keys before this request. Report it once,
				// however many callback rounds run.
				if !skippedSeen[group.ID] {
					skippedSeen[group.ID] = true
					result.Skipped = append(result.Skipped, group.Name)
				}
				continue
			}
			if failedGroups[group.ID] {
				// The first round already reported this group and the upstream may
				// have created the key before the error: retrying could duplicate it.
				continue
			}
			name := group.Name
			if in.NamePrefix != "" {
				name = in.NamePrefix + "-" + group.Name
			}
			created, createErr := platform.CreateSub2APIKey(r.Context(), managementSite, access, name, group.ID)
			if createErr != nil {
				if errors.Is(createErr, platform.ErrManagementUnauthorized) {
					return createErr
				}
				failedGroups[group.ID] = true
				if !failedSeen[group.ID] {
					failedSeen[group.ID] = true
					result.Failed = append(result.Failed, map[string]any{"groupName": group.Name, "reason": createErr.Error()})
				}
				continue
			}
			createdIDs = append(createdIDs, created.ID)
			createdGroups[group.ID] = true
			result.Created = append(result.Created, map[string]any{"groupId": group.ID, "groupName": group.Name, "upstreamId": created.ID})
		}
		return nil
	})
	// Upstream creates are irreversible; import them even when a later group in
	// the same Auth.Do call failed. Otherwise a 401 refresh could leave keys that
	// exist upstream but are invisible locally until the next manual sync.
	if len(createdIDs) > 0 {
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
		defer cancel()
		if syncErr := s.SyncManagement(syncCtx, id); syncErr != nil {
			result.SyncWarning = "上游已创建，但本地同步未完成；请稍后在账号中手动同步"
		} else {
			enabled, enableErr := s.Store.EnableTokensByUpstream(syncCtx, id, createdIDs)
			if enableErr != nil {
				result.SyncWarning = "上游已创建并导入，但启用本地 Key 失败；请手动确认"
			}
			result.EnabledLocal = enabled
			// Imported keys are already enabled by default; count those as well
			// so this result describes usable local keys, not only state changes.
			if enableErr == nil {
				tokens, readErr := s.Store.AccountTokens(syncCtx, id)
				if readErr == nil {
					result.EnabledLocal = 0
					for _, token := range tokens {
						for _, upstreamID := range createdIDs {
							if token.UpstreamID == upstreamID && token.Enabled {
								result.EnabledLocal++
								break
							}
						}
					}
				}
			}
		}
	}
	if err != nil {
		s.tokenWriteError(w, err)
		return
	}
	if len(createdIDs) > 0 {
		// Upstream keys were created and imported; the catalog must not keep
		// advertising the sources it captured before them.
		s.bumpCatalog()
	}
	write(w, 200, result)
}
