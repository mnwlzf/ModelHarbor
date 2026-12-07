# 交付报告：内联图片放行 + 模型级能力自适应（A→B→C→D）

- 依据：`docs/inline-image-adaptive-spec.md`
- 分支：`main`（基线 HEAD `9967135`）
- 提交：`dac1171`(A) → `38fbffe`(B) → `f1a196b`(C) → `1082589`(D)，每步独立可 `git revert`
- 日期：2026-12-07

---

## 1. 每项变更改了哪些文件 / 函数

### A｜内联图片放行 + 请求形状硬上限（`dac1171`）

| 文件 | 内容 |
|---|---|
| `internal/gateway/media_limits.go`（新增） | `inlineImageUsage(protocol, body)`：按四协议文档化位置统计图片块数与 base64 体积；`imagePayloadBytes` / `chatImageURL` / `messagesImageURL` / `geminiInlineImage` / `geminiFileDataImage` 辅助函数；常量 `maxRequestImages=8`、`maxImageBase64Bytes=16 MiB` |
| `internal/gateway/handler.go` | 入口在 `requestFeaturesAllowed` 之前调用 `inlineImageUsage`，超限 `reject(400,"media_too_large")`；`clientFacingError` 增加 `media_too_large` 中文文案；`downstreamStatus` 归入 400 |
| `web/src/api.ts`、`web/src/probeFlowText.ts` | 新错误码/理由码中文词典 |
| `internal/gateway/media_limits_test.go`（新增） | `TestInlineImageIsNotRejectedAtTheGate`（四协议 × 512×256 PNG，断言到达上游且 200）、`TestStatefulHandlesAreStillRejected`（5 种句柄）、`TestImageCountAndSizeLimits`（9 张 / 17 MiB / 8 张小图）、`TestInlineImageUsageCountsGeminiParts` |

**与规格的一处偏差（需确认）**：规格 §4 表格要求 `file / input_file / document / input_audio / video`「继续拒绝」。**实际未恢复拒绝**——上一个提交 `9967135`（2026-12-07 17:36）已按同一产品判断把这些输入媒体放行，并同步放开了 `protocol/validate.go` 的媒体块校验（含用例 `TestInputMediaBlocksAreAccepted`）。本次 A 因此只新增了「请求形状上限」这一层硬约束，没有回退 `9967135` 的放行决定。若要严格按规格收窄，只需在 `requestFeaturesAllowed` 增加一段非图片媒体白名单判断，但会撤销 `9967135` 的产品结论并改回 `validate_media_test.go`，请确认后再做。

### B｜模型级能力自适应（`38fbffe`）

| 文件 | 内容 |
|---|---|
| `internal/domain/gateway.go` | `GatewayCandidate.ImageRank`（2=本链路 passed，1=同站点继承提示，0=未验证；语义是排序，不参与可用性） |
| `internal/gateway/engine.go` | `imageRank()` 读取 `(token,model,client,upstream,"multimodal")` 证据；`Plan` 仅在 `Requirements.Multimodal` 时写入候选；`Select` 在 `requiresMultimodal(d)` 时按 `ImageRank` **稳定排序**（每个名次内部保留策略自身顺序，含 priority 位次） |
| `internal/gateway/handler.go` | 无可用候选时把 `request_capability_failed`（且本次唯一软能力是图片）映射为内部码 `image_capability_unsupported` → 对外 400 `capability_unsupported`，中文「该模型的当前渠道不支持图片输入，请稍后重试或更换模型」 |
| `internal/gateway/image_capability_test.go`（新增） | 规格 §5 的四个用例 + `TestProvenImageEvidenceRanksFirst` |

归因、2 次佐证、415 立即判定、成功回写 `passed` **全部复用既有链路**（`observeBusiness` → `SaveRequestCapabilityObservation` → `softCapabilityCorroboration`），未新写 TTL。

### C｜`protocol_evidence` 增加 `site_id`（`f1a196b`）

