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

## 锁定制品

lm-detector @ `99c77bca4a9e07c9d17b9f3e44fd0c274e3356b7`，MIT。参考库 2026-12-17T10:18:43.421Z，83 个模型，3,925 条参考回答。候选概率仅限该闭集，不是身份认证；库外模型也可能排名靠前。

|文件|上游原始字节 SHA-256|
|---|---|
|shared_detector.bin → detector.bin|a209ffa4f8b88620c884bbb3ae4494308b2a81d95996672f034413cb759ebf0f|
|sdk/go/rerank.wasm → ../rerank.wasm|de671313926e779dfd4e89fdb67428011b3bcaa88fadec5f4827bd708a507f4e|
|unified_bank.json（仅投影为 models.json）|866ae73584299f1a443399d70ca410a9c3590057a14ee642aa1625f0ae15ed89|
|unified_reference.jsonl（不随服务发布）|7421147ce74aff1bb66d467a75c494634bed3eb3cc51fb021a38c325b86abe0a|
|enrollment-suite.json → suite.json（原 36 题不变）|18ccae737392254cbe3bc274a01d5adc8f896a64e79d2bacac0d3ac1444f40c9|

首排 tau=6.046473388162649，完整三答 top-4 WASM 重排 tau=4.025871164111761。部分答只给首排、无概率；无核的构建明确标 first_pass_only，不使用旧风险分。近邻对占比门：老制品 7%，含 shortlist 的制品 8%。近邻表与内核不是一回事：前者从一阶段参考距离派生，须与 built_at 一致。

## Linux 离线验收

主线程已在 `go.mod`/`go.sum` 固定纯 Go 运行时 `github.com/tetratelabs/wazero v1.9.0`（与上游 SDK 对齐、零 CGO、默认随正式构建一并编入）。内核实例串行执行，10s 超时，128 MiB 内存页上限。正常启用前校验固定集 top-1/3、NLL、近邻与误判风险阈值。不可混搭旧近邻、旧黄金或旧分差策略。

```sh
node --experimental-strip-types internal/modelverify/fingerprint/testdata/generate-reference.mjs \
  /path/to/lm-detector /path/to/evidence /path/to/baseline-octopus
MOXIA_REGEN_FP_NEIGHBORS=1 go test ./internal/modelverify/fingerprint -run TestRegenerateNeighbors
go test ./internal/modelverify/fingerprint ./internal/modelverify/behavior
```

第一步须用 Node 22.23.4、只读原始 LF blob 和旧版夹具。导出 g_parse、g_feat、g_calib、g_full 与 reference_manifest；不覆盖 detector、models、suite 或 WASM。增加三种新模型固定题与跨 effort 批次；不以预测结果挑样本。第二步才生成 neighbors.json。第三步对照独立 TS 黄金，浮点容差 1e-7。生成物应由主线程统一审查并成套发布。
