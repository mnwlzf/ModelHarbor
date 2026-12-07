package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/observability"
	protocolpkg "modelharbor/internal/protocol"
)

// captureSink 收集网关写出的观测事件。observability 是包级单例，所以每个用例
// 注册一次、结束时关闭；用例之间不并行。
type captureSink struct {
	mu     sync.Mutex
	events []observability.Event
}

func (s *captureSink) WriteBatch(_ context.Context, events []observability.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, events...)
	return nil
}

func (s *captureSink) byKind(kind string) []observability.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []observability.Event{}
	for _, e := range s.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// captureEvents 注册一个事件收集器，并把"事件真的写出来了"变成用例的一部分：
// 观测是这套机制的可审计性来源，不能只写日志。
func captureEvents(t *testing.T) *captureSink {
	t.Helper()
	sink := &captureSink{}
	observability.Register(sink)
	t.Cleanup(observability.Close)
	resetCapabilityBlocks()
	return sink
}

func drainEvents(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, observability.Flush(ctx))
}

// upstreamBodies 记录上游收到的请求体与所用的上游密钥，用来验证"同一渠道重试"
// 和"不剥离"这两条硬要求。
type upstreamBodies struct {
	mu      sync.Mutex
	bodies  []string
	secrets []string
}

func (u *upstreamBodies) add(r *http.Request) string {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.bodies = append(u.bodies, string(body))
	u.secrets = append(u.secrets, r.Header.Get("Authorization"))
	return string(body)
}

func (u *upstreamBodies) snapshot() ([]string, []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string{}, u.bodies...), append([]string{}, u.secrets...)
}

func rejectBody(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = io.WriteString(w, `{"error":{"message":"`+message+`"}}`)
}

const webSearchRequest = `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`
const toolsRequest = `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"clock","parameters":{"type":"object"}}}]}`

// A 表：web_search 被上游拒绝 → 剥离后同一渠道重试一次，成功返回并标注降级项。
func TestWebSearchRejectionDegradesOnSameChannel(t *testing.T) {
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "true")
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body := upstream.add(r)
		if strings.Contains(body, "web_search_options") {
			rejectBody(w, "web_search_options is not supported")
			return
		}
		success(w)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", webSearchRequest)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.EqualValues(t, "web_search_options", w.Header().Get("X-MH-Degraded-Params"), "降级项没有标注")
	bodies, secrets := upstream.snapshot()
	require.Len(t, bodies, 2, "降级重试必须恰好再来一次: %v", bodies)
	require.Contains(t, bodies[0], "web_search_options")
	require.NotContains(t, bodies[1], "web_search_options", "第二次请求仍然带着被拒的参数")
	require.Equal(t, secrets[0], secrets[1], "降级重试换了渠道: %v", secrets)

	drainEvents(t)
	retries := sink.byKind(observability.KindDegradeRetry)
	require.Len(t, retries, 1)
	require.EqualValues(t, "success", retries[0].Outcome)
	require.EqualValues(t, "upstream_request_rejected", retries[0].Reason)
	require.EqualValues(t, []string{"web_search_options"}, retries[0].Fields["dropped"])
	require.EqualValues(t, capabilityWebSearch, retries[0].Fields["capability"])

	detail := lastDetail(t, e)
	require.EqualValues(t, 2, detail.Request.AttemptCount)
	require.EqualValues(t, "succeeded", detail.Request.Status)
}

// B 表：tools 被拒绝不能剥离（剥离等于答非所问），必须换渠道。
func TestToolsRejectionFailsOverWithoutStripping(t *testing.T) {
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body := upstream.add(r)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" && strings.Contains(body, "tools") {
			rejectBody(w, "tools are not supported")
			return
		}
		success(w)
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", toolsRequest)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Empty(t, w.Header().Get("X-MH-Degraded-Params"), "不可降级的语义被标注成了降级")
	bodies, secrets := upstream.snapshot()
	require.Len(t, bodies, 2, "没有换渠道: %v", bodies)
	require.NotEqual(t, secrets[0], secrets[1], "tools 被拒后仍在同一个渠道重试")
	require.Contains(t, bodies[1], `"tools"`, "换渠道时把用户要的工具剥离了: %s", bodies[1])

	drainEvents(t)
	require.Empty(t, sink.byKind(observability.KindDegradeRetry), "不可降级的能力不该产生降级重试")
	// 一次归因还不够格宣布软熔断：共享链路的其它租户不能被一个请求体连坐。
	require.Empty(t, sink.byKind(observability.KindCapabilityBlock), "单次拒绝就宣布了熔断")
}

