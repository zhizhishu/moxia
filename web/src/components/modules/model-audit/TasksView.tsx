'use client';

import { useTranslations } from 'next-intl';
import { Loader2, Square } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { auditJobPhase, hlwyControl, recordedHlwyIdentity } from './audit-summary-meta';
import { cn } from '@/lib/utils';
import { NumberTicker } from '../../ui/number-ticker';
import { useAuditJobs, useCancelAuditJob, usePauseHlwyJob, useResumeHlwyJob, type AuditJob, type AuditResult } from '@/api/endpoints/model-audit';
import { ModelAuditQueue, cancelFailureOptions } from './Queue';
import { hlwyControlFailureOptions } from './Queue';
import { isHlwyJob } from './hlwy';
import { driftSummary, queueOrder, taskBlocks, type BlockState } from './v6';

/**
 * 「任务」页：上面是进行中的任务卡片（总进度、每一项一个小方块、取消），
 * 下面是记录表（筛选、看报告、单条删、勾选批量删、清空已完成）。
 *
 * 进度只读后端：多探针任务的小方块来自 worker 在内存里记的实时进度（job.live），
 * 对照任务看采样账目（hlwy_summary）。读不到就写「等待」，不自己编百分比。
 */

const BLOCK_STYLE: Record<BlockState, string> = {
    done: 'bg-primary/10 text-foreground',
    running: 'bg-primary/10 ring-1 ring-primary/40 text-foreground',
    waiting: 'bg-muted/60 text-muted-foreground',
    failed: 'bg-destructive/10 text-destructive',
};

function clock(iso?: string): string {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false });
}

function jobTitle(job: AuditJob): string {
    const model = job.live?.model || job.single_model || (job.total > 1 ? `${job.total} 个模型` : '');
    return [job.channel_name || '渠道', model].filter(Boolean).join(' · ');
}

function jobRequests(job: AuditJob): { sent: number; planned: number } | null {
    if (isHlwyJob(job)) {
        const counts = job.hlwy_summary?.counts;
        return counts ? { sent: counts.started_slots, planned: counts.planned_calls } : null;
    }
    if (typeof job.planned_requests === 'number' && job.planned_requests > 0) {
        return { sent: job.sent_requests ?? 0, planned: job.planned_requests };
    }
    return null;
}

