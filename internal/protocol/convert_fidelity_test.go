package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// ============================== 错误契约 ==============================

// TestConversionErrorCodeLiterals 锁定 Code 字面量（plan-m3 §2.3 / FR-PROTO-014）：
// 网关/T2 按字面量映射诊断码，常量改名或改值都会在这里失败。
func TestConversionErrorCodeLiterals(t *testing.T) {
	want := map[string]string{
		ConversionCodeMediaUnsupported:          "media_unsupported",
		ConversionCodeReasoningUnsupported:      "reasoning_unsupported",
		ConversionCodeToolArgumentsInvalid:      "tool_arguments_invalid",
		ConversionCodeCacheUsageUnrepresentable: "cache_usage_unrepresentable",
		ConversionCodeTerminalStateUnsupported:  "terminal_state_unsupported",
		ConversionCodeUnsupportedSemantics:      "unsupported_semantics",
		ConversionCodeInvalidRequest:            "invalid_request",
		ConversionCodeInvalidResponse:           "invalid_response",
	}
	for got, literal := range want {
		if got != literal {
			t.Errorf("Code 常量值 = %q，想要字面量 %q", got, literal)
		}
	}
}

func TestConversionErrorAsAndWrap(t *testing.T) {
	ce := &ConversionError{
		Code:   ConversionCodeMediaUnsupported,
		Media:  true,
		From:   KindChat,
		To:     KindGemini,
		Detail: "only inline base64 data URLs can be converted",
	}
	// Error() 含方向、稳定码与诊断说明。
	msg := ce.Error()
	for _, want := range []string{"chat", "gemini", "media_unsupported", "only inline base64 data URLs"} {
		if !strings.Contains(msg, want) {
			t.Errorf("Error() = %q，缺少 %q", msg, want)
		}
	}
	// 直接取、%w 包装后取、以及非 ConversionError 的错误。
	if got, ok := AsConversionError(ce); !ok || got != ce {
		t.Fatalf("AsConversionError 直接取失败：%v %v", got, ok)
	}
	wrapped := fmt.Errorf("gateway: %w", ce)
	got, ok := AsConversionError(wrapped)
	if !ok || got != ce {
		t.Fatalf("AsConversionError 未能穿透 %%w：%v %v", got, ok)
	}
	if _, ok := AsConversionError(errors.New("plain")); ok {
		t.Fatal("普通 error 不应被识别为 ConversionError")
	}
	if _, ok := AsConversionError(nil); ok {
		t.Fatal("nil 不应被识别为 ConversionError")
	}
	// nil 接收者不 panic。
	var nilErr *ConversionError
	if s := nilErr.Error(); s == "" {
		t.Fatal("nil ConversionError.Error() 应返回可读文本")
	}
}

