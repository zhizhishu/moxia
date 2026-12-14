<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="web/public/logo-dark.svg">
  <img src="web/public/logo.svg" alt="Moxia Logo" width="120" height="120">
</picture>

# Moxia（墨匣）

**面向个人与小团队的 LLM 协议路由与内容审计网关 — 对外隐形保真，对内全量可审**

<p align="center">
  <strong>简体中文</strong> |
  <a href="./README.md">English</a> |
  <a href="./docs/README.md">文档索引</a> |
  <a href="./docs/technical-notes.md">演进与技术细节</a>
</p>

<p align="center">
  <a href="./LICENSE">
    <img src="https://img.shields.io/github/license/zhizhishu/moxia?color=brightgreen" alt="License">
  </a><!--
  --><a href="https://github.com/zhizhishu/moxia/actions/workflows/future-build.yml">
    <img src="https://github.com/zhizhishu/moxia/actions/workflows/future-build.yml/badge.svg?branch=future" alt="CI Build">
  </a><!--
  --><a href="https://github.com/zhizhishu/moxia/pkgs/container/moxia">
    <img src="https://img.shields.io/badge/GHCR-ghcr.io%2Fzhizhishu%2Fmoxia-blue?logo=docker" alt="GHCR Image">
  </a><!--
  --><img src="https://img.shields.io/badge/platform-linux%2Famd64%20%7C%20linux%2Farm64-lightgrey" alt="Platforms"><!--
  --><img src="https://img.shields.io/badge/stack-Go%20%2B%20Next.js-181A18" alt="Stack">
</p>

<p align="center">
  <a href="#demos">演示动图</a> •
  <a href="#screenshots">界面截图</a> •
  <a href="#capabilities">核心能力</a> •
  <a href="#quick-start">快速开始</a> •
  <a href="#deployment">部署运维</a> •
  <a href="#development">开发与文档</a>
</p>

</div>

---

## 📝 项目说明

**Moxia（墨匣）** 是面向个人开发者与小范围团队的自托管 LLM 协议路由与内容审计网关。对下游客户端，它暴露 OpenAI Chat、OpenAI Responses、Anthropic Messages 与 Gemini 四套标准原生入口，让 IDE、CLI 与各类 SDK 无需修改代码即可统一接入、按方案组隔离权限并精确计费。

对上游供应商，Moxia 践行 **「外隐内审」** 架构设计：**对外隐形保真**——自动将出站请求重建为可信的 Claude CLI / Codex CLI 形态，并在转发前按规则将敏感凭据（高熵密钥、手机号、邮箱、身份证等）置换成可控占位符、收到回复后透明还原；**对内全量可审**——网关本地保留完整的请求/响应原文、真实出站脱敏请求体、Token 与缓存命中明细以及多用户调用轨迹，兼顾安全合规与问题排障。

> [!IMPORTANT]
> - 本项目采用 [MIT 许可证](./LICENSE)，仅面向合法授权的 AI API 网关汇聚、个人及内部团队鉴权、多模型调度、用量核算、日志审计与私有化部署场景。
> - 部署者须确保所使用的上游 API Key、账号与模型接入权限均来自合法授权渠道，并严格遵守各上游服务条款。

<!-- -->

> [!WARNING]
> 若将本网关部署于多人协作或对外服务环境，请妥善保管管理员凭据与上游密钥，并在上线前修改默认 `admin` 密码，结合合规要求配置访问控制与日志留存策略。

---

<a id="demos"></a>

## 🎬 演示动图

以下动图录制于本地 Docker 回环演示环境，直观展示控制台全貌与「外隐内审」闭环流程。

<div align="center">
<table>
  <tr>
    <td align="center" width="50%"><b>控制台全景巡览</b></td>
    <td align="center" width="50%"><b>外隐内审：凭据脱敏与审计日志闭环</b></td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/moxia/moxia-tour-zh.gif" alt="Moxia 控制台全景巡览" width="480"></td>
    <td><img src="docs/screenshots/moxia/moxia-redact-log-zh.gif" alt="Moxia 凭据脱敏与日志审计闭环" width="480"></td>
  </tr>
