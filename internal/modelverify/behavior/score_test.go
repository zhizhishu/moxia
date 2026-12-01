package behavior

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
)

// intOf 的测试重点只有一个：**宁可取不到，也绝不编一个数**。
//
// 它读的是审计报告里的整数字段（delta、fingerprint_declared_rank……），这些值直接参与
// 阈值判定。把 2.7 四舍五入成 3、把 -2.7 截断成 -2、把 2^63 回绕成一个能装下的负数，
// 都会凭空造出一条本来不存在的结论——比崩溃更难发现，因为界面上只会多一行"异常"。
//
// 下面分成三组，对应它必须同时满足的三件事：
//  1. 四种来源写法都要认（进程内 int / 历史报告反序列化的 float64 / UseNumber 的
//     json.Number / int64），只认 int 会让旧报告里的结论被静默吞掉；
//  2. 小数、NaN/±Inf、越界一律当"取不到"，不许舍入也不许回绕；
//  3. 真的从 JSON 解码出来的值要走对分支（不是靠手搓 float64 蒙过去）。

// TestIntOfAcceptsEveryIntegerShape 四种写法读到同一个数。
func TestIntOfAcceptsEveryIntegerShape(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want int
	}{
		{"进程内的 int", 880, 880},
		{"int64", int64(880), 880},
		{"float64（默认 JSON 解码）", float64(880), 880},
		{"json.Number（UseNumber 解码）", json.Number("880"), 880},
		{"整数值的指数写法", json.Number("1e3"), 1000},
		{"整数值的小数写法", json.Number("3.0"), 3},
		{"负数是合法整数", -5, -5},
		{"负 int64", int64(-5), -5},
		{"负 float64", -5.0, -5},
		{"负 json.Number", json.Number("-5"), -5},
		{"零", 0, 0},
		{"负零", math.Copysign(0, -1), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := intOf(map[string]any{"v": tc.raw}, "v"); got != tc.want {
				t.Fatalf("intOf(%#v) = %d, 期望 %d", tc.raw, got, tc.want)
			}
		})
	}
}

// TestIntOfRejectsRoundingAndNonFinite 小数与非有限值一律"取不到"。
//
// 这一组是核心：任何一条被放过去，都会变成"上游虚报了 N 个 token"这类具体指控。
func TestIntOfRejectsRoundingAndNonFinite(t *testing.T) {
	cases := []struct {
		name string
		raw  any
	}{
		{"float64 小数", 2.7},
		{"float64 负小数", -2.7},
		{"float64 极小", 1e-9},
		{"float64 接近整数但不等", 2.9999999999},
		{"float64 NaN", math.NaN()},
		{"float64 +Inf", math.Inf(1)},
		{"float64 -Inf", math.Inf(-1)},
		{"json.Number 小数", json.Number("2.7")},
		{"json.Number 负小数", json.Number("-2.5")},
		{"json.Number 极小", json.Number("1e-3")},
		{"字符串数字", "880"},
		{"布尔", true},
		{"nil", nil},
		{"数组", []any{880}},
		{"对象", map[string]any{"v": 880}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := intOf(map[string]any{"v": tc.raw}, "v"); got != 0 {
				t.Fatalf("intOf(%#v) = %d, 期望 0（取不到）", tc.raw, got)
			}
		})
	}
}