// TestConversionErrorClassificationTable 以真实转换路径逐项核对 Code / Media 分类（FR-PROTO-014）。
func TestConversionErrorClassificationTable(t *testing.T) {
	reqCases := []struct {
		code string
		from Kind
		to   Kind
		body string
	}{
		{ConversionCodeMediaUnsupported, KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}]}`},
		{ConversionCodeReasoningUnsupported, KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"s","signature":"sig"}]}]}`},
		{ConversionCodeToolArgumentsInvalid, KindChat, KindMessages, `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{bad"}}]}]}`},
		{ConversionCodeUnsupportedSemantics, KindResponses, KindChat, `{"model":"m","input":"hi","store":true}`},
		{ConversionCodeInvalidRequest, KindChat, KindMessages, `not-json`},
	}
	for _, c := range reqCases {
		ce := cvTestRequestErr(t, c.from, c.to, c.body)
		if ce.Code != c.code {
			t.Errorf("请求侧 %s→%s: Code=%q，想要 %q", c.from, c.to, ce.Code, c.code)
		}
		if ce.Media != (c.code == ConversionCodeMediaUnsupported) {
			t.Errorf("请求侧 %s: Media=%v，与 Code=%q 不一致", c.code, ce.Media, c.code)
		}
	}
	respCases := []struct {
		code string
		from Kind
		to   Kind
		body string
	}{
		{ConversionCodeMediaUnsupported, KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"audio","audio":{"id":"a1"}}]},"finish_reason":"stop"}]}`},
		{ConversionCodeReasoningUnsupported, KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"s","signature":"sig"}],"stop_reason":"end_turn"}`},
		{ConversionCodeToolArgumentsInvalid, KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{bad"}}]},"finish_reason":"tool_calls"}]}`},
		{ConversionCodeCacheUsageUnrepresentable, KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1,"cache_creation_input_tokens":5}}`},
		{ConversionCodeTerminalStateUnsupported, KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"pause_turn"}`},
		{ConversionCodeUnsupportedSemantics, KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":"stop"}]}`},
		{ConversionCodeInvalidResponse, KindChat, KindMessages, `{"id":"c","model":"u","choices":[]}`},
	}
	for _, c := range respCases {
		ce := cvTestResponseErr(t, c.from, c.to, c.body)
		if ce.Code != c.code {
			t.Errorf("响应侧 %s→%s: Code=%q，想要 %q", c.from, c.to, ce.Code, c.code)
		}
		if ce.Media != (c.code == ConversionCodeMediaUnsupported) {
			t.Errorf("响应侧 %s: Media=%v，与 Code=%q 不一致", c.code, ce.Media, c.code)
		}
	}
}

// TestConversionErrorDetailHasNoUserData 验证 Detail / Error() 不泄漏请求正文、思考正文、
// 工具参数、图片 URL 等用户数据（AGENTS.md 不变量 10 / plan-m3 §2.1）。
func TestConversionErrorDetailHasNoUserData(t *testing.T) {
	const secret = "SUPER_SECRET_TOKEN_9f3a"
	cases := []struct {
		name string
		run  func() error
	}{
		{"签名思考正文", func() error {
			_, err := ConvertRequest(KindMessages, KindChat, []byte(`{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"`+secret+`","signature":"`+secret+`"}]}]}`), "up")
			return err
		}},
		{"非法工具参数正文", func() error {
			_, err := ConvertRequest(KindChat, KindMessages, []byte(`{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{`+secret+`"}}]}]}`), "up")
			return err
		}},
		{"外链图片 URL", func() error {
			_, err := ConvertRequest(KindChat, KindMessages, []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test/`+secret+`.png"}}]}]}`), "up")
			return err
		}},
		{"未知字段的值", func() error {
			_, err := ConvertRequest(KindChat, KindMessages, []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"x_vendor":"`+secret+`"}`), "up")
			return err
		}},
		{"签名思考响应", func() error {
			_, err := ConvertResponse(KindMessages, KindChat, []byte(`{"id":"m","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"`+secret+`","signature":"`+secret+`"}],"stop_reason":"end_turn"}`), "public")
			return err
		}},
		{"加密思考响应", func() error {
			_, err := ConvertResponse(KindResponses, KindChat, []byte(`{"id":"r","model":"u","status":"completed","output":[{"type":"reasoning","encrypted_content":"`+secret+`","summary":[]}]}`), "public")
			return err
		}},
		{"拒绝文本正文", func() error {
			_, err := ConvertResponse(KindChat, KindMessages, []byte(`{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"`+secret+`","refusal":"`+secret+`"},"finish_reason":"stop"}]}`), "public")
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.run()
			ce, ok := AsConversionError(err)
			if !ok {
				t.Fatalf("期望 *ConversionError，得到 %T %v", err, err)
			}
			if strings.Contains(ce.Detail, secret) || strings.Contains(ce.Error(), secret) {
				t.Fatalf("错误信息泄漏了用户数据：Code=%q Detail=%q", ce.Code, ce.Detail)
			}
		})
	}
}

// ============================== 12 方向往返 ==============================

func TestConvertRequestRoundTripAllDirections(t *testing.T) {
	// 源→目标→源，语义（system/多轮/工具闭环/参数/tool_choice）保持等价，不丢轮次与 ID。
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				srcBody := []byte(cvTestCanonicalRequests[from])
				want := cvTestReqView(t, from, srcBody)
				mid, err := ConvertRequest(from, to, srcBody, "up-model")
				if err != nil {
					t.Fatalf("%s→%s 失败: %v", from, to, err)
				}
				back, err := ConvertRequest(to, from, mid, "public-model")
				if err != nil {
					t.Fatalf("%s→%s→%s 回程失败: %v", from, to, from, err)
				}
				got := cvTestReqView(t, from, back)
				cvTestAssertReqViewsEqual(t, string(from)+"→"+string(to)+"→"+string(from), got, want)
				if from != KindGemini {
					m := cvTestJSON(t, back)
					cvTestStr(t, m["model"], "public-model", "回程 model 写回")
				}
			})
		}
	}
}

