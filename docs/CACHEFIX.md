# Sub2API Codex 缓存版

本分支 `fix/codex-cache-v2` 基于 Sub2API v0.2.28，包含上游 [#9376](https://github.com/Wei-Shaw/sub2api/pull/9376) 的两个提交（截至 b8ef759a0）。Codex 对照版本为 0.177.3。GPT-6.2 和 GPT-6.3 的基础指令保留在 input 中，单轮指令留在顶层，兼容 Responses Lite 开头的 additional_tools。

## 部署和账号设置

- 固定版本使用 `ghcr.io/mxdlzg/sub2api:0.2.28-cachefix.2`。跟随稳定版使用 `ghcr.io/mxdlzg/sub2api:cachefix`。候选版为 `ghcr.io/mxdlzg/sub2api:cachefix-preview`，可能尚未通过全部测试。
- 升级前按上游部署说明备份 PostgreSQL。保留原配置和数据卷，修改 Compose 的 image 后拉取并重建服务。
- 在管理后台创建或编辑 OpenAI 账号，找到提示词缓存策略。批量编辑时可仅修改时长或仅修改诊断开关。
- 使用 Codex 且经常间隔半小时以上继续长会话时，可先给一个账号选择“未指定时使用 12 小时”，启用诊断。无需客户端另行覆盖 prompt_cache_key。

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

在后台「系统日志」中搜索 `openai.prompt_cache_diagnostics` 可查看上游已确认的未命中原因及 token 数。常规命中和未返回诊断的请求不写入该索引。需启用运维日志并允许 info 级别。

启用账号 extra.openai_prompt_cache_diagnostics 后，原生 HTTP Responses（含 SSE）会按分组、用户、API Key、上游账号和会话隔离前一条完成的响应 ID。仅使用显式会话头或非空 prompt_cache_key。此索引在单个实例内最多保留 1 小时，与模型缓存生命周期独立。切换实例或账号可能重新建立基线。客户端显式设置的 comparison_response_id 优先。

搜索服务端日志 `openai.prompt_cache_diagnostics`，检查 outcome、reason、cached_tokens、ttl_30m_tokens 和 ttl_12h_tokens。baseline 表示建立基线，not_reported 表示未获得可用诊断，不代表缓存未命中。tools_changed、input_changed 等含义见 [缓存诊断](https://developers.openai.com/api/docs/guides/prompt-caching/diagnostics)。命中率按读量除以普通输入、写入和读取之和计算。单轮顶层 instructions 仍可能产生普通输入费用。

## 维护

[追踪报告](https://github.com/mxdlzg/sub2api/issues/1) 每日北京时间 09:23 计划更新，GitHub 可能延迟执行。追踪工作流位于默认分支 main。上游出现新稳定版时，在 fork 内尝试创建草稿 PR 并报告合并冲突。文档和 Codex 源码通过指纹发现变化，语义仍需人工审核。

维护分支推送后由 Actions 构建预览镜像。在 [Promote tested cachefix image](https://github.com/mxdlzg/sub2api/actions/workflows/cache-promote.yml) 输入该分支完整 SHA，可将同一镜像晋升为正式版。要求对应 push 的 CI 和预览构建成功、两个平台的 OCI 标签匹配、五份归档校验通过、VERSION 尚未发布。发布后固定版本标签和 cachefix 指向同一镜像清单。
