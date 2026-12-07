package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

// 能力名：归因、降级和观测事件共用的稳定枚举。见 docs/probe-redesign.md §3.6。
const (
	capabilityTools     = "tools"
	capabilityWebSearch = "web_search"
	capabilityReasoning = "reasoning"
	capabilityImage     = "image"
	capabilityStream    = "stream"
	capabilityOutput    = "max_tokens"
)

const (
	// capabilityBlockWindow 是能力软熔断的窗口。上游拒绝的是"这个请求参数/能力"，
	// 渠道本身仍然是好的，所以只把"这条链路 + 这个能力"踢出 1 小时，绝不冷却渠道。
	// 窗口本身由既有软能力证据实现（persistence.SoftCapabilityWindow）；这里给出
	// 的是观测事件里向页面承诺的 until。
	capabilityBlockWindow = time.Hour
	// capabilityBlockCorroboration 是宣布"能力被熔断"所需的佐证次数。一次 400 只
	// 说明"这个请求体被拒了"，同一条链路是多个租户共享的，一个畸形请求体不该让
	// 所有人看到"能力已熔断"。415 指名了请求的表示本身，不需要佐证。
	capabilityBlockCorroboration = 2
)

var errNoDegradation = errors.New("request has no degradable parameter")

// requestedCaps 是本请求"要求了哪些能力"的投影。它只由协议自有字段推导
// （protocolpkg.Requirements + 是否显式给了输出上限），从不扫描用户数据。
type requestedCaps struct {
	tools     bool
	webSearch bool
	reasoning bool
	image     bool
	stream    bool
	output    bool
}

// capsOfRequest 从已解析的请求投影构造能力集合。
func capsOfRequest(r protocolpkg.Requirements, outputLimit bool) requestedCaps {
	return requestedCaps{
		tools:     r.Tools,
		webSearch: r.WebSearch,
		reasoning: r.Reasoning,
		image:     r.Multimodal,
		stream:    r.Streaming,
		output:    outputLimit,
	}
}

// capsOfFeatures 是同一投影的特征名视图：只拿到 requestFeatures 结果的一方
// （例如持久化的 BusinessObservation.Requested）也能复用同一套归因判据。输出上限
// 不在特征名里，所以它永远不参与推断。
func capsOfFeatures(features []string) requestedCaps {
	c := requestedCaps{}
	for _, feature := range features {
		switch feature {
		case "tools", "tool_roundtrip":
			c.tools = true
		case "web_search":
			c.webSearch = true
		case "reasoning":
			c.reasoning = true
		case "multimodal":
			c.image = true
		case "streaming":
			c.stream = true
		}
	}
	return c
}

func (c requestedCaps) has(capability string) bool {
	switch capability {
	case capabilityTools:
		return c.tools
	case capabilityWebSearch:
		return c.webSearch
	case capabilityReasoning:
		return c.reasoning
	case capabilityImage:
		return c.image
	case capabilityStream:
		return c.stream
	case capabilityOutput:
		return c.output
	}
	return false
}

// represented lists the request-shaped capabilities in the order they are tried.
// stream and max_tokens are deliberately absent: they describe the transport or
// the size of the answer, so a generic 400 must never be blamed on them (that
// would turn "bad message role" into a second upstream call).
func (c requestedCaps) represented() []string {
	out := []string{}
	if c.webSearch {
		out = append(out, capabilityWebSearch)
	}
	if c.reasoning {
		out = append(out, capabilityReasoning)
	}
	if c.tools {
		out = append(out, capabilityTools)
	}
	if c.image {
		out = append(out, capabilityImage)
	}
	return out
}