func TestConvertResponseRoundTripAllDirections(t *testing.T) {
	// 源→目标→源：文本、工具调用、ID、终止原因、usage（非缓存输入 10 / 缓存读取 8 / 输出 3）保持等价。
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				srcBody := []byte(cvTestCanonicalResponses[from])
				want := cvTestRespView(t, from, srcBody)
				mid, err := ConvertResponse(from, to, srcBody, "up-model")
				if err != nil {
					t.Fatalf("%s→%s 失败: %v", from, to, err)
				}
				back, err := ConvertResponse(to, from, mid, "public-model")
				if err != nil {
					t.Fatalf("%s→%s→%s 回程失败: %v", from, to, from, err)
				}
				got := cvTestRespView(t, from, back)
				cvTestAssertRespViewsEqual(t, string(from)+"→"+string(to)+"→"+string(from), got, want)
				m := cvTestJSON(t, back)
				cvTestStr(t, cvTestTargetModel(t, from, m), "public-model", "回程公开模型名")
			})
		}
	}
}

func TestConvertResponseReasoningRoundTrip(t *testing.T) {
	// FR-PROTO-016：明文思考 chat ↔ messages ↔ responses 往返保持。
	bodies := map[Kind]string{
		KindChat:      `{"id":"rid","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"answer","reasoning_content":"because"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
		KindMessages:  `{"id":"rid","type":"message","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"because"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`,
		KindResponses: `{"id":"rid","object":"response","model":"u","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"because"}]},{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],"usage":{"input_tokens":5,"output_tokens":2}}`,
	}
	plain := []Kind{KindChat, KindMessages, KindResponses}
	for _, from := range plain {
		for _, to := range plain {
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				srcBody := []byte(bodies[from])
				want := cvTestRespView(t, from, srcBody)
				if want.Reasoning != "because" || want.Text != "answer" {
					t.Fatalf("测试源构造错误：%+v", want)
				}
				mid, err := ConvertResponse(from, to, srcBody, "up-model")
				if err != nil {
					t.Fatalf("%s→%s 失败: %v", from, to, err)
				}
				back, err := ConvertResponse(to, from, mid, "public-model")
				if err != nil {
					t.Fatalf("%s→%s→%s 回程失败: %v", from, to, from, err)
				}
				got := cvTestRespView(t, from, back)
				cvTestAssertRespViewsEqual(t, string(from)+"→"+string(to)+"→"+string(from), got, want)
			})
		}
	}
}

// ============================== 未知字段 / 元数据边界 ==============================

