// Package fingerprint 是"随机数指纹"检测：让模型凭第一反应挑一串整数，
// 用这串数字的分布去比对已知模型的参考分布，从而判断这条渠道背后到底是哪个模型。
//
// 移植自 lm-detector（https://github.com/Ikaleio/lm-detector，MIT License，Copyright (c) 2026 xqy2006）。
// 数据文件（detector.bin / suite.json / models.json）同样来自该项目，见 data/README.md。
//
// 为什么值得再做一个探针：现有的 identity 探针问"你是谁"，拿到的是**口供**——
// 中转站改一个字就能骗过。指纹不是口供：模型在"凭第一反应挑数字"这种没有正确答案的
// 任务上会暴露出稳定的取值偏好，这个偏好来自训练数据与采样实现，不是它能自报的。
//
// 但它也不是"原厂证明"：结论是**参考库内的闭集排名**，不在库里的模型也会得到一个
// "最像"的候选。它的正确用法是**证伪**——声明是 A 却怎么看都不像 A，那就是问题。
package fingerprint

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sync"
)

// Detector 是冻结的排名器与校准参数。
//
// 字段与上游 shared-detector-v2 一一对应；命名保持英文是为了让两边可以逐字段对照，
// 排查移植偏差时不用再做一次心算翻译。
type Detector struct {
	Schema                string   `json:"schema"`
	BaseSHA256            string   `json:"base_sha256"`
	SourceReferenceSHA256 string   `json:"source_reference_sha256"`
	BankBuiltAt           string   `json:"bank_built_at"`
	ModelIDs              []string `json:"model_ids"`
	ResponseCounts        []int    `json:"response_counts"`
	// RerankVersion 是短名单特征版本：缺省（旧数据）与 1 走 v1，2 走含 transition 的 v2。
	RerankVersion     int          `json:"rerank_version"`
	CalibrationSHA256 *string      `json:"calibration_sha256"`
	Calibration       *Calibration `json:"calibration"`
	Rerank            [][]float64  `json:"-"`
	Ranker            Ranker       `json:"ranker"`
	native            *nativeShortlist
}

// Calibration 是参考库内的温度 softmax 参数。
//
// 三个温度对应三条打分路径：Tau 用于首排（无短名单）；RerankTau 用于短名单 v1
// （旧检测器缺省 rerank_version 或显式 1）；TransitionTau 用于短名单 v2
// （rerank_version=2，含 transition 特征）。v2 缺 TransitionTau 时**不出置信度**，
// 绝不退回 RerankTau；binding 与检测器不匹配时同样只出排名——这是上游的铁律，
// 我们照搬：宁可说"排第一的是 X"，也不能拿一个对不上的校准去编造概率。
type Calibration struct {
	Schema         string  `json:"schema"`
	Method         string  `json:"method"`
	Tau            float64 `json:"tau"`
	RerankTau      float64 `json:"rerank_tau"`
	TransitionTau  float64 `json:"transition_tau"`
	CalibrationRun string  `json:"calibration_run"`
	Binding        Binding `json:"binding"`
}

// Binding 把校准参数钉死在某一份数据上：数据一换，校准自动失效。
type Binding struct {
	BaseSHA256      string   `json:"base_sha256"`
	ReferenceSHA256 string   `json:"reference_sha256"`
	ModelIDs        []string `json:"model_ids"`
}

// Ranker 是两路打分的全部参数。
type Ranker struct {
	HeadParams []Preprocessing `json:"head_params"`
	FullParams []Preprocessing `json:"full_params"`
	LDAWeights [][]float64     `json:"lda_weights"`
	LDABias    []float64       `json:"lda_bias"`
	References [][][]float64   `json:"references"`
	Bank       Bank            `json:"bank"`
	Blend      Blend           `json:"blend"`
	Positional PositionalHead  `json:"positional"`
}

// Preprocessing 是逐维标准化参数。
type Preprocessing struct {
	Mean  []float64 `json:"mean"`
	Scale []float64 `json:"scale"`
}

// Blend 是频率排名与位置/顺序判别的合成权重。
type Blend struct {
	Frequency  float64 `json:"frequency"`
	Positional float64 `json:"positional"`
}

// Bank 是"去干扰"所需的模型中心与干扰基。
type Bank struct {
	Hellinger     FeatureBank   `json:"hellinger"`
	OrderedBlocks OrderedBlocks `json:"ordered_blocks"`
}

// FeatureBank 是一个特征块的中心/尺度/干扰基/模型中心。
type FeatureBank struct {
	FeatureMean   []float64   `json:"feature_mean"`
	FeatureScale  []float64   `json:"feature_scale"`
	NuisanceBasis [][]float64 `json:"nuisance_basis"`
	Centroids     [][]float64 `json:"centroids"`
}

