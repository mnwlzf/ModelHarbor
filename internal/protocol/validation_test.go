package protocol

import (
	"errors"
	"strings"
	"testing"
)

func assertValidationCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("想要 %s 错误，实际通过", code)
	}
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("错误类型 = %T，想要 *ValidationError", err)
	}
	if verr.Code != code {
		t.Errorf("错误码 = %q，想要 %q（消息 %q）", verr.Code, code, verr.Message)
	}
	if strings.TrimSpace(verr.Message) == "" {
		t.Errorf("校验错误必须带可读文案")
	}
}

func TestParseRequest(t *testing.T) {
	body := []byte(`{"model":"gpt-public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	info, err := ParseRequest(KindChat, body)
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if info.Kind != KindChat || info.Model != "gpt-public" || !info.Stream {
		t.Errorf("info = %+v", info)
	}
	if string(info.Body) != string(body) {
		t.Errorf("Body 必须原样保留")
	}

	// 未给 stream 时默认非流式。
	info, err = ParseRequest(KindMessages, []byte(`{"model":"claude-x","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if info.Stream || info.Model != "claude-x" {
		t.Errorf("info = %+v", info)
	}

	// 模型名两侧空白按空白处理（调用方按 model 选路）。
	info, err = ParseRequest(KindResponses, []byte(`{"model":"  resp-model  ","input":"hi"}`))
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if info.Model != "resp-model" {
		t.Errorf("Model = %q", info.Model)
	}

	// gemini：模型名在路径里，这里留空。
	info, err = ParseRequest(KindGemini, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatalf("ParseRequest gemini: %v", err)
	}
	if info.Model != "" || info.Stream {
		t.Errorf("gemini ParseRequest 不应猜模型/流式: %+v", info)
	}
}

func TestParseRequestRejectsBadBody(t *testing.T) {
	for _, body := range []string{`{"model":`, `[]`, `"text"`, `null`, ``} {
		_, err := ParseRequest(KindChat, []byte(body))
		assertValidationCode(t, err, CodeInvalidJSON)
	}
	// 合法 JSON 但字段类型非法：是请求结构问题，不是 JSON 语法问题。
	for _, body := range []string{`{"stream":"true"}`, `{"model":123}`} {
		_, err := ParseRequest(KindChat, []byte(body))
		assertValidationCode(t, err, CodeInvalidRequest)
	}
}

func TestValidateChat(t *testing.T) {
	valid := []string{
		`{"messages":[{"role":"user","content":"hi"}]}`,
		`{"messages":[{"role":"assistant","content":null,"tool_calls":[]}]}`,
		`{"messages":[{"role":"system","content":[{"type":"text","text":"x"}]},{"role":"user","content":"hi"}]}`,
		`{"messages":[{"role":"tool","content":"result","tool_call_id":"c1"}]}`,
	}
	for _, body := range valid {
		if err := Validate(KindChat, []byte(body)); err != nil {
			t.Errorf("Validate(%s) = %v，想要通过", body, err)
		}
	}

	invalid := []struct {
		body string
		code string
	}{
		{`{}`, CodeInvalidRequest},                                            // 缺 messages
		{`{"messages":[]}`, CodeInvalidRequest},                               // 空数组
		{`{"messages":{}}`, CodeInvalidRequest},                               // 不是数组
		{`{"messages":["hi"]}`, CodeInvalidRequest},                           // 元素不是对象
		{`{"messages":[{"role":"robot","content":"x"}]}`, CodeInvalidRequest}, // role 非法
		{`{"messages":[{"content":"x"}]}`, CodeInvalidRequest},                // role 缺失
		{`{"messages":[{"role":"user","content":{}}]}`, CodeInvalidRequest},   // content 形状非法
		{`{"messages":[{"role":"user","content":42}]}`, CodeInvalidRequest},
		{`[]`, CodeInvalidJSON},
		{`not json`, CodeInvalidJSON},
	}
	for _, c := range invalid {
		err := Validate(KindChat, []byte(c.body))
		assertValidationCode(t, err, c.code)
	}
}

func TestValidateMessages(t *testing.T) {
	valid := []string{
		`{"messages":[{"role":"user","content":"hi"}]}`,
		`{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]},{"role":"assistant","content":[{"type":"text","text":"yo"}]}]}`,
	}
	for _, body := range valid {
		if err := Validate(KindMessages, []byte(body)); err != nil {
			t.Errorf("Validate(%s) = %v，想要通过", body, err)
		}
	}

	invalid := []struct {
		body string
		code string
	}{
		{`{}`, CodeInvalidRequest},
		{`{"messages":[]}`, CodeInvalidRequest},
		{`{"messages":[{"role":"user"}]}`, CodeInvalidRequest},                 // content 缺失
		{`{"messages":[{"role":"system","content":"x"}]}`, CodeInvalidRequest}, // messages 里不允许 system
		{`{"messages":[{"role":"user","content":42}]}`, CodeInvalidRequest},
		{`{"messages":[{"role":"user","content":{"type":"text"}}]}`, CodeInvalidRequest}, // content 不能是对象
		{`{"messages":[{"role":"user","content":null}]}`, CodeInvalidRequest},            // Anthropic 不接受 null
	}
	for _, c := range invalid {
		err := Validate(KindMessages, []byte(c.body))
		assertValidationCode(t, err, c.code)
	}
}

func TestValidateResponses(t *testing.T) {
	valid := []string{
		`{"input":"hello"}`,
		`{"input":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
	}
	for _, body := range valid {
		if err := Validate(KindResponses, []byte(body)); err != nil {
			t.Errorf("Validate(%s) = %v，想要通过", body, err)
		}
	}

	invalid := []struct {
		body string
		code string
	}{
		{`{}`, CodeInvalidRequest},
		{`{"input":[]}`, CodeInvalidRequest},
		{`{"input":42}`, CodeInvalidRequest},
		{`{"input":["hi"]}`, CodeInvalidRequest},
		{`[]`, CodeInvalidJSON},
	}
	for _, c := range invalid {
		err := Validate(KindResponses, []byte(c.body))
		assertValidationCode(t, err, c.code)
	}
}

func TestValidateGemini(t *testing.T) {
	valid := []string{
		`{}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
	}
	for _, body := range valid {
		if err := Validate(KindGemini, []byte(body)); err != nil {
			t.Errorf("Validate(%s) = %v，想要通过", body, err)
		}
	}

	invalid := []struct {
		body string
		code string
	}{
		{`{"contents":{}}`, CodeInvalidRequest},
		{`{"contents":[{"parts":{}}]}`, CodeInvalidRequest},
		{`[]`, CodeInvalidJSON},
	}
	for _, c := range invalid {
		err := Validate(KindGemini, []byte(c.body))
		assertValidationCode(t, err, c.code)
	}
}

func TestValidateUnknownKind(t *testing.T) {
	err := Validate(Kind("weird"), []byte(`{}`))
	assertValidationCode(t, err, CodeInvalidRequest)
}