| 文件 | 内容 |
|---|---|
| `internal/persistence/modelpool.go` | DDL 增加 `site_id INTEGER NOT NULL DEFAULT 0`；**DDL 循环之后**用 `requireColumns("protocol_evidence", …)` 做幂等迁移（列存在即跳过，等价于规格里的 `duplicate column` 容错），老库旧行保持 0 |
| `internal/persistence/protocol_evidence.go` | 写入 INSERT/ON CONFLICT 增加 `site_id`（子查询 `token→account→site`），读取 SELECT 带回 `site_id` |
| `internal/domain/modelpool.go` | `ProtocolEvidence.SiteID` |
| `internal/persistence/protocol_evidence_site.go`（新增） | `CapabilityBySite`（按站点×状态聚合，`retry` 记为未定）、`SiteImageEvidence`（同站点**其它** Key 的未过期 `multimodal=passed`） |
| `internal/gateway/engine.go` | `imageRank` 接入继承提示（`imageRankSiteProven=1`） |
| 测试 | `TestEvidenceRecordsSiteID`、`TestEvidenceMigrationIsIdempotent`（老库形态连续 Open 两次 + 旧行 `site_id=0`）、`TestSiteInheritedHintDoesNotOverrideFailed`、`TestSiteInheritedImageHintRanksAboveUnverified` |

主键与判定语义未变；`site_id` 只做聚合维度与排序提示。**API 层按站点分组未接**（规格允许：只做 persistence 函数 + 单测）。

### D｜跨协议图片映射（`1082589`）

| 文件 | 内容 |
|---|---|
| `internal/protocol/convert.go` | 新增中性 `Image{URL}` 与 `Message.Images`、`ErrMediaConversionUnsupported` 哨兵、`splitDataURL` / `dataURL` / `messagesImageEncoder` / `imageURLValue` / `imageContent`；chat、messages、responses、gemini 的解码与编码全部支持图片；Gemini 只接受 base64（远程 URL 返回哨兵错误） |
| `internal/protocol/conversion_fields.go` | 内容块白名单放开图片 part（并校验 `source` / `inlineData` 形状），`document` / `fileData` / 音频等归为转换限制 |
| `internal/gateway/protocol_plan.go` | `errors.Is(err, ErrMediaConversionUnsupported)` → reason `media_conversion_unsupported`（与通配的 `protocol_conversion_unsupported` 分开） |
| `internal/gateway/handler.go` | 该 reason → 400 `media_conversion_unsupported`（中文「该协议组合暂不支持图片转换」） |
| 测试 | `TestImageConvertsBetweenChatAndMessages` / `…Gemini` / `TestResponsesImageConvertsToChat` / `TestImageOnlyTurnSurvivesConversion` / `TestMediaConversionFailsLoudly`（哨兵错误）/ `TestCrossProtocolImageReachesUpstream` / `TestMediaConversionFailureIsNotAModelVerdict` / `TestRemoteImageIsForwardedOnTheNativePath` |

---

## 2. 判定前后差异

### 放行名单（入口）

| 请求形状 | 改前（`9967135` 基线） | 改后 |
|---|---|---|
| `image_url` / `input_image` / `image` / `inlineData` / `inline_data` | 放行 | 放行（新增 ≤8 张、≤16 MiB 上限） |
| `file` / `document` / `file_id` / `input_audio` / `video`… | 放行（`9967135` 决定），句柄仍拒 | **同上，未收窄**（见 §1 偏差说明） |
| `file_id` / `audio.id` / `cachedContent` / `conversation` / `background` | 400 `stateful_feature_not_supported` | 不变 |
| 输出模态（`modalities` 含 image、`audio`）| 400 `non_token_feature_not_supported` | 不变 |
| 9 张图 / >16 MiB base64 | 无此判定 | 400 `media_too_large` |

### 排序规则（图片请求）

| 证据状态 | 行为 |
|---|---|
| `passed` 未过期 | 可选 + `ImageRank=2`（同一 tier 内排到未验证之前） |
| 同站点其它 Key `passed` | 可选 + `ImageRank=1`（排在未验证之前，不影响别处） |
| `unverified` / `expired` | **放行**，`ImageRank=0` |
| `failed` 未过期（1h） | 不可选，reason `request_capability_failed` |
| 全部候选 failed | 400 `capability_unsupported`（内部码 `image_capability_unsupported`），中文「该模型的当前渠道不支持图片输入，请稍后重试或更换模型」 |