// OrderedBlocks 比 FeatureBank 多一层"每个提示环境各自的模型模板"。
//
// 提示环境的措辞会让同一模型的分布整体偏移；建库时对 12 种环境各存一份模板，
// 打分时取"最像的那个环境"，从而把这层偏移吸收掉，而不是误判成换了模型。
type OrderedBlocks struct {
	FeatureMean          []float64     `json:"feature_mean"`
	FeatureScale         []float64     `json:"feature_scale"`
	NuisanceBasis        [][]float64   `json:"nuisance_basis"`
	Centroids            [][]float64   `json:"centroids"`
	EnvironmentCentroids [][][]float64 `json:"environment_centroids"`
}

// PositionalHead 是位置/顺序判别的线性头（751 维输入）。
type PositionalHead struct {
	Params  []Preprocessing `json:"params"`
	Weights [][]float64     `json:"weights"`
	Bias    []float64       `json:"bias"`
}

// detectorBlob 是 detector.bin 的原始字节，由 embed 或测试注入。
//
// 解码只做一次：35 万次级的浮点搬运不该在每次检测里重复。
var (
	detectorOnce   sync.Once
	detectorCached *Detector
	detectorErr    error
)

// LoadDetector 解码内置的检测器数据。并发安全，只解一次。
func LoadDetector() (*Detector, error) {
	detectorOnce.Do(func() {
		blob, err := readDetectorBlob()
		if err != nil {
			detectorErr = err
			return
		}
		detectorCached, detectorErr = DecodeDetector(blob)
	})
	return detectorCached, detectorErr
}

// DecodeDetector 解析 shared-detector-v2 二进制。
//
// 布局（与上游 export.py 一致）：u32 小端头长度 → UTF-8 JSON 头 → 补零到 4 字节对齐
// → float32 数值区。**数值区按字节位分组存放**（先所有第 0 字节，再所有第 1 字节…），
// 这样 zstd 压缩率远高于交错的浮点。解码必须严格逆着这个转置，否则读出来全是噪声。
func DecodeDetector(blob []byte) (*Detector, error) {
	if len(blob) < 8 {
		return nil, fmt.Errorf("检测器数据过短: %d 字节", len(blob))
	}
	headerLen := int(binary.LittleEndian.Uint32(blob[0:4]))
	start := ((4 + headerLen) + 3) / 4 * 4
	if headerLen <= 0 || 4+headerLen > len(blob) || start > len(blob) {
		return nil, fmt.Errorf("检测器头长度非法: %d（总长 %d）", headerLen, len(blob))
	}
	count := (len(blob) - start) / 4
	if count <= 0 || (len(blob)-start)%4 != 0 {
		return nil, fmt.Errorf("检测器没有数值区")
	}

	planes := blob[start:]
	floats := make([]float64, count)
	for i := range floats {
		bits := uint32(planes[i]) | uint32(planes[count+i])<<8 |
			uint32(planes[2*count+i])<<16 | uint32(planes[3*count+i])<<24
		floats[i] = float64(math.Float32frombits(bits))
	}

	var root map[string]any
	if err := json.Unmarshal(blob[4:4+headerLen], &root); err != nil {
		return nil, fmt.Errorf("检测器头不是合法 JSON: %w", err)
	}
	// The packed reference banks are slices into the float pool, not rectangular matrices.
	// Pull them out before marshaling the rest of the header; do not box/copy a million words.
	var shortlist [][]float64
	if field, exists := root["rerank"]; exists {
		rows, ok := field.([]any)
		if !ok || len(rows) == 0 {
			return nil, fmt.Errorf("invalid shortlist rows")
		}
		shortlist = make([][]float64, len(rows))
		for i, item := range rows {
			ref, ok := item.(map[string]any)
			start, a := toInt(ref["$f32"])
			n, b := toInt(ref["n"])
			if !ok || !a || !b || start < 0 || n <= 0 || n > len(floats) || start > len(floats)-n {
				return nil, fmt.Errorf("invalid shortlist slice %d", i)
			}
			shortlist[i] = floats[start : start+n : start+n]
			if !validReferenceGroups(shortlist[i]) {
				return nil, fmt.Errorf("invalid shortlist groups at %d", i)
			}
		}
		delete(root, "rerank")
	}
	resolved, err := resolveFloatRefs(root, floats)
	if err != nil {
		return nil, err
	}
	// 解析后的结构再走一次 JSON 往返，复用上面的强类型定义，
	// 避免为 20 多种嵌套形状手写 20 个取值函数。
	encoded, err := json.Marshal(resolved)
	if err != nil {
		return nil, fmt.Errorf("检测器头重编码失败: %w", err)
	}
	var det Detector
	if err := json.Unmarshal(encoded, &det); err != nil {
		return nil, fmt.Errorf("检测器头结构不符: %w", err)
	}
	if det.Schema != "shared-detector-v2" {
		return nil, fmt.Errorf("检测器版本不支持: %q（期望 shared-detector-v2）", det.Schema)
	}
	if len(det.ModelIDs) == 0 {
		return nil, fmt.Errorf("检测器没有任何模型")
	}
	if len(det.ModelIDs) != len(det.ResponseCounts) {
		return nil, fmt.Errorf("检测器模型数与样本数不一致: %d vs %d", len(det.ModelIDs), len(det.ResponseCounts))
	}
	if shortlist != nil && len(shortlist) != len(det.ModelIDs) {
		return nil, fmt.Errorf("shortlist/model count mismatch")
	}
	if det.RerankVersion < 0 || det.RerankVersion > 2 {
		return nil, fmt.Errorf("检测器重排版本不支持: %d（期望 1 或 2，旧数据缺省按 1）", det.RerankVersion)
	}
	if shortlist == nil && det.RerankVersion != 0 {
		return nil, fmt.Errorf("检测器声明了重排版本 %d 但没有重排数据", det.RerankVersion)
	}
	det.Rerank = shortlist
	if len(shortlist) > 0 {
		det.native = newNativeShortlist(shortlist, det.RerankVersion == 2)
	}
	return &det, nil
}

