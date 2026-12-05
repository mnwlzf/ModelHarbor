package diagnostics

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

// A key must appear once per line even when a logger and a record both set it;
// the record (innermost, resolved at request time) wins.
func TestDedupeHandlerKeepsInnermostValue(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewDedupeHandler(slog.NewJSONHandler(&buf, nil)))
	// Probe context: planned protocol pair, empty because it is a catalog read.
	logger = logger.With("token_id", 13, "model", "m", "client_protocol", "", "upstream_protocol", "chat")
	// Relay enrichment on the same context: the resolved pair.
	logger.Info("gateway.upstream_headers", "client_protocol", "chat", "upstream_protocol", "chat", "http_status", 200)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line), "raw=%s", buf.String())
	require.Equal(t, 1, countKey(t, buf.String(), "client_protocol"), "raw=%s", buf.String())
	require.Equal(t, 1, countKey(t, buf.String(), "upstream_protocol"), "raw=%s", buf.String())
	require.Equal(t, "chat", line["client_protocol"])
	require.EqualValues(t, 13, line["token_id"])
}

// An override added later through With must replace the earlier value instead
// of appending a second key.
func TestDedupeHandlerOverridesLoggerAttrs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewDedupeHandler(slog.NewJSONHandler(&buf, nil))).With("stage", "a").With("stage", "b")
	logger.Info("process.event")

	require.Equal(t, 1, countKey(t, buf.String(), "stage"), "raw=%s", buf.String())
	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line), "raw=%s", buf.String())
	require.Equal(t, "b", line["stage"])
}

// Attributes collected before WithGroup stay outside it, attributes added after
// it are nested, and neither is duplicated.
func TestDedupeHandlerKeepsGroupNesting(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewDedupeHandler(slog.NewJSONHandler(&buf, nil))).With("outer", 1)
	logger = logger.WithGroup("req").With("inner", 2)
	logger.Info("http.request_finished", "inner", 3, "status", 200)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line), "raw=%s", buf.String())
	require.EqualValues(t, 1, line["outer"], "raw=%s", buf.String())
	group, ok := line["req"].(map[string]any)
	require.True(t, ok, "group lost: %s", buf.String())
	require.Equal(t, 1, countKey(t, buf.String(), "inner"))
	require.EqualValues(t, 3, group["inner"])
	require.EqualValues(t, 200, group["status"])
}

// The wrapper must not swallow level filtering.
func TestDedupeHandlerHonoursLevel(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewDedupeHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	logger.Info("dropped")
	require.Empty(t, buf.String())
	logger.Warn("kept")
	require.Contains(t, buf.String(), "kept")
}

func countKey(t *testing.T, line, key string) int {
	t.Helper()
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(line), &raw), "raw=%s", line)
	// json.Unmarshal collapses duplicates, so count on the text itself.
	count := 0
	needle := `"` + key + `":`
	for i := 0; i+len(needle) <= len(line); i++ {
		if line[i:i+len(needle)] == needle {
			count++
		}
	}
	return count
}
