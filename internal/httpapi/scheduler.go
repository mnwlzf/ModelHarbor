package httpapi

import (
	"net/http"
	"time"

	"modelharbor/internal/scheduler"
)

// schedulerTaskView 是一个后台循环的对外形状。时间用 RFC3339；从未执行时留空字符串，
// 而不是零值时间——前端要能区分「没跑过」和「跑在 0001 年」。
type schedulerTaskView struct {
	Name           string `json:"name"`
	EverySeconds   int64  `json:"everySeconds"`
	Runs           int64  `json:"runs"`
	LastRunAt      string `json:"lastRunAt"`
	LastDurationMs int64  `json:"lastDurationMs"`
	LastError      string `json:"lastError"`
	NextRunAt      string `json:"nextRunAt"`
}

// schedulerStatus 回答「后台循环在跑什么」：每个任务的上次执行、耗时、结果与下次时间。
// 只读：循环在各自包里按原节拍运行，这里不触发任何工作。
func (s *Server) schedulerStatus(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	tasks := scheduler.Snapshot()
	views := make([]schedulerTaskView, 0, len(tasks))
	for _, task := range tasks {
		view := schedulerTaskView{
			Name:           task.Name,
			EverySeconds:   int64(task.Every / time.Second),
			Runs:           task.Runs,
			LastDurationMs: task.LastDuration.Milliseconds(),
			LastError:      task.LastError,
		}
		if !task.LastRunAt.IsZero() {
			view.LastRunAt = task.LastRunAt.Format(time.RFC3339)
			view.NextRunAt = task.LastRunAt.Add(task.Every).Format(time.RFC3339)
		}
		views = append(views, view)
	}
	write(w, 200, map[string]any{"now": now.Format(time.RFC3339), "tasks": views})
}
