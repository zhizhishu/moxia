import { useMemo, useState } from 'react';
import { ChevronDown } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import { evidenceKeyLabel as evidenceLabel, probeReasonLabel as auditReasonLabel, evidenceValueText as auditEvidenceText,
} from '../../../lib/audit-labels';
export { evidenceLabel, auditReasonLabel, auditEvidenceText };

import { parseAuditReport, type AuditReport, type AuditReportFinding, type AuditReportProbeError, type AuditReportPlain, type AuditReportResult,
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
            // 中性项不再自成一框：外框由 FindingRow 用发丝行分隔（同一份证据列表里只给
            // 需要强调的档位留彩色框，避免框套框）。
            return '';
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
import { auditResultState } from './audit-result-state';
export { auditResultState } from './audit-result-state';
export type { AuditResultState, AuditResultOpts } from './audit-result-state';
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
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 text-[11px]">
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
                <p className="mt-1 break-words text-[11px] leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                    {reasonText}
                </p>
            )}
            {/* 探针自身报错用琥珀色：与下面的 errors 块同色系，不读成高危。 */}
            {result.error && (
                <p className="mt-1 break-words text-[11px] leading-5 text-amber-700 dark:text-amber-300 [overflow-wrap:anywhere]">
                    {result.error}
                </p>
            )}
            {showData && dataRows.length > 0 && (
                <div className="mt-2 space-y-1 pl-2">
                    {dataRows.map(([key, value]) => (
                        <div key={key} className="flex flex-wrap items-baseline gap-x-2 text-[11px]">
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
        <li className={cn(
            findingStyle(styleSeverity) ? 'rounded-lg border px-3 py-2' : 'border-t border-hairline pt-3 first:border-t-0 first:pt-0',
            findingStyle(styleSeverity),
        )}>
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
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
                <div className="mt-2">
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
                        <div className="mt-1 space-y-1">
                            {evidenceRows.map(([key, value]) => (
                        <div key={key} className="flex flex-wrap items-baseline gap-x-2 text-[11px]">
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
        <div className="min-w-0 rounded-2xl bg-surface-region p-4" data-slot="region">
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
                        <div className="border-t border-hairline pt-3">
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
                                <ul className="mt-2 space-y-2">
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
                        <div className="rounded-lg border border-amber-500/40 bg-amber-500/5 px-3 py-2">
                            <p className="text-[11px] font-medium text-amber-700 dark:text-amber-300">
                                {t('auditReportErrorsTitle')}
                            </p>
                            <ul className="mt-1 space-y-1">
                                {errors.map((err, index) => (
                                    <li key={`${err.probe ?? 'error'}-${index}`} className="flex flex-wrap items-baseline gap-x-2 text-[11px]">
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
