package httpapi

import (
	"database/sql"
	"errors"
	"modelharbor/internal/diagnostics"
	"net/http"
	"strings"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

func (s *Server) routeWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, persistence.ErrPoolManaged):
		problem(w, 409, "model_pool_managed", "此模型池由上游 Key 的目录与探测结果自动维护；可停用入口，或在上游 Key 模型页面排除来源")
	case errors.Is(err, persistence.ErrRouteConflict):
		problem(w, 409, "route_version_conflict", "路由已被其他页面修改，当前草稿已保留；请重新加载后核对保存")
	case errors.Is(err, persistence.ErrRouteName):
		problem(w, 409, "duplicate_model", "模型名称已存在或已归档，请使用其他名称")
	case errors.Is(err, persistence.ErrRouteChannel):
		problem(w, 400, "invalid_channel", "候选Key、模型或顺位无效；至少保留1个且最多100个不同候选")
	case errors.Is(err, persistence.ErrModelDisabled):
		problem(w, 400, "model_disabled", "不能添加已手动禁用的模型")
	case errors.Is(err, sql.ErrNoRows):
		problem(w, 404, "route_not_found", "路由不存在或已删除")
	default:
		s.internal(w, err)
	}
}

func (s *Server) updateRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Version  int64  `json:"version"`
		Name     string `json:"name"`
		Strategy string `json:"strategy"`
		Enabled  *bool  `json:"enabled"`
		Channels []struct {
			TokenID       int64  `json:"tokenId"`
			UpstreamModel string `json:"upstreamModel"`
			Priority      int    `json:"priority"`
			Disabled      bool   `json:"disabled"`
		} `json:"channels"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Version < 1 || in.Enabled == nil {
		problem(w, 400, "route_version_required", "请提供加载时的路由版本和启停状态")
		return
	}
	v := domain.Route{ID: id, Version: in.Version, Name: strings.TrimSpace(in.Name), Strategy: in.Strategy, Enabled: *in.Enabled}
	for _, c := range in.Channels {
		v.Channels = append(v.Channels, domain.Channel{TokenID: c.TokenID, UpstreamModel: strings.TrimSpace(c.UpstreamModel), Priority: c.Priority, Disabled: c.Disabled})
	}
	if err := s.Store.UpdateRoute(r.Context(), v); err != nil {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.route_update_rejected", "route_id", id, "loaded_version", in.Version, "error_class", routeErrorClass(err))
		s.routeWriteError(w, err)
		return
	}
	s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("admin.route_updated", "route_id", id, "version", in.Version+1, "strategy", v.Strategy, "enabled", v.Enabled, "candidate_count", len(v.Channels))
	write(w, 200, map[string]int64{"id": id, "version": in.Version + 1})
}
func (s *Server) changeRouteState(w http.ResponseWriter, r *http.Request) { s.routeState(w, r, false) }
func (s *Server) deleteRoute(w http.ResponseWriter, r *http.Request)      { s.routeState(w, r, true) }
func (s *Server) routeState(w http.ResponseWriter, r *http.Request, remove bool) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Version int64 `json:"version"`
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Version < 1 || !remove && in.Enabled == nil || remove && in.Enabled != nil {
		problem(w, 400, "route_version_required", "请提供当前版本；切换启停时需明确状态")
		return
	}
	if err := s.Store.ChangeRouteState(r.Context(), id, in.Version, in.Enabled); err != nil {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.route_state_change_rejected", "route_id", id, "loaded_version", in.Version, "deleted", remove, "error_class", routeErrorClass(err))
		s.routeWriteError(w, err)
		return
	}
	if remove {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("admin.route_archived", "route_id", id, "version", in.Version+1)
	} else {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("admin.route_state_changed", "route_id", id, "version", in.Version+1, "enabled", *in.Enabled)
	}
	write(w, 200, map[string]int64{"id": id, "version": in.Version + 1})
}

func routeErrorClass(err error) string {
	switch {
	case errors.Is(err, persistence.ErrRouteConflict):
		return "version_conflict"
	case errors.Is(err, persistence.ErrRouteName):
		return "name_conflict"
	case errors.Is(err, persistence.ErrRouteChannel):
		return "invalid_channel"
	case errors.Is(err, persistence.ErrModelDisabled):
		return "model_disabled"
	case errors.Is(err, sql.ErrNoRows):
		return "route_not_found"
	default:
		return "storage_error"
	}
}
