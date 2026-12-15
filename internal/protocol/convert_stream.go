// 流式协议转换（FR-PROTO-013 / FR-PROTO-015 / FR-PROTO-016 / FR-PROTO-020）：
// 上游 SSE 事件 → 成对桥状态机 → 客户端 SSE 帧。四个协议两两之间 12 个方向，
// 每个方向一条单向状态机（DEC-001 D1：不双跳、不引入跨包 IR）。
//
// 契约（docs/plan-m3.md §2.1）：
//   - Push 消费一个完整上游 SSE 事件块（不含结尾空行），返回完整客户端帧（以 "\n\n" 结尾）；
//   - [DONE] 由网关识别、不喂给 Push；messages 的 message_stop、responses 的
//     response.completed/incomplete 等终止事件会喂给 Push；
//   - 客户端终止帧只在 End 产出且只产出一次：chat 的 data: [DONE]、messages 的
//     message_stop、responses 的 response.completed/incomplete；gemini 无终止事件。
//   - 公开模型名写回全部客户端帧的模型字段（chat/messages 的 model、responses 的
//     response.model、gemini 的 modelVersion）；上游模型名不得泄漏。
//   - 无法表达的语义返回 *ConversionError（FR-PROTO-014），不静默丢弃。
package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// StreamConverter 是一次流式转换的单向状态机（FR-PROTO-020）。
//
// Push 与 End 都只在同一 goroutine 顺序调用；不是并发安全的。
type StreamConverter interface {
	// Push 消费一个完整的上游 SSE 事件块：若干 event:/data:/id:/retry:/注释行，
	// 行以 \n 连接、不含结尾空行；返回要写给客户端的完整 SSE 帧（每帧以 "\n\n" 结尾）。
	Push(rawEvent []byte) ([][]byte, error)
	// End 在上游正常结束（EOF 或 [DONE]）后调用一次，返回收尾帧；幂等。
	End() ([][]byte, error)
}

// NewStreamConverter 构造 from→to 的流式转换器（FR-PROTO-013）。
//
// from == to 返回透传转换器（原样输出事件帧，不改写；网关不会对同协议调用）。
// 未知协议返回 *ConversionError。
func NewStreamConverter(from, to Kind, publicModel string) (StreamConverter, error) {
	if !SupportedConversion(from, to) {
		return nil, &ConversionError{Code: ConversionCodeInvalidRequest, From: from, To: to, Detail: "unsupported protocol pair"}
	}
	if from == to {
		return &stPassthrough{}, nil
	}
	return &stStream{
		from:        from,
		to:          to,
		publicModel: publicModel,
		createdAt:   time.Now().Unix(),
		id:          "converted",
		callIndex:   map[string]int{},
		blockIndex:  map[string]int{},
		closedBlock: map[string]bool{},
		textIdx:     -1,
		reasonIdx:   -1,
	}, nil
}

// stPassthrough 是同协议直通：不改写、不重编码（DEC-001 D2）；End 不补帧。
type stPassthrough struct {
	closed bool
}

func (p *stPassthrough) Push(rawEvent []byte) ([][]byte, error) {
	if p.closed {
		return nil, fmt.Errorf("stream converter already ended")
	}
	raw := bytes.TrimRight(rawEvent, "\r\n")
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	frame := make([]byte, 0, len(raw)+2)
	frame = append(frame, raw...)
	frame = append(frame, '\n', '\n')
	return [][]byte{frame}, nil
}

func (p *stPassthrough) End() ([][]byte, error) {
	p.closed = true
	return nil, nil
}

// stUsage 是规范用量（PROP-001 §8.1）：Input 不含缓存读取，缓存读写单列。
// 未知保持 nil，不补 0。
type stUsage struct {
	Input      *int64
	Output     *int64
	CacheRead  *int64
	CacheWrite *int64
}

func (u *stUsage) merge(v stUsage) {
	if v.Input != nil {
		u.Input = v.Input
	}
	if v.Output != nil {
		u.Output = v.Output
	}
	if v.CacheRead != nil {
		u.CacheRead = v.CacheRead
	}
	if v.CacheWrite != nil {
		u.CacheWrite = v.CacheWrite
	}
}

func (u *stUsage) any() bool {
	return u != nil && (u.Input != nil || u.Output != nil || u.CacheRead != nil || u.CacheWrite != nil)
}

