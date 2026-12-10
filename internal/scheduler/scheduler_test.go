package scheduler

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSnapshotStartsEmpty(t *testing.T) {
	Reset()
	require.Empty(t, Snapshot())
}

func TestTrackRecordsSuccessAndFailure(t *testing.T) {
	Reset()
	require.NoError(t, Track("pool.maintain", 15*time.Second, func() error { return nil }))
	// 一个把上游地址写进错误文本的失败：记录里只能留下分类。
	leak := errors.New("GET https://secret.example.com/v1/models: 502 from upstream")
	require.Error(t, Track("billing.reconcile", 10*time.Second, func() error { return leak }))

	tasks := Snapshot()
	require.Len(t, tasks, 2)
	require.Equal(t, "billing.reconcile", tasks[0].Name, "按名字排序")
	require.Equal(t, "pool.maintain", tasks[1].Name)

	require.EqualValues(t, 1, tasks[0].Runs)
	require.NotEmpty(t, tasks[0].LastError, "失败必须留下分类")
	require.NotContains(t, tasks[0].LastError, "secret.example.com", "错误原文不得外泄")
	require.NotContains(t, tasks[0].LastError, " ", "分类是稳定码，不是错误文本")

	require.EqualValues(t, 1, tasks[1].Runs)
	require.Empty(t, tasks[1].LastError, "成功必须清掉上一次的错误")
	require.False(t, tasks[1].LastRunAt.IsZero())
	require.Equal(t, 15*time.Second, tasks[1].Every)
}

func TestTrackClearsPreviousErrorOnSuccess(t *testing.T) {
	Reset()
	require.Error(t, Track("management.sync", time.Minute, func() error { return errors.New("boom") }))
	require.NotEmpty(t, Snapshot()[0].LastError)
	require.NoError(t, Track("management.sync", time.Minute, func() error { return nil }))
	state := Snapshot()[0]
	require.Empty(t, state.LastError)
	require.EqualValues(t, 2, state.Runs)
}

func TestTrackCountsConcurrentRuns(t *testing.T) {
	Reset()
	const workers = 50
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = Track("credential.refresh", time.Minute, func() error { return nil })
		}()
	}
	wg.Wait()
	require.EqualValues(t, workers, Snapshot()[0].Runs)
}

func TestSnapshotIsACopy(t *testing.T) {
	Reset()
	require.NoError(t, Track("pool.first", time.Second, func() error { return nil }))
	tasks := Snapshot()
	tasks[0].Runs = 999
	require.EqualValues(t, 1, Snapshot()[0].Runs, "返回值必须与内部状态隔离")
}
