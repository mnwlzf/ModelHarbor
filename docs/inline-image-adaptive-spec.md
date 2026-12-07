# 修改说明书：内联图片放行 + 模型级能力自适应

> 用途：把本文件整份交给一个新会话即可独立完成实现，不需要其它上下文。
> 仓库：`E:\zf\ModelHarbor`（Go 1.24 / SQLite / React+TS）
> 基线：`main`（撰写时为 `83fd4b1` 之后，先 `git pull --ff-only` 确认干净）
> 依据报告：`C:\Users\26967\Desktop\image-400-report-2026-12-07.md`

---

## 0. 一页纸

要改四件事，按 A → B → C → D 顺序提交，每步独立可回滚：

| # | 变更 | 一句话 | 影响面 |
|---|---|---|---|
| **A** | 放开内联图片 | 图片不再在入口被 `non_token_feature_not_supported` 拒绝 | `internal/gateway/handler.go` |
| **B** | 模型级能力自适应 | 图片请求按 `(Key,模型,协议)` 的真实证据排序，而不是人工开关 | `internal/gateway/engine.go`、`business_evidence.go` |
| **C** | 证据加 `site_id` | `protocol_evidence` 增加站点列，供聚合与"同站点继承先验" | `internal/persistence/*` |
| **D** | 跨协议图片映射 | Chat ⇄ Messages ⇄ Gemini 的图片块互转；不支持的组合明确报错 | `internal/protocol/convert.go` |

**不做什么**（重要，避免实现者自由发挥）：

- 不新增 `allowMedia` 之类的人工开关；
- 不改计费结算逻辑（结算走上游账单，本地估价只用于预占）；
- 不因为图片失败而冷却整条渠道（只软熔断该模型该能力 1 小时）；
- 不把"跨协议转换不了"记成"模型不支持图片"。

---

## 1. 背景

当前 `POST /v1/chat/completions` 等入口只要请求体里带内联图片（`image_url` / `input_image` / `inlineData`），就在**选路之前**返回：

```json
HTTP 400 {"error":{"code":"non_token_feature_not_supported","message":"non_token_feature_not_supported","type":"gateway_error"}}
```

上游完全没收到请求（没有 attempt、没有 usage、没有账单）。四种协议的信封不同，错误码相同。

产品判断（本次变更的前提）：

1. **内联图片是模型的默认能力**，和推理、工具调用一样，不该在入口预判；
2. **计费不是拦截理由**：真实费用由上游 `usage`/账单回填，本地估价只影响"预占"；
3. **人工开关无法覆盖现在这么多模型**，能力应由真实流量自适应。

---

## 2. 两条必须分开的轴

| 轴 | 定义 | 谁决定 | 处理方式 |
|---|---|---|---|
| **模型能力** | 这个模型在**这条渠道**上能不能处理图片 | 上游模型 + 渠道实现 | 真实流量学习，未验证放行，失败软熔断 |
| **适配器能力** | 我们能否把客户端图片格式转成上游协议格式 | 我们自己的代码 | 硬约束；不支持的组合返回明确错误码 |

人工开关把两者混在一起，所以永远不精准。本次只让"模型能力"自适应。

---

## 3. 现状事实（实现前先读，避免改错地方）

| 事实 | 位置 |
|---|---|
| 入口在 `requestFeaturesAllowed(raw, policy)` 处拒绝 | `internal/gateway/handler.go:308`（`reject(400, "non_token_feature_not_supported")`） |
| 媒体判定辅助：`mediaPresent` / `modalityMedia` | `internal/gateway/handler.go:1132` / `1140` |
| 多模态类型表（`image_url`/`input_image`/`image`/`inline_data`…） | `internal/protocol/request.go:150`（`multimodalPartTypes`） |
| 请求是否需要多模态：`Requirements.Multimodal` | `internal/protocol/request.go:184/192/197` |
| 有状态句柄检查（`file_id`/`cachedContent`/`audio.id`） | `internal/gateway/handler.go:190-206`，`hasStateReference` `1628` 附近 |
| 能力证据表（主键 token,model,client,upstream,feature） | `internal/persistence/modelpool.go:51` |
| 证据写入 SQL | `internal/persistence/protocol_evidence.go:439` |
| 软能力失败归因（400/422/415 可归因） | `internal/gateway/business_evidence.go`（`isBodyRejection`） |
| 软能力"2 次佐证"与窗口 | `internal/persistence/protocol_runtime.go:186` 起 |
| 能力软熔断窗口设置 `capability.softTtl` 默认 1h | `internal/persistence/gateway.go`（`SoftCapabilityTTL`） |
| 卡片能力状态来源 | `internal/persistence/protocol_evidence.go:623`（`attachPoolCapabilities`） |
| 转换层拒绝未知块 | `internal/protocol/convert.go:56`（`unsupported content block`） |