// stCall 是一次流式工具调用的累积状态。
type stCall struct {
	key  string // 源协议内的稳定标识（chat index / messages block index / responses output_index / gemini 序号）
	id   string
	name string
	args strings.Builder
}

// stRespItem 是目标 responses 的一个输出项（按创建顺序即 output_index 顺序）。
type stRespItem struct {
	kind  string // text | reasoning | call
	key   string // 工具调用 key；text/reasoning 为空
	index int
}

// stStream 是实现 StreamConverter 的单向状态机。
type stStream struct {
	from, to    Kind
	publicModel string
	createdAt   int64
	id          string

	closed     bool
	finishSeen bool
	finish     string // stop | length | tool_calls | content_filter
	usage      stUsage
	text       strings.Builder
	reasoning  strings.Builder
	calls      []*stCall
	callIndex  map[string]int

	started bool

	// 目标 messages 的内容块状态（块必须顺序关闭；交错需要缓冲，直接拒绝）。
	blockIndex  map[string]int
	nextBlock   int
	openBlock   string
	closedBlock map[string]bool

	// 目标 responses 的输出项状态（输出项保持打开，收尾时按 output_index 顺序补 done 事件）。
	items     []stRespItem
	textIdx   int
	reasonIdx int
}

// ----------------------------- 帧与 JSON 辅助 -----------------------------

// stMarshal 序列化 JSON（不转义 HTML，保持与包内其它响应一致）。
func stMarshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// stWire 生成一个完整 SSE 帧（event 为空时只写 data 行，以 "\n\n" 结尾）。
func stWire(event string, payload any) []byte {
	b := stMarshal(payload)
	if event == "" {
		return []byte("data: " + string(b) + "\n\n")
	}
	return []byte("event: " + event + "\ndata: " + string(b) + "\n\n")
}

// stParseEvent 解析一个上游 SSE 事件块；多行 data 以 \n 连接（SSE 规范）。
func stParseEvent(raw []byte) (event string, data []byte, ok bool) {
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "event":
			event = value
		case "data":
			lines = append(lines, value)
		}
	}
	if len(lines) == 0 {
		return event, nil, false
	}
	return event, []byte(strings.Join(lines, "\n")), true
}

// stDecodeObject 解析上游 data 为 JSON 对象；非法报文 → invalid_response。
func stDecodeObject(data []byte) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

// stDecodeValue 解析一段 JSON 文本为任意值（保留数字字面量）。
func stDecodeValue(text string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

func stMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func stList(v any) []any {
	l, _ := v.([]any)
	return l
}

func stString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func stStr(v any) string {
	s, _ := v.(string)
	return s
}

func stBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func stIntPtr(v any) *int64 {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return &i
		}
		if f, err := n.Float64(); err == nil {
			i := int64(f)
			return &i
		}
	case float64:
		i := int64(n)
		return &i
	case int64:
		return &n
	case int:
		i := int64(n)
		return &i
	}
	return nil
}

// stIndex 读取 SSE 事件里的下标字段（缺省视为 0）。
func stIndex(v any) int {
	if p := stIntPtr(v); p != nil {
		return int(*p)
	}
	return 0
}

// stSub 返回 a-b（未知保持 nil；结果为负时按 0，防上游口径错乱）。
func stSub(a, b *int64) *int64 {
	if a == nil {
		return nil
	}
	if b == nil {
		v := *a
		return &v
	}
	v := *a - *b
	if v < 0 {
		v = 0
	}
	return &v
}

// stSum 求和；全部未知时返回 nil（未知不等于 0）。
func stSum(vals ...*int64) *int64 {
	var total int64
	any := false
	for _, v := range vals {
		if v != nil {
			total += *v
			any = true
		}
	}
	if !any {
		return nil
	}
	return &total
}

func stInt64(v int64) *int64 { return &v }

// ----------------------------- 错误辅助 -----------------------------

func (s *stStream) fail(code, detail string) *ConversionError {
	return &ConversionError{Code: code, Media: false, From: s.from, To: s.to, Detail: detail}
}

func (s *stStream) unsupported(detail string) *ConversionError {
	return s.fail(ConversionCodeUnsupportedSemantics, detail)
}

func (s *stStream) reasoningUnsupported(detail string) *ConversionError {
	// FR-PROTO-016：签名/加密/redacted 思考、Gemini thought、拒绝语义均不可跨协议表达。
	return s.fail(ConversionCodeReasoningUnsupported, detail)
}

