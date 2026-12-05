package protocol

import "fmt"

func (s *Stream) reasoning(delta string) ([]string, error) {
	if delta == "" {
		return nil, nil
	}
	s.sawContent = true
	if s.To == "gemini" {
		return nil, fmt.Errorf("reasoning conversion to Gemini is not supported")
	}
	// One visible reasoning phase before answer/tool output. Interleaved signed
	// thinking is not flattened into this representation.
	if s.Response.Text != "" || len(s.Response.Calls) > 0 {
		return nil, fmt.Errorf("interleaved reasoning requires native protocol")
	}
	out := s.start()
	if !s.reasoningOpen {
		s.reasoningOpen = true
		if s.To == "messages" || s.To == "responses" {
			s.outIndex["reasoning"] = s.nextIndex
			s.nextIndex++
		}
		idx := s.outIndex["reasoning"]
		switch s.To {
		case "messages":
			out = append(out, wire("content_block_start", Obj{"type": "content_block_start", "index": idx, "content_block": Obj{"type": "thinking", "thinking": ""}}))
		case "responses":
			out = append(out, wire("response.output_item.added", Obj{"type": "response.output_item.added", "output_index": idx, "item": Obj{"id": "rs_" + s.Response.ID, "type": "reasoning", "summary": []any{}}}), wire("response.reasoning_summary_part.added", Obj{"type": "response.reasoning_summary_part.added", "item_id": "rs_" + s.Response.ID, "output_index": idx, "summary_index": 0, "part": Obj{"type": "summary_text", "text": ""}}))
		}
	}
	s.Response.Reasoning += delta
	switch s.To {
	case "chat":
		out = append(out, wire("", Obj{"id": s.Response.ID, "object": "chat.completion.chunk", "model": s.Model, "choices": []any{Obj{"index": 0, "delta": Obj{"reasoning_content": delta}, "finish_reason": nil}}}))
	case "messages":
		if s.stopped[s.outIndex["reasoning"]] {
			return nil, fmt.Errorf("reasoning block already stopped")
		}
		out = append(out, wire("content_block_delta", Obj{"type": "content_block_delta", "index": s.outIndex["reasoning"], "delta": Obj{"type": "thinking_delta", "thinking": delta}}))
	case "responses":
		out = append(out, wire("response.reasoning_summary_text.delta", Obj{"type": "response.reasoning_summary_text.delta", "item_id": "rs_" + s.Response.ID, "output_index": s.outIndex["reasoning"], "summary_index": 0, "delta": delta}))
	}
	return out, nil
}