// TestIntOfRejectsMalformedNumberText 词面解不开的 json.Number 当"取不到"。
//
// 这些值只可能来自手工拼的报告或旧版本留下的脏数据；读到它们说明报告本身坏了，
// 这时候返回 0（没有这个数）比猜一个数安全得多。判据是 JSON 数字文法（RFC 8259）：
// 解不开的词面、溢出的指数、非法的前导零/裸小数点/显式正号一律算坏数据。
func TestIntOfRejectsMalformedNumberText(t *testing.T) {
	for _, raw := range []string{
		"",
		"not-a-number",
		"12abc",
		"1.5.2",
		"0x10",
		"NaN",
		"Inf",
		"1e400", // ParseFloat 溢出成 ±Inf 并返回 ErrRange
		" 12",   // 前导空格：Int64/Float64 都不接受
		"1.",    // 小数点后没数字
		".5",    // 整数部分缺失
		"+1",    // JSON 不允许前导/显式正号
		"01",    // JSON 不允许前导零
		"-",     // 只有符号
	} {
		t.Run(raw, func(t *testing.T) {
			if got := intOf(map[string]any{"v": json.Number(raw)}, "v"); got != 0 {
				t.Fatalf("json.Number(%q) = %d, 期望 0", raw, got)
			}
		})
	}
}

// TestIntOfBoundsAreExact 越界只差一格也要拒。
//
// 上界是开区间：2^(intBits-1) 本身已经在 int 之外；下界 -2^(intBits-1) 恰好是 int 最小值，
// 是合法值。把这两格写反，越界值就会变成"一个能装下的负数"，这正是最危险的回绕。
func TestIntOfBoundsAreExact(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	minInt := -maxInt - 1
	limit := math.Ldexp(1, intBits-1) // 2^(intBits-1)，float64 上可精确表示

	// 上界开区间：等于 limit 就已经越界。
	if got := intOf(map[string]any{"v": limit}, "v"); got != 0 {
		t.Fatalf("2^(intBits-1) 已经越界，得到 %d", got)
	}
	// 下界闭区间：-limit 就是 int 最小值本身。
	if got := intOf(map[string]any{"v": -limit}, "v"); got != minInt {
		t.Fatalf("-2^(intBits-1) 是 int 最小值，得到 %d，期望 %d", got, minInt)
	}
	if got := intOf(map[string]any{"v": -limit * 2}, "v"); got != 0 {
		t.Fatalf("越过下界的浮点必须拒绝，得到 %d", got)
	}
	for _, raw := range []float64{1e300, -1e300, limit * 4} {
		if got := intOf(map[string]any{"v": raw}, "v"); got != 0 {
			t.Fatalf("越界浮点 %v 必须拒绝，得到 %d", raw, got)
		}
	}

	// int64 路径：装得进才给，装不进给 0（32 位上 int64 超出 int 范围就是装不进）。
	if got := intOf(map[string]any{"v": int64(maxInt)}, "v"); got != maxInt {
		t.Fatalf("int64(int 最大值) 应原样返回，得到 %d，期望 %d", got, maxInt)
	}
	if got := intOf(map[string]any{"v": int64(minInt)}, "v"); got != minInt {
		t.Fatalf("int64(int 最小值) 应原样返回，得到 %d，期望 %d", got, minInt)
	}
	if intBits < 64 {
		if got := intOf(map[string]any{"v": int64(maxInt) + 1}, "v"); got != 0 {
			t.Fatalf("int64 超出 int 范围必须拒绝，得到 %d", got)
		}
	}

	// json.Number 词面越界：Int64 解不出、Float64 落回 2^63 → 0，绝不回绕成负数。
	if got := intOf(map[string]any{"v": json.Number("9223372036854775808")}, "v"); got != 0 {
		t.Fatalf("2^63 必须拒绝，得到 %d", got)
	}
}

// TestIntOfKeepsBigIntegersExactFromNumber Big 整数只能靠 json.Number 的整数路径读准。
func TestIntOfKeepsBigIntegersExactFromNumber(t *testing.T) {
	// 2^53+1：float64 表示不了（会变成 2^53），只有 Int64 路径能逐位保住。
	// 用 int64 写死期望值，免得 32 位上这句比较本身就是个超出 int 的常量表达式。
	const beyondFloat53 int64 = 9007199254740993
	got := intOf(map[string]any{"v": json.Number("9007199254740993")}, "v")
	if intBits >= 64 {
		if int64(got) != beyondFloat53 {
			t.Fatalf("2^53+1 必须逐位读准，得到 %d，期望 %d", got, beyondFloat53)
		}
		return
	}
	if got != 0 {
		t.Fatalf("32 位上 2^53+1 装不进 int，应返回 0，得到 %d", got)
	}
}

