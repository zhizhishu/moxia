import { useMemo, useState } from 'react';
import { ChevronDown } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';

import {
    parseAuditReport,
    type AuditReport,
    type AuditReportFinding,
    type AuditReportProbeError,
    type AuditReportPlain,
    type AuditReportResult,
} from './audit-report';

// 这几个类型在本文件里被用作渲染签名，re-export 只为让 diff 读起来不用跳文件。
export type { AuditReport, AuditReportFinding, AuditReportProbeError, AuditReportPlain, AuditReportResult };

/**
 * 详情弹窗里的「模型检测报告明细」。
 *
 * 数据来源：`model_audit_report`（RelayLog 上的一列），内容是 Go 侧
 * `behavior.ViewReport` 序列化后的 JSON（见 internal/modelverify/behavior/view.go）。
 * 字段名一律以那边的 struct tag 为准：
 *   requested_model / requested_families / score / verdict / findings / results /
 *   errors / disclaimer / plain{level,headline,meaning,caveat,next_step} / family
 * findings 每项 {probe,severity,score,title,evidence,recommendation}；
 * results 每项 {probe_id,ok,data,error}（注意是 probe_id，不是 probe）；
 * errors 每项 {probe,error}（注意不是 probe_id/message）。
 *
 * findings 与 results 不是一回事：findings 是判定出的「问题」，results 是每个探针的
 * 「原始观测」（跑通没跑的原始数字都记）。用户要能查「到底测出了什么数」，
 * 所以 results 必须能展开看 data 的每个键值。
 *
 * 语义边界（与后端措辞一致）：这套检测只测「行为像不像官方」，不证明模型真伪。
 * 所以 caveat（"这不能说明什么"）和 disclaimer 必须留在面板里，哪怕它们让人不快——
 * 藏掉边界的检测结论会被当成验真证书用。
 *
 * 空字符串 / 解析失败 = 这行根本没被检测过，整栏不渲染，不摆空壳。
 */

/** verdict 文案复用卡片上已有的档位 key，不新造一套说法。 */
function verdictLabel(verdict: string | undefined, t: (key: string) => string): string {
    switch (verdict) {
        case 'none':
            return t('auditClean');
        case 'unknown':
            return t('auditInsufficient');
        case 'low':
            return t('auditLow');
        case 'medium':
            return t('auditMedium');
        case 'high':
            return t('auditHigh');
        default:
            return '';
    }
}

function findingStyle(severity: string | undefined): string {
    switch (severity) {
        case 'high':
            return 'border-destructive/40 bg-destructive/5';
        case 'medium':
            return 'border-amber-500/40 bg-amber-500/5';
        default:
            // low 与未知档都用中性色：低危项是观察，不是判决。
            return 'border-border bg-background/60';
    }
}

function severityTextStyle(severity: string | undefined): string {
    switch (severity) {
        case 'high':
            return 'text-destructive';
        case 'medium':
            return 'text-amber-600 dark:text-amber-400';
        default:
            return 'text-muted-foreground';
    }
}

/** 单条原始观测的展示态：三态分开，不再拿 ok 一个布尔包打天下。 */
export type AuditResultState = 'failed' | 'skipped' | 'insufficient' | 'flagged' | 'ok';

/* ---------------------------- 证据与原因的人话 ---------------------------- */

/**
 * 常见的证据键 → 中文名。
 *
 * 与 model-audit/v6.ts 的同名表一致：日志详情不为了这点文案把整个 v6 拖进来
 * （理由同 lib/audit-retirement.ts 的头注释），两边由测试钉住同一批字符，
 * 改文案时一起改。认不出的键原样露出——吞掉它会让证据面板看起来完整、其实缺项。
 */