// TestConvertResponseUnknownNestedFieldsRejected 验证响应侧语义载荷里的未知非空字段
// 不会被悄悄丢弃（FR-PROTO-014）；所有非源协议目标都必须拒绝。
func TestConvertResponseUnknownNestedFieldsRejected(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		body string
	}{
		{"chat message 未知字段", KindChat, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x","x_extra":1},"finish_reason":"stop"}]}`},
		{"messages 块未知字段", KindMessages, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"x","x_extra":1}],"stop_reason":"end_turn"}`},
		{"messages thinking 块 cache_control", KindMessages, `{"id":"m","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"t","cache_control":{"type":"ephemeral"}}],"stop_reason":"end_turn"}`},
		{"responses 输出项未知字段", KindResponses, `{"id":"r","model":"u","status":"completed","output":[{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"x","annotations":[]}],"x_extra":1}]}`},
		{"gemini 部件未知字段", KindGemini, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x","x_extra":1}]},"finishReason":"STOP"}]}`},
		{"gemini 候选未知字段", KindGemini, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP","x_extra":1}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, to := range cvTestKinds {
				if to == c.from {
					continue
				}
				ce := cvTestResponseErr(t, c.from, to, c.body)
				if ce.Code != ConversionCodeUnsupportedSemantics {
					t.Fatalf("%s→%s: Code=%q（%s），想要 unsupported_semantics", c.from, to, ce.Code, ce.Detail)
				}
			}
		})
	}
}

