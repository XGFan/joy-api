# 决定

每条：决定、理由、否决的方案。推翻时在同一个提交里改掉原条目。括号里的 Q 编号对应 2026-12-16 定规范时的问答轮次。

## 1. 读者以 AI agent 为先（Q1）

文档的首要读者是 AI agent 与脚本；人看同一份内容渲染出的网页，不另写一份。

## 2. 只文档化程序面（Q3）

对外文档只写给程序调用的接口。网页后端、管理面、内部 webhook、集群内接口不写。

- 理由：公开文档不该列出管理面的接口形状；agent 只需要程序面。

## 3. OpenAPI 3.1 从代码生成，是唯一事实源，禁止手写（Q4、Q25）

`llms.txt`、`llms-full.txt`、`/docs` 都从 OpenAPI 派生。

- 否决：手写 OpenAPI 加防漂移测试（rainbow 原来的做法）。用户明确不允许手写；手写 spec 的路由能靠测试兜住，响应形状兜不住。
- 否决：注释生成器（swaggo）。注释本质上还是手写，路由对不上也不报错。

## 4. llms.txt 做短入口，完整参考放 llms-full.txt（Q5）

`llms.txt` 遵守 llmstxt.org（一级标题、一句话摘要、正文不含标题、链接区）；完整接口参考放 `/llms-full.txt`。

- 否决：temp-mail-hub 原来把完整参考直接写在 `llms.txt` 里，不符合 llmstxt.org 格式。

## 5. 文档公开、英文（Q6、Q7）

四个文档路径免鉴权；文档不含密钥、内网地址、成员 id。OpenAPI 与 llms.txt 用英文，本仓库文档用中文（Q42）。

- 理由：agent 要能在拿到 key 之前读文档；英文和字段名一致，12 个服务统一。

## 6. 规范连带约定程序面接口本身（Q2、Q24、Q32、Q33）

规范不只管文档，也约定鉴权、错误格式、版本前缀等。程序面 `/v1` 这一期就按约定改造处理代码（Q24 选 c）；为现有调用方保留的旧路径继续用原来的处理代码，等迁移时下线。

- 理由：agent 面对的 `/v1` 从一开始就统一，不用改第二遍；旧路径不动，现有调用方不受影响。
- 否决：`/v1` 只换地址、行为照旧（原推荐）；在 `/v1` 挂载层加转换层（只能统一错误格式，统一不了分页和异步，还会让新旧路径表现不同）。

## 7. 程序面用 /v1/，网页面用 /api/（Q11）

- 理由：两个顶层前缀互不嵌套，Ingress 一眼看懂；cwc、vi-server、mailhub 已经这样；pio 现有的 `/api/v1` 管理接口不用挪。
- 否决：程序面 `/api/v1/`、网页留在 `/api/*`（在受保护的父路径里挖免登录的洞，容易写错，neon 提出）；程序面 `/api/v1/` 且网页搬到 `/web/api/`（7 个服务的网页后端要搬）；网页和程序共用一套 `/api`、按凭证分流（要在 Traefik 请求头路由、身份头剥离、key 权限范围三处都做对）。

## 8. 网页面与程序面的共用规则（Q17）

领域逻辑永远共用；路由用白名单，先定义程序面路由，网页面复用并加网页专用路由；默认共用接口定义，形状要变时把那个接口拆到网页面；四类只放网页面（见 spec 第 2 节）；OpenAPI 只从程序面生成，链接按挂载前缀生成。

- 理由：mailhub 把整套路由挂两次，新加的管理接口会自动暴露到免登录端口（neon 指出，已核实）。
- 否决：完全独立的网页专用后端（个人维护 12 个服务，程序面会失修）。

## 9. 鉴权用 Bearer，key 每个调用方一把（Q8、Q9、Q21、Q37、Q50）

- 已有页面管理 key 的服务沿用自己的机制；其余用环境变量 `CLIENT_API_KEYS=名字:key`，吊销靠改 secret 重启。
- 变量名用 `CLIENT_API_KEYS` 而不是 `API_KEYS`：mailhub 的 `API_KEYS` 已经用来保护 `/api`。
- 每个服务初始只建一把 `claude-code`，用 sx 生成。
- 否决：这一期就给每个服务做 key 管理页（4 个服务要新增存储和页面）；集群统一的 key 网关（多一个组件）。

## 10. 错误格式与错误码（Q10、Q44）

真实状态码加 `{error, message}`；校验失败 422（huma 与 FastAPI 的默认值），格式错误 400。错误码表见 spec 5.2。

- 否决：200 加 `success:false`（temp-mail-hub 原做法）；RFC 9457 problem+json（huma 默认）。

