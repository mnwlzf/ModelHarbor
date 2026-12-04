package diagnostics

import (
	"context"
	"log/slog"
)

// Batch delays evidence until commit. It has a strict bounded memory footprint;
// logs exceeding the detail limit become one count rather than an unbounded list.
type Batch struct {
	ctx    context.Context
	event  string
	items  [][]any
	total  int
	active bool
}

func NewBatch(ctx context.Context, event string) *Batch {
	return &Batch{ctx: ctx, event: event, active: Enabled(ctx, slog.LevelInfo)}
}
func (b *Batch) Add(attrs ...any) {
	if !b.active {
		return
	}
	b.total++
	if len(b.items) < 100 {
		b.items = append(b.items, attrs)
	}
}
func (b *Batch) Flush() {
	if !b.active {
		return
	}
	for _, attrs := range b.items {
		Log(b.ctx, slog.LevelInfo, b.event, attrs...)
	}
	if b.total > len(b.items) {
		Log(b.ctx, slog.LevelInfo, b.event+"_summary", "total", b.total, "logged", len(b.items), "omitted", b.total-len(b.items))
	}
}