// TestConvertResponseTopLevelMetadataTolerated 记录有意的边界：响应体顶层的协议元数据/请求回显
// （object、created_at、instructions、store、tools、temperature、metadata 等）不参与语义，
// 转换时忽略而不是拒绝——否则真实上游响应几乎都无法转换。语义载荷（output/content/parts）仍严格白名单。
func TestConvertResponseTopLevelMetadataTolerated(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{
			name: "chat 顶层回显与元数据",
			from: KindChat, to: KindMessages,
			body: `{"id":"c","object":"chat.completion","created":1700000000,"model":"u","system_fingerprint":"fp_1","service_tier":"default","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`,
		},
		{
			name: "messages 顶层元数据",
			from: KindMessages, to: KindChat,
			body: `{"id":"m","type":"message","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":2,"output_tokens":1,"service_tier":"standard"}}`,
		},
		{
			name: "responses 顶层回显字段",
			from: KindResponses, to: KindChat,
			body: `{"id":"r","object":"response","created_at":1700000000,"status":"completed","model":"u",
				"output":[{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]}],
				"instructions":null,"max_output_tokens":null,"parallel_tool_calls":true,"previous_response_id":null,
				"reasoning":{"effort":null,"summary":null},"store":false,"temperature":1.0,"text":{"format":{"type":"text"}},
				"tool_choice":"auto","tools":[],"top_p":1.0,"truncation":"disabled","metadata":{},"user":null,"service_tier":"default",
				"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`,
		},
		{
			name: "gemini 顶层元数据与安全评级",
			from: KindGemini, to: KindChat,
			body: `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP","safetyRatings":[{"category":"HARM_CATEGORY_HATE_SPEECH","probability":"NEGLIGIBLE"}],"tokenCount":3,"avgLogprobs":-0.1}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3},"promptFeedback":{"safetyRatings":[]}}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := cvTestConvertResponse(t, c.from, c.to, c.body, "public-model")
			v := cvTestRespView(t, c.to, []byte(cvTestCanon(t, out)))
			if v.Text != "hi" || v.Finish != "stop" {
				t.Fatalf("元数据容错后语义不对：%+v（输出 %s）", v, cvTestCanon(t, out))
			}
		})
	}
}

// ============================== 健壮性：畸形输入不 panic、错误必为 ConversionError ==============================

func TestConversionNeverPanicsOnOddBodies(t *testing.T) {
	requestBodies := map[Kind][]string{
		KindChat: {
			`{}`, `{"model":123}`, `{"messages":null}`, `{"messages":[null]}`, `{"messages":[{}]}`,
			`{"messages":[{"role":"user","content":null}]}`, `{"messages":[{"role":"user","content":[null]}]}`,
			`{"messages":[{"role":"user","content":[{"type":null}]}]}`, `{"messages":[{"role":"assistant","tool_calls":null}]}`,
			`{"messages":[{"role":"assistant","tool_calls":[null]}]}`, `{"messages":[{"role":"tool","tool_call_id":42,"content":"x"}]}`,
			`{"tools":null}`, `{"tools":[null]}`, `{"tools":[{}]}`, `{"tools":[{"type":"function","function":null}]}`,
			`{"tool_choice":42}`, `{"tool_choice":{"type":"function","function":null}}`, `{"stop":42}`, `{"stop":["a",42]}`,
			`{"stream_options":[]}`, `{"messages":[{"role":"user","content":"hi"}],"temperature":null}`,
		},
		KindMessages: {
			`{}`, `{"model":123}`, `{"messages":null}`, `{"messages":[null]}`, `{"messages":[{}]}`,
			`{"messages":[{"role":"user","content":[]}]}`, `{"messages":[{"role":"user","content":[null]}]}`,
			`{"messages":[{"role":"user","content":[{"type":"text"}]}]}`, `{"messages":[{"role":"assistant","content":[{"type":"tool_use"}]}]}`,
			`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":42}]}]}`,
			`{"system":42}`, `{"system":[null]}`, `{"system":[{}]}`, `{"tools":null}`, `{"tools":[null]}`, `{"tools":[{"name":"f","input_schema":null}]}`,
			`{"tool_choice":[]}`, `{"stop_sequences":null}`, `{"max_tokens":null}`,
		},
		KindResponses: {
			`{}`, `{"model":123}`, `{"input":null}`, `{"input":[]}`, `{"input":[null]}`, `{"input":[{}]}`,
			`{"input":[{"role":"user","content":[null]}]}`, `{"input":[{"type":"function_call","arguments":42}]}`,
			`{"input":[{"type":"function_call_output","output":[]}]}`, `{"input":[{"type":"reasoning","summary":42}]}`,
			`{"input":[{"type":"message","content":"x","role":"system"},{"role":"user","content":"hi"}]}`,
			`{"tools":null}`, `{"tools":[null]}`, `{"tools":[{"type":"function","parameters":null}]}`, `{"tool_choice":[]}`,
			`{"store":null}`, `{"instructions":[]}`,
		},
		KindGemini: {
			`{}`, `{"contents":null}`, `{"contents":[]}`, `{"contents":[null]}`, `{"contents":[{}]}`,
			`{"contents":[{"parts":null}]}`, `{"contents":[{"parts":[null]}]}`, `{"contents":[{"parts":[{}]}]}`,
			`{"contents":[{"parts":[{"text":42}]}]}`, `{"contents":[{"parts":[{"functionCall":[]}]}]}`,
			`{"contents":[{"parts":[{"functionResponse":[]}]}]}`, `{"contents":[{"parts":[{"inlineData":[]}]}]}`,
			`{"systemInstruction":[]}`, `{"systemInstruction":{"parts":[null]}}`,
			`{"generationConfig":[]}`, `{"generationConfig":{"temperature":"hot"}}`,
			`{"tools":null}`, `{"tools":[null]}`, `{"tools":[{"functionDeclarations":null}]}`, `{"tools":[{"functionDeclarations":[null]}]}`,
			`{"toolConfig":[]}`, `{"toolConfig":{"functionCallingConfig":{"mode":42}}}`,
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"stream":null}`,
		},
	}
	for from, bodies := range requestBodies {
		for i, body := range bodies {
			for _, to := range cvTestKinds {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("ConvertRequest(%s→%s) 在畸形输入 #%d 上 panic：%v\nbody=%s", from, to, i, r, body)
						}
					}()
					_, err := ConvertRequest(from, to, []byte(body), "up-model")
					if err == nil {
						return
					}
					ce, ok := AsConversionError(err)
					if !ok {
						t.Fatalf("ConvertRequest(%s→%s) 返回非 ConversionError：%T %v\nbody=%s", from, to, err, err, body)
					}
					if ce.From != from || ce.To != to || ce.Code == "" {
						t.Fatalf("ConversionError 字段不完整：%+v", ce)
					}
					if ce.Media != (ce.Code == ConversionCodeMediaUnsupported) {
						t.Fatalf("Media 与 Code 不一致：%+v", ce)
					}
				}()
			}
		}
	}

	responseBodies := map[Kind][]string{
		KindChat: {
			`{}`, `{"choices":null}`, `{"choices":[null]}`, `{"choices":[{}]}`, `{"choices":[{"message":null}]}`,
			`{"choices":[{"message":{"content":null},"finish_reason":"stop"}]}`,
			`{"choices":[{"message":{"content":42},"finish_reason":"stop"}]}`,
			`{"choices":[{"message":{"content":"x","tool_calls":[null]},"finish_reason":"stop"}]}`,
			`{"choices":[{"message":{"role":"assistant","content":"x"},"finish_reason":null}]}`,
			`{"choices":[{"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":[]}`,
			`{"choices":[{"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1e2}}`,
			`{"id":42,"choices":[]}`,
		},
		KindMessages: {
			`{}`, `{"content":null}`, `{"content":{}}`, `{"content":[null]}`, `{"content":[{}]}`,
			`{"content":[{"type":"text"}]}`, `{"content":[{"type":"tool_use"}]}`, `{"content":[{"type":"tool_use","name":"f","input":null}],"stop_reason":"tool_use"}`,
			`{"content":[],"stop_reason":42}`, `{"content":[],"usage":42}`, `{"id":42,"content":[]}`,
		},
		KindResponses: {
			`{}`, `{"status":null}`, `{"status":42}`, `{"status":"completed","output":null}`,
			`{"status":"completed","output":[null]}`, `{"status":"completed","output":[{}]}`,
			`{"status":"completed","output":[{"type":"message","content":[null]}]}`,
			`{"status":"completed","output":[{"type":"function_call","name":42}]}`,
			`{"status":"incomplete","incomplete_details":[]}`,
			`{"status":"completed","output":[],"usage":42}`, `{"id":42,"status":"completed","output":[]}`,
		},
		KindGemini: {
			`{}`, `{"candidates":null}`, `{"candidates":[null]}`, `{"candidates":[{}]}`,
			`{"candidates":[{"content":null,"finishReason":42}]}`,
			`{"candidates":[{"content":{"parts":null},"finishReason":"STOP"}]}`,
			`{"candidates":[{"content":{"parts":[null]},"finishReason":"STOP"}]}`,
			`{"candidates":[{"content":{"parts":[{"functionCall":[]}]},"finishReason":"STOP"}]}`,
			`{"candidates":[{"content":{"parts":[{"text":42}]},"finishReason":"STOP"}]}`,
			`{"candidates":[],"promptFeedback":[]}`, `{"candidates":[],"promptFeedback":{"blockReason":42}}`,
			`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}],"usageMetadata":42}`,
			`{"responseId":42,"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`,
		},
	}
	for from, bodies := range responseBodies {
		for i, body := range bodies {
			for _, to := range cvTestKinds {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("ConvertResponse(%s→%s) 在畸形输入 #%d 上 panic：%v\nbody=%s", from, to, i, r, body)
						}
					}()
					_, err := ConvertResponse(from, to, []byte(body), "public-model")
					if err == nil {
						return
					}
					ce, ok := AsConversionError(err)
					if !ok {
						t.Fatalf("ConvertResponse(%s→%s) 返回非 ConversionError：%T %v\nbody=%s", from, to, err, err, body)
					}
					if ce.From != from || ce.To != to || ce.Code == "" {
						t.Fatalf("ConversionError 字段不完整：%+v", ce)
					}
					if ce.Media != (ce.Code == ConversionCodeMediaUnsupported) {
						t.Fatalf("Media 与 Code 不一致：%+v", ce)
					}
				}()
			}
		}
	}
}

