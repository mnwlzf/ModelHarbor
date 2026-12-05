package gateway

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

// SSE framing limits. Agent-era responses legitimately carry very large single
// events (whole tool-argument blocks, inline base64 media), so the per-line cap
// matches the reference implementation's order of magnitude while staying one
// step below it. Buffers grow lazily: the cap is a ceiling, not a reservation.
const (
	defaultSSEMaxLineBytes  = 256 << 20
	minSSEMaxLineBytes      = 1 << 20
	maxSSEMaxLineBytes      = 1 << 30
	defaultSSEEventMaxLines = 4096
	streamMaxBytes          = 512 << 20
	// Non-streaming replies may inline large JSON payloads (image/tool output).
	nonStreamBodyMaxBytes = 64 << 20
)

// ErrSSETransportLimit marks framing limits, distinct from upstream failures.
var ErrSSETransportLimit = errors.New("upstream SSE transport limit exceeded")

// Cheap byte pre-filters: usage appears in only a few events of a stream.
var (
	sseUsageKey       = []byte(`"usage"`)
	sseGeminiUsageKey = []byte(`"usageMetadata"`)
)

// Overridable in tests.
var (
	sseMaxLineBytes  = envLimit("MODELHARBOR_SSE_MAX_LINE_BYTES", defaultSSEMaxLineBytes, minSSEMaxLineBytes, maxSSEMaxLineBytes)
	sseEventMaxBytes = envLimit("MODELHARBOR_SSE_EVENT_MAX_BYTES", 0, minSSEMaxLineBytes, maxSSEMaxLineBytes)
	sseEventMaxLines = int(envLimit("MODELHARBOR_SSE_EVENT_MAX_LINES", defaultSSEEventMaxLines, 1, 1<<20))
)

// sseEventByteLimit is read per event so a configuration change applies to
// streams already in flight.
func sseEventByteLimit() int64 {
	if sseEventMaxBytes > 0 {
		return sseEventMaxBytes
	}
	return sseMaxLineBytes
}

func envLimit(key string, fallback, low, high int64) int64 {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < low || value > high {
		return fallback
	}
	return value
}

// newSSEScanner bounds both a single line and a whole event. Plain ScanLines
// only caps the line, so an upstream could bypass it with many small lines.
func newSSEScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), int(sseMaxLineBytes))
	scanner.Split(boundedSSESplit(bufio.ScanLines))
	return scanner
}

func boundedSSESplit(next bufio.SplitFunc) bufio.SplitFunc {
	var used int64
	var lines int
	return func(data []byte, atEOF bool) (int, []byte, error) {
		limit := sseEventByteLimit()
		advance, token, err := next(data, atEOF)
		if err != nil {
			return advance, token, err
		}
		if token == nil {
			// A partial line already larger than the remaining event budget can
			// never be forwarded, so fail before growing the buffer further.
			if int64(len(data)) > limit-used {
				return 0, nil, transportLimit()
			}
			return advance, token, nil
		}
		if len(trailingNewline(token)) == 0 {
			used, lines = 0, 0
			return advance, token, nil
		}
		if int64(advance) > limit-used || lines >= sseEventMaxLines {
			return 0, nil, transportLimit()
		}
		used += int64(advance)
		lines++
		return advance, token, nil
	}
}

func transportLimit() error {
	return fmt.Errorf("%w: %w", ErrSSETransportLimit, bufio.ErrTooLong)
}

// trailingNewline strips exactly one line terminator. Trimming every trailing
// CR/LF treated a blank line written as "\r\r\n" as an empty line and reset the
// per-event counters in the middle of an event.
func trailingNewline(line []byte) []byte {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line
}

// streamFailureCode maps a scanner error to the client-visible code.
func streamFailureCode(err error, fallback string) string {
	if isTransportLimit(err) {
		return "upstream_stream_line_too_large"
	}
	return fallback
}

// isTransportLimit covers both our wrapped limit error and bufio's own
// line-limit error, which the scanner raises without our wrapper.
func isTransportLimit(err error) bool {
	return errors.Is(err, ErrSSETransportLimit) || errors.Is(err, bufio.ErrTooLong)
}