</table>
</div>

---

<a id="screenshots"></a>

## 📸 界面截图

以下账号、渠道、用量、价格和日志均为演示环境本地回环与模拟数据。点击图片可查看原图。

| 仪表盘（浅色） | 仪表盘（暗色） |
| --- | --- |
| [![仪表盘浅色：请求量、费用、缓存命中率与用户排行](docs/screenshots/moxia/dashboard-zh.jpg)](docs/screenshots/moxia/dashboard-zh.jpg) | [![仪表盘暗色：深色主题与自适应墨匣标识](docs/screenshots/moxia/dashboard-dark-zh.jpg)](docs/screenshots/moxia/dashboard-dark-zh.jpg) |
| **渠道管理** | **方案与路由矩阵** |
| [![渠道管理：多供应商聚合、并发与成本统计](docs/screenshots/moxia/channels-zh.jpg)](docs/screenshots/moxia/channels-zh.jpg) | [![方案与路由矩阵：可视化模型映射与故障转移路由](docs/screenshots/moxia/access-plan-zh.jpg)](docs/screenshots/moxia/access-plan-zh.jpg) |
| **凭据脱敏测试台** | **审计日志中心** |
| [![凭据脱敏：出站占位符替换与回包还原实测](docs/screenshots/moxia/redact-zh.jpg)](docs/screenshots/moxia/redact-zh.jpg) | [![审计日志：多协议标注、首字延迟、TPS 与缓存命中追踪](docs/screenshots/moxia/logs-zh.jpg)](docs/screenshots/moxia/logs-zh.jpg) |
| **模型价格** | **多用户与月卡** |
| [![模型价格：models.dev 价库与手动单价优先级](docs/screenshots/moxia/models-zh.jpg)](docs/screenshots/moxia/models-zh.jpg) | [![多用户与月卡：配额进度、主档方案与审计 IP](docs/screenshots/moxia/users-zh.jpg)](docs/screenshots/moxia/users-zh.jpg) |

<details>
<summary>📱 移动端响应式界面（点击展开 6 张 PWA 窄屏截图）</summary>

<div align="center">
<table>
  <tr>
    <td align="center"><b>仪表盘</b></td>
    <td align="center"><b>渠道</b></td>
    <td align="center"><b>方案</b></td>
    <td align="center"><b>价格</b></td>
    <td align="center"><b>日志</b></td>
    <td align="center"><b>设置</b></td>
  </tr>
  <tr>
    <td><img src="web/public/screenshot/mobile-home.png" alt="移动端仪表盘" width="140"></td>
    <td><img src="web/public/screenshot/mobile-channel.png" alt="移动端渠道" width="140"></td>
    <td><img src="web/public/screenshot/mobile-group.png" alt="移动端方案" width="140"></td>
    <td><img src="web/public/screenshot/mobile-price.png" alt="移动端价格" width="140"></td>
    <td><img src="web/public/screenshot/mobile-log.png" alt="移动端日志" width="140"></td>
    <td><img src="web/public/screenshot/mobile-setting.png" alt="移动端设置" width="140"></td>
  </tr>
</table>
</div>

</details>

---

<a id="capabilities"></a>

## ✨ 核心能力

