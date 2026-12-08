package protocol

import (
	"encoding/json"
	"fmt"
	"modelharbor/internal/jsonsafe"
	"strings"
	"time"
)

type Stream struct {
	From, To, Model   string
	Response          Response
	CreatedAt         int64
	started, textOpen bool
	callIndex         map[string]int
	outIndex          map[string]int
	nextIndex         int
	stopped           map[int]bool
	Terminal          bool
	closed            bool
	reasoningOpen     bool
	sawContent        bool
	// finishSeen records that the upstream actually reported a terminal reason.
	// Without it the zero value ("stop") would invent a clean ending for a
	// truncated stream.
	finishSeen bool
}

func NewStream(from, to, model string) *Stream {
	return &Stream{From: from, To: to, Model: model, CreatedAt: time.Now().Unix(), Response: Response{ID: "converted", Model: model, Finish: "stop"}, callIndex: map[string]int{}, outIndex: map[string]int{}, stopped: map[int]bool{}}
}
func wire(event string, o any) string {
	b, _ := json.Marshal(o)
	if event != "" {
		return "event: " + event + "\ndata: " + string(b) + "\n\n"
	}
	return "data: " + string(b) + "\n\n"
}
func (s *Stream) start() []string {
	if s.started {
		return nil
	}
	s.started = true
	r := s.Response
	switch s.To {
	case "chat":
		return []string{wire("", Obj{"id": r.ID, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{Obj{"index": 0, "delta": Obj{"role": "assistant"}, "finish_reason": nil}}})}
	case "messages":
		message := Obj{"id": r.ID, "type": "message", "role": "assistant", "model": s.Model, "content": []any{}, "stop_reason": nil}
		// Anthropic clients read usage from message_start; a missing object is a
		// schema violation even though the terminal message_delta has the real
		// counts. Start with zero counters and let message_delta replace them.
		u := usage("messages", r)
		if len(u) == 0 {
			u = Obj{"input_tokens": 0, "output_tokens": 0, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}
		}
		message["usage"] = u
		return []string{wire("message_start", Obj{"type": "message_start", "message": message})}
	case "responses":
		created := Obj{"id": r.ID, "object": "response", "model": s.Model, "created_at": s.CreatedAt, "status": "in_progress", "output": []any{}}
		return []string{
			wire("response.created", Obj{"type": "response.created", "response": created}),
			wire("response.in_progress", Obj{"type": "response.in_progress", "response": Obj{"id": r.ID, "object": "response", "model": s.Model, "created_at": s.CreatedAt, "status": "in_progress", "output": []any{}}}),
		}
	}
	return nil
}
func (s *Stream) text(delta string) []string {
	if delta == "" {
		return nil
	}
	s.sawContent = true
	s.Response.Text += delta
	out := s.start()
	r := s.Response
	switch s.To {
	case "chat":
		out = append(out, wire("", Obj{"id": r.ID, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{Obj{"index": 0, "delta": Obj{"content": delta}, "finish_reason": nil}}}))
	case "messages":
		if !s.textOpen {
			for i := 0; i < s.nextIndex; i++ {
				if !s.stopped[i] {
					s.stopped[i] = true
					out = append(out, wire("content_block_stop", Obj{"type": "content_block_stop", "index": i}))
				}
			}
			s.textOpen = true
			s.outIndex["text"] = s.nextIndex
			s.nextIndex++
			out = append(out, wire("content_block_start", Obj{"type": "content_block_start", "index": s.outIndex["text"], "content_block": Obj{"type": "text", "text": ""}}))
		}
		out = append(out, wire("content_block_delta", Obj{"type": "content_block_delta", "index": s.outIndex["text"], "delta": Obj{"type": "text_delta", "text": delta}}))
	case "responses":
		if !s.textOpen {
			s.textOpen = true
			s.outIndex["text"] = s.nextIndex
			s.nextIndex++
			idx := s.outIndex["text"]
			out = append(out, wire("response.output_item.added", Obj{"type": "response.output_item.added", "output_index": idx, "item": Obj{"id": "msg_" + r.ID, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}}), wire("response.content_part.added", Obj{"type": "response.content_part.added", "item_id": "msg_" + r.ID, "output_index": idx, "content_index": 0, "part": Obj{"type": "output_text", "text": "", "annotations": []any{}}}))
		}
		out = append(out, wire("response.output_text.delta", Obj{"type": "response.output_text.delta", "item_id": "msg_" + r.ID, "output_index": s.outIndex["text"], "content_index": 0, "delta": delta}))
	case "gemini":
		out = append(out, wire("", Obj{"responseId": r.ID, "modelVersion": s.Model, "candidates": []any{Obj{"index": 0, "content": Obj{"role": "model", "parts": []any{Obj{"text": delta}}}}}}))
	}
	return out
}
func (s *Stream) call(key, id, name, delta string) ([]string, error) {
	s.sawContent = true
	idx, exists := s.callIndex[key]
	if !exists {
		if name == "" {
			return nil, fmt.Errorf("tool name missing before arguments")
		}
		if id == "" {
			id = fmt.Sprintf("call_%d", len(s.Response.Calls))
		}
		idx = len(s.Response.Calls)
		s.callIndex[key] = idx
		s.Response.Calls = append(s.Response.Calls, ToolCall{ID: id, Name: name})
		s.outIndex[key] = s.nextIndex
		s.nextIndex++
	}
	c := &s.Response.Calls[idx]
	if id != "" && c.ID != id {
		return nil, fmt.Errorf("tool identity changed")
	}
	if name != "" && c.Name != name {
		return nil, fmt.Errorf("tool name changed")
	}
	c.Arguments += delta
	out := s.start()
	switch s.To {
	case "chat":
		f := Obj{"arguments": delta}
		call := Obj{"index": idx, "function": f}
		if !exists {
			call["id"] = c.ID
			call["type"] = "function"
			f["name"] = c.Name
		}
		out = append(out, wire("", Obj{"id": s.Response.ID, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{Obj{"index": 0, "delta": Obj{"tool_calls": []any{call}}, "finish_reason": nil}}}))
	case "messages":
		if exists && s.stopped[s.outIndex[key]] {
			return nil, fmt.Errorf("interleaved tool arguments cannot be represented by Messages")
		}
		if !exists {
			for i := 0; i < s.outIndex[key]; i++ {
				if !s.stopped[i] {
					s.stopped[i] = true
					out = append(out, wire("content_block_stop", Obj{"type": "content_block_stop", "index": i}))
				}
			}
			s.textOpen = false
			out = append(out, wire("content_block_start", Obj{"type": "content_block_start", "index": s.outIndex[key], "content_block": Obj{"type": "tool_use", "id": c.ID, "name": c.Name, "input": Obj{}}}))
		}
		if delta != "" {
			out = append(out, wire("content_block_delta", Obj{"type": "content_block_delta", "index": s.outIndex[key], "delta": Obj{"type": "input_json_delta", "partial_json": delta}}))
		}
	case "responses":
		if !exists {
			out = append(out, wire("response.output_item.added", Obj{"type": "response.output_item.added", "output_index": s.outIndex[key], "item": Obj{"id": "fc_" + c.ID, "type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": "", "status": "in_progress"}}))
		}
		if delta != "" {
			out = append(out, wire("response.function_call_arguments.delta", Obj{"type": "response.function_call_arguments.delta", "item_id": "fc_" + c.ID, "output_index": s.outIndex[key], "delta": delta}))
		}
	}
	return out, nil
}
func (s *Stream) takeUsage(p string, o Obj) {
	u := object(o["usage"])
	r := &s.Response
	set := func(to **int64, v *int64) {
		if v != nil {
			*to = v
		}
	}
	switch p {
	case "chat", "responses":
		input, out, details := "input_tokens", "output_tokens", "input_tokens_details"
		if p == "chat" {
			input, out, details = "prompt_tokens", "completion_tokens", "prompt_tokens_details"
		}
		n := count(u, input)
		read := count(object(u[details]), "cached_tokens")
		if n != nil {
			if read != nil && *read <= *n {
				v := *n - *read
				n = &v
			}
			set(&r.Input, n)
		}
		set(&r.Read, read)
		set(&r.Output, count(u, out))
	case "messages":
		set(&r.Input, count(u, "input_tokens"))
		set(&r.Output, count(u, "output_tokens"))
		set(&r.Read, count(u, "cache_read_input_tokens"))
		set(&r.Write, cacheCreation(u))
	case "gemini":
		u = object(o["usageMetadata"])
		n := count(u, "promptTokenCount")
		read := count(u, "cachedContentTokenCount")
		if n != nil {
			if read != nil && *read <= *n {
				v := *n - *read
				n = &v
			}
			set(&r.Input, n)
		}
		set(&r.Read, read)
		out := count(u, "candidatesTokenCount")
		if thoughts := count(u, "thoughtsTokenCount"); thoughts != nil {
			if out == nil {
				out = thoughts
			} else {
				v := *out + *thoughts
				out = &v
			}
		}
		set(&r.Output, out)
	}
}
func (s *Stream) Push(data, event string) ([]string, error) {
	if s.closed {
		return nil, fmt.Errorf("stream already ended")
	}
	if data == "[DONE]" {
		if s.From != "chat" {
			return nil, fmt.Errorf("unexpected terminal")
		}
		s.Terminal = true
		return nil, nil
	}
	var o Obj
	if jsonsafe.Unmarshal([]byte(data), &o) != nil || o == nil {
		return nil, fmt.Errorf("invalid SSE JSON")
	}
	typ := str(o["type"])
	if typ == "" {
		typ = event
	}
	if o["error"] != nil || typ == "error" || typ == "response.failed" {
		return nil, fmt.Errorf("upstream stream error")
	}
	out := []string{}
	switch s.From {
	case "chat":
		if id := str(o["id"]); id != "" && !s.started {
			s.Response.ID = id
		}
		s.takeUsage("chat", o)
		for _, v := range list(o["choices"]) {
			c := object(v)
			if number(c["index"]) != 0 {
				return nil, fmt.Errorf("multiple choices cannot be translated")
			}
			d := object(c["delta"])
			if str(d["refusal"]) != "" || d["reasoning_signature"] != nil {
				return nil, fmt.Errorf("signed reasoning/refusal cannot be translated")
			}
			if v := d["reasoning_content"]; v != nil {
				delta, ok := v.(string)
				if !ok {
					return nil, fmt.Errorf("invalid reasoning delta")
				}
				chunks, err := s.reasoning(delta)
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			}
			out = append(out, s.text(str(d["content"]))...)
			for _, v := range list(d["tool_calls"]) {
				t := object(v)
				f := object(t["function"])
				chunks, err := s.call(fmt.Sprintf("call:%d", int(number(t["index"]))), str(t["id"]), str(f["name"]), str(f["arguments"]))
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			}
			if finish := str(c["finish_reason"]); finish != "" {
				s.Response.Finish = finish
				s.finishSeen = true
			}
		}
	case "messages":
		if typ == "message_start" {
			m := object(o["message"])
			if id := str(m["id"]); id != "" {
				s.Response.ID = id
			}
			s.takeUsage("messages", m)
		}
		key := fmt.Sprintf("block:%d", int(number(o["index"])))
		switch typ {
		case "content_block_start":
			c := object(o["content_block"])
			switch str(c["type"]) {
			case "thinking":
				if c["signature"] != nil {
					return nil, fmt.Errorf("signed reasoning requires native protocol")
				}
				thinking, ok := c["thinking"].(string)
				if !ok {
					return nil, fmt.Errorf("invalid thinking block")
				}
				chunks, err := s.reasoning(thinking)
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			case "text":
				out = append(out, s.text(str(c["text"]))...)
			case "tool_use":
				chunks, err := s.call(key, str(c["id"]), str(c["name"]), "")
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			default:
				return nil, fmt.Errorf("unsupported streamed content")
			}
		case "content_block_delta":
			d := object(o["delta"])
			switch str(d["type"]) {
			case "thinking_delta":
				thinking, ok := d["thinking"].(string)
				if !ok {
					return nil, fmt.Errorf("invalid thinking delta")
				}
				chunks, err := s.reasoning(thinking)
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			case "signature_delta":
				return nil, fmt.Errorf("signed reasoning requires native protocol")
			case "text_delta":
				out = append(out, s.text(str(d["text"]))...)
			case "input_json_delta":
				chunks, err := s.call(key, "", "", str(d["partial_json"]))
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			default:
				return nil, fmt.Errorf("unsupported content delta")
			}
		case "message_delta":
			s.takeUsage("messages", o)
			switch stop := str(object(o["delta"])["stop_reason"]); stop {
			case "":
				// Usage-only message_delta without a stop reason.
			case "end_turn", "stop_sequence":
				s.Response.Finish, s.finishSeen = "stop", true
			case "tool_use":
				s.Response.Finish, s.finishSeen = "tool_calls", true
			case "max_tokens":
				s.Response.Finish, s.finishSeen = "length", true
			case "refusal":
				s.Response.Finish, s.finishSeen = "content_filter", true
			default:
				return nil, fmt.Errorf("unsupported stop reason %q", stop)
			}
		case "message_stop":
			s.Terminal = true
		}
	case "responses":
		if typ == "response.created" {
			if id := str(object(o["response"])["id"]); id != "" {
				s.Response.ID = id
			}
		}
		key := fmt.Sprintf("item:%d", int(number(o["output_index"])))
		switch typ {
		case "response.output_text.delta":
			out = append(out, s.text(str(o["delta"]))...)
		case "response.output_item.added":
			item := object(o["item"])
			switch str(item["type"]) {
			case "function_call":
				chunks, err := s.call(key, str(item["call_id"]), str(item["name"]), str(item["arguments"]))
				if err != nil {
					return nil, err
				}
				out = append(out, chunks...)
			case "reasoning":
				if _, err := plainReasoningItem(item); err != nil {
					return nil, err
				}
			case "message":
			default:
				return nil, fmt.Errorf("unsupported response output")
			}
		case "response.function_call_arguments.delta":
			chunks, err := s.call(key, "", "", str(o["delta"]))
			if err != nil {
				return nil, err
			}
			out = append(out, chunks...)
		case "response.reasoning_summary_text.delta":
			delta, ok := o["delta"].(string)
			if !ok {
				return nil, fmt.Errorf("invalid reasoning summary delta")
			}
			chunks, err := s.reasoning(delta)
			if err != nil {
				return nil, err
			}
			out = append(out, chunks...)
		case "response.refusal.delta":
			return nil, fmt.Errorf("unsupported streamed response content")
		case "response.completed", "response.incomplete":
			final, err := DecodeResponse("responses", object(o["response"]))
			if err != nil {
				return nil, err
			}
			s.takeUsage("responses", object(o["response"]))
			s.Response.Finish = final.Finish
			s.finishSeen = true
			if !strings.HasPrefix(final.Reasoning, s.Response.Reasoning) {
				return nil, fmt.Errorf("stream final reasoning disagrees")
			}
			chunks, reasonErr := s.reasoning(strings.TrimPrefix(final.Reasoning, s.Response.Reasoning))
			if reasonErr != nil {
				return nil, reasonErr
			}
			out = append(out, chunks...)
			if !strings.HasPrefix(final.Text, s.Response.Text) {
				return nil, fmt.Errorf("stream final text disagrees")
			}
			out = append(out, s.text(strings.TrimPrefix(final.Text, s.Response.Text))...)
			if len(final.Calls) != len(s.Response.Calls) {
				return nil, fmt.Errorf("stream tool count disagrees")
			}
			for i, c := range final.Calls {
				if c.ID != s.Response.Calls[i].ID || c.Arguments != s.Response.Calls[i].Arguments {
					return nil, fmt.Errorf("stream tool arguments disagree")
				}
			}
			s.Terminal = true
		}
	case "gemini":
		if id := str(o["responseId"]); id != "" && !s.started {
			s.Response.ID = id
		}
		s.takeUsage("gemini", o)
		candidates := list(o["candidates"])
		if len(candidates) > 1 {
			return nil, fmt.Errorf("multiple candidates cannot be translated")
		}
		if len(candidates) > 0 {
			c := object(candidates[0])
			for i, v := range list(object(c["content"])["parts"]) {
				part := object(v)
				if part["thought"] == true {
					return nil, fmt.Errorf("reasoning cannot be translated")
				}
				if part["text"] != nil {
					out = append(out, s.text(str(part["text"]))...)
				} else if f := object(part["functionCall"]); len(f) > 0 {
					chunks, err := s.call(fmt.Sprintf("gemini:%d:%d", len(s.Response.Calls), i), str(f["id"]), str(f["name"]), raw(f["args"]))
					if err != nil {
						return nil, err
					}
					out = append(out, chunks...)
				} else {
					return nil, fmt.Errorf("unsupported Gemini part")
				}
			}
			if finish := str(c["finishReason"]); finish != "" {
				switch finish {
				case "FINISH_REASON_UNSPECIFIED":
					// UNSPECIFIED is the proto default: Gemini sends it before the
					// real finish reason, and the native relay tolerates it. Setting
					// Terminal here ended a converted stream early.
				case "STOP":
					s.finishSeen = true
				case "MAX_TOKENS":
					s.Response.Finish, s.finishSeen = "length", true
				case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
					s.Response.Finish, s.finishSeen = "content_filter", true
				default:
					return nil, fmt.Errorf("blocked Gemini stream")
				}
				if finish != "FINISH_REASON_UNSPECIFIED" {
					s.Terminal = true
				}
			}
		}
	default:
		return nil, fmt.Errorf("unsupported upstream stream")
	}
	return out, nil
}
func (s *Stream) End() ([]string, error) {
	if !s.Terminal {
		return nil, fmt.Errorf("incomplete upstream stream")
	}
	// Terminal transport framing is not a terminal outcome: the upstream must
	// have named a finish reason, or the zero value would report "stop".
	if !s.finishSeen {
		return nil, fmt.Errorf("upstream stream ended without a finish reason")
	}
	// A terminal frame without any content, tool call, reasoning or usage means
	// the upstream produced nothing usable; reporting success would hide an
	// empty answer behind a valid-looking finish. A provider-side content filter
	// is the exception: it legitimately ends the stream before any text, and the
	// finish reason must reach the client instead of becoming a transport error
	// (which also cooled the channel down for 15 seconds).
	if !s.sawContent && !(s.finishSeen && s.Response.Finish == "content_filter") {
		return nil, fmt.Errorf("upstream stream produced no content")
	}
	if s.closed {
		return nil, fmt.Errorf("already closed")
	}
	s.closed = true
	for _, c := range s.Response.Calls {
		if !json.Valid([]byte(c.Arguments)) {
			return nil, fmt.Errorf("invalid streamed function arguments")
		}
	}
	if len(s.Response.Calls) > 0 && s.Response.Finish == "stop" {
		s.Response.Finish = "tool_calls"
	}
	if s.Response.Finish != "stop" && s.Response.Finish != "length" && s.Response.Finish != "tool_calls" && s.Response.Finish != "content_filter" {
		return nil, fmt.Errorf("finish reason cannot be translated")
	}
	out := s.start()
	r := s.Response
	r.Model = s.Model
	// The terminal frame reuses EncodeResponse so streamed and one-shot
	// conversions apply exactly the same rules, including folding cache creation
	// tokens into the target input count instead of failing after the body.
	final, err := EncodeResponse(s.To, r)
	if err != nil {
		return nil, err
	}
	switch s.To {
	case "chat":
		out = append(out, wire("", Obj{"id": r.ID, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{Obj{"index": 0, "delta": Obj{}, "finish_reason": r.Finish}}}))
		if u := usage("chat", r); len(u) > 0 {
			out = append(out, wire("", Obj{"id": r.ID, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{}, "usage": u}))
		}
		out = append(out, "data: [DONE]\n\n")
	case "messages":
		for i := 0; i < s.nextIndex; i++ {
			if !s.stopped[i] {
				out = append(out, wire("content_block_stop", Obj{"type": "content_block_stop", "index": i}))
			}
		}
		delta := Obj{"type": "message_delta", "delta": Obj{"stop_reason": final["stop_reason"], "stop_sequence": nil}}
		if u := usage("messages", r); len(u) > 0 {
			delta["usage"] = u
		}
		out = append(out, wire("message_delta", delta), wire("message_stop", Obj{"type": "message_stop"}))
	case "responses":
		if s.textOpen {
			idx := s.outIndex["text"]
			part := Obj{"type": "output_text", "text": r.Text, "annotations": []any{}}
			item := Obj{"id": "msg_" + r.ID, "type": "message", "role": "assistant", "status": "completed", "content": []any{part}}
			out = append(out, wire("response.output_text.done", Obj{"type": "response.output_text.done", "item_id": "msg_" + r.ID, "output_index": idx, "content_index": 0, "text": r.Text}), wire("response.content_part.done", Obj{"type": "response.content_part.done", "item_id": "msg_" + r.ID, "output_index": idx, "content_index": 0, "part": part}), wire("response.output_item.done", Obj{"type": "response.output_item.done", "output_index": idx, "item": item}))
		}
		ordered := make([]any, s.nextIndex)
		if s.reasoningOpen {
			idx := s.outIndex["reasoning"]
			item := reasoningItem(r.Reasoning)
			item["id"] = "rs_" + r.ID
			ordered[idx] = item
			part := Obj{"type": "summary_text", "text": r.Reasoning}
			out = append(out, wire("response.reasoning_summary_text.done", Obj{"type": "response.reasoning_summary_text.done", "item_id": "rs_" + r.ID, "output_index": idx, "summary_index": 0, "text": r.Reasoning}), wire("response.reasoning_summary_part.done", Obj{"type": "response.reasoning_summary_part.done", "item_id": "rs_" + r.ID, "output_index": idx, "summary_index": 0, "part": part}), wire("response.output_item.done", Obj{"type": "response.output_item.done", "output_index": idx, "item": item}))
		}
		if s.textOpen {
			ordered[s.outIndex["text"]] = Obj{"id": "msg_" + r.ID, "type": "message", "role": "assistant", "status": "completed", "content": []any{Obj{"type": "output_text", "text": r.Text, "annotations": []any{}}}}
		}
		for i := range r.Calls {
			key := ""
			for k, index := range s.callIndex {
				if index == i {
					key = k
					break
				}
			}
			c := r.Calls[i]
			idx := s.outIndex[key]
			item := Obj{"id": "fc_" + c.ID, "type": "function_call", "status": "completed", "call_id": c.ID, "name": c.Name, "arguments": c.Arguments}
			ordered[idx] = item
			out = append(out, wire("response.function_call_arguments.done", Obj{"type": "response.function_call_arguments.done", "item_id": "fc_" + c.ID, "output_index": idx, "arguments": c.Arguments}), wire("response.output_item.done", Obj{"type": "response.output_item.done", "output_index": idx, "item": item}))
		}
		final["output"] = ordered
		final["created_at"] = s.CreatedAt
		typ := "response.completed"
		if r.Finish == "length" || r.Finish == "content_filter" {
			// Responses has no content_filter status; "completed" would hide a
			// blocked answer, so the closest truthful state is incomplete.
			typ = "response.incomplete"
		}
		out = append(out, wire(typ, Obj{"type": typ, "response": final}))
	case "gemini":
		// Text was already sent in deltas. Only tools, finish reason and usage remain.
		if len(r.Calls) == 0 {
			object(list(final["candidates"])[0])["content"] = Obj{"role": "model", "parts": []any{}}
		} else {
			parts := []any{}
			for _, p := range list(object(object(list(final["candidates"])[0])["content"])["parts"]) {
				if object(p)["functionCall"] != nil {
					parts = append(parts, p)
				}
			}
			object(list(final["candidates"])[0])["content"] = Obj{"role": "model", "parts": parts}
		}
		out = append(out, wire("", final))
	}
	return out, nil
}