// rerankVersion 返回检测器实际使用的短名单版本：0 表示没有短名单数据；旧数据缺省
// rerank_version 与显式 1 都按 v1（不含 transition 特征）处理，与上游 rerank_version ?? 1 一致。
func (d *Detector) rerankVersion() int {
	if d == nil || len(d.Rerank) == 0 {
		return 0
	}
	if d.RerankVersion == 2 {
		return 2
	}
	return 1
}

// rankingTemperature 选择校准温度（上游 shared-detector.ts 的 rankingTemperature）：
// 首排用 tau；短名单 v2 用 transition_tau；短名单 v1 用 rerank_tau。
// v2 缺 transition_tau 时返回 false，绝不退回 rerank_tau 冒充 v2 校准。
func (d *Detector) rankingTemperature() (float64, bool) {
	if d == nil || d.Calibration == nil {
		return 0, false
	}
	var tau float64
	switch d.rerankVersion() {
	case 0:
		tau = d.Calibration.Tau
	case 2:
		tau = d.Calibration.TransitionTau
	default:
		tau = d.Calibration.RerankTau
	}
	if math.IsNaN(tau) || math.IsInf(tau, 0) || tau < 0.001 || tau > 1000 {
		return 0, false
	}
	return tau, true
}

// resolveFloatRefs 把 {"$f32":offset,"n":len} 就地换成真实数值数组。
func resolveFloatRefs(node any, floats []float64) (any, error) {
	switch v := node.(type) {
	case map[string]any:
		if off, ok := v["$f32"]; ok {
			n, ok2 := v["n"]
			if !ok2 {
				return nil, fmt.Errorf("$f32 引用缺少 n")
			}
			offset, ok3 := toInt(off)
			length, ok4 := toInt(n)
			if !ok3 || !ok4 {
				return nil, fmt.Errorf("$f32 引用参数不是整数")
			}
			if offset < 0 || length < 0 || length > len(floats) || offset > len(floats)-length {
				return nil, fmt.Errorf("$f32 引用越界: offset=%d n=%d 总数=%d", offset, length, len(floats))
			}
			return floats[offset : offset+length], nil
		}
		for k, child := range v {
			next, err := resolveFloatRefs(child, floats)
			if err != nil {
				return nil, err
			}
			v[k] = next
		}
		return v, nil
	case []any:
		for i, child := range v {
			next, err := resolveFloatRefs(child, floats)
			if err != nil {
				return nil, err
			}
			v[i] = next
		}
		return v, nil
	default:
		return node, nil
	}
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), math.Trunc(n) == n && n >= 0 && n <= math.MaxInt32
	case int:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	default:
		return 0, false
	}
}

// readDetectorBlob 由 data.go 的 go:embed 提供。
var readDetectorBlob = func() ([]byte, error) {
	return nil, fmt.Errorf("检测器数据未打包")
}

// setDetectorBlobReader 供测试注入。
func setDetectorBlobReader(fn func() ([]byte, error)) {
	readDetectorBlob = fn
	detectorOnce = sync.Once{}
	detectorCached = nil
	detectorErr = nil
}

func validReferenceGroups(row []float64) bool {
	// Layout: group count, then three length-prefixed answer sequences per group.
	if len(row) == 0 || len(row) > 1<<18 {
		return false
	}
	groups, ok := toInt(row[0])
	if !ok || groups < 1 || groups > (len(row)-1)/3 {
		return false
	}
	p := 1
	for i := 0; i < groups*3; i++ {
		if p >= len(row) {
			return false
		}
		n, ok := toInt(row[p])
		p++
		if !ok || n < 1 || n > len(row)-p {
			return false
		}
		for _, v := range row[p : p+n] {
			if v < 1 || v > 355 || math.Trunc(v) != v {
				return false
			}
		}
		p += n
	}
	return p == len(row)
}
