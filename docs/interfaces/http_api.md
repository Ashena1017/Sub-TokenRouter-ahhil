# HTTP 接口

渠道监控页 `/monitor` 使用公开接口 `GET /api/v1/channel-monitors`，返回管理员选定的公开分组最近 90 分钟的可用率、缓存率和首 Token 延迟。管理员通过 `GET/PUT /api/v1/admin/channel-monitors/config` 配置展示分组与状态，普通用户和访客只读公开快照。默认无展示分组。可见性与计算方法见[渠道监控](../operations/channel_monitoring.md)。

本文描述 TokenRouter 的路由族、认证方式、共同中间件、响应格式和各路由由哪个模块负责。新增或移动接口时，用本文确定接口应该放在哪里。本文不逐个列出所有 endpoint；上游协议规范和领域状态机见各自的文档。
本文说明 TokenRouter 的路由族、中间件顺序、认证方式、核心业务接口约定、响应格式与模块归属。新增或调整接口时，据此确定落点与兼容性边界。本文不逐一列举所有端点；上游协议规范和领域状态机见各自文档。

新增创作台路由前，先读[创作台](../domains/creative_studio.md)，核对生命周期、幂等和留存规则。

## 章节导航

- [全局入口与中间件](#全局入口与中间件)：统一处理链、请求 ID 入口、限流与优雅停机。
- [路由族与模块归属](#路由族与模块归属)：URL 前缀、认证要求、模块边界和通用兼容约定。
- [认证与安全机制](#认证与安全机制)：各类凭据的授权范围与外部支付管理集成。
- [关键业务接口约定](#关键业务接口约定)：
  - [身份登录与 One Tap](#身份登录与-one-tap)、[API Key 结算策略](#api-key-结算策略)、[API Key 凭据轮换](#api_key_rotation)。
  - [Codex 模型发现](#codex_model_discovery)、[分组协议、价格与路由策略](#分组协议价格与路由策略)、[提供商管理、测试与调度诊断](#提供商管理测试与调度诊断)、[创作台接口与管理设置](#创作台接口与管理设置)。
  - [支付管理恢复](#payment_admin_recovery)、[用户专属充值倍率与下单校验](#personal_recharge_multiplier_api)、[额度套餐接口](#credit_pack_api)、[订阅自助撤销](#subscription_self_revoke_api)、[使用记录后台导出与统计筛选](#usage_export_tasks_api)。
  - [公告接口](#announcement_api)、[社交分享封面](#social_share_image)、[站点页面](#site_pages)、[备份与系统维护](#备份与系统维护)、[SystemOne 与 MCP OAuth 入口](#systemone-与-mcp-oauth-入口)。
- [面板命令幂等](#write_idempotency)：幂等键构成、重放、冲突和存储故障策略。
- [响应、错误与性能计时](#response_errors)：面板 envelope、协议错误格式与 `usage_logs.timings` 指标口径。
- [请求关联](#请求关联)：本地请求 ID 透传、资金去重与诊断查询。
- [已移除的接口](#已移除的接口)：已下线且返回 404 或 400 的路径与字段。
- [产品名称兼容](#product_name_compatibility)：新旧导入标识、请求头、WebSocket 子协议与浏览器存储键。
- [新增接口检查清单](#新增接口检查清单)：新增或迁移接口时的核对项。

## 全局入口与中间件

主 HTTP 服务在单个 Gin 引擎上安装公共中间件，并按 `common -> auth -> user -> admin -> plugin -> gateway -> payment -> page` 顺序挂载各模块路由。全局中间件执行顺序如下：

<a id="usage_list_pagination"></a>
## 用量列表分页

`GET /api/v1/usage` 与 `GET /api/v1/admin/usage` 接受可选的 `cursor` 参数。`sort_by=id` 时传上一页末条记录的正整数 ID；`sort_by=created_at` 时传 `created_at|id`，时间使用响应原文中的 RFC3339 值，查询参数需要 URL 编码。升序返回游标之后的记录，降序返回游标之前的记录；时间相同时继续按 ID 排序。

其他排序不支持游标，错误组合返回 HTTP 400。所有用户、团队、日期和其他筛选仍作用于游标查询。

管理端沿用 `exact_total` 参数。用户端使用游标时，`exact_total` 默认为 `true`；设为 `false` 可跳过完整计数，返回的 `total` 仅表示已翻过的记录与额外探测行，不能当作完整匹配数。`page` 继续用于响应中的页码和进度，即使使用游标也需递增。精确计数覆盖整个筛选结果，包含游标之前的记录。

前端在按时间或 ID 排序、筛选和页大小一致且紧接上一页时携带游标。任意跳页、返回上一页或更换排序使用原有页码分页。导出固定开始时的筛选，后续批次通过游标读取并跳过重复计数；按模型排序的导出继续使用页码。游标读取多个实时请求，期间删除记录或新增符合条件的记录仍可能改变导出集合。

## 全局入口

管理员用户列表 `GET /api/v1/admin/users` 的每项包含 `inviter_id`（没有邀请人时为 `null`）和 `invited_count`（累计直接邀请人数）。这些字段由当前页用户 ID 批量查询，计数覆盖分页之外的邀请对象。查询失败时返回错误，防止把读取故障显示为无邀请关系。普通用户资料接口不返回这两个管理字段。历史追溯规则见[推广与返利](../domains/promotions_and_affiliates.md#管理员用户列表)。

### 用户身份分组接口

`/api/v1/admin/identity-groups` 使用管理员认证、面板限流和审计。`GET` 返回三个固定身份及成员数；`GET /users` 搜索待分配用户；`GET /:code/members` 按 `search`、`page`、`page_size` 查询成员；`PUT /:code/members` 接收 `user_ids` 和 `action: add | remove`，每批最多 500 位用户。

`GET/PUT /api/v1/admin/identity-groups/ahhilai/rates` 读取或批量设置普通分组倍率，写入体为 `rates` 数组，每项包含 `group_id` 和可空的 `rate_multiplier`。空值删除该项覆盖，零值表示免费。其他身份不能设置消费倍率。

`GET /api/v1/user/identity-groups` 返回当前登录用户的 `identity_groups` 和 `bonus_rate`。管理员用户列表支持 `identity_group` 筛选，用户信息增加 `identity_groups`。

兑换及支付订单增加可空的 `recharge_snapshot`，字段包括 `identity_code`、`base_amount`、`bonus_rate`、`bonus_amount`、`credited_amount`。历史空快照按无赠送处理。

```text
RequestLogger
  -> security client IP / session binding context
  -> access logger
  -> CORS
  -> security headers / CSP
  -> optional Server-Timing
  -> embedded frontend and API routes
```

入口层面的公共规则：

- 本地请求 ID：`X-Request-ID` 由全局入口生成并由网关复用。`X-TokenRouter-Request-ID` 与兼容头返回同一本地 ID，响应提交时固定；调用方传入 ID 和供应商 ID 保存为可查询的外部别名。
- 客户端请求 ID：合法的 `X-Client-Request-ID` 原样回显，缺失时回退为本地 ID。完整生成、计费关联与留存规则见[请求 ID 与请求查询](../operations/request_lookup.md)。
- 网关前置保护：读取 JSON 或 multipart 之前，依次应用通用或文本 body limit、client request ID、Ops error logger、endpoint 归一化和 API Key 认证。
- 限流与审计：面板接口应用全局限流、重查询限流和审计；高风险公开认证接口使用独立 Redis 限流，Redis 故障时拒绝请求（fail-close）。
- 优雅停机：请求与上游平台尝试共用进入屏障；在途请求尾部全部完成后才停止完成队列，超时时报告未完成阶段及其持有者。

## 路由族与模块归属

| 路由族 | 认证方式 | 负责模块与用途 |
| --- | --- | --- |
| `/health`、`/setup/status` | 无 | `server`：进程健康检查和正常模式下的 setup 状态 |
| `/api/event_logging/batch` | 无 | 兼容 Claude Code 遥测的空接收端，固定返回成功 |
| `/api/v1/auth/*` | 大多公开；账户管理子流程按路由要求 JWT 或短期状态 | `identity`：注册、登录、刷新、找回密码、OAuth、Passkey 登录和身份补全 |
| `/api/v1/user/*`、`/keys`、`/team`、`/groups`、`/subscriptions`、`/redeem` 等 | 用户 JWT | `identity`、`team`、`apikey`、`billing`、`usage`：用户面板资源、团队、Key、用量和权益 |
| `/api/v1/marketplace/models`、`/api/v1/marketplace/stats`、`/api/v1/marketplace/groups/:group_id/models/metrics` | 无（运行指标附公开 IP 限流） | `routing`：公开模型分组、首页汇总与按需模型运行指标 |
| `/api/v1/marketplace/models/available`、`/api/v1/marketplace/available/groups/:group_id/models/metrics` | 用户 JWT | `routing`：当前用户可用的公开分组（排除 `DisabledPublicGroups`）与获授权的专属分组目录及按需运行指标，返回私有、不缓存响应 |
| `/api/v1/admin/plugins*`、`/api/v1/admin/plugin-catalog*`、`/api/v1/admin/plugin-indexes*` | 管理员（执行代码与来源变更另需 step-up） | `plugin`：安装、更新回滚、市场与索引来源，见[安装管理](plugin_contracts.md#administration) |
| `/api/v1/plugins/*` | UI 描述需用户 JWT；静态资源公开；API 按 manifest 决定 | `plugin`：插件页面描述、版本化静态资源和非流式 HTTP 代理，见[插件契约](plugin_contracts.md#http_contributions) |
| `/api/v1/admin/*` | 管理员 JWT（部分操作另需 step-up） | 各领域管理入口：用户、分组、提供商、价格配置、设置、运维、备份、支付和安全管理 |
| `/mcp` | 专用 MCP Bearer 令牌或 OAuth access token | MCP 管理入口：四个通用管理工具，按操作授权，MCP JSON-RPC 协议，见 [MCP 管理接口](mcp_management.md) |
| `/api/v1/admin/mcp/oauth/*` | 管理员 JWT | MCP OAuth 浏览器授权与应用管理，见 [MCP OAuth 应用授权](mcp_management.md#oauth_authorization) |
| `/api/v1/payment/*` | 用户 JWT | `payment`：配置和套餐查询、下单、查单、取消、invoice 和申请退款 |
| `/api/v1/payment/public/*` | 签名 resume token 或旧订单验证约束 | `payment`：恢复已知订单的支付结果，禁止匿名列举订单 |
| `/api/v1/payment/webhook/*` | 提供商验签（按原始 body、query 和 Header） | `payment`：EasyPay、EPUSDT/GMPay、Alipay、WeChat Pay、Stripe、Airwallex、EPUSDT 异步回调 |
| `/v1/*` 及兼容裸路径别名 | TokenRouter API Key | `gateway`：Anthropic、OpenAI 兼容的消息、Responses、Chat、图片、视频、模型、用量、批任务及 `/v1/systemone` |
| `/v1beta/*` | TokenRouter API Key | `gateway`：Gemini 原生模型 URL、生成、流式生成和 token 统计 |
| `/antigravity/*` | TokenRouter API Key（强制平台） | `gateway`：Antigravity 专用 Claude 和 Gemini 入口及管理自省接口 |
| `/backend-api/codex/*` | TokenRouter API Key | `gateway`：Codex Responses 与 Alpha Search 兼容入口 |
| `/api/v1/pages/*` 等页面路由 | 按页面类型使用用户或管理员 JWT（公开图片除外） | `site`：服务端生成或读取的站点页面、pricing、账单和管理页面数据 |

### 模块边界与通用约定

变更接口时按以下模块边界划分职责，并保持路径、中间件顺序、JSON/CSV 格式、分页、ETag/304 和 WebSocket 子协议兼容：

| 领域 | 负责模块 | 关键契约 |
| --- | --- | --- |
| 提供商与代理 | `provider`、`egress`、`scheduler` | 敏感字段按既定脱敏规则输出；非敏感嵌套 map、slice 和时间指针返回独立副本，修改展示值不影响配置。高级调度诊断归 `scheduler`。 |
| 系统设置 | `settings` | 综合设置组合各领域端点；SMTP 测试归 `notification`，创作候选与 worker 状态归 `creative`，备份导出需 step-up、导入走管理员幂等。 |
| 订阅、兑换与套餐 | `billing` | `GET /api/v1/redeem/history` 按 `page`/`page_size` 分页、按使用时间倒序；管理员调账和插件余额调整返回可见 `notes`（插件记录含插件 ID 和原因），其余兑换码隐藏内部备注。管理员套餐保留 Ent 字段省略和 `edges` 格式，公开套餐使用单独整理结构。 |
| 身份、团队与 Key | `identity`、`team`、`apikey` | 用户资料、会话、七类身份、强认证归 `identity`，团队归 `team`，Key 归 `apikey`；微信支付 OAuth 单独归 `payment`。安全主体以 `Principal` 表示，Key 付款与成员上下文以 `AccessSnapshot` 表示。 |
| 支付与推广 | `payment`、`promotion` | 支付路由归 `payment`，推广和 Promo 归 `promotion`。Webhook 均基于原始 body、query 和 Header 验签。 |
| 用量、审计与运维 | `usage`、`audit`、`ops` | `/v1/usage` 和 Antigravity 用量自省区分 `quota_limited` 与 `unrestricted`、日期范围、余额和指定订阅，统计尽力而为。清空审计须逐次验证 TOTP。留痕规则见[清理与留存](../operations/observability_and_data_lifecycle.md#data_cleanup)。 |
| 通知、搜索、风控与站点 | `notification`、`search`、`moderation`、`site`、`web` | 通知模板、SMTP 测试、公开退订归 `notification`；搜索配置、测试、额度重置归 `search`；风控配置、日志、媒体、Cyber 和解封归 `moderation`；公开设置、公告和站点页面归 `site`；静态 SPA 与 `data/public` 归 `web`。 |
| 网关与创作任务 | `gateway`、`gateway/errorpolicy`、`creative` | 路由前缀只标识客户端协议，通用入口先按分组选出满足模型、协议和策略的提供商再调用平台执行器，模型族和分组展示品牌不影响供应商选择（`/antigravity/*` 额外强制平台）。普通 Key 协议门禁不提前读 body，复合 Key 按既定时机读模型并放回报文。WS 每轮单独记录首个错误及提供商、模型、规则匹配快照，采集与持久化归 `ops`。创作任务接口在应用关闭时等待在途 HTTP 调用结束。 |

- 鹈鹕测试：公开画廊和管理员任务绑定 `site/httpapi.PelicanHandler`，路径、公开字段和执行行为见[鹈鹕测智](../domains/pelican_showcase.md)。

跨路由的通用约定：

- 国际化：网站展示请求使用 `Accept-Language`，语言与回退规则见[用户侧国际化](user_localization.md)。`GET /api/v1/settings/legal/:id` 按语言返回协议，账户资料的 `preferred_locale` 保存用户选择。
- 短期下载票据：部分大文件下载通过短期签名票据支持浏览器原生下载，票据仅授权单个预生成资源，权限远小于用户 JWT。
- 非消费接口鉴权：模型列表、用量和已有异步媒体任务查询接口即使跳过余额检查，仍须校验 Key 身份与资源归属。
- 错误规则边界：网关错误规则归 `gateway/errorpolicy`，只影响客户端返回内容和是否跳过监控，不影响提供商健康、重试和扣费资格。

## 认证与安全机制

| 凭据 | 传递位置 | 授权范围 |
| --- | --- | --- |
| JWT access token | 面板 `Authorization: Bearer`，少数 WebSocket 用子协议 | 校验用户状态、token version 及可选会话绑定；管理员路由另校验角色 |
| Refresh token | `/api/v1/auth/refresh` 及 logout 的 JSON 请求体（不读 cookie） | 仅用于令牌轮换和撤销，不可直接访问业务资源 |
| TokenRouter API Key | 网关 `Authorization: Bearer`、`x-api-key`，Gemini 入口另支持 `x-goog-api-key` | 校验 Key、用户与团队、分组、IP、额度、订阅和资源归属；通用网关拒绝 query 参数传 Key |
| OAuth 与 pending 补全状态 | auth callback 与补全接口 | 由 provider state、浏览器会话、一次性完成码和过期时间共同约束 |
| Google GIS ID Token | `/api/v1/auth/oauth/google/one-tap` 请求体 | 经官方验证器校验后，提取 `sub` 和已验证邮箱进入 Google 身份或 pending 流程，仅限该接口使用 |
| 支付 webhook 签名 | 原始 body 或 query，加 provider header | 仅授权解释已绑定本地订单的通知，仍须校验金额和 metadata |
| 下载与 resume 票据 | 指定公共恢复或下载路由 | 有时限且限定单个资源和操作，无法升级为普通会话 |

认证中间件只确认请求者身份。资源归属、团队成员权限、管理员 step-up、支付订单 user ID、创作与视频任务 owner 以及分组能力，仍由对应 HTTP 适配层和业务用例分别检查。

### 外部支付管理集成

支付相关的管理操作要求管理员登录并携带有效的 Bearer JWT。管理 REST 接口不提供服务间访问凭据。购买页收到的用户身份仅供用户侧操作。

`GET|POST /api/v1/payment/webhook/epusdt` 接收 EPUSDT/GMPay 的 EPay 通知。服务端核对签名、商户、订单号和法币金额，并向收银台查询已支付状态后处理权益。浏览器返回页面只展示或查询订单，不能确认支付。配置与退款限制见[EPUSDT/GMPay 支付](../domains/payments_and_entitlements.md#epusdt_payments)。

管理员可以用以下接口恢复支付订单，它们都经过管理员认证、面板限流和审计中间件：
- 余额发放：优先调用 `POST /api/v1/admin/redeem-codes/create-and-redeem`，原子创建并兑换余额兑换码。调用方须提供稳定的业务 `code` 和 `Idempotency-Key`，重试复用这两个值，并按 200、409 和业务错误区分重放、冲突和失败。
- 查询与手工调账：前置查询使用 `GET /api/v1/admin/users/:id`；`POST /api/v1/admin/users/:id/balance` 仅用于明确的人工增减或补偿，同样要求幂等键。
- 嵌入页透传参数：购买页和用户自定义页面 URL 由前端追加 `user_id`、`token`、`theme`、`lang`、`ui_mode`、`src_host` 和 `src_url`。
- 凭据安全：`token` 是用户 Bearer 凭据，仅可发往部署者信任的 HTTPS 页面，接收方不得写入访问日志、分析参数或转发第三方。请求示例见[外部支付管理 API 指南](../guides/payments/admin_integration_api.md)。

- `POST /api/v1/admin/payment/orders/{id}/refund` 和 `POST /api/v1/admin/payment/orders/{id}/refund/query` 的退款结果增加 `status`，取值为 `succeeded`、`pending`、`failed` 或 `requires_force`。原有 `success`、`warning`、`require_force` 字段继续可用。
- 订阅金额按订单价格币种校验，部分退款返回 `SUBSCRIPTION_REFUND_FULL_ONLY`。订阅订单的 `deduct_balance` 表示是否暂停并撤销原订阅。待确认和结果未知的订单走退款查单入口。查单请求体可省略。收到 `REFUND_REFERENCE_REQUIRED` 后，可传 `{"refund_id":"re_…"}`，由 Stripe 核验所属支付、金额、币种和创建时间。
- 此操作仅用于待恢复且缺少渠道参考的 Stripe 退款，已经保存的退款 ID 禁止替换。
- `POST /api/v1/admin/payment/orders/{id}/force-expire`：必填 JSON 字段 `reason`（1 到 500 个字符）。只有当前为 `PENDING` 的订单可以被改成 `EXPIRED`，整个过程不调用上游，成功时 `data.message=force_expired`。订单不存在返回 `NOT_FOUND`，状态被并发修改返回 `ORDER_STATUS_CHANGED`（409）。
- 之后迟到的付款仍可以通过正常的 webhook 恢复。
- 退款查单：同时接受 `REFUND_PENDING`，以及带有有效准备记录的 `REFUNDING`。页面上是同一个查单按钮；接口只查询已经发起过的渠道退款，渠道退款只发起那一次。恢复记录不完整、互相矛盾或渠道无法确认时，返回要求人工核实的错误，调用方不能据此认为退款没发生。
- `POST /api/v1/admin/payment/providers/test`：接受 `provider_key`、`config` 和可选的 `instance_id`，目前只支持 `easypay`。带实例 ID 时，服务端按更新规则合并请求里没回传的敏感字段，再用随机订单号做一次只读查单。接口不保存草稿，也不创建订单；成功时只返回 `data.reachable=true`，上游的 body、URL 细节和凭据都不会出现在响应里。
- `POST /api/v1/admin/payment/plans` 和 `PUT /api/v1/admin/payment/plans/{id}`：请求带上的 `group_ids` 必须指向现存分组，包含已删除或不存在的分组时返回 `GROUP_NOT_FOUND`（404），套餐写入不会执行。更新不带 `group_ids` 时保留原有分组选择，不做分组查询。

## 关键业务接口约定

### 身份登录与 One Tap

- OAuth 登录 start：GitHub、Google、LinuxDo、DingTalk、WeChat 和 OIDC 同时支持 `GET` 和 `POST`。未启用腾讯天御或阿里云验证码时，`GET` 返回 `302` 跳转；启用任一种后，匿名登录须改用 `POST`，前端按响应 `data.authorize_url` 跳转。
- 验证码字段：腾讯传 `tencent_captcha_ticket` 与 `tencent_captcha_randstr`，阿里云 `captchaVerifyParam` 写入 `turnstile_token`。
- Passkey 与绑定：`/auth/passkey/login/begin` 复用上述验证码映射，`finish` 仅收 ceremony session 与 WebAuthn credential；`*/bind/start` 面向已登录用户，不耗匿名验证码。
- Google One Tap 请求：`POST /api/v1/auth/oauth/google/one-tap` 接受浏览器 GIS `credential`（上限 16 KiB）、本地 `redirect` 及可选 `aff_code`、`promo_code`，不接收 Client Secret。
- One Tap 限流与脱敏：按客户端 IP 经 Redis 限流每分钟 20 次（Redis 故障 fail-close）；token 与未验证 claims 均不写入日志。
- One Tap 响应：老用户返回 `status=authenticated` 及 `access_token`、`refresh_token`、`expires_in`、`token_type`。
- One Tap 新用户：返回 `status=registration_required` 与本地 `redirect`，经 HttpOnly pending cookie 接续 `/auth/oauth/callback`。
- One Tap 拒绝条件：One Tap 设置或 Google OAuth 配置无效、backend mode、启用腾讯或阿里云验证码、注册关闭、token 无效或用户不可登录时拒绝请求；仅开启 Turnstile 时校验范围不变。

### API Key 结算策略

普通 Key 必须绑定可用分组，系统无不经分组的调度入口；历史未绑定分组的 Key 保留字符串，调用前须先绑定。`fallback_when_group_unavailable` 仅可回退至管理员配置的回退分组，目标分组重新检查权限、模型、协议、团队和订阅范围。

`POST /api/v1/keys` 与 `PUT /api/v1/keys/{id}` 校验规则（handler 与 service 共用，内部调用同样受限）：

| 字段 | 规则 |
| --- | --- |
| `billing_mode`、`preferred_subscription_id` | `billing_mode` 支持 `auto`、`subscription`、`balance`。省略或 `auto` 时依次使用额度套餐、常规订阅和余额；`balance` 清除指定订阅；`subscription` 须指定当前付款主体（个人为本人，团队为 Team Owner）的有效常规订阅。 |
| `fast_mode_policy` | 取值 `follow_request`、`force_on`、`force_ultrafast`、`force_off`。创建省略或空串默认 `follow_request`；更新省略保留原值，传空串恢复 `follow_request`。详见 [Fast 与 Ultra Fast 策略](openai_upstream.md#openai_fast_policy)。 |
| `quota`、`rate_limit_5h`、`rate_limit_1d`、`rate_limit_7d` | 有限、非负、小于 `1e12` 的 USD 数值（适配 `DECIMAL(20,8)`）；`0` 表示不限额。 |
| `expires_in_days`、`expires_at` | 创建省略 `expires_in_days` 永不过期，提供须大于 0；更新传空 `expires_at` 清除到期时间，合法 RFC3339 设置到期点。 |

辅助查询与网关用量接口：

- 订阅选项：`GET /api/v1/keys/billing-options?scope=personal|team` 返回当前作用域有效订阅摘要（`id`、`plan_id`、`plan_name`、`expires_at`、`groups_restricted`、`applicable_groups`），团队作用域不返回成员个人订阅。
- 可用分组：`GET /api/v1/groups/available?scope=personal|team&subscription_id={id}` 带 `subscription_id` 时返回付款主体分组权限与套餐分组交集，不带返回常规可用分组（团队作用域同样不返回成员订阅）。
- 模型目录裁减：`available` 的 `models` 与 `model_protocols` 来自有限模型目录，实际权限由请求时分组策略校验。`include_models` 默认 `true`，传 `false` 跳过模型、协议与属性计算，非法值返回 400。
- 网关用量展示：`GET /v1/usage` 始终返回 `billing` 对象（至少含 `mode`、`source`、`preferred_subscription_id`、`available`、`unit`），Key 自身配额与滚动限额不受影响：
  - `source=subscription`：只返回所选订阅额度与剩余；指定订阅失效时仍归该订阅、`available=false`，不展示余额。
  - `source=balance`：只返回付款主体余额，不加载订阅额度。
  - `auto`：`source` 随当前可用订阅变化。

<a id="api_key_rotation"></a>
### API Key 凭据轮换

`POST /api/v1/keys/:id/rotate` 使用用户 JWT、用户限流和审计中间件，无请求体；成功返回含新 `key` 的 API Key DTO，ID 不变。

- 错误处理：非正整数 ID 返回 `400`；Key 不存在、不属于当前用户或系统托管统一返回 `404`；团队 Key 返回与编辑操作一致的团队上下文错误；读取后被并发修改返回 `409 API_KEY_ROTATION_CONFLICT`，调用方须刷新后重试。
- 领域语义：配置与用量保留、缓存失效及并发轮换规则见 [API Key 凭据轮换](../domains/identity_and_tenancy.md#api_key_rotation)。

<a id="codex_model_discovery"></a>
### Codex 模型发现

`GET /v1/models` 与裸 `GET /models` 复用 Key 鉴权、权益检查和本地目录，响应标记 `Cache-Control: private, no-store`。[分组开关与清单字段](model_catalog_and_marketplace.md#codex_model_catalog)只控制额外的 Codex 表示。

| 条件 | 行为 |
| --- | --- |
| 普通请求 | 保留标准 `object` 与 `data` |
| 合法 `client_version` 且识别为 Codex 官方客户端，或同版本自定义 app-server 的 Originator 与 UA 配对 | 在标准响应中追加 `models`。无合格条目或完整 JSON 超过 1 MiB 时省略该字段，允许客户端回退 |
| 显式 `?format=codex`，优先于自动识别 | 仅返回 `models` 数组，无合格条目返回空数组。全部可见分组关闭时返回 403 `CODEX_MODEL_CATALOG_DISABLED`。无需身份提示，不受自动发现体积限制 |
| 清单目录或属性解析失败 | 返回 503 `MODEL_ATTRIBUTES_UNAVAILABLE` |

客户端标识只参与格式协商。清单不代理上游，`/backend-api/codex/models` 保留 404。

### 分组协议、价格与路由策略

- 分组协议：分组无 `platform`、`is_default` 及平台筛选；用 `allowed_protocols`、`protocol_fallbacks`（缺键=自动、空数组=仅原生、非空=有序目标）与 `responses_image_policy`，提供商用 `credentials.upstream_protocols`。
- 兼容与能力查询：`allowed_client_protocols`、旧媒体开关与提供商文本路由仅作输入兼容，响应和导出统一用新结构。`GET /api/v1/admin/protocol-capabilities` 返回只读协议与转换目录，见[统一协议能力](protocol_capabilities.md)。
- 路由策略与门禁：分组映射用 `routing_policy.model_mapping`（`Record<string,string>`），白名单用 `allowed_models`（`string[]`），均无平台层级。门禁拒绝返回协议 403，未实现入口返回 404。
- 共享价格配置：`/api/v1/admin/pricing/configs` 及 `/:id` 维护共享价卡。共享价卡和提供商成本价卡均无 `platform`，模型规则统一查重，未知字段返回 400。
- `reference_model` 规则：价格与属性规则可引用同配置另一具体模型的生效价格（成本条目禁用）；与覆盖字段并存、含通配符或命中映射来源时返回 `400 INVALID_MODEL_REFERENCE`（价格允许 `billing_mode=token` 占位，属性实际路线仍在 `target`）。
- 默认目录查询：`/api/v1/admin/pricing/defaults` 与 `/model` 免平台参数、可按来源筛选，见[默认价格](model_catalog_and_marketplace.md#gateway_default_pricing)；模型链用 `group_mapped`，用量关联 `pricing_config_id`。
- 手动更新与分组汇总：`POST /api/v1/admin/pricing/defaults/update` 仅复用已配置来源；`GET /api/v1/admin/groups/usage-summary` 按服务端时区返回 `today_cost`、`yesterday_cost`、`total_cost`。

| 价格配置计费字段 | 规则与分组边界 |
| --- | --- |
| 开关与高峰时段 | `peak_rate_enabled`、`peak_start`、`peak_end`、`peak_rate_multiplier`（限同日有效时段）、`long_context_pricing_enabled`、`deepseek_model_tool_billing_enabled` |
| 10 项可空附加单价 | `web_search_price_per_call`、`search_price_per_1k`、`audio_realtime_price_per_min`、`audio_tts_price_per_million_chars`、`audio_stt_price_per_hour`、`deepseek_search_price_per_1k`、`deepseek_fetch_price_per_1k`、`deepseek_ocr_price_per_1k_pages`、`deepseek_tts_price_per_10k_chars`、`deepseek_asr_price_per_hour` |
| 更新与归属约束 | 更新省略保留现值，单价传 `null` 清除、传 `0` 表免费；分组不含上述字段与 `model_pricing`，仅保留 `rate_multiplier`（旧分组价格不自动复制） |

### 提供商管理、测试与调度诊断

- 分组关联：创建、编辑、批量创建/更新和可选分组导入均使用显式 `group_ids`，可关联任意分组。通用备份不含分组关系，未指定分组不自动绑定默认分组。OAuth-only、隐私和实际协议能力继续约束资格。
- 严格 JSON 绑定：提供商写入、备份、Codex 导入及 OAuth/PAT/SSO 创建入口对 `confirm_mixed_channel_risk`、`skip_default_group_bind` 等未知结构字段返回 400 且无确认旁路；`credentials`、`extra` 等动态 map 照常接收并由领域层校验。
- 批量删除：`POST /api/v1/admin/providers/batch-delete` 去重并剔除非正整数 `provider_ids` 后最多 5 路并发删除。响应按固定顺序返回 `success_ids`、`failed_ids` 与错误明细，单项失败不取消其余项。
- 连接测试（`POST /api/v1/admin/providers/:id/test`，SSE）：

| 参数或维度 | 约束与行为 |
| --- | --- |
| `model_id`、`prompt`、`mode` | `text` 与 `image` 使用自定义 `prompt`；DeepSeek 独立工具无需 `model_id`；OpenAI `mode` 的 `compact`/`legacy_compact` 为固定载荷测试，忽略提示词且不改能力开关 |
| `test_type` | 取值 `text`/`image`/`decision`（兼容旧别名 `test_mode`；未传时旧调用按模型名判断） |
| `protocol` | OpenAI API Key 可选 `responses`/`chat_completions`，OAuth 仅 `responses`；Kimi、Zhipu、DeepSeek 可选已启用 `chat_completions`/`anthropic`/`responses`，DeepSeek 另支持已启用 `deepseek_{search,fetch,ocr,tts,asr}`；其他平台携带即拒绝 |
| `deepseek_tool` | DeepSeek 工具专用，支持可选 `purpose`、`voice_id`、`file_base64`、`file_name`、`mime_type`；未传文件时发送内置示例 PNG/WAV |
| 事件与状态影响 | 图片走 `image`、TTS 走 `audio`、文字与工具摘要走 `content`，无对应图片端点返回流式错误事件；不保存为能力探测状态，但认证错误、限流与额度观测照常记录 |

- 高级调度评分诊断（仅管理员，不占并发槽、不写粘性，不返回凭据、代理认证、session hash 和上游响应）：

| 诊断端点或口径 | 行为与字段约束 |
| --- | --- |
| `GET /api/v1/admin/providers/:id/advanced-scheduler-score` | 返回所属高级分组摘要；带 `group_id` 返回候选池、硬过滤结果、有效配置、Top-K 权重、活动池概率与策略提示。`candidate_pool.candidates[]` 含 `base_score`、`sticky_bonus`、`health_multiplier` 与 7 项 `factors`（未乘健康乘子的 `weighted_contribution` 满足 `Σ贡献 × health_multiplier = base_score`、`base_score + sticky_bonus = final_score`）；`excluded_providers[]` 按原因聚合数与 `exclusion_reasons` 一致 |
| `POST /api/v1/admin/providers/:id/advanced-scheduler-score/preview` | 无状态模拟，仅接受 `group_id` 及可选 `requested_model`、`sticky_provider_id`、`previous_response_provider_id`；不支持 previous-response 返回 `ignored`，分组摘要无平台字段，未关联目标分组标 `group_mismatch` |
| 权重与硬过滤范围 | 开启订阅优先且有合格订阅商时普通商标延后且不计概率；开启粘性加权时 previous-response 与 session 仅影响 Top-K 权重，关闭时有效硬粘性概率为 `1`。endpoint、transport、compact、media 等依赖请求上下文的能力标 `not_evaluated` |

- 同步、导入与用量：
  - CRS 同步与预览位于 `/api/v1/admin/providers/sync/crs` 和 `/preview`，默认同步代理（传 `false` 关闭）；"只创建选中项"传空集时已存在提供商照常更新。
  - Codex session 导入位于 `/api/v1/admin/providers/import/codex-session`，含请求校验、逐项结果和幂等 scope。
  - Ollama Cloud 的设置、状态、会话和刷新路由需管理员认证，敏感会话内容不回显。
  - 提供商主动/被动用量、批量用量、今日统计和批量今日统计带 30 秒快照缓存、`ETag`、`Vary`、`304` 和 `X-Snapshot-Cache`。
- API Key 上游用量手动查询：
  - 路由与范围：`POST /api/v1/admin/providers/:id/upstream-usage/query` 与 `.../query/batch`（`provider_ids` 最多 100 个正整数）仅接受非 Bedrock 的 `type=apikey`，经管理员认证与审计。
  - 适配器与响应：兼容上游显式选 `sub2api`、`new_api`、`zivv`、`derouter`，国产平台按身份固定。成功顶层含 `adapter`、`provider`、UTC `observed_at` 及余额/限额/订阅字段；批量响应分离成功与结构化错误。
  - 错误与只读边界：错误 reason 属 `UPSTREAM_USAGE_*` 命名空间；查询完全只读，不改提供商、Extra、调度快照或计费记录，响应与审计不含 API Key，详见 [API Key 上游用量查询](upstream_usage.md)。

### 创作台接口与管理设置

- 用户路由：`/api/v1/creative/*` 需用户 JWT 并返回统一 envelope；除 `/models` 与 `/capabilities` 外均须传小写 UUID 头 `X-Creative-Workspace-ID`，完整端点与状态机见[创作台](../domains/creative_studio.md)。
- 管理设置：`creative_model_settings` 维护 `(group_id, model, operations)` 白名单，`creative_worker_count` 热调实例池；预估口径见[生图 Token 预估](../domains/creative_studio.md#生图-token-预估与用量来源)。
- 候选与状态：`GET /api/v1/admin/settings/creative-model-candidates` 返回全局可调度生图候选；`GET /api/v1/admin/settings/creative-worker-status` 返回 `{running, worker_count, busy_workers}`（未运行为零值）。

## 备份与维护接口

`/api/v1/admin/backups` 和旧的 data management 路由绑定 `backup/httpapi`，`/api/v1/admin/system` 绑定 `ops/httpapi` 的系统维护处理器。这些接口需要 step-up 和管理员身份，恢复时复核密码，校验 ID，并使用幂等 envelope；data management 返回功能已下线的响应。响应由 HTTP 层写出，密码复核只把布尔结果传给备份核心，用户实体留在 HTTP 层。

## API Key 结算策略接口

`GET /api/v1/keys/capabilities` 随批量图片功能退役，不再用于菜单鉴权。

普通 Key 需要绑定一个可用的分组。历史上没有绑定分组的 Key，字符串仍然保留，调用前需要先绑定；系统没有不经过分组的调度入口。`fallback_when_group_unavailable` 只能回退到管理员配置的回退分组，目标分组要重新检查权限、模型、协议、团队和订阅范围。

`POST /api/v1/keys` 和 `PUT /api/v1/keys/{id}` 接受 `billing_mode`（`auto`、`subscription`、`balance`）和可空的 `preferred_subscription_id`。省略模式或使用 `auto` 时，先用适用的额度套餐，再用常规订阅，不足的部分由余额补足；`balance` 会清除指定的订阅；`subscription` 需要指定当前付款主体的一份有效常规订阅。后两种模式均跳过额度套餐。

个人 Key 的付款主体是本人，团队 Key 的付款主体是 Team Owner。

创建和更新 API Key 时，`quota`、`rate_limit_5h`、`rate_limit_1d`、`rate_limit_7d` 要求是有限的、非负的、小于 `1e12` 的 USD 数值，以适配数据库的 `DECIMAL(20,8)`；`0` 表示不限额。创建时省略 `expires_in_days` 表示永不过期，提供时要大于 0；更新时用空的 `expires_at` 清除到期时间，用合法的 RFC3339 时间设置到期点。

handler 的早期校验和 service 的最终校验使用同一套规则，内部调用同样要经过校验。

`GET /api/v1/keys/billing-options?scope=personal|team` 返回当前作用域下可以指定的有效订阅摘要，包括 `id`、`plan_id`、`plan_name`、`expires_at`、`groups_restricted` 和 `applicable_groups`。

`GET /api/v1/groups/available?scope=personal|team&subscription_id={id}` 带 `subscription_id` 时，返回付款主体已有的分组权限和这个订阅套餐分组的交集；不带时返回普通的可用分组列表。两个接口在团队作用域下都不会返回成员自己的订阅。可见分组的 `models` 和 `model_protocols` 来自有限模型目录，供客户端配置时选择型号，权限由请求时的分组策略校验。

`include_models` 默认为 `true`；传 `false` 时保留作用域、套餐和分组权限过滤，跳过模型、协议和模型属性计算。使用记录及仪表盘的筛选项使用轻量查询，Key 配置导出使用完整查询。非法的 `include_models` 值返回 400。

网关的 `GET /v1/usage` 除了 Key 配额、订阅或余额字段，总是返回一个 `billing` 对象，至少包含 `mode`、`source`、`preferred_subscription_id`、`available` 和 `unit`：

- `source=subscription` 时，只返回实际选择的订阅的额度和剩余值；指定的订阅失效时，来源仍是这个订阅，并标记 `available=false`，余额不出现。
- `source=balance` 时，只返回付款主体的余额，订阅额度不加载也不展示。
- `auto` 的 `source` 随当前可用的订阅变化。

Key 自身的配额和滚动限额字段不受这些展示规则影响。

<a id="payment_admin_recovery"></a>
## 支付管理恢复

- EPUSDT 回调：`GET/POST /api/v1/payment/webhook/epusdt` 校验 EPay MD5 签名、付款状态与订单绑定，返回 200 纯文本 `success`，见 [EPUSDT 支付](../domains/payments_and_entitlements.md#epusdt_payments)。
- 下单未确认：返回 `503 PAYMENT_CREATE_UNCONFIRMED` 时，`metadata` 提供 `order_id`、`out_trade_no`、`amount`、`pay_amount`、`currency` 和 `expires_at` 供购买页继续查单。

普通取消在无法确认上游支付状态时，返回 `PAYMENT_STATUS_UNAVAILABLE`（503）。某个 provider instance 还有强制过期、尚未恢复的订单时，删除接口返回 `FORCED_EXPIRED_ORDERS`（409）；管理员应当停用并保留这个实例，以便接收迟到的回调。

`GET /api/v1/admin/groups/usage-summary` 返回管理员可见的全局分组汇总，字段是 `today_cost`、`yesterday_cost` 和 `total_cost`。自然日固定使用服务端配置的时区，接口不接受浏览器时区参数，所有管理员在同一个列表里看到的"今日"是同一个时间段。

<a id="personal_recharge_multiplier_api"></a>
### 用户专属充值倍率与下单校验

- 管理员读写：用户 DTO 含可空 `balance_recharge_multiplier`（普通用户不可写）。`PUT /api/v1/admin/users/:id` 与 MCP `users.update` 省略保留、`null` 清除、有限正数覆盖，否则返回 `INVALID_BALANCE_RECHARGE_MULTIPLIER`。
- 列表排序：`GET /api/v1/admin/users` 支持 `sort_by=balance_recharge_multiplier` 和 `sort_order=asc|desc`，同值按同方向用户 ID 排序，NULL 始终排在末尾。
- 下单条款来源：下单不接收客户端倍率或汇率，由服务端按当前条款计算，见[专属充值倍率](../domains/payments_and_entitlements.md#personal_recharge_multiplier)。

结账预览与下单前置 400 校验（保存订单与创建渠道支付前执行）：

| 接口或校验项 | 字段与错误码约束 |
| --- | --- |
| `GET /api/v1/payment/checkout-info` | 需用户 JWT，返回 `subscription_usd_to_cny_rate`、`min_amount`、`max_amount`、`balance_recharge_multiplier`、`default_balance_recharge_multiplier` 与可空 `user_balance_recharge_multiplier` |
| `order_type` | 省略或空串表 `balance`，其余仅接受 `subscription`，未知值返回 `INVALID_CHECKOUT_ORDER_TYPE` |
| 折算与到账金额 | 正数本金折算为零返回 `INVALID_AMOUNT`；余额到账舍入为零、非有限或 `>= 1e12` 返回 `INVALID_CREDITED_AMOUNT` |

<a id="credit_pack_api"></a>
### 额度套餐接口

付费购买成功后会产生 `request_source=credit_pack_purchase` 的使用记录，`model` 为套餐名称，`actual_cost` 为实付价格，成本为 0，`api_key_id` 和 `provider_id` 为 `null`。用户和管理员的使用记录均返回 `request_source`；`user` 来源筛选包含购买事件，购买事件可单独筛选。

使用记录通过 `billing_allocations` 返回各份额度套餐、常规订阅和余额的实际扣额，`balance_amount_usd` 与 `subscription_amount_usd` 提供资金分类合计。界面费用从这些字段显示六位小数的来源明细：有正数套餐扣额时，用户端显示余额、套餐两行；没有套餐扣款时，只显示一行不标注种类的费用金额。管理员端追加一行提供商成本金额；`actual_cost` 仍排除额度套餐消费。

统计响应的 `total_balance_cost` 为余额收入合计，包含已记录的套餐购买收入，与 `total_provider_cost` 分别展示。历史预聚合缺少完整资金明细时，`total_balance_cost` 为 `null`，不得用 `total_actual_cost` 替代。

- 用户 JWT：`GET /api/v1/subscriptions/credit-packs` 返回上架计划 `plans`、本人所有份额 `packs` 和未使用的有效重置卡 `reset_cards`。`issued` 包含购买和管理员分配，`purchased` 只计本人付费购买。网关 `/v1/usage` 的 `source` 描述常规订阅或余额，套餐详情以此接口为准。
- `packs` 每项包含生效、到期时间和 `used`、`daily_used`、`weekly_used`、`monthly_used`、`available`。有周限额的未撤销份额在下次周刷新早于到期时返回 `weekly_reset_at`。手动分配返回 `granted=true` 和 `price=0`，撤销后返回 `revoked_at` 和 `available=0`。
- `reset_cards` 按到期时间升序排列，每项包含 `id`、`card_type`、`kind`、`grant_id`、`plan_name`、`issued_at`、`expires_at` 和 `reset_total`。
- 用户 JWT：`POST /api/v1/subscriptions/credit-packs/purchase` 提交 `plan_id`、`revision` 和 `purchase_id`，成功返回 `{id}`，指向已购份额。`purchase_id` 为 8 至 128 个 ASCII 字母、数字或 `._:-`。重试同一次购买须复用相同的三个值；另购一份使用新标识。服务端从身份和锁定的计划读取付款人、价格与条款。
- 管理员：`GET /api/v1/admin/subscriptions/credit-packs` 包含已下架计划。`POST` 同一路径创建计划，`PUT /api/v1/admin/subscriptions/credit-packs/:id` 携带最新 `revision` 替换条款，两者返回计划 `{id}`。
- 管理员：`GET /api/v1/admin/subscriptions/records` 合并两种订阅后分页，支持 `page`、`page_size`、`user_id`、`status`、`sort_by`、`sort_order`、`kind` 和 `plan_id`。按套餐筛选时须传 `kind=subscription|credit_pack`。`/api/v1/admin/subscriptions` 只列常规订阅。
- 管理记录按 `(kind,id)` 定位。额度套餐的 `assigned_by` 为空表示用户购买，否则是发放管理员的编号。`total`、`used` 和 `available` 分别表示总额度、累计用量和当前可用量。两类记录都用 `weekly_limit_usd`、`weekly_usage_usd` 和 `weekly_window_start` 表示周限额、周用量和周期起点。
- 管理员：`POST /api/v1/admin/subscriptions/credit-packs/assign` 提交 `user_id`、`plan_id`、`revision` 和 `validity_days`（1 至 36500）。请求头 `Idempotency-Key` 使用与 `purchase_id` 相同的字符和长度限制，重试复用原键。成功返回份额 `{id}`，管理员身份取自认证上下文。
- 管理员：`POST /api/v1/admin/subscriptions/credit-packs/:id/manage` 使用份额编号和 `Idempotency-Key`。`action=validity` 携带目标剩余天数 `days`（1 至 36500），`action=reset` 可携带 `reset_total=true` 同时清零累计用量，`action=revoke|restore` 撤销或恢复。成功返回份额 `{id}`。
- 管理员：`POST /api/v1/admin/subscriptions/reset-all-quotas` 立即重置全站生效套餐。请求体为 `{"confirm":true,"reset_total":false}`，返回更新份数 `{subscriptions,credit_packs}`。`reset_total=true` 同时清零额度套餐累计用量。
- 管理员：`POST /api/v1/admin/subscriptions/reset-cards` 提交 `confirm=true`、`kind` 和可选的 `card_type`、`reset_total`，返回新增卡数 `{issued}`。`kind=all` 给每份符合条件的生效套餐各发一张专用卡；`kind=subscription|credit_pack` 必须指定已发放份额的 `grant_id`。同一发卡命令按持有人、套餐种类及份额编号去重。
- `card_type` 默认为 `full`（全套餐）。`weekly`（周限）只适用于设有周限额的生效套餐。周限卡和定向常规订阅卡均不允许 `reset_total=true`。发卡与全站重置均要求 `Idempotency-Key`，拒绝列表筛选参数，重试同一命令时复用原键。
- 可用卡的 `kind` 为 `subscription|credit_pack`，`grant_id` 为绑定份额的正整数编号。`all` 只用于发卡请求，历史共享卡不会出现在可用列表中。
- 用户 JWT：`POST /api/v1/subscriptions/reset-cards/:id/use` 只提交 `{"confirm":true}`，返回 `{subscriptions,credit_packs}`，成功时只会有一份被重置。`409 RESET_CARD_UNAVAILABLE` 表示卡片不可用，包含历史共享卡编号；`409 NO_RESETTABLE_USAGE` 表示绑定套餐没有可恢复的用量，卡片仍可保留。
- 销售条款：`name`、`price`、`total`、`daily_limit`、`weekly_limit`、`monthly_limit`、`validity_days`、`purchase_limit`、`issuance_limit`、`group_ids`、`enabled`。金额最多 8 位小数，有效期为 1 至 36500 天。
- `weekly_limit` 为每 168 小时的额度上限，`0` 表示不限。参见[额度套餐](../domains/payments_and_entitlements.md#credit_packs)和[周期额度窗口](../domains/payments_and_entitlements.md#subscription_quota_windows)。
- `400`：`CREDIT_PACK_INVALID` 参数无效、`CREDIT_PACK_GROUP` 分组无效、`INSUFFICIENT_BALANCE` 可用余额不足。`409`：`CREDIT_PACK_SOLD_OUT` 售罄、`CREDIT_PACK_LIMIT` 触及个人限购、`CREDIT_PACK_CHANGED` 版本或购买标识冲突、已下架、分组已失效或新上限低于已发行量。发生冲突后重新读取套餐。

<a id="subscription_self_revoke_api"></a>
### 订阅自助撤销

`GET /api/v1/subscriptions` 在每条记录中返回布尔字段 `can_self_revoke`，按当前状态和重置后的周期用量计算。用户端据此展示撤销入口。提交 `POST /api/v1/subscriptions/:id/revoke` 需要用户 JWT，服务端重新校验资格。

- 准入与事务：仅接受本人处于 `active` 且最长有限额度周期用量超过 90% 的订阅。周期选择、接续和 Key 改绑见[用户自助撤销](../domains/payments_and_entitlements.md#subscription_self_revoke)。
- 响应结构：`data` 为 `{ revoked_subscription_id, replacement_subscription_id, rebound_api_key_count }`；无接续订阅时 `replacement_subscription_id` 为 `null`，改绑数为 `0`。
- 错误与边界：订阅不存在或不属于当前用户返回 `SUBSCRIPTION_NOT_FOUND`，非 `active` 返回 `409 SUBSCRIPTION_NOT_ACTIVE`，用量未超过门槛或不限额返回 `409 SUBSCRIPTION_QUOTA_NOT_EXHAUSTED`。撤销不退款，用户端无恢复接口。

<a id="usage_export_tasks_api"></a>
### 使用记录后台导出与统计筛选

用户通过 `GET /api/v1/usage` 和 `GET /api/v1/usage/:id` 查看自己的图片下载信息。可用时 `image_downloads` 以从 1 起的图片序号为键，值为 RFC 3339 到期时间。团队所有者可见的其他成员记录和管理员报表均不附带此字段。

`GET /api/v1/usage/:id/images/:index` 核对登录用户与记录中的实际调用人，按本地请求 ID 读取图片。下载支持 `Range`，返回附件并设置 `Cache-Control: private, no-store`。非本人访问返回 403，文件缺失或[超过 12 小时](../operations/observability_and_data_lifecycle.md#data_cleanup)返回 404。下载不重新生图，也不扣费。

用户和管理员的使用记录导出统一通过后台任务生成带 UTF-8 BOM 的 `.csv` 文件：

- 用户路由：`/api/v1/usage/export-tasks` 提供 `GET` 列表、`POST` 创建、`POST /:id/cancel`、`POST /:id/download-ticket` 与 `GET /:id/download`；创建、轮询和换票不占重查询限流配额。
- 管理员路由：`/api/v1/admin/usage/export-tasks` 对应子路径经过管理员认证、面板限流和审计中间件。
- 列表观测：除分页记录外，返回作用域内全量活动任务数 `active_count` 和 `active_ids`，支持 `watch_ids` 查询跨分页任务的终态变化（`watched_items`）。
- 创建参数与幂等：提交左闭右开 `[start_time, end_time)`（支持带偏移 RFC3339 或按 `timezone` 解析的秒级本地时间 `YYYY-MM-DDTHH:mm:ss`）、必填 IANA `timezone` 和筛选条件，接入面板命令幂等执行器（`Idempotency-Key`）。
- 配额校验：活动任务（`pending` 与 `running`）在入库事务内校验配额，超限返回 `429 USAGE_EXPORT_ACTIVE_LIMIT_EXCEEDED`，功能关闭返回 `503 USAGE_EXPORT_DISABLED`。
- 浏览器票据下载：`POST .../export-tasks/:id/download-ticket` 签发 60 秒 HMAC-SHA256 票据（绑定任务 ID、作用域、请求者用户 ID 与过期时间），再经 `GET /api/v1/usage/export-downloads/:ticket` 流式下载。
- 凭据直连与产物状态：API 与 MCP 客户端可持 Bearer 直接请求 `GET .../export-tasks/:id/download`。文件过期或缺失返回 `410 USAGE_EXPORT_EXPIRED`，未完成返回 `409 USAGE_EXPORT_NOT_READY`。

管理员用量统计 `GET /api/v1/admin/usage/stats` 的可选参数 `endpoint_source` 接受 `inbound`、`upstream`、`path`；省略、空值或 `all` 返回全部端点维度，其他值返回 400。摘要字段始终返回，缓存按端点来源分别保存。

管理员性能趋势 `GET /api/v1/admin/usage/performance-trend` 复用用量统计的范围、时区、身份、模型、请求来源与类型、计费和原生压缩筛选。默认包含全部来源，`granularity` 支持 `hour`（默认）和 `day`。不提供请求 ID 查找或端点拆分。缓存按筛选、时区和粒度隔离 30 秒，`nocache=1` 可绕过。

- `points` 按本地时间升序返回有记录的 `bucket`，小时格式为 `YYYY-MM-DD HH:00`，日格式为 `YYYY-MM-DD`。无流量时段省略，未观测的指标均值为 `null`，实测零值保留。
- `avg_ttft_ms` 按各记录冻结的首包或首字模式统计，`avg_duration_ms` 统计含非流式的上游尝试耗时，`avg_tps` 对[单次输出速度](#response_errors)求算术平均。各自分母为 `ttft_sample_count`、`duration_sample_count` 和 `tps_sample_count`，均值保留一位小数。

<a id="announcement_api"></a>
### 公告接口

公告归属 `site` 模块，用户端入口为 `GET /api/v1/announcements` 和 `POST /api/v1/announcements/:id/read`，管理员增删改查和已读状态位于 `/api/v1/admin/announcements`，接入统一的认证、审计和限流中间件。

- 定向与归档：`site` 负责定向条件校验、余额和有效订阅匹配、起止时间、已读及到期归档；管理员查询前先归档过期公告，归档失败直接返回错误。
- 兼容约定：起止时间省略保留原值、传零值清空，分页排序和 JSON 格式保持兼容；重复标记已读保留首次读取时间。

<a id="social_share_image"></a>
### 社交分享封面

`GET/HEAD /api/v1/settings/share-image/:hash` 无须登录，返回当前已保存封面的图片字节，继承公开设置接口限流。路径中的 SHA-256 摘要必须与当前图片一致；图片已替换、已移除或摘要错误返回 404，存储故障返回错误响应。

- 响应头与条件请求：成功响应带实际图片 `Content-Type`、`X-Content-Type-Options: nosniff`、摘要 `ETag` 与 `Cache-Control: public, max-age=3600, must-revalidate`，支持条件请求与 `HEAD`；错误响应使用 `no-store`。
- 更换与移除：更换图片会生成新地址；移除后源站停止提供旧内容，但客户端和社交平台已缓存的副本可能短期保留。

<a id="site_pages"></a>
### 站点页面

- 访问控制：Markdown 正文需用户 JWT 且菜单可见；管理员页面仅对管理员开放；页面列表需管理员权限。图片接口公开无需 JWT，仅接受普通可见页面的 PNG、JPEG、GIF、WebP、SVG、AVIF、ICO 和 BMP 文件，Markdown 正文与图片响应格式相互独立。
- 路径与句柄安全：图片路径及符号链接目标均校验扩展名；正文符号链接越出页面根目录返回 404，目录内上限 1 MiB，校验与限量读取在同一文件句柄上完成。
- 语言回退：正文依次查找 `pages/<slug>/<locale>.md`、`pages/<slug>.md` 并经 `Content-Language` 报告实际语言；语言专属图片缺失时回退公共目录。

### 备份与系统维护

`/api/v1/admin/backups`（`backup`）和 `/api/v1/admin/system`（`ops`）需管理员身份和 step-up；恢复操作复核密码、校验 ID 并使用幂等 envelope。旧 `/api/v1/admin/data-management/*any` 折叠为单条 `410 Gone` 响应，不暴露于 `adminapi`/MCP 目录。

`notify_mode` 支持 `silent`、`popup` 和 `banner`。`banner` 在用户 API 密钥、仪表盘和使用记录页的标题区域共用展示，使用已有公告的状态、定向和有效期规则。已读状态不隐藏顶部公告。管理员在公告管理中选择“顶部公告（三页共用）”并发布，内容和格式仍保存在公告的本地化正文中，无需新增数据库列。保存或删除后刷新当前管理员会话的公告缓存；其他会话沿用公告刷新策略。

顶部公告编辑工具支持选区加粗和 12 至 48px 字号，未选中文字时应用于全文。正文支持 Markdown、`strong` 和带 `font-size` 的 `span`。前端先消毒 HTML，再只保留段落、换行、强调、列表及范围内的整数字号；链接、图片、脚本、事件属性和其他样式不进入顶部区域。

字体栈优先 Times New Roman，中文回退到宋体（SimSun、Songti SC）；缺少系统字体时依次使用 Noto Serif CJK SC、站点已有的 Noto Sans SC 或通用衬线字体，不从外网下载商业字体。

公告的用户端和管理端 handler、DTO 在 `site/httpapi`，接入相同的认证、审计和限流。用户入口是 `GET /api/v1/announcements` 和 `POST /api/v1/announcements/:id/read`；管理员的增删改查和已读状态在 `/api/v1/admin/announcements` 下。
### SystemOne 与 MCP OAuth 入口

- SystemOne：`POST /v1/systemone` 使用网关 API Key 认证，支持普通 Key 和复合 Key。分组开放 `systemone` 后调度至已启用该协议的 Jev API Key 提供商，请求字段、成功响应和用量异常处理见 [Jev 与 SystemOne](jev_upstream.md)。
- MCP OAuth：`/mcp` 接受专用 Token 与 OAuth access token；发现与协议端点返回标准 OAuth JSON，浏览器授权与管理位于 `/api/v1/admin/mcp/oauth`（管理员 JWT），见 [MCP OAuth 应用授权](mcp_management.md#oauth_authorization)。

<a id="write_idempotency"></a>
## 面板命令幂等

需要幂等保护的用户和管理员写接口共用同一幂等协调机制（由 `idempotency` 负责认领、指纹、重放、冲突、退避和响应存储）。

- 键构成与冲突：命令身份由业务 scope、操作者范围、HTTP 方法、路由和 `Idempotency-Key` 组成；同键不同 payload 触发指纹冲突。
- 响应头与保存：重放响应带 `X-Idempotency-Replayed: true`，处理中或退避中返回 `Retry-After`；响应脱敏后保存，超长响应写入占位 JSON `{"_omitted":true,"reason":"response_too_large"}`（实时响应仍完整返回），TTL 与 observe-only 由协调器控制。
- 存储故障策略：用户侧与管理员幂等接口均仅采用 fail-close 语义，存储不可用或记录解码失败时拒绝请求，不提供 fail-open 降级模式。
- 分层与停机：面板命令幂等与 billing 资金事务去重是两层独立保护；维护操作锁拥有独立全局范围与续租机制。应用停机时等待幂等清理 worker 退出后才关闭数据库。

<a id="response_errors"></a>
## 响应、错误与性能计时

### 面板 Envelope 与业务错误

面板和内部 REST 接口统一使用 envelope：

```json
{
  "code": 0,
  "message": "success",
  "data": {}
}
```

- 列表分页使用 `items`、`total`、`page`、`page_size` 和 `pages`；创建和异步接受可返回 201 和 202。
- 插件 API 代理的有效响应透传插件原始 body 和状态码；代理自身的鉴权、路由和传输错误仍用面板错误格式。插件 UI 描述和管理接口沿用普通 envelope。
- 业务错误定义在 `pkg/apperror`（`ApplicationError`），由 `server/httpx` 映射 HTTP 状态码，可携带 `reason` 和字符串 `metadata`，自定义状态码按原值映射。未知错误按 500 返回，脱敏详情仅记服务端。

浏览器共享客户端默认等待 30 秒。未收到 HTTP 响应时，超时使用 `status: 0`、`code/reason: REQUEST_TIMEOUT` 和超时提示；连接失败使用 `reason: NETWORK_ERROR` 并保留传输错误码。两类错误都保留请求路径，用户主动取消的请求保留 Axios 取消类型，页面可据此忽略中断。

错误实体只在 `pkg/apperror` 定义，HTTP 映射和面板 envelope 在 `server/httpx`。使用方直接使用具名的错误类别，code 数值、字段、`errors.Is/As`、cause 和 metadata 的复制方式都保持兼容；自定义状态码按原值映射。

### 网关协议错误

网关内置错误固定使用英文，并按调用方协议格式返回（认证失败、未分组、复合 Key 和本地能力拒绝同样使用当前协议 writer）：

| 协议入口 | 错误结构 | 分组禁用协议（403）错误标识 |
| --- | --- | --- |
| OpenAI | `error` 对象 | `protocol_not_allowed` |
| Anthropic | `type: error` 加嵌套错误 | `permission_error` |
| Gemini / Google | HTTP code、message、status | `PERMISSION_DENIED` |

- 分组禁用客户端协议时，在提供商选择、计费、重试和 fallback 之前返回 403 并记录 `LocalPolicyDenied`。模型列表 GET 不受生成协议开关限制。
- 错误响应隐去上游凭据、代理 URL、原始 service account、数据库错误和未脱敏请求正文。流式响应一旦开始，无法再写普通 JSON 错误，只能按流协议结束或发送协议允许的错误事件。

<a id="chat_cost_errors"></a>
### 对话费用保护拒绝

仅[对话费用保护](../domains/routing_and_billing.md#chat_cost_guard)在转发前拦截的下列四类请求使用英文金额提示，并以 `No charges were incurred.` 结尾。普通 RPM、其他资金准入、服务故障和已经转发的请求均不附加该提示。

| HTTP | 错误码 | 提示内容 |
| --- | --- | --- |
| 400 | `request_cost_limit_exceeded` | 预估费用与单次上限，建议缩短对话或换用低价模型 |
| 429 | `concurrent_quota_exceeded` | 预估费用与当前可用额度，建议等待其他请求结束后重试 |
| 403 | `insufficient_estimated_quota` | 预估费用与可用额度，建议缩短对话或充值，自动结算另建议购买订阅 |
| 403 | `insufficient_subscription_quota` | 预估费用与指定订阅剩余额度，建议缩短对话或切换订阅，符合条件的本人另提示可在面板撤销 |

- 金额使用站点余额单位的英文显示名，缺少译文时回退到站点原文。默认两位小数，小额和相近的费用按需提高精度。不披露透支容忍值或估算系数。
- OpenAI 与 Anthropic 在 `error.code` 返回错误码。已提交的 SSE 保留 HTTP 状态，Responses 使用 `response.failed` 的 `response.error`，Chat 与 Messages 使用 `event: error`。
- Gemini 原生与转换路径保留 Google 数值 `error.code` 与 `status`，在 `error.details` 的 `google.rpc.ErrorInfo` 中提供大写 `reason` 和原码 `metadata.code`，流式为纯 data 帧。
- Responses WebSocket 先发 `type: error` 文本事件，含 `status` 与完整 `error` 对象，再以 1008 关闭。关闭原因只含错误码和未扣费提示，保持在网关 120 字节限制内。

### 使用记录性能观测与计时

`usage_logs.timings` 唯一保存计时观测：

- 接口字段：`/api/v1/usage` 返回 `ttft_ms`、`tps`、`ttft_mode`；管理端另返回 `detailed_timing` 与按需记录的 `protocol_conversion`（见[信息丢失上报](../architecture/protocol_conversion.md#loss_accounting)）。
- 请求关联：请求详情按请求 ID 批量关联 usage 并分别展示，不回写请求摘要、不从 Ops 日志补值；历史无快照显示未记录。
- 时刻基准：`timings` 保存当次模式、流式与完成状态、usage 完整性及相对于所属逻辑请求入口的毫秒 `values`：

| 类别 | 字段 | 口径说明 |
| --- | --- | --- |
| 上游单次尝试 | `upstream_started_ms`、`upstream_first_event_ms`、`upstream_first_output_ms`、`upstream_last_output_ms`、`upstream_finished_ms` | 归属产生该条 usage 的同一次上游尝试。首包和首字分别减去本次 `upstream_started_ms`，排除排队与先前失败尝试。`duration_ms` 为该次尝试耗时，请求摘要总耗时覆盖整个逻辑请求。 |
| 首次准入分解 | `request_body_read_ms`、`preprocess_ms`、`user_slot_wait_ms`、`provider_slot_wait_ms`、`retry_provider_slot_wait_ms`、`provider_slot_acquired_ms` | 分解首次准入前耗时：原始 body 读取才计入 `request_body_read_ms`，容量检查执行时间归 `preprocess_ms`，等待只统计检查间排队，`retry_provider_slot_wait_ms` 单列后续重试等待。`provider_slot_acquired_ms` 是首次取得槽位的时刻，不可与连接、发送、响应和输出事件作时长相加。 |
| 准入冻结标记 | `timing_admitted` | 启用 HTTP 文本计时的请求（含原生 Gemini 和 Antigravity 专用入口）在取得槽位后、粘性绑定和上游执行前记录准入，首次置为 `1` 并冻结四段耗时与槽位时刻，重试不移动；始终未取得槽位保持 `0` 且无槽位时刻。 |
| 可选细分子阶段与载荷体积 | `request_raw_bytes`、`request_decoded_bytes`、`request_compressed`、`upstream_request_bytes`；`request_body_decode_ms`、`ingress_validate_ms`、`bootstrap_ms`、`moderation_extract_ms`、`moderation_external_ms`、`session_ms`、`scheduler_select_ms`、`provider_prepare_ms` | 按实际路径附带于 `detailed_timing` 和失败阶段快照。`request_decoded_bytes` 为解压与宽容 JSON 规范化后字节，`request_compressed` 为 `0`/`1`，`upstream_request_bytes` 为当次上游实际发送字节。准入前子阶段属 `preprocess_ms` 细分，`provider_prepare_ms` 为取得槽位后至上游交换开始前的报文准备耗时，均不改变前述四段准入耗时求和关系。 |
| 下游交付时刻 | `first_visible_output_ms`、`first_downstream_flush_ms` | 分别表示成功写入最终下游 writer 和包含上游事件的首次 HTTP Flush（可由元数据触发）；二者不证明客户端已收到或渲染，本地错误与排队心跳不建立。 |

入口诊断还保存 `auth_started_ms`、`auth_finished_ms` 和 `moderation_started_ms`、`moderation_finished_ms`。认证范围包含选组、资金和 Key 准入；复合 Key 提前读正文时，它与正文读取区间重叠。审核时刻包围启用状态下的 HTTP 审核入口；审核关闭时直接跳过该入口，这两项缺失。它们都是相对请求入口的时刻，不能与四项准入耗时相加。

`request_body_read_started_ms` 是第一次调用原始 Body.Read 的时刻；`request_body_first_byte_ms` 和 `request_body_last_byte_ms` 是读取返回正数字节的首次、末次时刻。`request_body_read_finished_ms` 在 EOF 或读取错误时记录，`request_body_read_failed` 用 0 表示 EOF、1 表示错误，尚未结束时两项缺失。

`request_body_received_bytes` 包含与错误一起返回的部分字节，记录解压前的传输正文大小；`request_content_length` 保留入口声明长度，未知长度缺失。解压和复合 Key 内存重放不会增加收到的字节数。读取开始前等待属于认证或其他处理，原始读取结束到审核入口之间包含解压、解析和校验。

没有 usage 的失败请求在 `failure_timings` 保留上述诊断。正文读取失败，或正文读取、入口至审核、入口至认证结束任一达到 3 秒时，系统日志记录 `gateway.ingress_timing` 和请求 ID；字段仅包含数值计时、字节数和状态。应用观测从到达应用开始，不能区分应用之前的客户端网络与代理缓冲，需要结合代理和客户端计时。

请求体大小显示按 `request_raw_bytes`、历史记录的 `request_body_received_bytes`、`request_content_length` 顺序选择首个已记录值，零字节也视为已记录。管理员 Excel 导出的阶段详情保留这些原始字段和新增子阶段，历史记录缺失的值留空。

内容判定与 TPS 计算规则：

- 首事件与有效内容：首事件允许正常元数据，排除心跳和空保活 delta。有效内容包括正文、明文思考、工具名称及实际参数，排除单独角色、ID、空占位、签名和密文；重复的完整终态不延长输出区间。
- 文本输出速度：`TPS = output_tokens × 1000 ÷ (upstream_finished_ms − upstream_started_ms)`，每条记录保留一位小数。上游正常完成、用量完整、输出 token 与耗时均为正时才计算。流式、单块和非流式文本响应均可参与统计。图片或视频生成、历史 Live 请求及缺少起止观测的记录不参与。仅输入图片、输出文本的请求仍可计算。
- 计时区间：从本次上游调用开始计到接收最终响应，包含等待首字、传输内容和接收末尾用量的时间。`upstream_last_output_ms` 标记最后一次有效输出，不是本分支的 TPS 终点。客户端上传、准入排队和先前失败尝试不计入区间。`ttft_mode` 只影响首包或首字延迟。
- Chat 与 Responses 完成判定：Chat 流的非空 `finish_reason` 或最终输出 usage 即可确认完成，不要求额外 `[DONE]`（缺最终计数仍不生成 TPS）。Responses 分别记录工具名与输入参数是否到达，参数首次出现在 `.done`、完整 item 或完成快照中计入有效输出，后续重复不延长区间。
- 协议与缺失口径：HTTP 文本流、协议转换和文本 WebSocket 共用内容判定（WS 每轮及重试独立归属）。非流式上游不记录首字和首事件；上游流式、下游缓冲按各自模式展示；未知字段保持缺失，实测零保留为零，不适用字段不补造。

## 请求关联

本地请求 ID 贯穿 HTTP 响应、日志、使用记录、错误、审核和审计。`usage_logs.billing_key` 保存资金去重值，账本和资金去重表既有字段继续保存历史动作键；客户端重试生成新调用 ID，任务重放按业务动作键去重。

- 诊断查询：管理员经 `/api/v1/admin/requests` 按 `request_id`（支持调用方与供应商 ID 别名）查询详情，状态写接口同样需管理员身份；普通用户在使用记录中筛选与复制请求 ID。
- 异步落库：后台完成任务携带请求快照，在独立超时内写入用量和请求摘要。协议、兼容头和权限细节见[请求 ID 与请求查询](../operations/request_lookup.md)。

## 已移除的接口

以下路径和字段已下线，无兼容 handler、重定向或弃用提示，调用方须改用新接口：

| 路径或字段 | 返回 | 替代方案 |
| --- | --- | --- |
| `GET /api/v1/requests`、`GET /api/v1/requests/:request_id` | `404` | 管理员使用 `/api/v1/admin/requests`，普通用户通过用量记录查看 |
| `GET`、`PUT /api/v1/admin/settings/openai-oauth-import-defaults` | `404` | 在提供商创建表单或导入文件中填写配置 |
| `GET /v1/sub2api/billing` | `404` | 无；不再享有 API Key 非消费请求豁免 |
| `GET`、`PUT /api/v1/admin/providers/upstream-billing-probe/settings`、`POST .../upstream-billing-probe/batch`、`PUT`、`POST /api/v1/admin/providers/:id/upstream-billing-probe` | `404` | 无 |
| `POST /api/v1/admin/providers/:id/refresh-tier`、`POST /api/v1/admin/providers/batch-refresh-tier` | `404` | 个人与 Google One 账号改用 Antigravity 平台自动同步订阅档位；GCP Code Assist 在刷新与授权时自动同步 tier |
| `POST /api/v1/admin/providers/check-mixed-channel` | `404` | 提供商写入时直接校验 |
| `GET /api/v1/user/platform-quotas`、`GET`、`PUT /api/v1/admin/users/:id/platform-quotas`、`POST /api/v1/admin/users/:id/platform-quotas/reset` | `404` | 提供商上游额度、余额、订阅、团队和 Key 限额各自接口 |
| `/api/v1/admin/channels` | `404` | `/api/v1/admin/pricing/configs` |
| `/api/v1/admin/pricing/defaults/models`（批量补入目录模型） | `404` | 在价格配置中手动添加模型规则 |
| `GET /api/v1/admin/groups/:id/stats`（管理员已认证） | `404` | `/admin/groups/usage-summary` 和 `/capacity-summary` |
| `GET /api/v1/admin/redeem-codes/stats` | 按兑换码 ID 路由处理，返回非法 ID 的 `400` | 列表条目和分页总数 |
| 综合设置 `default_platform_quotas`、`auth_source_default_*_platform_quotas`、`allow_ungrouped_key_scheduling` | `400` / `REMOVED_SETTING_FIELD` | 无 |
| Key 的 `fallback_to_default_group_when_unavailable`（含 `false` 和 `null`） | `400` | `fallback_when_group_unavailable` |
| 分组的 `platform`、`is_default` | `400` | `allowed_protocols` 等协议字段 |
| `messages_dispatch_model_config` | `400` | `routing_policy.model_mapping` |
| `GET`、`PUT /api/v1/admin/settings/beta-policy` | `404` | 分组 `anthropic_fast_policy` 与 `anthropic_context_1m_policy` |
| 综合设置 `openai_fast_policy_settings` | 忽略（不保存、不返回） | 分组 `openai_fast_policy`、`openai_fast_allowed_tiers` 与 `openai_fast_disallowed_action` |
| 价格配置 `flex_multiplier` | `400` | `ultrafast_multiplier` |
| 综合设置 `grok_cross_client_model_map_enabled` | `400` | 分组或提供商手动配置的模型映射 |
| `/v1/images/batches` 及其全部子路径（含无 `/v1` 前缀别名） | `404` | 同步生图使用 `/v1/images/generations`、`/v1/images/edits` 或 Gemini `:generateContent`；控制台异步生图使用创作台 `/api/v1/creative/*` |
| 分组 `allow_batch_image_generation`、协议 `image_batches`、上游协议 `gemini_batch_generate_content` / `vertex_batch_prediction` | `400` | 无 |
| 价格配置 `batch_image_discount_multiplier`、`batch_image_hold_multiplier` | `400` | 无 |
| `POST /v1/live`、`GET /v1/live/:call_id`、`POST /backend-api/codex/realtime/calls`、`GET /backend-api/codex/:call_id` | `404` | 无（OpenAI Live 已移除；xAI Grok 实时语音仍保留 `GET /v1/realtime`） |
| `GET /api/v1/admin/groups/live-capability` | 已从路由/OpenAPI/MCP 移除；命中 `/api/v1/admin/groups/:id` 按非法 ID 返回 `400` | 无 |
| 分组 `allow_live`、协议 `openai_live` | `400` | 无（`tokenrouter-data` v2 归档导入会自动忽略 OpenAI OAuth 中的旧 `openai_live`） |
| `/api/v1/admin/data-management/*`（原 17 条路由） | `410` | 折叠为单条通配 `410 Gone`（不入 MCP 目录）；改用 `/api/v1/admin/backups` |
| `GET /api/v1/admin/ops/ws/qps` | `404` | 改用 `GET /api/v1/admin/ops/realtime-traffic` 等 HTTP 轮询接口 |

<a id="product_name_compatibility"></a>
## 产品名称兼容

- 数据导入导出：提供商和代理导出使用 `type=tokenrouter-data`、`version=2`；导入兼容 `type=sub2api-data` 的 v2 文件，拒绝 v1、缺版本或含不支持字段的文件，不因此重新启用旧账号集合。
- 关联请求头：网关响应同时输出同值的 `X-TokenRouter-Request-ID` 和 `X-Sub2API-Request-ID`；入口会剥离这两个内部头，调用方无法指定内部身份，也不会透传给上游。`X-Client-Request-ID` 用法不变。
- Grok 缓存头：Grok 请求缓存开关优先读取 `X-TokenRouter-Grok-Client-Tool-Cache`（显式关闭优先），缺失时兼容 `X-Sub2API-Grok-Client-Tool-Cache`，二者仅本地生效。
- 浏览器存储键：语言设置和登录协议确认使用 `tokenrouter_` 前缀。新键无值时复制旧键值（协议仍按 revision 判定）；新键已有值或撤回记录时以新键为准。可重建缓存直接使用新名，旧缓存自然失效。

## 新增接口检查清单

1. 明确归属路由族（common、auth、user、admin、payment、gateway 或页面路由），复用既有前缀和模块入口。
2. 核对认证方式（无认证、JWT、管理员、step-up、API Key、provider 签名或短期票据）及对象级 owner 校验。
3. 核对 body 与 header 限制、面板限流、审计、Ops 采集、request ID 与 client request ID、Server-Timing 是否适用。
4. 确认响应格式为面板 envelope 还是 OpenAI、Anthropic、Google 协议格式，并验证流式开始后的错误路径。
5. 同步更新后端路由接口测试、HTTP 与用例测试，以及前端 API 模块。
6. 检查是否存在动态路由冲突，避免 wildcard 或子路径吞掉已移除或专用固定端点。
7. 涉及 `/api/v1/admin/*`、自定义 JSON 解码、动态配置 map 或管理响应 DTO 时，同步登记管理操作目录、`JSONSchemaDefinition()`、MCP 脱敏分类与模块译名，并通过 `TestMCPCatalog*` 与 `TestMCPResponseDTOSensitiveKeysClassified`。

- 相关接口文档：[上游提供商能力矩阵](upstream_provider_matrix.md)、[网关错误响应策略](gateway_error_policy.md)、[接口目录](index.md)。

## 运行时性能与慢响应保护

这些接口均挂载在原管理员路由与操作目录下，普通用户不能读取或修改。

| 方法与路径 | 行为 |
|---|---|
| `GET /api/v1/admin/ops/runtime-performance` | 当前进程采样；`history=true` 加载历史，`time_range` 只接受 `1h/6h/24h/7d/30d`，默认 `6h` |
| `GET /api/v1/admin/providers/slow-protection` | 全局配置；`health=true` 附带有界健康窗口及事件，过滤已停调提供商 |
| `PUT /api/v1/admin/providers/slow-protection` | 保存全局 `off/observe/automatic` 模式、基础/高级开关、校准阈值、重试预算与显式供应商故障组 |

运行时响应包含 `enabled`、`current`、`points`、`bucket_seconds`；每点的 14 个可空数值依次为进程逻辑核数、GC CPU%、Assist%、Go 管理内存 MiB、当前堆 MiB、存活堆 MiB、软限制 MiB、分配 MiB/s、GC/s、暂停 P95 ms、暂停 P99 ms、主机逻辑核数、主机 CPU%、容器内存 MiB。无基线或缺测为 `null`，长窗口暂停统计为分钟分位数最大值。

管理员保存的慢响应保护配置 JSON 最多 64 KiB，只接受一个已知字段对象；业务请求正文大小限制独立于此配置上限。自动保护必须显式 `calibrated=true` 并填写正的阈值和预算；非法配置返回 400，保存失败保留原内存状态。供应商故障组要求唯一名称，每组 2 至 128 个正提供商 ID，不允许重复归属。近期事件在内存中有界保留，持久事件使用原系统日志链路。

- 相关架构与领域文档：[身份与租户](../domains/identity_and_tenancy.md)、[网关请求生命周期](../architecture/gateway_request_lifecycle.md)、[支付与权益](../domains/payments_and_entitlements.md)。
