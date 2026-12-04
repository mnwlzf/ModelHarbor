package diagnostics

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

type secretError struct{}

func (secretError) Error() string { panic("must never format raw diagnostic error") }
func TestErrorClassificationNeverFormatsProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""}, {secretError{}, "operation_failed"}, {context.Canceled, "cancelled"}, {context.DeadlineExceeded, "deadline_exceeded"}, {io.ErrUnexpectedEOF, "unexpected_eof"}, {&net.DNSError{Name: "private-host", Err: "private-secret"}, "dns_error"}, {&url.Error{Op: "Post", URL: "https://private-secret@host/?key=private-key", Err: syscall.ECONNREFUSED}, "connection_refused"},
	} {
		if got := ErrorClass(tc.err); got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
}
func TestGeneratedIDAndSafeRefs(t *testing.T) {
	ctx, id, err := EnsureRequest(context.Background())
	if err != nil || !strings.HasPrefix(id, "req_") {
		t.Fatal(err)
	}
	_, again, err := EnsureRequest(ctx)
	if err != nil || id != again {
		t.Fatal("correlation changed")
	}
	if Ref("") != "" || Ref("client:secret") == Ref("secret") || strings.Contains(Ref("secret"), "secret") || Ref("secret") != Ref("secret") {
		t.Fatal("bad correlation digest")
	}
}
func TestTransactionLogBufferIsBoundedAndExplicit(t *testing.T) {
	var out bytes.Buffer
	ctx := WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&out, nil)))
	b := NewBatch(ctx, "test.committed")
	for n := 0; n < 300; n++ {
		b.Add("item", n)
	}
	if len(b.items) != 100 || out.Len() != 0 {
		t.Fatal("unbounded or precommit logging")
	}
	b.Flush()
	if strings.Count(out.String(), "\n") != 101 || !strings.Contains(out.String(), `"omitted":200`) {
		t.Fatal(out.String())
	}
	unused := NewBatch(context.Background(), "unused")
	unused.Add("err", errors.New("sensitive"))
	if len(unused.items) != 0 {
		t.Fatal("allocated with no logger")
	}
}
