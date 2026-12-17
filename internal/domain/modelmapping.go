package domain

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FR-POOL-036：模型名称归一与映射。
//
// 规范模型名 = lower(trim(原始名))，再沿 alias → target 映射逐级替换直到稳定。
// 原始模型名仍保留在目录、渠道 upstream_model 与探测证据中，发往上游时不得改写。

const (
	CodeInvalidModelMapping   = "invalid_model_mapping"
	CodeDuplicateModelMapping = "duplicate_model_mapping"
	CodeModelMappingNotFound  = "model_mapping_not_found"

	// MaxModelMappingNameRunes 限制映射表两侧名称长度，防止异常输入撑大配置。
	MaxModelMappingNameRunes = 200
)

// ModelNameMapping 是 model_name_mappings 的一行；Alias/Target 均为小写裁剪后的规范形式。
type ModelNameMapping struct {
	ID        int64     `json:"id"`
	Alias     string    `json:"alias"`
	Target    string    `json:"target"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// NormalizeModelName 返回模型的规范基础形式：裁剪首尾空白并转小写。
// 它只用于身份/展示归一，不得用于发往上游的请求。
func NormalizeModelName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// ValidateModelMappingName 校验映射表的一侧名称（已归一或原始输入均可）。
func ValidateModelMappingName(raw string) error {
	name := NormalizeModelName(raw)
	if name == "" {
		return Invalid(CodeInvalidModelMapping, "模型名称不能为空")
	}
	if utf8.RuneCountInString(name) > MaxModelMappingNameRunes {
		return Invalid(CodeInvalidModelMapping, "模型名称不能超过 %d 个字符", MaxModelMappingNameRunes)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return Invalid(CodeInvalidModelMapping, "模型名称不能包含控制字符")
		}
	}
	return nil
}

// ValidateModelMappings 校验整张映射表的名称与无环性，并归一 alias/target 后写回。
// 自映射（alias == target）合法但不产生效果；长度 ≥ 2 的环必须拒绝。
func ValidateModelMappings(list []ModelNameMapping) error {
	graph := make(map[string]string, len(list))
	for i := range list {
		alias := NormalizeModelName(list[i].Alias)
		target := NormalizeModelName(list[i].Target)
		if err := ValidateModelMappingName(alias); err != nil {
			return err
		}
		if err := ValidateModelMappingName(target); err != nil {
			return err
		}
		if _, dup := graph[alias]; dup {
			return Invalid(CodeInvalidModelMapping, "别名重复：%s", alias)
		}
		graph[alias] = target
		list[i].Alias, list[i].Target = alias, target
	}
	for start := range graph {
		seen := make(map[string]bool)
		cur := start
		for {
			if seen[cur] {
				return Invalid(CodeInvalidModelMapping, "模型名称映射不能形成环：%s", start)
			}
			seen[cur] = true
			next, ok := graph[cur]
			if !ok || next == cur {
				break
			}
			cur = next
		}
	}
	return nil
}

// ModelNameResolver 是从映射表构建出的只读解析器；nil 也安全（只做大小写归一）。
type ModelNameResolver map[string]string

// NewModelNameResolver 从映射列表建立解析器；别名/目标统一小写裁剪，后出现覆盖先出现。
func NewModelNameResolver(list []ModelNameMapping) ModelNameResolver {
	r := make(ModelNameResolver, len(list))
	for _, item := range list {
		alias := NormalizeModelName(item.Alias)
		target := NormalizeModelName(item.Target)
		if alias == "" || target == "" || alias == target {
			continue
		}
		r[alias] = target
	}
	return r
}

// Canonical 返回规范模型名：先小写裁剪，再沿映射链解析；遇到缺省/自映射/坏环即停止。
// 解析器只读内存映射，不访问网络或数据库。
func (r ModelNameResolver) Canonical(name string) string {
	cur := NormalizeModelName(name)
	if cur == "" {
		return ""
	}
	seen := make(map[string]bool, 4)
	for {
		next, ok := r[cur]
		if !ok || next == "" || next == cur {
			return cur
		}
		if seen[cur] || seen[next] {
			return cur
		}
		seen[cur] = true
		cur = next
	}
}
