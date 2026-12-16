# joy-api

自研服务程序接口与对外文档的统一规范，这里是唯一来源。

- **有什么**：规范文档；集中渲染文档的 api-docs 服务（`llms.txt`、`llms-full.txt`、`/docs` 与总入口 `docs.test4x.com`）；Go 共享包；TS 与 Python 的共享文件（复制进各项目使用）。
- **没有什么**：各服务的域名与集群内地址的对应关系，放在 infra。

## 文档

- [docs/spec.md](docs/spec.md)：规范
- [docs/decisions.md](docs/decisions.md)：已做的决定、理由、否决的方案
- [docs/rollout.md](docs/rollout.md)：各服务的接入状态与开放范围
- [docs/plan.md](docs/plan.md)：执行计划
- [TODO.md](TODO.md)：分阶段的进度

## 现状

12 个服务已全部上线（2026-12-16），进度见 [docs/rollout.md](docs/rollout.md)。

## 本地测试交互式文档

安装 Go、Node.js 和 npm 后，从仓库根目录运行以下命令。Playwright 会自动启动 api-docs 和本地上游，使用 18181、18182 两个端口。Woodpecker 只跑 Go 检查。

```sh
cd e2e
npm ci
npx playwright install --only-shell chromium
npm test
```