| 方向 | Moxia 能为你做什么 |
| --- | --- |
| **出站形态保真** | 内置 Claude CLI / Codex CLI 请求形态重构与规范 `anthropic-beta` / metadata 装配，部署即生效；支持按渠道 `cloak.mode` 控制 |
| **四协议互转与多模态** | 统一互转 OpenAI Chat、Responses、Anthropic Messages 与 Gemini；贯通图片、PDF/文档、音频、思考预算（`reasoning_content` / `thinkingBudget`）与生图端点 |
| **外隐内审安全闭环** | 出站支持 7 类敏感凭据正则占位替换并在响应流还原；对内日志完整记录请求原文、响应正文与真实出站脱敏请求体，并严格区分管理员与普通用户可见范围 |
| **容量感知调度与自愈** | 同优先级按健康分层 + 容量评分 + 轮转调度，配套三态熔断、多 Key 并发竞速、挂起请求自动退避救援，以及 CPA/CLIProxyAPI Responses-to-Chat 兼容回退 |
| **缓存稳定性资产** | `ReplaceAll` 快照与原子读改写、分片统计增量落盘、`octo_pc_*` 稳定缓存键生成、多口径缓存命中统计与 `/api/v1/stats/cache-diagnostics` 诊断 |
| **方案组与多用户治理** | 独立多用户体系、月卡每日限额与兑换码/邀请码、多方案路由矩阵与单模型倍率计费、四层提示词注入，以及 New API 活跃用户在线/离线迁移 |

### 协议与接口

| 接口家族 | 常用入口端点 |
| --- | --- |
| **OpenAI Chat / Responses** | `POST /v1/chat/completions`、`POST /v1/responses`、`POST /v1/responses/compact` |
| **Anthropic Messages** | `POST /v1/messages`、`POST /v1/messages/count_tokens` |
| **Gemini 原生** | `POST /v1beta/models/{model}:generateContent`、`POST /v1beta/models/{model}:streamGenerateContent`、`GET /v1beta/models` |
| **图像与多模态任务** | `POST /v1/images/generations`、`/v1/images/edits`、`/v1/images/variations` |
| **音频、向量与重排** | `/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/audio/translations`、`POST /v1/embeddings`、`POST /v1/rerank` |
| **模型列表** | `GET /v1/models` |

> 各端点的参数转换边界、Codex 兼容路径以及推理/缓存增强细则，可进一步参阅 [docs/technical-notes.md](./docs/technical-notes.md)。

---

<a id="quick-start"></a>

## 🚀 快速开始

### 🐳 Docker 单行启动 / Compose 部署

推荐拉取公开镜像 `ghcr.io/zhizhishu/moxia:future`（多架构支持 `linux/amd64` 与 `linux/arm64`），并将宿主机 `5050` 端口映射到容器内 `8080`：

```bash
docker run -d --name moxia --restart unless-stopped \
  -p 5050:8080 \
  -e TZ=Asia/Shanghai \
  -v "$(pwd)/data:/app/data" \
  ghcr.io/zhizhishu/moxia:future
```

或使用 Docker Compose：

```bash
mkdir -p /root/moxia && cd /root/moxia
cat > docker-compose.yml <<'EOF'
services:
  moxia:
    image: ghcr.io/zhizhishu/moxia:future
    container_name: moxia
    restart: unless-stopped
    ports:
      - "5050:8080"
    volumes:
      - ./data:/app/data
EOF
docker compose pull && docker compose up -d
```

打开浏览器访问 `http://服务器IP:5050`，使用默认初始管理员账号登录并在**首次登录后立即修改密码**：

- **用户名**：`admin`
- **密码**：`admin`

### ⚡ 发起第一次请求与客户端接入

在控制台创建上游 **渠道** 并于 **API Key** 页面签发密钥后，即可按入口协议直连（以下示例使用真实模型名并沿用统一的 `${MOXIA_API_KEY}`）：

```bash
# 1. 查询当前 Key 可访问的模型列表
curl --fail-with-body http://127.0.0.1:5050/v1/models \
  -H "Authorization: Bearer ${MOXIA_API_KEY}"

# 2. 通过 OpenAI Responses 入口发起请求
curl --fail-with-body http://127.0.0.1:5050/v1/responses \
  -H "Authorization: Bearer ${MOXIA_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-5.4","input":"你好，请用一句话介绍 Moxia（墨匣）。"}'
```

<details>
<summary>🔌 常用客户端配置示例（OpenAI Python SDK / Claude Code / Codex CLI）</summary>

#### OpenAI Python SDK

