package protocol

import "encoding/json"

// RewriteModel 把响应/请求体里的公开模型名改写为下游看到的模型名（FR-PROTO-008）。
//
// 覆盖范围（非流式 + 流式事件共用同一实现）：
//   - chat / messages：顶层 model；messages 流式的 model 在 message.model 里
//     （message_start 事件），同样回写，否则会把上游真实模型名泄漏给客户端；
//   - responses：顶层 model 与 modelVersion；流式事件的 response.model /
//     response.modelVersion 也回写（response.created / response.completed）；
//   - gemini：没有 model 字段（模型名在路径里），原样返回。
//
// 只替换字符串值，其余字节原样保留（不重新序列化整个体）：上游的字段顺序、
// 数字精度、扩展字段都不会被本地 JSON 编码器改写，也满足 FR-PROTO-010 的
// "模型替换不修改原始副本"——被改写的是调用方传入的副本。
//
// 无法解析（非 JSON 对象、畸形 JSON、空公开名）时原样返回，绝不 panic：
// 中继阶段宁可上游模型名漏出，也不能因为改写失败而截断已生成的响应。
func RewriteModel(kind Kind, body []byte, publicModel string) []byte {
	if publicModel == "" {
		return body
	}
	plan := rewriteModelPlan(kind)
	if len(plan) == 0 {
		return body
	}
	start := skipSpace(body, 0)
	if start >= len(body) || body[start] != '{' {
		return body
	}
	end, ok := skipJSONValue(body, start)
	if !ok {
		return body
	}
	replacement := string(marshalNoEscape(publicModel))
	rewritten, changed := rewriteObjectFields(body, start, end, plan, replacement)
	if !changed {
		return body
	}
	out := make([]byte, 0, len(body))
	out = append(out, body[:start]...)
	out = append(out, rewritten...)
	out = append(out, body[end:]...)
	return out
}

// fieldPlan 描述一个字段的改写方式：要么替换它自己的字符串值，要么进入它的
// 对象值里替换指定子字段（只允许一层，够覆盖 message.model / response.model）。
type fieldPlan struct {
	replaceValue bool
	children     map[string]bool
}

// rewriteModelPlan 返回各协议需要回写的字段。
func rewriteModelPlan(kind Kind) map[string]fieldPlan {
	switch kind {
	case KindChat:
		return map[string]fieldPlan{"model": {replaceValue: true}}
	case KindMessages:
		return map[string]fieldPlan{
			"model": {replaceValue: true},
			// FR-PROTO-008：messages 流式 message_start 的 message.model。
			"message": {children: map[string]bool{"model": true}},
		}
	case KindResponses:
		return map[string]fieldPlan{
			"model":        {replaceValue: true},
			"modelVersion": {replaceValue: true},
			// FR-PROTO-008：responses 流式事件的 response.model / modelVersion。
			"response": {children: map[string]bool{"model": true, "modelVersion": true}},
		}
	default:
		return nil
	}
}

// rewriteObjectFields 在 [start,end) 这个对象区间内按 plan 改写字符串值，
// 返回该对象的新字节（不含区间外的内容）与是否发生过替换。
func rewriteObjectFields(body []byte, start, end int, plan map[string]fieldPlan, replacement string) ([]byte, bool) {
	out := make([]byte, 0, end-start)
	last := start
	changed := false
	i := start + 1
	for {
		i = skipSpace(body, i)
		if i >= end {
			return body[start:end], false
		}
		if body[i] == '}' {
			break
		}
		key, next, ok := readJSONString(body, i)
		if !ok {
			return body[start:end], false
		}
		i = skipSpace(body, next)
		if i >= end || body[i] != ':' {
			return body[start:end], false
		}
		i = skipSpace(body, i+1)
		valueStart := i
		valueEnd, ok := skipJSONValue(body, valueStart)
		if !ok || valueEnd > end {
			return body[start:end], false
		}
		if p, hit := plan[key]; hit {
			if p.replaceValue && valueEnd > valueStart && body[valueStart] == '"' {
				if current := string(body[valueStart:valueEnd]); current != replacement {
					out = append(out, body[last:valueStart]...)
					out = append(out, replacement...)
					last = valueEnd
					changed = true
				}
			}
			if len(p.children) > 0 && body[valueStart] == '{' {
				childPlan := make(map[string]fieldPlan, len(p.children))
				for child := range p.children {
					childPlan[child] = fieldPlan{replaceValue: true}
				}
				if childOut, childChanged := rewriteObjectFields(body, valueStart, valueEnd, childPlan, replacement); childChanged {
					out = append(out, body[last:valueStart]...)
					out = append(out, childOut...)
					last = valueEnd
					changed = true
				}
			}
		}
		i = skipSpace(body, valueEnd)
		if i < end && body[i] == ',' {
			i++
			continue
		}
		if i < end && body[i] == '}' {
			break
		}
		return body[start:end], false
	}
	if !changed {
		return body[start:end], false
	}
	return append(out, body[last:end]...), true
}

func skipSpace(body []byte, i int) int {
	for i < len(body) {
		switch body[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// readJSONString 读取一个 JSON 字符串并返回解码后的值。
func readJSONString(body []byte, i int) (string, int, bool) {
	end, ok := skipJSONStringEnd(body, i)
	if !ok {
		return "", 0, false
	}
	var s string
	if err := json.Unmarshal(body[i:end], &s); err != nil {
		return "", 0, false
	}
	return s, end, true
}

// skipJSONStringEnd 返回字符串字面量结束后的下标；转义序列按字节跳过。
func skipJSONStringEnd(body []byte, i int) (int, bool) {
	if i >= len(body) || body[i] != '"' {
		return 0, false
	}
	for j := i + 1; j < len(body); j++ {
		switch body[j] {
		case '\\':
			j++ // 跳过被转义的那个字节（\" 与 \\ 都只需跳一个）
		case '"':
			return j + 1, true
		}
	}
	return 0, false
}

// skipJSONValue 返回一个 JSON 值结束后的下标，忽略字符串里的括号与逗号。
func skipJSONValue(body []byte, i int) (int, bool) {
	if i >= len(body) {
		return 0, false
	}
	switch body[i] {
	case '"':
		return skipJSONStringEnd(body, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(body); j++ {
			switch body[j] {
			case '"':
				end, ok := skipJSONStringEnd(body, j)
				if !ok {
					return 0, false
				}
				j = end - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1, true
				}
			}
		}
		return 0, false
	default:
		j := i
		for j < len(body) && !isJSONValueTerminator(body[j]) {
			j++
		}
		if j == i {
			return 0, false
		}
		return j, true
	}
}

func isJSONValueTerminator(c byte) bool {
	switch c {
	case ',', '}', ']', ' ', '\t', '\n', '\r':
		return true
	default:
		return false
	}
}
