# Moxia 前端

`web/` 是 Moxia 管理控制台，使用 Next.js App Router、React 和 TypeScript。
完整开发、测试与构建次序见 [开发说明](../docs/development.md)。

## 工具与开发

- 使用 pnpm；依赖以 `pnpm-lock.yaml` 为准。
- Node.js 版本与 CI 保持一致（当前为 24）。
- 以下命令在 Linux 开发环境执行，后端需单独启动。

```bash
cd web
pnpm install --frozen-lockfile
NEXT_PUBLIC_API_BASE_URL="http://127.0.0.1:8080" pnpm run dev
```

开发服务器默认位于 `http://localhost:3000`，前端热更新不替代后端服务。

## 静态交付链

1. `next.config.ts` 配置 `output: "export"`，不依赖生产 Next.js 服务。
2. 在 `web/` 执行 `pnpm run build`，生成静态文件到 `web/out/`。
3. CI 将本次 `web/out/` 产物移至仓库根的 `static/out/`。
4. Go 通过 `//go:embed all:out` 嵌入前端，最终随 Moxia 二进制交付。

必须先生成并放好前端产物，再从仓库根测试或构建 Go；不要提交生成目录。
已有产物的受控替换方式、回归命令与构建期变量统一维护在 [开发说明](../docs/development.md)。
Windows 仅用于编辑；构建、测试和类型检查在 Linux 或 CI 执行。
