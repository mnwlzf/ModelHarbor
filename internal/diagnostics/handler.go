package diagnostics

import (
	"context"
	"log/slog"
)

// DedupeHandler wraps a slog handler so one log line never carries the same
// attribute key twice.
//
// The probe path enriches a context with the planned protocol pair
// (token_id/visit_id/model/client_protocol/upstream_protocol/feature) and the
// relay then enriches the same context with the attempt's resolved pair. Both
// pairs are meaningful, but they share keys, so the JSON line used to carry
// `client_protocol` twice - and parsers disagree on whether the first or the
// last occurrence wins, which silently turns a resolved value into "".
//
// Attributes are kept here rather than pushed straight into the wrapped handler
// so a record-level attribute can override a logger-level one: the innermost
// (most specific) value wins and earlier duplicates are dropped.
type DedupeHandler struct {
	base  slog.Handler
	attrs []slog.Attr
}

// NewDedupeHandler wraps h. It is the handler the process should install, so
// every logger derived from it inherits the guarantee.
func NewDedupeHandler(h slog.Handler) *DedupeHandler {
	return &DedupeHandler{base: h}
}

func (d *DedupeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return d.base.Enabled(ctx, level)
}

func (d *DedupeHandler) Handle(ctx context.Context, r slog.Record) error {
	merged := make([]slog.Attr, 0, len(d.attrs)+r.NumAttrs())
	merged = append(merged, d.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		merged = append(merged, a)
		return true
	})
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	out.AddAttrs(dedupeAttrs(merged)...)
	return d.base.Handle(ctx, out)
}

func (d *DedupeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return d
	}
	merged := make([]slog.Attr, 0, len(d.attrs)+len(attrs))
	merged = append(merged, d.attrs...)
	merged = append(merged, attrs...)
	return &DedupeHandler{base: d.base, attrs: dedupeAttrs(merged)}
}

// WithGroup flushes the attributes collected so far, so they stay outside the
// group, which is the nesting slog promises to callers.
func (d *DedupeHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return d
	}
	base := d.base
	if len(d.attrs) > 0 {
		base = base.WithAttrs(d.attrs)
	}
	return &DedupeHandler{base: base.WithGroup(name)}
}

// dedupeAttrs keeps the last occurrence of every key and drops the earlier
// ones, preserving the order in which the surviving attributes first appeared
// after the duplicates. Attributes with an empty key are inline groups and are
// passed through untouched.
func dedupeAttrs(attrs []slog.Attr) []slog.Attr {
	if len(attrs) < 2 {
		return attrs
	}
	last := make(map[string]int, len(attrs))
	for i, a := range attrs {
		if a.Key != "" {
			last[a.Key] = i
		}
	}
	out := make([]slog.Attr, 0, len(attrs))
	for i, a := range attrs {
		if a.Key == "" || last[a.Key] == i {
			out = append(out, a)
		}
	}
	return out
}