// TestConversionNilAndEmptyBodies 验证空体/单元素对象不会 panic 且分类正确。
func TestConversionNilAndEmptyBodies(t *testing.T) {
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			if ce := cvTestRequestErr(t, from, to, ``); ce.Code != ConversionCodeInvalidRequest {
				t.Fatalf("空请求体 %s→%s: Code=%q", from, to, ce.Code)
			}
			if ce := cvTestResponseErr(t, from, to, ``); ce.Code != ConversionCodeInvalidResponse {
				t.Fatalf("空响应体 %s→%s: Code=%q", from, to, ce.Code)
			}
			for _, body := range []string{`null`, `true`, `42`, `"text"`, `[]`, `{}`} {
				out, err := ConvertRequest(from, to, []byte(body), "up")
				if err != nil {
					ce, ok := AsConversionError(err)
					if !ok || ce.Code == "" {
						t.Fatalf("请求 %s→%s body=%s 返回错误不符合契约：%T %v", from, to, body, err, err)
					}
				} else if from == to && body == `{}` {
					// from==to 的合法空对象请求体不重编码。
					if string(out) != `{}` {
						t.Fatalf("from==to 空对象被改写：%s", out)
					}
				}
			}
		}
	}
}

// TestConversionFromEqualsToPreservesUnknownFieldsEverywhere 补充 from==to 的未知字段保留：
// 即使包含跨协议会拒绝的字段（如 store=true、cache_control），同协议直通也不解析不重编码。
func TestConversionFromEqualsToPreservesUnknownFieldsEverywhere(t *testing.T) {
	req := map[Kind]string{
		KindChat:      `{"model":"m","messages":[{"role":"user","content":"hi","cache_control":{"type":"ephemeral"}}],"response_format":{"type":"json_object"},"x_vendor":1}`,
		KindMessages:  `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}],"thinking":{"type":"enabled","budget_tokens":1024},"x_vendor":1}`,
		KindResponses: `{"model":"m","input":"hi","store":true,"previous_response_id":"resp_1","parallel_tool_calls":true,"x_vendor":1}`,
		KindGemini:    `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseSchema":{"type":"object"}},"x_vendor":1}`,
	}
	// 期望：只把顶层 model 改成 "new-model"（gemini 无 model 字段，原样）。
	wantReq := map[Kind]string{
		KindChat:      strings.Replace(req[KindChat], `"model":"m"`, `"model":"new-model"`, 1),
		KindMessages:  strings.Replace(req[KindMessages], `"model":"m"`, `"model":"new-model"`, 1),
		KindResponses: strings.Replace(req[KindResponses], `"model":"m"`, `"model":"new-model"`, 1),
		KindGemini:    req[KindGemini],
	}
	for _, k := range cvTestKinds {
		out, err := ConvertRequest(k, k, []byte(req[k]), "new-model")
		if err != nil {
			t.Fatalf("from==to %s 不应解析/拒绝：%v", k, err)
		}
		if string(out) != wantReq[k] {
			t.Fatalf("from==to %s 字节被改写：\n got: %s\nwant: %s", k, out, wantReq[k])
		}
	}
	resp := map[Kind]string{
		KindChat:      `{"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi","x_msg":1,"refusal":"no"},"finish_reason":"weird"}],"x_vendor":[1,2,3]}`,
		KindMessages:  `{"model":"m","content":[{"type":"thinking","thinking":"t","signature":"sig"},{"type":"x_custom"}],"stop_reason":"pause_turn","x_vendor":1}`,
		KindResponses: `{"model":"m","status":"failed","output":[{"type":"web_search_call"}],"store":true,"x_vendor":1}`,
		KindGemini:    `{"modelVersion":"m","candidates":[{"content":{"parts":[{"text":"hi","thought":true}]},"finishReason":"OTHER"}],"x_vendor":1}`,
	}
	wantResp := map[Kind]string{
		KindChat:      strings.Replace(resp[KindChat], `"model":"m"`, `"model":"pub"`, 1),
		KindMessages:  strings.Replace(resp[KindMessages], `"model":"m"`, `"model":"pub"`, 1),
		KindResponses: strings.Replace(resp[KindResponses], `"model":"m"`, `"model":"pub"`, 1),
		KindGemini:    strings.Replace(resp[KindGemini], `"modelVersion":"m"`, `"modelVersion":"pub"`, 1),
	}
	for _, k := range cvTestKinds {
		out, err := ConvertResponse(k, k, []byte(resp[k]), "pub")
		if err != nil {
			t.Fatalf("from==to %s 响应不应解析/拒绝：%v", k, err)
		}
		if string(out) != wantResp[k] {
			t.Fatalf("from==to %s 响应字节被改写：\n got: %s\nwant: %s", k, out, wantResp[k])
		}
	}
}

