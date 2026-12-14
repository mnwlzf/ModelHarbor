// 手动同步与同步游标端点：MH-SPEC-02 FR-UP-020；MH-SPEC-10 §3.2。
package upstreamapi

import (
	"errors"
	"net/http"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/upstreamsync"
)

func (h *handler) syncAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetAccount(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	results, err := h.deps.Sync.DiscoverAccount(r.Context(), id)
	if err != nil {
		h.syncError(w, err)
		return
	}
	h.writeSyncResults(w, results)
}

func (h *handler) syncSite(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetSite(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	results, err := h.deps.Sync.DiscoverSite(r.Context(), id)
	if err != nil {
		h.syncError(w, err)
		return
	}
	h.writeSyncResults(w, results)
}

func (h *handler) syncAll(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	results, err := h.deps.Sync.DiscoverAll(r.Context())
	if err != nil {
		h.syncError(w, err)
		return
	}
	h.writeSyncResults(w, results)
}

// writeSyncResults 返回逐 Key 结果；单个失败不中断、也不把整体判为失败（FR-UP-020）。
func (h *handler) writeSyncResults(w http.ResponseWriter, results []upstreamsync.Result) {
	failed := 0
	for _, result := range results {
		if result.Error != "" {
			failed++
		}
	}
	if results == nil {
		results = []upstreamsync.Result{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"results": results,
		"total":   len(results),
		"failed":  failed,
	})
}

func (h *handler) syncError(w http.ResponseWriter, err error) {
	if errors.Is(err, persistence.ErrNotFound) {
		h.fail(w, http.StatusNotFound, domain.CodeNotFound, "记录不存在")
		return
	}
	h.logger().Error("upstreamapi.sync_failed", "errorCode", "storage_error")
	h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "同步失败")
}

type syncJob struct {
	TokenID     int64      `json:"tokenId"`
	Version     int        `json:"version"`
	NextRefresh *time.Time `json:"nextRefresh"`
	LastRefresh *time.Time `json:"lastRefresh"`
	LastError   string     `json:"lastError,omitempty"`
}

// syncJobs 查询目录刷新游标（真实持久化事实）。
//
// M0 只有"目录刷新"这一类同步任务；管理快照同步（FR-UP-013~020）在 M1，
// 届时再接入 sync_jobs 表。这里不伪造任务状态。
func (h *handler) syncJobs(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	states, err := h.deps.Store.ListPoolStates(r.Context())
	if err != nil {
		h.storeError(w, err, domain.CodeNotFound)
		return
	}
	jobs := make([]syncJob, 0, len(states))
	for _, state := range states {
		jobs = append(jobs, syncJob{
			TokenID:     state.TokenID,
			Version:     state.Version,
			NextRefresh: state.NextRefresh,
			LastRefresh: state.LastRefresh,
			LastError:   state.LastError,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": jobs, "total": len(jobs)})
}
