package protocol

import "testing"

// TestRewriteModelKeepsOtherFields 验证 FR-PROTO-008：只回写顶层模型名，
// 其余字节（字段顺序、嵌套对象、数字精度）完全不变。
func TestRewriteModelKeepsOtherFields(t *testing.T) {
	cases := []struct {
		name   string
		kind   Kind
		body   string
		public string
		want   string
	}{
		{
			name:   "chat 顶层 model",
			kind:   KindChat,
			body:   `{"id":"c1","object":"chat.completion","model":"upstream-real","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`,
			public: "public-model",
			want:   `{"id":"c1","object":"chat.completion","model":"public-model","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`,
		},
		{
			name:   "messages 顶层 model",
			kind:   KindMessages,
			body:   `{"id":"m1","type":"message","model":"upstream-real","content":[{"type":"text","text":"hi"}]}`,
			public: "public-model",
			want:   `{"id":"m1","type":"message","model":"public-model","content":[{"type":"text","text":"hi"}]}`,
		},
		{
			name:   "responses model 与 modelVersion",
			kind:   KindResponses,
			body:   `{"id":"r1","object":"response","model":"upstream-real","modelVersion":"upstream-2025-01-01","output":[]}`,
			public: "public-model",
			want:   `{"id":"r1","object":"response","model":"public-model","modelVersion":"public-model","output":[]}`,
		},
		{
			name:   "嵌套同名字段不动",
			kind:   KindChat,
			body:   `{"model":"up","choices":[{"model":"nested-should-stay","message":{"model":"deep"}}]}`,
			public: "pub",
			want:   `{"model":"pub","choices":[{"model":"nested-should-stay","message":{"model":"deep"}}]}`,
		},
		{
			name:   "保留空白与字段顺序",
			kind:   KindChat,
			body:   "{\n  \"a\": 1,\n  \"model\" : \"up\" ,\n  \"b\": {\"c\": 2}\n}",
			public: "pub",
			want:   "{\n  \"a\": 1,\n  \"model\" : \"pub\" ,\n  \"b\": {\"c\": 2}\n}",
		},
		{
			name:   "字符串转义不破坏扫描",
			kind:   KindChat,
			body:   `{"note":"a\"b\\c","model":"up","tail":"x"}`,
			public: "pub",
			want:   `{"note":"a\"b\\c","model":"pub","tail":"x"}`,
		},
		{
			name:   "公开名里的引号被正确转义",
			kind:   KindChat,
			body:   `{"model":"up"}`,
			public: `a"b`,
			want:   `{"model":"a\"b"}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := string(RewriteModel(c.kind, []byte(c.body), c.public))
			if got != c.want {
				t.Errorf("RewriteModel =\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

// TestRewriteModelNoop 验证无法解析/无需改写时原样返回（不 panic、不截断）。
func TestRewriteModelNoop(t *testing.T) {
	cases := []struct {
		name   string
		kind   Kind
		body   string
		public string
	}{
		{"空公开名", KindChat, `{"model":"up"}`, ""},
		{"gemini 没有 model 字段", KindGemini, `{"candidates":[]}`, "pub"},
		{"未知协议不动", Kind("weird"), `{"model":"up"}`, "pub"},
		{"非法 JSON", KindChat, `{"model":`, "pub"},
		{"数组体", KindChat, `[{"model":"up"}]`, "pub"},
		{"没有 model 字段", KindChat, `{"id":"c1"}`, "pub"},
		{"model 不是字符串", KindChat, `{"model":42}`, "pub"},
		{"model 已是公开名", KindChat, `{"model":"pub"}`, "pub"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := string(RewriteModel(c.kind, []byte(c.body), c.public))
			if got != c.body {
				t.Errorf("RewriteModel = %s，想要原样 %s", got, c.body)
			}
		})
	}
}

// TestRewriteModelStreamingChunk 保证 SSE 单行 chunk 也能改写且不带换行破坏。
func TestRewriteModelStreamingChunk(t *testing.T) {
	chunk := `{"id":"c1","object":"chat.completion.chunk","model":"upstream-real","choices":[{"delta":{"content":"hi"}}]}`
	want := `{"id":"c1","object":"chat.completion.chunk","model":"public-model","choices":[{"delta":{"content":"hi"}}]}`
	if got := string(RewriteModel(KindChat, []byte(chunk), "public-model")); got != want {
		t.Errorf("chunk 改写 =\n%s\nwant\n%s", got, want)
	}
}

// TestRewriteModelStreamingNestedModel 覆盖流式事件里的嵌套模型名（FR-PROTO-008）：
// messages 的 message.model 与 responses 的 response.model/modelVersion。
func TestRewriteModelStreamingNestedModel(t *testing.T) {
	cases := []struct {
		name   string
		kind   Kind
		body   string
		public string
		want   string
	}{
		{
			name:   "messages message_start",
			kind:   KindMessages,
			body:   `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"upstream-real","usage":{"input_tokens":3}}}`,
			public: "public-model",
			want:   `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"public-model","usage":{"input_tokens":3}}}`,
		},
		{
			name:   "responses response.created",
			kind:   KindResponses,
			body:   `{"type":"response.created","response":{"id":"resp_1","object":"response","model":"upstream-real","modelVersion":"upstream-2025","status":"in_progress"}}`,
			public: "public-model",
			want:   `{"type":"response.created","response":{"id":"resp_1","object":"response","model":"public-model","modelVersion":"public-model","status":"in_progress"}}`,
		},
		{
			name:   "messages 顶层与非嵌套处不受影响",
			kind:   KindMessages,
			body:   `{"type":"message_start","message":{"id":"m1"},"metadata":{"model":"vendor-detail"}}`,
			public: "public-model",
			want:   `{"type":"message_start","message":{"id":"m1"},"metadata":{"model":"vendor-detail"}}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := string(RewriteModel(c.kind, []byte(c.body), c.public))
			if got != c.want {
				t.Errorf("RewriteModel =\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

// TestRewriteModelNilBody 不能因为空体 panic（中继失败路径会走到这里）。
func TestRewriteModelNilBody(t *testing.T) {
	if got := RewriteModel(KindChat, nil, "pub"); len(got) != 0 {
		t.Errorf("nil body 应原样返回，得到 %q", string(got))
	}
}
