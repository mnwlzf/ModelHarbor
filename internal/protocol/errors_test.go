package protocol

import (
	"net/http"
	"testing"
)

// TestErrorResponseShapes 逐字节锁定四种协议的唯一错误信封（FR-PROTO-025）。
// 第二套形状会让只认文档格式的客户端无法解析，所以这里比对完整 body。
func TestErrorResponseShapes(t *testing.T) {
	cases := []struct {
		name       string
		kind       Kind
		status     int
		code       string
		message    string
		wantStatus int
		wantBody   string
	}{
		{
			name: "chat 400 客户端错误", kind: KindChat, status: http.StatusBadRequest,
			code: "invalid_request", message: "messages 必须是非空数组",
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":{"message":"messages 必须是非空数组","type":"invalid_request_error","code":"invalid_request"}}`,
		},
		{
			name: "chat 502 服务端错误", kind: KindChat, status: http.StatusBadGateway,
			code: "upstream_stream_incomplete", message: "上游流中断",
			wantStatus: http.StatusBadGateway,
			wantBody:   `{"error":{"message":"上游流中断","type":"api_error","code":"upstream_stream_incomplete"}}`,
		},
		{
			name: "messages 400", kind: KindMessages, status: http.StatusBadRequest,
			code: "invalid_request", message: "messages 必须是非空数组",
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"type":"error","error":{"type":"api_error","message":"messages 必须是非空数组"}}`,
		},
		{
			name: "responses 400", kind: KindResponses, status: http.StatusBadRequest,
			code: "invalid_request", message: "input 必须存在",
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"type":"error","code":"invalid_request","message":"input 必须存在"}`,
		},
		{
			name: "responses 503", kind: KindResponses, status: http.StatusServiceUnavailable,
			code: "no_eligible_upstream", message: "无可用上游",
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   `{"type":"error","code":"no_eligible_upstream","message":"无可用上游"}`,
		},
		{
			name: "gemini 400", kind: KindGemini, status: http.StatusBadRequest,
			code: "invalid_request", message: "请求体必须是 JSON 对象",
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":{"code":400,"message":"请求体必须是 JSON 对象","status":"INVALID_ARGUMENT"}}`,
		},
		{
			name: "gemini 500", kind: KindGemini, status: http.StatusInternalServerError,
			code: "internal_error", message: "服务内部错误",
			wantStatus: http.StatusInternalServerError,
			wantBody:   `{"error":{"code":500,"message":"服务内部错误","status":"INTERNAL"}}`,
		},
		{
			name: "gemini 503", kind: KindGemini, status: http.StatusServiceUnavailable,
			code: "no_eligible_upstream", message: "无可用上游",
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   `{"error":{"code":503,"message":"无可用上游","status":"UNAVAILABLE"}}`,
		},
		{
			name: "未知 kind 退回 chat 形状", kind: Kind("weird"), status: http.StatusBadRequest,
			code: "invalid_request", message: "不支持",
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":{"message":"不支持","type":"invalid_request_error","code":"invalid_request"}}`,
		},
		{
			name: "非法状态退回 500", kind: KindChat, status: 0,
			code: "internal_error", message: "内部错误",
			wantStatus: http.StatusInternalServerError,
			wantBody:   `{"error":{"message":"内部错误","type":"api_error","code":"internal_error"}}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, body, contentType := ErrorResponse(c.kind, c.status, c.code, c.message)
			if status != c.wantStatus {
				t.Errorf("status = %d, want %d", status, c.wantStatus)
			}
			if got := string(body); got != c.wantBody {
				t.Errorf("body =\n%s\nwant\n%s", got, c.wantBody)
			}
			if contentType != ContentTypeJSON {
				t.Errorf("contentType = %q, want %q", contentType, ContentTypeJSON)
			}
		})
	}
}

// TestStreamErrorEvent 逐字节锁定流内终止错误事件（FR-PROTO-020），含结尾空行。
func TestStreamErrorEvent(t *testing.T) {
	cases := []struct {
		kind    Kind
		code    string
		message string
		want    string
	}{
		{
			kind: KindChat, code: "upstream_stream_incomplete", message: "上游流中断",
			want: "data: {\"error\":{\"message\":\"上游流中断\",\"type\":\"api_error\",\"code\":\"upstream_stream_incomplete\"}}\n\n",
		},
		{
			kind: KindMessages, code: "upstream_stream_incomplete", message: "上游流中断",
			want: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"上游流中断\"}}\n\n",
		},
		{
			kind: KindResponses, code: "upstream_stream_incomplete", message: "上游流中断",
			want: "event: error\ndata: {\"type\":\"error\",\"code\":\"upstream_stream_incomplete\",\"message\":\"上游流中断\"}\n\n",
		},
		{
			kind: KindGemini, code: "upstream_stream_incomplete", message: "上游流中断",
			want: "data: {\"error\":{\"code\":503,\"message\":\"上游流中断\",\"status\":\"UNAVAILABLE\"}}\n\n",
		},
		{
			kind: Kind("weird"), code: "internal_error", message: "内部错误",
			want: "data: {\"error\":{\"message\":\"内部错误\",\"type\":\"api_error\",\"code\":\"internal_error\"}}\n\n",
		},
	}
	for _, c := range cases {
		got := string(StreamErrorEvent(c.kind, c.code, c.message))
		if got != c.want {
			t.Errorf("StreamErrorEvent(%q) =\n%q\nwant\n%q", c.kind, got, c.want)
		}
	}
}

// TestStreamErrorEventEndsWithBlankLine 保证每个事件都能被 SSE 客户端切成完整事件。
func TestStreamErrorEventEndsWithBlankLine(t *testing.T) {
	for _, kind := range []Kind{KindChat, KindMessages, KindResponses, KindGemini} {
		event := StreamErrorEvent(kind, "internal_error", "内部错误")
		if len(event) < 2 || string(event[len(event)-2:]) != "\n\n" {
			t.Errorf("%s 事件没有以空行结尾: %q", kind, string(event))
		}
	}
}
