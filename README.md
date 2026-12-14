<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="web/public/logo-dark.svg">
  <img src="web/public/logo.svg" alt="Moxia Logo" width="120" height="120">
</picture>

# Moxia

**A Personal & Small-Team LLM Protocol Router & Audit Gateway — Invisible Outbound Fidelity, Full Internal Auditability**

<p align="center">
  <strong>English</strong> |
  <a href="./README_zh.md">简体中文</a> |
  <a href="./docs/README.md">Documentation Index</a> |
  <a href="./docs/technical-notes.md">Architecture & Technical Notes</a>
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
  <a href="#demos">Interactive Demos</a> •
  <a href="#screenshots">Screenshots</a> •
  <a href="#capabilities">Capabilities</a> •
  <a href="#quick-start">Quick Start</a> •
  <a href="#deployment">Deployment</a> •
  <a href="#development">Development</a>
</p>

</div>

---

## 📝 Project Description

**Moxia（墨匣）** is a self-hosted LLM protocol routing and audit gateway tailored for individual developers and small teams. Downstream clients connect through four native protocol surfaces — OpenAI Chat, OpenAI Responses, Anthropic Messages, and Gemini `generateContent` — without rewriting existing SDKs, IDEs, or CLI workflows.

On the upstream boundary, Moxia embodies an **"Invisible Outbound, Auditable Within"** design: **outbound requests** are reconstructed with authentic Claude CLI / Codex CLI morphology and optionally scrubbed of sensitive credentials (API keys, emails, phone numbers, high-entropy tokens) before leaving your server, then transparently restored in responses; **internally**, operators retain full unredacted request/response audit logs, exact outbound sanitized wire bodies, token & cache-hit telemetry, and multi-user access-plan governance.

> [!IMPORTANT]
> - Released under the [MIT License](./LICENSE), Moxia is intended solely for authorized API aggregation, personal or internal team access control, usage accounting, observability, and private self-hosted deployments.
> - Operators must obtain all upstream API keys, accounts, and model entitlements legitimately and comply with upstream Terms of Service and applicable laws.

<!-- -->

> [!WARNING]
> Before exposing your instance beyond localhost, change the default `admin` password immediately, secure administrative credentials, and configure access plans and log retention policies matching your compliance requirements.

---

<a id="demos"></a>

## 🎬 Interactive Demos

Recorded inside an isolated local Docker loopback environment showing the full console workflow and outbound redaction + internal audit loop.

<div align="center">
<table>
  <tr>
    <td align="center" width="50%"><b>Console Tour (Dark & Light Themes)</b></td>
    <td align="center" width="50%"><b>Outbound Redaction & Audit Log Loop</b></td>
  </tr>
  <tr>
    <td><img src="docs/screenshots/moxia/moxia-tour-zh.gif" alt="Moxia Console Tour" width="480"></td>
    <td><img src="docs/screenshots/moxia/moxia-redact-log-zh.gif" alt="Moxia Redaction and Audit Log Loop" width="480"></td>
  </tr>
</table>
</div>

---

<a id="screenshots"></a>

## 📸 Screenshots

All accounts, channels, usage metrics, model prices, and logs below use simulated/loopback demo data. Click any screenshot to view the full-resolution image.

| Dashboard (Light) | Dashboard (Dark) |
| --- | --- |
| [![Dashboard Light: requests, spend, cache hit rate and top spenders](docs/screenshots/moxia/dashboard-en.jpg)](docs/screenshots/moxia/dashboard-en.jpg) | [![Dashboard Dark: dark mode palette and adaptive Moxia seal](docs/screenshots/moxia/dashboard-dark-zh.jpg)](docs/screenshots/moxia/dashboard-dark-zh.jpg) |
| **Channel Management** | **Access Plans & Route Matrix** |
| [![Channel Management: multi-provider aggregation and per-channel stats](docs/screenshots/moxia/channels-en.jpg)](docs/screenshots/moxia/channels-en.jpg) | [![Access Plans: visual model routing graph and failover targets](docs/screenshots/moxia/access-plan-zh.jpg)](docs/screenshots/moxia/access-plan-zh.jpg) |
| **Credential Redaction Workbench** | **Audit Log Inspector** |
| [![Credential Redaction: live outbound masking and response restoration](docs/screenshots/moxia/redact-en.jpg)](docs/screenshots/moxia/redact-en.jpg) | [![Audit Logs: protocol badges, TTFT, TPS and cache-hit tracking](docs/screenshots/moxia/logs-en.jpg)](docs/screenshots/moxia/logs-en.jpg) |
| **Model Pricing** | **Multi-User & Monthly Quotas** |
| [![Model Pricing: models.dev sync with manual override priority](docs/screenshots/moxia/models-en.jpg)](docs/screenshots/moxia/models-en.jpg) | [![Multi-User Management: monthly limits, default plans and client IPs](docs/screenshots/moxia/users-zh.jpg)](docs/screenshots/moxia/users-zh.jpg) |