// 全部渠道都不支持：明确 400 + 稳定错误码，而不是 503/上游原文。
func TestCapabilityUnsupportedWhenNoChannelAcceptsTools(t *testing.T) {
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		upstream.add(r)
		rejectBody(w, "tools are not supported")
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", toolsRequest)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "capability_unsupported", "错误码不稳定: %s", w.Body.String())
	require.Contains(t, w.Body.String(), "没有支持工具调用", "缺少可操作的中文说明: %s", w.Body.String())
	require.Empty(t, w.Header().Get("X-MH-Degraded-Params"))
	bodies, _ := upstream.snapshot()
	require.Len(t, bodies, 1, "同一个渠道被重复打了一次: %v", bodies)
	detail := lastDetail(t, e)
	require.EqualValues(t, "capability_unsupported", detail.Request.ErrorCode)
	require.EqualValues(t, http.StatusBadRequest, detail.Request.HTTPStatus)
	drainEvents(t)
	require.Empty(t, sink.byKind(observability.KindDegradeRetry))
}

// stream 被拒 → 非流式重试 → 本地重新包装成 SSE，客户端读到合法帧。
func TestStreamRejectionIsRewrappedAsSSE(t *testing.T) {
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body := upstream.add(r)
		var decoded map[string]any
		_ = json.Unmarshal([]byte(body), &decoded)
		if decoded["stream"] == true {
			rejectBody(w, "stream is not supported for this model")
			return
		}
		success(w)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Contains(t, w.Header().Get("Content-Type"), "text/event-stream")
	require.Contains(t, w.Header().Get("X-MH-Degraded-Params"), "stream")

	bodies, secrets := upstream.snapshot()
	require.Len(t, bodies, 2)
	require.Equal(t, secrets[0], secrets[1], "stream 降级也应留在同一渠道")
	require.Contains(t, bodies[1], `"stream":false`, "重试仍然是流式请求: %s", bodies[1])

	stream := w.Body.String()
	require.Contains(t, stream, "data: [DONE]", "SSE 缺少终止帧: %s", stream)
	require.Equal(t, 1, strings.Count(stream, "data: [DONE]"), "响应被写了多次: %s", stream)
	chunks := 0
	for _, line := range strings.Split(stream, "\n") {
		if !strings.HasPrefix(line, "data: ") || strings.TrimSpace(line) == "data: [DONE]" {
			continue
		}
		var frame map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data: "))), &frame), "非法帧: %s", line)
		require.EqualValues(t, "chat.completion.chunk", frame["object"])
		chunks++
	}
	require.GreaterOrEqual(t, chunks, 2, "SSE 只有终止帧: %s", stream)
	require.Contains(t, stream, "hello", "答案正文丢了: %s", stream)

	drainEvents(t)
	retries := sink.byKind(observability.KindDegradeRetry)
	require.Len(t, retries, 1)
	require.EqualValues(t, "success", retries[0].Outcome)
	require.EqualValues(t, []string{"stream"}, retries[0].Fields["dropped"])
}

// A 表：输出上限超过上游限制时，按上游点名的原因剥离后重试一次。
func TestOutputLimitRejectionDropsLimit(t *testing.T) {
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body := upstream.add(r)
		var decoded map[string]any
		_ = json.Unmarshal([]byte(body), &decoded)
		if decoded["max_tokens"] != nil {
			rejectBody(w, "max_tokens 200000 is greater than the maximum allowed 8192")
			return
		}
		success(w)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":200000,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.EqualValues(t, "max_tokens", w.Header().Get("X-MH-Degraded-Params"))
	bodies, _ := upstream.snapshot()
	require.Len(t, bodies, 2)
	require.NotContains(t, bodies[1], "max_tokens", "重试仍然带着超限的上限: %s", bodies[1])
	drainEvents(t)
	retries := sink.byKind(observability.KindDegradeRetry)
	require.Len(t, retries, 1)
	require.EqualValues(t, []string{"max_tokens"}, retries[0].Fields["dropped"])
	require.EqualValues(t, "success", retries[0].Outcome)
}