func (s *stStream) invalidResponse(detail string) *ConversionError {
	return s.fail(ConversionCodeInvalidResponse, detail)
}

func (s *stStream) terminalUnsupported(detail string) *ConversionError {
	return s.fail(ConversionCodeTerminalStateUnsupported, detail)
}

func (s *stStream) toolArgsInvalid(detail string) *ConversionError {
	return s.fail(ConversionCodeToolArgumentsInvalid, detail)
}

func (s *stStream) cacheUsageUnrepresentable(detail string) *ConversionError {
	return s.fail(ConversionCodeCacheUsageUnrepresentable, detail)
}

// noteID 记录上游响应 ID（只取首个非空值，用于客户端帧的 id 字段）。
func (s *stStream) noteID(id string) {
	if id != "" && s.id == "converted" {
		s.id = id
	}
}

// ----------------------------- 状态更新与目标分派 -----------------------------

// addText 追加文本增量并产出目标帧。
func (s *stStream) addText(delta string) ([][]byte, error) {
	if delta == "" {
		return nil, nil
	}
	s.text.WriteString(delta)
	start, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	var body [][]byte
	switch s.to {
	case KindChat:
		body, err = s.emitChatText(delta)
	case KindMessages:
		body, err = s.emitMessagesText(delta)
	case KindResponses:
		body, err = s.emitResponsesText(delta)
	case KindGemini:
		body, err = s.emitGeminiText(delta)
	default:
		err = s.unsupported("unsupported target protocol")
	}
	if err != nil {
		return nil, err
	}
	return append(start, body...), nil
}

// addReasoning 追加明文思考增量并产出目标帧（FR-PROTO-016）。
func (s *stStream) addReasoning(delta string) ([][]byte, error) {
	if delta == "" {
		return nil, nil
	}
	if s.to == KindGemini {
		// 明文思考只在 chat / messages / responses 之间互转；Gemini 拒绝（FR-PROTO-016）。
		return nil, s.reasoningUnsupported("gemini target cannot represent plaintext reasoning")
	}
	s.reasoning.WriteString(delta)
	start, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	var body [][]byte
	switch s.to {
	case KindChat:
		body, err = s.emitChatReasoning(delta)
	case KindMessages:
		body, err = s.emitMessagesReasoning(delta)
	case KindResponses:
		body, err = s.emitResponsesReasoning(delta)
	default:
		err = s.reasoningUnsupported("target protocol cannot represent plaintext reasoning")
	}
	if err != nil {
		return nil, err
	}
	return append(start, body...), nil
}

// callStart 开始一次工具调用（同一 key 重复调用只校验身份一致性）。
func (s *stStream) callStart(key, id, name string) ([][]byte, error) {
	if idx, ok := s.callIndex[key]; ok {
		c := s.calls[idx]
		if id != "" && c.id != id {
			return nil, s.invalidResponse("tool call identity changed mid-stream")
		}
		if name != "" && c.name != name {
			return nil, s.invalidResponse("tool call name changed mid-stream")
		}
		return nil, nil
	}
	if name == "" {
		return nil, s.invalidResponse("tool call name missing before arguments")
	}
	if id == "" {
		id = fmt.Sprintf("call_%d", len(s.calls))
	}
	c := &stCall{key: key, id: id, name: name}
	idx := len(s.calls)
	s.calls = append(s.calls, c)
	s.callIndex[key] = idx
	start, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	var body [][]byte
	switch s.to {
	case KindChat:
		body, err = s.emitChatCallStart(idx, c)
	case KindMessages:
		body, err = s.emitMessagesCallStart(c)
	case KindResponses:
		body, err = s.emitResponsesCallStart(c)
	case KindGemini:
		// Gemini 的 functionCall 只能整块给出：先缓冲，End 时一次性发出。
	}
	if err != nil {
		return nil, err
	}
	return append(start, body...), nil
}

// callDelta 追加工具参数增量并产出目标帧。
func (s *stStream) callDelta(key, delta string) ([][]byte, error) {
	idx, ok := s.callIndex[key]
	if !ok {
		return nil, s.invalidResponse("tool arguments received before tool call start")
	}
	c := s.calls[idx]
	c.args.WriteString(delta)
	if delta == "" {
		return nil, nil
	}
	start, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	var body [][]byte
	switch s.to {
	case KindChat:
		body, err = s.emitChatCallDelta(idx, delta)
	case KindMessages:
		body, err = s.emitMessagesCallDelta(key, delta)
	case KindResponses:
		body, err = s.emitResponsesCallDelta(c, delta)
	case KindGemini:
		// 缓冲到 End。
	}
	if err != nil {
		return nil, err
	}
	return append(start, body...), nil
}