## 11. 七条接口约定（Q19、Q43、Q45–Q49）

长任务异步（p95 超过 10 秒）、幂等键、危险与费用标注、游标分页、snake_case 与 RFC 3339 时间、没配 key 就关闭、限流和破坏性变更。细则见 spec 第 5 节。

- `x-danger` 只标动真钱和删除不可恢复的用户数据；当前开放范围内没有接口需要标，`dry_run` 这一期不实现（Q48）。
- 不要求新加限流（Q49）。

## 12. 文档路径固定在域名根下（Q12）

`/llms.txt`、`/llms-full.txt`、`/openapi.json`、`/docs`；Ingress 单独路由、不挂 tinyauth、优先级高于前端兜底；旧文档路径 302。

- 否决：放在程序前缀下（`/v1/llms.txt`，neon 提出）。根路径是 llms.txt 约定的发现位置。

## 13. 集中渲染：api-docs 服务（Q13、Q30、Q31、Q52）

各服务只提供 `/openapi.json`；`llms.txt`、`llms-full.txt`、`/docs` 由集群里一个 api-docs 服务渲染，另有总入口 `docs.test4x.com`。

- 理由：渲染器和文档页只有一份，改了对 12 个服务同时生效；不管选哪种方案，Ingress 都要为文档路径单独加路由。
- 否决：各服务自己渲染（Go、TS、Python 三份渲染器，改一次格式要部署 12 次）；构建时生成静态文件（拿不到运行时配置）。

## 14. MCP 也走 openapi.json 的扩展字段（Q14、Q36）

MCP 不写进 OpenAPI 的 paths；连接信息与工具列表写在 `x-mcp`，工具列表从服务端注册表生成。haa-hub 的 `/link` 是内部接口，不写。

## 15. 生成工具：Go 用 huma，Hono 用 hono-openapi，FastAPI 用自带（Q26、Q27、Q34）

- Go：huma v2（GitHub 4.6k 星，2026-11 仍在发版），有 chi、gin、标准库路由的适配器，错误格式可通过替换 `huma.NewError` 改成本规范的格式。temp-mail-hub 自写的 `apidoc` 退役；rainbow 的手写 spec 删除，Bark 兼容接口也注册成 huma 操作，靠现有 Bark 测试保证行为不变。
- Hono：hono-openapi（mailhub 已在用），程序面每个接口补契约测试。
- FastAPI：每个接口声明 `response_model`。
- 否决：swaggest/openapi-go（登记的路径与真实路由不绑定）、swaggo（注释手写、只稳定支持 Swagger 2.0）、oapi-codegen / ogen / goa（先写 spec 或 DSL）、@hono/zod-openapi（mailhub 要重写路由）。

## 16. 部署模板与例外（Q15、Q38、Q53）

Service 两个命名端口 `http`、`api`；三条 Ingress；程序端口只服务 `/v1/*` 与 `/openapi.json`。没有 tinyauth 路径的服务（chatrooms、haa-hub）程序面可与原端口共用。

- 理由：程序端口隔离是防路径规范化绕过 tinyauth（mailhub 已踩过）；没有 tinyauth 就没有可绕的。

## 17. 旧路径：有调用方的保留并记 TODO，没有的直接迁（Q20）

迁移项写进各项目根目录 `TODO.md`。

## 18. 各服务开放范围（Q18、Q22）

- aip 只开放 ixstock 在用的两项：行情、当日分时。写操作不开放。
- google-voice-helper 不开放"让手机重新上传"。
- banana-lab、pio 的范围见 rollout.md。

## 19. 持续检查（Q39）

docs-lint 每天检查全部服务的 `openapi.json`，结果推 Gatus。

## 20. 费用标注 x-cost（Q40）

与 `x-danger` 分开：消耗付费资源的操作标 `x-cost: true`。

## 21. 仓库与共享代码（Q28、Q51）

新建本仓库（GitHub 公开）放规范、决定、状态表、api-docs 与共享代码；Go 按模块引用，TS 和 Python 复制文件。域名到服务的映射放 infra。

- 理由：公开模块经 CI 的 athens 代理拉取不用配凭证；joy-design 只管界面，go-utils 是杂项工具且已停更。
- 约束：公开前确认仓库里没有密钥、内网地址和尚未修复的问题描述。

## 22. 推进顺序（Q41）

第 0 步规范、api-docs、infra 模板，并先给 temp-mail-hub 启用 key；第 1 步每种技术栈各一个试点（temp-mail-hub、mailhub、google-voice-helper）；第 2 步其余 9 个。

## 23. 授权与完成标准（Q54、Q55、Q56）

