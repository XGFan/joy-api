# TODO

执行细节见 [docs/plan.md](docs/plan.md)，各服务状态见 [docs/rollout.md](docs/rollout.md)。

## 第 0 步：基础

- [ ] temp-mail-hub 先启用 key（只改配置）
- [ ] Go 包：key 校验、错误格式、分页与异步任务类型、huma 配置
- [ ] shared/：TS 与 Python 的对应文件
- [ ] cmd/api-docs：渲染、索引、缓存、lint 子命令，黄金文件测试
- [ ] Woodpecker 流水线
- [ ] 检查无敏感内容后建 GitHub 公开仓库并推送
- [ ] infra：api-docs 部署、docs.test4x.com、白名单 ConfigMap、docs-lint CronJob 与 Gatus、k8s/AGENTS.md 模板

## 第 1 步：试点

- [ ] temp-mail-hub
- [ ] mailhub
- [ ] google-voice-helper

## 第 2 步：其余

- [ ] rainbow
- [ ] vi-server
- [ ] pio
- [ ] banana-lab
- [ ] aip
- [ ] mail-relay
- [ ] chatrooms
- [ ] cwc
- [ ] haa-hub

## 收尾

- [ ] 总入口列出 12 个服务，docs-lint 全部通过，汇总给用户
