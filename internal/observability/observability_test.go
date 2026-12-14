// Package observability 的单元测试：日志格式、级别过滤、脱敏与错误分类。
package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"testing"

	"modelharbor/internal/config"
)

// readJSONLine 解析单行 JSON 日志，失败直接报错（NFR-OBS-001 要求合法 JSON）。
func readJSONLine(t *testing.T, raw string) map[string]any {
	t.Helper()
	line := strings.TrimSpace(raw)
	if line == "" {
		t.Fatal("日志输出为空")
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("日志不是合法 JSON：%v（原文 %q）", err, line)
	}
	return entry
}

// TestNewLoggerWritesJSONToStdout 覆盖 NFR-OBS-001：NewLogger 输出 stdout、合法 JSON、含时间/级别/msg。
func TestNewLoggerWritesJSONToStdout(t *testing.T) {
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建管道失败：%v", err)
	}
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = orig })

	logger := NewLogger(config.Config{LogLevel: slog.LevelInfo})
	logger.Info("http.server_started", "address", "127.0.0.1:18080", "workersEnabled", true)

	if err := w.Close(); err != nil {
		t.Fatalf("关闭写入端失败：%v", err)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("读取日志失败：%v", err)
	}
	os.Stdout = orig

	entry := readJSONLine(t, string(raw))
	if _, ok := entry["time"]; !ok {
		t.Errorf("缺少 time 字段：%v", entry)
	}
	if got := entry["level"]; got != "INFO" {
		t.Errorf("level = %v，期望 INFO", got)
	}
	if got := entry["msg"]; got != "http.server_started" {
		t.Errorf("msg = %v，期望 http.server_started", got)
	}
	if got := entry["address"]; got != "127.0.0.1:18080" {
		t.Errorf("address = %v", got)
	}
}

func TestJSONLoggerLevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	logger := newJSONLogger(&buf, slog.LevelWarn)
	logger.Debug("debug.event")
	logger.Info("info.event")
	logger.Warn("warn.event")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("WARN 级别应只输出 1 行，实际 %d 行：%q", len(lines), buf.String())
	}
	entry := readJSONLine(t, lines[0])
	if got := entry["msg"]; got != "warn.event" {
		t.Errorf("msg = %v，期望 warn.event", got)
	}
	if got := entry["level"]; got != "WARN" {
		t.Errorf("level = %v，期望 WARN", got)
	}
}

func TestRedactPath(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"查询串被去掉", "/api/v1/admin/status?token=secret", "/api/v1/admin/status"},
		{"片段被去掉", "/v1/models#frag", "/v1/models"},
		{"完整 URL 只留路径", "https://user:pass@example.com/v1/chat/completions?key=leak", "/v1/chat/completions"},
		{"无查询串保持不变", "/v1/models", "/v1/models"},
		{"空路径", "", ""},
		{"仅查询串", "?a=1", "/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactPath(tc.in); got != tc.want {
				t.Errorf("RedactPath(%q) = %q，期望 %q", tc.in, got, tc.want)
			}
		})
	}
	if got := RedactPath("/v1/models?key=leak"); strings.Contains(got, "leak") {
		t.Errorf("脱敏后仍含查询参数：%q", got)
	}
}

func TestErrorClass(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"取消", context.Canceled, ErrorClassCancelled},
		{"超时", context.DeadlineExceeded, ErrorClassTimeout},
		{"包装超时", fmt.Errorf("调用上游: %w", context.DeadlineExceeded), ErrorClassTimeout},
		{"上游", fmt.Errorf("list models: %w", ErrUpstream), ErrorClassUpstream},
		{"存储", fmt.Errorf("get site: %w", ErrStorage), ErrorClassStorage},
		{"未知", errors.New("boom"), ErrorClassUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ErrorClass(tc.err); got != tc.want {
				t.Errorf("ErrorClass(%v) = %q，期望 %q", tc.err, got, tc.want)
			}
		})
	}

	// 网络错误：连接被拒/无法解析主机等底层错误归为 network，不记录原文。
	dnsErr := &net.DNSError{Err: "no such host", Name: "upstream.invalid"}
	if got := ErrorClass(fmt.Errorf("访问上游: %w", dnsErr)); got != ErrorClassNetwork {
		t.Errorf("DNSError 分类 = %q，期望 %q", got, ErrorClassNetwork)
	}

	// 实现 Classified 的错误优先使用自带分类。
	if got := ErrorClass(classifiedErr{class: ErrorClassUpstream}); got != ErrorClassUpstream {
		t.Errorf("Classified 分类 = %q，期望 %q", got, ErrorClassUpstream)
	}
}

type classifiedErr struct{ class string }

func (e classifiedErr) Error() string      { return "classified" }
func (e classifiedErr) ErrorClass() string { return e.class }

func TestDurationMS(t *testing.T) {
	if got := DurationMS(0); got != 0 {
		t.Errorf("DurationMS(0) = %d", got)
	}
	if got := DurationMS(-1); got != 0 {
		t.Errorf("负耗时 = %d，期望 0", got)
	}
}
