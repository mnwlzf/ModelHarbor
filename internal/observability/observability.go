// Package observability 提供 JSON 结构化日志与日志脱敏辅助。
//
// 需求编号：MH-SPEC-09 NFR-OBS-001（JSON 输出到标准输出、级别来自配置）、
// NFR-OBS-003（只记错误分类）、NFR-SEC-010（不写认证头/密钥/正文/上游原文/完整 URL）。
//
// 本包只依赖标准库与 internal/config，保持低耦合：上游/存储等错误分类通过
// ErrUpstream / ErrStorage 包装或实现 Classified 接口来标注，避免日志包反向依赖业务包。
package observability

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"modelharbor/internal/config"
)

// 日志事件名见 NFR-OBS-002；本包只定义通用 HTTP 事件名，业务事件由各域自行命名。
const (
	EventHTTPRequest      = "http.request"
	EventHTTPRequestPanic = "http.request_panic"
)

// NewLogger 构建输出到 stdout 的 JSON 日志器；级别来自 MODELHARBOR_LOG_LEVEL（NFR-OBS-001）。
func NewLogger(cfg config.Config) *slog.Logger {
	return newJSONLogger(os.Stdout, cfg.LogLevel)
}

// newJSONLogger 是 NewLogger 的可注入版本，便于测试断言输出格式。
func newJSONLogger(w io.Writer, level slog.Level) *slog.Logger {
	handler := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})
	return slog.New(handler)
}

// RedactPath 把请求路径脱敏成可安全记日志的形式（NFR-SEC-010）：
// 去掉查询串与片段，传入完整 URL 时只保留路径，避免把 token 之类的查询参数写进日志。
func RedactPath(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if u, err := url.Parse(p); err == nil && (u.Scheme != "" || u.Host != "") {
		if u.EscapedPath() == "" {
			return "/"
		}
		return u.EscapedPath()
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return "/"
	}
	return p
}

// 错误分类（error_class）的稳定取值，供请求详情与日志共同使用（NFR-OBS-003）。
const (
	ErrorClassTimeout   = "timeout"
	ErrorClassNetwork   = "network"
	ErrorClassUpstream  = "upstream"
	ErrorClassStorage   = "storage"
	ErrorClassCancelled = "cancelled"
	ErrorClassUnknown   = "unknown"
)

var (
	// ErrUpstream 标记"上游侧失败"（适配器/转发层用 fmt.Errorf("%w: ...", ErrUpstream) 包装）。
	ErrUpstream = errors.New("upstream error")
	// ErrStorage 标记"存储侧失败"（持久层调用失败时由调用方包装）。
	ErrStorage = errors.New("storage error")
)

// Classified 让任意包把错误自带分类暴露给日志（例如上游适配器实现 ErrorClass）。
// 返回值应为上面 ErrorClass* 常量之一；空串表示不参与判定。
type Classified interface {
	ErrorClass() string
}

// ErrorClass 返回稳定的错误分类，日志与请求详情只记分类、不记原文（NFR-OBS-003）。
// 顺序很重要：先判断取消/超时，再判断网络，最后才是显式标记的上下游分类。
func ErrorClass(err error) string {
	if err == nil {
		return ""
	}
	var classified Classified
	if errors.As(err, &classified) {
		if class := strings.TrimSpace(classified.ErrorClass()); class != "" {
			return class
		}
	}
	if errors.Is(err, context.Canceled) {
		return ErrorClassCancelled
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, syscall.ETIMEDOUT) {
		return ErrorClassTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return ErrorClassTimeout
		}
		return ErrorClassNetwork
	}
	if errors.Is(err, ErrUpstream) {
		return ErrorClassUpstream
	}
	if errors.Is(err, ErrStorage) {
		return ErrorClassStorage
	}
	return ErrorClassUnknown
}

// DurationMS 把耗时统一成毫秒整数，避免日志里出现浮点或纳秒噪声。
func DurationMS(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return d.Milliseconds()
}
