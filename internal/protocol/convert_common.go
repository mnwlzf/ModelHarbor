package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// cvDir 是一次转换的方向；所有内部错误都带上它，保证 *ConversionError.From/To 一致。
type cvDir struct{ from, to Kind }

func (d cvDir) fail(code, detail string, media bool) *ConversionError {
	return &ConversionError{Code: code, Media: media, From: d.from, To: d.to, Detail: detail}
}

func (d cvDir) unsupported(detail string) *ConversionError {
	return d.fail(ConversionCodeUnsupportedSemantics, detail, false)
}
func (d cvDir) mediaUnsupported(detail string) *ConversionError {
	return d.fail(ConversionCodeMediaUnsupported, detail, true)
}
func (d cvDir) reasoningUnsupported(detail string) *ConversionError {
	return d.fail(ConversionCodeReasoningUnsupported, detail, false)
}
func (d cvDir) toolArgsInvalid(detail string) *ConversionError {
	return d.fail(ConversionCodeToolArgumentsInvalid, detail, false)
}
func (d cvDir) cacheUsageUnrepresentable(detail string) *ConversionError {
	return d.fail(ConversionCodeCacheUsageUnrepresentable, detail, false)
}
func (d cvDir) terminalUnsupported(detail string) *ConversionError {
	return d.fail(ConversionCodeTerminalStateUnsupported, detail, false)
}
func (d cvDir) invalidRequest(detail string) *ConversionError {
	return d.fail(ConversionCodeInvalidRequest, detail, false)
}
func (d cvDir) invalidResponse(detail string) *ConversionError {
	return d.fail(ConversionCodeInvalidResponse, detail, false)
}

// cvRequest / cvMessage / cvToolCall / cvImage 是包内受限规范结构（不是跨包 IR）：
// 只保留四个协议都能表达、或目标能明确映射的字段；不能表达的字段在解码阶段直接拒绝。
type cvImage struct{ URL string }

type cvToolCall struct {
	ID        string
	Name      string
	Arguments string // JSON 文本（必须是合法 JSON）
}

type cvMessage struct {
	Role      string // user | assistant | tool
	Text      string
	Reasoning string
	ToolID    string
	ToolName  string // 源协议给出的函数名（chat tool.name / gemini functionResponse.name）
	Calls     []cvToolCall
	Images    []cvImage
}

type cvTool struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON Schema；nil 表示声明未给 parameters
	Strict      bool
}

// cvToolChoice 是规范化后的工具选择：只有 auto/none/required/指定函数 四种模式；
// 其余约束（allowed_tools、VALIDATED、多函数限制、parallel_tool_calls）在解码阶段拒绝。
type cvToolChoice struct {
	Mode string // "" | auto | none | required | function
	Name string
}

type cvRequest struct {
	Model       string
	Stream      bool
	System      string
	Messages    []cvMessage
	Tools       []cvTool
	ToolChoice  cvToolChoice
	MaxTokens   *int64
	Temperature any // json.Number 或 nil
	TopP        any
	Stop        []string
}

// cvUsage 是跨协议用量：Input 不含缓存读取（PROP-001 §8.1 的规范口径）。
type cvUsage struct {
	Input      *int64
	Output     *int64
	CacheRead  *int64
	CacheWrite *int64
}

type cvResponse struct {
	ID        string
	Model     string
	Text      string
	Reasoning string
	Calls     []cvToolCall
	Finish    string // stop | length | tool_calls | content_filter
	Usage     *cvUsage
}

// ----------------------------- JSON 基础辅助 -----------------------------

// cvDecodeObject 把请求/响应体解析为 JSON 对象（数字保留字面量，避免 float64 精度改写）。
func cvDecodeObject(body []byte) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

// cvDecodeJSON 解析单个 JSON 值（数字保留字面量）；用于工具参数等字符串化 JSON。
func cvDecodeJSON(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return v, true
}

// cvMarshal 序列化输出体；不转义 HTML 字符、不追加换行。
func cvMarshal(v any) []byte { return marshalNoEscape(v) }

// cvRawJSON 把已解码的值重新编码为 RawMessage（用于工具 parameters）。
func cvRawJSON(v any) json.RawMessage { return json.RawMessage(marshalNoEscape(v)) }

func cvAsMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func cvAsList(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}

func cvAsString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func cvAsBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

// cvNonNegativeInt 把 json.Number 解析为非负整数；小数、负数、溢出、非数字都返回 false。
func cvNonNegativeInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	if i, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
		if i < 0 {
			return 0, false
		}
		return i, true
	}
	f, err := strconv.ParseFloat(n.String(), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > math.MaxInt64 || f != math.Trunc(f) {
		return 0, false
	}
	return int64(f), true
}

// cvPositiveInt 把 json.Number 解析为正整数（max_tokens 等）。
func cvPositiveInt(v any) (int64, bool) {
	i, ok := cvNonNegativeInt(v)
	if !ok || i <= 0 {
		return 0, false
	}
	return i, true
}

// cvUnknownField 返回对象里第一个"非空且不在允许集合内"的字段名（按字典序，保证确定性）。
// FR-PROTO-007：扩展字段只能原样保留在原生透传路径；跨协议时不能证明可转换的字段必须拒绝。
func cvUnknownField(o map[string]any, allowed ...string) string {
	set := make(map[string]struct{}, len(allowed))
	for _, k := range allowed {
		set[k] = struct{}{}
	}
	bad := make([]string, 0, 1)
	for k, v := range o {
		if v == nil {
			continue
		}
		if _, ok := set[k]; ok {
			continue
		}
		bad = append(bad, k)
	}
	if len(bad) == 0 {
		return ""
	}
	sort.Strings(bad)
	return bad[0]
}

// cvCheckAllowed 对对象做顶层/嵌套白名单校验：未知非空字段 → unsupported_semantics。
// FR-PROTO-014：白名单外字段绝不静默丢弃；null 值没有语义，允许忽略。
func cvCheckAllowed(d cvDir, o map[string]any, allowed ...string) error {
	if bad := cvUnknownField(o, allowed...); bad != "" {
		return d.unsupported("field cannot be translated: " + bad)
	}
	return nil
}

// cvJoinNonEmpty 用 "\n" 拼接多条系统文本（空串不产生多余分隔）。
func cvJoinNonEmpty(parts []string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += "\n"
		}
		out += p
	}
	return out
}

// cvStringSliceAny 把 []string 转成 JSON 数组所需的 []any。
func cvStringSliceAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// cvReadModel 校验源请求 model 字段类型（值本身不参与转换，输出写 upstreamModel）。
func cvReadModel(d cvDir, o map[string]any) error {
	if v := o["model"]; v != nil {
		if _, ok := cvAsString(v); !ok {
			return d.invalidRequest("model must be a string")
		}
	}
	return nil
}

// cvReadStream 读取 stream 布尔字段；缺省/null 为 false。
func cvReadStream(d cvDir, o map[string]any) (bool, error) {
	v := o["stream"]
	if v == nil {
		return false, nil
	}
	b, ok := cvAsBool(v)
	if !ok {
		return false, d.invalidRequest("stream must be a boolean")
	}
	return b, nil
}

// cvReadNumberField 读取 temperature / top_p 之类数值字段（保留 json.Number 精度）。
func cvReadNumberField(d cvDir, o map[string]any, key string) (any, error) {
	v := o[key]
	if v == nil {
		return nil, nil
	}
	n, ok := v.(json.Number)
	if !ok {
		return nil, d.invalidRequest(key + " must be a number")
	}
	return n, nil
}

// cvReadMaxTokens 按优先顺序读取输出上限字段（chat 用 max_completion_tokens 优先于 max_tokens）。
func cvReadMaxTokens(d cvDir, o map[string]any, keys ...string) (*int64, error) {
	for _, key := range keys {
		v := o[key]
		if v == nil {
			continue
		}
		n, ok := cvPositiveInt(v)
		if !ok {
			return nil, d.invalidRequest(key + " must be a positive integer")
		}
		return &n, nil
	}
	return nil, nil
}