<details>
<summary>📱 Mobile Responsive Console (6 PWA Views)</summary>

<div align="center">
<table>
  <tr>
    <td align="center"><b>Dashboard</b></td>
    <td align="center"><b>Channels</b></td>
    <td align="center"><b>Plans</b></td>
    <td align="center"><b>Pricing</b></td>
    <td align="center"><b>Logs</b></td>
    <td align="center"><b>Settings</b></td>
  </tr>
  <tr>
    <td><img src="web/public/screenshot/mobile-home.png" alt="Mobile Dashboard" width="140"></td>
    <td><img src="web/public/screenshot/mobile-channel.png" alt="Mobile Channels" width="140"></td>
    <td><img src="web/public/screenshot/mobile-group.png" alt="Mobile Access Plans" width="140"></td>
    <td><img src="web/public/screenshot/mobile-price.png" alt="Mobile Pricing" width="140"></td>
    <td><img src="web/public/screenshot/mobile-log.png" alt="Mobile Logs" width="140"></td>
    <td><img src="web/public/screenshot/mobile-setting.png" alt="Mobile Settings" width="140"></td>
  </tr>
</table>
</div>

</details>

---

<a id="capabilities"></a>

## ✨ Capabilities

| Area | What Moxia Delivers |
| --- | --- |
| **CLI Outbound Fidelity** | Reconstructs Claude CLI & Codex CLI outbound request morphology (`User-Agent`, canonical `anthropic-beta` ordering, metadata, tools) out of the box; toggle per channel via `cloak.mode` |
| **Cross-Protocol & Multimodal** | Converts cleanly across OpenAI Chat, Responses, Anthropic Messages, and Gemini; supports images, PDFs/documents, audio, thinking budgets (`reasoning_content` / `thinkingBudget`), and image generation |
| **Invisible Outbound, Auditable Within** | Scrubs sensitive tokens/PII on outbound text & tool calls before forwarding and restores them cleanly on return, while recording full internal request/response/outbound bodies under strict role separation |
| **Capacity-Aware Scheduling** | Health-tiered + capacity-scored routing with round-robin baseline, 3-state circuit breaker, multi-key hedging race mode, automatic backoff rescue, and Responses-to-Chat compatibility fallback |
| **Cache Stability Engine** | Atomic snapshot swaps (`ReplaceAll`), sharded stats updates, deterministic `octo_pc_*` prompt cache keys, multi-vendor cache-hit accounting, and `/api/v1/stats/cache-diagnostics` |
| **Plans & Multi-User Governance** | Real multi-user accounts, monthly card quotas, redemption/invite codes, access-plan route matrices & multipliers, 4-layer prompt overrides, and New API active-user migration |

### Protocols & Inbound Endpoints

| Protocol Family | Supported Inbound Routes |
| --- | --- |
| **OpenAI Chat / Responses** | `POST /v1/chat/completions`, `POST /v1/responses`, `POST /v1/responses/compact` |
| **Anthropic Messages** | `POST /v1/messages`, `POST /v1/messages/count_tokens` |
| **Gemini Native** | `POST /v1beta/models/{model}:generateContent`, `POST /v1beta/models/{model}:streamGenerateContent`, `GET /v1beta/models` |
| **Images** | `POST /v1/images/generations`, `/v1/images/edits`, `/v1/images/variations` |
| **Audio, Embeddings & Rerank** | `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/audio/translations`, `POST /v1/embeddings`, `POST /v1/rerank` |
| **Model Discovery** | `GET /v1/models` |

> For deep-dive notes on protocol normalization, Codex compatibility paths, and prompt/cache behavior, see [docs/technical-notes.md](./docs/technical-notes.md).

