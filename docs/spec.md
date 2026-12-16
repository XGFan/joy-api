# API 规范

本仓库是自研服务程序接口与对外文档的唯一来源。决定的理由和否决的方案见 [decisions.md](decisions.md)，各服务的接入状态见 [rollout.md](rollout.md)。

## 1. 范围与读者

- 适用：自研、部署在 k3s、对外提供程序接口的服务。首批 12 个，清单见 rollout.md。
- 读者：首要是 AI agent 与脚本；人看同一份文档渲染出的网页。
- 只把**程序面**（给程序调用的接口）写进对外文档。网页后端、管理面、内部 webhook、集群内接口不写。
- 本规范约束程序面 `/v1` 的全部接口。为现有调用方保留的旧路径行为不变、不受本规范约束，记入各项目 `TODO.md`，迁移时下线（第 8 节）。

## 2. 接口的几个面

| 面 | 前缀 | 鉴权 | 对外文档 |
|---|---|---|---|
| 程序面 | `/v1/` | Bearer key，服务自己校验，不挂 tinyauth | 写，遵守本规范 |
| 网页面 | `/api/` | tinyauth，或服务自有登录 | 不写 |
| MCP | `/mcp` | 服务自有 | 写在 `x-mcp` 里（3.4 节） |
| 协议兼容 | 按被模仿的协议（OpenAI 的 `/v1`、Bark 的根路径） | 按协议 | 写，但不套用第 5 节约定 |
| 旧路径 | 原样 | 原样 | 不写，记入 `TODO.md` |

网页面与程序面的共用规则：

- 领域逻辑与业务代码永远共用。
- 路由用白名单：先定义程序面的路由，挂在程序端口的 `/v1` 下；网页面可以复用同一组路由，再加网页专用路由。禁止把整套路由原样挂两次。
- 默认共用接口定义。网页需要新字段时只能加可选字段；需要改形状时，把该接口拆到网页面，程序面不动。
- 以下四类只放网页面：登录、key 与配置管理；动真钱或不可逆的写操作；为某个页面拼装的聚合接口和浏览器专用协议（WebSocket、Web Push）；内部 webhook。
- OpenAPI 只从程序面生成。响应里的链接（`poll_url`、下载地址）按程序面前缀生成，或者只返回 id。

## 3. 文档

### 3.1 路径

每个服务的域名根下固定四个路径，全部免鉴权公开，Ingress 优先级高于前端页面的兜底路由：

| 路径 | 内容 | 由谁提供 |
|---|---|---|
| `/openapi.json` | OpenAPI 3.1，从代码生成 | 服务自己（程序端口） |
| `/llms.txt` | 短入口，遵守 llmstxt.org | api-docs 渲染 |
| `/llms-full.txt` | 完整接口参考 | api-docs 渲染 |
| `/docs` | 交互式文档网页 | api-docs 渲染 |

- 旧的文档路径（rainbow 的 `/openapi.yaml`、mailhub 的 `/v1/openapi.json` 等）302 到新路径。服务自带的文档页（FastAPI 的 `/docs`、rainbow 的 RapiDoc 页、temp-mail-hub 自己的 `/llms.txt`）下线。
- 文档里不得出现密钥、内网地址、成员 id，以及只该运维看到的信息。
- 总入口：`https://docs.test4x.com/llms.txt` 给 agent，`https://docs.test4x.com/` 给人，列出全部服务的名字、一句话和各自 `llms.txt` 链接。

### 3.2 语言

OpenAPI 里的全部描述、`llms.txt`、程序面错误的 `message` 用英文。本仓库的文档用中文。

### 3.3 OpenAPI 质量底线

