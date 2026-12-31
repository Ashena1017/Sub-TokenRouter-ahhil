# 使用记录与运维预聚合

本文记录 Usage 与 Ops 预聚合数据的生成、组合查询路由、透明降级、历史回填及清理规则。预聚合属于可重建查询数据，不参与余额、订阅、额度或账单结算；计费事实始终以结算事务和账本表为准。

## 章节导航

- [控制面与管理接口](#preaggregation_control)：部署硬开关、运行时设置与回填 API。
- [使用记录聚合](#使用记录聚合)：Usage 小时/日表维度、实时推进与历史回填。
- [运维聚合](#运维聚合)：Ops 小时/日桶调度、零值桶与 heartbeat。
- [查询路由与透明降级](#query_routing_and_fallback)：组合数据源拆分规则与强制 raw 场景。
- [一致性、清理与备份](#一致性清理与备份)：删除重算、retention 清理与恢复边界。
- [故障定位](#故障定位)：页面为空或变慢时的排查顺序。

<a id="preaggregation_control"></a>
## 控制面与管理接口

数据库运行时配置保存在单键 `pre_aggregation_settings` 中（缓存 15 秒，更新后立即通知后台任务；读取失败时热路径沿用缓存，否则用部署默认值）：

```json
{
  "usage": { "enabled": true, "interval_seconds": 60 },
  "ops": { "enabled": true }
}
```

- `usage.interval_seconds` 范围 30 到 3600 秒。
- 部署硬上限（需重启）：`dashboard_aggregation`（`enabled`、`{interval,lookback}_seconds`、`backfill_{enabled,max_days}`、`retention`）与 `ops.{enabled,aggregation.enabled}`；`ops_monitoring_enabled` 关亦停 Ops 聚合。
- 管理接口位于 `/api/v1/admin/settings`：
  - `GET /pre-aggregation`：返回规范化设置、部署能力及 `usage_status`、`ops_status`。
  - `PUT /pre-aggregation`：完整替换 Usage 与 Ops 运行时设置（不局部合并）。
  - `POST /pre-aggregation/backfill`：提交 `{"days": N}` 异步回填最近 N 天 Usage，返回 `202 Accepted`（需部署开启回填、Usage 启用且不超最大天数）；Ops 暂无手工回填接口。

## 使用记录聚合

核心表结构：

| 表名 | 职责 |
| --- | --- |
| `usage_analytics_hourly` | UTC 小时粒度的多维汇总明细 |
| `usage_analytics_daily` | 从小时表滚动重建的 UTC 日桶 |
| `usage_group_model_metrics_hourly` | 按 `(bucket_start, group_id, model)` 汇总的模型广场运行指标小时表（仅统计已完成用户请求的 Token、TTFT、TPS 与总耗时加权中间量） |
| `usage_analytics_aggregation_state` | 单行状态：实时水位、连续覆盖起点、原始数据起点、性能趋势覆盖起点、模型运行指标覆盖与回填游标、自动/手工回填游标及最近结果 |

旧版双写边界：实时聚合、删除重算与周期清理仍在独立事务中同步维护 `usage_dashboard_{hourly,daily}{,_users}` 与 `usage_dashboard_aggregation_watermark`。单侧失败可能造成新旧套件短暂不一致，重算任务与定时任务共用同一分布式单例锁。

维度与口径约定：

- `credit_pack_purchase` 事件计入用户费用和收入汇总，模型调用次数为 0，Token、成本和时延样本均为 0。用户来源筛选包含购买事件，系统来源筛选排除购买事件；按提供商或 API Key 筛选时，购买事件因没有该归属而被排除。
- 小时与日表的 `balance_cost` 保存余额收入，包含套餐购买实付金额，排除额度套餐及常规订阅扣额。使用记录统计通过 `total_balance_cost` 返回该金额。迁移 367 从保留的原始记录补齐历史资金分摊；原始数据已清理的纯余额桶可使用既有费用，缺少完整证据的订阅桶保留 `NULL`。日汇总或查询包含任何未知桶时，余额收入不可用，其他统计仍正常返回。
- 聚合维度包含用户、计费用户、团队、API Key、分组、内部请求模型（已去复合前缀并经 Key 重定向，列名沿用 `requested_model`）、请求类型、流式标记、计费类型、计费模式、平台快照、入站端点与请求来源（用户/系统）。系统归属在多维桶用零标记；原始客户端模型、上游提供商、request ID、上游模型等未入表维度须走原始表。
- 平台归属读取写入时的 `usage_logs.platform` 快照（未选定提供商为 `unknown`），后续提供商或分组调整不改历史归属。管理员仪表盘业务请求数、Token 和时延仅统计用户请求，提供商成本包含系统开销。
- 实时推进与加锁：实时任务按周期运行并用 `lookback_seconds` 重算水位附近小时以吸收迟到记录；触及已闭合 UTC 日时同步重建日表。并发控制优先用 Redis 任务锁，不可用时回退 PostgreSQL advisory lock，叠加进程内原子标记防重入；删除重算同样持有该锁。

<a id="usage_state_ownership"></a>
### 历史回填与状态所有权

自动回填从新到旧按 UTC 小时推进，约束如下：

- 最多每分钟启动一轮，每轮上限 24 小时块、数据库预算 10 秒。
- 完成至少 1 小时后预算耗尽会保存游标并保持 `backfill`（不报错误）；首小时耗尽仍未完成才进入 `error`。
- 跨过完整 UTC 日前须先成功重建对应日表；重启后从持久游标续跑，UPSERT 幂等。

手工回填使用独立目标与游标，共用同一任务锁与预算。状态行按字段所有权隔离：手工请求只改目标与游标，实时任务只改水位与结果，后台推进/清除手工游标时做 CAS 校验，避免覆盖新提交的手工请求（聚合 SQL 执行期间不持行锁）。

状态字段：`phase`（`disabled`/`idle`/`live`/`backfill`/`error`/`unavailable`）、`live_watermark`、`lag_seconds`、`coverage_start`、`source_oldest_at` 与 `last_*`；`phase=idle` 不代表目标范围已覆盖。

管理员性能趋势的 `performance_coverage_start` 既是连续覆盖起点，也是下一个待补算小时的排他终点。首次实时聚合成功时从本次扫描起点所在 UTC 小时初始化，连续新建的历史小时可同步扩展覆盖。补算已存在的小时只更新首包／首字和 TPS 的和及样本数，提交后才推进独立进度。清理重算和实时聚合在同一事务内重建这些字段。

## 运维聚合

- 表与粒度：`ops_metrics_hourly` 按全局、平台、平台+分组保存成功数、错误分类、Token、耗时和首 Token 延迟，无流量小时写入全局零值桶以区分「无流量」和「未聚合」；`ops_metrics_daily` 已停止写入（无业务读取，暂保留物理表供清理与兼容）。
- 调度节奏：小时任务每 10 分钟重算减去 5 分钟安全延迟后的最近稳定 UTC 小时，不自动大范围回填更早历史。任务锁同样优先 Redis、回退 PG advisory lock，结果写入 `ops_job_heartbeats`。
- 状态 phase 为 `disabled`/`pending`/`idle`/`error`/`unavailable`；查询能否走聚合按目标小时逐桶检查覆盖。

<a id="query_routing_and_fallback"></a>
## 查询路由与透明降级

所有时间范围都使用半开区间 `[start, end)`，日表、小时表和原始表在边界上不会重复计数。

### Usage 查询

使用记录的“近24小时”按选择时刻生成 `[当前时刻 - 24 小时, 当前时刻)`，通过 RFC3339 时间戳传给列表和统计接口。日期选项按用户时区取整天，结束日期扩展到次日零点；带时刻的输入直接使用传入的结束时刻。滚动窗口遇到夏令时切换也保持 24 小时。

管理端和用户端的时间范围触发器右侧从左到右提供“今天”“昨天”和“过去24小时”按钮，点击立即应用。自定义区间通过开始、结束日期时间选择器精确到分钟，按浏览器时区转换为 RFC3339 时间戳。明细、统计和图表使用同一范围；错误记录也接受带时刻的边界。时间范围是半开区间，例如 20:20 至 21:40 包含 20:20，排除 21:40。清空时间、结束早于或等于开始时间时阻止提交，取消关闭时丢弃草稿。纯日期选择继续按整天查询。

管理端使用记录列表传入 `exact_total=true`，按当前筛选条件计算精确总数，供分页控件计算总页数和跳页范围。省略该参数或传入 `false` 时，无用户、API Key、提供商或团队范围的查询采用快速分页：多读取一条记录判断是否还有下一页。存在下一页时，返回的 `total` 是当前页末尾加一的下界，不能作为任意跳页的上限。精确计数读取原始记录，较大的时间范围会增加查询开销。

团队总览和成员趋势由 app 将统一用量读取器交给团队仓储，使用现有 `team_id`、`user_id` 和 `api_key_id` 聚合维度。成员权限先由团队用例限制，查询再应用成员和 Key 筛选。累计范围从筛选条件下实际留存的最早记录开始，没有原始记录时返回零值。小时桶和原始首尾共同生成本地日期的统计；半小时、四十五分钟等时区会切开 UTC 小时桶，因此这些范围读取原始记录。聚合关闭、覆盖不足或查询失败时也按现有规则回退。

总览在一次扫描中生成合计和每日行，成员趋势从每日行获取历史成员，并补充没有用量的当前成员。

所有查询区间采用半开区间 `[start, end)`，确保日表、小时表与原始表边界不重叠。

### Usage 组合查询

支持的查询将 `[start, end)` 拆分为四段合并：

1. `coverage_start` 之前的头部：读 `usage_logs`。
2. 连续覆盖内的完整 UTC 日：读 `usage_analytics_daily`。
3. 聚合区间两端不足一整天的部分：读 `usage_analytics_hourly`。
4. `min(end, live_watermark)` 向下取整至 UTC 整点到 `end` 的尾部：读 `usage_logs`（`end` 晚于水位时覆盖当前活跃或未聚合窗口，不晚于水位时补齐末尾不足 1 小时片段）。

趋势查询先组合 UTC 桶，再按配置时区重新分桶，因此可处理非 UTC 时区和夏令时切换。实时 RPM 和 TPM 始终读取原始记录，因此不受聚合延迟的影响。

管理员仪表盘的 `PerformanceMetricsCard` 使用 dashboard snapshot 的 `stats.rpm` 和 `stats.tpm`。指标按最近 60 秒的半开区间 `[查询时刻 - 60 秒, 查询时刻)` 统计：RPM 为请求数，TPM 为输入与输出 Token 之和，不含缓存创建和缓存读取 Token，也不包含未来时间的记录。

快照指定正数 `user_id` 时，指标按实际调用者的 `usage_logs.user_id` 筛选；未指定用户时统计全站。团队 Owner 的筛选只统计本人发起的请求，团队其他成员的请求按各自的调用者归属。其他图表条件不改变快照的一分钟指标。组合快照按用户 ID 隔离缓存，用户指标写入当前响应副本；全站统计缓存和快照中的其他统计字段继续保存全站数据。

管理员使用记录在“总 Token”和“总消费”之间展示“性能指标”，从使用记录统计响应读取 `average_rpm` 和 `average_tpm`。两项指标单独统计 `[查询时刻 - 60 秒, 查询时刻)`：RPM 为匹配请求数，TPM 为匹配的输入与输出 Token 总数，不含缓存创建和缓存读取 Token。用户、Key、提供商、分组、团队、模型、请求类别及计费条件等非日期筛选与合计一致，查询从这个不足一小时的原始记录范围取数。

所选日期范围用于合计和图表，一分钟指标固定以查询时刻为终点。历史日期、未来日期以及未指定日期的请求 ID 查询都使用相同的一分钟窗口；该窗口没有匹配记录时返回零。尚未取得指标响应时，页面显示“—”。

切换或清空任意统计筛选会清除先前的 RPM 和 TPM，并使尚未完成的旧统计请求失效；相同筛选刷新失败时保留最近一次成功值。页面的图表快照只读取趋势和分组，请求 ID 查询隐藏图表时跳过该快照。合计与一分钟指标的缓存规则见[聚合与查询](observability_and_data_lifecycle.md#usage_query_contracts)。用户和公开 API Key 仪表盘继续使用各自的五分钟均值。

管理员仪表盘和使用记录的“总并发”取自 `GET /api/v1/admin/dashboard/realtime` 的 `active_requests`。仪表盘和未筛选的使用记录显示所有未删除提供商在采样时的并发数（`current_concurrency`）之和。每个提供商只计算一次，暂停调度后仍在处理的请求也计入。排队请求和并发上限不计入总数。

使用记录按当前筛选统计所有匹配的在途请求，不受页码、每页条数、排序或历史日期影响。提供商筛选限定读取的并发槽集合。用户、API Key、团队、分组、请求模型、请求来源和请求类型等条件在同一个槽上取交集。例如某提供商正处理甲的 2 个请求和乙的 3 个请求，筛选甲后该提供商只贡献 2 个并发。用户指实际调用者，分组指本次路由使用的分组。

实时筛选依据请求开始后已有的信息。请求 ID 匹配本地请求标识，不查完成后才登记的上游别名。请求类别和原生压缩标记按入站请求匹配。计费类型按准入资金来源匹配；计费模式优先取任务已确定的单位，否则按分组模型定价和入口类型判断。最终扣款分配、上游响应触发的类别变更等结果以完成后的使用记录为准。

每次采样先读取提供商 ID，再由 Redis 在同一时刻读取尚未过期的[提供商并发槽](../architecture/provider_scheduling_and_cache.md#session_lifecycle)。总并发不依赖[网关请求上限](../architecture/gateway_request_lifecycle.md#request_resource_admission)，也不写入用量快照。提供商管理页和仪表盘独立刷新，采样时间不同时，数字可能不同。

页面可见时立即读取总并发，每次请求结束 5 秒后再次读取。更改或清空非日期筛选时，页面取消旧请求并立即重新采样。切到后台时暂停，返回时重新读取。没有匹配的活动请求时显示 `0`，计数不可用或请求失败时显示“—”。

具体场景与边界：

- 时区与趋势重分桶：普通 Usage 趋势（总览、Top API Key、Top 用户）合并小时表与原始首尾后按 `occurred_at` 转目标时区分组。团队总览与成员按日序列遇到半小时或 45 分钟等非整点 UTC 偏移时，因本地午夜切开 UTC 小时桶，直接读 `usage_logs`。
- 当日首桶与实时指标：当日首桶未闭合但 `live_watermark` 已入今日且落后 `end` 不超 15 分钟时，仪表盘、批量 Key/用户与分组今日费用按 `[todayStart, end)` 读 `usage_logs`，累计、昨日与 30 天总额仍走聚合表。
- 水位落后回退与近实时窗口：`live_watermark` 尚未进入今日或落后超过 15 分钟时，上述今日费用入口整单回退原始表；最近 5 分钟 RPM/TPM 始终读 `usage_logs`。
- 复用入口：团队总览/成员趋势、公开 `/usage` 累计与今日摘要、管理端分组费用汇总、管理员用户消费排行与 Top 趋势均复用组合源。用户排行按 `billing_user_id` 汇总（团队 Key 归付款主体 Team Owner，缺失回退 `user_id`）再关联 `users` 取最新用户名/邮箱，不把身份字段固化进聚合表。
- [管理员性能趋势](../interfaces/http_api.md#usage_export_tasks_api)按查询时区合并 UTC 小时与原始首尾。按实际保留的小时范围修正覆盖起点。总耗时使用普通覆盖，首包／首字和 TPS 仅使用同时满足普通与性能覆盖的完整小时。性能尚未覆盖的旧小时从明细补算这两项，避免重复累计总耗时。先累加各自的和与样本数，再求均值。非整点时区直接读取明细。
- 模型广场运行指标：按 `model_metrics_coverage_start` 与 `live_watermark` 读 `usage_group_model_metrics_hourly`，并以独立 2 秒预算补查未覆盖首尾原始表（首段缺口超 24 小时跳过扫描待后台回填；本地 2 秒超时且调用方未取消时记录限频告警并降级返回已加载聚合结果）。
- 直接走 raw（非故障）：聚合关闭、覆盖不足 1 完整小时、按提供商/request ID/非请求模型筛选、目标统计无聚合实现。聚合 SQL 报错时透明重试完整 raw 查询（同操作告警限每分钟 1 次），不混加部分聚合与 raw 结果。
- 旧表读取边界：`GetDashboardStats` 与 `GetDashboardPublicStats` 在 Usage 聚合开启时直接读取 `usage_dashboard_daily`/`usage_dashboard_hourly`（按本地整点对齐小时桶），不校验 `usage_analytics_*` 水位或拼接原始尾部；全局无筛选趋势仅在多维聚合不可用时回退旧表，带 `request_id` 的查询强制走原始表。

### Ops 查询路由

外部接口不接受数据源参数，后端统一解析为 `auto` 或 `raw`：

### Ops 查询

外部运维接口不接收数据源模式，由后端统一设置解析为 `auto` 或内部 `raw`：

- `auto` 对稳定完整小时读取 `ops_metrics_hourly`，窗口两侧不完整片段读取原始 `usage_logs`/`ops_error_logs`。
- 概览的任一目标小时缺少覆盖、聚合行异常或聚合查询报错时，仓库用原筛选条件执行一次完整 raw 查询。没有完整小时的窗口直接选择 raw；服务层直接返回仓库结果。父请求已取消或截止时停止回退。
- 自定义忽略状态码没有作为聚合维度保存，因此强制 raw，保证设置立即生效。
- 实时流量、告警计算等需要即时数据或严格原始数据的内部调用，手动指定 raw。
- 聚合功能关闭时统一解析为 raw；调用方不能通过请求参数绕过运行时策略。

Raw 概览的耗时分位数查询使用 2 秒预算，峰值速率查询使用 1.5 秒预算。子查询预算耗尽时，包括 PostgreSQL 驱动返回查询取消错误的情况，仍返回已经取得的请求数和 Token 总量：耗时和 TTFT 保持缺失，失败的速率项使用平均值或当前值估计，已成功取得的零值照常保留。父请求取消、截止及其他数据库错误继续返回错误。
- `auto` 对稳定完整小时读 `ops_metrics_hourly`，两端不完整片段读原始表；任一小时缺覆盖、数据异常或 SQL 报错时自动重跑完整 raw 查询。
- 强制 raw 场景：聚合关闭、配置了自定义忽略状态码（未入聚合维度）、实时流量与告警计算等严格即时查询。
- 概览和合并快照查询原始数据时，延迟统计有独立的 2 秒预算。预算耗尽后，只要请求仍有效且其余查询成功，接口就返回 200。超时片段保留请求数、Token 数和错误统计，请求耗时与首 Token 延迟只汇总可用的样本。

## 一致性、清理与备份

- 管理员清理触发重算：Usage 清理任务一旦删过原始记录，无论成功、取消或后续失败，收尾均在聚合器独立 context 中登记异步重算（不受 `backfill_enabled` 或运行时开关限制，不推进正常水位）。
- 周期清理：Usage 定时任务每 6 小时按 retention 清理小时/日聚合与 `usage_logs`，并归档删除 `usage_billing_dedup`（关闭部署层 Usage 聚合会连带停止周期清理）。Ops cleanup 按自身配置清理 Ops 聚合表。
- 备份与停机：聚合表属于备份可选数据组，恢复备份后需重新核对水位、覆盖桶与 heartbeat；原始 retention 越过缺口后无法回填重建。切勿手工篡改 watermark/coverage/heartbeat 掩盖故障。停止服务时取消在途聚合 SQL 并等待完成（受应用关闭预算约束）。

## 故障定位

页面为空或变慢时按序排查：

1. 检查部署硬开关、`pre_aggregation_settings` 与 `ops_monitoring_enabled`。
2. Usage 核对 `live_watermark`、`coverage_start` 与 `source_oldest_at`；Ops 核对小时 heartbeat 与零值桶连续性。
3. 检查 `last_error`、耗时、leader lock 与数据库 statement timeout。
4. 用同一半开区间与筛选条件对比聚合与 raw 结果，核对本地日期与 UTC 桶边界。
5. 核查 retention 或主动清理是否已删除原始记录。

新增聚合维度必须同步更新表唯一键、小时/日 UPSERT、查询构造器、覆盖测试、清理/备份表组和迁移，避免静默回退 raw 或错误合并数据。

相关文档：[可观测性](observability_and_data_lifecycle.md)、[路由结算](../domains/routing_and_billing.md)、[配置](../interfaces/configuration.md)、[迁移](deployment_and_migrations.md)、[目录](index.md)。
