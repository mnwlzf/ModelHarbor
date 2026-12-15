package domain

import "time"

// M3 跨协议转换（MH-SPEC-06 FR-PROTO-013~020 / FR-POOL-024、033）共享事实。
//
// 约定（docs/plan-m3.md §3）：
//   - 转换链证据身份是 (token, model, clientProtocol, upstreamProtocol, basic)；
//     原生证据的 clientProtocol == upstreamProtocol；转换证据的二者不同。
//   - 转换探测只在路由开启 allowConversion 且上游协议原生已证、客户端协议无原生支持时按需排期。
//   - 证据只由探测或真实流量写入；配置与代码存在不能替代证据（AGENTS.md 不变量 6）。

// 转换探测行状态（model_pool_conversion_probes.status）。
const (
	ConversionProbePending = "pending"
	ConversionProbePassed  = "passed"
	ConversionProbeFailed  = "failed"
	ConversionProbeRetry   = "retry"
)

// 证据来源（protocol_evidence.source）。
const (
	EvidenceSourceProbe           = "probe"
	EvidenceSourceConversionProbe = "conversion_probe"
	EvidenceSourceRuntime         = "runtime"
)

// ConversionProbe 是 model_pool_conversion_probes 的一行：一条待验证的转换链。
type ConversionProbe struct {
	TokenID          int64      `json:"tokenId"`
	Model            string     `json:"model"`
	ClientProtocol   string     `json:"clientProtocol"`
	UpstreamProtocol string     `json:"upstreamProtocol"`
	Status           string     `json:"status"`
	TestedAt         *time.Time `json:"testedAt,omitempty"`
	NextAt           *time.Time `json:"nextAt,omitempty"`
	FailCount        int        `json:"failCount,omitempty"`
	ErrorCode        string     `json:"errorCode,omitempty"`
}

// ConversionChainSupported 报告该转换链证据是否有效（FR-POOL-024/025）。
func ConversionChainSupported(e ProtocolEvidence, now time.Time) bool {
	if e.ClientProtocol == e.UpstreamProtocol || e.Feature != "basic" {
		return false
	}
	return e.Supported(now)
}
