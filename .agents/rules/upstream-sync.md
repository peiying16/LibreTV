---
trigger: always_on
description: Keep custom LibreTV changes isolated in dedicated files so upstream rebases stay clean and conflict-free.
---

# LibreTV 上游同步与文件隔离规范

本仓库是 `LibreSpark/LibreTV`（`upstream`）的长期派生分支，所有新功能与改动必须遵循「自定义文件优先、上游最小接入」原则，以保证未来执行 `git fetch upstream && git rebase upstream/main` 时尽量零冲突。

## 1. 用 Git 识别我方独立文件，优先写在我方文件中

不要硬编码文件清单，修改前先通过 Git 确认文件归属：

- 列出本派生分支相对于上游新增的全部独立文件：`git diff --name-only --diff-filter=A upstream/main`
- 查询指定文件的创建提交与作者：`git log --diff-filter=A --format="%h %an %ad %s" -- <path>`（或用 `git ls-tree upstream/main -- <path>` 判断是否源自上游）

新增或修改自定义逻辑时，先通过上述 Git 命令确认文件归属，优先修改我方新增的独立文件或新建独立模块，不要把自定义逻辑堆进上游文件。

## 2. 禁止直接修改的上游隔离文件

以下上游文件保持 0 diff，不得改动：

- `README.md`（自定义说明统一写进 `docs/server-library.md`）
- `docker-compose.yml`（自定义服务、卷或覆盖配置写进 `docker-compose.override.yml`）
- `package.json` 的 `"version"` 字段（构建标签由 `Makefile` 的 `PYING_REV` 自动拼接 `*-pying.<rev>`）
- `src/lib/auth.ts`（额外鉴权逻辑放 `src/lib/playback-auth.ts` 或新文件）
- `src/lib/m3u8.test.ts` 等上游原有测试文件（自定义单元测试统一新建独立的 `*.test.ts`）

## 3. 必须接入上游文件时的最小修改准则

只有确实需要在上游入口挂载钩子时（如 `src/components/player-shell.tsx`、`src/app/watch/page.tsx`、`src/lib/m3u8.ts`、`src/lib/proxy-handlers.ts`、`src/components/header.tsx`、`src/lib/store.ts`），才允许编辑上游文件，且必须满足：

1. **逻辑外置**：业务实现全部写在我方独立文件中，上游文件只保留 1–5 行的最小导入与函数/Hook 调用。
2. **禁止顺手重排**：严禁顺带格式化、重命名、调整空行或删改无关的上游代码与注释。
3. **测试分离**：不要往上游测试文件追加用例，为新模块建独立的 `*.test.ts`（如 `playback.test.ts`）。

## 4. Git 提交规范

- 按功能模块保持提交清晰、内聚，避免混杂临时调试或跨功能大杂烩提交。
- 同步上游时使用 `git fetch upstream && git rebase upstream/main`，保持自定义提交线性地叠在最新上游之上。
