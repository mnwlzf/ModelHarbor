package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// FR-POOL-022/034：决策读取必须只返回窗口内记录、按 at 倒序，并把 NULL 的 reason/tier
// 还原为空字符串；空结果返回空切片而不是 nil。
func TestListProbeDecisionsFiltersOrdersAndLimit(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	base := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

	seed := []struct {
		tokenID          int64
		decision, reason string
		tier             string
		at               time.Time
	}{
		{tokenID: 1, decision: "skipped", reason: "not_due", tier: "discovery", at: base.Add(-8 * time.Hour)},
		{tokenID: 1, decision: "probe", reason: "", tier: "", at: base.Add(-3 * time.Hour)},
		{tokenID: 1, decision: "probe", reason: "queue", tier: "revalidation", at: base.Add(-2 * time.Hour)},
		{tokenID: 2, decision: "skipped", reason: "gate_cooldown", tier: "", at: base.Add(-1 * time.Hour)},
		{tokenID: 3, decision: "skipped", reason: "budget_rate", tier: "discovery", at: base.Add(-4 * time.Hour)},
	}
	for _, row := range seed {
		if err := s.AddProbeDecision(ctx, row.tokenID, row.decision, row.reason, row.tier, row.at); err != nil {
			t.Fatalf("add decision: %v", err)
		}
	}

	since := base.Add(-4 * time.Hour)
	got, err := s.ListProbeDecisions(ctx, since, 10)
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("decisions = %d, want 4 (old row must be filtered): %+v", len(got), got)
	}
	want := []struct {
		tokenID  int64
		decision string
		reason   string
		tier     string
		at       time.Time
	}{
		{tokenID: 2, decision: "skipped", reason: "gate_cooldown", tier: "", at: base.Add(-1 * time.Hour)},
		{tokenID: 1, decision: "probe", reason: "queue", tier: "revalidation", at: base.Add(-2 * time.Hour)},
		{tokenID: 1, decision: "probe", reason: "", tier: "", at: base.Add(-3 * time.Hour)},
		{tokenID: 3, decision: "skipped", reason: "budget_rate", tier: "discovery", at: base.Add(-4 * time.Hour)},
	}
	for i, w := range want {
		d := got[i]
		if d.TokenID != w.tokenID || d.Decision != w.decision || d.Reason != w.reason || d.Tier != w.tier {
			t.Fatalf("decision[%d] = %+v, want %+v", i, d, w)
		}
		if !d.At.Equal(w.at) {
			t.Fatalf("decision[%d].At = %s, want %s", i, d.At, w.at)
		}
	}

	// limit 截断最新若干条。
	limited, err := s.ListProbeDecisions(ctx, since, 2)
	if err != nil {
		t.Fatalf("list decisions limited: %v", err)
	}
	if len(limited) != 2 || limited[0].TokenID != 2 || limited[1].TokenID != 1 || !limited[1].At.Equal(base.Add(-2*time.Hour)) {
		t.Fatalf("limited decisions = %+v", limited)
	}

	// limit 超过上限按 500 封顶（只验证不报错且仍返回全部 4 条）。
	capped, err := s.ListProbeDecisions(ctx, since, 100000)
	if err != nil {
		t.Fatalf("list decisions capped: %v", err)
	}
	if len(capped) != 4 {
		t.Fatalf("capped decisions = %d, want 4", len(capped))
	}

	// limit<=0 使用默认值 50。
	defaulted, err := s.ListProbeDecisions(ctx, since, 0)
	if err != nil {
		t.Fatalf("list decisions default limit: %v", err)
	}
	if len(defaulted) != 4 {
		t.Fatalf("default-limit decisions = %d, want 4", len(defaulted))
	}

	// 零值 since 表示不加时间过滤：全部 5 行（含窗口外那条）都返回，仍按时间倒序。
	all, err := s.ListProbeDecisions(ctx, time.Time{}, 10)
	if err != nil {
		t.Fatalf("list decisions zero since: %v", err)
	}
	if len(all) != 5 || all[0].TokenID != 2 || all[4].TokenID != 1 || !all[4].At.Equal(base.Add(-8*time.Hour)) {
		t.Fatalf("zero-since decisions = %+v, want 5 rows oldest last", all)
	}
}

