package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"modelharbor/internal/diagnostics"
	protocolpkg "modelharbor/internal/protocol"
	"net/http"
	"strings"
	"time"
)

// convertedStreamByteBudget mirrors streamByteBudget for the converted path. It
// stays a variable so the truncation path can be exercised without a 512 MiB
// payload; production uses the same framing ceiling.
var convertedStreamByteBudget = int64(streamMaxBytes)

func relayConvertedStream(ctx context.Context, w http.ResponseWriter, response *http.Response, result RelayResult, from, to, model string, start time.Time) RelayResult {
	result.Status = "stream_interrupted"
	result.Code = "upstream_stream_conversion_failed"
	result.TTFTMs = nil
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		result.Code = "upstream_not_sse"
		return result
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(response.StatusCode)
	result.Committed = true
	controller := http.NewResponseController(w)
	translator := protocolpkg.NewStream(from, to, model)
	// One extra byte is what makes "budget exhausted" distinguishable from "the
	// stream ended exactly at the budget": N only reaches 0 when the upstream tried
	// to send more than allowed.
	limitedReader := &io.LimitedReader{R: response.Body, N: convertedStreamByteBudget + 1}
	scanner := newSSEScanner(limitedReader)
	eventType := ""
	data := []string{}
	received := int64(0)
	frames, stage := 0, "read"
	defer func() {
		level := slog.LevelDebug
		if result.Status != "succeeded" {
			level = slog.LevelWarn
		}
		diagnostics.Log(ctx, level, "gateway.stream_finished", "converted", true, "frames", frames, "received_bytes", received, "terminal", translator.Terminal, "read_error", diagnostics.ErrorClass(scanner.Err()), "stage", stage, "diagnostic_code", result.DiagnosticCode, "response_bytes", result.Bytes)
	}()
	sequence := 0
	write := func(lines []string) error {
		if to == "responses" {
			lines = addResponsesSequenceNumbers(lines, &sequence)
		}
		for _, line := range lines {
			if result.TTFTMs == nil {
				v := time.Since(start).Milliseconds()
				result.TTFTMs = &v
				diagnostics.Log(ctx, slog.LevelInfo, "gateway.stream_first_event", "ttft_ms", v)
			}
			_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
			n, err := io.WriteString(w, line)
			result.Bytes += int64(n)
			if err != nil {
				return err
			}
			if err = controller.Flush(); err != nil {
				return err
			}
		}
		return nil
	}
	flush := func() error {
		if len(data) == 0 {
			// A frame that ended without a data line must not leak its event name
			// into the next frame.
			eventType = ""
			return nil
		}
		body := strings.Join(data, "\n")
		frames++
		stage = "parse_event"
		if raw := []byte(body); bytes.Contains(raw, sseUsageKey) || bytes.Contains(raw, sseGeminiUsageKey) {
			result.Usage = ParseUsage(raw, from, result.Usage)
		}
		lines, err := translator.Push(body, eventType)
		data = nil
		eventType = ""
		if err != nil {
			return fmt.Errorf("conversion: %w", err)
		}
		stage = "write_event"
		err = write(lines)
		if err != nil {
			diagnostics.Log(ctx, slog.LevelWarn, "gateway.stream_write_failed", "error_class", diagnostics.ErrorClass(err))
		} else {
			stage = "read"
		}
		return err
	}
	var streamErr error
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if streamErr = flush(); streamErr != nil {
				break
			}
			if translator.Terminal && from != "gemini" {
				break
			}
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		} else if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		}
		if ctx.Err() != nil {
			break
		}
	}
	// Check the read error before flushing a trailing partial event.
	if streamErr == nil {
		streamErr = scanner.Err()
		if streamErr != nil {
			result.Code = streamFailureCode(streamErr, result.Code)
		}
	}
	received = convertedStreamByteBudget + 1 - limitedReader.N
	if streamErr == nil && limitedReader.N == 0 {
		// The reader consumed the whole budget without proving the upstream
		// ended. CRLF lines used to undercount here, so a truncated stream was
		// reported as succeeded.
		streamErr = fmt.Errorf("stream too large")
	}
	if streamErr == nil && len(data) > 0 && ctx.Err() == nil {
		streamErr = flush()
	}
	if streamErr == nil && ctx.Err() == nil {
		lines, err := translator.End()
		if err != nil {
			err = fmt.Errorf("conversion: %w", err)
		}
		if err == nil {
			err = write(lines)
		}
		streamErr = err
	}
	if streamErr == nil && ctx.Err() == nil {
		result.Status = "succeeded"
		result.Code = ""
		result.Observed = replyEvidence(translator.Response, true)
		return result
	}
	if ctx.Err() == context.Canceled {
		result.Status = "cancelled"
		result.Code = "request_cancelled"
		return result
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(streamErr, context.DeadlineExceeded) {
		result.Code = "request_deadline_exceeded"
	} else if streamErr != nil && strings.HasPrefix(streamErr.Error(), "conversion:") {
		result.DiagnosticCode = strings.Replace(conversionErrorCode(streamErr), "upstream_response_conversion_", "upstream_stream_conversion_", 1)
	}
	errBody := map[string]any{"error": map[string]any{"code": result.Code, "message": "Upstream stream could not be completed"}}
	event := ""
	if to == "messages" {
		event = "error"
		errBody = map[string]any{"type": "error", "error": map[string]string{"type": "api_error", "message": result.Code}}
	}
	if to == "responses" {
		event = "error"
		errBody = map[string]any{"type": "error", "code": result.Code, "message": "Upstream stream could not be completed"}
	}
	raw, _ := json.Marshal(errBody)
	wire := "data: " + string(raw) + "\n\n"
	if event != "" {
		wire = "event: " + event + "\n" + wire
	}
	_ = write([]string{wire})
	return result
}

// addResponsesSequenceNumbers stamps every Responses event with the
// monotonically increasing sequence_number required by the Responses streaming
// contract. The conversion layer builds semantic events but does not own the
// wire framing, so the counter lives at the writer.
func addResponsesSequenceNumbers(lines []string, seq *int) []string {
	out := make([]string, 0, len(lines))
	stamp := func(payload string) (string, bool) {
		payload = strings.TrimSpace(payload)
		if payload == "" || payload == "[DONE]" {
			return payload, false
		}
		var event map[string]any
		if json.Unmarshal([]byte(payload), &event) != nil {
			return payload, false
		}
		if existing, ok := event["sequence_number"]; ok {
			// A converter that already stamped an event owns its own numbering;
			// keep the counter ahead of it.
			if n, ok := existing.(float64); ok && int(n) >= *seq {
				*seq = int(n) + 1
			}
			return payload, false
		}
		event["sequence_number"] = *seq
		*seq++
		encoded, err := json.Marshal(event)
		if err != nil {
			return payload, false
		}
		return string(encoded), true
	}
	for _, frame := range lines {
		// The converter emits one string per SSE frame ("event: ...\ndata: ..."),
		// not one string per physical line; walk its embedded data line.
		if !strings.Contains(frame, "data:") {
			out = append(out, frame)
			continue
		}
		parts := strings.Split(frame, "\n")
		for i, line := range parts {
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			if stamped, changed := stamp(strings.TrimPrefix(line, "data:")); changed {
				parts[i] = "data: " + stamped
			}
		}
		out = append(out, strings.Join(parts, "\n"))
	}
	return out
}
