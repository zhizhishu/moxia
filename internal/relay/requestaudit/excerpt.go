// Based on the head/middle/tail excerpt policy of gpt-load/internal/requestaudit/excerpt.go (MIT).
// Copyright (c) 2025-2026 GPT-Load Contributors
package requestaudit

import "unicode/utf8"

const excerptGap = "\n[…节选…]\n"

// excerpt 以字节分预算，收缩每段到完整 UTF-8 字符；标记也占预算。
func excerpt(text string, budget int) (string, bool) {
	if len(text) <= budget {
		return text, false
	}
	quota := budget - 2*len(excerptGap)
	if quota < 12 {
		return string(truncateSampleUTF8(text, max(0, budget))), true
	}
	width := quota / 3
	middle, tail := (len(text)-width)/2, len(text)-width
	for middle+width < len(text)-1 && !utf8.RuneStart(text[middle]) {
		middle++
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return string(truncateSampleUTF8(text[:quota-2*width+1], quota-2*width)) + excerptGap +
		string(truncateSampleUTF8(text[middle:middle+width+1], width)) + excerptGap + text[tail:], true
}