// callFinalArgs 返回工具调用的最终参数；空参数按空对象 "{}" 处理。
func stCallFinalArgs(c *stCall) string {
	trimmed := strings.TrimSpace(c.args.String())
	if trimmed == "" {
		return "{}"
	}
	return trimmed
}

// stArgsValid 判定累积的工具参数是否合法 JSON；空串按空对象接受。
func stArgsValid(args string) bool {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return true
	}
	return json.Valid([]byte(trimmed))
}

// setUsage 合并最新用量（只覆盖上游给出的字段）。
func (s *stStream) setUsage(u stUsage) {
	s.usage.merge(u)
}

// setFinish 记录上游终止原因（规范化后的 stop | length | tool_calls | content_filter）。
func (s *stStream) setFinish(finish string) error {
	if finish == "" {
		return s.terminalUnsupported("empty terminal state")
	}
	if s.finishSeen && s.finish != finish {
		return s.invalidResponse("upstream terminal state changed mid-stream")
	}
	s.finish = finish
	s.finishSeen = true
	return nil
}

// ensureStart 按目标协议在首个内容帧之前发出起始帧（幂等）。
func (s *stStream) ensureStart() ([][]byte, error) {
	if s.started {
		return nil, nil
	}
	s.started = true
	switch s.to {
	case KindChat:
		return [][]byte{stWire("", map[string]any{
			"id":      s.id,
			"object":  "chat.completion.chunk",
			"created": s.createdAt,
			"model":   s.publicModel,
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil}},
		})}, nil
	case KindMessages:
		// Anthropic 客户端从 message_start 读取 usage；对象缺失属 schema 违规，
		// 起始时先给零值，message_delta 再给真实计数（PROP-001 §6 流式 usage）。
		message := map[string]any{
			"id":            s.id,
			"type":          "message",
			"role":          "assistant",
			"model":         s.publicModel,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage": map[string]any{
				"input_tokens":                int64(0),
				"output_tokens":               int64(0),
				"cache_read_input_tokens":     int64(0),
				"cache_creation_input_tokens": int64(0),
			},
		}
		return [][]byte{stWire("message_start", map[string]any{"type": "message_start", "message": message})}, nil
	case KindResponses:
		return [][]byte{
			stWire("response.created", map[string]any{"type": "response.created", "response": s.responsesObject("in_progress")}),
			stWire("response.in_progress", map[string]any{"type": "response.in_progress", "response": s.responsesObject("in_progress")}),
		}, nil
	case KindGemini:
		// Gemini 没有显式起始事件；首个内容块自带 responseId / modelVersion。
		return nil, nil
	}
	return nil, s.unsupported("unsupported target protocol")
}