### 错误码

| 码 | 状态 | 语义 | 是否写能力证据 |
|---|---|---|---|
| `media_too_large` | 400 | 请求形状（图片过多/过大） | 否 |
| `media_conversion_unsupported` | 400 | **我们**转不了这个协议组合 | 否（规格明确要求） |
| `capability_unsupported`（图片） | 400 | 该模型该渠道图片能力刚被判失败 | 是（此前流量写入的 failed） |
| `stateful_feature_not_supported` | 400 | 上游有状态句柄 | 否 |
| `non_token_feature_not_supported` | 400 | 输出模态/付费工具 | 否 |

全部新码已进 `clientFacingError` + `downstreamStatus` + 前端 `api.ts` / `probeFlowText.ts`。

---

## 3. 测试

### 命令与结果

```
go build ./...                                  → OK
go vet ./...                                    → 退出码 0
go test -count=1 ./internal/...                 → 18 个包全部 ok（gateway 106s / persistence 68s / protocol 2.4s）
cd web ; npm test                               → tests 73, pass 73, fail 0
cd web ; npx tsc --noEmit                       → 退出码 0
```

按步骤单包：`./internal/gateway/`（A、B）、`./internal/persistence/`（C）、`./internal/protocol/ ./internal/gateway/`（D）均全绿。

### 新增用例（12 个）

A：`TestInlineImageIsNotRejectedAtTheGate`、`TestStatefulHandlesAreStillRejected`、`TestImageCountAndSizeLimits`、`TestInlineImageUsageCountsGeminiParts`
B：`TestImageRequestIsNotBlockedByUnverifiedCapability`、`TestImageFailureNeedsCorroboration`、`TestImageFailureIsAttributedToMultimodalOnly`、`TestAllChannelsWithoutImageReturnsCapabilityUnsupported`、`TestProvenImageEvidenceRanksFirst`
C：`TestEvidenceRecordsSiteID`、`TestEvidenceMigrationIsIdempotent`、`TestSiteInheritedHintDoesNotOverrideFailed`、`TestSiteInheritedImageHintRanksAboveUnverified`
D：`TestImageConvertsBetweenChatAndMessages`、`TestImageConvertsBetweenChatAndGemini`、`TestResponsesImageConvertsToChat`、`TestImageOnlyTurnSurvivesConversion`、`TestMediaConversionFailsLoudly`（重写）、`TestCrossProtocolImageReachesUpstream`、`TestMediaConversionFailureIsNotAModelVerdict`、`TestRemoteImageIsForwardedOnTheNativePath`

### 反向验证（回退实现后变红的用例）

| 回退的动作 | 变红的用例 | 关键输出 |
|---|---|---|
| A：把上限判断改成恒假 | `TestImageCountAndSizeLimits` | `nine-chat-images`：expected 0 upstream calls, actual 1 |
| B：去掉 `Select` 里的 `ImageRank` 排序 | `TestProvenImageEvidenceRanksFirst` | expected channel 2, actual 1 |
| C：`SiteImageEvidence` 恒返回 false | `TestSiteInheritedImageHintRanksAboveUnverified`、`TestSiteInheritedHintDoesNotOverrideFailed` | expected 1, actual 0；`Should be true` |
| D：Gemini 编码器接受远程 URL | `TestMediaConversionFailsLoudly/chat-remote-image-to-gemini`（`got <nil>`）、`TestMediaConversionFailureIsNotAModelVerdict`（400→502） | 转换不再报错 / 远程图片被打上游 |

---

## 4. 真实冒烟

环境：真实数据库的**快照副本**（`modelharbor -snapshot`，含 `master.key`/`admin.token`），
`127.0.0.1:18080`，`MODELHARBOR_DISABLE_WORKERS=1`（不跑后台探测），避免污染生产数据。
冒烟后已停止进程。

