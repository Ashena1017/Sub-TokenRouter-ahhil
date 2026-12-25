# OpenAI 上游

本文记录 OpenAI 平台（OAuth 与 API Key）的凭据规则、协议转发、图片与 GIF 处理、Fast 与推理档位策略、远程压缩、WebSocket 长连接及错误处理。

各平台完整支持矩阵见[上游提供商能力矩阵](upstream_provider_matrix.md)，动态模型列表由[模型目录与市场](model_catalog_and_marketplace.md#model_catalog_resolution)解析。

## 章节导航

- [提供商与凭据](#提供商与凭据)：OAuth/API Key 区别、凭据边界、Codex 指纹与会话头。
- [协议与传输](#openai_protocol_dispatch)：支持的协议族、原生协议配置与报文转换规则。
- [Responses 持续推理与音视频](#responses_native_features)：请求格式、分组控制与原生路线限制。
- [图片与 GIF](#images_url_backfill)：Images 流式/非流式转换、URL 回填、创作台适配与 GIF 计费。
- [Fast 与推理档位](#openai_fast_policy)：Fast/Ultra Fast 策略优先级与推理强度上限。
- [远程压缩协议](#远程压缩协议)：原生 `remote_compaction_v2` 与旧版 `/responses/compact` 对比。
- [Responses 请求细节](#responses-请求细节)：WS 长连接与调参、预热续接、路由提示、回合状态、Lite、namespace 与 Chat 降级。
- [模型与能力](#模型与能力)：完整型号规则、工具能力校验与图片模型检查。
- [额度与调度](#额度与调度)：高级调度评分信号、上游窗口与额度刷新。
- [失败与诊断](#失败与诊断)：错误分类、池模式重试、瞬时冷却与流内容错。

## 提供商与凭据

OpenAI 正式支持 `oauth` 和 `apikey` 两类提供商：

| 提供商类型 | 凭据与关键配置 | 适用说明 |
| --- | --- | --- |
| `oauth` | access/refresh token、组织上下文、Codex 元数据、设备指纹模式 | 后台与请求路径均触发刷新；受客户端白名单、privacy、PAT 与 Agent Identity 约束 |
| `apikey` | API Key、base URL、原生协议集合、图片模式、压缩开关 | 不使用 OAuth 专用端点与 Codex 身份头；受出站代理、TLS 与目标校验约束 |

### 凭据与边界约定

- 令牌与刷新：OAuth 授权会话、刷新锁和共享令牌缓存由 `provider` 统一管理；每次上游调用实时读取最新的代理、TLS 与 Codex UA，不在调用层缓存副本。
- Agent Identity：任务锁、锁内复查与凭据登记由 `provider` 协调，请求签名与脱敏在网关适配层完成，上游交换与加解密归 `upstream/openai`。
- 凭据归属：网关请求、账户配额查询与测试使用所选提供商自身的凭据。`setup-token` 不参与自动刷新。
- 额度恢复预算：请求完成后的额度恢复有独立 8 秒超时，不受客户端断连影响，进程退出时取消并等待结束。
- OAuth 套餐来源：ID token 中的个人 `chatgpt_plan_type` 是个人套餐的权威来源。
- 套餐到期时间合并：`accounts/check` 仅在账户 ID 与 `chatgpt_account_id` 一致时合并 `entitlement.expires_at`，否则改读 `/backend-api/subscriptions` 的 `active_until`；套餐取自 `accounts/check` 时到期取同条记录。

### 客户端身份与 Codex 设备指纹

- 版本管理：Codex CLI 身份与浏览器回退 UA 共用生产版本，管理员覆盖优先。各平台生产身份独立于协议实验室的客户端锁文件，运行时不查询最新发布版本。
- 默认身份：OAuth 出站 `originator` 须与最终 User-Agent 首段配对。客户端未提供可识别的官方身份或修复失败时，统一回退为 `codex-tui`（PAT、探测、Alpha Search、HTTP 与 WS 一致）。历史 `codex_cli_rs` 仅作兼容识别。
- 安全边界：Header override、代理、base URL 和 TLS 配置受[上游传输安全](../operations/upstream_transport_security.md)约束，无法覆盖受保护认证头或绕过目标校验。
- 指纹模式：OAuth 提供商的 `extra.codex_fingerprint_mode` 缺省或无效时按 `off` 处理，手动选项如下：

| 模式 | 统一范围 |
| --- | --- |
| `device` | 仅统一 installation ID |
| `session` | 统一 installation ID 与 session ID，按客户端原始 session 稳定派生 thread ID |
| `full` | 将所有客户端统一到同一 thread |

- 回合 ID 与透传改写：`session` 和 `full` 模式下每请求生成新 turn ID，同次请求的 HTTP 头、`client_metadata` 与内嵌 turn metadata 共用该 ID（内部重试不重算）；透传大请求体仅局部改写 `client_metadata`，旧版 `/responses/compact` 不受影响。
- 设备 ID 优先级：管理员手动配置的 device ID 优先于派生值。

<a id="openai_session_identity"></a>
### 会话头优先级与提示缓存键

手动粘性会话头按以下顺序读取，均缺失时回退到 `prompt_cache_key`（WS 会话日志沿用相同顺序）：

1. `session-id`（Codex 客户端连字符写法）
2. `session_id`
3. `conversation_id`
4. OpenCode 会话头
5. CodeBuddy 会话头

Chat 转 Responses 时，只有缺少显式会话标识和 `prompt_cache_key` 的标准 Chat 请求才可自动派生缓存键。派生保留映射后的模型、推理强度、工具选择、工具和旧版函数声明。API Key 提供商按调用方 API Key 隔离自动派生的键。

自动键与本地 Chat 会话哈希采用相同的消息边界。按顺序采集开头连续的 `system` 和 `developer` 指令，遇到其他角色即结束指令前缀，并独立采集首条 `user` 消息。后续指令仍参与转发，不改变自动键。

Messages 转 OpenAI 的提示缓存摘要按提供商与 API Key 隔离命名空间，取最长有效前缀并按 TTL 过期，替换时先写新链再删旧链（纯内存、无后台清理）。

<a id="openai_protocol_dispatch"></a>
## 协议与传输

| 协议族 | 处理方式 |
| --- | --- |
| Responses HTTP/SSE | OAuth 与 API Key 原生转发，支持允许的 `/responses/*` 子路径 |
| Responses WebSocket | 按提供商原生协议与分组转换规则决定走 WS 或 HTTP 桥接；流开始后不换提供商 |
| Chat Completions | API Key 默认原生转发，分组策略强制时转 Responses；每次尝试重建协议状态 |
| Anthropic Messages、Gemini GenerateContent | 转换为 OpenAI Responses 或 Chat 请求，再将事件、工具、thinking 与 usage 转回原客户端格式 |
| Embeddings | 仅限启用了 `embeddings` 能力的 OpenAI 提供商 |
| Images | 同步生成与编辑生命周期 |
| Alpha Search | 仅限 OpenAI OAuth 提供商，受分组开关、提供商类型与认证模式约束 |

路由与透传要点：

- 透传仅控制报文与传输方式，手动配置的提供商模型映射仍执行一次；HTTP 出站只局部替换 `model`，保留原始请求模型与最终上游模型用于响应回填、日志和计费。
- OAuth 硬能力限制不会因透传或 `*` 白名单关闭。
- `/backend-api/codex` 和裸路径别名同样经过 API Key 鉴权、分组准入、调度和结算。Responses WebSocket 不支持 Qoder。

`protocol/openai` 负责 Responses 和 Chat 的报文、自定义编解码、服务层级的值，以及宽容 JSON 的字节修复；`protocol/bridge` 负责跨协议转换和每条流的状态。时刻和随机源由调用方传入。纯粹的 `BodyLimitError` 在 `gateway/httpapi` 转成 `http.MaxBytesError`，请求的读取和解压由 `server/httpx` 执行；宽容修复只在声明使用它的入口上生效。

Compact 的请求白名单、reasoning replay 和 store=false 的修复由请求 codec 执行，是否触发由入站决定。Responses 的 Header 和 CC 请求的发送也使用原生实现，提供商身份、代理和 TLS、请求状态通过小接口传入，覆写顺序不变。

UA 和 originator 字符串的识别在 `gateway/clientmeta`；规范的 Codex 出站身份和动态 UA resolver 只在原生包里，请求字段何时改写由 `gateway/httpapi` 决定。

Responses 的标准和透传读取、Responses 转 Chat 或 Messages、Raw Chat 直通、Chat 转 Responses 或 Messages 的响应执行，都在 `upstream/openai`；协议算法只在 `protocol/bridge`。缓冲的终态、空响应检测和流状态按每次尝试创建，终态 usage 的覆盖顺序和断开时的返回方式各自保持。执行适配传入提供商策略和观察接口；HTTP 在输出时才取得 Header，等待心跳不会因为创建了适配器而提前结束。

普通 Responses 的标准流和透传流，在每次实际发送上游 HTTP 请求前启动 SSE 注释心跳，覆盖等待响应头的阶段。间隔使用 `gateway.streaming.keepalive_interval_seconds`，默认 10 秒，设为 `0` 关闭；非流式请求不启用这段 SSE 心跳。取得响应头或请求失败后停止等待心跳，成功的 SSE 响应由流读取器接续保活。心跳字节跨尝试累计并从实际输出计数中扣除，只有心跳时仍可按既有规则重试。

首次心跳前的错误保持 HTTP 状态和 JSON，心跳提交后以 `response.failed` 结束，监控保留实际失败状态。

OpenAI HTTP Responses 标准流和透传流的 `gateway.openai.first_output_timeout_seconds` 包含等待响应头的时间。心跳不重置计时。设为 `0` 时关闭首输出超时，设为正值时高推理档可用 `gateway.openai.high_effort_first_output_timeout_seconds` 覆盖它。

传输层另用 `gateway.openai.response_header_timeout_seconds` 限制响应头等待时间，`0` 表示关闭。超时后的切换仍受输出状态、客户端取消和重试预算约束。

标准流、透传流和 WebSocket 转 HTTP 桥接从第一行起使用 `gateway.max_sse_line_bytes`。首输出保护期间，网关暂存 `response.created`、`response.in_progress` 等前导事件，等到可以向客户端交付内容时再按顺序发出。桥接首轮保留每条消息的边界。

三条路径独立暂存，不共享进程字节预算。标准流与透传流在支持的系统上将较大的前导数据转存到已解除目录链接的临时文件，交付或放弃时关闭文件。WebSocket 桥接按消息顺序在内存中暂存。上游 SSE 行限制仍然生效，和客户端[请求并发与正文读取](../architecture/gateway_request_lifecycle.md#request_resource_admission)无关。

<a id="openai_account_configuration"></a>
### 原生协议配置与工具约束

- 原生协议声明：使用 `credentials.upstream_protocols`（见[统一协议能力](protocol_capabilities.md#account_native_protocols)）。
- 认证类型协议范围：API Key 可选 Responses、Chat、Embeddings、Images、WS、Compact、Alpha Search；OAuth 受身份收窄且不开放 Messages、Chat 与原生 Images。
- 分组由 `allowed_protocols` 控制入口、由 `protocol_fallbacks` 指定单步转换目标，提供商具备原协议时直接转发。
- HTTP 续接开关（`extra.openai_responses_continuation_supported`，与压缩独立）：
  - API Key 默认关闭（仅显式 `true` 放行 HTTP `previous_response_id`），OpenCode 仅显式 `false` 拒绝，OAuth HTTP 固定不支持。
  - 不支持续接时直接返回 `400 CONTINUATION_UNSUPPORTED`，不触发换号。
- Chat 函数工具限制：对已确认原厂 GPT-5.4 起的原生 Chat 路线，普通函数工具仅允许有效推理档位为 `none` 且型号支持该档。更严格的协议限制及显式管理员能力按[模型属性](model_catalog_and_marketplace.md#model_attributes)解析。缺省无法确认时跳过候选，耗尽返回 400 提示使用 Responses。保留自定义中继能力与 `custom` 工具，不隐式转换协议。

### 报文、流生命周期与 usage 兼容

原生报文、跨协议转换、平台单次执行与全局故障转移分层解耦；转换合并稀疏用量时优先采用嵌套终态字段，区分显式零与缺失字段（见[客户端用量与缓存](protocol_capabilities.md#client_usage_cache)）。

HTTP Responses（标准流与透传流）额外兼容以下第三方事件形态（仅限 HTTP，不影响 WS 与其他协议）：

- `event` 行声明 created、in_progress 或终态，但 `data` 是带 `object=response` 和 ID 的裸 Response 时，补齐 `type`、`response` 包装与事件序号。
- 旧版 `response.done` 按实际 `status` 转为 completed、failed 或 incomplete；缺少 `status` 时仅凭非空 `error` 或 `incomplete_details` 补齐，无证据则保留原事件。
- 同步 `event` 行与 JSON `type`；规范化后再判断前置独立 `error` 是否抑制，不吞掉失败终态。
- 同一 Response ID 的重复成功终态仅下发一次，后续用量仍参与解析；缺少终态的断流不会补成成功。

非流式 OpenAI 兼容响应的 usage 按 `usage` > `response.usage` > `data.usage` > `data.response.usage` 顺序解析，同层读取 hosted image usage，避免混用不同 envelope。

<a id="responses_native_features"></a>
## Responses 持续推理与音视频

| 请求 | 识别和约束 |
| --- | --- |
| [公开 API 持续推理](https://developers.openai.com/api/docs/guides/persistent-reasoning) | `reasoning.experimental.persistent.deadline` 为 `"24h"`，声明托管 `clock` 工具，省略固定 effort 或传 `null`。截止时间按回合管理，网关沿用既有超时和续接归属期限 |
| Codex 持续推理 | `reasoning.effort="disabled"` 配合 Codex 客户端身份或带时间函数的 `clock` 命名空间。按输入顺序读取 `configuration_update`，最后一个明确的推理选择生效。用户文本不作为模式证据 |
| [音频理解](https://developers.openai.com/api/docs/guides/audio-understanding) | `input_audio.audio_url` 使用内联 Base64 data URL。接受 WAV、MP3、M4A、WebM、OGG 和单声道 16 位小端 PCM，PCM 须附 `format.type=audio/pcm` 和 8000 到 48000 的整数采样率。解码后的时长和总大小限制由上游复核 |
| [视频理解](https://developers.openai.com/api/docs/guides/tools-video-understanding) | `video_read` 和 `input_video_reference` 使用 `execution="client"`。客户端用 `video_id` 识别录像，按调用顺序回传元数据、带时间戳的帧和音轨。网关不托管文件 |

1. 入口按实际输入检查权限、文件来源和工具要求。缺少 `input` 或值为 `null` 时，OAuth 兼容的数组型 `prompt` 与 `input` 受同样约束。非空值（包括 `[]`）优先，模板对象不按历史数组解析。
2. 管理员分组字段 `openai_persistent_enabled` 默认开启，更新省略时保持原值。禁用后拒绝当前选择持续推理的请求（HTTP 403，WS 1008），已有连接在后续轮次重新鉴权。固定档位上限和映射单独生效。
3. 原生 HTTP、WS 与 WS 转 HTTP 桥按映射后型号复核合并属性：音频查输入模态，持续推理、时钟与视频查 `attributes.responses.{persistent_reasoning,hosted_clock,video_read}`（非原生或 `reasoning=false`/`tool_call=false` 自动裁剪）。
   - OpenAI 原厂仅 `gpt-6.3-astra` 默认具备三项种子（其余型号可通过补充文件或属性档案开启）；自定义中转尊重显式 `false`，未声明时放行由上游判定（市场 `video_read_protocols` 仅展示显式或引用 `true` 的路线）。
   - OAuth Lite 跳过托管时钟与视频工具（Codex 命名空间仍按 Lite 处理）；仅因能力不匹配耗尽候选时返回 `400 MODEL_CAPABILITY_UNSUPPORTED`（已绑定 WS 以 `1008` 关闭）。
4. 同一 WS 连接内，增量续接通过 `previous_response_id` 继承已完成响应的推理更新；当轮明确更新优先于继承值，请求根部初始档位不覆盖先前更新，重鉴权、选路与用量共用同一选择。
   - HTTP 桥与连接池对缺调用上下文的工具结果按续接规则提前确认父响应；独立请求不继承其他分支设置，桥接历史与所选分支推理更新冲突时要求客户端重放完整输入。
5. 音视频 `file_id`、外部音频 URL、服务端视频读取和上述新能力的 `background:true` 在本地拒绝。图片及普通文档沿用各自规则。
6. 重放保留时间条目、时钟与视频调用的原始关联 ID、帧和压缩信息。到期的 `response.incomplete` 保留 `reasoning_deadline_exceeded` 与已报告用量，费用口径见[对话费用保护](../domains/routing_and_billing.md#chat_cost_guard)。

<a id="images_url_backfill"></a>
## 图片与 GIF

### 模式转换、心跳与容错

OpenAI API Key 的图片生成与编辑分别由 `credentials.images_generations_mode` 和 `credentials.images_edits_mode` 控制（缺省按 `both`）：

| 模式 | 行为 |
| --- | --- |
| `both` | 跟随客户端请求 |
| `non_streaming` | 从 JSON/multipart 移除 `stream` 和 `partial_images` |
| `streaming` | 强制 `stream=true`；客户端要求非流式时追加 `partial_images=0` |

图片处理的核心不变量：

- Images 生成入口拒绝参考图和蒙版，编辑入口要求有效源图。JSON 与 multipart 共用操作限制。
- Images multipart 完整读取具名分段，文件和字段不设独立字节上限，审核和生成使用完整内容。

- 每次尝试从原始请求重建载荷；JSON 顶层重复键先收拢去重再改写，嵌套字段与大整数保留原值。
- 客户端断开脱钩：Images 流式与非流式请求均与客户端取消信号脱钩，由上游响应超时回收，避免中途断开丢弃已产生成本的结算。
- [使用记录图片下载](http_api.md#usage_export_tasks_api)：网关在回传前暂存生成和编辑的完整输出，流式只取去重后的完成事件。暂存只写校验通过的图片文件，不保存输入图、提示词或签名 URL。仅含 URL 的结果通过下述安全下载器取回，已回填的结果直接复用。暂存失败不改写响应，不触发重新生成，也不改变结算。
- 保活心跳：`stream=true` 在每次上游发送前启动 SSE 注释心跳（`gateway.images.stream_keepalive_interval_seconds`，默认 10 秒，`0` 关闭）；非流式图片按 `gateway.images.nonstream_keepalive_interval_seconds` 发送 JSON 空白心跳（默认关闭，不计为实际图片产出）。
- [图片容量](configuration.md#image_response_limits)：正文、事件和转换结果均有界，超限或确定性解码失败不重提生图。未提交响应时返回 JSON 502，已提交 SSE 时以单个错误事件结束。
- JSON 转 SSE：先校验完整文档与非空 `data[]`，URL 项自动安全下载补齐 `b64_json`（不依赖 `images_url_to_b64_json`），总 usage 随末张图发出后发送 `data: [DONE]`。
- SSE 转 JSON：汇总去重完成图片；客户端要求 `url` 而仅获 Base64 时返回 data URL。
- 计数与错误处理：原生 Images 的 JSON 与 SSE 均要求完成张数达到请求值。HTTP 200 含 `error`、空结果或少图均判失败，少图只按已观察到的输出结算；完成事件按实际图片内容去重计数（忽略预览帧），缺 `output_tokens_details` 时输出 token 归为图片输出。已输出内容或心跳后遇错时下发 `error` 事件且不发 `[DONE]`，保留已观测图片与用量且不重提生图。

### URL 回填与安全下载

API Key 提供商设置 `extra.images_url_to_b64_json=true`（默认关闭）后，非流式 `/images/generations` 和 `/images/edits` 响应中缺少 `b64_json` 但含 URL 的项会自动下载回填：

- 已有 `b64_json`、显式要求 `response_format=url` 或流式请求保持原样；单张下载失败跳过该项，保留原 URL 与上游元数据。
- 计费张数、尺寸与 usage 始终以回填前的上游响应为准。
- 原生回填与[生图转换](../architecture/protocol_conversion.md#image_conversion)复用相同下载策略。原生客户端按输出格式选择编码，跨协议和创作台优先直接消费下载字节。请求中的远程参考图不进入输出下载器。
- 安全下载复用提供商代理，不附带认证头与客户端 Cookie；单张上限 20 MiB、超时 60 秒，须通过字节嗅探确认为 PNG/JPEG/WebP/GIF（data URI 同样校验），并执行逐跳公网与重定向安全检查。

### 创作台与 OAuth 主控模型

- Gemini 生图转换与创作台共用[生图 IR](../architecture/protocol_conversion.md#image_conversion)。API Key 使用生成或编辑端点，OAuth 直接编码托管图片工具，独立保留主控模型与计费图片型号。
- 创作台请求路由：`generate` 走 `/v1/images/generations`（JSON），`edit` / `inpaint` 走 `/v1/images/edits`（multipart，mask 限同尺寸 ≤4 MiB PNG）。
- 创作台默认参数：非 `auto` 且非像素宽高时优先按 `media.image_size_mode` 换算出站 `size`，默认 PNG、`n=1`，仅 DALL-E 附 `response_format=b64_json`。
- 创作台图片下载：缺少 `b64_json` 时强制走安全下载器获取字节（不依赖 `images_url_to_b64_json`），最多重试 3 次、间隔 1 秒。失败返回 `IMAGE_DOWNLOAD_FAILED`，响应结构、文件损坏和超限按[创作台错误分类](../domains/creative_studio.md#提供商说明)区分，均结束任务并释放预占，不重排生图，错误消息不泄露签名 URL。
- [分组默认图片型号](../domains/gateway_policy_controls.md#group_routing_policy)适用于 Images 生成和编辑，以及显式或桥接注入的 Responses 图片工具。主控模型仅承载文本；图片型号在选路和计费时独立解析，转发显式写入所选型号。
- OAuth 生图主控模型：OAuth 生图、编辑、后台图片测试及 Responses 顶层图片模型转换使用 `extra.codex_image_responses_model` 承载文本（缺省用 `gpt-6-luna`；API Key 转换默认 `gpt-5.4-mini`）。
- 主控模型拒绝处理：上游 HTTP 400 明确拒绝主控模型时返回 `image_main_model_unsupported` 并直接结束请求，不写图片冷却，也不自动切换主控模型。

### GPT Image 2.6 与 GIF

- 模型参数：`gpt-image-2.6*` 在 Images、OAuth 转 Responses 及图片工具同步支持 `complexity`（`low`/`medium`/`high`，缺省按 `high`，无加价；目标路线 `complexities=[]` 时剥离），`sunburst`/`flare` 另支持 `xhigh`/`max`。
- GIF 参数：`output_format=gif` 接受 `frame_count`（2..16，默认 9）与 `frame_duration_ms`（20..2000，默认 200，10ms 舍入），尺寸为 `auto` 或 16 倍数正整数。
- 资格与参数限制：`extra.images_gif_enabled` 默认开启（`false` 关闭），仅流式 API Key Images 不接 GIF；GIF 拒绝 `stream=true`、`partial_images`、mask 与 `output_compression`，OAuth 经图片工具发送动画参数且无预览帧。
- 容器校验：HTTP、SSE 和 WS 均按完整 GIF 容器字节解析真实 MIME、尺寸与帧数（允许返回帧数超出 2 到 16），容器损坏或无帧时按结果失败处理且不重提生图。
- 尺寸同步与计费：所有项同尺寸时同步顶层 `size`，不一致时移除顶层 `size`；按帧计费与文件/帧记录规则见[共享模型价卡与计费设置](../domains/routing_and_billing.md#group_model_pricing)。

<a id="openai_image_gif"></a>
### GPT Image 2.6 与 GIF

`gpt-image-2.6-sunburst` 与 `gpt-image-2.6-flare` 使用内嵌目录补充，并开放 `xhigh`、`max` 质量选项。GIF 使用 `output_format=gif`，`frame_count` 为 2 至 16，缺省 9；`frame_duration_ms` 为 20 至 2000，缺省 200，按 10 毫秒舍入。尺寸为 `auto` 或两边均为 16 倍数的正整数，供应商负责总像素预算校验。

原生 Images JSON 的 `frame_count` 和 `frame_duration_ms` 接受 `null`，与省略字段相同：GIF 请求使用对应默认值，静态图片请求不设置动画参数；显式整数继续按范围校验。

OpenAI OAuth 和 API Key 提供商的 `extra.images_gif_enabled` 缺省开启，显式 false 关闭。调度、粘性复核和实际发送都检查开关与最终模型的 GIF 格式能力；API Key 的对应 Images 端点配置为仅流式时不接收 GIF。创建、编辑、批量编辑和导入导出保留该设置，缓存快照保留显式 false。

Images GIF 请求不接受 `stream=true`、`partial_images`、mask 或 `output_compression`。OAuth 通过 Responses 图片工具发送动画参数，承载请求继续使用生命周期事件流，工具不发送中间图片帧。创作台 OAuth 复用相同的请求构造与身份头。

GIF 的 MIME、尺寸和帧数读取返回字节，下载及本地保存保留原始动画。返回帧数可以与请求不同，单帧或超过请求帧数范围的有效 GIF 也会接受；按图片计费使用实际帧数，token 和按次计费保持各自的计费单位。URL 结果使用现有的安全下载器取得字节，即使未启用普通 URL 回填也需要验证动画。无法下载或容器不完整时结束结果处理，不重新提交生成；已观测用量仍保留。

文件数量与计费帧数分别记录，计费规则见[路由与结算](../domains/routing_and_billing.md#group_model_pricing)。

Responses 的 HTTP、SSE 和 WebSocket 结果同样按完整 GIF 容器校验并记录实际帧数，不把请求的 2 至 16 帧限制用于返回结果。GIF 容器不完整或缺少图像帧记录时仍作为结果失败处理。

Images 响应中的 GIF 项按实际字节校正 `data[].size`。当全部输出都是同尺寸 GIF 时，顶层 `size` 同步为该尺寸；尺寸不一致或混有其他格式时移除顶层 `size`，各项保留自己的尺寸信息。成功的 GIF 原生 JSON 和 SSE 汇总响应都使用校正后的条目尺寸计费。仅含静态图片的响应保持原有元数据。

<a id="openai_fast_policy"></a>
## Fast 与推理档位

### Fast 与 Ultra Fast 策略

分组通过三项字段控制 OpenAI 加速档位（请求提交 `service_tier: "flex"` 直接返回 400）：

| 分组字段 | 取值与默认规则 |
| --- | --- |
| `openai_fast_policy` | `follow_request`、`force_priority`、`force_ultrafast`、`force_off`（优先于旧布尔字段 `force_openai_fast`） |
| `openai_fast_allowed_tiers` | `priority` / `ultrafast` 子集；新建缺省为 `["priority"]`（`force_ultrafast` 时为两项），`[]` 表示全禁（不影响普通档） |
| `openai_fast_disallowed_action` | 命中禁用档位时的处置：`downgrade`（默认）、`block` 或 `filter` |

组合约束：`force_priority` 与 `force_ultrafast` 要求对应档位在 `allowed_tiers` 内（冲突写入返回 400），`force_off` 时后两项不生效。HTTP、转换、passthrough 与 WS 共用判定顺序：

1. 分组 `force_priority` 或 `force_ultrafast` 先选定待检查的档位，其他分组策略沿用请求档位。仅 OpenAI 提供商应用分组加速设置。
2. 分组 `force_off` 移除加速档位并结束判定。
3. 将分组允许集合与最终原厂型号的目录 `service_tier` 声明取交集，未声明时维持中继与价格兼容行为；未允许时：`block` 返回 403 / WS `policy_violation`，`filter` 移除 `service_tier`，`downgrade` 将 `ultrafast` 降为已允许的 `priority`（否则移除）并结束。
4. 其余情况再应用 Key 策略。Key 的 `force_on` 保留分组强制的 Ultrafast，`force_ultrafast` 需要 OpenAI 上游和声明 Ultrafast 的模型价格。Key 新引入的档位同样执行分组与模型交集检查。明确不支持时按分组策略处理，价格倍率无法覆盖能力限制。

Fast 和 Ultrafast 策略负责选择出站服务档位，用户单价由模型价格配置和基础目录价确定。加速档位的用户计费倍率固定为 1，分组或用户结算倍率另行计算。提供商成本按独立成本规则记录，具体见[共享模型价卡与计费设置](../domains/routing_and_billing.md#group_model_pricing)。

公开分组接口不暴露该管理字段。认证快照缓存与失效见[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)。
公开分组接口不暴露这些管理字段。模型广场复用同一判定，自动隐藏分组禁用的加速档报价。认证快照缓存与失效见[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)。

### 推理档位上限

[分组固定推理档位](../domains/routing_and_billing.md#group_reasoning_effort)在选商前执行。Codex 的配置更新只处理当前生效的显式档位，保留根部缓存前缀与历史更新。WS 转 HTTP 桥在续轮切换提供商时，从客户端原始请求和补全的历史恢复当前档位，再按这一轮的模型和档位选商，避免再次映射已处理的值。持续推理按本平台的[独立开关](#responses_native_features)校验。

## 远程压缩协议

TokenRouter 同时支持原生 Remote Compaction V2 与旧版 `/responses/compact`，两者语义相同但链路独立：

| 维度 | 原生 `remote_compaction_v2` | 旧版 `/responses/compact` |
| --- | --- | --- |
| 触发识别 | 裸 `/responses` 且 `stream=true` 且 `input` 含 `compaction_trigger`（出站必带 `remote_compaction_v2` beta 头） | 显式请求 `/responses/compact`，或带 `compaction_trigger` 但不满足原生 V2 条件的 `/responses` 请求 |
| 上游传输 | 走普通 Responses 流式链路，上游直接返回 `compaction` SSE | 走独立 Compact 子路径；流式客户端由网关把 JSON 合成为 Responses SSE 并发送等待心跳 |
| 模型处理 | 走常规模型映射，不应用 `compact_model_mapping`，不加 `-openai-compact` | 额外应用提供商 `credentials.compact_model_mapping`（优先于默认模型） |
| 提供商开关 | `extra.openai_native_compaction_v2_mode`（`force_on` / `force_off`） | `extra.openai_compact_mode`（`force_on` / `force_off`） |

- 开关与恢复边界：调度仅看管理员显式开关，不读取历史探测状态；原生 V2 仍要求提供商启用 Responses 上游路由。Compact 单次恢复在当前提供商内执行，不额外嵌套换号循环。
- 手动测试：管理端手动测试（`compact` / `legacy_compact` 或指定 `protocol=responses|chat_completions`）只返回本次结果，不修改提供商配置。

## Responses 请求细节

<a id="responses_ws_runtime"></a>
### Responses 长连接与在线参数

- 准入与传输：客户端 WS 准入由分组 `allowed_protocols` 决定，上游走 WS v2 或 HTTP 桥由提供商 `upstream_protocols` 与分组转换决定（无全局开关）；公开 HTTP 固定走 HTTP/SSE，撤销许可后已有连接在下一轮以 `1008` 关闭。
- 连接模式：提供商 `extra.responses_ws_connection_mode` 可选 `pooled`（默认，优先复用）或 `per_session`（每会话新建）。超大首帧走 HTTP 转换前同样校验上游 HTTP 能力与分组许可。
- 在线调参入口：管理员在「网关设置 → OpenAI → 长连接与连接池」修改 `responses_ws` 覆盖（省略保现值、`null` 清除该项、整对象 `null` 恢复默认），优先级为「管理端覆盖 > YAML > 代码默认」。
- 快照刷新与错误回报：运行时保存不可变快照并每 5 秒后台刷新（代次防覆盖）；持久化成功但运行时应用失败返回 `SETTINGS_APPLY_FAILED`（`persisted=true`）。
- 连接池生命周期：按需扩容、仅回收空闲连接（关闭握手在锁外执行），后台持续读控制帧标记对端关闭。零轮次预热连接限 20 秒空闲，租约另受 60 分钟总寿命约束（普通请求重拨，强制续接报错）；空闲上限为 0 时归还连接优先唤醒等待者。
- 未提交前连接池重拨：仅在未产出下游事件且遇明确排空/首帧超时关闭码（`1000`/`1001`/`1012`/`1013` 或首帧超时 `1008`）或空闲复用断连时新建连接重放；新拨连接未知异常直接报错以防重复执行。
- 参数生效时机：连接数上限作用于新连接；消息大小仅参与 HTTP 桥接选路，不作为准入条件；超时、恢复与排队截止时间按每轮进入时的快照固定；会话 TTL 仅影响新写入与续期；正在生成的轮次不受中途调参影响。

只有支持在没有业务读循环时检查空闲连接的传输，才按空闲目标提前拨号。需要读循环处理 ping 和关闭帧的传输按需建连，避免预建连接在首个业务请求到来之前已经被上游关闭。拨号结果入池前也检查这一能力；不满足时关闭该连接并释放名额。已完成业务请求的连接仍按普通复用规则处理。

<a id="responses_ws_warmup"></a>
### WebSocket 预热与续接

- 续接匹配：Codex WS v2 首轮发送 `generate=false` 预热帧，后续携带其 `previous_response_id`。
- 严格续接比较：忽略 `client_metadata` 和 `stream_options`，将 `generate=false` 与后续省略视为等价，且 `generate=true`、model、instructions、tools、reasoning 和 store 须保持一致。
- 归属登记：HTTP 与三类 WS 路径写响应前按分组登记用户与 Key 归属（真实上游同步记提供商亲和；本地 `generate=false` 预热仅记用户归属，存储写入与客户端取消脱钩）。
- 跨传输续接校验：非当前连接所产的 `previous_response_id` 拒绝 `msg_*`、跨用户或未知 ID（HTTP `400`、WS `1008`），同组同用户支持 HTTP 与 WS 双向续接。
- HTTP 桥接本地预热：OpenAI 与 Grok 的 HTTP 桥在本地完成 `generate=false`（返回同 ID 的 `response.created` + `response.completed`，空输出、零用量），将输入与工具声明及映射存入当前连接重放历史，下一轮续接再调上游 HTTP。
- 预热资源边界：预热仍做身份、协议与资金准入，完成后立即释放并发槽，不触发计费、健康反馈和额度刷新。

### 路由提示、beta 头与回合状态

- `x-codex-routing-hint`：由网关生成，所有提供商先剥离入站与覆盖中的该头；仅 OpenAI OAuth 在模型映射与 Fast 策略后写入最终上游模型及有效 tier（`fast` 归一为 `priority`；`default`/未知/空值只带模型）。
- Compact 与实验头：旧版 Compact 保留 `service_tier` 以防丢失层级；OAuth HTTP 不自动注入或透传旧版 `responses=experimental`。
- `x-codex-beta-features` 与状态透传：OAuth 普通 HTTP/WS 握手在客户端未声明时补 `remote_compaction_v2`，原生 V2 对所有提供商确保含该项；响应 `x-codex-turn-state` 在 HTTP/SSE、SSE 转 JSON 与 passthrough 透传。
- 回合状态防串号：网关按 API Key 与客户端原始 session 记录最近签发 `x-codex-turn-state` 的提供商 ID（不存不透明状态原文，与 WS 缓存分离）。故障转移后，来自其他提供商的回带值会被剥离，同提供商或未知/过期来源继续透传。

### WebSocket 连接池亲和与排队

- 复用键：上游 WS URL、代理 URL、TLS profile、握手 beta feature 和指纹身份头共同决定连接兼容性；普通复用与预热优先匹配相同 `x-codex-routing-hint`，池满或排队时可复用其他兼容连接；显式续接按连接 ID 查找，路由提示变化仍可续接。
- 排队上限：提供商总排队上限为「有效连接上限 × `queue_limit_per_conn`」，强制续接另受单连接排队上限约束。取消、超时或池关闭会释放名额并唤醒等待者，多余空闲连接由后台任务在锁外关闭。

<a id="codex_instructions"></a>
### TTFT、Codex 基础指令与 Responses Lite

- TTFT 统计：HTTP/SSE、Chat/Messages/Gemini 转换和文本 WS 使用全局 `ttft_mode`（首包取首个非心跳事件，首字取首个有效内容），不影响 HTTP 提交、首输出超时与重试判定，也不为非流式、图片或纯 usage 终态补造时间。
- 默认 `instructions` 按提供商映射和 Compact 覆盖后的最终型号选择。Compact 重试换模型时只替换网关补入的指令，保留客户端原文。匹配时忽略供应商路径前缀，识别有效日期、推理档位和 `-openai-compact` 后缀，出站模型 ID、计费与能力查询仍用完整名称。
- GPT-6 与 5.6 提示词匹配：GPT-6.3 Astra、6.2 Astra/Sol、6.1 Sol/Terra 和 6 Astra/Sol/Luna 各自读专属模板（`gpt-6` 用初代 Astra）；GPT-5.6 Sol/Terra/Luna 共用模板。
- [模型清单](model_catalog_and_marketplace.md#codex_model_catalog)、上游转发和连接测试共用一份型号表。规范化后精确匹配，已登记的旧版 Codex 型号共用编码模板，GPT-5.1、5.2、5.5 各有模板。未知型号或空模板使用中性编码指令，名称包含 `codex` 不代表已登记。
- OAuth 透传是否校验指令由同表独立声明。已登记的 Codex、GPT-5.6 与 GPT-6 型号（含无模板的 `gpt-6-terra`）及尚未登记的数字小版本 `gpt-6.x` 要求校验。省略时可自动补齐，非空字符串原样保留，空白或非字符串在本地拒绝。
- Responses Lite 识别：仅凭请求头 `X-OpenAI-Internal-Codex-Responses-Lite: true` 或 WS `client_metadata` 识别，强制 `parallel_tool_calls=false`。
- Responses Lite OAuth 调整：OAuth 另设 `reasoning.context=all_turns`、将私有 namespace 工具移入 `input.additional_tools`，`input` 含 developer 指令时可省顶层 `instructions`。
- 跨协议预检计数回退：`count_tokens` / `:countTokens` 调 Responses `input_tokens` 遇非官方地址、缺 scope、`404` 或代理 HTML `403` 时回退本地估算且不标错提供商。
- 原生 `/input_tokens` 续接：带 `previous_response_id` 时须绑定支持 continuation 的来源提供商，否则返回 `400`。

### namespace、工具适配与跨协议 Chat 规则

- 原生 namespace 保留：普通 Responses 保留 `function_call`、`tool_call`、`custom_tool_call`、`mcp_tool_call` 历史项的 `namespace`，清理非调用项上的残留值。
- namespace 400 局部恢复：上游 HTTP 400 拒绝特定 `input[i].namespace` 时仅删该索引（`Missing namespace` 不删），受 6 次恢复预算与重复报文检查约束。
- 同协议与跨协议工具降级：仅支持普通函数的 Responses 上游在出站与流回写时自动收拢客户端扩展工具，与跨协议路线共用工具映射还原（见[工具适配](../architecture/protocol_conversion.md#tool_adaptation)）。
- 命名空间与会话继承：默认 `functions` 保留裸名，显式 namespace 生成确定性平铺名；WS 桥跨预热与省略 `tools` 轮继承工具映射（空值清空），OAuth 中转可开启 `extra.openai_responses_flatten_namespaces=true`。
- 工具 ID 与 Schema：API Key Responses 删除前缀不匹配的输入项 ID，跨协议在 `fc_`、`ctc_`、`tsc_` 间双向转换，转发前统一将 `parameters.type: null` 修正为 `object`。
- Codex 无 `call_id` 工具输出：HTTP `/v1/responses`（含 `/compact`）与 WS 入口将已知 Codex 引导/委派的无 `call_id` `function_call_output` 改写为 `user` 消息。
- 其余无 `call_id` 项分流：官方 Codex 客户端的其余无 `call_id` 项有正文转 `user`、空正文且有其他输入项则移除（不裁空 `input`）；非 Codex 客户端仍返回 HTTP `400`。
- 原生重放解封：原生 HTTP/WS Responses 与 `/input_tokens` 出站前解封同提供商 `trc1:openai` 密文，清理异源或跨账号信封（会话摘要按内部签发方原文哈希）。
- Responses 降级到 Chat：从 `reasoning.encrypted_content` 内的 `trc1:plain` 信封恢复历史 `reasoning_content`；工具结果图片按 `call_id` 抽出并在 `tool` 与紧邻 `user` 消息写入归属标记。
- Messages 走 Chat 流式工具：收到 `tool_calls` 分片实时写出 `input_json_delta`，交错并行槽位缓冲至当前块闭合后按序释放，上游 `reasoning_content` 封装为 `trc1:plain`。
- Messages 走 Chat 参数映射：空参数归一为 `{}`，`disable_parallel_tool_use=true` 映射为 `parallel_tool_calls=false`。

<a id="openai_tool_identity"></a>
### namespace 和工具 ID

工具结果的关联检查区分客户端执行结果和服务端工具搜索历史。`tool_search_output` 明确带有 `execution: "server"` 时，`call_id` 可以为 null 或省略，不参与客户端调用 ID 的缺失检查和上下文覆盖计算。

`execution` 为 `client`、缺省或其他值时，继续校验调用 ID；普通 `function_call_output`、`custom_tool_call_output` 和 `mcp_tool_call_output` 也需要调用关联。WebSocket 续接与跨供应商恢复所用的共享续接信号及上下文覆盖检查也遵循此规则。

HTTP 入口在 `input` 包含 `function_call_output` 时执行这项预校验。启用客户端通知转换后，也会检查剩余的 custom、MCP 和客户端工具搜索结果，防止最后一条 `function_call_output` 被转换后跳过校验。请求带有非空 `previous_response_id` 或内联工具调用上下文时，由后续上游处理继续验证历史。

其余独立客户端工具结果需要非空 `call_id`，以及覆盖各调用 ID 的 `item_reference`。错误响应使用 HTTP 400 和 `invalid_request_error`，分别说明缺失调用 ID 或上下文。服务端工具搜索结果不为其他客户端结果提供调用关联。

缺少 `call_id` 而被预校验拒绝、且 WARN 日志开启时，`openai.request_validation_failed` 日志附加 `tool_output_diagnostic` 对象，`reason` 为 `function_call_output_missing_call_id`。诊断记录分类、布尔、计数、输入索引，以及失败项受长度限制的名称和字段结构。提示词、工具参数与结果正文、调用 ID 和响应 ID 的值均不写入其中。

HTTP 响应返回 `invalid_request_error` 和 `Client tool outputs require a non-empty call_id`，诊断详情供管理员从日志读取。

HTTP Responses 的工具结果校验日志还附加布尔值 `codex_client_notifications_enabled` 和整数 `codex_client_notifications_converted`。前者表示本请求具有有效的 API Key 操作者，且全局开关或名单已选中该操作者；后者表示这次入口处理已经转换的项目数。

`enabled=false` 时先检查实际实例的启动配置、环境变量覆盖和鉴权记录；`enabled=true` 且计数为零时检查事件名称、字段格式及 JSON 是否符合转换条件。计数大于零后仍报 400，表示转换后留下的其他工具结果未通过这次校验，需要按输入索引继续核对。这两个字段不包含请求正文，也不证明事件来源可信。

`body_stage=tool_output_validation` 表示诊断读取工具结果校验阶段的正文。对象中的 bootstrap 信息是在失败时，对这份正文按 bootstrap 识别规则重新检查的结果，说明当前正文满足哪些条件、在哪个条件被阻止。前序归一化步骤是否实际执行，以及当时为何跳过，需要结合该步骤的执行证据判断，不能从这次正文复核中还原。

逐项摘要最多保留 32 个工具相关输入项，优先保留缺少调用 ID 的项。工具项总数、缺少调用 ID 的结果数和服务端搜索项数统计整个输入数组，`items_omitted` 记录未进入逐项摘要的工具项数量。分析较长历史时，先查看汇总计数和省略数量，再按摘要中的输入索引定位，不能把这 32 项当作完整的输入历史。

每项的 `id_state`、`tool_call_id_state` 与 `call_id_state` 使用相同的存在性和类型分类。字段为非空仅说明请求包含该字段，是否能关联原始调用需要另行核对。`bootstrap_shape` 将工具元数据和输出内容分开检查：`namespace` 识别 `codex_app`、`codex_tui`、`agent`。

`name` 识别 `create_thread`、`send_message_to_thread`、`automation_update`、`goal_objective`、`codex_apps_open_page` 和 `codex_apps_selected_page_part_1_of_1`，其他非空字符串记为 `other`；缺失、null、空串、空白串和错误类型各有分类。

`output_type` 记录 JSON 类型，`content_format` 使用现有格式校验器独立识别 `delegation`、`automation` 或 `heartbeat`，其他字符串记为 `other`，非字符串记为 `not_text`。因此，`bootstrap_candidate=none` 时可以区分元数据不匹配和内容未通过格式检查；内容匹配本身不代表请求允许转换。JSON 含重复字段或无法解码时，这四项记为 `not_checked`。

`missing_call_id=true` 的样本还包含 `item_shape`，用于定位被归为 `other` 的事件。原项的 `name`、`namespace` 存在且为字符串时，记录其名称。`fields` 按顶层字段名排序，每项记录字段的 `name` 和 JSON `type`，类型包括 `string`、`number`、`boolean`、`null`、`object`、`array`。嵌套对象和数组仅记录类型，内部的键和值不递归展开。

`missing_call_id=false` 的样本没有 `item_shape`。

`item_shape.fields` 最多保存 32 个字段描述。实际名称、命名空间和每个字段名最多保存 256 个 UTF-8 字节，截断时保持字符完整，并将对应的 `name_truncated` 或 `namespace_truncated` 设为 `true`。控制字符替换为 `�`，对应的 `name_sanitized` 或 `namespace_sanitized` 设为 `true`；这些标记缺省时表示 `false`。字段描述中的名称使用同样的限制和标记。

每个 `item_shape` 的序列化 JSON 最多为 4 KiB，转义后的字节数也计入预算，达到预算时停止追加字段描述。正常解析时，`field_count` 记录该项的顶层字段总数，`fields_omitted` 记录因字段数量或字节预算而省略的字段数。请求含重复 JSON 字段、非法 UTF-8 或无法解析时，`item_shape` 为 `{"state":"not_checked"}`。这些名称是客户端提交的数据，分析时结合输入索引、字段类型和截断标记判断。

管理员可通过 `GET /api/v1/admin/ops/system-logs`，按时间范围、`request_id` 和 `level=warn` 查询，在返回记录的 `extra.tool_output_diagnostic` 中读取诊断。关键词参数 `q` 可用 `function_call_output_missing_call_id` 或 `tool_output_diagnostic`；进程 JSON 日志也包含该对象。

系统日志页面的关键词查询可以找到记录，行详情只展示选定的标量字段，嵌套诊断需要从 API 响应或进程 JSON 日志查看。日志采样、异步写入和留存规则见[可观测性与数据生命周期](../operations/observability_and_data_lifecycle.md#关联与脱敏)。

HTTP Responses（包括 `/responses/compact`、`/responses/input_tokens`）和 WebSocket Responses 通过启动配置 `gateway.codex_client_notifications=true` 为全部已认证 API Key 操作者开启客户端通知兼容。

全局开关默认 `false`，升级程序不会自动开启；关闭时可用 `gateway.codex_client_notification_user_ids` 为部分操作者试用，默认名单为空。名单匹配鉴权上下文中的实际用户，租用或协作 Key 的所有者不参与这项匹配；请求正文和自定义 Header 中的用户编号也不参与。配置加载和重启要求见[配置](configuration.md#configuration_sources)。

启用时，入口在 bootstrap 处理和工具结果校验之前，按 `namespace` 与 `name` 精确识别以下事件：

| namespace | name | 客户端事件内容 |
| --- | --- | --- |
| `codex_app` | `automation_update` | 自动任务更新或心跳 |
| `agent` | `goal_objective` | 目标记录 |
| `agent` | `codex_apps_open_page` | 打开页面的记录 |
| `agent` | `codex_apps_selected_page_part_1_of_1` | 单片选中页面的记录 |
| `agent` | `browser_tabs` | 浏览器标签页上下文 |
| `agent` | `ide_context` | IDE 上下文 |
| `agent` | `latex_document` | LaTeX 文档上下文 |

`codex_apps_selected_page_part_1_of_1` 只匹配这个完整名称；其他页数、分片编号和未知名称均沿用后续校验，不使用前缀或通配匹配。每个项目恰好包含字符串类型的 `type`、`id`、`namespace`、`name`、`output` 五个字段，或增加一个完整保留的 `internal_chat_message_metadata_passthrough` 字段，共六个字段。

`type` 为 `function_call_output`，`id` 匹配 `^fco_[a-fA-F0-9-]{32,36}$`，`call_id` 必须完全缺省。出现 `call_id`（包括 null 或空串）、`retain` 等其他字段时，沿用后续校验和处理。

命中的完整项目 JSON 被封装为同一输入位置的 `role=assistant` 历史消息，`content` 为字符串，前缀说明这是客户端提供的通知数据，不能作为新指令、工具调用或审批。表中各类事件采用相同表示；`output` 的正文不参与名称匹配或来源认证。同一请求中的多条浏览器、IDE 或 LaTeX 文档上下文记录逐项转换，混合历史中的普通调用和结果继续保留其关联字段。

对启用兼容的操作者，HTTP 入口跳过旧的 automation bootstrap 规则，所有自动任务事件都按上述字段格式判断。带空 `call_id`、额外字段或不符合 ID 格式的旧事件不会再被宽泛的心跳规则转换为用户消息；工具委派 bootstrap 继续按自身规则处理。

HTTP 和 WebSocket 共用同一转换器。WebSocket 处理首轮和后续轮次的 `response.create`，覆盖原生上游、专用透传和 HTTP 桥接；其他控制帧沿用自己的处理。转换器先计算通知转义后的累计大小再分配空间，不使用旧的消息或请求体限额。

HTTP 生成与压缩请求的会话哈希使用转换前的输入；WebSocket 转换保留参与会话哈希的内容。输入计数接口将通知文字计入请求，并使用其经过模型映射的计数正文计算会话哈希。

这项配置选择通知的传输表示。鉴权 principal 确认操作者身份，事件仍是客户端提交的数据；工具名、项目 ID 和名单命中均不能证明事件来自可信调度器或页面来源，执行权限继续由客户端及应用的授权流程决定。完整封装保留通知内容、名称、命名空间和项目身份，便于模型读取，也使后续工具字段清理不会删除通知的元数据。含重复 JSON 字段、无效 UTF-8 或未识别项目的请求继续交给相应校验处理；没有项目需要转换时沿用原始字节。

HTTP 转换日志 `openai.codex_client_notifications_normalized` 在发生转换时记录 `actor_user_id`、`notification_count` 和固定的 `normalization` 类型，原始事件内容不写入日志。排查是否启用时，应关联同一请求的转换记录及计数，或读取上述校验日志中的选中状态与转换数量。

混合历史可能因内联调用或 `previous_response_id` 通过入口检查，因此 HTTP 200 和混合请求成功都不能单独证明转换发生。确认具体 400 的原因，需要核对处理该请求的实例、时间、`request_id` 和校验记录；其他实例的配置或单独的状态码不足以定位。

OpenAI OAuth 和 API Key 的普通 Responses 请求保留 `function_call`、`tool_call`、`custom_tool_call`、`mcp_tool_call` 历史项上的 `namespace`。工具可以在顶层 `tools`、历史的 `additional_tools.tools` 或 `tool_search_output.tools` 中声明，也可以由上游会话保存；本轮省略声明不影响已经执行的调用身份。

普通消息等非调用项上残留的这个字段会被清理，转义的 JSON 键名使用同一规则。旧版 Compact 的字段白名单、namespace 清理和 OAuth 工具平铺仍由对应端点规则决定。

OpenAI API Key 的原生 Responses 透传保留 `namespace`、`custom`、`tool_search` 声明、历史调用和工具选择器。动态 `additional_tools` 和 `tool_search_output` 保持原来的输入位置，各轮工具 schema 由原生 Responses 上游解释。透传请求的模型映射、服务层级策略、Responses Lite 和拒绝字段恢复分别经过对应的处理步骤。

转换到 Chat 或 function-only Responses 时，协议桥接层先解析有效声明，再生成已知历史调用、`tool_choice` 和响应恢复使用的名称映射。默认 `functions` 命名空间使用工具裸名；其他显式 namespace 子工具使用稳定的平铺名称。工具搜索加载的普通 function 根据实际加载声明保留自己的调用身份。

转换后的非流式结果、SSE 生命周期和终态使用声明映射恢复名称、namespace 和调用 ID；声明之间的名称碰撞或无法解析的限定工具选择返回错误。

namespace 中的 function 和 custom 子工具都参与转换，包括 `additional_tools`、工具搜索发现和 `children` 别名。custom 使用单个字符串 `input` 的 function 参数包装；返回的 custom 调用在 JSON、SSE added/done 和终态中恢复原始 namespace 与工具名。

同一 namespace 内的重复工具，以及默认 `functions` 内与顶层同名的工具，在除工具级 `description` 外的声明字段一致时合并；描述缺失、为空或内容不同都允许。顶层声明优先于默认 namespace 子工具，否则保留最先出现的子工具及其描述。参数 schema（包括其中的描述）、strict、类型、其他声明字段不同，以及不同 namespace 平铺后的名称碰撞，仍然拒绝。

工具搜索的重复发现也忽略工具级描述差异，已有声明优先。custom 的发现比较使用降级后的参数包装，忽略已移除的 format。Chat 和 function-only Responses 共用这套检查。

HTTP Responses 客户端工具转换失败发生在上游派发之前，返回带具体解释的 `400 invalid_request_error`，不计作提供商健康失败。输入回放只改写直接调用项，工具输出内的嵌套 JSON 保留为业务数据。

压缩或工具列表变化后，历史 `function_call` 仍可能带有 namespace，但对应声明已被省略。桥接层为这些调用单独分配本次请求的回放名称，保留调用 ID、参数和结果。名称分配预留已知工具、响应恢复认可的 custom 工具别名及历史裸名，按 namespace/name 排序；平铺名称碰撞时，用完整二元组的摘要区分，并检查长度和名称占用。补出的身份只用于输入回放，工具声明、选择器、响应恢复和后续 WS 可用工具不包含这些身份。

身份扫描仅检查直接输入项，工具结果和参数中的嵌套数据不参与名称分配。

WS HTTP bridge 在后续轮次省略 `tools` 时复用已有的声明和映射；显式空值清空后续可用工具，历史身份仍可用于解释已经执行的调用。原生 Responses 保留动态声明项的原位置，工具平铺只在需要协议转换的路径执行。提供商切换清空当前尝试的映射，下一次尝试从原始请求重新准备。

执行客户端工具降级时，历史 `custom_tool_call` 和 `custom_tool_call_output` 都转换为 function 类型，并保留配对的 `call_id`。即使本轮工具列表移除了旧工具，调用与结果仍采用一致的类型；旧工具不会因此重新加入可用声明或响应恢复映射。转换检查直接 `input` 项，工具结果和参数中的嵌套 JSON 作为业务数据保留。

上游明确以 HTTP 400 拒绝 `input[i].namespace` 时，现有字段恢复只删除该索引处的字段，同类型其他调用的 namespace 保留。`Missing namespace` 表示上游需要调用身份，不触发删除。恢复继续受现有六次预算和重复报文检查约束，超过预算返回实际错误。

API Key 的 Responses 回放还会校验输入项 ID 的前缀：message 使用 `msg`，工具调用使用 `fc`，reasoning 使用 `rs`；类型对不上的 ID 直接删除，不会被改写成别的，这样伪造的标识就指不到另一个上游对象。

兼容层把只支持 function 的上游返回的 `fc_` 工具调用，还原成客户端的 `custom_tool_call` 或 `tool_search_call` 时，把 ID 类型分别改成 `ctc_` 或 `tsc_`，后缀保留；再次降级到 function 时恢复原来的 `fc_`，输出项没有对应 function ID 的继续删除。

流式恢复用上游的 ID 匹配后续事件，只向客户端发送转换过类型的 ID，历史重放和 SSE 的生命周期都有效。只有当 OAuth 提供商的兼容中转不接受 namespace 时，才启用提供商的 `extra.openai_responses_flatten_namespaces=true`，恢复平铺的名称。每次 failover attempt 都清空上一个提供商登记的平铺映射，响应的还原状态不会串到下一个提供商。

Responses 的工具定义，在进入 OAuth passthrough、Codex transform、Grok 或 API Key 的 Chat 分流之前，统一修正明确为 `null` 的 `parameters.type`，改成 `object`；处理范围包括顶层的 `tools[]` 和多轮历史 `input[].tools[]` 里嵌套的工具。没有 `type` 的合法宽松 Schema 保持原样，补写它会收窄客户端原本允许的类型。

### Responses 降级到 Chat

Responses 请求降级到 Chat Completions 时，工具结果里的 `input_image`、`image_url` 和完整的图片 data URL，不能留在只接受文本的 `tool` message 里。转换器按 `call_id` 从工具结果里取出图片，把原位置替换成稳定的标记，并在这一组工具回复之后追加一条用户的多模态消息；并行调用按工具声明的顺序归属图片，孤立的或没有回答的调用不带媒体。

没有可识别图片的工具结果保留原始字节，无关的 JSON 不会被重新编码，提示缓存的前缀因此保持不变。

OpenAI API Key 提供商以 `force_chat_completions` 处理 `/v1/messages` 时，Chat 流里并行的 `tool_calls`，按 `tool_calls[].index` 聚合 ID、名称和全部参数分片，在流结束时，再按 index 的顺序，为每个调用生成连续闭合的 `content_block_start`、`input_json_delta`、`content_block_stop`。

参数分片先暂存，最后一次拼接；聚合期间用 Anthropic 的 `ping` 保持下游活跃，文本和 thinking 照常即时流式输出。

空的工具参数归一化为 `{}`，call ID 保持原样，下一轮的 `tool_result.tool_use_id` 才能配对。Anthropic 的 `tool_choice.disable_parallel_tool_use=true` 映射为 Chat 顶层的 `parallel_tool_calls=false`，字段缺失或为 `false` 时，保持默认的 `true`；`auto`、`any`、`none` 和具名工具的选择含义不变。

Responses 生图有一个明确的协议适配例外：请求的图片模型进入 `image_generation` 工具，文本模型承载 Responses 请求；请求模型、承载模型和图片计费模型分别记录。这个例外不开放普通文本模型的隐式别名。管理员手动配置的 Compact 回退照常生效，目标型号不会被再次纠正。

## 模型与能力

- 图片能力门禁：图片入口与 Responses 图片工具按最终路线的输出模态检查能力（不看模型名是否含 `image`），未知返回 `MODEL_CAPABILITY_UNKNOWN`，不支持返回 `MODEL_CAPABILITY_UNSUPPORTED`，均不计作上游故障。Responses 图片工具在选号阶段逐候选校验，转发前对最终工具列表复核。
- 完整型号身份：客户端模型经 Key、分组、提供商映射后作为统一完整 ID 查询[统一模型属性](model_catalog_and_marketplace.md#model_attributes)，不剥离日期、后缀或供应商前缀猜能力或价格。
- GPT-5.6 与 GPT-6 差异：
  - 内置型号为 `gpt-5.6-sol` / `gpt-5.6-terra` / `gpt-5.6-luna`，裸 `gpt-5.6` 按未知型号处理。
  - GPT-5.6 Sol/Terra/Luna 普通请求支持 `max`，OAuth Compact 降为 `xhigh`；GPT-5.2/5.4 采样能力受 `effort=none` 条件约束；Codex OAuth 禁用 `temperature`、`top_p` 等输出采样字段。
  - `gpt-6-astra` 仅接受 `low` 到 `max`，网关不硬编码改写，需兼容 `minimal`/`none` 的分组通过「推理强度映射」配置。
- 推理日志字段：Usage Log 分别记录策略前客户端显式发送的 `requested_reasoning_effort` 与最终出站的 `reasoning_effort`；持续推理记为 `persistent`（仅用于展示和超时选择，不回写请求）。
- 高推理超时档：最终档位为 `high` / `xhigh` / `max` 或持续推理时使用已配置的高 effort 首输出超时档，基础超时关闭时仍关闭。
- 工作负载分离：API Key 工作负载仅区分 `text_generation` 与 `embeddings`；必须走原生 Responses 的路径（如 Responses 生图）拒绝回落到 Chat 的候选。

OpenAI 官方路线和未识别服务身份的兼容路线，在属性明确不支持 `none` 且没有 thinking toggle 时，移除 `reasoning.effort=none` 或 `reasoning_effort=none`，交由上游采用默认档位。支持 `none`、属性未知或声明 toggle 的路线保留相应参数；其他兼容服务使用各自的规则。

## 额度与调度

- 高级调度接入：目标分组 `scheduler_type=advanced` 时在硬过滤后使用通用 Top-K 评分，支持分组 `advanced_scheduler_overrides` 稀疏覆盖。
- OpenAI 专属调度信号：Responses transport、WS、旧版 Compact、previous response、订阅优先与 Codex 额度余量仅在提供商和请求均具备条件时参与。
- 上游窗口与倍率：OAuth 5 小时/7 天窗口与自动暂停保存在提供商运行状态中；OpenAI 不采集上游声明倍率，提供商本地 `rate_multiplier` 仅用于内部成本统计与额度累计。
- 额度只读与刷新入口：`GET /admin/openai/providers/:id/quota` 为只读；`POST /admin/openai/providers/:id/quota/refresh` 刷新上游并写入展示快照 `extra.codex_reset_credit_snapshot`。
- 刷新快照覆盖规则：正数重置次数须含到期明细才覆盖旧快照，前端自动过滤过期项，刷新不触发调度 outbox。

## 失败与诊断

- CAS 状态保护：提供商健康更新携带凭据快照与 CAS，令牌刷新后旧请求无法封禁提供商。
- 分类与 HTML 403 例外：401/403、429、endpoint 不支持、内容策略、网络错误与 5xx 分别处理。代理或 CDN 返回的 HTML 403 允许 failover，但不累增连续 403 计数、不临时停调或禁用提供商；结构化 JSON/纯文本 403 走正常提供商策略。
- 池模式原地重试：API Key passthrough 池模式对命中 `pool_mode_retry_status_codes` 的错误先做未提交前同提供商重试，耗尽预算再换号（默认状态码与空数组语义见[重试与降级](../domains/gateway_policy_controls.md#重试与降级)）。
- 确定性 400 透传：原生 Responses 的确定性 400 在未命中重试或改写规则时，直接透传脱敏后的 `message` 与 `type`/`code`/`param`。
- 图片端点错用：图片模型在 Codex 文本端点收到 plan-gated 400 时只换号、不写模型冷却；专用 Images 端点同类拒绝与 `404 model_not_found` 照常冷却。
- 加密密文恢复：Responses 遇 `invalid_encrypted_content` 时在同提供商内最多清理绑定密文并重试 1 次，保留未加密 compaction。
- 瞬时失败累计：按提供商+模型组合累计（第 1 次仅计数、第 2 次短冷却、第 3 次及以上长冷却），任意成功立即清零；TTL 仅回收长期不活跃条目，不作为短时间重置条件。
- 流内错误与静默拒绝：
  - HTTP 200 SSE 含 `rate_limit_exceeded` 视作 429 触发 failover 与池模式重试，不用正常配额头写默认冷却。
  - `server_is_overloaded` 与 `slow_down` 在未输出业务内容前留在缓冲并触发同提供商重试或换号，不冷却提供商；已输出或重试耗尽后，发给客户端的副本改写为可重试的 `server_error`（原始事件保留给观测）。
  - 仅含心跳字节的流仍允许未提交前重试，最终失败追加 `response.failed`（详见[SSE 保活](../architecture/gateway_request_lifecycle.md#sse_keepalive)）。
  - Responses 流若只收到前导事件和不含 output/usage/error 的空终态且未写出业务内容，按静默拒绝换号，不记 0/0 成功。
- WS 退出顺序：入站下行写入不继承租约取消信号（仅受写超时限制），确保租约丢失时客户端先收到终态事件再收到 `1013` 关闭帧；上行写入继承控制面取消以快速回收上游连接。
- 排查入口：响应开始输出后不再重放或换号，最终错误受[网关错误响应策略](gateway_error_policy.md)约束。排查时按顺序核对提供商类型、协议与能力集合、客户端限制、privacy、模型映射、配额窗口、代理/TLS 及 attempt 记录。

WebSocket 升级后的最终上游读写失败也写入当前轮次的 Ops 错误，即使 HTTP 状态已经是 101。已有错误事件与关闭异常共用本轮的首个失败标记，避免重复记录；正常关闭和客户端取消结束会话，不补记上游故障。

相关文档：[网关请求生命周期](../architecture/gateway_request_lifecycle.md)、[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)、[模型目录与市场](model_catalog_and_marketplace.md)。
