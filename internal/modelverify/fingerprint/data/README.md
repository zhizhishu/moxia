# 数据来源与许可

本目录下的数据文件来自 **lm-detector**（https://github.com/Ikaleio/lm-detector，现名 Ikaleio/dubias，MIT），
用于“随机数指纹”模型识别。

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

## 锁定制品（P3-08 升级目标）

lm-detector @ `10d6bf291a03424066f7e6fa6854f51d58600371`，MIT。参考库 `built_at` `2026-12-27T08:59:18.383Z`，
**90 个模型、4,357 条参考回答**（`unified_reference.jsonl` 218 个批次，逐条样本合计 4,357）。候选概率仅限该闭集，
不是身份认证；库外模型也可能排名靠前。

|文件|上游原始字节 SHA-256|
|---|---|
|`data/shared_detector.bin` → `detector.bin`|`687a5804fc184ea7f714825363e85f2e4a94cd57f0d0d59c41dcc11ecf275512`|
|`data/unified_bank.json`（仅投影为 `models.json`）|`b06b8a48d10214ec8248ac6a92b665b45c49db224fb702f3f20f47cec918b7c4`|
|`data/unified_reference.jsonl`（不随服务发布）|`aa72b5b2c08c9b4637e34e31c10faa66b0e561526f02af40928d7817314ba168`|
|`data/enrollment-suite.json` → `suite.json`（36 道固定题，字节未变）|`18ccae737392254cbe3bc274a01d5adc8f896a64e79d2bacac0d3ac1444f40c9`|
|`sdk/go/rerank.wasm`（0.3 历史制品，文件保留但 0.4 原生核不再加载）|`de671313926e779dfd4e89fdb67428011b3bcaa88fadec5f4827bd708a507f4e`|

上一快照（历史）：lm-detector @ `99c77bca4a9e07c9d17b9f3e44fd0c274e3356b7`，83 个模型，3,925 条参考回答。
本仓库代码同时兼容旧制品：检测器缺省 `rerank_version` 按 v1 处理，用 `rerank_tau`；新制品的
`rerank_version=2` 使用 transition 特征与 `transition_tau`。两者都不在缺失/不匹配时伪造概率。

校准参数（新制品）：`schema=shared-confidence-v2`、`method=ranking-temperature`、
`tau=6.694377785929989`（首排）、`rerank_tau=4.334954664799259`（短名单 v1）、
`transition_tau=4.319277081571435`（短名单 v2）、`calibration_run=20261227T085920200Z-f5e1f643`、
`calibration_sha256=581842f14139f4b20ebfa6e65b59077441b99bbd1c67ebf4c4d79ab50fc63399`。
近邻对占比门：老制品 7%，含 shortlist 的制品 8%。近邻表与内核不是一回事：前者从一阶段参考距离派生，须与 `built_at` 一致。

## 数据升级与独立 TS 金标生成（Linux 验证主机执行）

所有上游文件必须用 `git show <commit>:<path>` 精确取 blob；参考仓当前 HEAD 可能停在旧版，不能直接读工作树。
升级脚本自身不联网、不读凭据，也不在测试里自动运行。

### 1. 生成 90 模型 / 4,357 条参考回答的数据文件

```sh
node internal/modelverify/fingerprint/testdata/upgrade-data.mjs \
  /path/to/lm-detector-git-repo \
  /path/to/moxia-worktree/internal/modelverify/fingerprint \
  --apply
```

脚本固定 `10d6bf291a03424066f7e6fa6854f51d58600371`，逐文件校验上表 SHA-256，并验证：

- `unified_bank.json` 的 `models` 为 90 个（在旧 83 个基础上新增 `claude-opus-5.6`、`claude-sonnet-5.6`、
  `gemini-helium`、`hy4.1-flash`、`kimi-k3.2-flash`、`mistral-5-flash`、`mistral-5-nano`），
  `response_count` 合计 4,357；
- `unified_reference.jsonl` 有 218 个批次、4,357 条样本、覆盖 90 个模型；
- `shared_detector.bin` 为 `shared-detector-v2`、`rerank_version=2`，`response_counts`/`rerank` 行数与模型数一致，
  校准 binding 与 bank/detector 配套，`transition_tau` 与上表一致。

`--apply` 只写 `data/detector.bin`（上游字节）、`data/suite.json`（上游字节）、`data/models.json`（从
`unified_bank.json` 投影，1 空格缩进 + 换行）。不改 `testdata/g_*.json`、`reference_manifest.json`、
`data/neighbors.json` 或 `rerank.wasm`。

### 2. 生成独立 TS 金标（不经过 Go 移植）

```sh
node --experimental-strip-types internal/modelverify/fingerprint/testdata/generate-reference.mjs \
  /path/to/lm-detector-git-repo \
  /path/to/evidence \
  /path/to/old-checkout-or-fingerprint-dir
```

脚本用 `git show` 把上游 `shared/*.ts`/`shared/*.js`/`data/*` 精确抽到临时目录再 import 上游 TypeScript，
因此不受参考仓旧 HEAD 影响；输出到 `evidence` 目录，绝不原地改 `testdata`：

- `g_parse.json`、`g_feat.json`、`g_calib.json`、`g_full.json`：由上游 TS `shared/shared-detector.ts` 等现场导出，
  浮点容差 1e-7；`g_full.json` 覆盖旧夹具、新增 7 个模型固定三答与高 effort 回归批次；
- `rerank-reference.json`：每个夹具的 TS `baseRanking` 与 `rankSharedNumbers`（含 v2 transition）对照；
- `catalog-legacy-ranking-comparison.json`：旧 83 模型制品与新 90 模型制品在同一夹具上的前后预测对比；
- `reference_manifest.json`：记录 commit、SHA-256、`rerank_version`、`transition_tau` 与 TS 内核摘要。

生成物由主线程统一审查后成套替换 `testdata/`，不要手改数字，也不要为了对齐旧分差调整 Go 算法。

### 3. 重算近邻表并验收

```sh
MOXIA_REGEN_FP_NEIGHBORS=1 go test ./internal/modelverify/fingerprint -run TestRegenerateNeighbors
go test ./internal/modelverify/fingerprint ./internal/modelverify/behavior
```

其中 `MOXIA_REGEN_FP_NEIGHBORS=1` 那步只在 `data/detector.bin` 换库后运行，生成与 `bank_built_at` 配套的 `data/neighbors.json`；随后对照独立
TS 金标与 `catalog_test.go` 的 90 模型快照。无短名单核的构建会显式走 `first_pass_only`（只给首排排名、不给概率），
不会退回旧 WASM 或旧风险分。
