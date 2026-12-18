# 数据来源与许可

本目录下的数据文件来自 **hlwy**（hlwy-ai-checker，https://github.com/hlwy/ai-checker，
上游代号 `hlwy`），用于「1–355 单数字采样分布」基准对照。

## 固定版本

- 上游提交：`ae80671e08458f7772bed35e73849e1572962be8`
- 复制范围：`baselines/index.json` 与 11 份基准 JSON 的**原始字节**（不重写、不压缩、不改字段）。
- 预装方式：本目录 12 份 JSON 由主控（controller）按上述提交预装为上游 **LF 原始字节**；下方表的 sha256 是校验目标值，本 worker 未在本机重算。
- 取数日期：2026-11-06（首版）；本轮按上述提交整体同步，新增/退役见下。
- 本目录不 vendor 整个上游仓库，也不运行其代理服务或前端页面。

## 本轮变更

相对 f68c349c，新收录 1214；1017 与无日期版本均保留。

## 历史变更（相对 `7bddead1`）

- 新增 4 份：`claude-fable-5-2`、`claude-sonnet-5-5`、`gpt-6.2-astra`、`gpt-6.2-sol`。
- 退役 1 份：`gpt-5.6-sol`（已从目录与内嵌清单移除，不再参与对照）。
- 其余 6 份沿用原名，样本数（iterations）与上一版相同；旧字节已被整体替换，未逐项对比 355 桶分布。

## 许可

上游为 **GNU Lesser General Public License v2.1**（LGPL-2.1），完整许可正文见本目录
`LICENSE`。本项目按「保留上游数据与声明」的方式复用这 12 份 JSON；算法实现为本项目
按上游公开公式独立重写（见 `../parse.go`、`../score.go`），不作为上游代码的再分发。

## 文件清单（逐文件 sha256，启动时由加载器校验）

| 文件 | sha256 | 说明 |
| --- | --- | --- |
| `index.json` | `95747ac78e7cfb4825ca10b7150be7e559defdfde9613fd88904041d50d46b4f` | 基准顺序清单 |
| `claude-fable-5-1.json` | `62446cc136c7fdcfd25634b277d79a09f311d7fe43f40d80227de2a98f12c125` | 200 次 |
| `claude-fable-5-2.json` | `bd78575099743d86eda047f7a014e3723e7bcb85d774a50477436bd8663f524d` | 200 次 |
| `claude-opus-5-5.json` | `c7aca3804ea73e47490fc5df751f813711ea907b98e2b7117eae2afb918e2388` | 198 次 |
| `claude-opus-5.json` | `ced94eeb10bd9e1a6b510e3be127b7bfc379e7dc556f8e656071b7bdd19ea6ec` | 100 次 |
| `claude-sonnet-5-5.json` | `7ac4733fcdf198c5b4ad00a91ca8d07830f84a811f0ae5838da35315290134e1` | 200 次 |
| `deepseek-v4.1-flash-1017.json` | `8408bc560b9abe6daafe90dc42d3ff95b6e7d833cce3ef10c2cefd7ed70ec75d` | 200 次 |
| `gpt-6-astra.json` | `4d3ad135d4fcca8799f3b783353c55ff8a8df8d42c1137c8c55a01174c7ecb8c` | 100 次 |
| `gpt-6.2-sol.json` | `5ee4da1e7852d155b2cfcc9b05b6a402273f11077b9667de65d1fde3764362fb` | 200 次 |
| `gpt-6.2-astra.json` | `ddfa06451fe305b243ab09e636b1340ae502a24a9cec6fa74aa54ad4d9311398` | 200 次 |
| `deepseek-v4.1-flash-1214.json` | `0c12692dd402855a9fe394fadcaac0d6c42952ea477b87586d917970ac929f30` | 400 次 |
| `deepseek-v4.1-flash.json` | `0fa7cac44edcc2a17188a2d0a5179b4d08b2ac966c2d63d9a28fc135f90de9be` | 100 次 |

三份 DeepSeek 基准 `model` 字段相同（`deepseek-flash`），但日期、哈希、样本数不同，按
文件/哈希分别保留，不按 model 覆盖。

## 能力边界（务必随数据一起保留）

- 旧文件未记录采样参数、题目版本与出站 shape；`Conditions` 一律记为 **unknown**，
  不能凭文件名或用户口述升级为「官方同条件」。
- 相似度只是**基准库内的描述性对照**，不是「真品率」、不是准确率校准、也不代表
  两批请求实际落到同一后端。
- 显示分数保留两位；计算与排序用全精度。

## 如何更新

换基准时必须整目录替换 11 份基准 JSON + `index.json`，同步更新本表 sha256 与固定提交，
并重新核对 `internal/modelverify/numberdist/testdata` 中由独立脚本产出的 pairwise 金标。
