package domain

// ModelVendor 是日志筛选用的模型厂商分类：只用于分组与筛选，绝不参与路由、鉴权或计费。
//
// 分类按模型名前缀判断，宁可多分一类也不猜：一个模型名不以任何已知前缀开头就到不了
// 这里，筛选时不会出现在任何厂商下。
type ModelVendor struct {
	Key   string
	Label string
}

// ModelVendors 的顺序就是日志页下拉框的顺序：常用的放前面。
var ModelVendors = []ModelVendor{
	{Key: "openai", Label: "OpenAI"},
	{Key: "deepseek", Label: "DeepSeek"},
	{Key: "kimi", Label: "Kimi / Moonshot"},
	{Key: "anthropic", Label: "Anthropic"},
	{Key: "google", Label: "Google"},
	{Key: "qwen", Label: "通义千问"},
	{Key: "zhipu", Label: "智谱 GLM"},
	{Key: "xai", Label: "xAI"},
	{Key: "meta", Label: "Meta Llama"},
	{Key: "mistral", Label: "Mistral"},
	{Key: "bytedance", Label: "字节豆包"},
}

// vendorPrefixes 是「模型名以什么开头就属于这个厂商」。前缀一律小写，匹配时把模型名
// 也转小写，所以 DeepSeek-V4-Pro 与 deepseek-v4-pro 会落到同一类。
var vendorPrefixes = map[string][]string{
	"openai":    {"gpt-", "o1", "o3", "o4", "chatgpt", "codex"},
	"deepseek":  {"deepseek"},
	"kimi":      {"kimi", "moonshot"},
	"anthropic": {"claude"},
	"google":    {"gemini", "gemma"},
	"qwen":      {"qwen", "tongyi"},
	"zhipu":     {"glm", "chatglm"},
	"xai":       {"grok"},
	"meta":      {"llama"},
	"mistral":   {"mistral", "mixtral", "codestral"},
	"bytedance": {"doubao", "seed"},
}

// VendorPrefixes 返回厂商的模型名前缀；未知厂商返回 nil（调用方据此拒绝请求而不是
// 静默返回全量结果）。
func VendorPrefixes(key string) []string {
	return vendorPrefixes[key]
}

// ValidVendor 判断筛选值是否是已知厂商。
func ValidVendor(key string) bool {
	_, ok := vendorPrefixes[key]
	return ok
}