// TestIntOfReadsGenuineJSONDecode 真正解码出来的值必须走对分支。
//
// 手搓 float64 的用例证明不了这一点：历史报告是 encoding/json 解出来的 map，
// 默认路径全是 float64，UseNumber 路径全是 json.Number。两条都得读对。
func TestIntOfReadsGenuineJSONDecode(t *testing.T) {
	t.Run("默认解码得到 float64", func(t *testing.T) {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(`{"delta":880,"ratio":2.7,"huge":1e19,"neg":-880}`), &decoded); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if _, ok := decoded["delta"].(float64); !ok {
			t.Fatalf("默认解码应得到 float64，实际 %T", decoded["delta"])
		}
		if got := intOf(decoded, "delta"); got != 880 {
			t.Fatalf("旧报告里的 delta 被读成 %d，期望 880（只认 int 时这里会是 0，结论被静默吞掉）", got)
		}
		if got := intOf(decoded, "neg"); got != -880 {
			t.Fatalf("负 delta 读数 = %d，期望 -880", got)
		}
		if got := intOf(decoded, "ratio"); got != 0 {
			t.Fatalf("2.7 必须当取不到，得到 %d", got)
		}
		if got := intOf(decoded, "huge"); got != 0 {
			t.Fatalf("1e19 超出 int64 范围，必须当取不到，得到 %d", got)
		}
	})

	t.Run("UseNumber 解码得到 json.Number", func(t *testing.T) {
		dec := json.NewDecoder(strings.NewReader(`{"delta":880,"big":9007199254740993,"frac":2.7}`))
		dec.UseNumber()
		var decoded map[string]any
		if err := dec.Decode(&decoded); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if _, ok := decoded["delta"].(json.Number); !ok {
			t.Fatalf("UseNumber 解码应得到 json.Number，实际 %T", decoded["delta"])
		}
		if got := intOf(decoded, "delta"); got != 880 {
			t.Fatalf("delta = %d，期望 880", got)
		}
		if got := intOf(decoded, "frac"); got != 0 {
			t.Fatalf("2.7 必须当取不到，得到 %d", got)
		}
		if intBits >= 64 {
			if got := intOf(decoded, "big"); int64(got) != 9007199254740993 {
				t.Fatalf("2^53+1 必须逐位读准，得到 %d", got)
			}
		}
	})
}

// TestIntOfMissingKeyAndNilMapStayQuiet 缺键 / nil map 是"没有这个数"，不是错误。
func TestIntOfMissingKeyAndNilMapStayQuiet(t *testing.T) {
	if got := intOf(nil, "delta"); got != 0 {
		t.Fatalf("nil map = %d，期望 0", got)
	}
	if got := intOf(map[string]any{"other": 1}, "delta"); got != 0 {
		t.Fatalf("缺键 = %d，期望 0", got)
	}
	if got := intOf(map[string]any{}, ""); got != 0 {
		t.Fatalf("空键 = %d，期望 0", got)
	}
}

// TestIntValueOfSeparatesMissingFromZero “取不到”与“取到 0”必须分得开。
//
// 这是差分判读的前提：Δ=0 是量到的值（0 ≠ 标定值 80 ⇒ 要出风险项、也算有效样本），
// 缺 Δ / Δ 不是整数则根本没有样本。两者在 intOf 里都是 0，所以判读必须用 intValueOf。
func TestIntValueOfSeparatesMissingFromZero(t *testing.T) {
	missing := []map[string]any{
		nil,
		{},
		{"other": 1},
		{"v": nil},
		{"v": "0"},
		{"v": json.Number("abc")},
		{"v": json.Number("2.7")},
	}
	for _, data := range missing {
		if v, ok := intValueOf(data, "v"); ok || v != 0 {
			t.Fatalf("intValueOf(%v) = (%d,%v)，期望取不到", data, v, ok)
		}
	}
	for _, raw := range []any{0, int64(0), 0.0, json.Number("0"), json.Number("0.0"), json.Number("-0")} {
		if v, ok := intValueOf(map[string]any{"v": raw}, "v"); !ok || v != 0 {
			t.Fatalf("intValueOf(%#v) = (%d,%v)，期望 (0,true)", raw, v, ok)
		}
	}
	// intOf 的兼容语义不变：两类都读成 0（判不了就是 0）。
	if intOf(map[string]any{"v": json.Number("0")}, "v") != 0 || intOf(map[string]any{}, "v") != 0 {
		t.Fatal("intOf 对「取到 0」与「取不到」都返回 0")
	}
}