---

## 4. 变更 A：放开内联图片

### 目标

请求体里带**内联图片**（base64 data URL 或远程图片 URL）时，不再返回 `non_token_feature_not_supported`，正常进入选路。

### 放行 vs 保留

| 类别 | 处理 |
|---|---|
| `image_url`、`input_image`、`image`、`inlineData`、`inline_data` | **放行** |
| `file`、`input_file`、`document`、`file_id`、`cachedContent`、`audio`、`input_audio`、`video`、`input_video` | **继续拒绝** |
| `computer`、`file_search`、`code_interpreter` | 继续拒绝（付费服务端工具走 `paidTools` 开关） |
| `modalities` 含 `image`/`audio` 等**输出**模态 | 继续拒绝（输出侧能力，本期不做） |

### 实现

1. 在 `requestFeaturesAllowed` 内部定位"内容块类型"扫描（报告标注约 `handler.go:1328-1436`）。该扫描现在把所有媒体类型一律判为拒绝。把上表"放行"里的图片类型从拒绝名单移除。
2. 顶层媒体字段检查（`image_url`/`file_id`/`audio`/`inlineData`/`fileData`/`cachedContent`）中，**只保留**非图片项；`image_url`、`inlineData`/`inline_data`、`fileData`/`file_data`（仅当 `mimeType` 以 `image/` 开头）放行。
   - 实现提示：`fileData` 既可能是图片也可能是文档。用 `mimeType` 前缀判断：`image/*` → 放行；其它 → 继续拒绝。若拿不到 mimeType，保守拒绝。
3. `hasStateReference` **一行不改**：`file_id`、`audio.id`、`cachedContent`、`conversation`、`background` 仍然拒绝，错误码不变（`stateful_feature_not_supported`）。
4. 请求体积上限保持不变（32 MiB），额外新增两条硬上限（放在 `requestFeaturesAllowed` 之前或内联校验）：
   - 单请求图片块数量 ≤ **8**；
   - 单请求图片 base64 总字节 ≤ **16 MiB**。
   超限返回 `400 media_too_large`（新错误码，需同时加 `downstreamStatus` 400 映射与中文字典）。

### 验收

- 四协议（Chat/Messages/Responses/Gemini）各发一张 512×256 的 PNG（base64），**不再返回** `non_token_feature_not_supported`；
- 同一请求若上游不支持图片，返回**上游错误**或能力归因错误（见 B），而不是入口 400；
- `file_id`/`cachedContent`/`audio.id` 请求仍返回 `stateful_feature_not_supported`；
- 9 张图片或 20 MiB 图片 → `media_too_large`。

### 测试

在 `internal/gateway` 增加表驱动用例：

```
TestInlineImageIsNotRejectedAtTheGate      // 四协议 × 内联图片 → 不返回 non_token_feature_not_supported
TestStatefulHandlesAreStillRejected        // file_id / cachedContent / audio.id → stateful_feature_not_supported
TestImageCountAndSizeLimits                // 9 张 → media_too_large；21 MiB → media_too_large
```

---

## 5. 变更 B：模型级能力自适应

### 目标

一个请求需要图片时，候选通道按**该通道该模型的真实证据**排序；未验证放行，明确失败才跳过，且失败只影响该模型该能力。

### 证据粒度（不变）

```
protocol_evidence (token_id, model, client_protocol, upstream_protocol, feature)
+ credential / endpoint 作为失效锁（变了就作废）
```

`feature = "multimodal"` 即"该 Key 该模型在该协议上能处理图片"。

### 判定与排序

在 `internal/gateway/engine.go` 的候选判定/排序处，当 `requirements.Multimodal` 为真时：

