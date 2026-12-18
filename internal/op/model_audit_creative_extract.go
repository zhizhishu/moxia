package op

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/model"
)

// creativeTruncate 按字节截到上限，且不切坏 UTF-8。
func creativeTruncate(s string) string {
	if len(s) <= model.CreativeMaxContentBytes {
		return s
	}
	cut := model.CreativeMaxContentBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

var (
	creativeFenceRe = regexp.MustCompile("(?s)```[ \\t]*([A-Za-z0-9_+-]*)[^\\n]*\\n(.*?)```")
	creativeHTMLRe  = regexp.MustCompile(`(?is)(<!doctype\s+html.*?</html\s*>|<html[\s>].*?</html\s*>)`)
	// 配对 <svg> 用：开标签、闭标签分开找，再按嵌套层数配对。一条 `.*?</svg>`
	// 非贪婪只会配到内层，贪婪又会把两个独立的 svg 并成一个，都不行。
	creativeSVGOpenRe  = regexp.MustCompile(`(?i)<svg[\s/>]`)
	creativeSVGCloseRe = regexp.MustCompile(`(?i)</svg\s*>`)
)

// creativeBlockTags 成对闭合的块级标签：只有 <div>…</div> 这种才算「有 HTML 结构」，
// 裸一个 `<`（比如模型在解释 5 < 10）不算。
var creativeBlockTags = []string{"html", "head", "body", "div", "section", "main", "article", "figure", "canvas", "table", "ul", "ol", "p"}

var creativeBlockTagRe = func() [][2]*regexp.Regexp {
	out := make([][2]*regexp.Regexp, 0, len(creativeBlockTags))
	for _, tag := range creativeBlockTags {
		out = append(out, [2]*regexp.Regexp{
			regexp.MustCompile(`(?is)<` + tag + `[\s>]`),
			regexp.MustCompile(`(?is)</` + tag + `\s*>`),
		})
	}
	return out
}()

// creativeHasHTMLStructure 这一段里有没有成对闭合的块级标签。
func creativeHasHTMLStructure(s string) bool {
	for _, pair := range creativeBlockTagRe {
		if pair[0].MatchString(s) && pair[1].MatchString(s) {
			return true
		}
	}
	return false
}

type creativeSVGToken struct {
	start, end int
	close      bool
}

// creativeOutermostSVG 取最外层完整闭合的 <svg>…</svg>。
//
// 嵌套的 <svg>（外框里再画小图标）按层数配对到最外层的闭合标签；两个并列的
// <svg> 各自配对，不会被并成一个；前一个 <svg> 没闭合就跳过它接着找下一个。
func creativeOutermostSVG(s string) string {
	tokens := make([]creativeSVGToken, 0, 8)
	for _, m := range creativeSVGOpenRe.FindAllStringIndex(s, -1) {
		tokens = append(tokens, creativeSVGToken{start: m[0], end: m[1]})
	}
	for _, m := range creativeSVGCloseRe.FindAllStringIndex(s, -1) {
		tokens = append(tokens, creativeSVGToken{start: m[0], end: m[1], close: true})
	}
	if len(tokens) == 0 {
		return ""
	}
	sort.Slice(tokens, func(i, j int) bool { return tokens[i].start < tokens[j].start })
	for i := range tokens {
		if tokens[i].close {
			continue
		}
		depth := 0
		for j := i; j < len(tokens); j++ {
			if tokens[j].close {
				depth--
			} else {
				depth++
			}
			if depth == 0 {
				return s[tokens[i].start:tokens[j].end]
			}
		}
	}
	return ""
}

// ExtractCreative 从回复里认出要显示的 SVG 或 HTML。
//
// 认的顺序：先看代码块（```svg / ```html / ```xml，或者块里有 <svg）——模型多半
// 这么交；多块时从最后一块往前找，模型常常先写草稿再给最终版，没闭合的块本来就
// 配不上、直接跳过。再在正文里找最外层完整闭合的 <svg>…</svg>；最后找整页 HTML。
// 都找不到返回 ok=false（页面上显示「没返回合法 SVG」并给原文）。
// 超过 256KB 也算不合法：存不下，也不该塞进页面。
func ExtractCreative(reply string) (format, content string, ok bool, reason string) {
	text := strings.TrimSpace(reply)
	if text == "" {
		return "", "", false, "回复是空的"
	}
	pick := func(f, c string) (string, string, bool, string) {
		c = strings.TrimSpace(c)
		if len(c) > model.CreativeMaxContentBytes {
			return "", "", false, fmt.Sprintf("图太大了（%d KB，上限 256 KB）", len(c)/1024)
		}
		return f, c, true, ""
	}
	// fromBody 从一个代码块的正文里认出图；认不出来返回 ok=false 且 reason 为空。
	fromBody := func(lang, body string) (string, string, bool, string) {
		switch lang {
		case "svg":
			if svg := creativeOutermostSVG(body); svg != "" {
				return pick("svg", svg)
			}
		case "html", "htm":
			// 光含一个 `<` 不算 HTML：要整页形态或成对闭合的块级标签。
			if creativeHTMLRe.MatchString(body) || creativeHasHTMLStructure(body) {
				return pick("html", body)
			}
			if svg := creativeOutermostSVG(body); svg != "" {
				return pick("svg", svg)
			}
		default:
			if svg := creativeOutermostSVG(body); svg != "" {
				return pick("svg", svg)
			}
			if page := creativeHTMLRe.FindString(body); page != "" {
				return pick("html", page)
			}
			if creativeHasHTMLStructure(body) {
				return pick("html", body)
			}
		}
		return "", "", false, ""
	}
	blocks := creativeFenceRe.FindAllStringSubmatch(text, -1)
	for i := len(blocks) - 1; i >= 0; i-- {
		lang := strings.ToLower(strings.TrimSpace(blocks[i][1]))
		if f, c, ok, reason := fromBody(lang, blocks[i][2]); ok || reason != "" {
			return f, c, ok, reason
		}
	}
	if page := creativeHTMLRe.FindString(text); page != "" {
		// 整页 HTML 里通常也有 <svg>：整页优先，脚本和样式才不会丢。
		return pick("html", page)
	}
	if svg := creativeOutermostSVG(text); svg != "" {
		return pick("svg", svg)
	}
	return "", "", false, "没返回合法的 SVG/HTML"
}
