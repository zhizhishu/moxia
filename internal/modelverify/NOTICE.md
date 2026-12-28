# modelverify — 来源与许可 / Provenance & License

下文区分当前检测来源、仍随仓库分发的历史组件与已从活跃源码退役的组件。
上游地址、提交号与数据批次只写核对过的值。

## 现行检测来源

| 路径 | 来源 | 许可 |
|---|---|---|
| `behavior/` 的用量差分（`token_delta`）与指纹采集的有界补采边界 | [Tencent/AI-Infra-Guard](https://github.com/Tencent/AI-Infra-Guard) 的 `services/api_checker/`（`relay_audit` 行为探针的用量差分 + `common.py` 的采样补采边界）；本文件记录的上游核对版次 `main` @ `97755a63` | Apache-2.0 |
| `behavior/provenance.go` 的来源线索规则表 | 规则 1-6：[cc-proxy-detector](https://github.com/zxc123aa/cc-proxy-detector) `references/fingerprint-matrix.md:14-34`（核对 `main` @ `98cb298608ae`）；规则 7-9：[modelprint](https://github.com/unclecode/modelprint) `probes/net-headerdna.js:13-42`（核对 `main` @ `339525ad0632`）；规则 10：AI-Infra-Guard 的流完整性检查（其中规则 3b 的 `msg_bdrk_`、规则 5b 的 `toolu_bdrk_` 不在 cc-proxy-detector 矩阵里，是本仓库实测增补，见 `behavior/provenance.go` 的规则注释）。本仓库只重写规则表、不搬运上游代码，出处以 `behavior/provenance.go` 的 `ProvenanceHints` 注释为准 | cc-proxy-detector 与 modelprint 均 MIT，规则 10 随 AI-Infra-Guard 为 Apache-2.0；本仓库实现同本仓库 |
| `fingerprint/`（含 `data/detector.bin` `suite.json` `models.json`、0.3 历史 `rerank.wasm`）、`behavior/fingerprint_probe.go` | [Ikaleio/lm-detector](https://github.com/Ikaleio/lm-detector)（上游仓库现名 `Ikaleio/dubias`），核对 `main` @ `10d6bf29`，参考库 90 个模型 / 4,357 条参考回答；短名单重排移植自上游原生 Go SDK 0.4（`sdk/go/rerank*.go`） | MIT（正文见文末） |
| `numberdist/`（数字习惯；独立入口，不进 Quick/Full 预设） | 项目名：[hanlinwenyuan/hlwy-ai-checker](https://github.com/hanlinwenyuan/hlwy-ai-checker)，核对 `main` @ `ae80671`，内置基准 11 份（上游 `baselines/index.json` 同一份清单）。本仓库数据的取数说明另记了不同的上游地址 `https://github.com/hlwy/ai-checker`（`numberdist/data/hlwy/README.md`），两者不假定等同；许可正文见 `numberdist/data/hlwy/LICENSE` | 基准数据 LGPL-2.1，算法按上游公开公式独立重写 |
| `types.go` `observe.go` `jsonanswer.go` `collect.go`；`fingerprint/generator.go` `neighbors.go` `data/neighbors.json` | 本项目自写（不是上游来源） | 同本仓库 |

## 仍随仓库分发的历史组件

这些组件不再进入任何检测预设，但文件、来源声明与许可随仓库保留：

| 路径 | 来源 | 许可 |
|---|---|---|
| `stats/` `probe/` `suite/` `suites/v1.example.yaml` | Token-Verifier（当前检测链路不使用） | MIT（正文见下文） |

分词器探针 `behavior/tokenizer_probe.go` 已从仓库删除；`tokenbank/` 包（含 `data/tokenizer_bank.json` 与 golden 夹具）也于本次清理从活跃源码删除，历史实现留存在 Git 提交 `33591251`，来源与 MIT 许可仍记于下文。分词器差分（`tokenizer_id`）与「录自己的分词器基线」（`tokenizer_baseline`）入口都已退役，不再进入检测预设、不再发题；已录制过的基线与历史报告不因此删除。活跃的 `fingerprint/` 与 `numberdist/` 不受此次退役影响。已退役的探针（`self_report`、`system_prompt`、`signature`、`tokenizer_id`）保持退役：注册表（`behavior/probe.go`）里只剩 `liveness`、`token_delta`、`fingerprint` 三项，上游同步不会把它们带回来。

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

## 来源二：AI-Infra-Guard（`behavior/` 里的用量差分与指纹补采边界）

`behavior/` 里从 AI-Infra-Guard 吸的是两处：用量差分（`token_delta`）的判据，以及指纹采集的
「有界补采」边界（机制来自 `common.py` 的采样补采）；探针、题库与参考库仍来自 lm-detector
（见文末指纹一节）。同包的来源线索规则表各有出处（见上表），分词器探针已删除。

- Source: <https://github.com/Tencent/AI-Infra-Guard>（只跟 `services/api_checker/`，不看仓库里其它模块）
- 核对版次: `main` @ `97755a63a24905acfab403dfca9ad5cd42d9d8c8`（上一轮记录的版次是 `main` @ `f09b267`）
- Copyright: Tencent Zhuque Lab / Tencent
- License: Apache-2.0（全文见上游仓库根 `LICENSE`；本包是 Go 重写，非代码搬运）

上游是 Python。移植的是机制与数据，不是代码。

腾讯系检测保留一短一长 `token_delta`（家族标定和计分不变），其判据来自 AI-Infra-Guard。被动检测只用这条日志已有的本地数据做计算，不发任何请求；只有「抽检总开关」与「跟查开关」都明确开着的可疑日志跟查才会入队、由 worker 发请求（见 `internal/op/log.go`）。自报、怪词、系统提示、签名、截断和改写探针已退出检测；上游那几条同名探针（`self_report`、`system_prompt`、`signature`）不会因同步而复活。

### 本轮核对的上游提交（`services/api_checker/`）

只跟 `services/api_checker/` 这一个目录；上游仓库里其它模块（扫描器、渗透测试类之类）一概不在核对范围。

| 上游提交 | 上游内容 | 本轮处置 |
|---|---|---|
| `9196d05`（#843） | chat/completions 的 `message.content` 以内容块列表返回时，按 `text` / `output_text` 块拼出正文再取数 | 吸收：列表形态的 `content` 按原序拼出正文（`text` / `output_text` 块，缺 `type` 的块按文本算），实现见 `internal/modeltest/probe.go` 的 `probeReplyText`，用例在 `internal/modeltest/probe_test.go`；预览的既有口径不动，判定阈值不变 |
| `c3d7198` | 指纹采样失败或没取到有效数字时补采，总尝试次数封顶为题目数量的两倍 | 吸收（机制）：补采有界——整轮与单题各有上限，且补采量必须计入计划请求预算（不是计划外的无上限重试）；确定性 4xx 不重试、ctx 取消即停、被截断的回答不补采（`behavior/fingerprint_probe.go`，用例在 `behavior/fingerprint_refill_test.go`） |
| `0db164e` | 为 Claude 5 增加 anthropic 鉴权头、`stop_reason`、流内 usage 合并（`relay_audit.py` 的协议适配），并把签名结构解析与回放改成不依赖旧 protobuf 字段布局（`signature.py`） | 只记不移植：签名结构与回放属于已退役的签名探针，不恢复；其余为上游自带探针的裸 HTTP 出站服务，本项目的出站 shape 由渠道链路决定。逐条比对后没有可吸收进 `behavior/provenance.go` 的低误报新规则；该提交也未触及家族别名表 |
| `0006696`（#784、#785） | 上游 Python 自带贝叶斯打分器只有一个基准时的 `IndexError` / `ZeroDivisionError` | 不移植：本项目没有这个打分器，无处落地 |
| `a8eb00f`（#779） | Web 服务层的 `_validate_target_address` 把 400 判定的异常范围从 `socket.gaierror` 扩到 `(socket.gaierror, UnicodeError)`：主机名无法编码（例如超过 63 字符的单段 label）也转 400；同批新增回归用例 `test_request_rejects_unencodable_hostname`（`base_url` 用 64 字符 label） | 不移植：本项目检测入口不经过上游的 Python 服务层，主机名与 URL 校验在本项目自己的入参校验里；那条用例测的是上游自己的 Python 校验 |

### 刻意偏离

- **只保留一套量纲**。上游同时存在"风险分 40/70"与"安全分 30/70"两套不同源的分档，
  换算边界方向相反（风险分 70 = 安全分 30，一个判高危一个判中危）。本包只输出风险分。
- **探针故障不产生风险项**。上游的流式探针把 HTTP 错误也记成"流完整性异常"，
  于是网络抖动会被读成中转站作弊。本包把「探针跑不动」与「探针发现问题」分成两条通道。
- **家族别名表增补中文品牌名**（通义/千问、文心、豆包、智谱、月之暗面、海螺、深度求索）。
  上游只收英文与拼音别名，而国内渠道的模型自称常是纯中文。另两家新家族（Amazon `ergo`、阶跃 `step`）
  的别名也是本仓库自己补的（依据参考库已有型号名），不来自任何上游提交；两者按两侧字母数字边界匹配，
  免得 `ergonomic`、`sidestep` 这类普通词被认成家族。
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

## 来源三（续）：lm-detector / dubias 随机数指纹（`fingerprint/`）

`fingerprint/` 是 lm-detector「随机数指纹」排名器与校准的 Go 移植；数据文件逐字节复制（`models.json` 由
`data/unified_bank.json` 裁剪）。详见 `fingerprint/data/README.md`。

- Source: <https://github.com/Ikaleio/lm-detector>（现名 <https://github.com/Ikaleio/dubias>）
- Revision: `main` @ `10d6bf291a03424066f7e6fa6854f51d58600371`，参考库 90 个模型 / 4,357 条参考回答，`built_at` `2026-12-27T08:59:18.383Z`（记在 `fingerprint/data/models.json`；由 `testdata/upgrade-data.mjs` 精确升级）
- 历史版次：`main` @ `99c77bca`（83 个模型，`built_at` 2026-12-17）→ `main` @ `2033f176`（78 个模型）→ `main` @ `175355e8939c2ee7aaeeac2b22186fa5940412c3`（2026-10-30，64 个模型，`built_at` 2026-10-27）
- 原生重排移植：`fingerprint/rerank_native.go` `rerank_context.go` `rerank_sequence.go` `shortlist.go` 移植自上游 `sdk/go/rerank.go` `rerank_context.go` `rerank_sequence.go` @ `10d6bf29`（MIT）；支持旧数据缺省 `rerank_version` 的 v1（`rerank_tau`）与新数据 `rerank_version=2` 的 transition 特征（`transition_tau`），并保留无短名单核时的 `first_pass_only` 降级。0.3 的 `rerank.wasm` 仅作历史制品保留在目录内，不再由运行时加载。
- Copyright: (c) 2026 xqy2006
- License: MIT（全文见本文件末尾）

口径：上游在入指纹前把每条回答截到题目期望的数量（`shared/fingerprint-core.js` 的 `requestedNumbers`），建库与检测两端同口径；本仓库的实现在 `fingerprint/feature.go` 的 `requestedNumbers`——形态判断与排名只看截断后的那一段（`fingerprint/analyze.go`），全部解析结果只进诊断。

一致性：`fingerprint/testdata/` 的黄金数据与近邻表必须与参考库同批重算。`testdata/generate-reference.mjs` 通过 `git show <commit>:<path>` 抽取上游 TS 源码与数据（不读参考仓旧 HEAD），由上游 `shared/shared-detector.ts` 等对同一份 `shared_detector.bin` 现场导出，逐项容差 1e-7；`testdata/upgrade-data.mjs` 负责可复现升级 90 模型 / 4,357 条参考回答的数据文件（换库流程见 `fingerprint/data/README.md`）。

移植的判定语义：解析规则、`max(80, ceil(0.55N))` 采信门槛、两路排名、温度校准、
「序列形态」把关（相邻自相关 ≤ −0.23、小步占比 ≤ 5%、或 lag 1–3 差值 ≤ 20 的近邻对占比 ≤ 7% 三者任一合格即算像模型手写，全不通过才判不像，界限取自上游公布的
参考库统计）、「分布异常样本」（最小值 ≥ 200）提示。

本项目自写（上游没有或只学概念）：

- `fingerprint/generator.go`：随机出题器。概念来自上游网页检测的随机题，措辞、语言集、数量区间都是自己写的；
  固定模式保留为对照（设置 `model_audit_fingerprint_random_prompts=false`），同样是每轮从 36 道题中抽 3 题。
- `fingerprint/neighbors.go` + `data/neighbors.json`：离线近邻表（相对距离口径与上游 `nearestModels` 相同，
  实现为 Go 自写，结果与上游逐个模型前三名一致）。
- 计分：「不像模型手写」与「分布异常」一律按证据不足处理（0 分，不定罪）。

刻意不学：上游的出站方式（浏览器直连 / 代理 / 自建 Worker、`reasoning_effort` 注入、读够数量就掐断流）。
本项目的探针只换题目文字，出站一律走渠道检测的同一条 shape 链路。

## 来源四：cc-proxy-detector（`behavior/provenance.go` 规则 1-6）

来源线索规则表的前六条（模型名前缀、响应 id 前缀、tool call id 形态、thinking 签名形态）以
**cc-proxy-detector** 的 `references/fingerprint-matrix.md:14-34`（三源指纹矩阵与可靠性分级）为主，
其中两项是本仓库实测增补（见下）。

- Source: <https://github.com/zxc123aa/cc-proxy-detector>
- 核对版次: `main` @ `98cb298608ae66b9c201aba8608471d9b998add9`
- Copyright: (c) 2026 zxc123aa
- License: MIT（正文同本文件末尾的 MIT License 一节，版权行如上）

只取规则不取代码：本仓库按矩阵自己写规则表（`behavior/provenance.go`），不 vendor 上游脚本，
也不采用它的主动探测流程。

矩阵里已被现行规则表用上的项：模型名 `kiro-` / `anthropic.`、响应 id `req_vrtx_`、
工具编号 `tool_N` / `tooluse_`、`claude#` 签名形态。

另有两项不在矩阵里，是本仓库按生产实测自己补的，不来自任何上游文档：响应 id `msg_bdrk_`
与工具编号 `toolu_bdrk_`（出处见 `behavior/provenance.go` 规则 3b、规则 4-5b 的注释）。
它们只说明「这条回复像 Bedrock 的 Anthropic 消息格式」，没有出现不说明不是。

线索强弱的口径：上游把 `tooluse_` 一类标为「可被中转站改写/注入」，本仓库仍留它在规则表里，
但只作 medium 弱线索；被动侧（`internal/op/log_passive_source.go`）对 `service_tier`、
`cache_creation` 这类 Anthropic 形状字段也只给小权重，且只有先有正分才做「该有却没有」的反证，
分数不下穿 0。

不采纳的是拿这些字段下高置信结论或另造新判据：通用头家族与 CDN 头、只含 UUID 的形态、
签名长短与熵、`inference_geo`（本项目没有可用输入）都不进规则表，也不为它们扩白名单接线；
上游 v5.1 那套按矩阵逐项判「缺失即不是原生」的做法没有照搬——字段缺失可能只是被清洗，
单凭缺失定罪会误报。

没有任何一条线索能担保渠道「一定是官方」，本文件也不担保这些字段不可伪造。

## 来源五：modelprint（`behavior/provenance.go` 规则 7-9）

规则 7-9 是响应头家族线索（任意 AWS 头、跟请求家族跨厂商的 OpenAI 头、跨厂商的 Anthropic 限流头），
取自 **modelprint** 的 `probes/net-headerdna.js:13-42`（头家族表：cf-ray / x-amzn-* / envoy /
openai-* / anthropic-ratelimit-* 等）。

- Source: <https://github.com/unclecode/modelprint>
- 核对版次: `main` @ `339525ad06323f52d806a92746eba5e769588c59`
- Copyright: (c) 2026 Unclecode (Hossein Tohidi)
- License: MIT（正文同本文件末尾的 MIT License 一节，版权行如上）

上游这个仓库里只跟 `net-headerdna.js` 这一份探针，其余不跟；本项目只取「看回复头里有没有某些家族」
这条读回复才拿得到的规则（`aws`、跟请求家族跨厂商的 `openai`、跨厂商的 `anthropic_ratelimit`），
不采用它的浏览器出站、探针调度与评分；通用头家族、CDN 头与只含 UUID 形态的项不采纳。

规则表由被动侧与主动侧共用：`internal/op/log_passive_source.go` 吃已落库的信封字段（零额外请求），
`behavior` 包吃探针请求顺手抄下的信封；失败的回复两边都不产出来源结论，缺一条回复不算证据。
这些线索只说明「这条回复往哪家云 / 哪个协议偏」，既不证明正品，也不因为看到某个字段就认定官方。

## 许可正文位置

| 许可 | 正文位置 |
|---|---|
| MIT（Token-Verifier，`Copyright (c) 2026 chaterm`） | 本文件「MIT License」一节，全文在本文件内 |
| MIT（lm-detector / dubias，`Copyright (c) 2026 xqy2006`） | 本文件「lm-detector — MIT License」一节，全文在本文件内 |
| MIT（cc-proxy-detector，`Copyright (c) 2026 zxc123aa`；modelprint，`Copyright (c) 2026 Unclecode (Hossein Tohidi)`） | 与上面两节同一份 MIT 正文，仅版权行不同；另有上游各自仓库根的 `LICENSE` |
| Apache-2.0（AI-Infra-Guard） | 上游仓库根 `LICENSE`；本仓库只重写机制，不复制代码 |
| LGPL-2.1（hlwy-ai-checker 的基准数据） | `numberdist/data/hlwy/LICENSE`，全文在本仓库内 |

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
