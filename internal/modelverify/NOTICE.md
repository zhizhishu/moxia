# modelverify — 来源与许可 / Provenance & License

下文区分当前检测来源、仍随仓库分发的历史组件与已从活跃源码退役的组件。

## 现行检测来源

| 路径 | 来源 | 许可 |
|---|---|---|
| `behavior/` 的用量差分（`token_delta`） | [Tencent/AI-Infra-Guard](https://github.com/Tencent/AI-Infra-Guard)（`relay_audit` 行为探针） | Apache-2.0 |
| `behavior/provenance.go` 的来源线索规则表 | 规则 1-6：cc-proxy-detector `references/fingerprint-matrix.md:14-34`；规则 10：AI-Infra-Guard 的流完整性检查；规则 7-9：modelprint `probes/net-headerdna.js:13-42`。三处上游网址未在本仓库登记，出处以 `behavior/provenance.go:104-107` 的注释为准；本仓库只重写了规则表 | 各随其上游；本仓库实现同本仓库 |
| `fingerprint/`（含 `data/detector.bin` `suite.json` `models.json`）、`behavior/fingerprint_probe.go` | [Ikaleio/lm-detector](https://github.com/Ikaleio/lm-detector) | MIT（正文见文末） |
| `numberdist/`（数字习惯；独立入口，不进 Quick/Full 预设） | 项目名：[hanlinwenyuan/hlwy-ai-checker](https://github.com/hanlinwenyuan/hlwy-ai-checker)。本仓库数据的取数说明另记了不同的上游地址 `https://github.com/hlwy/ai-checker`（`numberdist/data/hlwy/README.md`），两者不假定等同；许可正文见 `numberdist/data/hlwy/LICENSE` | 基准数据 LGPL-2.1，算法按上游公开公式独立重写 |
| `types.go` `observe.go` `jsonanswer.go` `collect.go`；`fingerprint/generator.go` `neighbors.go` `data/neighbors.json` | 本项目自写（不是上游来源） | 同本仓库 |

## 仍随仓库分发的历史组件

这些组件不再进入任何检测预设，但文件、来源声明与许可随仓库保留：

| 路径 | 来源 | 许可 |
|---|---|---|
| `stats/` `probe/` `suite/` `suites/v1.example.yaml` | Token-Verifier（当前检测链路不使用） | MIT（正文见下文） |

分词器探针 `behavior/tokenizer_probe.go` 已从仓库删除；`tokenbank/` 包（含 `data/tokenizer_bank.json` 与 golden 夹具）也于本次清理从活跃源码删除，历史实现留存在 Git 提交 `33591251`，来源与 MIT 许可仍记于下文。分词器差分（`tokenizer_id`）与「录自己的分词器基线」（`tokenizer_baseline`）入口都已退役，不再进入检测预设、不再发题；已录制过的基线与历史报告不因此删除。活跃的 `fingerprint/` 与 `numberdist/` 不受此次退役影响。

---

## 来源一：Token-Verifier（`stats/` `probe/` `suite/`）

本目录下的 `stats/`、`probe/`、`suite/` 三个包、它们的单元测试，以及
`suites/v1.example.yaml`，移植自 **Token-Verifier** 项目。

The `stats/`, `probe/` and `suite/` packages in this directory, their tests, and
`suites/v1.example.yaml` are ported from the **Token-Verifier** project.

- Source: <https://github.com/chaterm/Token-Verifier>
- Revision ported: `main` @ `a6e8a3d`
- Copyright: (c) 2026 chaterm
- License: MIT (full text below)

## 未移植的部分 / What was deliberately NOT ported

- `adapter/` and `transport/` — these render requests with a plain `net/http`
  client. Vendoring them would discard this project's forged outbound client
  identity and break its channel-fingerprint contract.
- `plan/`, `rawdata/`, `gate/`, `reconcile/` — a cross-tool comparison mechanism
  (plan digest gate plus a baseline file format). This project stores its own state.
- `report/`, `config/`, `cmd/tv/` — reporting backends, YAML config system and a
  standalone CLI entry point; this project has its own API and UI.

移植边界与理由的完整记录在容器层 `_references/notes/token-verifier-port.md`
（不在本仓库内，因为 `_references/` 不随仓库发布）。

## 变更说明 / Modifications

移植时仅做了以下机械性改动，未改动算法与判定语义：

- import 前缀改写为 `github.com/zhizhishu/octopus/internal/modelverify/`
- YAML 依赖由 `gopkg.in/yaml.v3` 改为 `go.yaml.in/yaml/v3`（同项目新家，API 兼容）
- 示例题库随包移动，测试中的相对路径相应调整

## 来源二：AI-Infra-Guard（`behavior/` 里的用量差分）

`behavior/` 包中只有用量差分（`token_delta`）的判据移植自 **AI-Infra-Guard** 的模型审计模块
（`relay_audit`）；同包的来源线索规则表各有出处（见上表），`behavior/fingerprint_probe.go`
来自 lm-detector（见文末指纹一节），分词器探针已删除。

- Source: <https://github.com/Tencent/AI-Infra-Guard>
- Revision ported: `main` @ `f09b267`
- Copyright: Tencent Zhuque Lab / Tencent
- License: Apache-2.0（全文见上游仓库根 `LICENSE`；本包是 Go 重写，非代码搬运）

上游是 Python。移植的是机制与数据，不是代码。

腾讯系检测保留一短一长 `token_delta`（家族标定和计分不变），其判据来自 AI-Infra-Guard。被动检测只用这条日志已有的本地数据做计算，不发任何请求；只有「抽检总开关」与「跟查开关」都明确开着的可疑日志跟查才会入队、由 worker 发请求（见 `internal/op/log.go`）。自报、怪词、系统提示、签名、截断和改写探针已退出检测。

### 刻意偏离

- **只保留一套量纲**。上游同时存在"风险分 40/70"与"安全分 30/70"两套不同源的分档，
  换算边界方向相反（风险分 70 = 安全分 30，一个判高危一个判中危）。本包只输出风险分。
- **探针故障不产生风险项**。上游的流式探针把 HTTP 错误也记成"流完整性异常"，
  于是网络抖动会被读成中转站作弊。本包把「探针跑不动」与「探针发现问题」分成两条通道。
- **家族别名表增补中文品牌名**（通义/千问、文心、豆包、智谱、月之暗面、海螺、深度求索）。
  上游只收英文与拼音别名，而国内渠道的模型自称常是纯中文。
- **不移植 `models` 探针**：它需要单独的 `GET /models` 出站路径，而渠道有哪些模型
  Octopus 本来就知道，收益低。
- **不移植 `stream_integrity` 探针**：它依赖读原始 SSE 分片，而本项目的出站链路已把流
  归一化；硬做只能得到与上游语义不符的弱化版本。流是否完整由链路自身的错误通道体现。
- **不采用上游"让被测模型生成 summary"的做法**：那会让被测方参与自己的报告，且多花一次
  上游请求。本包用本地模板生成摘要。
- **不采用上游的 `extra_body` 关闭推理参数**（`reasoning.enabled=false`）：本项目的出站
  body 形状受渠道契约约束，不能为探针随意加字段。

移植边界与理由的完整记录在容器层 `_references/notes/ai-infra-guard-api-checker.md`
（不在本仓库内，因为 `_references/` 不随仓库发布）。

## 来源三：lm-detector（历史分词器库 `tokenbank/`）

已删除的 `tokenbank/` 曾是 lm-detector 分词器差分的 Go 移植；`data/tokenizer_bank.json` 当时逐字节复制。
包、数据与 golden 夹具的历史实现见 Git 提交 `33591251`；下表只记录该历史版本，不表示这些文件仍在活跃源码中。
分词器差分探针（`tokenizer_id`）已退役：不再注册、不进 Quick/Full，也不再发题。

- Source: <https://github.com/Ikaleio/lm-detector>
- Revision ported: `main` @ `175355e8939c2ee7aaeeac2b22186fa5940412c3`（2026-10-30）
- Copyright: (c) 2026 xqy2006
- License: MIT

移植对应关系（上游 TS → 本目录 Go）：

| 上游 | 历史移植位置（Git `33591251`） |
|---|---|
| `shared/tokenizer-bank.ts`（类型与校验） | `tokenbank/bank.go` |
| `shared/tokenizer-posterior.ts`（`TOKENIZER_MODEL` 常量、后验、`nextProbes`、`tokenizerVerdict`） | `tokenbank/posterior.go` `plan.go` `verdict.go` |
| `shared/tokenizer-probe.ts`（`probeTokenizer` 驱动） | `tokenbank/run.go` |
| `shared/tokenizer-usage.ts`（输入 token 口径） | `modeltest/probe.go` `probeBilledInputTokens` |

历史一致性记录：`33591251` 中的 `tokenbank/testdata/reference_golden.json` 由上游 TS 源码打包后生成（93 个场景：62 个
精确类、12 个噪声、6 个近亲、6 个库外、6 个声明核对、1 个基线漂移），当时 Go 实现逐请求、逐后验
（容差 1e-9）对齐。

分词器差分与「录自己的分词器基线」（`tokenizer_baseline` 探针、`tokenizer_baselines` 表）都已退出检测：
不再出现在 Quick/Full 预设、不再发题；已录制过的基线与历史报告不因此删除，来源与许可随仓库保留。

## 来源三（续）：lm-detector 随机数指纹（`fingerprint/`）

`fingerprint/` 是 lm-detector「随机数指纹」排名器与校准的 Go 移植；数据文件逐字节复制（`models.json` 由
`data/unified_bank.json` 裁剪）。详见 `fingerprint/data/README.md`。

- Source: <https://github.com/Ikaleio/lm-detector>
- Revision: `main` @ `175355e8939c2ee7aaeeac2b22186fa5940412c3`（2026-10-30），参考库 64 个模型，`built_at` 2026-10-27
- Copyright: (c) 2026 xqy2006
- License: MIT（全文见本文件末尾）

一致性：`fingerprint/testdata/` 的黄金数据由上游 TS 源码（`shared/shared-detector.ts` 等）对同一份
`shared_detector.bin` 现场导出，Go 实现逐项对齐（容差 1e-7）。

移植的判定语义：解析规则、`max(80, ceil(0.55N))` 采信门槛、两路排名、温度校准、
「序列形态」把关（相邻自相关 > −0.23 且小步占比 > 5% 才判不像模型手写，界限取自上游公布的
参考库统计）、「分布异常样本」（最小值 ≥ 200）提示。

本项目自写（上游没有或只学概念）：

- `fingerprint/generator.go`：随机出题器。概念来自上游网页检测的随机题，措辞、语言集、数量区间都是自己写的；
  固定模式保留为对照（设置 `model_audit_fingerprint_random_prompts=false`），同样是每轮从 36 道题中抽 3 题。
- `fingerprint/neighbors.go` + `data/neighbors.json`：离线近邻表（相对距离口径与上游 `nearestModels` 相同，
  实现为 Go 自写，结果与上游逐个模型前三名一致）。
- 计分：「不像模型手写」与「分布异常」一律按证据不足处理（0 分，不定罪）。

刻意不学：上游的出站方式（浏览器直连 / 代理 / 自建 Worker、`reasoning_effort` 注入、读够数量就掐断流）。
本项目的探针只换题目文字，出站一律走渠道检测的同一条 shape 链路。

## MIT License

```
MIT License

Copyright (c) 2026 chaterm

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

---

### lm-detector — MIT License

Copyright (c) 2026 xqy2006

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
