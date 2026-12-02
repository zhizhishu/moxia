package relay

import (
	"regexp"
	"strings"

	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
)

// UpstreamMismatchCodeAliasVariant 标记「同族别名疑似」: 名字剥掉日期后缀后同族前缀一致,
// 只有后缀/日期档位不同。仍是 mismatch(线索照记), 但前端文案按「别名疑似」而非「名字完全
// 不符」呈现。空串 = 完全不符(旧语义)。
const UpstreamMismatchCodeAliasVariant = "alias_variant"

// UpstreamMismatchCodeCrossFamily 标记「跨家族疑似」: 我们发出的名字与上游自报的名字, 都能被
// behavior 家族表识别、且两者家族无交集——比 alias_variant 更强的线索(名字不是同族档位差异,
// 而像换了另一个家族)。仍只是线索(回显本身可撒谎), 不宣称模型真实性。
const UpstreamMismatchCodeCrossFamily = "cross_family"

// UpstreamModelMismatchCode 把 mismatch 的细分 code 映射出来: mismatch 为 nil/false 时恒空。
// 没有额外数据可比对时也返回空, 与 mismatch 三态语义对齐。
// 优先级: cross_family > alias_variant——跨族是更强的线索, 只有非跨族时才退到同族别名疑似。
func UpstreamModelMismatchCode(mismatch *bool, sentModel, responseModel string) string {
	if mismatch == nil || !*mismatch {
		return ""
	}
	if upstreamCrossFamily(sentModel, responseModel) {
		return UpstreamMismatchCodeCrossFamily
	}
	if upstreamAliasVariantMatch(sentModel, responseModel) {
		return UpstreamMismatchCodeAliasVariant
	}
	if upstreamSameFamilyAliasEcho(sentModel, responseModel) {
		return UpstreamMismatchCodeAliasVariant
	}
	return ""
}

// upstreamCanonicalEchoFamilies: 上游只会回自家规范 id、与请求名没有公共字符串前缀的家族。
//
// 当前仅 moonshot(kimi): 请求 kimi-3.1-pro, 上游常回 moonshotai/Kimi-K3 / kimi-k2.5 /
// kimi-k3——都是同一个家族的不同叫法, 却被 upstreamAliasVariantMatch 的前缀判据漏掉
// (kimi-3.1-pro 与 kimi-k3 在 "kimi-k" 后分叉, 与 moonshotai/Kimi-K3 更是毫无公共前缀)。
//
// 新增家族必须有真实回显样本支撑, 不许按"感觉"放行——这里放行的是"同族不同名"这一档,
// 仍然只降级到 alias_variant(「名称变体」线索), **不**否认 mismatch 事实:
// 请求 kimi-3.1-pro 真的被换成 kimi-k3, 布尔位仍为 true, 前端仍显示变体提示。
var upstreamCanonicalEchoFamilies = map[string]struct{}{"moonshot": {}}

// upstreamSameFamilyAliasEcho 判定「请求名与回显名同属一个已知规范回显家族」。
// 只对白名单家族生效, 跨家族(请求 kimi 回 gpt/claude/deepseek)不在此放行,
// 同族不同款(opus vs sonnet)也不在白名单内, 二者仍走各自的判据。
func upstreamSameFamilyAliasEcho(sentModel, echoModel string) bool {
	sentFamilies := behavior.InferFamilies(sentModel)
	echoFamilies := behavior.InferFamilies(echoModel)
	for _, s := range sentFamilies {
		if _, ok := upstreamCanonicalEchoFamilies[s]; !ok {
			continue
		}
		for _, e := range echoFamilies {
			if s == e {
				return true
			}
		}
	}
	return false
}

// upstreamCrossFamily 判定「发出去的名字」与「上游自报的名字」是否跨家族: 两者都能被
// behavior 家族表识别, 且家族集合无交集。任一识别不出(含空) → false——缺一边不是信号,
// 与 evalModelFamilyVerdict 里 request/echo 家族比对的既有口径一致。纯名称/家族线索,
// 不宣称模型真实性。
func upstreamCrossFamily(sentModel, responseModel string) bool {
	sentFamilies := behavior.InferFamilies(sentModel)
	echoFamilies := behavior.InferFamilies(responseModel)
	if len(sentFamilies) == 0 || len(echoFamilies) == 0 {
		return false
	}
	return !behavior.FamiliesIntersect(sentFamilies, echoFamilies)
}

