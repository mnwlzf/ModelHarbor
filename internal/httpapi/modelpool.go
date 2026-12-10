package httpapi

import (
	"database/sql"
	"errors"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"net/http"
	"strconv"
	"time"
)

func (s *Server) modelPoolOverview(w http.ResponseWriter, r *http.Request) {
	page, size := 1, 20
	for key, target := range map[string]*int{"page": &page, "pageSize": &size} {
		if raw := r.URL.Query().Get(key); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 1 || key == "page" && v > 1000000 || key == "pageSize" && v > 50 {
				problem(w, 400, "invalid_page", "页码或每页条数无效（每页最多 50）")
				return
			}
			*target = v
		}
	}
	search := r.URL.Query().Get("search")
	if len(search) > 200 {
		problem(w, 400, "invalid_search", "模型搜索条件过长")
		return
	}
	// reach splits the overview into the models at least one key can reach and
	// the ones no key can reach; an unknown value is rejected so a typo cannot
	// put unreachable models back on the main tab.
	reach := r.URL.Query().Get("reach")
	if reach == "" {
		reach = persistence.PoolReachAll
	}
	if !persistence.ValidPoolReach(reach) {
		problem(w, 400, "invalid_reach", "可达筛选无效（只能是 ready、unreachable 或 all）")
		return
	}
	// siteId narrows the page to one site's keys; it is a positive id or absent.
	var siteID int64
	if raw := r.URL.Query().Get("siteId"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1 {
			problem(w, 400, "invalid_site", "站点筛选无效")
			return
		}
		siteID = v
	}
	overview, err := s.Store.ModelPoolOverviewReach(r.Context(), persistence.PoolOverviewQuery{Page: page, Size: size, Search: search, Reach: reach, SiteID: siteID})
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, overview)
}

// resetTokenProbes handles POST /tokens/{id}/probe-reset: schedule a fresh probe
// for every model of the key, e.g. after the site address or proxy changed and the
// old evidence no longer applies.
func (s *Server) resetTokenProbes(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	n, err := s.Store.ResetTokenProbes(r.Context(), id, time.Now())
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "key_not_found", "上游 Key 不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("model_pool.probes_reset", "token_id", id, "rows", n)
	write(w, 200, map[string]int{"reset": n})
}

func (s *Server) modelPool(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPut {
		var cfg domain.ModelPoolConfig
		if !decode(w, r, &cfg) {
			return
		}
		if !persistence.ValidPoolConfig(cfg) {
			problem(w, 400, "invalid_pool_config", "请设置有效协议、5–1440 分钟刷新、每日 1–100 次探测及 1–168 小时有效期")
			return
		}
		err := s.Store.SetPoolConfig(r.Context(), id, cfg)
		if errors.Is(err, persistence.ErrRouteConflict) {
			problem(w, 409, "pool_version_conflict", "配置已变化，请刷新后重新保存")
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, 404, "key_not_found", "上游 Key 不存在")
			return
		}
		if err != nil {
			s.internal(w, err)
			return
		}
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("model_pool.config_updated", "token_id", id, "enabled", cfg.Enabled, "auto_probe", cfg.AutoProbe, "probe_profile", cfg.ProbeProfile, "probe_reasoning", cfg.ProbeReasoning, "probe_continuation", cfg.ProbeContinuation, "protocols", cfg.Protocols, "client_protocols", cfg.ProbeClientProtocols, "daily_probe_limit", cfg.ProbeDailyLimit, "version", cfg.Version+1)
	}
	v, err := s.Store.PoolStatus(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "key_not_found", "上游 Key 不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, v)
}