// attributeBodyRejection 判断一次请求体拒绝能否归因到某个能力。
//
// 上游 400/415/422 只说"这个请求体我不接受"，并不说哪个字段有问题，所以归因
// 必须证明两件事：这次拒绝确实是因为请求体（isBodyRejection），以及请求确实
// 要求了那个能力。归因顺序：
//  1. 上游错误体里点名的能力（RelayResult.Rejection），且请求真的要了它；
//  2. 请求只要求了唯一一个"表示类"能力（web_search / reasoning / tools / image）：
//     此时没有别的候选原因可达因，剥离它就是安全的。
//
// 多个能力同时请求且上游没有点名时不做归因：宁可把上游的原样 4xx 还给客户端，
// 也不能靠猜测剥离一个用户真正需要的能力。
func attributeBodyRejection(caps requestedCaps, result RelayResult) string {
	if !isBodyRejection(result) {
		return ""
	}
	if hint := result.Rejection; hint != "" {
		// 上游点名的能力才是最强的证据。它点名的要是这个请求根本没要的东西，
		// 说明这条证据解释不了当前请求（例如代理层自带的提示语），此时不归因，
		// 而不是退回去猜一个"唯一候选能力"。
		if caps.has(hint) {
			return hint
		}
		return ""
	}
	if represented := caps.represented(); len(represented) == 1 {
		return represented[0]
	}
	return ""
}

// rejectionHints maps the way upstreams describe a refused parameter onto the
// capability the request asked for. It only runs on 400/415/422 — the three
// statuses that name the request body — and it only ever produces a *hint*:
// attributeBodyRejection must still match it against what the request asked for,
// so a body that merely mentions "tool" in an unrelated message cannot make the
// gateway strip a user's tools.
var rejectionHints = []struct {
	capability string
	words      []string
}{
	{capabilityWebSearch, []string{"web_search", "web search", "websearch", "google_search"}},
	{capabilityOutput, []string{"max_tokens", "max_output_tokens", "maxoutputtokens", "max tokens", "output limit", "output_limit"}},
	{capabilityTools, []string{"tool", "function calling", "function_call", "functiondeclaration"}},
	{capabilityReasoning, []string{"thinking", "reasoning_effort", "reasoning effort", "thought"}},
	{capabilityImage, []string{"image", "vision", "multimodal", "inline_data", "inlinedata"}},
	{capabilityStream, []string{"stream"}},
}

// classifyRejection reads the upstream's own wording. Precedence matters: a body
// that says "streaming tools are not supported" is about tools, while "streaming
// is not supported" is about stream, so the narrower capabilities are checked
// first and stream last.
func classifyRejection(body []byte, status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
	default:
		return ""
	}
	text := strings.ToLower(string(body))
	if text == "" {
		return ""
	}
	for _, hint := range rejectionHints {
		for _, word := range hint.words {
			if strings.Contains(text, word) {
				return hint.capability
			}
		}
	}
	return ""
}

// isDegradableCapability 是 docs/probe-redesign.md §3.6 的 A 表：去掉之后请求
// 语义不变的参数。B 表（tools、图片输入）不在这里 —— 剥离它们等于答非所问。
func isDegradableCapability(capability string) bool {
	switch capability {
	case capabilityWebSearch, capabilityReasoning, capabilityStream, capabilityOutput:
		return true
	}
	return false
}

// degradedRequest 是剥离可降级参数后的请求。dropped 是写进响应头
// X-MH-Degraded-Params 和 degrade.retry 事件的参数名。
type degradedRequest struct {
	prepared  *protocolpkg.PreparedRequest
	dropped   []string
	nonStream bool
}

// degradeRequest 生成"去掉可降级参数"的请求。
//
// 降级只做一次：调用方用 degraded 标志保证不递归，这里也不再判断别的条件，
// 所以一个请求最多是"原请求 + 一次降级重试"。
func degradeRequest(protocol string, base *protocolpkg.PreparedRequest, capability string) (*degradedRequest, error) {
	if base == nil {
		return nil, errNoDegradation
	}
	if base.Continuation {
		// 服务端状态（continuation）与参数剥离互斥：改了参数，下一轮要接续的
		// 历史就和上一轮不一致了，宁可失败也不静默改语义。
		return nil, errNoDegradation
	}
	payload, err := base.Body(protocol)
	if err != nil {
		return nil, err
	}
	dropped, nonStream := applyDegradation(payload, capability)
	if len(dropped) == 0 {
		return nil, errNoDegradation
	}
	// 重新走一遍校验：剥离后的请求体仍必须是一个合法请求（例如 messages 必须带
	// max_tokens，去掉它就不再合法，此时放弃降级）。
	prepared, err := protocolpkg.PrepareRequest(protocol, payload)
	if err != nil {
		return nil, err
	}
	return &degradedRequest{prepared: prepared, dropped: dropped, nonStream: nonStream}, nil
}