// 模型家族判定三档(落 model.RelayLog.ModelFamilyVerdict 列)。
const (
	// ModelFamilyVerdictTrusted: 无怀疑(回显与实际一致, 且请求端与自报端家族不冲突)。
	ModelFamilyVerdictTrusted = "trusted"
	// ModelFamilyVerdictSuspect: 有怀疑(回显不符, 或回显一致但请求端与自报端跨家族)。
	ModelFamilyVerdictSuspect = "suspect"
	// ModelFamilyVerdictUnknown: 无法判定(上游没自报, 或我们不知道发出去的模型名)。
	ModelFamilyVerdictUnknown = "unknown"
)

// evalModelFamilyVerdict 把「回显三态 + 家族别名表」收敛成一条可落库的三档判定。
//
// 输入:
//   - requestModel: 客户端请求的模型名(判定同族时用它, 而不是被 model_mapping 改写后的那份);
//   - actualModel:  oct 实际发出去的模型名(与 UpstreamModelMismatch 列同源, 保证两列一致);
//   - upstreamEcho: 上游响应自报的模型名;
//   - mismatchCode: UpstreamModelMismatchCode 的产物(空串 / alias_variant / cross_family)。
//     suspect 的细分类型已单独落在 UpstreamMismatchCode 列(前端据此区分「跨族」「别名疑似」
//     与「不符」), 这里对三档的唯一贡献是: 有该 code 就确认 mismatch 为真; 故不再单独分支。
//
// 判定:
//   - unknown: 上游没自报(echo 为空), 或上游没声明/我们没出站名(mismatch 为 nil);
//   - trusted: 回显与实际一致(mismatch==false), 且客户端请求家族与自报家族不冲突
//     (任一边识别不出家族, 或两边都识别出且有交集);
//   - suspect: 其余有观测的情形——回显与实际不符, 或回显一致但两边家族都能识别且无交集
//     (客户端要 A 家族、我们(经映射)发 B 家族、上游也回 B: 名字一致掩盖不了跨家族替换)。
//
// vendorHint 与判定独立: 只从上游自报名里按最后一个 '/' 或 ':' 剥前缀, 无前缀留空。
func evalModelFamilyVerdict(requestModel, actualModel, upstreamEcho string, mismatchCode string) (verdict string, vendorHint string) {
	echo := strings.TrimSpace(upstreamEcho)
	vendorHint = modelVendorHint(echo)
	if echo == "" {
		return ModelFamilyVerdictUnknown, vendorHint
	}
	mismatch := upstreamModelMismatch(actualModel, echo)
	if mismatch == nil {
		// 上游自报了名字, 但我们不知道发出去的是哪个(actualModel 空): 仍无法判定。
		return ModelFamilyVerdictUnknown, vendorHint
	}
	if *mismatch || mismatchCode != "" {
		// mismatchCode 非空必然意味着 mismatch 为真(见 UpstreamModelMismatchCode), 双保险。
		return ModelFamilyVerdictSuspect, vendorHint
	}
	// 回显与实际一致: 只要不是「请求家族与自报家族都能识别且完全无交集」, 就无怀疑。
	requestedFamilies := behavior.InferFamilies(requestModel)
	echoFamilies := behavior.InferFamilies(echo)
	if len(requestedFamilies) == 0 || len(echoFamilies) == 0 || behavior.FamiliesIntersect(requestedFamilies, echoFamilies) {
		return ModelFamilyVerdictTrusted, vendorHint
	}
	return ModelFamilyVerdictSuspect, vendorHint
}

// modelVendorHint 从模型名里剥出供应商前缀(最后一个 '/' 或 ':' 之前的部分)。
// 对齐 internal/price/price.go:GetLLMPrice 的 vendor-prefixed 回退: 无分隔符, 或分隔符在
// 首/尾(剥完为空)时留空——事实提取, 绝不猜造。
// 例: "vercel-deepseek/deepseek-v4" -> "vercel-deepseek"; "vendor:gpt-x" -> "vendor"。
func modelVendorHint(modelName string) string {
	name := strings.TrimSpace(modelName)
	if name == "" {
		return ""
	}
	i := strings.LastIndexAny(name, "/:")
	if i <= 0 || i+1 >= len(name) {
		return ""
	}
	return name[:i]
}