- 每个操作：`operationId`（camelCase、动词开头）、summary、参数与请求和响应的 schema、它可能返回的每一种错误响应。
- `info.title` 是服务名；`info.summary` 一句话，渲染成 `llms.txt` 的摘要；`info.description` 写给 agent：用途、怎么拿到 key、典型流程。`info.description` 里不能有 Markdown 标题。
- `info.version` 是程序面的大版本，写 `"1"`。
- `servers` 写 `[{url: <PUBLIC_URL>}]`，取自服务的 `PUBLIC_URL` 环境变量。
- 遵守第 5 节约定的服务在根上声明 `x-conventions: joy-v1`。只有协议兼容接口的服务（cwc）不声明。
- 运行时才知道的信息（例如 temp-mail-hub 当前可用的 provider 和域名）可以在生成文档时写进 `info.description`。

### 3.4 扩展字段

| 字段 | 位置 | 含义 |
|---|---|---|
| `x-danger: high` | 操作 | 动真钱，或删除无法恢复的用户数据。删除能重建的配置或临时资源不标。条件允许时支持 `dry_run=true` |
| `x-cost: true` | 操作 | 消耗付费资源（生图等），提醒 agent 不要在循环里反复调用 |
| `x-mcp` | 根 | `{url, transport, auth, tools: [{name, description}]}`；`tools` 从 MCP 服务端注册的工具生成，不手写 |
| `x-protocol: <协议名>` | 操作 | 协议兼容接口（如 `bark`）和遵守约定的接口在同一份文档里时，标在兼容接口上：按原协议鉴权与报错，lint 不对它套用第 5 节约定 |
| `x-conventions` | 根 | `joy-v1`，表示遵守第 5 节 |

没有 REST 程序面、只有 MCP 的服务（haa-hub）也提供 `/openapi.json`：`paths` 为空，信息全在 `x-mcp`。

### 3.5 llms.txt 与 llms-full.txt 的渲染（api-docs 实现）

`llms.txt`：

```markdown
# {info.title}

> {info.summary}

{info.description}

{有 x-mcp 时：一段 MCP 接入说明——地址、传输方式、鉴权、工具一览}

{有 x-conventions: joy-v1 时：一段通用约定——鉴权、错误格式、分页、异步任务、幂等、限流}

## Docs

- [Full API reference]({base}/llms-full.txt): every endpoint with parameters, schemas and examples
- [OpenAPI 3.1]({base}/openapi.json)
- [Interactive docs]({base}/docs)
```

`llms-full.txt` 沿用 temp-mail-hub 原 `apidoc` 的排版：每个操作一节 `### METHOD /path`，依次是 summary、description、参数表、请求体字段表、响应字段表、curl 示例、示例 JSON。标了 `x-danger` 的操作在该节第一行写警告；标了 `x-cost` 的注明会产生费用。

## 4. OpenAPI 的生成（禁止手写）

| 技术栈 | 做法 | 响应与文档一致靠什么 |
|---|---|---|
| Go | huma v2，按路由选适配器（`humago`、`humachi`、`humagin`）；程序面单独一个 huma API，挂在程序端口；替换 `huma.NewError` 输出第 5.2 节的错误格式；关掉 huma 自带的文档页 | 输出是带类型的结构体 |
| Hono | hono-openapi：程序面每个路由加 `describeRoute`，参数和请求体用 zod schema | 不保证 → 程序面每个接口一条契约测试，用真实响应校验 OpenAPI 里的 schema |
| FastAPI | 框架自带；每个接口声明 `response_model`；`docs_url=None`、`redoc_url=None` | `response_model` 校验并过滤输出 |

- 每个程序面路由都必须出现在 OpenAPI 里。huma 和 FastAPI 天然如此；Hono 照 mailhub 的 `openapi.test.ts` 写一条测试。
- 共享代码：Go 引用本仓库的 Go 包（key 校验、错误格式、分页和异步任务的类型、huma 配置）；TS 和 Python 从本仓库 `shared/` 复制文件进各项目，文件头注明来源和版本。

## 5. 程序面约定

### 5.1 鉴权

