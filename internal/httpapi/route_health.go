package httpapi

import (
	"database/sql"
	"errors"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/protocol"
	"net/http"
)

func (s *Server) routeHealth(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("protocol")
	if p == "" {
		p = "chat"
	}
	if !protocol.Supported(p) {
		problem(w, 400, "invalid_protocol", "请选择有效协议")
		return
	}
	routes, err := s.Store.Routes(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	for _, route := range routes {
		if route.ID == id {
			policy := domain.KeyPolicy{Enabled: true, RouteIDs: []int64{id}}
			d, err := s.Gateway.Plan(r.Context(), policy, route, *route.Gateway, p, 1, 1, nil)
			if err != nil {
				s.internal(w, err)
				return
			}
			resets, err := s.Store.RouteCooldownResets(r.Context(), id)
			if err != nil {
				s.internal(w, err)
				return
			}
			write(w, 200, map[string]any{"decision": d, "resets": resets})
			return
		}
	}
	problem(w, 404, "route_not_found", "路由不存在或已删除")
}

func (s *Server) resetRouteCooldown(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Version   int64                  `json:"version"`
		ChannelID int64                  `json:"channelId"`
		Cooldown  domain.GatewayCooldown `json:"cooldown"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Version < 1 || in.ChannelID < 1 || in.Cooldown.Scope == "" || in.Cooldown.Until == "" || in.Cooldown.Reason == "" {
		problem(w, 400, "invalid_cooldown_reset", "请刷新状态后选择要解除的冷却")
		return
	}
	err := s.Store.ResetRouteCooldown(r.Context(), id, in.Version, in.ChannelID, in.Cooldown)
	switch {
	case errors.Is(err, persistence.ErrCooldownConflict):
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.cooldown_reset_rejected", "route_id", id, "channel_id", in.ChannelID, "version", in.Version, "error_class", "cooldown_changed")
		problem(w, 409, "cooldown_changed", "冷却已变化或到期，请刷新后重试")
	case errors.Is(err, sql.ErrNoRows):
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.cooldown_reset_rejected", "route_id", id, "channel_id", in.ChannelID, "version", in.Version, "error_class", "channel_not_found")
		problem(w, 404, "channel_not_found", "路由或候选不存在")
	case err != nil:
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.cooldown_reset_rejected", "route_id", id, "channel_id", in.ChannelID, "version", in.Version, "scope_type", scopeType(in.Cooldown.Scope), "error_class", routeErrorClass(err))
		s.routeWriteError(w, err)
	default:
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("admin.cooldown_reset", "route_id", id, "channel_id", in.ChannelID, "version", in.Version, "scope_type", scopeType(in.Cooldown.Scope), "reason", in.Cooldown.Reason, "original_until", in.Cooldown.Until)
		write(w, 200, map[string]bool{"reset": true})
	}
}

func scopeType(scope string) string {
	for i, c := range scope {
		if c == ':' {
			switch prefix := scope[:i]; prefix {
			case "account", "token", "channel":
				return prefix
			default:
				return "unknown"
			}
		}
	}
	return "unknown"
}