function RunningCard({
    job,
    position,
    onCancel,
    canceling,
}: {
    job: AuditJob;
    position: number;
    onCancel: () => void;
    canceling: boolean;
}) {
    const t = useTranslations('modelAudit.wave1');
    const pause = usePauseHlwyJob();
    const resume = useResumeHlwyJob();
    const hlwy = isHlwyJob(job);
    const drift = job.kind === 'drift_check';
    const driftT = useTranslations('modelAudit.driftPage');
    const driftLedger = driftSummary(job);
    const phase = auditJobPhase(job.status);
    const control = hlwy ? hlwyControl(job.status) : null;
    const busy = pause.isPending || resume.isPending || canceling;
    const changeState = () => {
        if (busy || !control) return;
        const opts = typeof hlwyControlFailureOptions === 'function' ? hlwyControlFailureOptions(t('controlFailed')) : undefined;
        if (control === 'pause') pause.mutate(job.id, opts);
        else resume.mutate(job.id, opts);
    };
    const summary = job.hlwy_summary;
    const counts = summary?.counts;
    const identity = recordedHlwyIdentity(summary);
    const blocks = hlwy || drift ? [] : taskBlocks(job);
    const req = jobRequests(job);
    const pct = drift ? null : hlwy && (!counts || !counts.planned_calls) ? null : req && req.planned > 0
        ? Math.min(100, Math.round((req.sent / req.planned) * 100))
        : job.total > 0 ? Math.round((job.finished / job.total) * 100) : 0;
    const queued = position > 0;
    const preset = drift ? driftT('mode') : isHlwyJob(job) ? '数字习惯' : job.preset;
    return (
        <section className="animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] rounded-3xl border border-border bg-card p-4 motion-reduce:animate-none sm:p-5">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                {(phase === 'running' || phase === 'pausing') && <Loader2 className="size-4 shrink-0 animate-spin text-primary" />}
                {/* 标题常是真实模型名：换行显示全称，不截断。 */}
                <h4 className="min-w-0 break-all text-sm font-semibold">{jobTitle(job)}</h4>
                <span className="min-w-0 break-words text-xs text-muted-foreground">
                    {[preset, queued ? `${clock(job.created_at)} 排队` : phase === 'paused' || phase === 'pausing' ? t(phase) : `${clock(job.started_at || job.created_at)} 开始`, job.trigger === 'schedule' ? '定时' : '手动']
                        .filter(Boolean)
                        .join(' · ')}
                </span>
                <span className="ml-auto min-w-0 break-words text-xs text-muted-foreground">
                    {queued
                        ? `最近队列第 ${position}`
                        : (
                              <>
                                  {req && !hlwy && !drift ? <NumberTicker value={`${req.sent} / ${req.planned} 次`} /> : null}
                                  {req && !hlwy && !drift && job.total > 1 ? ' · ' : null}
                                  {job.total > 1 ? <NumberTicker value={`第 ${Math.min(job.finished + 1, job.total)} / ${job.total} 个模型`} /> : null}
                              </>
                          )}
                </span>
                {control && (
                    <Button type="button" variant="outline" size="sm" className="min-h-11 min-w-11 rounded-xl"
                        onClick={changeState} disabled={busy}>
                        {t(control)}
                    </Button>
                )}
                <Button
                    variant="outline"
                    size="sm"
                    data-compact="true"
                    className="min-h-11 min-w-11 rounded-xl text-xs"
                    onClick={onCancel}
                    disabled={busy || phase === 'pausing'}
                >
                    <Square className="size-3" />
                    取消
                </Button>
            </div>
            {drift && <p className="mt-2 text-xs tabular-nums text-muted-foreground">{driftLedger
                ? driftT('started', { sent: driftLedger.started_calls, planned: driftLedger.planned_calls }) : driftT('noLedger')}</p>}
            {hlwy && (
                <div className="mt-3 space-y-2 rounded-xl bg-muted/50 p-3">
                    <dl className="grid min-w-0 gap-2 text-xs sm:grid-cols-3">
                        {([
                            ['requestModel', job.single_model],
                            ['mappedModel', identity.upstream],
                            ['chosenBaseline', identity.baseline],
                        ] as const).map(([label, value]) => (
                            <div key={label} className="min-w-0">
                                <dt className="text-muted-foreground">{t(label)}</dt>
                                <dd className="mt-1 break-all font-medium">{value || t('notRecorded')}</dd>
                            </div>
                        ))}
                    </dl>
                    <p className="text-xs tabular-nums">{counts
                        ? t('sampleProgress', { valid: counts.valid, started: counts.started_slots, planned: counts.planned_calls })
                        : t('noProgress')}</p>
                </div>
            )}
            {pct !== null && <div className="mt-3 h-1.5 overflow-hidden rounded-full bg-muted" role="progressbar" aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100}>
                <div className="h-full rounded-full bg-primary transition-all" style={{ width: `${pct}%` }} />
            </div>}
            {blocks.length > 0 && (
                <div className="mt-3 grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-2 [&>*]:min-w-0 [&>*]:md:col-span-2 [&>*]:lg:col-span-3">
                    {blocks.map((block) => (
                        <div key={block.id} className={cn('min-w-0 rounded-xl px-3 py-2', BLOCK_STYLE[block.state])}>
                            <p className="break-all text-xs font-semibold">{block.label}</p>
                            <p className="mt-0.5 break-all text-[11px] tabular-nums opacity-80">{block.detail}</p>
                        </div>
                    ))}
                </div>
            )}
        </section>
    );
}

export function TasksView({
    onOpenReport,
    focusJobId = null,
}: {
    onOpenReport?: (result: AuditResult) => void;
    focusJobId?: number | null;
}) {
    const t = useTranslations('modelAudit.wave1');
    const { data: jobs, isError } = useAuditJobs(50);
    const cancelJob = useCancelAuditJob();
    const running = queueOrder(jobs ?? []);
    return (
        // 手机：本页按钮（取消等主要操作）统一 44px 命中区，桌面密度不变。
        <div className="min-w-0 space-y-4 max-sm:[&_button]:min-h-11">
            <div className="flex flex-wrap items-baseline justify-between gap-2 px-1">
                <h3 className="text-base font-semibold">{t('recentTasks')}{jobs && !isError ? <> · <NumberTicker value={running.length} /></> : null}</h3>
                <p className="min-w-0 break-words text-xs text-muted-foreground">后台在跑，关掉页面不影响；跑完到下面「记录」里看报告。</p>
            </div>
            {isError || !jobs ? <p role="status" className="p-4 text-sm text-muted-foreground">{t('taskUnknown')}</p> : running.length === 0 ? (
                <div data-slot="region" className="rounded-2xl bg-surface-region p-6 text-center text-sm text-muted-foreground">
                    {t('noRecentTasks')}
                </div>
            ) : (
                <div data-slot="reveal-rows" className="space-y-4">
                    {running.map(({ job, position }) => (
                        <RunningCard
                            key={job.id}
                            job={job}
                            position={position}
                            onCancel={() => cancelJob.mutate(job.id, cancelFailureOptions())}
                            canceling={cancelJob.isPending && cancelJob.variables === job.id}
                        />
                    ))}
                </div>
            )}
            <ModelAuditQueue key={focusJobId ?? 'all'} onOpenReport={onOpenReport} hideActive focusJobId={focusJobId} />
        </div>
    );
}
