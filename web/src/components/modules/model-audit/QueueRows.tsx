'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronDown, ChevronRight, Hash, Loader2, Square, Trash2, XCircle,
} from 'lucide-react';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { IntentActions, INTENT_ROW } from '../../ui/intent-actions';
import { useAuditJobDetail, type AuditJob, type AuditResult } from '@/api/endpoints/model-audit';
import { hlwyComparabilityLabel, hlwyExecutionLabel, hlwyInFlightNote, hlwyJobBucket, hlwyJobHeadline, hlwyJobLedger, hlwyProgressPercent, hlwySkippedText, isHlwyJob, readHlwyComparison, readStoredReport,
} from './hlwy';
import { verdictStyle, formatTime, formatDuration, jobProgressText, triggerText, spentText } from './queue-model';
import { driftSummary } from './v6';
function batchSummary(job: AuditJob): string {
    const c = job.verdict_counts ?? {};
    const ok = (c.none ?? 0) + (c.low ?? 0);
    const warn = (c.medium ?? 0) + (c.high ?? 0);
    const unknown = c.unknown ?? 0;
    const failed = c.failed ?? 0;
    // 取消不是失败：单列一段，别把用户自己按的取消写成"没测成"。
    const skipped = c.skipped ?? 0;
    const parts: string[] = [];
    if (ok) parts.push(`${ok} 个没问题`);
    if (warn) parts.push(`${warn} 个可疑`);
    if (unknown) parts.push(`${unknown} 个数据不够`);
    if (failed) parts.push(`${failed} 个没测成`);
    if (skipped) parts.push(`${skipped} 个已取消`);
    if (parts.length === 0) return `${job.channel_name} · ${job.total} 个模型`;
    return `${job.channel_name} · ${job.total} 个模型 · ${parts.join('，')}`;
}