// TestConversionErrorIsComparableByValue 验证调用方（网关/探测）可以按字段比较错误：
// 同一输入重复转换得到相同 Code/Media/Detail（Detail 不含随机内容）。
func TestConversionErrorRepeatable(t *testing.T) {
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}],"response_format":{"type":"json_object"}}`
	first := cvTestRequestErr(t, KindChat, KindMessages, body)
	second := cvTestRequestErr(t, KindChat, KindMessages, body)
	if first.Code != second.Code || first.Media != second.Media || first.Detail != second.Detail {
		t.Fatalf("同一输入的错误不稳定：%+v vs %+v", first, second)
	}
	// 多个未知字段时 Detail 确定性选第一个（字典序），不随 map 遍历顺序抖动。
	for i := 0; i < 20; i++ {
		ce := cvTestRequestErr(t, KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}],"zeta":1,"alpha":2,"mid":3}`)
		if ce.Detail != "field cannot be translated: alpha" {
			t.Fatalf("未知字段选择不确定：%q", ce.Detail)
		}
	}
}

// TestConversionSuccessNeverReturnsConversionError 验证成功路径返回 nil error 且输出为合法 JSON。
func TestConversionSuccessNeverReturnsConversionError(t *testing.T) {
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			out, err := ConvertRequest(from, to, []byte(cvTestCanonicalRequests[from]), "up-model")
			if err != nil {
				t.Fatalf("%s→%s 请求转换失败: %v", from, to, err)
			}
			if !jsonValid(out) {
				t.Fatalf("%s→%s 请求输出不是合法 JSON: %s", from, to, out)
			}
			out, err = ConvertResponse(from, to, []byte(cvTestCanonicalResponses[from]), "public-model")
			if err != nil {
				t.Fatalf("%s→%s 响应转换失败: %v", from, to, err)
			}
			if !jsonValid(out) {
				t.Fatalf("%s→%s 响应输出不是合法 JSON: %s", from, to, out)
			}
		}
	}
}