const EVIDENCE_KEY_LABELS: Record<string, string> = {
    method: '比对方式',
    repeats: '重复词数',
    base_prompt_tokens: '基准请求输入用量',
    long_prompt_tokens: '加长请求输入用量',
    delta: '实测用量差',
    expected_delta: '标定用量差',
    expected_by_encoding: '各编码的标定值',
    delta_is_golden: '差值符合标定',
    calibrated: '已标定',
    usage_usable: '用量可用',
    usable: '可判样本',
    applicable: '适用',
    not_applicable_reason: '不适用原因',
    reason: '原因',
    insufficient_evidence: '证据不足',
    truncated: '输出被截断',
    finish_reason: '结束原因',
    expected: '期望回显',
    actual: '实际回显',
};

/**
 * 已知的「不适用 / 证据不足」原因码 → 人话。
 *
 * uncalibrated_family 来自 internal/modelverify/behavior/probe.go，
 * no_calibrated_profile 是历史主动检测写过的同义原因。认不出的码原样返回：
 * 把未知码硬翻成一句可能不对的中文，比露出裸码更糟。
 */
const PROBE_REASON_LABELS: Record<string, string> = {
    uncalibrated_family: '模型家族未标定，这项不参与判定',
    no_calibrated_profile: '没有可比的标定样本',
};

/** 证据键的中文名；认不出的键原样返回。 */
export function evidenceLabel(key: string): string {
    return EVIDENCE_KEY_LABELS[key] ?? key;
}

/** 原因码 → 人话；空值给空串（调用方据此不渲染那一行），认不出的码原样返回。 */
export function auditReasonLabel(reason: unknown): string {
    if (typeof reason !== 'string') return '';
    const value = reason.trim();
    if (value === '') return '';
    return PROBE_REASON_LABELS[value] ?? value;
}

/** 证据值转字：布尔说人话、原因码翻已知的，其余原样（对象走 JSON）。 */
export function auditEvidenceText(key: string, value: unknown): string {
    if (value === null || value === undefined) return '—';
    if (typeof value === 'boolean') return value ? '是' : '否';
    if (typeof value === 'string') {
        return key === 'reason' || key === 'not_applicable_reason' ? auditReasonLabel(value) : value;
    }
    if (typeof value === 'number') return String(value);
    try {
        return JSON.stringify(value);
    } catch {
        return String(value);
    }
}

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

/** 单条原始观测：probe_id + 状态标记，data 可展开逐键看。 */
function ResultRow({
    result,
    family,
    families,
    hasAnomalyFinding,
    hasNotApplicableFinding,
}: {
    result: AuditReportResult;
    family?: string;
    families?: readonly string[];
    hasAnomalyFinding?: boolean;
    hasNotApplicableFinding?: boolean;
}) {
    const t = useTranslations('log.card');
    const [showData, setShowData] = useState(false);
    const dataRows = useMemo(
        () => Object.entries(result.data ?? {}).filter(([, value]) => value !== undefined),
        [result.data]
    );
    const state = auditResultState(result, { family, families, hasAnomalyFinding, hasNotApplicableFinding });
    // 不适用/证据不足时把后端的原因码翻成人话直接摆在行里；认不出的码原样露出。
    const reasonText = auditReasonLabel(result.data?.not_applicable_reason ?? result.data?.reason);

    return (
        <li className="min-w-0">
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5 text-[11px]">
                <span className="min-w-0 break-words font-mono text-foreground [overflow-wrap:anywhere]">
                    {result.probe_id ?? ''}
                </span>
                <span
                    className={cn(
                        'shrink-0 font-medium',
                        state === 'failed' || state === 'flagged'
                            ? 'text-amber-600 dark:text-amber-400'
                            : state === 'ok'
                              ? 'text-emerald-600 dark:text-emerald-400'
                              : 'text-muted-foreground'
                    )}
                >
                    {state === 'failed'
                        ? t('auditReportResultFail')
                        : state === 'skipped'
                          ? t('auditReportResultSkipped')
                          : state === 'insufficient'
                            ? t('auditReportResultInsufficient')
                            : state === 'flagged'
                              ? t('auditReportResultFlagged')
                              : t('auditReportResultOk')}
                </span>
                {dataRows.length > 0 && (
                    <button
                        type="button"
                        onClick={() => setShowData((v) => !v)}
                        aria-expanded={showData}
                        className="shrink-0 text-[11px] text-muted-foreground transition-colors hover:text-foreground"
                    >
                        {showData ? t('auditReportResultDataHide') : t('auditReportResultDataShow')}
                    </button>
                )}
            </div>
            {/* 不适用/证据不足的原因：放在行里，不用展开也能看到为什么。 */}
            {reasonText !== '' && (state === 'skipped' || state === 'insufficient') && (
                <p className="mt-0.5 break-words text-[11px] leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                    {reasonText}
                </p>
            )}
            {/* 探针自身报错用琥珀色：与下面的 errors 块同色系，不读成高危。 */}
            {result.error && (
                <p className="mt-0.5 break-words text-[11px] leading-5 text-amber-700 dark:text-amber-300 [overflow-wrap:anywhere]">
                    {result.error}
                </p>
            )}
            {showData && dataRows.length > 0 && (
                <div className="mt-1 space-y-0.5 pl-2">
                    {dataRows.map(([key, value]) => (
                        <div key={key} className="flex flex-wrap items-baseline gap-x-1.5 text-[11px]">
                            <span className="shrink-0 text-muted-foreground">{evidenceLabel(key)}</span>
                            <span className="min-w-0 break-words font-mono tabular-nums text-foreground [overflow-wrap:anywhere]">
                                {auditEvidenceText(key, value)}
                            </span>
                        </div>
                    ))}
                </div>
            )}
        </li>
    );
}