// 降级重试也失败时换下一个渠道（docs/probe-redesign.md §3.6 的流程），并且沿用
// 已经降级的请求——恢复被剥离的参数只会再撞一次同样的墙。
func TestFailedDegradeRetryFailsOver(t *testing.T) {
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "true")
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		upstream.add(r)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			rejectBody(w, "invalid request")
			return
		}
		success(w)
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", webSearchRequest)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	// 第一次用原请求撞上渠道 1；上游没点名，但请求只要了 web_search，照样可归因。
	// 渠道 1 的降级重试被拒后换到渠道 2。
	bodies, secrets := upstream.snapshot()
	require.Len(t, bodies, 3, "%v", bodies)
	require.Equal(t, []string{"Bearer upstream-secret-1", "Bearer upstream-secret-1", "Bearer upstream-secret-2"}, secrets)
	require.Contains(t, bodies[0], "web_search_options")
	require.NotContains(t, bodies[1], "web_search_options")
	require.NotContains(t, bodies[2], "web_search_options", "失败后换渠道时又恢复了被剥离的参数: %s", bodies[2])
	require.Contains(t, w.Header().Get("X-MH-Degraded-Params"), "web_search")
	drainEvents(t)
	retries := sink.byKind(observability.KindDegradeRetry)
	require.Len(t, retries, 1)
	require.EqualValues(t, "failed", retries[0].Outcome)
}

// 降级只发生一次：降级重试再被拒也不会再剥离、再重试。
func TestDegradeHappensOnlyOnce(t *testing.T) {
	sink := captureEvents(t)
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "true")
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body := upstream.add(r)
		if strings.Contains(body, "web_search_options") {
			rejectBody(w, "web_search_options is not supported")
			return
		}
		rejectBody(w, "invalid request")
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", webSearchRequest)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Empty(t, w.Header().Get("X-MH-Degraded-Params"), "失败响应上挂着降级标记: %v", w.Header())
	bodies, _ := upstream.snapshot()
	require.Len(t, bodies, 2, "降级被递归了: %v", bodies)

	drainEvents(t)
	retries := sink.byKind(observability.KindDegradeRetry)
	require.Len(t, retries, 1, "降级重试被记了多次: %+v", retries)
	require.EqualValues(t, "failed", retries[0].Outcome)
}

// 归因不成立时保持原有语义：没有要求任何能力的一次 400 不该被网关"折腾"。
func TestUnattributableBodyRejectionKeepsOriginalBehaviour(t *testing.T) {
	sink := captureEvents(t)
	upstream := &upstreamBodies{}
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		upstream.add(r)
		rejectBody(w, "invalid request")
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	bodies, _ := upstream.snapshot()
	require.Len(t, bodies, 1, "无关的 400 触发了换渠道: %v", bodies)
	drainEvents(t)
	require.Empty(t, sink.byKind(observability.KindDegradeRetry))
}