- `Authorization: Bearer <key>`，OpenAPI 里声明为 http bearer。
- key 每个调用方一把、有名字、可吊销。
  - 已有页面管理 key 的服务沿用自己的：cwc 页面里的 key、rainbow 的 service key、mail-relay 的 bot key、chatrooms 的 bot token、haa-hub 的 `PLUGIN_KEY`。
  - 其余服务读 SOPS secret 注入的环境变量 `CLIENT_API_KEYS=名字:key,名字:key`；常量时间比较；每个程序面请求在日志里记下调用方名字；吊销就是改 secret 后重启。
- 一把 key 都没配时，程序面一律返回 404，不能放开。
- 新 key 用 sx 随机生成并直接写进 secret，值不进对话、不进仓库。每个服务初始只建一把，名叫 `claude-code`，其他调用方按需再加。

### 5.2 错误

真实 HTTP 状态码，响应体 `{"error": "<snake_case 错误码>", "message": "<English text>"}`。通用错误码：

| 错误码 | 状态码 | 场景 |
|---|---|---|
| `invalid_request` | 400 | JSON 解析失败等格式错误 |
| `invalid_request` | 422 | 参数校验失败 |
| `unauthorized` | 401 | 没带 key 或 key 不对 |
| `forbidden` | 403 | key 有效但无权 |
| `not_found` | 404 | |
| `conflict` | 409 | 含幂等键冲突 |
| `rate_limited` | 429 | 带 `Retry-After` |
| `upstream_unavailable` | 502 / 503 | 依赖的上游不可用 |
| `internal` | 500 | |

服务可以再加自己的错误码。协议兼容接口按原协议的错误格式。

### 5.3 命名与格式

- 路径：资源用复数名词、kebab-case；动作型操作建模成子资源（例如 `POST /v1/prompts/{id}/rerolls`）。
- JSON 字段一律 snake_case。
- 时间用 RFC 3339 UTC，表示时间点的字段名以 `_at` 结尾。
- 新的资源类型，id 带类型前缀（`job_`、`msg_` 等）；已有资源的 id 格式不变。

### 5.4 分页

- 列表返回 `{items, next_cursor, has_more}`，请求参数 `cursor`、`limit`；`limit` 默认 20、最大 100。
- 有上限的小列表（模型列表、规则列表等）一次返回全部，`has_more` 为 false。
- 队列语义的接口保持原语义，不算列表（如 chatrooms 的 inbox 加 ack）。

### 5.5 长任务

- 实测 p95 超过 10 秒的操作改成异步：POST 返回 `202` 和 `{id, status, poll_url}`，带 `Retry-After` 提示轮询间隔。
- `status` 取值 `queued`、`running`、`succeeded`、`failed`。轮询地址就是这个资源自己的 GET，不设通用的 `/jobs`；成功时结果在资源里，失败时资源里带 `{error, message}`。任务记录至少保留 24 小时。
- 流式接口（SSE 等）不算长任务。

### 5.6 幂等

涉及真钱、对外发送、高成本生成、发消息的 POST 支持 `Idempotency-Key` 请求头：24 小时内同一个 key 返回第一次的结果；同一个 key 带了不同的请求体返回 409 `conflict`。

- 按调用方与 key 隔离。执行开始后，成功和失败均从完成时起保存 24 小时。5xx 重放相同的状态码和 `{error,message}`，panic 转为 500 `internal`，不向外传播。
- 唯一例外是执行函数返回明确的 4xx 错误（`*apikit.Error` 或 `huma.StatusError`）。它表示请求被拒绝且没有副作用，释放占位，允许改正请求体后用原 key 重试。已产生副作用时不得返回这类错误。
- 同一请求仍在执行时，apikit 最多等 10 秒，超时返回 409 `conflict` 并说明仍在处理。进行中的占位从创建时起保留 24 小时。未完成的占位到期后自动失效并清理，原 key 可用于新请求。
- 执行完但结果写不进存储时，占位保留到过期，期间同一个 key 返回 409，不重跑。
- 副作用只有写服务自己的数据库时，用 `apikit.DoTx`（TS 用 `idempotentSync`）把业务和结果放进同一个事务提交。失败时整体回滚，不保存结果，原 key 可以直接重试。推送、发信、付费调用、启动后台任务放在提交之后。
- TS、Python 的共享实现，以及只实现 Get/Put 的 Go 自定义存储，只保证同一进程内执行一次；跨进程要共用同一张表的 `apikit.SQLStore`。

