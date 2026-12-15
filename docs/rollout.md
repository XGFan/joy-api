# 接入状态

状态取值：未开始、进行中、已上线（满足 spec 第 9 节全部完成标准）。"现在迁"表示旧路径没有调用方，不保留。

| 服务 | 仓库目录 | 技术栈 → 生成方式 | 程序面 | key | 旧路径 | 状态 |
|---|---|---|---|---|---|---|
| temp-mail-hub | `temp-mail-hub` | Go net/http → huma | 新 `api` 端口 | `CLIENT_API_KEYS` | 根路径现在迁；管理页的 apiKey 设置退役 | 未开始（试点） |
| mailhub | `mailhub` | Hono → hono-openapi（已有） | 现有 client 端口 | `CLIENT_API_KEYS` 改成 `名字:key` | `/v1` 收窄现在做 | 未开始（试点） |
| google-voice-helper | `google-voice-helper` | FastAPI | 新 `api` 端口 | `CLIENT_API_KEYS` | 网页从 `/v1` 改调 `/api`，现在做 | 未开始（试点） |
| rainbow | `rainbow` | Go net/http → huma | 现有 ingest 端口 | service key（沿用） | `/api/v1/messages` 保留（teams-helper、claude-away-notify） | 未开始 |
| vi-server | `vi-server` | Go net/http → huma | 新 `api` 端口 | `CLIENT_API_KEYS`（替换 `VI_API_KEY`） | 无调用方，原地改造 | 未开始 |
| pio | `pio` | Go chi → huma | 新 `api` 端口 | `CLIENT_API_KEYS` | 网页的 `/api/v1` 与集群内 `X-Api-Token` 不动 | 未开始 |
| banana-lab | `banana` | Go gin → huma | 新 `api` 端口 | `CLIENT_API_KEYS` | — | 未开始 |
| aip | `aip` | Hono → hono-openapi | 新 `api` 端口 | `CLIENT_API_KEYS` | `/internal` 不动（ixstock 在用） | 未开始 |
| mail-relay | `mail-relay` | Hono → hono-openapi | 新 `api` 端口 | bot key（沿用） | `/api/bot` 保留（Muse） | 未开始 |
| chatrooms | `chatrooms` | Hono → hono-openapi | 原端口（无 tinyauth） | bot token（沿用） | `/api` 保留（网页、cc-mod、hermes-plugin） | 未开始 |
| cwc | `cwc` | FastAPI | 新 `api` 端口 | 页面管理的 key（沿用） | — | 未开始 |
| haa-hub | `haa` | TS（MCP） | 原 `/mcp` 的 Ingress 加 `/openapi.json` | `PLUGIN_KEY`（沿用） | — | 未开始 |

## 各服务的程序面

### temp-mail-hub

建临时邮箱、删邮箱、查 provider、等邮件并提取验证码。等邮件现在最长挂约 55 秒，改成可轮询的资源（spec 5.5）。字段改 snake_case（如 `mailId` → `mail_id`），业务失败改真实状态码。当前可用的 provider、域名、等待参数在生成文档时写进 `info.description`。自写的 `apidoc` 包与 `/llms.txt` 下线。

### mailhub

`/v1` 收窄为白名单：搜索与列表、单封邮件、原文、附件、加星与取消加星。设置、拒收规则、手动拉取、删除邮件只留在 `/api`。分页从 `page`/`pageSize` 改成游标；字段改 snake_case；`/v1/openapi.json` 改到 `/openapi.json`。`/api/signal` 不动。

### google-voice-helper

`/v1`：消息列表（游标分页，时间改 RFC 3339）、单条消息、会话列表、SSE 实时流、手机状态。"让手机重新上传"只留在网页面 `/api`。网页的请求从 `v1/` 改成 `api/`，要跑 E2E。`/ingest` 与 `GV_TOKEN` 不动。

### rainbow

`/v1/messages`（Bearer service key、幂等键）。Bark 兼容的根路径注册成 huma 操作，靠现有 Bark 测试保证行为不变，按 Bark 协议，不套用约定。删除手写的 `openapi.yaml`、`drift_test.go`、RapiDoc；`/openapi.yaml` 302 到 `/openapi.json`；更新仓库里"不走生成器"的说明。运维探针不写进文档。

### vi-server

`/v1` 草稿：提交、操作、查询、取消、接受、丢弃。操作按实测 p95 决定是否异步。

### pio

`/v1`：代理状态、上游列表、连接列表、延迟测试（全部与单个；全部测试按实测决定是否异步）、按用户的域名规则读写。凭证类（用户密码、通用密码、订阅地址）和管理类（Webshare key、用户、设置、启停、关停）不开放。

### banana-lab

`/v1`：模型列表与参数格式、上传参考图、生图与重新生成（异步、`x-cost`、幂等键）、提示词列表与提示词树、节点、图库。删除、改提示词、提示词片段、归档只留在网页面。`/assets/images`、`/assets/uploads` 改成不挂 tinyauth（文件名是 128 位随机数），否则程序拿到图片地址也下载不了。

### aip

`/v1`：行情（多个代码一次查）、当日分时。与 `/internal` 用同一套逻辑；`/internal` 继续给 ixstock 用。不开放任何写操作。

### mail-relay

`/v1`：bot API 全部（自身信息、规则增删改查等）。已有的每 bot 60 次/分钟限流改成 spec 5.7 的格式。`/push` 是内部 webhook，不写。

### chatrooms

`/v1`：bot 能调的接口（没加 `ownerOnly` 的）。发消息支持幂等键；inbox 加 ack 保持原语义。`/mcp` 不动，信息写进 `x-mcp`（工具列表从 MCP 注册表生成）。

### cwc

`/v1` 是 OpenAI 兼容接口（图片生成、改图、模型列表），按 OpenAI 协议，不声明 `x-conventions`；生成类操作标 `x-cost`。`/files` 也走程序端口。FastAPI 自带的 `/docs` 关掉。

### haa-hub

只提供 `/openapi.json`：`paths` 为空，`x-mcp` 里的工具列表从 dots 工具注册表生成。`/link` 不写。
