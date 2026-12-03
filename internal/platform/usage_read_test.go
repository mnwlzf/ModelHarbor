package platform

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type contractTransport func(*http.Request) (*http.Response, error)

func (f contractTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failedUsageBody struct{}

func (failedUsageBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failedUsageBody) Close() error             { return nil }
func TestUsageReadFailureDistinctFromSizeLimit(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		body       io.ReadCloser
		retry      time.Duration
	}{
		{"read_failure", "upstream_response_read_failed", failedUsageBody{}, 5 * time.Minute},
		{"too_large", "upstream_response_too_large", io.NopCloser(strings.NewReader(strings.Repeat("x", 8*1024*1024+1))), 15 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: contractTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: tc.body}, nil
			})}
			_, err := FetchSub2APIUsage(context.Background(), client, "https://example.test", "fake", "m", "2026-12-03", 1, 20)
			var failure *UsageFetchError
			if !errors.As(err, &failure) || failure.Code != tc.code || failure.Retry != tc.retry {
				t.Fatal(err)
			}
		})
	}
	for _, size := range []int{200, 500, 1000} {
		client := &http.Client{Transport: contractTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("oversized pagination reached upstream")
			return nil, nil
		})}
		if _, err := FetchSub2APIUsage(context.Background(), client, "https://example.test", "fake", "m", "2026-12-03", 1, size); err == nil {
			t.Fatal(size)
		}
	}
}