---

<a id="quick-start"></a>

## 🚀 Quick Start

### 🐳 Run with Docker / Docker Compose

Pull the official multi-arch image `ghcr.io/zhizhishu/moxia:future` (`linux/amd64`, `linux/arm64`) and map host port `5050` to container port `8080`:

```bash
docker run -d --name moxia --restart unless-stopped \
  -p 5050:8080 \
  -e TZ=Asia/Shanghai \
  -v "$(pwd)/data:/app/data" \
  ghcr.io/zhizhishu/moxia:future
```

Or deploy via Docker Compose:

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

Open `http://SERVER_IP:5050` and sign in with the default administrator credentials — **change the password immediately after your first login**:

- **Username**: `admin`
- **Password**: `admin`

### ⚡ Send Your First Request

After creating an upstream **Channel** and issuing a key under **API Keys**, verify access over any supported protocol:

```bash
# 1. List models permitted for this API key
curl --fail-with-body http://127.0.0.1:5050/v1/models \
  -H "Authorization: Bearer ${MOXIA_API_KEY}"

# 2. Call the OpenAI Responses endpoint
curl --fail-with-body http://127.0.0.1:5050/v1/responses \
  -H "Authorization: Bearer ${MOXIA_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-5.4","input":"Hello from Moxia!"}'
```

<details>
<summary>🔌 Client Integration Snippets (OpenAI Python SDK / Claude Code / Codex CLI)</summary>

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

#### Claude Code (`~/.claude/settings.json`)

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "http://127.0.0.1:5050",
    "ANTHROPIC_AUTH_TOKEN": "<YOUR_MOXIA_API_KEY>",
    "API_TIMEOUT_MS": "3000000",
    "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
    "ANTHROPIC_MODEL": "claude-sonnet-4-6",
    "ANTHROPIC_SMALL_FAST_MODEL": "claude-haiku-4-5"
  }
}
```

#### Codex CLI (`~/.codex/config.toml` & `~/.codex/auth.json`)

```toml
model = "gpt-5.4"
model_provider = "moxia"

[model_providers.moxia]
name = "moxia"
base_url = "http://127.0.0.1:5050/v1"
```

```json
{
  "OPENAI_API_KEY": "<YOUR_MOXIA_API_KEY>"
}
```

</details>

---

<a id="deployment"></a>

## 🛠️ Deployment & Operations

### Storage, Containers & Configuration

| Aspect | Supported Options |
| --- | --- |
| **Container Tags** | `ghcr.io/zhizhishu/moxia:future` (Debian, recommended), `ghcr.io/zhizhishu/moxia:future-alpine` (minimal) |
| **Architectures** | `linux/amd64`, `linux/arm64` |
| **Database Backends** | SQLite (default `data/data.db`), MySQL (`user:password@tcp(host:port)/dbname`), PostgreSQL (`postgresql://user:password@host:port/dbname?sslmode=disable`) |
| **Configuration File** | Auto-generated on first boot at `data/config.json`; any field can be overridden via environment variables |

> [!NOTE]
> **Naming and automatic migration**: For application configuration environment variables, Moxia recognizes only `MOXIA_*`; API keys use `sk-moxia-`, and routing headers use `X-Moxia-Plan` / `X-Moxia-Group`.
>
> - Only `MOXIA_*` environment variables are read as application configuration. Pre-rename `OCTOPUS_*` names are no longer used as a fallback.
> - Plans are routed only by `X-Moxia-Plan`, then `X-Moxia-Group`. The retired `X-Octopus-Plan` / `X-Octopus-Group` headers are stripped and redacted before outbound forwarding and are never used for routing, so local plan metadata cannot leak upstream.
> - Only `sk-moxia-` keys authenticate. Keys issued under the old `sk-octopus-` prefix are no longer accepted, so reissue keys and update client configuration.
> - Startup migration 035 converges historical defaults once.
>
> Back up the database and configuration (`data/` for SQLite; external MySQL/PostgreSQL separately) before upgrading. A rollback requires the old image plus a compatible pre-upgrade backup: old releases may not understand newly issued keys or settings, and this migration is not a promise of zero downtime.

