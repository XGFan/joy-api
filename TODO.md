# TODO

执行细节见 [docs/plan.md](docs/plan.md)，各服务状态见 [docs/rollout.md](docs/rollout.md)。

## 第 0 步：基础

- [x] temp-mail-hub 先启用 key（只改配置）
- [x] Go 包：key 校验、错误格式、分页与异步任务类型、huma 配置
- [x] shared/：TS 与 Python 的对应文件
- [x] cmd/api-docs：渲染、索引、缓存、lint 子命令，黄金文件测试
- [x] Woodpecker 流水线
- [x] 检查无敏感内容后建 GitHub 公开仓库并推送
- [x] infra：api-docs 部署、docs.test4x.com、白名单 ConfigMap、docs-lint（进程内定时，见 decisions 第 24 条）与 Gatus、k8s/AGENTS.md 模板

## 第 1 步：试点

- [x] temp-mail-hub
- [x] mailhub
- [x] google-voice-helper

## 第 2 步：其余

- [x] rainbow
- [x] vi-server
- [x] pio
- [x] banana-lab
- [x] aip
- [x] mail-relay
- [x] chatrooms
- [x] cwc
- [x] haa-hub

## 收尾

- [x] 总入口列出 12 个服务，docs-lint 全部通过，汇总给用户