// jsonValid 是测试内的 JSON 合法性检查（避免依赖生产辅助）。
func jsonValid(b []byte) bool {
	return json.Valid(b)
}

// TestConvertFromEqualsToBOM 验证带 UTF-8 BOM 的请求体：from==to 仍只改 model 并保留 BOM；
// 跨协议解码也不因 BOM 失败。
func TestConvertFromEqualsToBOM(t *testing.T) {
	bom := []byte("\xef\xbb\xbf")
	body := append(append([]byte(nil), bom...), []byte(`{"model":"up","messages":[]}`)...)
	out, err := ConvertRequest(KindChat, KindChat, body, "pub")
	if err != nil {
		t.Fatalf("from==to 带 BOM 失败: %v", err)
	}
	want := append(append([]byte(nil), bom...), []byte(`{"model":"pub","messages":[]}`)...)
	if !bytes.Equal(out, want) {
		t.Fatalf("BOM 请求体改写结果 = %q，想要 %q", out, want)
	}
	cross := append(append([]byte(nil), bom...), []byte(`{"model":"up","messages":[{"role":"user","content":"hi"}]}`)...)
	if _, err := ConvertRequest(KindChat, KindMessages, cross, "pub"); err != nil {
		t.Fatalf("跨协议带 BOM 解码失败: %v", err)
	}
	resp := append(append([]byte(nil), bom...), []byte(`{"model":"up","choices":[]}`)...)
	if _, err := ConvertResponse(KindChat, KindChat, resp, "pub"); err != nil {
		t.Fatalf("响应 from==to 带 BOM 失败: %v", err)
	}
}