/** 单条风险项：标题 + 档位/得分 + 建议 + 证据（折叠）。 */
function FindingRow({ finding }: { finding: AuditReportFinding }) {
    const t = useTranslations('log.card');
    const [showEvidence, setShowEvidence] = useState(false);
    const evidenceRows = useMemo(
        () => Object.entries(finding.evidence ?? {}).filter(([, value]) => value !== undefined),
        [finding.evidence]
    );
    const severity = finding.severity?.trim().toLowerCase();
    // not_applicable = 未标定/歧义，只作提示：不给档位色、不显示分数，免得被读成结论。
    const notApplicable = finding.status === 'not_applicable';
    const styleSeverity = notApplicable ? undefined : severity;

    return (
        <li className={cn('rounded-lg border px-2.5 py-2', findingStyle(styleSeverity))}>
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
                <span className="min-w-0 text-xs leading-5 text-foreground">{finding.title ?? finding.probe ?? ''}</span>
                {notApplicable ? (
                    <span className="shrink-0 text-[11px] font-medium text-muted-foreground">
                        {t('auditReportResultSkipped')}
                    </span>
                ) : (
                    severity && (
                        <span className={cn('shrink-0 text-[11px] font-medium uppercase', severityTextStyle(severity))}>
                            {severity}
                        </span>
                    )
                )}
                {typeof finding.score === 'number' && !notApplicable && (
                    <span className="shrink-0 font-mono text-[11px] tabular-nums text-muted-foreground">
                        {t('auditScore')} {finding.score}
                    </span>
                )}
            </div>
            {finding.recommendation && (
                <p className="mt-1 text-[11px] leading-5 text-muted-foreground">{finding.recommendation}</p>
            )}
            {evidenceRows.length > 0 && (
                <div className="mt-1.5">
                    <button
                        type="button"
                        onClick={() => setShowEvidence((v) => !v)}
                        aria-expanded={showEvidence}
                        className="inline-flex items-center gap-1 text-[11px] text-muted-foreground transition-colors hover:text-foreground"
                    >
                        <ChevronDown className={cn('size-3 transition-transform', showEvidence && 'rotate-180')} />
                        {showEvidence ? t('auditReportEvidenceHide') : t('auditReportEvidenceShow')}
                    </button>
                    {showEvidence && (
                        <div className="mt-1 space-y-0.5">
                            {evidenceRows.map(([key, value]) => (
                                <div key={key} className="flex flex-wrap items-baseline gap-x-1.5 text-[11px]">
                                    <span className="shrink-0 text-muted-foreground">{evidenceLabel(key)}</span>
                                    <span className="min-w-0 break-words font-mono tabular-nums text-foreground [overflow-wrap:anywhere]">
                                        {auditEvidenceText(key, value)}
                                    </span>
                                </div>
                            ))}
                        </div>
                    )}
                </div>
            )}
        </li>
    );
}