| Environment Variable | Default / Example | Description |
| --- | --- | --- |
| `MOXIA_SERVER_PORT` | `8080` | HTTP server port |
| `MOXIA_SERVER_HOST` | `0.0.0.0` | HTTP bind host |
| `MOXIA_DATABASE_TYPE` | `sqlite` | Database backend (`sqlite`, `mysql`, `postgres`) |
| `MOXIA_DATABASE_PATH` | `data/data.db` | SQLite path or MySQL / PostgreSQL DSN |
| `MOXIA_LOG_LEVEL` | `info` | Runtime log verbosity |
| `MOXIA_GITHUB_PAT` | Optional | GitHub token to avoid rate limits during version checks |
| `MOXIA_RELAY_MAX_SSE_EVENT_SIZE` | Optional | Custom maximum SSE event buffer size |
| `MOXIA_IMAGES_BODY_MEMORY_THRESHOLD_MB` | `16` | In-memory threshold before image bodies spool to disk |
| `MOXIA_IMAGES_BODY_MAX_MB` | `256` | Maximum accepted image request body size |
| `MOXIA_IMAGES_BODY_TMP_DIR` | `./cache` | Temporary spool directory for large image payloads |
| `MOXIA_IMAGES_BODY_TMP_CLEANUP_HOURS` | `24` | Age threshold for startup temp file cleanup |

### Graceful Shutdown & Upgrades

- Runtime counters and circuit-breaker checkpoints are buffered in memory and flushed periodically. Always stop Moxia gracefully (`docker compose restart`, `Ctrl+C`, or `SIGTERM`) — **never `kill -9`** — so buffered metrics flush cleanly to disk.
- Back up your mounted `data/` directory before pulling a new `:future` image. For MySQL/PostgreSQL, create the empty target database first; schema migrations run automatically on startup.

---

<a id="development"></a>

## 💻 Development & Documentation

Moxia builds as a single Go binary embedding exported static assets from `web/` into `static/out`.

| Path / Doc | Responsibility |
| --- | --- |
| `cmd/` | CLI entrypoint, startup wiring, and LIFO graceful shutdown |
| `internal/server/` | HTTP router registration, auth/rate-limit middleware, and admin handlers |
| `internal/relay/`, `internal/transformer/` | Protected data plane: protocol conversion, CLI morphology, scheduling, streaming |
| `internal/admin/`, `internal/op/` | Admin use cases, database transactions, and sharded cache |
| `web/` | Next.js + Tailwind CSS management console source (exports to `static/out`) |
| [Documentation Index](./docs/README.md) | Public docs index: repo entry points plus architecture, development, technical notes, and topic guides |
| [Architecture Overview](./docs/architecture-overview.md) | Modular monolith boundaries and dependency rules |
| [Development Guide](./docs/development.md) | Toolchain versions, build order, test suites, and generated artifacts |
| [Project Map](./PROJECT_MAP.md) | Generated static entrypoint & route index |
| [Technical Notes](./docs/technical-notes.md) | Detailed notes on CLI fidelity, caching, access plans, and migrations |

---

## 🙏 Acknowledgements & License

- 🙏 [looplj/axonhub](https://github.com/looplj/axonhub) — Core LLM API adaptation modules originated from this repository
- 📊 [sst/models.dev](https://github.com/sst/models.dev) — Open model catalog and baseline pricing feed
- 🎨 [Cosy](https://github.com/bestruirui/Cosy) — Inspired early personal-gateway UI ergonomics
- 🛡️ Design references (architecture/semantics only, no AGPL/LGPL code copied): [gpt-load](https://github.com/tbphp/gpt-load) (MIT, error judgment & fail-closed representation), [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (MIT, client-error taxonomy), [new-api](https://github.com/QuantumNous/new-api) (AGPL-3.0), [sub2api](https://github.com/Wei-Shaw/sub2api) (LGPL-3.0), [LiteLLM](https://github.com/BerriAI/litellm) (MIT), and [NeMo Guardrails](https://github.com/NVIDIA/NeMo-Guardrails) (Apache-2.0)

Licensed under the [MIT License](./LICENSE).

---

<div align="center">

### 🖋️ Moxia（墨匣）

**Invisible Outbound Fidelity. Full Internal Auditability.**

[Releases](https://github.com/zhizhishu/moxia/releases) • [Issues](https://github.com/zhizhishu/moxia/issues) • [GHCR Registry](https://github.com/zhizhishu/moxia/pkgs/container/moxia)

</div>