| # | 请求 | 请求编号 | HTTP | 上游 | 结果 |
|---|---|---|---|---|---|
| 1 | `POST /v1/chat/completions`，512×256 PNG base64（`data:` URL，3912 字节） | `req_35rNz0BWJxjjsnH7XOWIGKOZaVEeP6t4JXXckMl9Oto` | 200 | 200 | 模型作答「蓝色」，`requiredCapabilities=basic,multimodal`，attempt 1 次 |
| 2 | 同上，重复一次 | `req_AH6E-FitDeSBa8QQZfDc2WNpBOjkPfSzM9pYwq9PZvk` | 200 | 200 | 决策里 `channel=17/token=10 imageRank=2`（本链路已通过），`channel=16/token=8 imageRank=1`（同站点继承） |
| 3 | 9 张图片 | — | 400 | 未发上游 | `media_too_large`「单次请求的图片过多或过大（上限 8 张、base64 合计 16 MiB）…」 |
| 4 | 顶层 `file_id` | — | 400 | 未发上游 | `stateful_feature_not_supported` |
| 5 | `/v1/messages` + `document`（channel 只有 chat） | — | 400 | 未发上游 | 「该协议组合暂不支持图片转换」（`media_conversion_unsupported`） |
| 6 | 纯文本 | — | 200 | 200 | 「正常」——渠道未被图片/转换失败冷却 |

证据变化：

```
model-pool(token=10): deepseek-v4-pro protocol=chat status=passed
  caps: basic=passed  multimodal=passed  streaming=unverified
protocol_evidence: token=10 deepseek-v4-pro chat->chat multimodal status=passed site_id=3 (token→account→site=3)
evidence rows=18 site_id=0(legacy)=16     ← 老库迁移只给新写入行填站点，旧行保持默认 0
```

转换失败（第 5 条）**没有**产生 `multimodal=failed` 行（行数不变），符合规格 §7「不得写进 multimodal 失败证据」。

---

## 5. 未做 / 风险

1. **A 的收窄项未执行**：`file/document/audio/video` 仍放行（沿用 `9967135`）。规格 §4 表格要求「继续拒绝」。这是一处需要你裁决的产品口径差异；要收窄我会另开一个提交，同时改回 `validate_media_test.go` 并把 `web` 文案同步。
2. **D 的远程 URL 限制**：Chat→Gemini、Responses→Gemini 的远程图片 URL 一律 400 `media_conversion_unsupported`（未实现预抓取）。Messages/Responses/Chat 之间远程 URL 互转正常。
3. **图片块顺序**：转换后同一轮次内的顺序固定为「文本 → 图片 → 工具调用」，不保留客户端原始交错顺序（`Message` 仍是文本+图片+调用的结构）。原生协议直通不受影响。
4. **D 未覆盖的组合**：`document`、`fileData`、`input_audio`、`input_video` 跨协议仍然明确报错；Messages `tool_result` 内的图片在跨协议时按纯文本处理（未做嵌套图片映射）。
5. **C 的 API 未接**：只提供 persistence 层 `CapabilityBySite` 与单测，`/api/v1/admin/observability/*`、模型池页面的按站点分组展示留待下次迭代（规格允许）。
6. **计费未动**（符合 §8）：媒体请求的本地预占仍按 0/未知处理，结算走上游 `usage`；预算校验对未知成本 fail-open 的既有语义未改。
7. **证据归因口径**：`observeBusiness` 对 400/422/415 的归因仍是「请求确实要求了该软能力即可归因」，没有额外要求错误体出现 `image/vision/multimodal/inline_data` 关键词（规格 §5.1 描述的是可归因集的上界，现有实现更宽但已有 2 次佐证与 415 例外保护）。若要与规格逐字一致，需要额外收紧 `isBodyRejection`，会影响既有 `business_soft_test.go` 的语义。
8. **工作区**：会话开始时存在 17 个未提交的「费用改为上游账单结算」改动，按你的指示已丢弃（未提交、不可恢复）；其后四个提交都建立在干净的 `9967135` 之上。`docs/inline-image-adaptive-spec.md` 保持未跟踪状态，未纳入提交。