// applyDegradation 就地剥离一个能力对应的参数，返回被去掉的参数名。
// nonStream 表示客户端要的是流式，重试改成非流式后需要在本地重新包装成 SSE。
func applyDegradation(payload map[string]json.RawMessage, capability string) ([]string, bool) {
	switch capability {
	case capabilityReasoning:
		return dropReasoningParams(payload), false
	case capabilityWebSearch:
		return dropWebSearchParams(payload), false
	case capabilityStream:
		dropped := dropStreamParams(payload)
		return dropped, len(dropped) > 0
	case capabilityOutput:
		return dropOutputLimitParams(payload), false
	}
	return nil, false
}

// dropReasoningParams 去掉思考参数。模型仍然会思考，只是不再额外控制：对客户端
// 来说是"少一层控制"，不是"少了答案"。
func dropReasoningParams(payload map[string]json.RawMessage) []string {
	dropped := []string{}
	for _, key := range []string{"reasoning_effort", "reasoning", "thinking", "thinking_config", "thinkingConfig"} {
		if _, ok := payload[key]; ok {
			delete(payload, key)
			dropped = append(dropped, key)
		}
	}
	// Gemini 把思考开关放在 generationConfig 里；protojson 两种拼写都接受，
	// 原生转发时客户端两种都可能发。
	for _, cfgKey := range []string{"generationConfig", "generation_config"} {
		cfg, err := decodeObject(payload[cfgKey])
		if err != nil {
			continue
		}
		removed := false
		for _, thinkingKey := range []string{"thinkingConfig", "thinking_config"} {
			if _, ok := cfg[thinkingKey]; ok {
				delete(cfg, thinkingKey)
				dropped = append(dropped, cfgKey+"."+thinkingKey)
				removed = true
			}
		}
		if removed {
			if encoded, encodeErr := json.Marshal(cfg); encodeErr == nil {
				payload[cfgKey] = encoded
			}
		}
	}
	return dropped
}

// dropWebSearchParams 去掉联网工具。它同时覆盖两种声明方式：Chat 的顶层
// web_search_options/web_search，以及各协议 tools[] 里的 provider-executed 工具
// （本仓库把它们统一视为 web_search 维度，见 detectSoftRequirements）。
// 用户自己声明的 function 工具必须原样留下。
func dropWebSearchParams(payload map[string]json.RawMessage) []string {
	dropped := []string{}
	for _, key := range []string{"web_search_options", "web_search"} {
		if _, ok := payload[key]; ok {
			delete(payload, key)
			dropped = append(dropped, key)
		}
	}
	raw, ok := payload["tools"]
	if !ok {
		return dropped
	}
	var tools []json.RawMessage
	if json.Unmarshal(raw, &tools) != nil || tools == nil {
		return dropped
	}
	kept := make([]json.RawMessage, 0, len(tools))
	removed := 0
	for _, tool := range tools {
		if hostedToolDeclaration(tool) {
			removed++
			continue
		}
		kept = append(kept, tool)
	}
	if removed == 0 {
		return dropped
	}
	if len(kept) == 0 {
		delete(payload, "tools")
	} else {
		encoded, err := json.Marshal(kept)
		if err != nil {
			return dropped
		}
		payload["tools"] = encoded
	}
	return append(dropped, "tools.web_search")
}

// hostedToolDeclaration reports a provider-executed (联网) tool: the other
// dialects declare it as tools[].type, Gemini as a sibling of
// functionDeclarations.
func hostedToolDeclaration(raw json.RawMessage) bool {
	var declaration map[string]any
	if json.Unmarshal(raw, &declaration) != nil || declaration == nil {
		return false
	}
	if typ, _ := declaration["type"].(string); protocolpkg.IsServerToolType(typ) {
		return true
	}
	return len(protocolpkg.GeminiPaidToolKeys(declaration)) > 0
}

