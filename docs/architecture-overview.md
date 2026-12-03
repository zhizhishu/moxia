# 架构概览（P0–P7 模块化单体）

本文描述公开源码的职责与边界，不把目录拆分等同于微服务化，也不承诺历史耦合已经清零。
动态结构索引见 [PROJECT_MAP.md](../PROJECT_MAP.md)；地图是静态源码索引，不是运行期调用图或权限审计。

## 定位与演进范围

Octopus 是多渠道 LLM API 聚合与负载均衡网关，Go 后端与嵌入的静态前端交付为单个二进制。
入站支持 OpenAI、Anthropic、Gemini 等协议；管理端负责渠道、用户、访问方案、审计、日志与统计。
技术栈以 [go.mod](../go.mod)、[web/package.json](../web/package.json) 为准。

P0–P7 重构在现有单体内逐步建立“显式装配、管理纵切片、共享核心、架构护栏、可再生地图”：

- HTTP 入口仍在 `internal/server/handlers`；新增管理用例逐步收敛到 `internal/admin/<domain>`。
- `op` 保留权威持久化、事务和缓存，不因抽取用例而复制第二套状态；数据面不反向依赖 admin。
- 后台审计/探测由 `jobs` 承接明确的生命周期；周期性任务仍在 `task`，两者并存。
- 协议、转发与传输是受保护数据面；P7 地图/文档工作不改变端点、鉴权、计费或出站行为。
- 这是阶段累积后的职责图，不是每个历史提交的逐阶段功能清单，也不是“所有旧 handler 均已迁空”。

