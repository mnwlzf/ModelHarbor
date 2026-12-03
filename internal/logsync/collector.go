// Package logsync implements resumable pagination independently of platform APIs.
// A Source must guarantee a fixed query window and stable cursors; page numbers
// over a changing dataset are not a valid Source without reconciliation.
package logsync

import (
	"context"
	"fmt"
)

type Record struct {
	ID           string `json:"id"`
	OccurredAt   string `json:"occurredAt"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
}

type Page struct {
	Records    []Record
	NextCursor string
	Complete   bool
}
type Source interface {
	Fetch(context.Context, string) (Page, error)
}
type Job struct {
	ID        string `json:"id"`
	Scope     string `json:"scope"`
	Cursor    string `json:"-"`
	Status    string `json:"status"`
	Pages     int    `json:"pages"`
	Read      int    `json:"read"`
	Inserted  int    `json:"inserted"`
	ErrorCode string `json:"errorCode"`
}
type Repository interface {
	Load(context.Context, string) (Job, error)
	Seen(context.Context, string, string) (bool, error)
	// Commit must atomically write records, consumed cursor, and next checkpoint.
	Commit(context.Context, Job, string, Page) (Job, error)
	Fail(context.Context, string, string) error
}

type Collector struct {
	Repository Repository
	MaxPages   int
}

func (c Collector) Run(ctx context.Context, id string, source Source) (Job, error) {
	j, err := c.Repository.Load(ctx, id)
	if err != nil {
		return j, err
	}
	if j.Status == "complete" {
		return j, nil
	}
	limit := c.MaxPages
	if limit <= 0 {
		limit = 10000
	}
	fail := func(code string) (Job, error) {
		// Persist failure even if the caller cancelled the in-flight request.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), failureTimeout)
		defer cancel()
		if e := c.Repository.Fail(cleanup, id, code); e != nil {
			return j, fmt.Errorf("%s: cannot save sync state: %w", code, e)
		}
		j.Status = "partial"
		j.ErrorCode = code
		return j, fmt.Errorf("log collection incomplete: %s", code)
	}
	for count := 0; count < limit; count++ {
		if ctx.Err() != nil {
			return fail("cancelled")
		}
		seen, e := c.Repository.Seen(ctx, id, j.Cursor)
		if e != nil {
			return fail("checkpoint_read_failed")
		}
		if seen {
			return fail("cursor_cycle")
		}
		page, e := source.Fetch(ctx, j.Cursor)
		if e != nil {
			return fail("upstream_fetch_failed")
		}
		if page.Complete && page.NextCursor != "" || !page.Complete && page.NextCursor == "" || !page.Complete && len(page.Records) == 0 {
			return fail("invalid_pagination")
		}
		if !page.Complete {
			if page.NextCursor == j.Cursor {
				return fail("cursor_cycle")
			}
			seen, e = c.Repository.Seen(ctx, id, page.NextCursor)
			if e != nil {
				return fail("checkpoint_read_failed")
			}
			if seen {
				return fail("cursor_cycle")
			}
		}
		for _, r := range page.Records {
			if r.ID == "" || r.OccurredAt == "" || r.InputTokens < 0 || r.OutputTokens < 0 {
				return fail("invalid_record")
			}
		}
		previous := j.Cursor
		j, e = c.Repository.Commit(ctx, j, previous, page)
		if e != nil {
			return fail("page_commit_failed")
		}
		if page.Complete {
			return j, nil
		}
	}
	return fail("page_limit_exceeded")
}