// 两次佐证的 400 才把能力记成"软熔断 1 小时"，415 指名了请求的表示，立刻算数。
func TestCapabilityBlockNeedsCorroboration(t *testing.T) {
	resetCapabilityBlocks()
	t.Cleanup(resetCapabilityBlocks)
	now := time.Now()
	key := capabilityBlockKey{TokenID: 7, Model: "actual", Client: "chat", Upstream: "chat", Capability: capabilityWebSearch}
	blocked, until := corroborateCapabilityBlock(key, false, now)
	require.False(t, blocked, "单次 400 就宣布了熔断")
	require.WithinDuration(t, now.Add(capabilityBlockWindow), until, time.Second)
	blocked, _ = corroborateCapabilityBlock(key, false, now.Add(time.Second))
	require.True(t, blocked, "第二次归因没有完成佐证")

	// 415 不需要佐证。
	media := capabilityBlockKey{TokenID: 8, Model: "actual", Client: "chat", Upstream: "chat", Capability: capabilityImage}
	blocked, until = corroborateCapabilityBlock(media, true, now)
	require.True(t, blocked, "415 指名了请求的表示，应立刻熔断")
	require.WithinDuration(t, now.Add(capabilityBlockWindow), until, time.Second)

	// 窗口过期后重新计数。
	expired := capabilityBlockKey{TokenID: 9, Model: "actual", Client: "chat", Upstream: "chat", Capability: capabilityTools}
	_, _ = corroborateCapabilityBlock(expired, false, now)
	blocked, _ = corroborateCapabilityBlock(expired, false, now.Add(capabilityBlockWindow+time.Minute))
	require.False(t, blocked, "熔断窗口过期后仍在计数")
}

// 归因结果是能力软熔断，不是渠道故障：渠道不冷却，事件带 capability/until。
func TestCapabilityBlockEventDoesNotCoolChannel(t *testing.T) {
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "true")
	sink := captureEvents(t)
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "web_search_options") {
			rejectBody(w, "web_search_options is not supported")
			return
		}
		success(w)
	}, 1)
	for i := 0; i < 2; i++ {
		w := invoke(e, key, "/v1/chat/completions", webSearchRequest)
		require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	}
	drainEvents(t)
	blocks := sink.byKind(observability.KindCapabilityBlock)
	require.Len(t, blocks, 1, "佐证之后没有写 capability.block: %+v", blocks)
	require.EqualValues(t, "blocked", blocks[0].Outcome)
	require.EqualValues(t, capabilityWebSearch, blocks[0].Fields["capability"])
	require.EqualValues(t, "upstream_request_rejected", blocks[0].Reason)
	require.NotEmpty(t, blocks[0].Fields["until"])
	until, err := time.Parse(time.RFC3339, blocks[0].Fields["until"].(string))
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(capabilityBlockWindow), until, time.Minute)

	// 渠道本身没有被冷却：能力失败不是渠道故障。
	ctx := context.Background()
	untilValue, _, err := e.Store.Cooldown(ctx, "channel:"+strconv.FormatInt(route.Channels[0].ID, 10))
	require.NoError(t, err)
	require.Empty(t, untilValue, "能力归因冷却了渠道")
	// 而且下一次请求仍然能选中它（软熔断只影响该能力维度）。
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
}

// 剥离逻辑只碰协议自有字段：用户自己的 function 工具必须留下。
func TestDropWebSearchKeepsFunctionTools(t *testing.T) {
	payload := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(`{"model":"public","web_search_options":{},"tools":[{"type":"function","function":{"name":"clock"}},{"type":"web_search"}]}`), &payload))
	dropped := dropWebSearchParams(payload)
	require.Equal(t, []string{"web_search_options", "tools.web_search"}, dropped)
	require.NotContains(t, string(payload["tools"]), "web_search")
	require.Contains(t, string(payload["tools"]), "clock")

	// 只剩 hosted tool 时必须整条删掉，而不是留一个空数组。
	payload = map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(`{"tools":[{"type":"web_search"}]}`), &payload))
	require.Equal(t, []string{"tools.web_search"}, dropWebSearchParams(payload))
	_, exists := payload["tools"]
	require.False(t, exists, "空 tools 数组会被上游当成「声明了工具」: %s", payload["tools"])
}

// 超限的输出上限只有在错误体明确指向它时才剥离：静默截断比失败更糟。
func TestDropOutputLimitParams(t *testing.T) {
	payload := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(`{"max_tokens":200000,"messages":[]}`), &payload))
	require.Equal(t, []string{"max_tokens"}, dropOutputLimitParams(payload))
	_, exists := payload["max_tokens"]
	require.False(t, exists)

	payload = map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(`{"generationConfig":{"maxOutputTokens":200000,"temperature":0.2}}`), &payload))
	require.Equal(t, []string{"generationConfig.maxOutputTokens"}, dropOutputLimitParams(payload))
	require.NotContains(t, string(payload["generationConfig"]), "maxOutputTokens")
	require.Contains(t, string(payload["generationConfig"]), "temperature")
}