// Push 消费一个上游 SSE 事件块（FR-PROTO-020）。
func (s *stStream) Push(rawEvent []byte) ([][]byte, error) {
	if s.closed {
		return nil, s.invalidResponse("stream converter already ended")
	}
	if len(bytes.TrimSpace(rawEvent)) == 0 {
		return nil, nil
	}
	event, data, ok := stParseEvent(rawEvent)
	if !ok {
		return nil, nil
	}
	if string(bytes.TrimSpace(data)) == "[DONE]" {
		// [DONE] 由网关识别、不喂给 Push；若仍收到则忽略，终止帧由 End 补齐。
		return nil, nil
	}
	var out [][]byte
	var err error
	switch s.from {
	case KindChat:
		out, err = s.pushChat(data)
	case KindMessages:
		out, err = s.pushMessages(event, data)
	case KindResponses:
		out, err = s.pushResponses(data)
	case KindGemini:
		out, err = s.pushGemini(data)
	default:
		err = s.unsupported("unsupported upstream protocol")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// End 在上游正常结束后补齐目标协议的终止帧；幂等（FR-PROTO-020）。
func (s *stStream) End() ([][]byte, error) {
	if s.closed {
		return nil, nil
	}
	s.closed = true
	if !s.finishSeen {
		// 没有终止原因却补一个 stop 会把上游截断伪装成正常结束（FR-PROTO-014）。
		return nil, s.invalidResponse("upstream stream ended without a terminal reason")
	}
	for _, c := range s.calls {
		if !stArgsValid(c.args.String()) {
			return nil, s.toolArgsInvalid("streamed tool arguments are not valid JSON")
		}
	}
	finish := s.finish
	if len(s.calls) > 0 && finish == "stop" {
		finish = "tool_calls"
	}
	switch finish {
	case "stop", "length", "tool_calls", "content_filter":
	default:
		return nil, s.terminalUnsupported("terminal state cannot be mapped")
	}
	usage, err := s.targetUsage()
	if err != nil {
		return nil, err
	}
	switch s.to {
	case KindChat:
		return s.finishChat(finish, usage)
	case KindMessages:
		return s.finishMessages(finish, usage)
	case KindResponses:
		return s.finishResponses(finish, usage)
	case KindGemini:
		return s.finishGemini(finish, usage)
	}
	return nil, s.unsupported("unsupported target protocol")
}

// ----------------------------- 目标用量映射 -----------------------------

// targetUsage 把规范用量映射为目标协议 usage 字段（FR-PROTO-015）。
// 缓存写入在目标协议无法单列时返回 cache_usage_unrepresentable（plan-m3 §2.2/§2.3）。
func (s *stStream) targetUsage() (map[string]any, error) {
	u := s.usage
	if s.to != KindMessages && u.CacheWrite != nil && *u.CacheWrite > 0 {
		return nil, s.cacheUsageUnrepresentable("target protocol cannot represent cache write tokens")
	}
	if !u.any() {
		return nil, nil
	}
	switch s.to {
	case KindChat:
		return stChatUsageMap(u), nil
	case KindMessages:
		return stMessagesUsageMap(u), nil
	case KindResponses:
		return stResponsesUsageMap(u), nil
	case KindGemini:
		return stGeminiUsageMap(u), nil
	}
	return nil, nil
}

// stChatUsageMap 生成 chat usage：prompt_tokens 含缓存读取，cached_tokens 单列。
func stChatUsageMap(u stUsage) map[string]any {
	prompt := stSum(u.Input, u.CacheRead)
	completion := u.Output
	m := map[string]any{}
	if prompt != nil {
		m["prompt_tokens"] = *prompt
	}
	if completion != nil {
		m["completion_tokens"] = *completion
	}
	if total := stSum(prompt, completion); total != nil {
		m["total_tokens"] = *total
	}
	if u.CacheRead != nil {
		m["prompt_tokens_details"] = map[string]any{"cached_tokens": *u.CacheRead}
	}
	return m
}

// stMessagesUsageMap 生成 messages usage：input_tokens 不含缓存读取，缓存读写单列。
func stMessagesUsageMap(u stUsage) map[string]any {
	m := map[string]any{}
	if u.Input != nil {
		m["input_tokens"] = *u.Input
	}
	if u.Output != nil {
		m["output_tokens"] = *u.Output
	}
	if u.CacheRead != nil {
		m["cache_read_input_tokens"] = *u.CacheRead
	}
	if u.CacheWrite != nil {
		m["cache_creation_input_tokens"] = *u.CacheWrite
	}
	return m
}

// stResponsesUsageMap 生成 responses usage：input_tokens 含缓存读取，cached_tokens 单列。
func stResponsesUsageMap(u stUsage) map[string]any {
	input := stSum(u.Input, u.CacheRead)
	m := map[string]any{}
	if input != nil {
		m["input_tokens"] = *input
	}
	if u.Output != nil {
		m["output_tokens"] = *u.Output
	}
	if total := stSum(input, u.Output); total != nil {
		m["total_tokens"] = *total
	}
	if u.CacheRead != nil {
		m["input_tokens_details"] = map[string]any{"cached_tokens": *u.CacheRead}
	}
	return m
}

// stGeminiUsageMap 生成 gemini usageMetadata：promptTokenCount 含缓存读取。
func stGeminiUsageMap(u stUsage) map[string]any {
	prompt := stSum(u.Input, u.CacheRead)
	m := map[string]any{}
	if prompt != nil {
		m["promptTokenCount"] = *prompt
	}
	if u.Output != nil {
		m["candidatesTokenCount"] = *u.Output
	}
	if total := stSum(prompt, u.Output); total != nil {
		m["totalTokenCount"] = *total
	}
	if u.CacheRead != nil {
		m["cachedContentTokenCount"] = *u.CacheRead
	}
	return m
}