// RFC3339Nano 文本会裁掉小数尾零：同一秒内的整秒时刻（"…T09:00:00Z"）与带小数时刻
// （"…T09:00:00.5Z"）按字符串比较顺序相反。读取必须按真实时刻过滤和倒序。
func TestListProbeDecisionsOrdersMixedFractionalTimes(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	base := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

	// 插入顺序故意不与时刻顺序一致（id 递增 1..4）。
	seed := []struct {
		tokenID int64
		at      time.Time
	}{
		{tokenID: 1, at: base},
		{tokenID: 2, at: base.Add(500 * time.Millisecond)},
		{tokenID: 3, at: base.Add(1500 * time.Millisecond)},
		{tokenID: 4, at: base.Add(250 * time.Millisecond)},
	}
	for _, row := range seed {
		if err := s.AddProbeDecision(ctx, row.tokenID, "probe", "", "", row.at); err != nil {
			t.Fatalf("add decision: %v", err)
		}
	}

	tokenOrder := func(list []domain.ProbeDecision) []int64 {
		out := make([]int64, 0, len(list))
		for _, d := range list {
			out = append(out, d.TokenID)
		}
		return out
	}
	got, err := s.ListProbeDecisions(ctx, base.Add(-time.Second), 10)
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	if order := tokenOrder(got); len(order) != 4 || order[0] != 3 || order[1] != 2 || order[2] != 4 || order[3] != 1 {
		t.Fatalf("all decisions order = %v, want [3 2 4 1]", order)
	}

	// since 落在同一秒的中间：只保留 at >= since 的行（整秒行不得因字符串比较被误留/误删）。
	got, err = s.ListProbeDecisions(ctx, base.Add(300*time.Millisecond), 10)
	if err != nil {
		t.Fatalf("list decisions mid-second: %v", err)
	}
	if order := tokenOrder(got); len(order) != 2 || order[0] != 3 || order[1] != 2 {
		t.Fatalf("mid-second decisions = %v, want [3 2]", order)
	}

	// 边界含等号：at 恰好等于 since 的整秒行保留。
	got, err = s.ListProbeDecisions(ctx, base, 10)
	if err != nil {
		t.Fatalf("list decisions at boundary: %v", err)
	}
	if order := tokenOrder(got); len(order) != 4 || order[3] != 1 {
		t.Fatalf("at-boundary decisions = %v, want [3 2 4 1]", order)
	}
}

func TestListProbeDecisionsEmptyIsNonNil(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	base := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

	empty, err := s.ListProbeDecisions(ctx, base.Add(-time.Hour), 10)
	if err != nil {
		t.Fatalf("list empty decisions: %v", err)
	}
	if empty == nil {
		t.Fatal("empty result must be a non-nil slice")
	}
	if len(empty) != 0 {
		t.Fatalf("empty result = %+v", empty)
	}

	// 窗口外的记录同样返回空切片；恰好落在 since 上的记录按 at >= since 保留。
	if err := s.AddProbeDecision(ctx, 7, "skipped", "not_due", "discovery", base); err != nil {
		t.Fatalf("add boundary decision: %v", err)
	}
	before, err := s.ListProbeDecisions(ctx, base.Add(time.Second), 10)
	if err != nil {
		t.Fatalf("list before boundary: %v", err)
	}
	if before == nil || len(before) != 0 {
		t.Fatalf("before-boundary result = %#v, want empty non-nil", before)
	}
	atBoundary, err := s.ListProbeDecisions(ctx, base, 10)
	if err != nil {
		t.Fatalf("list at boundary: %v", err)
	}
	if len(atBoundary) != 1 || atBoundary[0].TokenID != 7 {
		t.Fatalf("at-boundary result = %+v, want the boundary row", atBoundary)
	}
}