```python
import os
from openai import OpenAI

client = OpenAI(
    base_url="http://127.0.0.1:5050/v1",
    api_key=os.environ["MOXIA_API_KEY"],
)

resp = client.chat.completions.create(
    model="gpt-5.4",
    messages=[{"role": "user", "content": "Hello from Moxia!"}],
)
print(resp.choices[0].message.content)
```

#### Claude Code（`~/.claude/settings.json`）

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "http://127.0.0.1:5050",
    "ANTHROPIC_AUTH_TOKEN": "<你的 MOXIA_API_KEY>",
    "API_TIMEOUT_MS": "3000000",
    "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
    "ANTHROPIC_MODEL": "claude-sonnet-4-6",
    "ANTHROPIC_SMALL_FAST_MODEL": "claude-haiku-4-5"
  }
}
```

#### Codex CLI（`~/.codex/config.toml` & `~/.codex/auth.json`）

```toml
model = "gpt-5.4"
model_provider = "moxia"

[model_providers.moxia]
name = "moxia"
base_url = "http://127.0.0.1:5050/v1"
```

```json
{
  "OPENAI_API_KEY": "<你的 MOXIA_API_KEY>"
}
```

</details>

---

<a id="deployment"></a>

## 🛠️ 部署与运维

### 存储、镜像与配置

| 维度 | 说明与可选项 |
| --- | --- |
| **容器镜像** | `ghcr.io/zhizhishu/moxia:future`（Debian 默认推荐）、`ghcr.io/zhizhishu/moxia:future-alpine`（轻量版） |
| **CPU 架构** | `linux/amd64`、`linux/arm64` |
| **主数据库** | SQLite（默认 `data/data.db`）、MySQL（`user:password@tcp(host:port)/dbname`）、PostgreSQL（`postgresql://user:password@host:port/dbname?sslmode=disable`） |
| **配置文件** | 首次启动自动生成于 `data/config.json`，支持通过环境变量覆盖 |

> [!NOTE]
> **命名与自动迁移**：Moxia 的应用配置只读取 `MOXIA_*` 环境变量，API Key 只使用 `sk-moxia-`，选路请求头只用 `X-Moxia-Plan` / `X-Moxia-Group`。
>
> - 应用配置只读取 `MOXIA_*` 环境变量；改名前的 `OCTOPUS_*` 不再作为回落。
> - 方案只按 `X-Moxia-Plan` → `X-Moxia-Group` 选路；退役的 `X-Octopus-Plan` / `X-Octopus-Group` 仅作出站前剥离与脱敏，不参与选路，避免把本地选档信息带给上游。
> - 只有 `sk-moxia-` 前缀的密钥能通过鉴权；旧 `sk-octopus-` 前缀已不再接受，需重新签发密钥并更新客户端配置。
> - 启动迁移 035 会一次性收敛历史默认值。
>
> 升级前请备份数据库与配置（SQLite 为 `data/` 目录；MySQL/PostgreSQL 需单独备份）。回退需要旧镜像与兼容的升级前备份：旧版本不一定识别新签密钥或新设置，且迁移不承诺零停机。

| 环境变量 | 默认值 / 示例 | 作用 |
| --- | --- | --- |
| `MOXIA_SERVER_PORT` | `8080` | 服务监听端口 |
| `MOXIA_SERVER_HOST` | `0.0.0.0` | 服务监听地址 |
| `MOXIA_DATABASE_TYPE` | `sqlite` | 数据库后端（`sqlite` / `mysql` / `postgres`） |
| `MOXIA_DATABASE_PATH` | `data/data.db` | SQLite 文件路径或 MySQL / PostgreSQL DSN |
| `MOXIA_LOG_LEVEL` | `info` | 运行日志级别 |
| `MOXIA_GITHUB_PAT` | 可选 | 缓解获取版本信息时的 GitHub API 速率限制 |
| `MOXIA_RELAY_MAX_SSE_EVENT_SIZE` | 可选 | 自定义 SSE 单事件最大缓冲区 |
| `MOXIA_IMAGES_BODY_MEMORY_THRESHOLD_MB` | `16` | Images 请求体内存缓存阈值，超出自动落盘缓存 |
| `MOXIA_IMAGES_BODY_MAX_MB` | `256` | Images 请求体允许的最大体积 |
| `MOXIA_IMAGES_BODY_TMP_DIR` | `./cache` | Images 临时缓存目录 |
| `MOXIA_IMAGES_BODY_TMP_CLEANUP_HOURS` | `24` | 启动时清理过期缓存文件的阈值小时数 |

