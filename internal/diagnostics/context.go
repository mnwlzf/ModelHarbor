// Package diagnostics carries correlation metadata only; never payloads or credentials.
package diagnostics

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"syscall"

	"modelharbor/internal/secure"
)

type loggerKey struct{}
type requestKey struct{}

func WithLogger(ctx context.Context, logger *slog.Logger, attrs ...any) context.Context {
	if logger == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerKey{}, logger.With(attrs...))
}
func Logger(ctx context.Context) *slog.Logger {
	logger, _ := ctx.Value(loggerKey{}).(*slog.Logger)
	return logger
}
func Enrich(ctx context.Context, attrs ...any) context.Context {
	return WithLogger(ctx, Logger(ctx), attrs...)
}
func Log(ctx context.Context, level slog.Level, event string, attrs ...any) {
	if logger := Logger(ctx); logger != nil {
		logger.Log(ctx, level, event, attrs...)
	}
}
func Enabled(ctx context.Context, level slog.Level) bool {
	logger := Logger(ctx)
	return logger != nil && logger.Enabled(ctx, level)
}
func RequestID(ctx context.Context) string { id, _ := ctx.Value(requestKey{}).(string); return id }
func EnsureRequest(ctx context.Context) (context.Context, string, error) {
	if id := RequestID(ctx); id != "" {
		return ctx, id, nil
	}
	id, err := secure.Token("req_")
	if err != nil {
		return ctx, "", err
	}
	return context.WithValue(ctx, requestKey{}, id), id, nil
}

// Ref allows cross-worker joins without exporting upstream IDs or URLs.
func Ref(value string) string {
	if value == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(digest[:12])
}

// ErrorClass never calls Error(): wrapped transport/SQL errors may contain URLs,
// credentials, response bodies or user input.
func ErrorClass(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	var cert *tls.CertificateVerificationError
	var header tls.RecordHeaderError
	var authority x509.UnknownAuthorityError
	if errors.As(err, &cert) || errors.As(err, &header) || errors.As(err, &authority) {
		return "tls_error"
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "dns_error"
	}
	var n net.Error
	if errors.As(err, &n) && n.Timeout() {
		return "timeout"
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "connection_refused"
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return "connection_reset"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "unexpected_eof"
	}
	var db interface{ Code() int }
	if errors.As(err, &db) {
		return "storage_error"
	}
	return "operation_failed"
}
