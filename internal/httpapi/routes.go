package httpapi

import (
	"database/sql"
	"errors"
	"modelharbor/internal/diagnostics"
	"net/http"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

func (s *Server) routeWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, persistence.ErrPoolManaged):
		problem(w, 409, "model_pool_managed", "仅允许调整自动生成的路由；模型与候选身份及探测协议由上游 Key 的目录和探测结果维护")
	case errors.Is(err, persistence.ErrRouteConflict):
		problem(w, 409, "route_version_conflict", "路由已被其他页面修改，当前草稿已保留；请重新加载后核对保存")
	case errors.Is(err, persistence.ErrRouteName):
		problem(w, 409, "duplicate_model", "模型名称已存在或已归档，请使用其他名称")
	case errors.Is(err, persistence.ErrRouteChannel):
		problem(w, 400, "invalid_channel", "候选顺位或策略无效；请完整提交当前候选，不得添加、遗漏或重复渠道")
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
		Strategy string `json:"strategy"`
		Enabled  *bool  `json:"enabled"`
		Channels []struct {
			ChannelID int64 `json:"channelId"`
			Priority  int   `json:"priority"`
			Disabled  bool  `json:"disabled"`
		} `json:"channels"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Version < 1 || in.Enabled == nil {
		problem(w, 400, "route_version_required", "请提供加载时的路由版本和启停状态")
		return
	}
	v := domain.Route{ID: id, Version: in.Version, Strategy: in.Strategy, Enabled: *in.Enabled}
	for _, c := range in.Channels {
		v.Channels = append(v.Channels, domain.Channel{ID: c.ChannelID, Priority: c.Priority, Disabled: c.Disabled})
	}
	if err := s.Store.AdjustRoute(r.Context(), v); err != nil {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.route_update_rejected", "route_id", id, "loaded_version", in.Version, "error_class", routeErrorClass(err))
		s.routeWriteError(w, err)
		return
	}
	s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("admin.route_updated", "route_id", id, "version", in.Version+1, "strategy", v.Strategy, "enabled", v.Enabled, "candidate_count", len(v.Channels))
	s.bumpCatalog()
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
	if !remove {
		routes, err := s.Store.Routes(r.Context())
		if err != nil {
			s.internal(w, err)
			return
		}
		for _, route := range routes {
			if route.ID == id && !route.Managed {
				s.routeWriteError(w, persistence.ErrPoolManaged)
				return
			}
		}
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
	s.bumpCatalog()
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