func TestDropReasoningAndStreamParams(t *testing.T) {
	payload := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(`{"reasoning_effort":"high","stream":true,"stream_options":{"include_usage":true},"max_tokens":10}`), &payload))
	require.Equal(t, []string{"reasoning_effort"}, dropReasoningParams(payload))
	// stream 只有在真的要求了流式时才可降级。
	require.Equal(t, []string{"stream", "stream_options"}, dropStreamParams(payload))
	require.EqualValues(t, "false", string(payload["stream"]))
	_, hasOptions := payload["stream_options"]
	require.False(t, hasOptions)

	// Gemini 把思考开关放进 generationConfig，两种拼写都要处理。
	payload = map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal([]byte(`{"generation_config":{"thinking_config":{"thinking_budget":8},"max_output_tokens":16}}`), &payload))
	require.Equal(t, []string{"generation_config.thinking_config"}, dropReasoningParams(payload))
	require.NotContains(t, string(payload["generation_config"]), "thinking")
	require.Contains(t, string(payload["generation_config"]), "max_output_tokens")
}

func TestAttributeBodyRejection(t *testing.T) {
	request := func(features string) requestedCaps {
		payload := map[string]json.RawMessage{}
		require.NoError(t, json.Unmarshal([]byte(`{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]`+features+`}`), &payload))
		prepared, err := protocolpkg.PrepareRequest("chat", payload)
		require.NoError(t, err)
		return capsOfRequest(prepared.Requirements, true)
	}
	reject := func(code string, status int, hint string) RelayResult {
		return RelayResult{Status: "upstream_error", Code: code, HTTPStatus: status, Rejection: hint}
	}
	require.EqualValues(t, capabilityWebSearch, attributeBodyRejection(request(`,"web_search_options":{}`), reject("upstream_request_rejected", 400, "")))
	require.EqualValues(t, capabilityTools, attributeBodyRejection(request(`,"tools":[{"type":"function","function":{"name":"clock"}}]`), reject("upstream_request_rejected", 400, "")))
	// 多个能力同时存在且上游没点名：不归因，保留上游原样 4xx。
	require.Empty(t, attributeBodyRejection(request(`,"tools":[{"type":"function","function":{"name":"clock"}}],"web_search_options":{}`), reject("upstream_request_rejected", 400, "")))
	// 上游点名的能力确实被要求了才算数。
	require.EqualValues(t, capabilityTools, attributeBodyRejection(request(`,"tools":[{"type":"function","function":{"name":"clock"}}],"web_search_options":{}`), reject("upstream_request_rejected", 400, capabilityTools)))
	require.Empty(t, attributeBodyRejection(request(`,"web_search_options":{}`), reject("upstream_request_rejected", 400, capabilityImage)), "上游点名的能力请求里没有")
	// 415 是"表示"被拒，但仍然只在能唯一归因时动作。
	require.EqualValues(t, capabilityWebSearch, attributeBodyRejection(request(`,"web_search_options":{}`), reject("upstream_http_error", 415, "")))
	// 不是请求体拒绝就不归因。
	require.Empty(t, attributeBodyRejection(request(`,"web_search_options":{}`), reject("upstream_auth_rejected", 401, capabilityWebSearch)))
	require.Empty(t, attributeBodyRejection(request(`,"web_search_options":{}`), reject("upstream_http_error", 500, capabilityWebSearch)))
}

// 特征名 ↔ 能力 的映射是观测侧的唯一入口：Requested 就是 requestFeatures 的输出，
// 归因判据必须能从它复原，否则"只拿到特征名的调用方"永远看不出该剥离什么。
func TestCapsOfFeaturesMatchesRequestFeatures(t *testing.T) {
	features := []string{"basic", "streaming", "tools", "tool_roundtrip", "reasoning", "multimodal", "web_search", "continuation"}
	require.Equal(t, requestedCaps{tools: true, webSearch: true, reasoning: true, image: true, stream: true}, capsOfFeatures(features))
	require.Equal(t, requestedCaps{}, capsOfFeatures([]string{"basic", "continuation"}))
}