// TestIntValueOfKeepsIntegerValuedDecimalExact 整数值的小数/指数写法必须逐位读准。
//
// 这条钉的是 review 实证的缺陷：旧路径先试 Number.Int64（"9007199254740993.0" 直接
// 失败），再退到 Number.Float64——而 Float64 是**先把词面舍入**再交给 intFromFloat64
// 判“是不是整数”，于是 2^53+1 以 2^53（差 1 的值）通过判定。审计里这等于凭空编出
// 一个“实测 Δ”，界面上只是一行看得懂的数字，最难发现。
func TestIntValueOfKeepsIntegerValuedDecimalExact(t *testing.T) {
	// 2^53+1：float64 表示不了，只有按词面逐字换算能保住。
	const beyondFloat53 int64 = 9007199254740993
	for _, raw := range []string{
		"9007199254740993",
		"9007199254740993.0",
		"9007199254740993.000",
		"9.007199254740993e15",
		"90071992547409930e-1",
		"900719925474099300e-2",
	} {
		got, ok := intValueOf(map[string]any{"v": json.Number(raw)}, "v")
		if intBits < 64 {
			if ok || got != 0 {
				t.Fatalf("%q：32 位上 2^53+1 装不进 int，应取不到，得到 (%d,%v)", raw, got, ok)
			}
			continue
		}
		if !ok || int64(got) != beyondFloat53 {
			t.Fatalf("%q 必须逐位读成 %d，得到 (%d,%v)", raw, beyondFloat53, got, ok)
		}
	}
	// float64 那一格真的就是 2^53：它只能读出自己持有的值，不许冒充 2^53+1。
	if intBits >= 64 {
		got, ok := intValueOf(map[string]any{"v": float64(1 << 53)}, "v")
		if !ok || int64(got) != int64(1)<<53 {
			t.Fatalf("float64(2^53) 应读成 2^53，得到 (%d,%v)", got, ok)
		}
	}
}

// TestIntValueOfRejectsDownRoundedNegativeOverflow 负数越界不许“向下舍入”进来。
//
// review 实证：Float64 把 "-9223372036854775809" 舍成 -2^63，而 -2^63 恰好是 int
// 最小值、装得下——越界值就这样被当成合法读数放行。下限虽然是闭区间，闭的是
// **恰好等于** -2^63 的词面，而不是“舍入之后等于”它的词面。
func TestIntValueOfRejectsDownRoundedNegativeOverflow(t *testing.T) {
	for _, raw := range []string{
		"-9223372036854775809",
		"-9223372036854775809.0",
		"-9223372036854775810",
		"-9223372036854775900e1",
		"-92233720368547758090e-1",
		"-99999999999999999999",
		"-1000000000000000000000",
	} {
		if got, ok := intValueOf(map[string]any{"v": json.Number(raw)}, "v"); ok || got != 0 {
			t.Fatalf("越界负数字面 %q 必须取不到，得到 (%d,%v)", raw, got, ok)
		}
	}
	// 边界本身是合法值：恰好等于 int64 最小值。
	minInt := -int(^uint(0)>>1) - 1
	got, ok := intValueOf(map[string]any{"v": json.Number("-9223372036854775808")}, "v")
	if intBits >= 64 {
		if !ok || got != minInt {
			t.Fatalf("-2^63 是 int 最小值，应读成 %d，得到 (%d,%v)", minInt, got, ok)
		}
	} else if ok || got != 0 {
		t.Fatalf("32 位上 int64 最小值装不进 int，应取不到，得到 (%d,%v)", got, ok)
	}
	// 上界同样只差一格就拒。
	if got, ok := intValueOf(map[string]any{"v": json.Number("9223372036854775808")}, "v"); ok || got != 0 {
		t.Fatalf("2^63 必须取不到，得到 (%d,%v)", got, ok)
	}
}

