package requestaudit

import "regexp/syntax"

// 在配置编译时计算最大匹配宽度。无界表达式沿用原有扣留上限。
func replyGuardPatternHold(pattern string) int {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return replyGuardRegexHold
	}
	return min(replyGuardRegexHold, replyGuardWidth(re))
}

func replyGuardWidth(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return 1
	case syntax.OpCapture, syntax.OpQuest:
		return replyGuardWidth(re.Sub[0])
	case syntax.OpRepeat:
		if re.Max < 0 {
			return replyGuardRegexHold
		}
		return min(replyGuardRegexHold, re.Max*replyGuardWidth(re.Sub[0]))
	case syntax.OpStar, syntax.OpPlus:
		return replyGuardRegexHold
	case syntax.OpConcat, syntax.OpAlternate:
		width := 0
		for _, sub := range re.Sub {
			n := replyGuardWidth(sub)
			if re.Op == syntax.OpConcat {
				width += n
			} else {
				width = max(width, n)
			}
			if width >= replyGuardRegexHold {
				return replyGuardRegexHold
			}
		}
		return width
	default:
		return 0 // 锚点、边界、空匹配
	}
}