export function JobRow({
    job,
    open,
    onToggle,
    onCancel,
    canceling,
    onOpenReport,
    checked = false,
    onCheck,
    confirmingDelete = false,
    onAskDelete,
    onConfirmDelete,
    onCancelDelete,
    deleting = false,
}: {
    job: AuditJob;
    open: boolean;
    onToggle: () => void;
    onCancel: () => void;
    canceling: boolean;
    onOpenReport?: (result: AuditResult) => void;
    checked?: boolean;
    onCheck?: (on: boolean) => void;
    confirmingDelete?: boolean;
    onAskDelete?: () => void;
    onConfirmDelete?: () => void;
    onCancelDelete?: () => void;
    deleting?: boolean;
}) {
    const t = useTranslations('modelAudit');
    const [revealed, setRevealed] = useState(false);
    const active = job.status === 'queued' || job.status === 'running';
    const hlwy = isHlwyJob(job);
    const drift = job.kind === 'drift_check';
    const ds = driftSummary(job);
    // 对照任务的进度是「落定槽位 / 计划上限」，不是「已发起 / 计划上限」，也不是
    // 「几个模型跑完了」：一个模型跑完不等于 100 个样本到齐。用已发起当分子，
    // 最后一个样本还在飞的时候进度条就停在 100%，看起来像跑完了却没有结果。
    const hlwyPct = hlwy ? hlwyProgressPercent(job) : null;
    const pct = hlwy
        ? (hlwyPct ?? 0)
        : job.total > 0
          ? Math.round((job.finished / job.total) * 100)
          : 0;
    const ledger = hlwy ? hlwyJobLedger(job) : '';
    // 还有样本没回：说「正在收尾」，不把它当成 100%。
    const inFlight = hlwy ? hlwyInFlightNote(job) : '';
    const bucket = hlwy ? hlwyJobBucket(job) : null;

    return (
        <div data-slot="region" className={cn('animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] rounded-2xl bg-surface-region motion-reduce:animate-none', INTENT_ROW)}>
            <div className="flex min-w-0 items-center">
            {onCheck && (
                // 复选框自己只有 16px，外面这层 label 才是手机上的 44px 命中区。
                <label className="ml-2 flex min-h-11 min-w-11 shrink-0 cursor-pointer items-center justify-center">
                    <input
                        type="checkbox"
                        aria-label={`选中 ${job.channel_name} #${job.id}`}
                        checked={checked}
                        // 还在跑的不能删：勾不上，免得「删选中的」悄悄跳过它。
                        disabled={active}
                        onChange={(e) => onCheck(e.target.checked)}
                    />
                </label>
            )}
            <button
                type="button"
                onClick={() => { if (!open) setRevealed(true); onToggle(); }}
                className="grid w-full min-w-0 grid-cols-[auto_minmax(0,1fr)] items-center gap-2 p-3 text-left md:flex"
            >
                {open ? <ChevronDown className="size-4 shrink-0" /> : <ChevronRight className="size-4 shrink-0" />}
                <div className="min-w-0 md:flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                        <span className="min-w-0 break-all text-sm font-medium text-card-foreground">{job.channel_name}</span>
                        <span className="rounded bg-raised px-1.5 py-0.5 text-[10px] text-muted-foreground shadow-raised">
                            #{job.id}
                        </span>
                        {drift && <span className="rounded-full bg-muted px-2 py-0.5 text-[10px]">{t('driftPage.mode')}</span>}
                        {hlwy && (
                            <span className="rounded-full bg-primary/10 px-1.5 py-0.5 text-[10px] font-medium text-primary">
                                数字习惯对照
                            </span>
                        )}
                        {active && <Loader2 className="size-3 animate-spin text-primary" />}
                        {!hlwy && !drift && job.preset && (
                            <span className="rounded bg-raised px-1.5 py-0.5 text-[10px] text-muted-foreground shadow-raised">{job.preset}</span>
                        )}
                        <span className="text-[10px] text-muted-foreground">{triggerText(job.trigger ?? '')}</span>
                        {!drift && spentText(job) && <span className="text-[10px] text-muted-foreground">· 花了{spentText(job)}</span>}
                    </div>
                    {/* 副标题经常是真实的模型名 / hlwy 账目：手机整行换行显示全称，
                        不再 truncate 掉后半截。 */}
                    <div className="mt-0.5 break-all text-[11px] text-muted-foreground">
                        {drift
                            ? [ds?.requested_model || job.single_model,
                                ds ? t('driftPage.started', { sent: ds.started_calls, planned: ds.planned_calls }) : t('driftPage.noLedger'),
                                ds && !active && ds.total > 0 ? t('driftPage.score', { passed: ds.passed, total: ds.total }) : '',
                            ].filter(Boolean).join(' · ')
                            : hlwy
                            ? `${job.single_model || '本轮模型'} · ${hlwyJobHeadline(job)}${inFlight ? ` · ${inFlight}` : ''}${ledger ? ` · ${ledger}` : ''}`
                            : active
                              ? jobProgressText(job, t)
                              : job.single_model
                                ? `${job.single_model} · ${job.plain_headline || ''}`
                                : job.total > 1
                                  ? batchSummary(job)
                                  : jobProgressText(job, t)}
                        {' · '}
                        {formatTime(job.report_at || job.created_at)}
                    </div>
                </div>
                {/* 进度是真实信息，手机也不能直接藏：原那一个进度元素在手机改到摘要下面
                    独占一行（col-start-2 占满第二列），md 起回到右侧原来的 96px 栏。
                    全程只有一个进度节点，hlwy-queue 断言的就是它。 */}
                {!drift && job.status !== 'canceled' && (
                    <div className="col-start-2 w-full shrink-0 md:w-24">
                        <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                            <div
                                className={cn(
                                    'h-full rounded-full transition-all',
                                    bucket === 'failed'
                                        ? 'bg-destructive/70'
                                        : bucket === 'stopped' || bucket === 'insufficient'
                                          ? 'bg-amber-500'
                                          : active
                                            ? 'bg-primary'
                                            : 'bg-emerald-500',
                                )}
                                style={{ width: `${pct}%` }}
                            />
                        </div>
                    </div>
                )}
            </button>
            {onAskDelete && !active && (
                <IntentActions>
                    <button
                        type="button"
                        onClick={onAskDelete}
                        disabled={deleting}
                        aria-label={`删除 ${job.channel_name} #${job.id}`}
                        title="删除这条记录"
                        className="mr-2 shrink-0 rounded-lg p-1.5 text-muted-foreground hover:bg-destructive/10 hover:text-destructive disabled:opacity-40"
                    >
                        <Trash2 className="size-3.5" />
                    </button>
                </IntentActions>
            )}
            </div>

            {confirmingDelete && (
                <div role="alertdialog" className="mx-3 mb-2 flex flex-wrap items-center gap-2 rounded-xl bg-destructive/10 px-3 py-2 text-xs text-destructive">
                    <span className="min-w-0 flex-1">删掉这条记录？报告会一起删掉，找不回来。</span>
                    <Button size="sm" variant="destructive" data-compact="true" className="h-7 rounded-lg text-[11px] max-sm:min-h-11" onClick={onConfirmDelete}>
                        删除
                    </Button>
                    <Button size="sm" variant="ghost" data-compact="true" className="h-7 rounded-lg text-[11px] max-sm:min-h-11" onClick={onCancelDelete}>
                        算了
                    </Button>
                </div>
            )}

            {active && (
                <div className="flex justify-end px-3 pb-2">
                    <Button
                        variant="ghost"
                        size="sm"
                        data-compact="true"
                        onClick={onCancel}
                        disabled={canceling}
                        className="h-7 rounded-lg text-[11px] text-muted-foreground hover:text-destructive max-sm:min-h-11"
                    >
                        <Square className="size-3" />
                        {t('queue.cancel')}
                    </Button>
                </div>
            )}
            {open && (
                <div
                    data-slot="reveal-rows"
                    onAnimationEnd={(event) => { if (event.target === event.currentTarget) setRevealed(false); }}
                    className={cn('grid min-w-0 grid-rows-[1fr]', revealed && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none')}
                >
                    <div className={cn('min-h-0 min-w-0', revealed && 'overflow-hidden')}>
                        <JobResults jobID={job.id} drift={drift} hlwy={hlwy} jobStatus={job.status} onOpenReport={onOpenReport} />
                    </div>
                </div>
            )}
        </div>
    );
}

function JobResults({
    jobID, drift,
    hlwy,
    jobStatus,
    onOpenReport,
}: {
    jobID: number;
    drift: boolean;
    hlwy?: boolean;
    jobStatus?: string;
    onOpenReport?: (result: AuditResult) => void;
}) {
    const t = useTranslations('modelAudit');
    const { data, isLoading } = useAuditJobDetail(jobID);

    if (isLoading) {
        return (
            <div className="flex items-center gap-2 px-3 py-3 text-xs text-muted-foreground">
                <Loader2 className="size-3 animate-spin" />
                {t('queue.loading')}
            </div>
        );
    }
    const results = data?.results ?? [];
    if (results.length === 0) {
        return <div className="px-3 py-3 text-xs text-muted-foreground">{t('queue.noResults')}</div>;
    }

    return (
        <div className="space-y-2 px-3 pb-3">
            {results.map((r) => (
                <ResultRow key={r.id} result={r} drift={drift} hlwy={hlwy} jobStatus={jobStatus} onOpenReport={onOpenReport} />
            ))}
        </div>
    );
}

function ResultRow({
    result, drift,
    hlwy,
    jobStatus,
    onOpenReport,
}: {
    result: AuditResult;
    drift: boolean;
    hlwy?: boolean;
    jobStatus?: string;
    onOpenReport?: (result: AuditResult) => void;
}) {
    const t = useTranslations('modelAudit');
    const [expanded, setExpanded] = useState(false);
    if (result.status === 'pending' || result.status === 'running') {
        // 重试中的行仍是 pending，但它和"排在别人后面等着"是两回事：
        // 前者已经花过钱、失败过、正在退避等待。不区分的话，用户看到进度条
        // 好几分钟不动，只会以为卡死了，甚至重复提交一遍（等于再花一次钱）。
        const retrying = result.status === 'pending' && !!result.next_retry_at;
        return (
            <div className="flex animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] items-center gap-2 rounded-xl px-2 py-2 text-xs text-muted-foreground motion-reduce:animate-none">
                <Loader2 className="size-3 shrink-0 animate-spin" />
                <span className="min-w-0 flex-1 break-all font-mono">{result.model}</span>
                <span className="min-w-0 shrink-0 text-right">
                    {retrying
                        ? t('queue.resultRetrying', { attempt: result.attempt ?? 1 })
                        : result.status === 'pending'
                          ? t('queue.resultPending')
                          : // 任务被取消但这一次已经发出去了：说清楚它还在收尾，
                            // 否则用户会以为取消以后还会再扣一次钱。
                            hlwy && jobStatus === 'canceled'
                            ? '任务已停，这一次在收尾'
                            : t('queue.resultRunning')}
                </span>
            </div>
        );
    }
    if (result.status === 'failed' || result.status === 'skipped') {
        // 失败行也可能带着报告：探针真的打出去了、也真的计过费，只是全部没拿到
        // 有效响应。后端现在会把这份"每条探针为什么失败"的结构化结果一起存下来，
        // 所以这里要留一个入口——只显示一句"失败"等于把排错线索扔掉。
        const hasReport = (result.report ?? '').trim() !== '';
        return (
            <div className="animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] rounded-xl px-2 py-2 text-xs motion-reduce:animate-none">
                <div className="flex items-center gap-2">
                    <XCircle className="size-3 shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1 break-all font-mono">{result.model}</span>
                    <span className="shrink-0 text-muted-foreground">
                        {hlwy
                            ? result.status === 'skipped'
                                ? // 被跳过的行不一定没开始：取消时已经发出去的那一次
                                  // 也标成 skipped，但它花过钱、也有部分结果。
                                  hlwySkippedText(result.report)
                                : '失败'
                            : result.status === 'skipped'
                              ? t('queue.resultSkipped')
                              : t('queue.resultFailed')}
                    </span>
                </div>
                {result.error_msg && (
                    <p className="mt-1 break-all pl-5 text-[11px] leading-4 text-muted-foreground">{result.error_msg}</p>
                )}
                {hasReport && onOpenReport && (
                    <button
                        type="button"
                        onClick={() => onOpenReport(result)}
                        className="mt-1 inline-flex min-h-11 items-center pl-5 text-[11px] font-medium text-primary underline-offset-2 hover:underline md:min-h-6"
                    >
                        {hlwy ? '看已采到的部分' : t('queue.failureDetail')}
                    </button>
                )}
            </div>
        );
    }

    if (drift) {
        return <div className="flex min-w-0 items-center gap-2 px-2 py-2 text-xs">
            <span className="min-w-0 flex-1 break-all">{result.model} · {t('driftPage.mode')}</span>
            {onOpenReport && <button type="button" className="min-h-11 text-primary md:min-h-6"
                onClick={() => onOpenReport(result)}>{t('queue.openReport')}</button>}
        </div>;
    }
    // 基准对照的完成行：没有风险档位，也不该套用「证据不足」那套标题。
    // 状态、相似度、采样账目从报告里读，读不出来就说读不出来。
    if (hlwy) {
        const read = readStoredReport(result.report || '');
        const view = read.ok ? readHlwyComparison(read.view) : null;
        const headline = view
            ? hlwyExecutionLabel(view.execution)
            : result.status === 'done'
              ? '对照完成（细节读不出）'
              : '结果未完成';
        // 计划数是上限：写「最多 N 次调用」，不把它读成「一定有 100 个有效样本」。
        const ledger = view?.counts
            ? `最多 ${view.counts.planned_calls} 次调用 · 有效 ${view.counts.valid} · 未确认 ${view.counts.unresolved}`
            : '';
        const scoreText = view && view.hasScore && view.chosen?.percent ? view.chosen.percent : '';
        return (
            <div className="animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] rounded-xl px-2 py-2 motion-reduce:animate-none">
                <div className="flex w-full min-w-0 items-center gap-2">
                    <button
                        type="button"
                        onClick={() => setExpanded(!expanded)}
                        className="flex min-w-0 flex-1 items-center gap-2 text-left"
                    >
                        <span className="flex size-5 shrink-0 items-center justify-center rounded-full bg-muted">
                            <Hash className="size-3 text-muted-foreground" />
                        </span>
                        <span className="min-w-0 flex-1 break-all font-mono text-xs text-card-foreground">{result.model}</span>
                        <span className="min-w-0 shrink-0 text-[11px] font-medium text-muted-foreground">{headline}</span>
                        {expanded ? <ChevronDown className="size-3 shrink-0" /> : <ChevronRight className="size-3 shrink-0" />}
                    </button>
                    {onOpenReport && (
                        <button
                            type="button"
                        onClick={() => onOpenReport(result)}
                            className="shrink-0 text-[11px] text-muted-foreground underline-offset-2 hover:underline"
                            title="查看完整对照报告"
                        >
                            {t('queue.openReport')}
                        </button>
                    )}
                </div>
                {expanded && (
                    <div className="mt-2 min-w-0 space-y-1 break-all pt-2 pl-7 text-[11px] leading-5">
                        {scoreText && <p className="text-card-foreground">与主对照的数字分布相似度 {scoreText}</p>}
                        {ledger && <p className="text-muted-foreground">采样账目：{ledger}</p>}
                        {view && <p className="text-muted-foreground">{hlwyComparabilityLabel(view.comparability)}</p>}
                        {!read.ok && <p className="text-muted-foreground">{read.error}</p>}
                        {view?.problem && <p className="text-muted-foreground">报告只能部分读取：{view.problem}</p>}
                        <p className="text-muted-foreground/70">时长 {formatDuration(result.duration_ms) || '-'}</p>
                    </div>
                )}
            </div>
        );
    }

    // 已完成：解析报告拿人话结论。报告是后端存的 JSON 原文。
    let plain: { headline: string; meaning: string; caveat: string; next_step: string } | undefined;
    let family = '';
    try {
        const report = JSON.parse(result.report || '{}') as {
            plain?: { headline: string; meaning: string; caveat: string; next_step: string };
            family?: string;
        };
        plain = report.plain;
        family = report.family ?? '';
    } catch {
        plain = undefined;
    }
    const style = verdictStyle(result.verdict);
    const Icon = style.icon;

    return (
            <div className="animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] rounded-xl px-2 py-2 motion-reduce:animate-none">
                <div className="flex w-full min-w-0 items-center gap-2">
                <button
                    type="button"
                        onClick={() => setExpanded(!expanded)}
                        className="flex min-w-0 flex-1 items-center gap-2 text-left max-sm:flex-wrap"
                >
                    <span className={cn('flex size-5 shrink-0 items-center justify-center rounded-full', style.ring)}>
                        <Icon className={cn('size-3', style.tone)} />
                    </span>
                        <span className="min-w-0 flex-1 break-all font-mono text-xs text-card-foreground">{result.model}</span>
                    {family && (
                        <span className="max-w-[40%] shrink-0 truncate rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                            {family}
                        </span>
                    )}
                    <span className={cn('min-w-0 max-w-[45%] shrink break-words text-right text-[11px] font-medium max-sm:order-last max-sm:max-w-full max-sm:basis-full max-sm:text-left', style.tone)}>
                        {plain?.headline ?? result.verdict}
                    </span>
                        {expanded ? <ChevronDown className="size-3 shrink-0" /> : <ChevronRight className="size-3 shrink-0" />}
                </button>
                {/* 展开只是摘要；要看完整报告（每条探针的明细、可导出 JSON）走这里。
                    报告存在结果行的 report 字段里，不受日志保留期影响。 */}
                {onOpenReport && (
                    <button
                        type="button"
                        onClick={() => onOpenReport(result)}
                            className="shrink-0 text-[11px] text-muted-foreground underline-offset-2 hover:underline"
                        title="查看完整报告"
                    >
                        {t('queue.openReport')}
                    </button>
                )}
            </div>

            {expanded && plain && (
                <div className="mt-2 min-w-0 space-y-1.5 break-words pt-2 pl-7 text-[11px] leading-5">
                    <p className="text-card-foreground">{plain.meaning}</p>
                    {/* caveat 必须原样展示：它说明这个结论不能证明什么，家族差异就在这里。 */}
                    <p className="text-muted-foreground">
                        <span className="font-medium">{t('queue.caveatLabel')}</span>
                        {plain.caveat}
                    </p>
                    <p className="text-muted-foreground">
                        <span className="font-medium">{t('queue.nextStepLabel')}</span>
                        {plain.next_step}
                    </p>
                    <p className="text-muted-foreground/70">
                        {t('queue.meta', {
                            score: result.score,
                            duration: formatDuration(result.duration_ms) || '-',
                        })}
                    </p>
                </div>
            )}
        </div>
    );
}