/**
 * 报告里有没有一样能读的东西。
 *
 * `{}` 或一堆无关键的对象 JSON.parse 也能吞下，结果每个字段都是 undefined：
 * 面板会变成一个只有标题的空壳。那会被读成「检测过，没问题」——正是这一栏
 * 最不该说的谎。空壳与空串、坏 JSON 同样归为「这行没检测过」，整栏不渲染。
 */
function hasReportContent(report: AuditReport): boolean {
    const hasText = (value: unknown): boolean => typeof value === 'string' && value.trim() !== '';
    const plain = report.plain ?? {};
    return (
        hasText(report.verdict) ||
        hasText(plain.headline) ||
        hasText(plain.meaning) ||
        hasText(plain.caveat) ||
        hasText(plain.next_step) ||
        hasText(report.requested_model) ||
        hasText(report.disclaimer) ||
        (report.findings?.length ?? 0) > 0 ||
        (report.results?.length ?? 0) > 0 ||
        (report.errors?.length ?? 0) > 0
    );
}

/**
 * - `defaultOpen`：默认折叠。标题行给「检测明细 + 发现数」，点开才铺内容——
 *   明细很长，默认展开会把下面的请求/响应面板挤走。
 */
export function AuditReportPanel({ report, defaultOpen = false }: { report?: string; defaultOpen?: boolean }) {
    const t = useTranslations('log.card');
    const [expanded, setExpanded] = useState(defaultOpen);
    // 原始观测是证据，条数多、键多，默认折起来，别把请求/响应面板挤走。
    const [showResults, setShowResults] = useState(false);
    // 退役探针（identity/system_prompt/glitch/signature/context_canary/echo_rewrite/tokenizer_*）
    // 已在 parseAuditReport 里过滤掉：这里拿到的就是能展示的那几项，计数与 hasAnomalyFinding 都跟着它走。
    const parsed = useMemo(() => parseAuditReport(report), [report]);

    // 没被检测过（空串）、报告损坏、或对象里没有任何可读字段 → 整栏不渲染。
    // 摆一个空壳会被读成"检测过但没问题"。
    if (!parsed || !hasReportContent(parsed)) return null;

    const plain = parsed.plain ?? {};
    const findings = parsed.findings ?? [];
    const results = parsed.results ?? [];
    const errors = parsed.errors ?? [];
    const verdictText = verdictLabel(parsed.verdict, t);
    const metaParts = [
        parsed.requested_model?.trim() ? `${t('auditModel')} ${parsed.requested_model.trim()}` : '',
        typeof parsed.score === 'number' ? `${t('auditScore')} ${parsed.score}` : '',
    ].filter(Boolean);

    return (
        <div className="min-w-0 rounded-xl border border-border bg-muted/20 px-3.5 py-2.5">
            <button
                type="button"
                onClick={() => setExpanded((v) => !v)}
                aria-expanded={expanded}
                className="flex w-full items-baseline justify-between gap-2 text-left"
            >
                <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                    <span className="text-sm font-medium text-foreground">{t('auditReportTitle')}</span>
                    {verdictText && (
                        <span className="text-[11px] text-muted-foreground">{verdictText}</span>
                    )}
                </span>
                <span className="flex shrink-0 items-center gap-1 text-[11px] text-muted-foreground">
                    {t('auditReportFindingCount', { count: findings.length })}
                    <ChevronDown className={cn('size-3 transition-transform', expanded && 'rotate-180')} />
                </span>
            </button>

            {expanded && (
                <div className="mt-2 space-y-2">
                    {plain.headline && (
                        <p className="text-sm font-semibold leading-5 text-foreground">{plain.headline}</p>
                    )}
                    {plain.meaning && (
                        <p className="text-xs leading-5 text-foreground/90">{plain.meaning}</p>
                    )}
                    {/* caveat 弱化但不藏：它是这套检测的诚实边界。 */}
                    {plain.caveat && (
                        <p className="text-[11px] leading-5 text-muted-foreground">
                            <span className="mr-1 text-muted-foreground/70">{t('auditReportCaveat')}</span>
                            {plain.caveat}
                        </p>
                    )}
                    {plain.next_step && (
                        <p className="text-xs leading-5 text-foreground/80">
                            <span className="mr-1 text-muted-foreground">{t('auditReportNextStep')}</span>
                            {plain.next_step}
                        </p>
                    )}
                    {(metaParts.length > 0 || parsed.family) && (
                        <p className="text-[11px] text-muted-foreground">
                            {[...metaParts, parsed.family?.trim() ?? ''].filter(Boolean).join(' · ')}
                        </p>
                    )}

                    {findings.length > 0 && (
                        <ul className="space-y-2">
                            {findings.map((finding, index) => (
                                <FindingRow key={`${finding.probe ?? 'finding'}-${index}`} finding={finding} />
                            ))}
                        </ul>
                    )}

                    {/* 原始观测：每个探针测出的原始数据，不管有没有问题都列（证据，不是结论）。 */}
                    {results.length > 0 && (
                        <div className="rounded-lg border border-border bg-background/60 px-2.5 py-2">
                            <button
                                type="button"
                                onClick={() => setShowResults((v) => !v)}
                                aria-expanded={showResults}
                                className="flex w-full items-baseline justify-between gap-2 text-left"
                            >
                                <span className="text-[11px] font-medium text-foreground">
                                    {t('auditReportResultsTitle')}
                                </span>
                                <span className="flex shrink-0 items-center gap-1 text-[11px] text-muted-foreground">
                                    {t('auditReportResultCount', { count: results.length })}
                                    <ChevronDown className={cn('size-3 transition-transform', showResults && 'rotate-180')} />
                                </span>
                            </button>
                            {showResults && (
                                <ul className="mt-1.5 space-y-1.5">
                                    {results.map((result, index) => (
                                        <ResultRow
                                            key={`${result.probe_id ?? 'result'}-${index}`}
                                            result={result}
                                            // 家族只能读报告里存下来的元数据，不拿型号别名去猜。
                                            family={parsed.family}
                                            families={parsed.requested_families}
                                            // 后端自己出了计分风险项（且不是不适用提示）才算「测出异常」。
                                            hasAnomalyFinding={(findings ?? []).some(
                                                (f) =>
                                                    f.probe === result.probe_id &&
                                                    (f.score ?? 0) > 0 &&
                                                    f.status !== 'not_applicable'
                                            )}
                                            // 旧报告的「未标定」提示可能只以 Status 存在，没有 data 标记。
                                            hasNotApplicableFinding={(findings ?? []).some(
                                                (f) => f.probe === result.probe_id && f.status === 'not_applicable'
                                            )}
                                        />
                                    ))}
                                </ul>
                            )}
                        </div>
                    )}

                    {/* 探针没跑成不是"对方有问题"，用琥珀色当信息提示，不用红。 */}
                    {errors.length > 0 && (
                        <div className="rounded-lg border border-amber-500/40 bg-amber-500/5 px-2.5 py-2">
                            <p className="text-[11px] font-medium text-amber-700 dark:text-amber-300">
                                {t('auditReportErrorsTitle')}
                            </p>
                            <ul className="mt-1 space-y-0.5">
                                {errors.map((err, index) => (
                                    <li key={`${err.probe ?? 'error'}-${index}`} className="flex flex-wrap items-baseline gap-x-1.5 text-[11px]">
                                        <span className="shrink-0 font-mono text-muted-foreground">{err.probe ?? ''}</span>
                                        <span className="min-w-0 break-words text-foreground/80 [overflow-wrap:anywhere]">
                                            {err.error ?? ''}
                                        </span>
                                    </li>
                                ))}
                            </ul>
                        </div>
                    )}

                    {parsed.disclaimer && (
                        <p className="text-[10px] leading-4 text-muted-foreground/70">{parsed.disclaimer}</p>
                    )}
                </div>
            )}
        </div>
    );
}
