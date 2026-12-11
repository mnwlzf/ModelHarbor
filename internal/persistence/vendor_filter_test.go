package persistence

import (
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// 厂商筛选按模型名前缀归组，且必须与「精确模型」互不影响：筛选 OpenAI 时不能把
// deepseek 的请求带进来，也不能因为前缀匹配放过空值。这里直接验证 WHERE 片段，
// 因为列表与概览共用同一个函数，口径不会分叉。
func TestRequestVendorFilterMatchesModelPrefixes(t *testing.T) {
	where, args := requestWhere(0, "", RequestFilter{Vendor: "openai"})
	require.Contains(t, where, "LOWER(json_extract(data,'$.model')) LIKE ?")
	require.Contains(t, where, " OR ")
	require.Len(t, args, len(domain.VendorPrefixes("openai")))
	require.Equal(t, "gpt-%", args[0])
	require.NotContains(t, args, "%")

	// 未知厂商不生成条件：HTTP 层已拒绝，这里也不能退化成「全量放行」。
	where, args = requestWhere(0, "", RequestFilter{Vendor: "unknown-vendor"})
	require.Equal(t, "WHERE 1=1", where)
	require.Empty(t, args)

	// 与精确模型可叠加：两个条件都进 WHERE，参数各按顺序追加。
	where, args = requestWhere(0, "", RequestFilter{Model: "gpt-6", Vendor: "openai"})
	require.Contains(t, where, "json_extract(data,'$.model')=?")
	require.Contains(t, where, "LOWER(json_extract(data,'$.model')) LIKE ?")
	require.Equal(t, "gpt-6", args[0])
}

// 每个厂商都要有前缀，标签不能为空：下拉框里出现一个永远筛不出东西的选项，比没有更糟。
func TestModelVendorsAreComplete(t *testing.T) {
	require.NotEmpty(t, domain.ModelVendors)
	seen := map[string]bool{}
	for _, vendor := range domain.ModelVendors {
		require.NotEmpty(t, vendor.Key)
		require.NotEmpty(t, vendor.Label)
		require.False(t, seen[vendor.Key], "厂商 key 重复：%s", vendor.Key)
		seen[vendor.Key] = true
		require.NotEmpty(t, domain.VendorPrefixes(vendor.Key), "厂商 %s 没有前缀，永远筛不出结果", vendor.Key)
		require.True(t, domain.ValidVendor(vendor.Key))
	}
	require.False(t, domain.ValidVendor("openai2"))
	require.Nil(t, domain.VendorPrefixes("openai2"))
}
