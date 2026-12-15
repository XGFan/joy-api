# 执行计划

按 spec 第 9 节的完成标准逐个验收；规范没覆盖的情况按 spec 第 10 节处理并记入 decisions.md，不中途停下。各仓库遵守它们自己的 CLAUDE.md / AGENTS.md（提交格式、测试、E2E）。

## 第 0 步：基础

1. temp-mail-hub 先启用 key：用 sx 生成一把 key，经端口转发调用它管理面的设置接口写入 apiKey。不改代码，没有调用方需要通知。实测不带 key 的请求被拒。
2. 本仓库：
   - Go 包：`CLIENT_API_KEYS` 解析与 Bearer 校验中间件（huma 用）、错误格式（替换 `huma.NewError`）、分页与异步任务的类型、huma 配置（关掉自带文档页、加 `x-conventions`、`servers` 取 `PUBLIC_URL`）。带单元测试。
   - `shared/`：TS 与 Python 的对应文件（key 校验、错误格式、分页与任务类型），文件头注明来源和版本。
   - `cmd/api-docs`：渲染 `llms.txt`、`llms-full.txt`、`/docs`（RapiDoc 内嵌、joy-design 变量）、索引页与总入口、缓存与失败回退；`lint` 子命令。渲染与 lint 用固定的 OpenAPI 样例做黄金文件测试。
   - Woodpecker 流水线：构建镜像推 `docker.test4x.com/xgfan/api-docs`，flux-bump 写 infra。
3. 检查本仓库没有密钥、内网地址和尚未修复的问题描述后，建 GitHub 公开仓库 `XGFan/joy-api` 并推送。
4. infra：api-docs 的 Deployment、Service、`docs.test4x.com` Ingress、域名白名单 ConfigMap；docs-lint CronJob 与 Gatus external endpoint；`k8s/AGENTS.md` 写入第 6 节的部署模板。

## 第 1 步：试点（每种技术栈一个）

按顺序：temp-mail-hub（Go）→ mailhub（Hono）→ google-voice-helper（FastAPI）。每个服务：

1. 读 rollout.md 该服务一节，按 spec 改造程序面，补测试（Hono 补契约测试）。
2. 用 sx 生成 `claude-code` key 写进该服务的 SOPS secret（已有 key 体系的服务，在它的体系里建同名 key）。
3. infra：Service 加 `api` 端口、三条 Ingress、白名单 ConfigMap 加一行。
4. 推送，等 CI 部署完成，按 spec 第 9 节实测。
5. 项目 `TODO.md` 写迁移项（有保留旧路径时），rollout.md 改状态。

试点中发现规范需要调整的，改 spec 与 decisions.md 后再进入第 2 步。

## 第 2 步：其余 9 个

顺序：rainbow → vi-server → pio → banana-lab → aip → mail-relay → chatrooms → cwc → haa-hub。每个服务的步骤同第 1 步。推送即部署的服务一个一个推，CI 成功、实测通过后再推下一个。

## 收尾

- `docs.test4x.com/llms.txt` 列出全部 12 个服务；docs-lint 全部通过。
- rollout.md 12 行全部"已上线"。
- 汇总给用户：每个服务改了什么、按 spec 第 10 节自行做的决定、各项目 TODO 里待迁移的旧路径。