func upstreamModelMismatch(sentModel, responseModel string) *bool {
	responseModel = strings.TrimSpace(responseModel)
	sentModel = strings.TrimSpace(sentModel)
	if responseModel == "" || sentModel == "" {
		return nil
	}
	mismatch := !upstreamModelsMatchForAudit(sentModel, responseModel)
	return &mismatch
}

// upstreamModelsMatchForAudit 大小写不敏感比对(与 sub2api 同口径)。
//
// 刻意不做日期后缀归一进匹配本身: 上游回带日期后缀的同族变体(如 -20251101)仍记不一致,
// 但由 UpstreamModelMismatchCode 标成 alias_variant(「别名疑似」), 与「名字完全不符」区分。
//
// 受控命名空间归一: 先按原样 EqualFold; 不中时, 各自剥掉**一层**已知命名空间前缀
// (cn: / global:, 大小写不敏感)后再完整 EqualFold。
// 因此 "cn:gpt-5"、"global:kimi-k3.1-pro" 与裸名视为同一模型(合法命名空间差异不算回显不符),
// 而 "cn:gpt-5" 与 "gpt-6" 仍不符, "gpt-5:free" 与 "gpt-5" 也不会被误合并(只剥已知前缀一层,
// 不做通用 LastIndexAny——那会吞掉 gpt:free 这类带冒号的合法版本/档位后缀或多层模型名)。
func upstreamModelsMatchForAudit(sentModel, responseModel string) bool {
	sent := strings.TrimSpace(sentModel)
	response := strings.TrimSpace(responseModel)
	if strings.EqualFold(sent, response) {
		return true
	}
	return strings.EqualFold(modelNamespaceStripped(sent), modelNamespaceStripped(response))
}

// modelNamespacePrefixes 是路由侧给模型名加的命名空间, 不是模型身份。
// cn: 国内线路, global: 国际线路; 上游回显通常不带这层前缀。
var modelNamespacePrefixes = []string{"cn:", "global:"}

// modelNamespaceStripped 去掉一层已知命名空间前缀(trim 后大小写不敏感判断), 无该前缀则
// 原样返回(已 trim)。刻意不做通用 "最后一个 '/' 或 ':' 之后" 的剥离: 那会把 "gpt-5:free" 剥成
// "free"、把多层模型名 "a/b/c" 的中间段吞掉, 从而把不同模型/版本误判为相同。此处只做已知
// 命名空间的一层归一——仅用于比较, 落库字段仍保留原始名称(见 saveLog)。
func modelNamespaceStripped(modelName string) string {
	name := strings.TrimSpace(modelName)
	lower := strings.ToLower(name)
	for _, prefix := range modelNamespacePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return strings.TrimSpace(name[len(prefix):])
		}
	}
	return name
}

// upstreamAliasVariantMatch 判定「同族不同后缀」: 两名小写化后, 剥掉尾部 \d{8} 日期后缀
// 与连字符, 一侧是另一侧的前缀(且双方非空)。只做受控归一, 不猜家族表——避免把完全不同
// 的模型名误判成同族。
func upstreamAliasVariantMatch(sentModel, responseModel string) bool {
	a, b := upstreamAliasNormalize(sentModel), upstreamAliasNormalize(responseModel)
	if a == "" || b == "" {
		return false
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	if !strings.HasPrefix(long, short) {
		return false
	}
	// 前缀边界必须是分隔符(-/_/.), 防止 "mod" 被当成 "modular-..." 的同族前缀。
	return len(long) == len(short) || long[len(short)] == '-' || long[len(short)] == '_' || long[len(short)] == '.'
}

// upstreamAliasNormalize 剥尾部 \d{8}$ 日期后缀与其前面的连字符, 小写化, 去首尾空白。
func upstreamAliasNormalize(name string) string {
	origTrimmed := strings.TrimSpace(name)
	name = strings.ToLower(origTrimmed)
	if loc := upstreamModelDateSuffix.FindStringSubmatchIndex(name); loc != nil {
		// loc[2]..loc[3] 是 \d{8} 组, 其前一个字符若为连字符一并剥掉。
		end := loc[2]
		if end > 0 && (name[end-1] == '-' || name[end-1] == '_' || name[end-1] == '.') {
			end--
		}
		name = name[:end]
	}
	// 整名就是 8 位数字时剥完为空：返回原名, 让上游判空归 false(不同族),
	// 而不是把纯数字名错剥成空串。
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(origTrimmed))
	}
	return strings.TrimSpace(name)
}

var upstreamModelDateSuffix = regexp.MustCompile(`(\d{8})$`)