func TestClassifyRejection(t *testing.T) {
	cases := []struct{ body, want string }{
		{`{"error":{"message":"web_search_options is not supported"}}`, capabilityWebSearch},
		{`{"error":{"message":"tools are not supported for this model"}}`, capabilityTools},
		{`{"error":{"message":"max_tokens 8192 is greater than the maximum 4096"}}`, capabilityOutput},
		{`{"error":{"message":"streaming is not supported"}}`, capabilityStream},
		{`{"error":{"message":"thinking is not supported"}}`, capabilityReasoning},
		{`{"error":{"message":"image input is not supported"}}`, capabilityImage},
		{`{"error":{"message":"invalid request"}}`, ""},
	}
	for _, tc := range cases {
		require.EqualValues(t, tc.want, classifyRejection([]byte(tc.body), http.StatusBadRequest), "%s", tc.body)
	}
	require.Empty(t, classifyRejection([]byte(`{"error":{"message":"tools"}}`), http.StatusNotFound), "404 不是请求体拒绝")
}

// sseFrameFor 取出指定事件名对应的第一条 data 载荷，用来检查帧内容而不只是事件名。
func sseFrameFor(t *testing.T, stream, event string) map[string]any {
	t.Helper()
	lines := strings.Split(stream, "\n")
	for i, line := range lines {
		if line != "event: "+event {
			continue
		}
		for _, next := range lines[i+1:] {
			if !strings.HasPrefix(next, "data: ") {
				continue
			}
			var frame map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(next, "data: ")), &frame), "非法帧: %s", next)
			return frame
		}
	}
	require.FailNowf(t, "", "事件 %s 不在流里: %s", event, stream)
	return nil
}

// 本地重包装的 SSE 必须是每种协议自己的帧，而不是随便的 JSON 行。
func TestSSEFramesPerProtocol(t *testing.T) {
	chat := []byte(`{"id":"c1","object":"chat.completion","created":1700000000,"model":"public","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	frames, err := sseFromResponse("chat", "public", chat)
	require.NoError(t, err)
	require.Contains(t, string(frames), "chat.completion.chunk")
	require.Contains(t, string(frames), `"finish_reason":"stop"`)
	require.Contains(t, string(frames), "data: [DONE]")

	messages := []byte(`{"id":"m1","type":"message","role":"assistant","model":"public","content":[{"type":"text","text":"hello"},{"type":"tool_use","id":"t1","name":"clock","input":{"a":1}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":2}}`)
	frames, err = sseFromResponse("messages", "public", messages)
	require.NoError(t, err)
	for _, event := range []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"} {
		require.Contains(t, string(frames), "event: "+event)
	}
	require.Contains(t, string(frames), "input_json_delta")
	// message_delta 的 usage 必须是上游报的 output_tokens，而不是 message_start 的 0。
	frame := sseFrameFor(t, string(frames), "message_delta")
	require.EqualValues(t, float64(2), frame["usage"].(map[string]any)["output_tokens"])
	start := sseFrameFor(t, string(frames), "message_start")
	require.EqualValues(t, float64(0), start["message"].(map[string]any)["usage"].(map[string]any)["output_tokens"])

	responses := []byte(`{"id":"r1","object":"response","model":"public","status":"completed","output":[{"type":"message","id":"msg1","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}`)
	frames, err = sseFromResponse("responses", "public", responses)
	require.NoError(t, err)
	require.Contains(t, string(frames), "event: response.created")
	require.Contains(t, string(frames), "event: response.output_text.delta")
	require.Contains(t, string(frames), "event: response.completed")

	gemini := []byte(`{"candidates":[{"content":{"parts":[{"text":"hello"}],"role":"model"},"finishReason":"STOP"}],"modelVersion":"public"}`)
	frames, err = sseFromResponse("gemini", "public", gemini)
	require.NoError(t, err)
	require.Contains(t, string(frames), `"finishReason":"STOP"`)
	for _, line := range strings.Split(strings.TrimSpace(string(frames)), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var frame map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame), "非法帧: %s", line)
	}
}