整个过程允许自行提交、推送默认分支、触发部署、建公开仓库；chatrooms 上用户未推送的 `20e6085` 随之推送。完成标准见 spec 第 9 节。规范没覆盖的情况按最贴近已有决定处理并记入本文件，只有会造成数据丢失或对外破坏才停下来问。

## 24. docs-lint 在 api-docs 进程内定时跑，不用 CronJob（实施中，2026-12-16）

`serve --lint-interval 24h` 启动 1 分钟后先跑一次（新 Pod 的 IP 要过几秒才进 NetworkPolicy 的放行规则），之后每 24 小时跑一次，结果推 Gatus；手动用 `kubectl exec deploy/api-docs -- api-docs lint`。

- 理由：infra 的 flux-bump 要求自建镜像在 infra 里只出现一处，CronJob 再引用同一镜像会让部署失败。
- 否决：单独构建 lint 镜像（多一条流水线）；CronJob 用 curl 触发 api-docs 的内部接口（要另开管理端口）。

## 25. 新 key 写进新建的加密 secret 文件，不改已有的（实施中，2026-12-16）

每个服务新建 `<服务>-client-keys.enc.yaml`，明文经管道直接交给 `sops encrypt`。

- 理由：加密只需要公钥；修改已有的加密文件要先解密，本机解密要插 YubiKey、首次输 PIN，会在执行中途打断用户。
- 影响：被取代的旧 key 条目（如 vi-server 的 `VI_API_KEY`、mailhub 旧 secret 里的 `CLIENT_API_KEYS`）暂留在原 secret 里不再被读取，记入对应项目 TODO 待下次解密时清理。

## 26. 兼容接口与 /v1 同在一份文档时，兼容接口标 `x-protocol`（实施中，2026-12-16）

rainbow 的 Bark 兼容根路径和 `/v1/messages` 注册在同一个 huma API 上；兼容操作标 `x-protocol: bark`、`security: [{}]`，apikit 不对它做 Bearer 校验、不补 401/404 的 Error 响应，lint 不要求它引用 `Error`。

- 理由：spec 要求一个服务一份文档、Bark 接口也注册成 huma 操作；文档根上的 `x-conventions` 只能整体声明，需要操作级的豁免标记。
- 同时给 apikit 加两个可选项：`Authenticate`（沿用服务自有 key 体系，如 service key、bot token）和 `Mux`（注册到服务已有的 ServeMux，不套程序端口白名单，只用于没有 tinyauth 路径的端口）。

## 27. 自有 key 体系的服务在没有 key 时返回 401（实施中，2026-12-16）

"没配 key 返回 404" 只针对 `CLIENT_API_KEYS` 环境变量。沿用数据库里 key 的服务（mail-relay 的 bot key、rainbow 的 service key、chatrooms 的 bot token）一律按 key 无效返回 401；cwc 按任务要求在一把 key 都没有时返回 404。

- 理由：这些 key 由页面动态增删，空表只是暂时状态，不是"程序面未启用"；两种做法都不放行请求。

## 28. 幂等键保存执行失败的结果（实施中，2026-12-16）

`Do` 开始执行后，从完成时起保存结果 24 小时，包括 5xx 和 panic（恢复并返回 500 `internal`）。重试重放同一状态码与错误体。只有明确的 4xx 错误表示无副作用的拒绝，释放占位，允许改正后沿用原 key。

- 理由：执行失败时扣费或发送可能已经完成，自动重跑会重复产生副作用。处理函数只能在确认没有副作用时返回 4xx 错误。
- 执行时间小于 24 小时，进行中的占位自创建起 24 小时过期。有效期内同一请求等待超过 10 秒返回 409。异常中断留下的占位到期后自动清理，原 key 视为新请求。正常完成时重新起算结果的 24 小时保留期。

## 29. 能同事务提交的操作用 DoTx，失败不保存；结果写不进去时不重跑（实施中，2026-12-16）

副作用只有写服务自己的数据库时，业务和幂等结果在同一个事务里提交（Go `DoTx`、TS `idempotentSync`）：失败整体回滚，不保存 5xx，原 key 可以重试。普通 `Do` 执行完但结果写不进存储时，占位保留到过期，期间返回 409（issue #1）。

- 理由：第 28 条保存 5xx，是因为副作用可能已经发生；同事务时回滚就说明没有副作用，再保存只会让调用方 24 小时内没法重试。结果写不进去时无法确认业务有没有完成，宁可拒绝也不重跑。
- 否决：同事务模式也保存 5xx（字面上与第 28 条一致，但保存的是一个已回滚操作的错误）；TS、Python 这一期就做跨进程原子占位（现有使用方都是单副本 SQLite，等有多副本的使用方再加）。
