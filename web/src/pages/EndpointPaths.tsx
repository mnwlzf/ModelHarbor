import { Alert, Card, Tag } from 'antd';

// The gateway registers exactly these paths. Clients that build their own path
// from a base URL (Anthropic SDK appends /v1/messages, OpenAI SDK appends
// /chat/completions) must point their base at the matching prefix: a client that
// appends /responses to a bare host gets the plain-text "404 page not found"
// instead of an API error. That is why the table spells out both halves.
const endpoints = [
  { method: 'POST', path: '/v1/chat/completions', name: 'Chat Completions', note: 'OpenAI 兼容客户端；SDK 的 base_url 填 http://host:18080/v1' },
  { method: 'POST', path: '/v1/messages', name: 'Anthropic Messages', note: 'Claude Code / Anthropic SDK；SDK 的 base_url 填 http://host:18080' },
  { method: 'POST', path: '/v1/responses', name: 'OpenAI Responses', note: '默认 store=false；会话续接需在该路由显式开启' },
  { method: 'POST', path: '/v1beta/models/{model}:generateContent', name: 'Gemini', note: '流式使用 :streamGenerateContent?alt=sse' },
  { method: 'GET', path: '/v1/models、/v1beta/models', name: '模型列表', note: '只返回当前下游 Key 有权访问且探测成立的模型' },
];

export default function EndpointPaths() {
  return (
    <Card
      className="endpoint-paths"
      title="接口路径"
      extra={<Tag color="blue">只注册带 /v1 的路径</Tag>}
    >
      <div className="endpoint-list">
        {endpoints.map(v => (
          <div className="endpoint-row" key={v.path}>
            <Tag>{v.method}</Tag>
            <code>{v.path}</code>
            <div>
              <strong>{v.name}</strong>
              <p>{v.note}</p>
            </div>
          </div>
        ))}
      </div>
      <Alert
        type="info"
        showIcon
        title="鉴权与 base URL"
        description="鉴权用 Authorization: Bearer sk-…；/v1/messages 同时接受 x-api-key 与 anthropic-version，Gemini 接受 x-goog-api-key。客户端自己拼路径时，base URL 要和它拼的后半段对齐：OpenAI SDK 用 http://host:18080/v1，Anthropic SDK / Claude Code 用 http://host:18080，自行请求 /responses 的客户端也必须把地址写成 http://host:18080/v1，否则会落到未注册路径并得到纯文本 404 page not found。"
      />
      <Alert
        style={{ marginTop: 12 }}
        type="warning"
        showIcon
        title="尚未实现：/v1/messages/count_tokens"
        description="Anthropic 客户端（如 Claude Code）用它做上下文计数，本网关返回 404 unsupported_endpoint；客户端会退回本地估算，不影响对话，但 /context 与自动压缩阈值可能不准。"
      />
    </Card>
  );
}
