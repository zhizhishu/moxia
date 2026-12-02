import type { AuditReportResult } from './audit-report';

export type AuditResultState = 'failed' | 'skipped' | 'insufficient' | 'flagged' | 'ok';

/* ---------------------------- 差分的标定口径 ---------------------------- */

/** 差分 token_delta 的标定家族：与 model-audit/v6.ts、后端 tokenDeltaCalibration 同一口径。 */
const DIFFERENTIAL_CALIBRATED_FAMILIES: readonly string[] = ['openai'];

/** 一条观测的可选项：后端对应的风险项与报告里存下来的家族。 */
export type AuditResultOpts = {
    /** 后端真出了计分风险项（Score>0 且不是未标定提示）。 */
    hasAnomalyFinding?: boolean;
    /** 后端明确标了「不适用」的风险项（Status=not_applicable）；旧报告可能只有它，没有 data 标记。 */
    hasNotApplicableFinding?: boolean;
    /** 报告里存下来的主家族（Go 侧 view.go 的 family）。 */
    family?: string;
    /** 报告里存下来的家族列表（旧报告可能没有单值 family）。 */
    families?: readonly string[];
};

/** 这条结果是不是差分口径的 token_delta（旧粗估口径没有 method，与家族无关）。 */
function isDifferentialResult(result: AuditReportResult): boolean {
    return result.probe_id === 'token_delta' && result.data?.method === 'differential';
}

/** 报告里存下来的家族口径：不只是名字，还有它能不能当真（与 v6.ts 同口径）。 */
type StoredFamilyState = {
    family: string;
    ambiguous: boolean;
    explicitOther: boolean;
};

function normalizeFamilyName(value: unknown): string {
    return typeof value === 'string' ? value.trim().toLowerCase() : '';
}

/**
 * 报告里存下来的家族：requested_families（后端标定用的就是它）优先，**只有它压根
 * 不存在时**才回退到展示用的单值 family。空数组 / 多家族 / 类型不对算歧义，不能
 * 回退再挑一个好看的。空串 = 没记录或没法唯一确定；这时不能拿型号名去猜。
 */
function storedFamilyState(opts?: AuditResultOpts): StoredFamilyState {
    const single = normalizeFamilyName(opts?.family);
    const state: StoredFamilyState = { family: '', ambiguous: false, explicitOther: false };
    const rawFamilies: unknown = opts?.families;
    if (rawFamilies !== undefined) {
        const families = Array.isArray(rawFamilies) ? rawFamilies : null;
        const only = families && families.length === 1 ? normalizeFamilyName(families[0]) : '';
        if (!families || families.length !== 1 || only === '') state.ambiguous = true;
        else state.family = only;
    } else {
        state.family = single;
    }
    const explicit = [state.family, single].filter((value) => value !== '');
    state.explicitOther = explicit.some((value) => !DIFFERENTIAL_CALIBRATED_FAMILIES.includes(value));
    return state;
}

/**
 * 一条差分结果算不算「已标定样本」。
 *
 * 新报告自己写 calibrated；旧报告没有这个键，只能看报告里存下来的家族：只有
 * 明确是已标定家族（openai）才恢复绿色，非 OpenAI / 没记录 / 记录歧义一律按
 * 未标定处理——历史重放时探针层的 usable 仍然是 true，照抄它就会把一条什么都
 * 没标定的检测显示成「没问题」（后端 probeCountsTowardVerdictFor 也是这个口径）。
 *
 * calibrated=true 也不是通行证：报告存下来的元数据读不出唯一家族、或明确写的
 * 是另一个家族（与 calibrated 矛盾）就不能翻绿——两处冲突以保守的那条为准。
 */
function differentialCalibrated(data: Record<string, unknown>, opts?: AuditResultOpts): boolean {
    const stored = storedFamilyState(opts);
    if (stored.ambiguous || stored.explicitOther) return false;
    if (typeof data.calibrated === 'boolean') return data.calibrated;
    return DIFFERENTIAL_CALIBRATED_FAMILIES.includes(stored.family);
}

/**
 * 「后端写了不适用原因」只认非空字符串：null / 空串 / 纯空白都不算声明。
 *
 * 这里只判 not_applicable_reason：旧字段名 reason 也会出现在证据不足的样本上（
 * 它只是补充说明），把它当跳过理由就会盖掉真结论。
 */
function hasNotApplicableReason(data: Record<string, unknown>): boolean {
    const value = data.not_applicable_reason;
    return typeof value === 'string' && value.trim() !== '';
}

/**
 * 把一条原始观测归到五档展示态。
 *
 * 两个视图（日志明细与检测页的行）共用同一套优先级，先到先得：
 *  1. failed：执行失败——探针自己报错（有 error 字段）。
 *  2. skipped：显式不适用——applicable=false / 后端写了不适用原因 / 后端标了
 *     not_applicable 提示 / 差分样本 calibrated=false。
 *  3. flagged：测出异常——后端真出了计分风险项，那才是真信号。注意 ok=true 也
 *     可能落这一档：探针跑通、但结论对不上（已标定的 token_delta Δ 偏离 80）时，
 *     后端会给正分 finding，不能因为 ok=true 就显绿。真结论压过同一条 data 上的
 *     「证据不足」标记：已经判出问题，就不再说「没查清」。
 *  4. insufficient：证据不足——跑完了但样本不可分析（analyzable=false，如 glitch
 *     回复无法解析）、没拿到用量（usable=false）、或后端标了 insufficient_evidence；
 *     也包括 ok=false 但后端没出风险项（没看到结论，不是看到了问题）。
 *  5. 差分口径的 token_delta 另加一道标定校验：新报告看 data.calibrated（false ⇒
 *     skipped，见第 2 条）；旧报告没这个键时只能看报告存下来的家族，非 OpenAI /
 *     家族不明 / 家族元数据有歧义一律归 insufficient（后端重放旧样本时也把它
 *     踢出 verdict 分母）。
 *  6. ok：其余真正跑通且可判的样本。
 */
export function auditResultState(result: AuditReportResult, opts?: AuditResultOpts): AuditResultState {
    const data = result.data ?? {};
    if (result.error) return 'failed';
    // 显式不适用优先于任何分数判断。但「后端写了原因」只认非空字符串：
    // null / 空串 / 纯空白不算声明，不能拿它把一条真出了正分风险项的观测压成跳过。
    if (data.applicable === false || hasNotApplicableReason(data)) return 'skipped';
    // 后端自己标了「不适用」（未标定家族的 0 分提示）：显式跳过优先于家族推断。
    if (opts?.hasNotApplicableFinding === true) return 'skipped';
    // calibrated=false：后端说这项对本家族不成立（旧报告可能只留下这个键）。
    if (isDifferentialResult(result) && data.calibrated === false) return 'skipped';
    // 后端真出了计分风险项：这是结论，不能被同一条 data 上的证据不足标记盖成中性。
    if (opts?.hasAnomalyFinding === true) return 'flagged';
    if (data.analyzable === false || data.usable === false || data.insufficient_evidence === true) {
        return 'insufficient';
    }
    // ok 不等于可判：旧差分样本的标定只能从报告存下来的家族里确认。
    if (isDifferentialResult(result) && !differentialCalibrated(data, opts)) return 'insufficient';
    return result.ok === true ? 'ok' : 'insufficient';
}
