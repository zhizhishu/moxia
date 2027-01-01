# 开发与测试（Development）

本文说明如何构建、运行测试，以及哪些东西是"生成产物"而不该进版本库。命令以 `.github/workflows/` 中的 CI 为准；正式验证在 Linux 环境（CI 或 Linux 主机/容器）执行。

## 文档导航

- [文档索引](README.md)：本目录全部公开文档的入口。
- [架构概览](architecture-overview.md)：模块职责与边界。
- [技术说明](technical-notes.md)：协议与端点补全、缓存稳定性、方案组路由、多用户管理、CLI 形态保真与调度细节。
- [图片生成与档位选择](image-generation.md)：Images / Chat 生图参数与客户端接入。
- [用户周期限额](user-limits.md)：迁移与回退边界。

## 工具链

| 项 | 依据 | 说明 |
|---|---|---|
| Go | `go.mod` | 以 `go.mod` 为准，不要按别处的旧数字装 Go |
| Node.js | CI 使用 24 | 版本按 CI，lockfile 不定义 Node 版本 |
| pnpm | `web/pnpm-lock.yaml` | 用 pnpm；依赖版本由该 lockfile 锁定，CI 用 `pnpm install --frozen-lockfile` |
| Python | CI 镜像任务会安装 3.13 | 手工 `go build` / `go test` 不需要 Python |

## 前端（`web/`）

Next.js App Router，`output: "export"` 静态导出，产物目录为 `web/out`。

```bash
cd web
pnpm install --frozen-lockfile   # 与 lockfile 严格一致
pnpm test                        # node --test tests/*.test.cjs
pnpm run type-check              # tsc --noEmit
pnpm run build                   # next build → web/out
```

可选静态检查：`pnpm lint`（`eslint`）是仓库脚本，但不在当前 CI 的必跑步骤里。

开发模式（前端热更新，后端单独跑）：

```bash
cd web
NEXT_PUBLIC_API_BASE_URL="http://127.0.0.1:8080" pnpm run dev   # http://localhost:3000
```

构建期还会读取两个可选变量：`NEXT_PUBLIC_APP_VERSION`（版本号）与 `NEXT_PUBLIC_GITHUB_REPO`（仓库地址）；不设置时前端回退到内置默认值。

## 构建次序（重要）

前端产物通过 `//go:embed all:out` 编译进二进制，所以**发布二进制前必须先准备真实导出，后端命令在仓库根执行**。只做 Go 验证时，可在干净检出里用 `mkdir -p static/out && touch static/out/.keep` 占位；这种二进制没有可用的前端，不能发布。

干净 Linux 检出上的最短完整序列（仅适用于干净检出；把 `/path/to/moxia` 换成自己的检出路径，不要用它覆盖已有的 `data/`）：

```bash
set -e
# ① 仓库根（含 go.mod 的目录）
cd /path/to/moxia
cd web && pnpm install --frozen-lockfile && pnpm run build   # 产物: web/out

# ② 回到仓库根
cd ..

# ③ 让 static/out 等于这次产物；干净检出里 static/out 不存在
mkdir -p static
test ! -e static/out        # 已存在则在此失败停下，改走 CI 受控替换
mv web/out static/out

# ④ 仍在仓库根：先测试再构建
mkdir -p build
go test -count=1 ./...
go build -o build/moxia .
```

若 `static/out` 已经存在（之前构建过），上面的 `test ! -e static/out` 会直接报错停下；此时改用 CI 的受控替换流程（见该 workflow 的 Embed 步骤，先移除旧产物再放入新产物），不要在本机手工删除目录。

仓库里**不包含生成产物**：`static/out` 下的构建产物未被跟踪。所以跳过 ①–③ 直接 `go build` / `go test`，会因嵌入目录不存在而失败——这不是代码问题，是次序问题。

其他注意事项：

- 不要在仓库根目录做"清空/重置"式的批量删除：`data/` 存放运行期配置与数据库，删了会丢自己的数据。
- 只关心后端时，也可以把 ①–③ 交给 CI 或容器完成，再在 Linux 环境里跑 ④。

## 后端（Go）

命令见上面的构建次序块（相同两条，不重复维护）。版本/作者/提交等元信息通过 `-ldflags -X .../internal/conf.*` 注入，打包脚本 `scripts/build.sh` 里有完整写法；自行 `go build` 时不注入也能跑，只是版本号显示为默认值。