| 证据状态 | 行为 |
|---|---|
| `passed` 且未过期 | 正常可选，且排序加分（同分时优先） |
| `unverified` / `expired` | **放行**（不罚） |
| `failed` 且未过期（1h 窗口） | 该候选不可选，reason 用 `request_capability_failed` |
| 全部候选都 failed | 返回 `capability_unsupported`（400），中文文案："该模型的当前渠道不支持图片输入，请稍后重试或更换模型" |

实现参考：现成的 `capabilityWindow()` 与 `EvidenceFailureFresh` 已在 `internal/persistence/gateway.go`，直接复用，不要新写一套 TTL。

### 归因（把失败写回证据）

复用现有链路，不要新造：

1. 上游 400/422 且错误体可归因（含 `image`/`vision`/`multimodal`/`inline_data` 关键词）→ 记 `multimodal=failed`；
2. 上游 415 → 立即记为 failed（已实现）；
3. 400/422 需要 **连续 2 次**才生效（现有 `softCapabilityCorroboration`）；
4. 5xx / 超时 / 内容审核 → **不写能力证据**，只记渠道级失败；
5. 成功且响应里带图片相关 usage → 记 `multimodal=passed`（TTL 30 天）。

### 验收

- 一个没跑过图片的模型：图片请求直接发上游（不拦），成功即变 `passed`；
- 上游明确拒绝图片：第一次仍返回上游错误，**第二次起**该通道被跳过，改走同模型其它 Key；
- 该通道的**纯文本**请求不受影响（不受 `multimodal=failed` 牵连）；
- 1 小时后自动放行重试。

### 测试

```
TestImageRequestIsNotBlockedByUnverifiedCapability   // unknown → 上游收到请求
TestImageFailureIsAttributedToMultimodalOnly         // failed(multimodal) 不影响文本请求
TestImageFailureNeedsCorroboration                   // 首次 400 不熔断，第二次才熔断
TestAllChannelsWithoutImageReturnsCapabilityUnsupported
```

---

## 6. 变更 C：`protocol_evidence` 增加 `site_id`

### 目标

支持"按站点聚合"和"同站点继承先验"，**不改变主键与判定语义**。

### 实现

1. DDL（`internal/persistence/modelpool.go:51`）在 `CREATE TABLE protocol_evidence(...)` 里加一列：

```sql
site_id INTEGER NOT NULL DEFAULT 0,
```

2. 在**DDL 循环之后**单独执行一次幂等迁移（不要塞进循环，否则二次启动会因为列已存在而报错）：

