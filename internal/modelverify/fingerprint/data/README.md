# 数据来源与许可

本目录下的数据文件来自 **lm-detector**（https://github.com/Ikaleio/lm-detector，MIT），
用于"随机数指纹"模型识别。

## 许可

```
MIT License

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
```

## 各文件说明

| 文件 | 来源 | 作用 |
| --- | --- | --- |
| `detector.bin` | `data/shared_detector.bin` | 排名器与校准参数。运行时唯一的大件。 |
| `suite.json` | `data/enrollment-suite.json` | 36 道固定挑战题。必须**原题重放**：参考库的分布是在这些具体措辞下采集的。 |
| `neighbors.json` | 本项目离线计算（不是上游文件） | 每个模型最难分开的 5 个近邻（相对距离），由 `TestRegenerateNeighbors` 从 `detector.bin` 的参考回答算出，绑定 `bank_built_at`。 |
| `models.json` | 由 `data/unified_bank.json` 裁剪 | 只保留 82 个模型的名称/家族/样本数，以及"库与检测器是否配套"的校验字段。原始统计库里的逐模型频次表在推理阶段用不到，故不打包。 |

参考库版本：`2026-12-05T11:16:10.742Z`（见 `models.json` 的 `built_at`），取自上游 `main` @ `aa45af3b51486be84e43c47a9c1dda806a1caf36`（2026-12-08）。

2026-12-12 离线核对：上游 `dbd87fdc` 的 36 道题字节相同，仍为 `shared-detector-v2`，
但 84 项版本已更换检测器、校准值与参考库时间戳，不能混用本批近邻与黄金数据。
本版仍覆盖 82 项，**不含** `muse-ember-1.1` 和 `gpt-6.3-astra`；库外排名仅供参考，不能判定型号是否相符。

本轮固定的上游字节（`../testdata/generate-reference.mjs` 逐个校验，不一致直接失败）：

| 上游文件 | SHA-256 | 字节 |
| --- | --- | --- |
| `data/shared_detector.bin`（打包为 `detector.bin`） | `46b98a0851359027e78ae621a21568a718e98ba5475140712630c48d85880b22` | 6,809,644 |
| `data/unified_bank.json`（统计库） | `d0d5c8d4c16585c2806dff21b73db9172b8c7e1c1469bbe6bdff5f7d6563aaef` | — |
| `data/unified_reference.jsonl`（原始参考回答） | `0f9b48a4ededa115b093bbd46ee0c331fa2a831e0dd28f3d74f1335f048fddb3` | — |
| `data/enrollment-suite.json`（打包为 `suite.json`） | `18ccae737392254cbe3bc274a01d5adc8f896a64e79d2bacac0d3ac1444f40c9` | 152,315 |

## 能力边界（照抄上游文档的表述，务必保留）

- 输出的概率是**参考库内的闭集相对值**，只在库内 82 个候选之间分配，合计 100%。
- 它**不包含库外模型**，因此**不代表"确实是该模型"的概率**。库外模型同样会得到
  一个"最像"的候选。
- 相邻小版本之间几乎无法区分（同代 opus 4.6 与 4.7 的分布余弦相似度约 0.997）。
- 因此本检测的正确用法是**证伪**：声明是 A 却怎么看都不像 A，那才是问题。
  指纹吻合只能说明"没有矛盾"，**不能作为正品证明**。

## 如何更新

换参考库时必须三件一起换（`detector.bin`、`suite.json`、`models.json`），并重算 `neighbors.json`
（`MOXIA_REGEN_FP_NEIGHBORS=1 go test ./internal/modelverify/fingerprint -run TestRegenerateNeighbors`）与
`../testdata/` 黄金数据（用上游 TS 源码重新导出），
且 `models.json` 的 `built_at` 必须等于 `detector.bin` 里的 `bank_built_at`，
否则 `Analyze` 会直接报"参考库与检测器不配套"并拒绝出结论——错配的库会让排名
错得很隐蔽，照样给出一个很像样的答案。

数据文件的刷新与黄金数据导出**分成两笔**：本目录已有审过的 `detector.bin`/`suite.json`/`models.json`，
`generate-reference.mjs` 只逐字节（models.json 逐字段）校验它们仍是当前 pin 的字节，**不会重写**；
要换数据得另开一笔，在本目录换完并压下新哈希后，再重算黄金数据与近邻表。

### 本次刷新与复现

本次同步上游 `main` @ `aa45af3b51486be84e43c47a9c1dda806a1caf36`：参考库 78 → 82 个模型，
新增 ergo-1.0 / minimax-m4 / qwen4-35b-a3b / step-5；gemini-4-argon / carbon / hydrogen 的样本数
是 144（上一轮快照里为 36）；挑战题套件字节不变（SHA-256 与上一批相同）。保留原有 9 组回答输入
不动，另把上述 4 个新身份各三条固定题（`query-01`/`query-02`/`query-03`）回答加入夹具输入，
合计 13 组；所有期望值来自上述固定提交的 TypeScript 实现，未用 Go 端输出反向生成期望值。
浮点比对容差保持 `1e-7`。删除项与其余字段变化未逐一核对：本机没有上一轮的 `models.json` 快照，
`2033f176..aa45af3b` 的逐提交比对需在能跑 git 的环境完成。

与上一轮移植（`2033f176`）相比，当前上游在这两处判定口径上不同，Go 端已对齐
（`../analyze.go`、`../feature.go`、`../sequence.go`）：

- **排名与形态只看截断段**：一条回答里只有前 `expected_count` 个合法整数进指纹（上游
  `requestedNumbers`，建库端同样截断），诊断与"这条算不算数"仍按**全量解析**计数；
- **序列形态门补第三条线**：除了 lag-1 自相关 ≤ -0.23、小步占比 ≤ 5%，还接受
  "跨 1~3 个位置的近邻对（相差 ≤ 20）占比 ≤ 7%"的回答。

在 Linux 验证环境运行（**Node 22.23.4**：`registerHooks` 是 22.15+ 的 `node:module` API，负责无扩展名的
相对导入；`--experimental-strip-types` 只用于加载上游 `shared/*.ts`）：

```sh
node --experimental-strip-types internal/modelverify/fingerprint/testdata/generate-reference.mjs \
  /path/to/lm-detector /path/to/evidence /path/to/baseline-octopus
MOXIA_REGEN_FP_NEIGHBORS=1 go test ./internal/modelverify/fingerprint -run TestRegenerateNeighbors
go test ./internal/modelverify/fingerprint ./internal/modelverify/behavior
```

生成器会校验 detector、统计库和原始参考回答的 SHA-256 与配套关系，再导出
`g_*.json`；它同时核对本目录三个数据文件仍是同一 pin 的字节，但**不会写它们**。
参考回答必须使用 Git blob 的原始字节；Windows 的 CRLF
工作副本或归档转换会触发校验失败，不能跳过校验。
`../testdata/reference_manifest.json` 记录来源提交、文件指纹、校准绑定和回答来源。
`neighbors.json`、`models.json` 与黄金数据必须作为同一批次更新，不能单独替换其中一项；
近邻表与检测器绑定 `bank_built_at`，旧的近邻表会让 `LoadNeighbors` 直接报错。