// TestIntValueOfBoundsExponentWork 超大指数必须“结论先出”，不得照字面展开 10^k。
//
// 若真去乘 10^1000000000，光是那串零就够把内存吃满；这类词面要么必然溢出（正指数）
// 要么必然带小数（负指数），所以越过上限就直接判取不到。
func TestIntValueOfBoundsExponentWork(t *testing.T) {
	for _, raw := range []string{
		"1e1000000000",
		"1e-1000000000",
		"-1e1000000000",
		"1e99999999999999999999",
		"9007199254740993e1000000000",
	} {
		if got, ok := intValueOf(map[string]any{"v": json.Number(raw)}, "v"); ok || got != 0 {
			t.Fatalf("%q 必须取不到，得到 (%d,%v)", raw, got, ok)
		}
	}
	// 词面整体是零时与指数无关：0e999999 就是 0，仍然是量到的值。
	for _, raw := range []string{"0e999999", "0.0e-999999", "-0"} {
		if got, ok := intValueOf(map[string]any{"v": json.Number(raw)}, "v"); !ok || got != 0 {
			t.Fatalf("%q 就是 0，应读成 (0,true)，得到 (%d,%v)", raw, got, ok)
		}
	}
}

// TestTokenDeltaDifferentialNeedsReadableDelta 差分判读与样本资格共用一套 Δ 判据。
//
// 三种情形必须分开，不能相互顶掉：
//   - 缺 Δ / Δ 读不出来 ⇒ 没有样本：不出风险项（否则凭空指控“偏低”），
//     也不进 verdict 分母（否则“两条真跑通 + 一条没测成”会凑够证据）；
//   - Δ 不是整数 / 越界 ⇒ 同上，绝不当 0 或同舍入后的值；
//   - 显式 Δ=0 ⇒ 是量到的值：0 ≠ 标定值 80 ⇒ 出 25 分风险项，也算有效样本。
func TestTokenDeltaDifferentialNeedsReadableDelta(t *testing.T) {
	// 家族固定成 openai（已标定，期望 Δ=80），否则 0 分提示会盖住真正的结论。
	differential := func(delta any, hasDelta bool) Result {
		data := map[string]any{"method": "differential", "usable": true, "calibrated": true}
		if hasDelta {
			data["delta"] = delta
		}
		return Result{ProbeID: ProbeTokenDelta, OK: true, Data: data}
	}

	t.Run("缺 delta", func(t *testing.T) {
		res := differential(nil, false)
		if findings := BuildReport([]Result{res}, "gpt-5").Findings; len(findings) != 0 {
			t.Fatalf("没有 Δ 就没有样本，不该出风险项, 得到 %+v", findings)
		}
		if probeCountsTowardVerdictFor(res, []string{"openai"}) {
			t.Fatal("没有 Δ 的差分结果不能算有效样本")
		}
		// 端到端：另两条真跑通、差分缺 Δ ⇒ 2/3，结论只能是 unknown。
		report := BuildReport([]Result{
			{ProbeID: ProbeLiveness, OK: true, Data: map[string]any{}},
			res,
			{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{"fingerprint_decision": "scorable"}},
		}, "gpt-5")
		if report.Verdict != VerdictUnknown {
			t.Fatalf("缺 Δ 的差分样本不能凑够证据，应判 unknown，得到 %q", report.Verdict)
		}
	})

	t.Run("delta 读不出来", func(t *testing.T) {
		// 字符串不是数 / 小数 / 词面坏了 / 指数越界 / 非有限：全部读不出 Δ。
		for _, raw := range []any{
			"88",
			json.Number("80.5"),
			json.Number("oops"),
			json.Number("1e400"),
			math.Inf(1),
		} {
			res := differential(raw, true)
			if findings := BuildReport([]Result{res}, "gpt-5").Findings; len(findings) != 0 {
				t.Fatalf("Δ 读不出来（%#v）不该出风险项, 得到 %+v", raw, findings)
			}
			if probeCountsTowardVerdictFor(res, []string{"openai"}) {
				t.Fatalf("Δ 读不出来（%#v）不能算有效样本", raw)
			}
		}
	})

	t.Run("显式 0 是量到的值", func(t *testing.T) {
		for _, zero := range []any{0, int64(0), 0.0, json.Number("0"), json.Number("0.0")} {
			res := differential(zero, true)
			findings := BuildReport([]Result{res}, "gpt-5").Findings
			if len(findings) != 1 || findings[0].Score != 25 {
				t.Fatalf("Δ=%#v 明显偏离标定值 80，应出 25 分风险项, 得到 %+v", zero, findings)
			}
			if !probeCountsTowardVerdictFor(res, []string{"openai"}) {
				t.Fatalf("Δ=%#v 是量到的值，必须算有效样本", zero)
			}
		}
	})

	t.Run("整数值写法照常判读", func(t *testing.T) {
		// "80.0" 是标定值本身，精确换算后不再报警，且仍是有效样本。
		res := differential(json.Number("80.0"), true)
		if findings := BuildReport([]Result{res}, "gpt-5").Findings; len(findings) != 0 {
			t.Fatalf("Δ=80.0 落在标定值上，不该报警, 得到 %+v", findings)
		}
		if !probeCountsTowardVerdictFor(res, []string{"openai"}) {
			t.Fatal("Δ=80.0 是量到的值，必须算有效样本")
		}
	})
}