```go
if _, err := s.DB.Exec(`ALTER TABLE protocol_evidence ADD COLUMN site_id INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
    return err
}
```

3. 写入（`internal/persistence/protocol_evidence.go:439`）：INSERT 列清单加 `site_id`，值用子查询：

```sql
(SELECT s.id FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?)
```

4. **主键不变**，`site_id` 只用于：
   - `/api/v1/admin/observability/*` 与模型池按站点聚合展示；
   - **继承先验**：同 `(site_id, model, upstream_protocol)` 存在 `passed` 时，给该站点其它 Key 的同模型加**排序提示**（排在 `unknown` 前），但**不得覆盖本 token 自己的 `failed`**。

### 验收

- 老库直接启动不报错，列默认 0；
- 新写入的证据 `site_id` 与 `token → account → site` 一致；
- 聚合接口能按站点分组（可只做 persistence 层函数 + 单测，API 由另一次迭代接）。

### 测试

```
TestEvidenceRecordsSiteID
TestEvidenceMigrationIsIdempotent        // 连续 Open 两次不报错
TestSiteInheritedHintDoesNotOverrideFailed
```

---

## 7. 变更 D：跨协议图片映射（第二阶段，可独立提交）

### 现状

`internal/protocol/convert.go:56` 遇到不认识的 content block 返回 `unsupported content block`。放开图片后，**跨协议**请求会卡在这里。

### 目标

- 同协议（Chat→Chat 等）：直通，不做转换（现状已满足）。
- 跨协议：支持最常见的三种映射：

| 方向 | 映射 |
|---|---|
| Chat `image_url{url}` ⇄ Messages `image{source:{type:base64/url}}` | data URL 拆成 `media_type + data`；远程 URL 用 `type:url` |
| Chat `image_url` ⇄ Gemini `inlineData{mimeType,data}` | 同上；远程 URL 需先抓取或拒绝（本期建议**拒绝远程 URL**，只支持 base64） |
| Responses `input_image` ⇄ Chat `image_url` | 同形，直接复用 |

- 不支持的组合（例如 Messages `document` → Chat）返回 `400 media_conversion_unsupported`，中文说明"该协议组合暂不支持图片转换"。

### 验收

- Chat→Messages、Chat→Gemini（base64）图片请求能到达上游；
- Gemini 远程 URL 图片 → `media_conversion_unsupported`；
- 该错误**不得**写进 `multimodal` 失败证据（是我们转不了，不是模型不支持）。

---

## 8. 全局约束（实现时逐条自检）

1. **不新增人工开关**；唯一允许的开关是诊断用的"关闭能力学习"（默认不需要）。
2. **不动计费**：媒体请求预占按 0 处理（未知成本），结算走上游 usage；预算校验对未知成本 fail-open。
3. **不冷却整条渠道**：图片失败只写 `multimodal=failed`（1h），渠道冷却只由传输/鉴权/5xx 触发。
4. **状态句柄继续拒绝**，错误码不变。
5. **跨协议转换失败**与**模型不支持**必须是两个不同错误码。
6. 所有新增错误码都要进 `clientFacingError` + `downstreamStatus` + 前端中文词典（`web/src/probeFlowText.ts`、`web/src/api.ts`）。

---

## 9. 提交顺序与验证命令

```powershell
$env:PATH="E:\tools\gotool\go\bin;$env:PATH"

# A
go build ./... ; go test -count=1 ./internal/gateway/
git commit -m "feat(网关): 内联图片不再在入口被拒"

# B
go test -count=1 ./internal/gateway/ ./internal/persistence/
git commit -m "feat(能力): 图片能力按 (Key,模型,协议) 自适应排序与归因"

# C
go test -count=1 ./internal/persistence/
git commit -m "feat(证据): protocol_evidence 增加 site_id 供聚合与继承"

# D
go test -count=1 ./internal/protocol/ ./internal/gateway/
git commit -m "feat(协议): 跨协议内联图片映射"

# 收尾
go vet ./...
go test -count=1 ./internal/...
cd web ; npm test ; npx tsc --noEmit
```

---

## 10. 真实冒烟（改完后必做）

```powershell
# 1) 重启实例（脱离会话）
cd E:\zf\ModelHarbor
go build -o bin\modelharbor-dev.exe ./cmd/modelharbor
$env:MODELHARBOR_ADDRESS='127.0.0.1:18080'
$env:MODELHARBOR_DATA_DIR='E:\zf\ModelHarbor\data'
Start-Process -FilePath 'E:\zf\ModelHarbor\bin\modelharbor-dev.exe' -WorkingDirectory 'E:\zf\ModelHarbor' `
  -RedirectStandardOutput '.tmp\backend.out.log' -RedirectStandardError '.tmp\backend.err.log' -WindowStyle Hidden

# 2) 用分发 Key 发一张 base64 图片（见报告第七节脚本）
#    期望：不再是 non_token_feature_not_supported
#    - 上游支持 → 200，且 /api/v1/admin/observability/events 出现 multimodal=passed 的真实流量证据
#    - 上游不支持 → 上游错误或 capability_unsupported，且渠道状态不受影响

# 3) 复查
curl -H "Authorization: Bearer <admin>" http://127.0.0.1:18080/api/v1/admin/model-pools
#    → 该模型协议的 capabilities.multimodal 应随真实流量变化
```

---

## 11. 回滚

每一步都是独立提交，出问题直接 `git revert <sha>`；`site_id` 列保留不影响旧代码（默认 0，旧读取路径忽略）。

---

## 12. 交付报告模板

```
1) 每项变更改了哪些文件/函数
2) 判定前后差异（放行名单、排序规则、错误码）
3) 测试：命令 + 关键输出（含反向验证：回退实现后哪条测试变红）
4) 真实冒烟结果（请求编号 + 上游状态码 + 证据变化）
5) 未做/风险（尤其 D 的远程 URL 限制、预算预占为 0 的影响）
```