// dropStreamParams 把流式请求改成非流式。调用方随后在本地把完整响应重新包装成
// SSE，客户端仍然按流式读，感知不到差别。
func dropStreamParams(payload map[string]json.RawMessage) []string {
	var stream bool
	if json.Unmarshal(payload["stream"], &stream) != nil || !stream {
		return nil
	}
	dropped := []string{"stream"}
	payload["stream"] = json.RawMessage("false")
	// stream_options/include_usage 只对流式有意义，非流式上游常直接拒绝。
	if _, ok := payload["stream_options"]; ok {
		delete(payload, "stream_options")
		dropped = append(dropped, "stream_options")
	}
	return dropped
}

// dropOutputLimitParams 去掉超出上游限制的输出上限。只有在错误体明确指向"输出
// 上限"时才会走到这里（见 classifyRejection），所以这不是静默截断：客户端本来
// 就要求了上游给不出的长度。
func dropOutputLimitParams(payload map[string]json.RawMessage) []string {
	dropped := []string{}
	for _, key := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if _, ok := payload[key]; ok {
			delete(payload, key)
			dropped = append(dropped, key)
		}
	}
	for _, cfgKey := range []string{"generationConfig", "generation_config"} {
		cfg, err := decodeObject(payload[cfgKey])
		if err != nil {
			continue
		}
		removed := false
		for _, limitKey := range []string{"maxOutputTokens", "max_output_tokens"} {
			if _, ok := cfg[limitKey]; ok {
				delete(cfg, limitKey)
				dropped = append(dropped, cfgKey+"."+limitKey)
				removed = true
			}
		}
		if removed {
			if encoded, encodeErr := json.Marshal(cfg); encodeErr == nil {
				payload[cfgKey] = encoded
			}
		}
	}
	return dropped
}

// decodeObject 解析一个 JSON 对象字段。缺失、null、非对象都返回错误，调用方按
// "没有这个字段"处理。
func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, errNoDegradation
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errNoDegradation
	}
	return object, nil
}

// pinnedCandidate 在重新规划后的候选里找回同一个渠道。A 表要求"同一渠道重试
// 一次"，而 Select 会推进轮转，第二次调用未必还选回它。
func pinnedCandidate(decision domain.GatewayDecision, channelID int64) *domain.GatewayCandidate {
	for _, c := range decision.Candidates {
		if c.Channel.ID == channelID && c.Eligible {
			v := c
			return &v
		}
	}
	return nil
}

// releaseSameChannel 让"同渠道重试"能再次选中刚才那个渠道：上游拒绝的是请求体，
// 不是渠道本身（所以不冷却），它必须回到候选池里。
func releaseSameChannel(excluded map[int64]bool, route domain.Route, c domain.GatewayCandidate) {
	for _, channel := range route.Channels {
		if channel.TokenID == c.Channel.TokenID && channel.UpstreamModel == c.Channel.UpstreamModel {
			delete(excluded, channel.ID)
		}
	}
}

// degradeRetryRecord 记一次待观测的降级重试：outcome 要等上游结果回来才知道。
type degradeRetryRecord struct {
	dropped    []string
	capability string
	trigger    string
	httpStatus int
}

// emitDegradeRetry 写 degrade.retry。Fields.dropped 是参数名数组，reason 是触发
// 这次降级的上游错误码，outcome 是降级重试本身的结果。
func emitDegradeRetry(ctx context.Context, v persistence.BusinessObservation, channelID int64, record degradeRetryRecord, success bool, code string, httpStatus int) {
	outcome := "failed"
	if success {
		outcome = "success"
	}
	at := time.Now()
	observability.Emit(ctx, observability.Event{
		Kind:       observability.KindDegradeRetry,
		At:         at,
		TokenID:    v.TokenID,
		Protocol:   v.Client,
		Model:      v.Model,
		RequestID:  diagnostics.RequestID(ctx),
		Outcome:    outcome,
		Reason:     record.trigger,
		HTTPStatus: httpStatus,
		Fields: map[string]any{
			"dropped":          record.dropped,
			"capability":       record.capability,
			"upstreamProtocol": v.Upstream,
			"channelId":        channelID,
			"retryErrorCode":   code,
		},
	})
	diagnostics.Log(ctx, slog.LevelInfo, "gateway.degrade_retry", "capability", record.capability, "dropped", record.dropped, "outcome", outcome, "trigger", record.trigger, "channel_id", channelID, "upstream_http_status", httpStatus)
}