// TestTokenDeltaDifferentialNeedsExplicitUsable 差分样本资格必须要求**显式 usable=true**。
//
// 评分与判读曾经各写一套：评分（probeCountsAsUsable）用类型断言，缺字段当可用；
// 判读（tokenDeltaDifferentialFinding）用 boolOf，缺字段当不可用。同一份
// 「method=differential + Δ 可读、但没有 usable 字段」的结果于是会「算进 verdict
// 分母」却「永远不出任何结论」——一条什么都没查清的审计对外仍显示全部跑通。
// 现在两边共用 tokenDeltaDifferentialDelta：字段缺失 / 不是布尔 / 显式 false 一律
// 不算样本，既不进分母、也不出风险项。
func TestTokenDeltaDifferentialNeedsExplicitUsable(t *testing.T) {
	// Δ 故意取 0（明显偏离标定值 80）：只要被判成样本就一定会出 25 分风险项，
	// 所以“不出风险项”本身就是“没拿到样本”的证据。
	base := func() map[string]any {
		return map[string]any{"method": "differential", "calibrated": true, "delta": 0}
	}
	for _, tc := range []struct {
		name  string
		apply func(map[string]any)
	}{
		{"缺 usable 字段", func(map[string]any) {}},
		{"usable 是字符串", func(d map[string]any) { d["usable"] = "true" }},
		{"usable 是数字", func(d map[string]any) { d["usable"] = 1 }},
		{"usable 是 null", func(d map[string]any) { d["usable"] = nil }},
		{"usable 显式 false", func(d map[string]any) { d["usable"] = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := base()
			tc.apply(data)
			res := Result{ProbeID: ProbeTokenDelta, OK: true, Data: data}
			if findings := BuildReport([]Result{res}, "gpt-5").Findings; len(findings) != 0 {
				t.Fatalf("没有显式 usable=true 就没有样本，不该出风险项，得到 %+v", findings)
			}
			if probeCountsAsUsable(res) {
				t.Fatal("probeCountsAsUsable 与判读必须同一口径：没样本就不是可用")
			}
			if probeCountsTowardVerdictFor(res, []string{"openai"}) {
				t.Fatal("没有显式 usable=true 的差分结果不能算有效样本")
			}
			// 端到端：另两条真跑通、差分没拿到样本 ⇒ 2/3，只能是 unknown。
			report := BuildReport([]Result{
				{ProbeID: ProbeLiveness, OK: true, Data: map[string]any{}},
				res,
				{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{"fingerprint_decision": "scorable"}},
			}, "gpt-5")
			if report.Verdict != VerdictUnknown {
				t.Fatalf("没拿到样本的差分不能凑够证据，应判 unknown，得到 %q", report.Verdict)
			}
		})
	}

	// 对照：显式 usable=true 时同一份结果必须出风险项、也必须进分母。
	data := base()
	data["usable"] = true
	res := Result{ProbeID: ProbeTokenDelta, OK: true, Data: data}
	if findings := BuildReport([]Result{res}, "gpt-5").Findings; len(findings) != 1 || findings[0].Score != 25 {
		t.Fatalf("显式 usable=true 且 Δ=0 应出 25 分风险项，得到 %+v", findings)
	}
	if !probeCountsAsUsable(res) {
		t.Fatal("显式 usable=true 且 Δ 可读时算拿到样本")
	}
	if !probeCountsTowardVerdictFor(res, []string{"openai"}) {
		t.Fatal("显式 usable=true 且 Δ 可读必须算有效样本")
	}
}

