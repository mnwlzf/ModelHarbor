package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/scheduler"
)

type schedulerTaskBody struct {
	Name           string `json:"name"`
	EverySeconds   int64  `json:"everySeconds"`
	Runs           int64  `json:"runs"`
	LastRunAt      string `json:"lastRunAt"`
	LastDurationMs int64  `json:"lastDurationMs"`
	LastError      string `json:"lastError"`
	NextRunAt      string `json:"nextRunAt"`
}

func getScheduler(t *testing.T, s *Server) (string, []schedulerTaskBody) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.schedulerStatus(rec, httptest.NewRequest(http.MethodGet, "/scheduler", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Now   string              `json:"now"`
		Tasks []schedulerTaskBody `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.NotNil(t, body.Tasks, "空注册表也必须返回 []，不能是 null")
	return body.Now, body.Tasks
}

func TestSchedulerStatusIsAnEmptyListBeforeAnyRun(t *testing.T) {
	scheduler.Reset()
	s, _ := catalogServer(t)
	now, tasks := getScheduler(t, s)
	require.NotEmpty(t, now)
	require.Empty(t, tasks)
}

func TestSchedulerStatusReportsEveryRun(t *testing.T) {
	scheduler.Reset()
	s, _ := catalogServer(t)
	require.NoError(t, scheduler.Track("pool.maintain", 15*time.Second, func() error { return nil }))
	require.Error(t, scheduler.Track("billing.reconcile", 10*time.Second, func() error { return errSyncBusy }))

	_, tasks := getScheduler(t, s)
	require.Len(t, tasks, 2)
	require.Equal(t, "billing.reconcile", tasks[0].Name, "任务按名字排序，前端不必再排")
	require.EqualValues(t, 10, tasks[0].EverySeconds)
	require.EqualValues(t, 1, tasks[0].Runs)
	require.NotEmpty(t, tasks[0].LastError, "失败要留下分类")
	require.NotEmpty(t, tasks[0].LastRunAt)
	require.NotEmpty(t, tasks[0].NextRunAt)

	require.Equal(t, "pool.maintain", tasks[1].Name)
	require.EqualValues(t, 15, tasks[1].EverySeconds)
	require.Empty(t, tasks[1].LastError)
	// 下次时间 = 上次开始时间 + 节拍，前端据此显示「下次 18:05:08」。
	last, err := time.Parse(time.RFC3339, tasks[1].LastRunAt)
	require.NoError(t, err)
	next, err := time.Parse(time.RFC3339, tasks[1].NextRunAt)
	require.NoError(t, err)
	require.Equal(t, 15*time.Second, next.Sub(last))
}