证据：[admin/account/access_plans.go](../internal/admin/account/access_plans.go#L1)、
[admin/promptrule/service.go](../internal/admin/promptrule/service.go#L1)、
[jobs/manager.go](../internal/jobs/manager.go#L1)、[archguard 基线说明](../internal/archguard/baselines_test.go#L3)。

## 入口与生命周期

`main.go → cmd.Execute() → cmd/start.go`，启动职责如下：

1. `PreRun` 加载配置并设置日志级别；`conf.Load` 返回错误未在该调用处检查。
2. `db.InitDB → op.UserInit → op.InitCache`；这些失败会非零退出。
3. 恢复熔断 checkpoint，装配日志 watcher、探测与审计 worker、窄回调及 `jobs.Manager`。
4. `server.Start` 成功后，启动 `task` 循环和 `backgroundJobs.Start`。
5. 等待关闭信号；LIFO 清理先取消并等待 jobs，再关闭服务、保存缓存/checkpoint、关闭数据库。

`jobs.Manager.Stop` 负责 cancel/join；并非声称所有历史 goroutine 都已归它管理。
来源：[cmd/start.go](../cmd/start.go#L26)、[jobs/manager.go](../internal/jobs/manager.go#L19)。

## HTTP 显式装配，不再依赖 handler init 自注册

[server.Start](../internal/server/server.go#L60) 的关键顺序：

```go
handlers.RegisterRoutes()
if err := router.RegisterAll(r); err != nil {
    return fmt.Errorf("register routes: %w", err)
}
```

- [handlers/routes.go](../internal/server/handlers/routes.go#L5) 用 `sync.Once` 协调按文件名排序的 `register*Routes`。
- helper 显式调用 `router.NewGroupRouter / NewRoute`，登记路径、方法、中间件与 handler 描述。
- [router.RegisterAll](../internal/server/router/router.go#L113) 先验证整个描述表，再装配 Gin engine。
- 描述表不是一次性队列，注册后不清空；同进程两个 engine 可复用完整描述。
  同一 engine 重复注册相同 method/path 仍由 Gin 处理，不是任意重复注册都安全。
- 服务同步获取监听器，绑定失败返回错误；入站 telemetry 是观测面，不应混入出站传输。

[route_contract_test.go](../internal/server/route_contract_test.go#L353) 固定路由集合并检查双 engine 注册；
其源码检查覆盖 helper、协调器、鉴权附件及装配顺序。本文未在 Windows 执行这些 Go 测试。
`server.Start` 另以 Gin `Any` 直接装配 `/mcp`、`/mcp/sse`，不属于协调器的 284 条集合；地图单列它们。

## 管理纵切片与共享权威状态

HTTP adapter 负责 Gin 绑定、身份/权限附件、状态码与流生命周期；admin 负责用例编排与投影。
这不是强制每个 handler 都只能调用 admin：未迁移操作与共享核心调用仍然存在。

| 切片 | 责任 | 主要 HTTP adapter 证据 |
|---|---|---|
| `admin/migration` | NewAPI 迁移 job 管理；执行仍在 `migration/newapi` | [migration.go](../internal/server/handlers/migration.go#L16) |
| `admin/promptrule` | 规则 CRUD/预览、手动红队 v1/v2 编排 | [prompt_rule.go](../internal/server/handlers/prompt_rule.go#L17)、[redteam_lab_v2.go](../internal/server/handlers/redteam_lab_v2.go#L18) |
| `admin/report` | 统计访问范围、报表投影与导出准备 | [stats.go](../internal/server/handlers/stats.go#L28)、[usage_report.go](../internal/server/handlers/usage_report.go#L17) |
| `admin/account` | 用户、会话、配额、访问方案管理 | [user.go](../internal/server/handlers/user.go#L22)、[access_plan.go](../internal/server/handlers/access_plan.go#L18) |
| `admin/setting` | 站点设置、备份导入、指纹配置 | [setting.go](../internal/server/handlers/setting.go#L50)、[fingerprint_profile.go](../internal/server/handlers/fingerprint_profile.go#L17) |
| `admin/audit` | 模型/请求审计用例、入队和结果展示，不拥有后台 worker | [model_audit.go](../internal/server/handlers/model_audit.go#L33)、[request_audit.go](../internal/server/handlers/request_audit.go#L30) |
| `admin/channel` | 渠道管理、测试、导入、同步编排 | [channel.go](../internal/server/handlers/channel.go#L27) |
| `admin/logs` | 带范围的日志查询/导出、图像查询 | [log.go](../internal/server/handlers/log.go#L26)、[log_image.go](../internal/server/handlers/log_image.go#L18) |

`op` 继续拥有数据库写入、事务与缓存；`db/model` 提供存储初始化和数据契约。
例如 [account 注释](../internal/admin/account/access_plans.go#L1)、
[setting 导入](../internal/admin/setting/backup.go#L12) 保留提交后刷新失败的区别，不能把它当可随意重试的失败。
切片之间应通过公开契约协作，不伸入另一个切片的私有实现；当前目录并不意味着每个切片已存在 `internal/` 子目录。

## 受保护数据面

```text
HTTP relay adapters → relay → transformer inbound / unified model / outbound
                           → client (transport)
                           → shared prompt / redact / fingerprint helpers
                           → op / snapshot / requestctx contracts as needed
```

这是职责示意，不是每个请求必经、顺序固定的完整调用链。

- [relay.go](../internal/server/handlers/relay.go#L13) 将 Chat/Responses/Messages/Embeddings 分派给 `relay.Handler`；
  [gemini.go](../internal/server/handlers/gemini.go#L19) 提供 Gemini 原生入口。
- 图像、视频、实时与 raw 协议有独立 adapter/转发路径；不能统称都经过统一转换。
  例如 [raw_protocol.go](../internal/server/handlers/raw_protocol.go#L13)。
- `relay` 拥有渠道选择、重试、熔断、流式处理；`transformer` 拥有协议转换；`client` 拥有出站连接与传输。
- [prompt](../internal/prompt/prompt.go#L1) 为预览和真实注入共用 Evaluate/Apply，不自行读 DB 或请求上游。
  `redact`、`fingerprint` 是共享核心，不应复制到 admin 内产生另一套规则。
- 出站“身份/形态”是请求构造机制，不等于与某真实客户端逐字节一致，也不保证上游行为。
  管理重构不得顺手更改此层的协议、重试、header/TLS 或计费语义。

## 解耦契约：snapshot / requestctx / channeltype

| 共享契约 | 解决的问题与源码 |
|---|---|
| `snapshot` | 复用原 op cache 发布通道/设置/指纹快照，避免第二份状态滞后；含窄 seed provider 与 AuditRecorder 注册口。见 [runtime.go](../internal/snapshot/runtime.go#L16) |
| `requestctx` | 认证/限流与 relay 共用一次访问方案解析结果；不是无依赖基础库，仍依赖 Gin 和 model。见 [access_plan.go](../internal/requestctx/access_plan.go#L1) |
| `snapshot/channeltype` | 持久化协议枚举的叶子包；storage 与 outbound 共用，不反向引入 transformer。槽位 4 永久退役。见 [type.go](../internal/snapshot/channeltype/type.go#L1) |

具体边：

- [client/http.go](../internal/client/http.go#L13) 读取 `snapshot`，不直接导入 `op`。
- [op/cache.go](../internal/op/cache.go#L15) 注册 seed/audit port；这是现存 `init`，不是新引入的全局初始化模式。
- [middleware/request_limit.go](../internal/server/middleware/request_limit.go#L270) 别名共享访问方案契约；
  [relay/access_plan.go](../internal/relay/access_plan.go#L155) 消费同一解析结果，不为此导入 server。
- [model/llm.go](../internal/model/llm.go#L3) 以别名保留既有枚举 API；`snapshot` 父包依赖 model，
  而 `snapshot/channeltype` 子包不依赖父包，因此这不是 model ↔ snapshot 的包级环。

## Import DAG 纪律与实际护栏

**纪律**：新增依赖前检查方向，保持 Go 包导入无环；共享契约放到能承受两侧依赖的窄包，
不能把“挪进 utils”当作解除所有语义耦合。这里没有宣称存在全仓通用 DAG/cycle 自动检查器。

实际 [archguard/checkers.go](../internal/archguard/checkers.go#L29) 限定的禁止导入边如下（均按完整子树匹配）：

- `admin/<A>/... → admin/<B>/internal[/...]`，A≠B；只针对该位置的私有目录，不是任意内部 segment。
- `admin → relay/internal[/...]`；`relay → admin`。
- `model → relay` 或 `transformer`。
- `client → op`；`relay → server`。
- `telemetry ↔ client/relay/transformer` 双向隔离。

边界不等于所有违规已消失：精确历史例外按“来源文件 + 完整 import path”记录，
新违规及失效例外都报错；别名和行号不属于例外身份。
来源：[checkImports](../internal/archguard/checkers.go#L67)、[baselines_test.go](../internal/archguard/baselines_test.go#L3)。

[scan.go](../internal/archguard/scan.go#L138) 的实际扫描范围：

- `internal/**/*.go`（含测试）解析完整 Go 源码，不按 build tag 排除；只有 internal imports 送入边界检查。
- `cmd` 只统计非 `_test.go` 的 Go 文件大小。
- `web/src/components/modules`、`web/src/api/endpoints` 的生产 `.ts/.tsx` 统计物理行；
  排除 `__tests__`、`.test`、`.spec`，不是整个 web 目录。
- **≤500 物理行**是上述新生产文件的默认上限；历史超限文件有单独上限且不允许增长。
  历史 size cap 允许缩小/删除后继续保留，不等于必须同步删基线。
- `internal/db/migrate` 的 Go 文件集合冻结，含嵌套与测试文件；新增/缺失都报错。
- 扫描目录/语法错误不应被当空集合放过；脚本和 Markdown 不在现有 Go size scanner 范围内，P7 另做静态行数验收。

### 不新增 init：评审政策与局部自动检查要分清

- 总体“不新增 `init`、优先显式装配”是架构/评审政策，**没有全仓 no-new-init 基线或 checker**。
- 局部自动检查确实存在：[route_contract_test.go:409–433](../internal/server/route_contract_test.go#L409)
  枚举 `handlers/*.go`，跳过 `_test.go` 和 `routes.go`，拒绝生产 handler 中 AST 函数名为 `init` 的声明。
  它不是递归扫描所有 internal 包，也不覆盖 `routes.go` 的 init 检测分支。
- 现有 [op/cache.go](../internal/op/cache.go#L17) 与 [cmd/start.go](../cmd/start.go#L136) 的 init 仍在；
  不因文档政策宣称它们不存在，也不在 P7 增加 init checker 或扩充/刷新基线。

## 导航与地图的读法

真实导航来自 [route/config.tsx](../web/src/route/config.tsx#L36)，
[navbar.tsx](../web/src/components/modules/navbar/navbar.tsx#L23) 依角色取路由与管理员分组。
普通用户顺序是 `home → usage → key → log → mcp`；管理员按配置的五组呈现。
`audit` 实际加载 `model-audit`，`usage` 是单文件 `usage.tsx`，不能按 ID 拼接目录猜测。

地图关联分层展示，避免虚假的一对一对应：

1. nav ID → 配置中的组件导入、角色、管理员组。
2. UI 模块子树 → 直接 endpoint import（含类型引用；不追踪共享 UI 间接调用）。
3. endpoint bucket → 顶层 facade/同名子树中的 URL 字符串示例、与字面量完整后端路径相同的 handler。
4. HTTP 注册组 → 全部相对路径/方法与组级 middleware；route 级 middleware/handler 需点源码确认。
5. handler → 直接导入的 admin slice；共享核心另列。

限制：这是针对当前声明形态的静态提取，不做 TS 类型/别名语义分析、Go 编译或运行期鉴权判断。
动态模板用 `{expr}` 表示；base URL 拼接与间接依赖未还原；同路径匹配不证明 HTTP method 相同。
没有组级 Auth 也不代表公开，例如日志 stream 可能在 handler 内校验 token，必须读实现。

## Python 地图检查

仓库根目录执行（仅 Python 标准库，不写 pycache/临时文件）：

```sh
python -B scripts/gen_project_map.py --write
python -B scripts/gen_project_map.py --check
```

无参数默认 write，只写根目录 `PROJECT_MAP.md`。
`--check` 不改文件：现有 bytes 经 CRLF→LF 规范化后与预期 UTF-8 bytes 相同返回 0；
缺失或漂移返回 1 并给出有界 diff；解析/读取错误返回 2。
输出按路径和清单排序，配置中的角色/分组展示保留语义顺序；不写时间戳、绝对路径或环境信息。
LF、单个末尾换行、无尾部空白行；三个 P7 文件均应 ≤500 行。

本机 Windows 禁跑 Go/前端工具链的约束不等于这些测试通过；Go 架构与路由契约需交由获授权 runner 执行。
不得为得到绿色结果放宽测试或自动刷新历史 baseline。

## 构建、部署边界与阅读入口

- 前后端构建链分离：先生成前端静态产物，再供 [static](../static) 嵌入；未备齐产物不能假设后端构建可用。
- 配置与数据库属于部署环境，不应进源码地图或公开文档；地图仅扫描指定源码根。
- 开发构建次序见 [development.md](development.md)，提交约束见 [CONTRIBUTING.md](../CONTRIBUTING.md)。
- 安装与接入见 [README.md](../README.md)、[README_zh.md](../README_zh.md)。