## 测试分布

| 类型 | 位置 | 跑法 |
|---|---|---|
| 后端单元/回归 | `internal/**/*_test.go` | `go test -count=1 ./...` |
| 前端脚本级回归 | `web/tests/*.test.cjs`（`node --test`） | `cd web && pnpm test` |
| CI 编排 | `.github/workflows/future-build.yml` | push/PR 到 `future` 分支，或手动触发 |
| 静态检查与 Race | `.github/workflows/race-test.yml` | 除 `future`、`main` 外的分支 push，或手动触发；来自 fork 或 `main`、目标为 `future` 的 PR 由 `future-build` 调用一次 |

`internal/archguard` 检查模块身份、Go 导入边界（含 telemetry 双向约束）和迁移文件清单。Go 和前端回归都不再用源码物理行数作为通过条件。

### 工作分支快检

`static` 检查本次变更的 gofmt、Go 构建、`go vet` 和项目地图；`web-static` 同时用 Node 24 和 pnpm 缓存装依赖、检查类型、跑前端回归。`run_web_static` 标识是否涉及前端、脚本或工作流；前端回归还覆盖部分 Go 契约，因此不等待该输出，删除分支时两路都跳过。

`race` 等待 `static` 通过。按 push 的 `before` 或 PR 的 base 与检出提交比较，重命名同时检查新旧路径。只有变更限于 `web/**`、`docs/**`、`*.md`、`LICENSE`、`NOTICE`、`.gitignore`、`.gitattributes` 才免跑 Race；Go 源码、`go.mod`、`go.sum`、`scripts/**`、`.github/workflows/**` 优先触发。手动触发、首次推送、基准不可用或差异不明时跑全量。`relay` 与 `op` 分别按名称分四片和两片，另有一片覆盖数字等非字母开头的用例和 fuzz 种子。

### `future` 验证与发布

`validate` 用占位前端检查项目地图、执行 `go vet ./...` 和 `go test -count=1 ./...`；`validate-web` 并行执行前端回归、类型检查和一次构建，按提交上传完整 `static/out`。两路通过后，`binary` 和 `image` 分别下载同一次运行的真实导出。`image` 用 `bash scripts/build.sh docker-binaries --prebuilt-frontend` 将它嵌入 Linux amd64、arm64 二进制，不安装 Node/pnpm；缺少导出直接失败。不带该选项的独立构建仍会自行构建前端。

只有 `future` 的非纯文档推送、范围不明的推送或该分支手动触发才发布镜像。PR 与其他分支不发布。按 ref 取消旧运行，先推 SHA 标签，再在每次确认 `future` 的 head 仍是本提交后按 digest 提升共享标签并回读校验。

## 生成产物、源码与测试夹具

| 类别 | 例子 | 是否入库 |
|---|---|---|
| 源码 | `internal/`, `web/src/`, `cmd/`, `main.go` | 是 |
| 生成产物 | `web/out/`、`static/out/` 内容、`build/`、`test-results/` | 否（构建时生成） |
| 运行期数据 | `data/`（配置与默认 SQLite 数据库）、临时缓存目录 | 否 |
| 测试夹具 | 需要 `go:embed` 打进二进制、且按字节/清单校验的基准文件 | 是（例外，且须保持原始字节） |

夹具类文件通常依赖 `.gitattributes` 保持原始换行/字节，改动它们前先看该文件，避免校验失败。

## 用户自用配置的隔离

- 运行配置默认 `./data/config.json`，首次启动自动生成；**默认 SQLite** 数据库文件也在这个目录。改用外部 MySQL / PostgreSQL 时，数据库不在该目录（连接串在配置里）。这些都属**部署环境**，不要提交。
- 可覆盖项走环境变量，且只认 `MOXIA_<SUFFIX>` 这一套名字（`MOXIA_` 前缀 + 配置路径）；改名前的旧前缀不再读取，也没有兜底回落——`MOXIA_<SUFFIX>` 只要出现（含显式空串）就以它为准。密钥/令牌请放在未入库的位置，不要写进示例配置或文档。
- 本文与示例里的地址一律用 `localhost` / 占位域名，不要贴真实主机、IP、账号或令牌。

## 命名与兼容现状（纯 Moxia）