### 优雅停机与升级建议

- 统计指标与熔断状态采用内存分片暂存并按周期批量持久化，停止或重启服务时请使用 `docker compose restart`、`Ctrl+C` 或发送 `SIGTERM`，**切勿使用 `kill -9`**，以免丢失尚未落盘的统计增量。
- 升级 `ghcr.io/zhizhishu/moxia:future` 前建议先备份挂载的 `data/` 目录（含 `data.db` 与 `config.json`）。MySQL 与 PostgreSQL 实例需提前手动创建空库，启动时将自动完成表结构迁移。

---

<a id="development"></a>

## 💻 开发与文档

Moxia 采用 **Go 后端 + Next.js 静态前端内嵌（`static/out`）** 的单体架构，前后端构建次序、Go 工具链约束及测试规范均记录在项目文档中：

| 目录 / 文档 | 职责说明 |
| --- | --- |
| `cmd/` | CLI 入口、生命周期装配与优雅停机 |
| `internal/server/` | HTTP 路由装配、鉴权限流中间件与管理 API Handler |
| `internal/relay/`、`internal/transformer/` | 受保护数据面：协议互转、出站形态重建、容量调度与流式传输 |
| `internal/admin/`、`internal/op/` | 管理用例编排、事务持久化与分片缓存 |
| `web/` | Next.js + Tailwind CSS 管理控制台源码（打包产物输出至 `static/out`） |
| [文档索引](./docs/README.md) | 公开文档索引：仓库入口、架构、开发、技术细节与主题指南 |
| [架构概览](./docs/architecture-overview.md) | 模块化单体职责分层、数据面与控制面边界说明 |
| [开发与测试指南](./docs/development.md) | 完整工具链版本、前后端构建次序、测试矩阵与产物生成规则 |
| [项目结构地图](./PROJECT_MAP.md) | 自动生成的源码入口与路由索引 |
| [技术细节](./docs/technical-notes.md) | 协议保真、缓存增强、方案组路由与多用户能力深潜说明 |

---

## 🙏 致谢与许可证

- 🙏 [looplj/axonhub](https://github.com/looplj/axonhub) — 本项目的 LLM API 协议适配模块参考并源自该仓库实现
- 📊 [sst/models.dev](https://github.com/sst/models.dev) — 提供开源模型数据库与基准单价同步来源
- 🎨 [Cosy](https://github.com/bestruirui/Cosy) — 启发了初期轻量个人控制台的界面思路
- 🛡️ 设计参考（仅借鉴思路与分类口径，未复制任何 AGPL/LGPL 代码）：[gpt-load](https://github.com/tbphp/gpt-load)（MIT，错误裁判与 fail-closed 表达）、[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（MIT，客户端错误分类）、[new-api](https://github.com/QuantumNous/new-api)（AGPL-3.0）、[sub2api](https://github.com/Wei-Shaw/sub2api)（LGPL-3.0）、[LiteLLM](https://github.com/BerriAI/litellm)（MIT）与 [NeMo Guardrails](https://github.com/NVIDIA/NeMo-Guardrails)（Apache-2.0）

本项目基于 [MIT License](./LICENSE) 开源。

---

<div align="center">

### 🖋️ Moxia（墨匣）

**外隐于形，内审于心。**

[Releases](https://github.com/zhizhishu/moxia/releases) • [问题反馈](https://github.com/zhizhishu/moxia/issues) • [GHCR 镜像](https://github.com/zhizhishu/moxia/pkgs/container/moxia)

</div>