// cvReadStop 读取 stop / stop_sequences / stopSequences；allowScalar 对应 chat 允许单个字符串。
func cvReadStop(d cvDir, o map[string]any, key string, allowScalar bool) ([]string, error) {
	v := o[key]
	if v == nil {
		return nil, nil
	}
	if s, ok := cvAsString(v); ok {
		if !allowScalar {
			return nil, d.invalidRequest(key + " must be an array of strings")
		}
		if s == "" {
			return nil, nil
		}
		return []string{s}, nil
	}
	arr, ok := cvAsList(v)
	if !ok {
		return nil, d.invalidRequest(key + " must be an array of strings")
	}
	out := make([]string, 0, len(arr))
	for _, raw := range arr {
		s, ok := cvAsString(raw)
		if !ok {
			return nil, d.invalidRequest(key + " must contain only strings")
		}
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// ----------------------------- 工具与工具选择 -----------------------------

// cvDecodeTool 解码通用工具声明（各协议在调用前已做完外层白名单校验）。
func cvDecodeTool(d cvDir, nameRaw, descRaw, paramsRaw, strictRaw any) (cvTool, error) {
	var tool cvTool
	name, ok := cvAsString(nameRaw)
	if !ok || name == "" {
		return tool, d.invalidRequest("tool name is required")
	}
	tool.Name = name
	if descRaw != nil {
		desc, ok := cvAsString(descRaw)
		if !ok {
			return tool, d.invalidRequest("tool description must be a string")
		}
		tool.Description = desc
	}
	if paramsRaw != nil {
		if _, ok := cvAsMap(paramsRaw); !ok {
			return tool, d.invalidRequest("tool parameters must be a JSON object")
		}
		tool.Parameters = cvRawJSON(paramsRaw)
	}
	if strictRaw != nil {
		strict, ok := cvAsBool(strictRaw)
		if !ok {
			return tool, d.invalidRequest("tool strict must be a boolean")
		}
		tool.Strict = strict
	}
	return tool, nil
}

// cvDecodeChatToolChoice 解码 chat tool_choice：auto/none/required 或 {"type":"function","function":{"name"}}。
func cvDecodeChatToolChoice(d cvDir, v any) (cvToolChoice, error) {
	if v == nil {
		return cvToolChoice{}, nil
	}
	switch tc := v.(type) {
	case string:
		switch tc {
		case "auto", "none", "required":
			return cvToolChoice{Mode: tc}, nil
		}
		return cvToolChoice{}, d.unsupported("unsupported tool_choice: " + tc)
	case map[string]any:
		if bad := cvUnknownField(tc, "type", "function"); bad != "" {
			return cvToolChoice{}, d.unsupported("tool_choice field cannot be translated: " + bad)
		}
		if typ, _ := cvAsString(tc["type"]); typ != "function" {
			return cvToolChoice{}, d.unsupported("unsupported tool_choice type")
		}
		fn, ok := cvAsMap(tc["function"])
		if !ok {
			return cvToolChoice{}, d.invalidRequest("tool_choice.function must be an object")
		}
		if bad := cvUnknownField(fn, "name"); bad != "" {
			return cvToolChoice{}, d.unsupported("tool_choice function field cannot be translated: " + bad)
		}
		name, _ := cvAsString(fn["name"])
		if name == "" {
			return cvToolChoice{}, d.invalidRequest("tool_choice function name is required")
		}
		return cvToolChoice{Mode: "function", Name: name}, nil
	}
	return cvToolChoice{}, d.unsupported("unsupported tool_choice shape")
}

// cvDecodeMessagesToolChoice 解码 messages tool_choice：{"type":"auto|none|any|tool"}。
func cvDecodeMessagesToolChoice(d cvDir, v any) (cvToolChoice, error) {
	if v == nil {
		return cvToolChoice{}, nil
	}
	tc, ok := cvAsMap(v)
	if !ok {
		return cvToolChoice{}, d.unsupported("unsupported tool_choice shape")
	}
	if bad := cvUnknownField(tc, "type", "name"); bad != "" {
		return cvToolChoice{}, d.unsupported("tool_choice field cannot be translated: " + bad)
	}
	switch typ, _ := cvAsString(tc["type"]); typ {
	case "auto":
		return cvToolChoice{Mode: "auto"}, nil
	case "none":
		return cvToolChoice{Mode: "none"}, nil
	case "any":
		return cvToolChoice{Mode: "required"}, nil
	case "tool":
		name, _ := cvAsString(tc["name"])
		if name == "" {
			return cvToolChoice{}, d.invalidRequest("tool_choice function name is required")
		}
		return cvToolChoice{Mode: "function", Name: name}, nil
	default:
		return cvToolChoice{}, d.unsupported("unsupported tool_choice type")
	}
}

// cvDecodeResponsesToolChoice 解码 responses tool_choice：字符串或 {"type":"function","name"}。
func cvDecodeResponsesToolChoice(d cvDir, v any) (cvToolChoice, error) {
	if v == nil {
		return cvToolChoice{}, nil
	}
	switch tc := v.(type) {
	case string:
		switch tc {
		case "auto", "none", "required":
			return cvToolChoice{Mode: tc}, nil
		}
		return cvToolChoice{}, d.unsupported("unsupported tool_choice: " + tc)
	case map[string]any:
		if bad := cvUnknownField(tc, "type", "name"); bad != "" {
			return cvToolChoice{}, d.unsupported("tool_choice field cannot be translated: " + bad)
		}
		if typ, _ := cvAsString(tc["type"]); typ != "function" {
			return cvToolChoice{}, d.unsupported("unsupported tool_choice type")
		}
		name, _ := cvAsString(tc["name"])
		if name == "" {
			return cvToolChoice{}, d.invalidRequest("tool_choice function name is required")
		}
		return cvToolChoice{Mode: "function", Name: name}, nil
	}
	return cvToolChoice{}, d.unsupported("unsupported tool_choice shape")
}

// cvDecodeGeminiToolChoice 解码 toolConfig.functionCallingConfig：
// AUTO→auto、NONE→none、ANY→required、ANY+单个 allowedFunctionNames→指定函数；
// VALIDATED、多函数限制与未知模式按 unsupported_semantics 拒绝（FR-PROTO-014）。
func cvDecodeGeminiToolChoice(d cvDir, v any) (cvToolChoice, error) {
	if v == nil {
		return cvToolChoice{}, nil
	}
	cfg, ok := cvAsMap(v)
	if !ok {
		return cvToolChoice{}, d.invalidRequest("Gemini toolConfig must be an object")
	}
	if bad := cvUnknownField(cfg, "functionCallingConfig"); bad != "" {
		return cvToolChoice{}, d.unsupported("toolConfig field cannot be translated: " + bad)
	}
	fcRaw := cfg["functionCallingConfig"]
	if fcRaw == nil {
		return cvToolChoice{}, nil
	}
	fc, ok := cvAsMap(fcRaw)
	if !ok {
		return cvToolChoice{}, d.invalidRequest("functionCallingConfig must be an object")
	}
	if bad := cvUnknownField(fc, "mode", "allowedFunctionNames"); bad != "" {
		return cvToolChoice{}, d.unsupported("functionCallingConfig field cannot be translated: " + bad)
	}
	mode := ""
	if mv := fc["mode"]; mv != nil {
		s, ok := cvAsString(mv)
		if !ok {
			return cvToolChoice{}, d.invalidRequest("functionCallingConfig.mode must be a string")
		}
		mode = s
	}
	var names []string
	if nv := fc["allowedFunctionNames"]; nv != nil {
		arr, ok := cvAsList(nv)
		if !ok {
			return cvToolChoice{}, d.invalidRequest("allowedFunctionNames must be an array")
		}
		for _, raw := range arr {
			s, ok := cvAsString(raw)
			if !ok || s == "" {
				return cvToolChoice{}, d.invalidRequest("allowedFunctionNames must contain non-empty strings")
			}
			names = append(names, s)
		}
	}
	if len(names) > 0 && mode != "ANY" {
		return cvToolChoice{}, d.invalidRequest("allowedFunctionNames require ANY mode")
	}
	switch mode {
	case "":
		return cvToolChoice{}, nil
	case "AUTO":
		return cvToolChoice{Mode: "auto"}, nil
	case "NONE":
		return cvToolChoice{Mode: "none"}, nil
	case "MODE_UNSPECIFIED":
		// proto 默认值：等价于未约束（toolConfig 缺省）。
		return cvToolChoice{}, nil
	case "VALIDATED":
		return cvToolChoice{}, d.unsupported("Gemini VALIDATED tool choice cannot be translated")
	case "ANY":
		switch len(names) {
		case 0:
			return cvToolChoice{Mode: "required"}, nil
		case 1:
			return cvToolChoice{Mode: "function", Name: names[0]}, nil
		default:
			return cvToolChoice{}, d.unsupported("tool choice restricted to multiple functions cannot be translated")
		}
	}
	return cvToolChoice{}, d.unsupported("unsupported Gemini function calling mode: " + mode)
}

// cvEncodeToolChoice 把规范化选择编码为目标协议形状；nil 表示不约束（目标不写该字段）。
func cvEncodeToolChoice(d cvDir, target Kind, tc cvToolChoice) (any, error) {
	switch tc.Mode {
	case "":
		return nil, nil
	case "auto", "none":
		switch target {
		case KindChat, KindResponses:
			return tc.Mode, nil
		case KindMessages:
			return map[string]any{"type": tc.Mode}, nil
		case KindGemini:
			mode := "AUTO"
			if tc.Mode == "none" {
				mode = "NONE"
			}
			return map[string]any{"functionCallingConfig": map[string]any{"mode": mode}}, nil
		}
	case "required":
		switch target {
		case KindChat, KindResponses:
			return "required", nil
		case KindMessages:
			return map[string]any{"type": "any"}, nil
		case KindGemini:
			return map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}, nil
		}
	case "function":
		if tc.Name == "" {
			return nil, d.invalidRequest("tool_choice function name is required")
		}
		switch target {
		case KindChat:
			return map[string]any{"type": "function", "function": map[string]any{"name": tc.Name}}, nil
		case KindMessages:
			return map[string]any{"type": "tool", "name": tc.Name}, nil
		case KindResponses:
			return map[string]any{"type": "function", "name": tc.Name}, nil
		case KindGemini:
			return map[string]any{"functionCallingConfig": map[string]any{
				"mode":                 "ANY",
				"allowedFunctionNames": []any{tc.Name},
			}}, nil
		}
	}
	return nil, d.unsupported("unsupported tool choice")
}

// cvToolArgumentsObject 把工具参数 JSON 文本解析为对象（messages input / gemini args 都要求对象）。
func cvToolArgumentsObject(d cvDir, args string) (map[string]any, error) {
	if !json.Valid([]byte(args)) {
		return nil, d.toolArgsInvalid("tool call arguments are not valid JSON")
	}
	v, ok := cvDecodeJSON(args)
	if !ok {
		return nil, d.toolArgsInvalid("tool call arguments are not valid JSON")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, d.toolArgsInvalid("tool call arguments must be a JSON object")
	}
	return m, nil
}

// cvValidateMessage 校验规范消息在目标协议下是否自洽（角色与承载字段匹配）。
func cvValidateMessage(d cvDir, m cvMessage) error {
	switch m.Role {
	case "tool":
		if len(m.Calls) > 0 {
			return d.invalidRequest("tool result turn cannot carry tool calls")
		}
		if m.Reasoning != "" {
			return d.reasoningUnsupported("reasoning is only supported on assistant turns")
		}
		if len(m.Images) > 0 {
			return d.mediaUnsupported("tool result media cannot be translated")
		}
		return nil
	case "assistant":
		return nil
	case "user":
		if m.Reasoning != "" {
			return d.reasoningUnsupported("reasoning is only supported on assistant turns")
		}
		if len(m.Calls) > 0 {
			return d.invalidRequest("tool calls are only supported on assistant turns")
		}
		return nil
	default:
		return d.invalidRequest("unsupported message role")
	}
}

// cvMessageEmpty 报告消息是否没有任何可见/工具/图片内容（空 assistant 轮次需保留占位文本）。
func cvMessageEmpty(m cvMessage) bool {
	return m.Text == "" && m.Reasoning == "" && len(m.Calls) == 0 && len(m.Images) == 0
}

// cvTurnText 返回目标体里的文本：空 assistant 轮次用单空格占位（FR-PROTO-015 不丢轮次）。
func cvTurnText(m cvMessage) string {
	if m.Text != "" {
		return m.Text
	}
	if m.Role == "assistant" && cvMessageEmpty(m) {
		return " "
	}
	return ""
}

// cvIDState 跟踪工具调用 ID 与结果配对（FR-PROTO-015"缺少调用 ID 时按协议生成稳定 ID"）。
type cvIDState struct {
	seq     int
	used    map[string]bool
	pending []string
	names   map[string]string
}

func newCVIDState() *cvIDState {
	return &cvIDState{used: map[string]bool{}, names: map[string]string{}}
}

// gen 生成未占用的稳定 ID（call_1、call_2…，与显式 ID 冲突时顺延）。
func (s *cvIDState) gen() string {
	for {
		s.seq++
		id := fmt.Sprintf("call_%d", s.seq)
		if !s.used[id] {
			s.used[id] = true
			return id
		}
	}
}

// addCall 记录一次工具调用并返回最终 ID；显式 ID 为空时生成稳定 ID。
func (s *cvIDState) addCall(id, name string) string {
	if id == "" {
		id = s.gen()
	} else {
		s.used[id] = true
	}
	s.pending = append(s.pending, id)
	if name != "" {
		s.names[id] = name
	}
	return id
}

// consumeID 从待配对队列移除指定 ID（不存在时静默，允许截断的历史）。
func (s *cvIDState) consumeID(id string) {
	for i, p := range s.pending {
		if p == id {
			s.pending = append(s.pending[:i], s.pending[i+1:]...)
			return
		}
	}
}

// consumeName 按函数名配对最早的未消费调用 ID；没有匹配返回 ""。
func (s *cvIDState) consumeName(name string) string {
	for i, p := range s.pending {
		if s.names[p] == name {
			id := p
			s.pending = append(s.pending[:i], s.pending[i+1:]...)
			return id
		}
	}
	return ""
}

// consumeOldest 取出最早未消费的调用 ID；没有返回 ""。
func (s *cvIDState) consumeOldest() string {
	if len(s.pending) == 0 {
		return ""
	}
	id := s.pending[0]
	s.pending = s.pending[1:]
	return id
}

// resolveResultID 解析工具结果引用的调用 ID：显式 ID 优先，其次配对最早的未消费调用，
// 都没有时生成稳定 ID（结果处引用该 ID，保证不丢工具结果）。
func (s *cvIDState) resolveResultID(explicit string) string {
	if explicit != "" {
		s.consumeID(explicit)
		return explicit
	}
	if id := s.consumeOldest(); id != "" {
		return id
	}
	return s.gen()
}

// cvRewriteTopLevel 只改写顶层指定字段的字符串值；其余字节（空白、键序、数字、扩展字段）原样保留。
// 与 RewriteModel 共用 rewrite.go 的扫描/改写辅助，但不触碰嵌套同名字段（请求/响应只回写顶层）。
// 保留开头的 UTF-8 BOM 与空白前缀。
func cvRewriteTopLevel(body []byte, value string, fields ...string) []byte {
	prefix := 0
	if bytes.HasPrefix(body, []byte("\xef\xbb\xbf")) {
		prefix = len("\xef\xbb\xbf")
	}
	start := skipSpace(body, prefix)
	if start >= len(body) || body[start] != '{' {
		return append([]byte(nil), body...)
	}
	end, ok := skipJSONValue(body, start)
	if !ok {
		return append([]byte(nil), body...)
	}
	plan := make(map[string]fieldPlan, len(fields))
	for _, f := range fields {
		plan[f] = fieldPlan{replaceValue: true}
	}
	replacement := string(marshalNoEscape(value))
	rewritten, changed := rewriteObjectFields(body, start, end, plan, replacement)
	if !changed {
		return append([]byte(nil), body...)
	}
	out := make([]byte, 0, len(body)+len(rewritten)-(end-start))
	out = append(out, body[:start]...)
	out = append(out, rewritten...)
	out = append(out, body[end:]...)
	return out
}

// cvUsageNonEmpty 报告用量里是否有任何可输出字段。
func cvUsageNonEmpty(u *cvUsage) bool {
	return u != nil && (u.Input != nil || u.Output != nil || u.CacheRead != nil || u.CacheWrite != nil)
}

// cvSumCounts 求和（只对非 nil 项计）；全部为 nil 时返回 nil（未知不等于 0）。
func cvSumCounts(vals ...*int64) *int64 {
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
