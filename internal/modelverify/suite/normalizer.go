package suite

import (
	"sort"
	"strings"
	"unicode"
)

// —— 归一化执行 ——

// Normalizer 归一化执行器：题库归一化空间 + 内置机理。
// 构造后只读，可并发使用；同一输入恒得同一输出（观测可复现的硬要求）。
type Normalizer struct {
	maps    map[string]map[string][]string
	digits  map[rune]int
	letters map[rune]string
}

// Normalizer 构造绑定该题库归一化空间的执行器。
func (f *File) Normalizer() *Normalizer {
	n := &Normalizer{
		maps:    f.Normalize.Maps,
		digits:  make(map[rune]int, len(f.Normalize.Digits)),
		letters: make(map[rune]string, len(f.Normalize.Letters)),
	}
	for ch, d := range f.Normalize.Digits {
		n.digits[[]rune(ch)[0]] = d
	}
	for ch, v := range f.Normalize.Letters {
		n.letters[[]rune(ch)[0]] = v
	}
	return n
}

// Apply 按规则把原始响应文本压成可统计的答案值。
// 未知规则原样返回（去空白）—— 加载时已校验，这里只是兜底。
func (n *Normalizer) Apply(rule, raw string) string {
	s := strings.TrimSpace(raw)
	if vocab, ok := n.maps[rule]; ok {
		return n.applyVocab(vocab, s)
	}
	switch rule {
	case "number":
		return n.normalizeNumber(s)
	case "letter":
		return n.normalizeLetter(s)
	case "word":
		return normalizeWord(s)
	default: // none 及未知规则
		return s
	}
}

// applyVocab 词表匹配：大小写不敏感子串匹配；多个命中时最长同义词胜出，
// 长度相同按规范名字典序 —— 与 map 遍历序无关，结果确定（"red-orange"
// 恒归到能匹配的最长词）。未命中保留原文。
func (n *Normalizer) applyVocab(vocab map[string][]string, s string) string {
	lower := strings.ToLower(s)
	canons := make([]string, 0, len(vocab))
	for c := range vocab {
		canons = append(canons, c)
	}
	sort.Strings(canons)

	bestCanon, bestLen := "", -1
	for _, canon := range canons {
		for _, syn := range vocab[canon] {
			l := strings.ToLower(syn)
			if len(l) > bestLen && strings.Contains(lower, l) {
				bestCanon, bestLen = canon, len(l)
			}
		}
	}
	if bestCanon == "" {
		return s
	}
	return bestCanon
}

// —— number：提取第一个数字 ——
// 支持阿拉伯/全角/阿拉伯-印度数字（含题库 digits 扩展）与中文复合数词
// （十/百/千/万/亿 位值组合，如「四十二」→ 42、「一百二十三」→ 123）。

var cnDigits = map[rune]int64{
	'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
	'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	'壹': 1, '贰': 2, '叁': 3, '肆': 4, '伍': 5, '陆': 6, '柒': 7, '捌': 8, '玖': 9,
}

var cnUnits = map[rune]int64{
	'十': 10, '拾': 10, '百': 100, '佰': 100, '千': 1000, '仟': 1000,
	'万': 10000, '萬': 10000, '亿': 100000000, '億': 100000000,
}

func (n *Normalizer) normalizeNumber(s string) string {
	rs := []rune(s)
	for i := 0; i < len(rs); {
		if out, _, ok := n.scanArabic(rs, i); ok {
			return out
		}
		if out, ok := n.scanCJK(rs, i); ok {
			return out
		}
		i++
	}
	return ""
}

// scanArabic 从 i 起扫一段阿拉伯系数字（可含一个小数点）。
func (n *Normalizer) scanArabic(rs []rune, i int) (string, int, bool) {
	var b strings.Builder
	dot := false
	j := i
	for ; j < len(rs); j++ {
		if d, ok := n.digitOf(rs[j]); ok {
			b.WriteByte('0' + byte(d))
			continue
		}
		if rs[j] == '.' && !dot && b.Len() > 0 && j+1 < len(rs) {
			if _, ok := n.digitOf(rs[j+1]); ok {
				dot = true
				b.WriteByte('.')
				continue
			}
		}
		break
	}
	if b.Len() == 0 {
		return "", i, false
	}
	return b.String(), j, true
}

// scanCJK 从 i 起扫一段连续的中文数词并解析位值。
func (n *Normalizer) scanCJK(rs []rune, i int) (string, bool) {
	j := i
	for ; j < len(rs); j++ {
		if _, ok := cnDigits[rs[j]]; ok {
			continue
		}
		if _, ok := cnUnits[rs[j]]; ok {
			continue
		}
		break
	}
	if j == i {
		return "", false
	}
	return formatInt(parseCN(rs[i:j])), true
}

// parseCN 解析中文数词位值：十百千为节内单位，万亿为节权。
func parseCN(rs []rune) int64 {
	var total, section, num int64
	for i, r := range rs {
		if d, ok := cnDigits[r]; ok {
			num = d
			continue
		}
		u := cnUnits[r]
		switch {
		case u < 10000: // 十/百/千
			if num == 0 && u == 10 && i == 0 {
				num = 1 // 「十五」= 15
			}
			section += num * u
			num = 0
		case u == 10000: // 万：本节乘权后并入总数
			section = (section + num) * u
			total += section
			section, num = 0, 0
		default: // 亿：全部乘权
			total = (total + section + num) * u
			section, num = 0, 0
		}
	}
	return total + section + num
}

func formatInt(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// digitOf 题库扩展表优先，其次内置数字体系（阿拉伯/阿拉伯-印度/全角）。
func (n *Normalizer) digitOf(r rune) (int, bool) {
	if d, ok := n.digits[r]; ok {
		return d, true
	}
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0'), true
	case r >= 0x0660 && r <= 0x0669:
		return int(r - 0x0660), true
	case r >= 0x06F0 && r <= 0x06F9:
		return int(r - 0x06F0), true
	case r >= 0xFF10 && r <= 0xFF19:
		return int(r - 0xFF10), true
	}
	return 0, false
}

// normalizeLetter 提取第一个字母并转小写：题库 letters 扩展表优先
// （大小写不敏感查表），其次内置的全角 ASCII 字母折叠与半角字母。
func (n *Normalizer) normalizeLetter(s string) string {
	for _, r := range s {
		if v, ok := n.letters[r]; ok {
			return v
		}
		if v, ok := n.letters[unicode.ToLower(r)]; ok {
			return v
		}
		switch {
		case r >= 'a' && r <= 'z':
			return string(r)
		case r >= 'A' && r <= 'Z':
			return string(r + ('a' - 'A'))
		case r >= 0xFF41 && r <= 0xFF5A: // 全角小写
			return string(r - 0xFF41 + 'a')
		case r >= 0xFF21 && r <= 0xFF3A: // 全角大写
			return string(r - 0xFF21 + 'a')
		}
	}
	return ""
}

// normalizeWord 取第一个词，转小写。
func normalizeWord(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(fields[0])
}