// TestIntValueOfCancelsLargeExponentAgainstLongMantissa 长尾零与负指数必须能精确抵消。
//
// 钉的是 review 指出的「按指数绝对值拍的固定上限」：旧实现把指数卡在 1<<20，于是
// "1" + N 个 '0' + "e-N"（值就是整数 1）在 N 超过那个绝对数字后被一起拒掉。判据改成
// 与输入规模同阶之后，cancel 得掉的词面必须照收——而“绝不按指数分配内存”这条不变：
// 合成输入只有约 1 MB 的 '0'，构建与解析都是 O(输入长度)。
func TestIntValueOfCancelsLargeExponentAgainstLongMantissa(t *testing.T) {
	// 故意越过旧的 1<<20 绝对上限，证明它已经不是判据。
	const zeros = 1<<20 + 1024
	mantissa := "1" + strings.Repeat("0", zeros)

	// ① 精确抵消：值就是 1，必须读成 (1,true)。
	got, ok := intValueOf(map[string]any{"v": json.Number(mantissa + "e-" + strconv.Itoa(zeros))}, "v")
	if !ok || got != 1 {
		t.Fatalf("1 后面 %d 个 0 再 e-%d 就是 1，应读成 (1,true)，得到 (%d,%v)", zeros, zeros, got, ok)
	}

	// ② 反方向：指数比尾零多一位就真的带小数，必须拒绝（抵消不掉不等于可以放行）。
	if got, ok := intValueOf(map[string]any{"v": json.Number(mantissa + "e-" + strconv.Itoa(zeros+1))}, "v"); ok || got != 0 {
		t.Fatalf("e-%d 丢得比有效位多，必须取不到，得到 (%d,%v)", zeros+1, got, ok)
	}

	// ③ 零值不受指数影响：与任何指数拼起来都是 0，且“结论先出”，不展开 10^k。
	for _, raw := range []string{
		"0e-" + strconv.Itoa(zeros),
		"0e99999999999999999999",
		"0.0e-99999999999999999999",
	} {
		if got, ok := intValueOf(map[string]any{"v": json.Number(raw)}, "v"); !ok || got != 0 {
			t.Fatalf("%q 就是 0，应读成 (0,true)，得到 (%d,%v)", raw, got, ok)
		}
	}
}