type capabilityBlockKey struct {
	TokenID    int64
	Model      string
	Client     string
	Upstream   string
	Capability string
}

type capabilityBlockState struct {
	count int
	last  time.Time
}

// capabilityBlocks 是"2 次佐证"的进程内计数：与留存的能力证据共用同一个思路
// （见 persistence.softCapabilityCorroboration），但只影响观测事件的节奏，不影响
// 路由——路由的软熔断仍由持久化证据决定，避免两套状态互相打架。
var capabilityBlocks = struct {
	sync.Mutex
	seen map[capabilityBlockKey]capabilityBlockState
}{seen: map[capabilityBlockKey]capabilityBlockState{}}

// corroborateCapabilityBlock 记一次可归因的上游拒绝，并回答"现在够不够格宣布
// 这个能力被软熔断"。返回的 until 是软熔断的到期时间。
func corroborateCapabilityBlock(key capabilityBlockKey, unambiguous bool, now time.Time) (bool, time.Time) {
	capabilityBlocks.Lock()
	defer capabilityBlocks.Unlock()
	if len(capabilityBlocks.seen) > 4096 {
		for k, s := range capabilityBlocks.seen {
			if now.Sub(s.last) > capabilityBlockWindow {
				delete(capabilityBlocks.seen, k)
			}
		}
		if len(capabilityBlocks.seen) > 4096 {
			// 极端情况下（大量不同链路同时被拒）整表重来，宁可少记也不要无界增长。
			capabilityBlocks.seen = map[capabilityBlockKey]capabilityBlockState{}
		}
	}
	state := capabilityBlocks.seen[key]
	if now.Sub(state.last) > capabilityBlockWindow {
		state.count = 0
	}
	state.count++
	state.last = now
	if unambiguous {
		state.count = capabilityBlockCorroboration
	}
	capabilityBlocks.seen[key] = state
	return state.count >= capabilityBlockCorroboration, now.Add(capabilityBlockWindow)
}

// resetCapabilityBlocks 只给测试用：包级计数必须能在用例之间清空。
func resetCapabilityBlocks() {
	capabilityBlocks.Lock()
	defer capabilityBlocks.Unlock()
	capabilityBlocks.seen = map[capabilityBlockKey]capabilityBlockState{}
}

// observeCapabilityBlock 写 capability.block。它记录的是"这条链路上的这个能力被
// 软熔断 1 小时"，渠道本身不进冷却。
func (e *Engine) observeCapabilityBlock(ctx context.Context, v persistence.BusinessObservation, channelID int64, capability string, result RelayResult) {
	unambiguous := result.HTTPStatus == http.StatusUnsupportedMediaType
	blocked, until := corroborateCapabilityBlock(capabilityBlockKey{TokenID: v.TokenID, Model: v.Model, Client: v.Client, Upstream: v.Upstream, Capability: capability}, unambiguous, time.Now())
	if !blocked {
		// 单次拒绝还只是"可能是这个能力"：先记一次，不对外宣布熔断。
		diagnostics.Log(ctx, slog.LevelDebug, "gateway.capability_rejection", "capability", capability, "channel_id", channelID, "upstream_http_status", result.HTTPStatus, "reason", result.Code, "corroborated", false)
		return
	}
	at := time.Now()
	observability.Emit(ctx, observability.Event{
		Kind:       observability.KindCapabilityBlock,
		At:         at,
		TokenID:    v.TokenID,
		Protocol:   v.Client,
		Model:      v.Model,
		RequestID:  diagnostics.RequestID(ctx),
		Outcome:    "blocked",
		Reason:     result.Code,
		HTTPStatus: result.HTTPStatus,
		Fields: map[string]any{
			"capability":       capability,
			"until":            until.UTC().Format(time.RFC3339),
			"upstreamProtocol": v.Upstream,
			"channelId":        channelID,
			"degradable":       isDegradableCapability(capability),
		},
	})
	diagnostics.Log(ctx, slog.LevelWarn, "gateway.capability_blocked", "capability", capability, "channel_id", channelID, "until", until.UTC().Format(time.RFC3339), "reason", result.Code, "upstream_http_status", result.HTTPStatus)
}
