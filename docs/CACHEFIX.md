# Sub2API Codex 缓存版

本分支基于 [Sub2API v0.2.32](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.32)（并同步至最新上游 `main`），Codex 对照版本为 0.179.0。GPT-6.3、HTTP 提示词前缀和模板处理沿用上游实现。WebSocket 的 Codex OAuth 请求仅对 GPT-6.2、GPT-6.3 将 input 中的 system 角色原地改为 developer，保留工具、配置更新和单轮指令的顺序。旧客户端放在顶层 instructions 的基础提示词不再自动迁移。

## 部署和账号设置

- 固定版本使用 `ghcr.io/mxdlzg/sub2api:0.2.32-cachefix.1`。跟随稳定版使用 `ghcr.io/mxdlzg/sub2api:cachefix`。候选版为 `ghcr.io/mxdlzg/sub2api:cachefix-preview`，可能尚未通过全部测试。
- 升级前按上游部署说明备份 PostgreSQL。保留原配置和数据卷，修改 Compose 的 image 后拉取并重建服务。
- 在管理后台创建或编辑 OpenAI 账号，找到提示词缓存策略。可批量编辑缓存时长。
- 使用 Codex 且经常间隔半小时以上继续长会话时，可先给一个账号选择“未指定时使用 12 小时”。无需客户端另行覆盖 prompt_cache_key。

| 账号 extra.openai_prompt_cache_policy | 实际请求行为 |
| --- | --- |
| inherit 或未设置 | 沿用客户端配置 |
| default_30m | 仅在未设置 ttl 时添加 30m |
| default_12h | 仅在未设置 ttl 时添加 12h |
| force_12h | 覆盖请求级 ttl 为 12h，保留客户端显式断点 |
| mixed | 开头的 developer 文本使用 12h 断点，其余使用 30m。已有 ttl、显式模式、断点、增量续链或无适合的文本时跳过 |

适用于受支持的 GPT-5.6 / 6.x Responses 创建请求，包括普通转发、透传、WebSocket response.create，以及转换成 Responses 的 Messages / Chat。压缩和 token 计数子路径不注入策略。HTTP 上游明确以 400 拒绝网关新增选项时可撤回覆盖后重试。WebSocket 不自动重放已发送的创建帧。

公开 API 的 [缓存文档](https://developers.openai.com/api/docs/guides/prompt-caching) 规定 30m 和 12h 写入分别按普通输入的 1.25 倍和 2.5 倍收费。Codex OAuth 和第三方兼容端点可能拒绝或忽略该字段。请求成功不能证明延长成功。先看管理后台用量表的 12h 写入标记，再比较同账号、同模型、同会话间隔 30 分钟以上的后续读量。没有写入明细时无法仅凭该行判断时长。

## 排查未命中

在管理员用量记录的 Token 列点击「诊断」，包括读取为 0 的记录。仅在点击后查询数据库，无需开启运维日志。HTTP、SSE 和 WebSocket 共用已保存的用量数据。命中率按读取量除以普通输入、缓存写入和读取之和计算。写入时长分桶已含在写入总量内。

按同一用户、API Key、分组和显式会话 ID，在此前 48 小时内查找最近一条有输入的记录。按记录时间排序，同一时间按 ID 排序。可对比上游账号、模型、连接方式、服务等级、推理强度、输入和缓存量。并发请求或分支会话的上一条记录未必对应实际复用的前缀。没有会话 ID 或无匹配记录时仅展示本次数据。

升级后忽略原有 extra.openai_prompt_cache_diagnostics 开关，不自动添加 comparison_response_id，不再维护诊断索引。保留客户端显式传入的参数和独立的 TTL 策略。[官方诊断](https://developers.openai.com/api/docs/guides/prompt-caching/diagnostics) 需要在创建请求时指定比较对象，事后仅能用已有记录排查。点击不会重放请求，也不能确认上游缓存是否过期或工具、提示词、缓存键发生的变化。

## 维护

[追踪报告](https://github.com/mxdlzg/sub2api/issues/1) 每日北京时间 09:23 计划更新，GitHub 可能延迟执行。追踪工作流位于默认分支 main。上游发布新的稳定版时，工作流会尝试创建临时分支 `cache-watch/<版本>` 和指向 `dev` 的草稿 PR，并报告合并冲突。升级合入或放弃后可删除对应临时分支。文档和 Codex 源码通过指纹发现变化，语义仍需人工审核。

仓库保留两个长期分支。

- `main` 是默认分支，保留稳定版代码和发布工作流。已发布版本可从 [Releases](https://github.com/mxdlzg/sub2api/releases) 按标签检出。
- `dev` 用于同步上游、修改补丁和验证新版本。推送后由 Actions 运行 CI，构建候选镜像 `cachefix-preview`。

准备发布时，在 `dev` 更新 `backend/cmd/server/VERSION`，推送并等待 CI 和 Release 成功。从 `main` 运行 [Promote tested cachefix image](https://github.com/mxdlzg/sub2api/actions/workflows/cache-promote.yml)，输入 `dev` 最新提交的完整 SHA。工作流校验两个平台的 OCI 标签、五份归档及版本唯一性，发布固定版本、`cachefix` 和 `latest`，再将 `main` 快进到已发布的提交。若两个分支已经分叉，先在 `dev` 合入 `main` 并重新验证。