### 5.7 限流

不要求每个服务新加限流。已有限流的，超限时返回 429 `rate_limited` 和 `Retry-After`（秒）。

### 5.8 版本

只有破坏性变更才升版本前缀（`/v2`）；兼容变更只追加可选字段。

## 6. 部署模板

- k8s Service 两个命名端口：`http` 给网页面，`api` 给程序面。
- 程序端口只服务 `/v1/*` 与 `/openapi.json`，其他路径一律 404。这样路径规范化（`/v1/../api/…`）绕不到网页面。
- 三条 Ingress：

| Ingress | 路径 | tinyauth | 指向 |
|---|---|---|---|
| web | `/` | 挂 | `http` |
| api | `/v1`、`/openapi.json` | 不挂 | `api` |
| docs | `/llms.txt`、`/llms-full.txt`、`/docs` | 不挂 | api-docs |

- 例外：域名下没有任何 tinyauth 路径的服务（chatrooms、haa-hub），程序面可以和原端口共用。
- 模板写进 infra 的 `k8s/AGENTS.md`，新服务照抄。

## 7. api-docs 服务

- 代码在本仓库 `cmd/api-docs`，Go 单二进制；`/docs` 用内嵌的 RapiDoc（不走 CDN），颜色和字体用 joy-design 的变量。
- 部署在 default 命名空间，域名 `docs.test4x.com`。
- 域名到服务 `openapi.json` 地址的对应关系是白名单，放在 infra 的 ConfigMap；不按请求头里的域名随意抓取。
- 在集群内抓取 `openapi.json`，缓存 60 秒。过期后后台单次刷新，期间继续使用旧值。抓取或结构校验失败后退避 30 秒，单服务从未成功过才返回 502。总索引不等待抓取，暂无文档的服务先显示域名。
- 提供：每个服务域名下的 `/llms.txt`、`/llms-full.txt`、`/docs`；`docs.test4x.com` 的索引页和总入口 `/llms.txt`。
- docs-lint：同一个二进制的 `lint` 子命令；`serve` 进程内每 24 小时跑一次，抓全部 `openapi.json` 检查 3.3、3.4 节，结果推到 Gatus 的 external endpoint `api_docs-lint`。也可以 `kubectl exec` 手动跑。

## 8. 旧路径与迁移

- 有调用方的旧路径：保留原处理代码和行为，不写进文档；在项目根目录 `TODO.md`（没有就新建）记一条迁移项：旧路径、已知调用方、迁移步骤（先改调用方，再下线旧路径）。
- 没有调用方的：直接迁移，不保留旧路径。

## 9. 完成标准（每个服务）

1. 仓库自己的测试通过。
2. 前端有改动的跑 E2E；用 Playwright 的项目先升到最新稳定版。
3. 部署后用 `claude-code` key 实测：四个文档路径匿名可访问；`/v1` 不带 key 返回 401、带 key 正常；保留的旧路径照常可用。
4. docs-lint 对该服务通过。
5. 改动大的交给另一家模型（haa 的 oracle）审查。
6. rollout.md 更新状态，项目 `TODO.md` 写好迁移项。

## 10. 规范没覆盖的情况

按"最贴近已有决定"的原则处理，记进 decisions.md。只有会造成数据丢失或对外破坏时才停下来问。
