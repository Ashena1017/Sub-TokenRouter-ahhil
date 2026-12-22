# 请求 ID 与请求查询

本文记录统一请求标识、上游标识采集、请求摘要内存批写、计费键去重及管理员请求查询规则。用量预聚合见[使用记录与运维预聚合](pre_aggregation.md)，迁移步骤见[版本升级说明](upgrade_notes.md#request_id_unification)。

## 章节导航

- [请求标识](#request_identity)：本地 UUID 生成、响应头保护与外部别名规则。
- [标识来源采集](#request_identifier_sources)：调用方 ID、上游请求头与响应 ID 的采集与归属。
- [记录与内存批写](#request_storage)：摘要字段、批写退避、停机排空与留存配置。
- [计费兼容](#billing_identity)：`request_id` 与 `billing_key` 的去重和历史兼容。
- [查询与权限](#request_query)：分阶段索引查找、执行计划回归与管理员页面。
- [网关请求归档](#request_archive)：按入口 ID 查找并解密入口请求、上游发送尝试和 WebSocket 消息。

<a id="request_identity"></a>
## 请求标识

- 生成与响应头：全局 HTTP 入口生成本地 UUID，网关复用并在提交正文、刷新和连接升级前强制写回 `X-Request-ID`、`X-TokenRouter-Request-ID` 和兼容头 `X-Sub2API-Request-ID`（浏览器经 CORS 可读），防止上游响应头覆盖本地 ID。
- 调用方别名：客户端传入的 `X-Request-ID` 与 `X-Client-Request-ID` 存为调用方别名；合法 `X-Client-Request-ID` 回显，缺失时回显本地 ID。别名仅用于查询，不绕过权限校验。
- 重试、WS 与异步任务：同一次 HTTP 请求的提供商重试/切换共用入口 ID；WS 每轮生成独立请求 ID（同轮重试复用，并关联连接请求 ID）；异步任务从稳定业务键派生统一 ID，重放得同值。

<a id="request_identifier_sources"></a>
## 标识来源采集

请求查询区分三类外部标识：调用方请求 ID（客户端请求头）、上游请求 ID（上游响应头）和响应 ID（协议解析结果，如 Responses `response.id`）。缺少分类证据的历史 `upstream` 别名标为「类型未记录」，不按前缀猜测。

- 上游请求头规则：提供商未配 `upstream_request_id_header` 时默认读上游 `X-Request-ID`；配置后仅读指定头，缺失或为空时不记录也不回退。`usage_logs.upstream_request_id` 沿用同一规则，修剪并按 UTF-8 安全截断至 128 字节（WS 轮次为空）。
- 逐次尝试隔离：每次上游派发固定提供商、尝试编号与头名，响应头到达及流解析到 `response.id` 时立即记录；后续空观测不覆盖，延迟响应按派发引用更新所属尝试。无上游响应的认证失败记为未编号记录，与已派发尝试分开展示。
- 媒体、WS 桥接与计数：
  - 图片/视频双向转换保留原派发引用；CDN 图片下载不新增模型尝试；视频状态查询与内容下载分次记录。
  - WS 转 HTTP 使用传输层派发编号，HTTP 内部重试重新计时（不混入前次被拒等待），整轮总耗时仍从轮次起点起算。
  - 发往上游的 token 计数在读体校验结束时记尝试终态；上游拒绝后改走本地估算仍保留失败尝试，纯本地估算不新增上游尝试。

<a id="request_storage"></a>
## 记录与写入

`requestlog` 保存到达正常运行服务的请求摘要，包括成功、拒绝、失败、取消和未完成请求。健康检查和 404 也经过记录入口。请求到达应用中间件之前的网络失败没有应用请求记录。

`request_records` 保存起止时间、状态、路径、认证后的归属、模型、失败阶段诊断、上游尝试和关联标识。完整提示词与报文按各业务既有的留存规则处理。未知凭据的请求保留管理员可查的摘要。已匹配 Key 的请求记录 Key 的行为用户和团队归属，认证权限由认证中间件判断。

HTTP 请求和 WebSocket 轮次的起止时间、总耗时和终态由各自入口记录。客户端断开时保留已观测的结束时刻，后台继续读取 usage 不延长这个生命周期。使用记录所属尝试的性能保存在 `usage_logs.timings`，详情利用现有批量关联查询读取，按 usage 行和尝试编号分别展示；不复制到请求摘要，不通过系统日志恢复历史值。

请求详情的文本 TPS 按 `billing_mode`、图片和视频输出计数及 `request_type` 判断是否适用，与使用记录列表共用计算方法。`usage_logs.media_type` 已在迁移 090 中删除，查询使用现存字段。

Ops 响应捕获中间件在释放池化状态之前恢复进入时的 writer。复合 Key 或模型恢复包装位于其内层，外层 access 与请求记录因此可以读取有效的最终 HTTP 状态。Responses 上游读取器在成功、失败或取消返回时，按响应携带的固定尝试编号记录终态；流内错误的 HTTP 状态可能仍为 200，但尝试结果为 failed。

尝试在派发上游请求时编号。失败后切换提供商保留原请求 ID、失败尝试及必要的连接阶段诊断，最终 usage 的指标只属于对应尝试。没有 usage 的鉴权、准入和连接失败继续仅保存请求诊断，阶段计时写入 `failure_timings` 及失败尝试的同名字段。历史 `record.timings` 不再读取。`usage_write_state` 区分待写入、确认写入、确认未写入、跳过和结果未知；写入操作本身的错误、时间及耗时属于诊断，不是上游性能。

确认写入也不改变已经记录的请求失败或取消状态。队列拒绝和后台写入异常保留必要阶段诊断，不备份内容首尾或整份性能快照；等待超时之后实际出现的 usage 通过普通关联查询展示，之前的超时事实继续可见。
## 记录与内存批写

`requestlog` 记录所有到达应用中间件的请求摘要（含成功、拒绝、失败、取消、未完成、健康检查与 404）；应用层之前的网络失败无记录。

### 摘要内容与性能口径

- `request_records` 保存起止时间、状态、路径、认证归属、模型、失败阶段诊断、上游尝试与关联标识；完整 prompt/报文遵循各业务既有留存规则。
- 客户端断连即固定已观测结束时间，后台继续读 usage 不延长该生命周期。
- 正常请求的性能保存在 `usage_logs.timings` 并按尝试编号关联展示；无 usage 的鉴权/准入/连接失败将阶段计时写入 `failure_timings`。
- 跨协议转换、客户端工具降级或 `trc1:` 重放尝试在 `attempts[*].protocol_conversion` 记录有界模式、协议对、方言与损失计数（含无 `usage_logs` 的失败尝试与预检计数，见[信息丢失上报](../architecture/protocol_conversion.md#loss_accounting)）。
- `usage_write_state` 区分待写入、确认写入、确认未写入、跳过与结果未知，写入自身异常属于诊断，不改写请求的失败或取消终态。
- `running` 表示尚未落终态（执行中或异常退出中断）；创作台详情直接联查任务表状态；Grok 视频轮询在计费认领前按 `done`/`failed`/`expired`/取消同步摘要终态。

### 批写参数、失败退避与留存

| 机制 | 参数或行为 |
| --- | --- |
| 内存缓冲与批写 | 每 20ms 批写最多 256 条，缓冲上限 4096（同 ID 按版本合并）；满时调用侧同步写库；入队前清理空字符并按 UTF-8 截断 |
| 失败退避 | 每次写超时 5 秒；批写失败同窗口逐条重试。JSON 错误或 PG `SQLSTATE 22` 确认不可存后丢弃并累计故障；其余错误保留快照并将批写间隔拉长至 1 秒，成功后恢复 |
| 停机与健康 | 正常关机等待同步写并排空缓冲；停机后新快照同步写。`/api/v1/admin/requests/health` 暴露待写数与累计故障；DB 不可用时按本地 ID 可查本机待写摘要 |
| 留存配置 | `request_log.retention_days`（默认 30 天，0 取默认，修改需重启）；独立清理任务管理，备份随 Ops 日志选项控制 |

<a id="billing_identity"></a>
## 计费兼容

- 新使用记录的 `request_id` 存统一请求 ID，`billing_key` 存资金去重值（账本与去重表的既有 `request_id` 仍指计费键，外部别名不替代计费键）。
- 使用记录按 `(COALESCE(billing_key, request_id), api_key_id)` 去重，兼容历史 `billing_key` 为空的行，保证任务跨版本重放共用同一条用量。
- `client:`、`local:`、`generated:` 等历史前缀由查询兼容读取，不靠字符串相似度猜测映射。

<a id="request_query"></a>
## 查询与权限

- 接口与角色：管理员经 `GET /api/v1/admin/requests?request_id=...` 或 `/:request_id` 查询（单次最多 100 条并带 `has_more`），系统模型请求可按父测试 ID 关联多次尝试。普通用户仅可按 ID 筛选本人使用记录，请求 ID 不授访问权。
- 分阶段索引查找：`request_lookup_ids` 优先主键命中本地 ID（命中时不展开同名外部别名），未命中再查调用方、计费键、上游 ID 与历史日志，产出候选数组供摘要、用量、错误、审计（`(request_id, created_at DESC)` 索引）共享 `= ANY(...)` 查询，并解析父请求关联子记录。
- 执行计划约束：详情用量查询按请求 ID、上游 ID、父 ID 三个分支先取轻量化候选并去重、过滤权限、统一排序截断最新 101 行后再回表，避免表达式索引缺统计时退化为时间索引大范围扫描；回归测试用 `auto_explain.log_nested_statements` 验证实际扫描行数。
- 详情回退与跨表筛选：`/admin/requests` 关联失败阶段、用量计时与 `protocol_conversion`（`request_records` 过期回退 `usage_logs.protocol_conversion`），并回查 `provider_names`（含软删）。各列表按请求 ID 筛选时忽略日期，汇总与导出同此。

<a id="request_archive"></a>
## 网关请求归档

设置 → 功能开关中的「留存完整请求」默认关闭。开启后，新进入网关的请求在本机创建加密归档。关闭后新请求沿用原来的摘要，已连接的 WebSocket 停止记录后续消息。其他实例每分钟刷新一次设置。

归档根目录取 `DATA_DIR`，未设置时取 `storage.dir`，其下为 `request-captures/<UTC 日期>/<入口 UUID 前两位>/<入口 UUID>/`。用响应中的 `X-TokenRouter-Request-ID` 查找；WebSocket 多轮请求使用连接的入口 ID。每个分区跟随 `request_log.retention_days`，按整 UTC 日清理。归档只经主机文件系统读取，目录权限为 `0700`，密钥与归档文件权限为 `0600`。

在 `request-captures` 目录内，用支持混合密钥的 age（已验证库版本 1.4.0）执行 `age -d -i identity.txt <归档路径>/ingress.json.age` 读取入口信息。每次上游 HTTP 尝试另存 `*-upstream.json.age`；`headers` 是交给传输层的头，`written_headers` 是传输编码器报告的头，包含其生成的字段。

`upstream_request_id` 可用于同直接上游对账。正文文件名在 `body.file` 中，用同一命令解密；`body.complete` 指示读取是否完整。WebSocket 的 `*-client-message` 与 `*-upstream-message` 记录解码后的消息类型与原始应用数据。生成图片后，为交付结果而发起的图片下载不进入请求归档。

上传的正文、文件和提示词按原始字节保存，已识别的鉴权头与 URL 查询凭据保存占位符。提前拒绝、部分读取或归档失败的请求可能只有部分正文。HTTP 入口记录应用收到的字段，归档边界止于本机到直接上游的传输；TLS 密文、HTTP/2 压缩帧和中继随后发往其他服务的请求不在此范围。