- 配置、密钥与方案头都只用 Moxia 一套名字：应用配置环境变量 `MOXIA_<SUFFIX>`，API Key `sk-moxia-` 前缀，方案/分组头 `X-Moxia-Plan` / `X-Moxia-Group`。
- 方案/分组只认 `X-Moxia-Plan` / `X-Moxia-Group`；改名前的 `X-Octopus-Plan` / `X-Octopus-Group` 仅作出站前剥离与脱敏（不泄漏给上游），不参与选路。
- 迁移 035 是一次性的历史默认值收敛，不改管理员自填内容；升级前先备份配置与数据库。

## 验证环境

- 构建、镜像与全量回归以 Linux（CI 或 Linux 主机/容器）为准；本文的结论都建立在该环境上。
- Windows 仅用于编辑代码，不跑任何 Go 测试 / 前端类型检查 / 构建——这些全部放在 Linux 环境（CI 或 Linux 主机/容器）；容器相关操作同样放在 Linux 环境，不在 Windows 上做 Docker 构建/运行。

## 提交前

1. Linux 环境（CI 或 Linux 主机/容器）里前端回归与 Go 测试通过。
2. 改动主题单一，AI 参与内容已人工审查（见 [../CONTRIBUTING.md](../CONTRIBUTING.md)）。
3. `docs/` 仅存放公开文档；新增文档前确认内容适合公开，不含本地路径、账号或令牌。
4. 架构方位见 [architecture-overview.md](architecture-overview.md)，文档入口见 [README.md](README.md)。


## 模型检测

Default = Quick：先 `liveness`（1 次），再做腾讯 Tencent/AI-Infra-Guard 系的一短一长 `token_delta`（2 次）；Full 再加 Ikaleio/lm-detector 取数指纹（3 题，随机出题或从 36 道固定题中抽 3 题）。hanlinwenyuan/hlwy-ai-checker 数字习惯走独立入口，不进两套预设。被动检测只读现有日志、不发请求；抽检与跟查默认关，两道开关都开着时才会入队、由 worker 打上游。来源与许可见 [NOTICE](../internal/modelverify/NOTICE.md)。

## 日志压力保护的边界

日志正文的存储副本在剥离图片和脱敏后按列限制为 1 MiB，超长标记计入上限；真正转发的请求和响应不被截断。只为最终可见的图片占位符建立图片存储引用。依赖完整文本的被动探针在日志明确截断时跳过，不把不完整样本当作模型异常证据。

待落库队列同时受 500 条和 64 MiB payload 估值约束；后台 flush 持有的快照另受相同预算约束。它不是进程 RSS 上限，也不是所有在途数据合计只有 64 MiB。超过预算的单条不挤掉其它正常记录；持续积压可能淘汰最旧的日志，已有健康计数会显示丢弃/写入失败。

可测量本地磁盘余量时，SQLite 日志后台写入保留 256 MiB 加批次估值裕量，日志图片入队与实际写盘各复核一次余量。触发压力时暂停这些可选写入，保留有界队列及限频告警；不拒绝业务转发、不主动删除已存数据。无法测量的平台维持原有写入行为。该检查不是文件系统事务，不能防止其它进程抢占磁盘，不能代替保留期、容量配置、WAL 管理、监控和备份。

用户周期限额的迁移与回退见 [user-limits.md](user-limits.md)。发布镜像之后仍需按部署环境单独核对数据库迁移、磁盘余量和待结算任务。

## 日志容量和健康指标的正确理解

日志最大保存容量配置约束的是日志保留/回收策略，并非“整个数据库物理文件不能超过这个数字”。同一数据库还承载其他数据；SQLite删除行后会留下可重用的页，不代表主文件立刻变小，WAL亦独立占用。排障时须分别比较：逻辑日志统计、SQLite主文件及WAL体积、数据库内空闲页和文件系统剩余空间。日志容量接口报错时，应先定位统计/回收执行问题，不可直接对生产执行VACUUM、强制checkpoint或手工删除WAL。

管理员只读接口 /api/v1/log/health 返回日志持久化开关、待落库/上限、累计丢弃和写入失败；其中计数只针对当前服务进程，重启会归零。队列健康不能证明历史日志从未丢失。低磁盘写保护按余量阈值触发，保护可选日志写盘而不拒绝业务转发，也不会自动收缩旧库文件。历史卡死诊断应对齐网关尝试记录、上游协议终态、客户端与工具执行终态，不应从单个HTTP状态码或缺少某条日志直接推断根因。
