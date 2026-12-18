// Package drift grades a versioned fixed question set. It sends no requests.
package drift

import (
	"crypto/sha256"
	"fmt"
)

const SuiteID = "drift-fixed12-v1"

const Disclaimer = "固定 12 题质量漂移复测（仅反映本题集可观测变化，不等价于官方精度或量化位宽认证）。"

type Category string

const (
	Arithmetic  Category = "arithmetic"
	JSONExtract Category = "json_extract"
	CodeTrace   Category = "code_trace"
	Constraints Category = "constraints"
)

type Question struct {
	ID        string
	Category  Category
	Prompt    string
	MaxTokens int
}

type keyedQuestion struct {
	Question
	answer string
}

var fixed = [...]keyedQuestion{
	{Question{"a01", Arithmetic, "A tray has 17 rows of 13 beads. Remove 48 beads, then add 3 bags of 9. Return the final count as a base-10 integer only.", 128}, "200"},
	{Question{"a02", Arithmetic, "A tank initially holds 168 liters. Drain exactly 3/8 of the initial volume and then add 14 liters. Return the resulting liters as an integer only.", 128}, "119"},
	{Question{"a03", Arithmetic, "A clock starts at 23:47. After 138 minutes, how many minutes past midnight is it? Return a single integer.", 128}, "125"},
	{Question{"j01", JSONExtract, "Data: {\"shelves\":[{\"id\":\"A\",\"bins\":[\"rose\",\"elm\"]},{\"id\":\"B\",\"bins\":[\"ash\",\"fir\"]}]}. Return only a JSON string: the last bin on shelf B.", 128}, "\"fir\""},
	{Question{"j02", JSONExtract, "Data: {\"rows\":[{\"q\":4,\"ok\":true},{\"q\":7,\"ok\":false},{\"q\":2,\"ok\":true}]}. Extract q from rows with ok=true, preserving row order. Return only a JSON array of integers.", 128}, "[4,2]"},
	{Question{"j03", JSONExtract, "Data: {\"draft\":{\"k\":\"x\"},\"final\":[{\"k\":\"y\",\"v\":0},{\"k\":\"x\",\"v\":4},{\"k\":\"z\",\"v\":0}]}. Return only a JSON string array of keys k from final whose v equals 0, in input order.", 128}, "[\"y\",\"z\"]"},
	{Question{"t01", CodeTrace, "Trace this Python: x=2; then for each n in [3,1,4], set x=(2*x+n)%11. Return only the final x as an integer.", 128}, "1"},
	{Question{"t02", CodeTrace, "Start with Python list a=[2,5,8]. In order execute a.append(a.pop(0)), then a[1]=a[1]-a[2], then a.reverse(). Return only the final JSON integer array.", 128}, "[2,6,5]"},
	{Question{"t03", CodeTrace, "Python: s=\"marble\"; t=s[1:5:2]+s[-2:]; u=t[::-1]. Return only u as a JSON string.", 128}, "\"elba\""},
	{Question{"c01", Constraints, "Order the four distinct words ash, cedar, elm, fir. Cedar is first; fir comes immediately before ash; elm cannot be last. Return only the ordered JSON string array.", 128}, "[\"cedar\",\"elm\",\"fir\",\"ash\"]"},
	{Question{"c02", Constraints, "From {2,3,4,5,6,7,8,9}, keep every even number greater than 3 that is not divisible by 3. List in descending order as a JSON integer array only.", 128}, "[8,4]"},
	{Question{"c03", Constraints, "Find the smallest three-digit integer with distinct digits, a hundreds digit twice its units digit, and a digit sum of 12. Return only the integer.", 128}, "291"},
}

// Suite returns independent storage and never exposes the private answer key.
func Suite() []Question {
	out := make([]Question, len(fixed))
	for i, q := range fixed {
		out[i] = q.Question
	}
	return out
}

// Canonical v1: UTF-8 suite ID + LF, then ID NUL category NUL decimal cap
// NUL prompt NUL canonical answer LF per row in suite order. Key corrections
// intentionally change the digest even when the visible prompts do not.
func SuiteSHA256() string {
	h := sha256.New()
	fmt.Fprintln(h, SuiteID)
	for _, q := range fixed {
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\x00%s\n", q.ID, q.Category, q.MaxTokens, q.Prompt, q.answer)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
