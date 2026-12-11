'use client';

import { useState } from 'react';
import { useLocale } from 'next-intl';
import { AlertTriangle, Ban, Check, CheckCircle2, Clock3, Database, Loader2, Minus, RefreshCw, XCircle } from 'lucide-react';
import { type MigrationJob, type MigrationSummary, useMigrationJob, useMigrationJobs } from '@/api/endpoints/migration';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Progress } from '@/components/ui/progress';
import { cn } from '@/lib/utils';
import { NumberTicker } from '../../ui/number-ticker';
import { localizeMigrationMessage, normalizeMigrationLocale, type MigrationLocale } from './localize';

const STAGES = [
    { id: 'scan_users', label: '扫描用户' },
    { id: 'scan_logs', label: '扫描日志' },
    { id: 'dry_run', label: '试运行报告' },
    { id: 'import', label: '正式导入' },
    { id: 'complete', label: '完成' },
] as const;

type StageState = 'done' | 'current' | 'pending' | 'skipped' | 'failed' | 'canceled' | 'unknown';

const stageStateLabels: Record<StageState, string> = {
    done: '已完成',
    current: '进行中',
    pending: '未开始',
    skipped: '跳过',
    failed: '失败',
    canceled: '已取消',
    unknown: '—',
};

// 节点圆盘的底色/前景色；文案色只有三种：进行中与已完成用主色，失败用 destructive，其余静音。
const stageNodeTone: Record<StageState, string> = {
    done: 'bg-primary text-primary-foreground',
    current: 'bg-primary/15 text-primary ring-2 ring-primary/40',
    pending: 'bg-muted text-muted-foreground',
    skipped: 'bg-muted text-muted-foreground/70',
    failed: 'bg-destructive/15 text-destructive',
    canceled: 'bg-muted text-muted-foreground',
    unknown: 'bg-muted text-muted-foreground',
};

const stageTextTone: Record<StageState, string> = {
    done: 'text-primary',
    current: 'text-primary',
    pending: 'text-muted-foreground',
    skipped: 'text-muted-foreground',
    failed: 'text-destructive',
    canceled: 'text-muted-foreground',
    unknown: 'text-muted-foreground',
};

const statusLabels: Record<MigrationJob['status'], string> = {
    queued: '排队中',
    running: '运行中',
    succeeded: '已完成',
    failed: '失败',
    canceled: '已取消',
};

function isActive(job?: MigrationJob | null) {
    return job?.status === 'queued' || job?.status === 'running';
}

// 后台的 summary.dry_run 是“是否试运行”的权威事实；旧记录没有 summary 时才回退到请求里的 apply。
function isDryRunJob(job: MigrationJob) {
    const dryRun = job.summary?.dry_run;
    return typeof dryRun === 'boolean' ? dryRun : !job.apply;
}

// 后台 newapi 只推进真实跑过的阶段：试运行报 scan_users → scan_logs → dry_run → complete，
// 正式导入报 scan_users → scan_logs → import → complete；而 fail()/cancel() 会把 stage 改写成
// complete、percent 置 100，所以失败/取消的快照不再记录“停在哪一步”，只能标到完成节点。
function stageStates(job?: MigrationJob | null): StageState[] {
    if (!job) return STAGES.map((): StageState => 'pending');
    const dryRun = isDryRunJob(job);
    const reached = STAGES.findIndex((stage) => stage.id === job.stage);
    return STAGES.map((stage, index): StageState => {
        if (stage.id === (dryRun ? 'import' : 'dry_run')) return 'skipped';
        if (job.status === 'succeeded') return 'done';
        if (job.status === 'failed' || job.status === 'canceled') return stage.id === 'complete' ? job.status : 'unknown';
        if (index < reached) return 'done';
        if (index === reached) return 'current';
        return 'pending';
    });
}

function formatDate(value?: string) {
    if (!value) return '-';
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return value;
    return date.toLocaleString();
}

function formatNumber(value?: number) {
    return new Intl.NumberFormat().format(value ?? 0);
}

function formatCost(value?: number) {
    return (value ?? 0).toFixed(6).replace(/\.?0+$/, '') || '0';
}

// 纯数字与千分位交给 NumberTicker 逐位滚入；“关闭 / 已回灌 / 500,000 (New API)”这类带文字的保持原文。
function tickValue(value: string | number) {
    const text = String(value);
    return /^[-\d.,\s]+$/.test(text) ? <NumberTicker value={text} /> : text;
}

function StatusBadge({ job }: { job?: MigrationJob | null }) {
    // data-state-label 让文案在状态切换时重挂载并重播淡入，而不是原地换字。
    if (!job) return <Badge variant="outline"><span key="未开始" data-state-label="">未开始</span></Badge>;
    if (job.status === 'queued') return <Badge variant="outline"><Clock3 className="size-3" /><span key="排队中" data-state-label="">排队中</span></Badge>;
    if (job.status === 'succeeded') {
        return <Badge variant="secondary" className="border-transparent bg-primary/15 text-primary"><CheckCircle2 className="size-3" /><span key="已完成" data-state-label="">已完成</span></Badge>;
    }
    if (job.status === 'failed') {
        return <Badge variant="destructive"><XCircle className="size-3" /><span key="失败" data-state-label="">失败</span></Badge>;
    }
    if (job.status === 'canceled') {
        return <Badge variant="outline"><Ban className="size-3" /><span key="已取消" data-state-label="">已取消</span></Badge>;
    }
    return <Badge variant="outline"><Loader2 className="size-3 animate-spin" /><span key="运行中" data-state-label="">运行中</span></Badge>;
}

function StageTimeline({ job }: { job?: MigrationJob | null }) {
    const states = stageStates(job);
    return (
        // 手机是一列竖排轨道，md 以上是 5 等分一行：连接线两端都按圆盘圆心算，所以 ol 在 md 不能留列间距。
        <ol aria-label="迁移阶段" data-slot="reveal-rows" className="grid min-w-0 grid-cols-1 md:grid-cols-5">
            {STAGES.map((stage, index) => {
                const state = states[index];
                const rail = state === 'done' ? 'bg-primary/50' : 'bg-border';
                return (
                    <li key={stage.id} aria-current={state === 'current' ? 'step' : undefined}
                        style={{ animationDelay: `${index * 40}ms` }}
                        className="relative grid min-w-0 grid-cols-[2rem_minmax(0,1fr)_auto] items-center gap-x-3 py-2 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none md:flex md:flex-col md:items-center md:gap-2 md:px-2 md:py-0 md:text-center">
                        {index < STAGES.length - 1 && (
                            <span aria-hidden="true" className={cn('absolute left-4 top-[calc(50%+1rem)] bottom-[calc(-50%+1rem)] w-0.5 -translate-x-1/2 rounded-full transition-colors duration-300 md:hidden', rail)} />
                        )}
                        {index < STAGES.length - 1 && (
                            <span aria-hidden="true" className={cn('absolute left-[calc(50%+1rem)] right-[calc(-50%+1rem)] top-4 hidden h-0.5 -translate-y-1/2 rounded-full transition-colors duration-300 md:block', rail)} />
                        )}
                        <span className={cn('grid size-8 shrink-0 place-items-center rounded-full text-xs font-semibold tabular-nums transition-colors duration-300', stageNodeTone[state])}>
                            {state === 'done' ? <Check className="size-4" aria-hidden="true" />
                                : state === 'current' ? <Loader2 className="size-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
                                    : state === 'skipped' ? <Minus className="size-4" aria-hidden="true" />
                                        : state === 'failed' ? <XCircle className="size-4" aria-hidden="true" />
                                            : state === 'canceled' ? <Ban className="size-4" aria-hidden="true" />
                                                : index + 1}
                        </span>
                        <span className="min-w-0 break-words text-sm font-medium leading-tight">{stage.label}</span>
                        <span className={cn('justify-self-end text-xs md:justify-self-auto', stageTextTone[state])}>{stageStateLabels[state]}</span>
                    </li>
                );
            })}
        </ol>
    );
}

function ReportSummary({ summary, locale }: { summary?: MigrationSummary; locale: MigrationLocale }) {
    if (!summary) {
        return (
            <div data-slot="region" className="rounded-2xl bg-surface-region px-4 py-8 text-center text-sm text-muted-foreground">
                后台尚未生成报告。任务完成后，这里会显示后台记录的用户、余额和用量。
            </div>
        );
    }

    const metrics: Array<{ label: string; value: string | number; tone?: 'good' | 'warn' }> = [
        { label: '源用户', value: formatNumber(summary.source_users) },
        { label: '活跃用户', value: formatNumber(summary.active_users), tone: 'good' },
        { label: '跳过注册机', value: formatNumber(summary.inactive_users_skipped), tone: 'warn' },
        { label: '额度单位', value: `${formatNumber(summary.quota_per_unit)} (${summary.source_reference})` },
        { label: '将创建用户', value: formatNumber(summary.users_created) },
        { label: '合并用户', value: formatNumber(summary.users_merged) },
        { label: '冲突跳过', value: formatNumber(summary.users_skipped_conflict) },
        { label: '重命名用户', value: formatNumber(summary.users_renamed) },
        { label: '旧密钥导入', value: summary.included_api_keys ? formatNumber(summary.api_keys_created) : '关闭' },
        { label: '详细日志导入', value: summary.included_logs ? formatNumber(summary.logs_created) : '关闭' },
    ];

    return (
        <div className="grid gap-4">
            <div data-slot="reveal-rows" className="grid min-w-0 grid-cols-2 gap-2 sm:gap-4 lg:grid-cols-5">
                {metrics.map((metric, index) => (
                    <div key={metric.label} data-slot="region" style={{ animationDelay: `${index * 30}ms` }}
                        className="min-w-0 rounded-2xl bg-surface-region px-4 py-3 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none">
                        <div className="text-xs text-muted-foreground">{metric.label}</div>
                        <div className={cn('mt-1 break-words text-lg font-semibold tracking-tight md:text-xl [overflow-wrap:anywhere]',
                            metric.tone === 'good' && 'text-primary',
                            metric.tone === 'warn' && 'text-amber-700 dark:text-amber-300')}>
                            {tickValue(metric.value)}
                        </div>
                    </div>
                ))}
            </div>

            <div data-slot="region" className="grid min-w-0 grid-cols-3 rounded-2xl bg-surface-region">
                <div data-slot="kpi-cell" className="relative min-w-0 px-4 py-3">
                    <div className="text-xs text-muted-foreground">导入余额</div>
                    <div className="mt-1 break-words text-base font-semibold tracking-tight md:text-xl [overflow-wrap:anywhere]">{tickValue(formatCost(summary.imported_balance))}</div>
                </div>
                <div data-slot="kpi-cell" className="relative min-w-0 px-4 py-3">
                    <div className="text-xs text-muted-foreground">历史已用额度</div>
                    <div className="mt-1 break-words text-base font-semibold tracking-tight md:text-xl [overflow-wrap:anywhere]">{tickValue(formatCost(summary.imported_used_quota))}</div>
                </div>
                <div data-slot="kpi-cell" className="relative min-w-0 px-4 py-3">
                    <div className="text-xs text-muted-foreground">实时统计回灌</div>
                    <div className="mt-1 break-words text-base font-semibold tracking-tight md:text-xl [overflow-wrap:anywhere]">{tickValue(summary.stats_updated ? '已回灌' : '不回灌')}</div>
                </div>
            </div>

            {summary.warnings?.length ? (
                <div className="rounded-2xl border border-amber-500/30 bg-amber-500/5 p-4 text-sm text-amber-800 dark:text-amber-200">
                    <div className="mb-2 flex items-center gap-2 font-medium">
                        <AlertTriangle className="size-4" />
                        迁移提示
                    </div>
                    <ul className="grid gap-1">
                        {summary.warnings.map((warning) => <li key={warning}>- {localizeMigrationMessage(warning, locale)}</li>)}
                    </ul>
                </div>
            ) : null}
        </div>
    );
}

export function Migration() {
    const localeTag = useLocale();
    const locale = normalizeMigrationLocale(localeTag);
    const [activeJobID, setActiveJobID] = useState<string>();
    const jobsQuery = useMigrationJobs();
    const selectedID = activeJobID ?? jobsQuery.data?.[0]?.id;
    const activeFromList = jobsQuery.data?.find((job) => job.id === selectedID);
    const activeJobQuery = useMigrationJob(selectedID, isActive(activeFromList));
    const activeJob = activeJobQuery.data ?? activeFromList ?? null;
    const refreshing = jobsQuery.isFetching || activeJobQuery.isFetching;
    const failedToRead = jobsQuery.isError || activeJobQuery.isError;
    const refresh = () => {
        void jobsQuery.refetch();
        if (selectedID) void activeJobQuery.refetch();
    };

    return (
        <PageWrapper className="h-full min-h-0 overflow-y-auto overscroll-contain space-y-6 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4 rounded-t-3xl">
            <section data-slot="surface" className="flex min-w-0 flex-wrap items-start justify-between gap-3 rounded-3xl border border-border bg-card p-4 sm:p-6">
                <div className="min-w-0 flex-1">
                    <h3 className="flex items-center gap-2 text-base font-semibold"><Database className="size-5 shrink-0" />迁移结果</h3>
                </div>
                <Button type="button" variant="outline" onClick={refresh} disabled={refreshing}
                    aria-busy={refreshing} className="h-11 min-w-11 shrink-0 rounded-xl">
                    <RefreshCw className={cn('size-4', refreshing && 'animate-spin')} />刷新结果
                </Button>
            </section>
            {failedToRead && (
                <div role="alert" className="rounded-2xl border border-destructive/30 bg-destructive/5 p-4 text-sm text-destructive">
                    读取后台迁移结果失败。已加载的记录保留显示，可通过「刷新结果」重新读取；不会重新执行任务。
                </div>
            )}
            <section data-slot="surface" aria-label="后台迁移任务状态" className="min-w-0 space-y-6 rounded-3xl border border-border bg-card p-4 sm:p-6">
                <div className="flex min-w-0 flex-wrap items-center justify-between gap-3">
                    <div className="min-w-0">
                        <h3 className="text-base font-semibold">后台任务</h3>
                        <p className="mt-1 break-all text-xs text-muted-foreground">
                            {activeJob ? `${activeJob.id} · ${isDryRunJob(activeJob) ? '试运行' : '正式导入'}` : jobsQuery.isLoading ? '读取中…' : '暂无任务'}
                        </p>
                    </div>
                    <StatusBadge job={activeJob} />
                </div>
                <div className="min-w-0 space-y-4">
                    <div className="flex min-w-0 items-end justify-between gap-4" aria-live="polite">
                        <p className="min-w-0 flex-1 break-words text-sm text-muted-foreground [overflow-wrap:anywhere]">
                            {activeJob?.message ? localizeMigrationMessage(activeJob.message, locale) : '等待后台任务结果'}
                        </p>
                        <span className="shrink-0 text-2xl font-semibold tracking-tight"><NumberTicker value={`${activeJob?.percent ?? 0}%`} /></span>
                    </div>
                    <Progress value={activeJob?.percent ?? 0} className={cn(
                        'h-2 [&>[data-slot=progress-indicator]]:duration-500 [&>[data-slot=progress-indicator]]:ease-soft',
                        activeJob?.status === 'failed' && '[&>[data-slot=progress-indicator]]:bg-destructive',
                        activeJob?.status === 'canceled' && '[&>[data-slot=progress-indicator]]:bg-muted-foreground/40'
                    )} />
                    <StageTimeline job={activeJob} />
                    {activeJob?.error && (
                        <div role="status" className="break-words rounded-2xl border border-destructive/30 bg-destructive/5 p-4 text-sm text-destructive [overflow-wrap:anywhere]">
                            {activeJob.error}
                        </div>
                    )}
                </div>
            </section>
            <section data-slot="surface" className="min-w-0 space-y-4 rounded-3xl border border-border bg-card p-4 sm:p-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <h3 className="text-base font-semibold">迁移报告</h3>
                    {activeJob && (
                        <div className="flex min-w-0 flex-wrap gap-2">
                            <Badge variant="outline">{isDryRunJob(activeJob) ? '试运行结果' : '执行结果'}</Badge>
                            <Badge variant="outline">{activeJob.request.include_logs ? '含日志' : '不含日志'}</Badge>
                            <Badge variant="outline">{activeJob.request.include_api_keys ? '含密钥' : '不含密钥'}</Badge>
                        </div>
                    )}
                </div>
                <ReportSummary key={activeJob?.id} summary={activeJob?.summary} locale={locale} />
            </section>
            <section data-slot="surface" aria-label="最近迁移任务" className="min-w-0 space-y-4 rounded-3xl border border-border bg-card p-4 sm:p-6">
                <h3 className="text-base font-semibold">最近任务</h3>
                {(jobsQuery.data ?? []).length === 0 ? (
                    <p data-slot="region" className="rounded-2xl bg-surface-region px-4 py-6 text-sm text-muted-foreground">{jobsQuery.isLoading ? '正在读取后台任务…' : '暂无迁移任务'}</p>
                ) : (
                    <div data-slot="reveal-rows" className="grid min-w-0 gap-2">
                        {(jobsQuery.data ?? []).map((job, index) => (
                            <button key={job.id} type="button" onClick={() => setActiveJobID(job.id)}
                                aria-pressed={job.id === selectedID}
                                style={{ animationDelay: `${Math.min(index, 8) * 30}ms` }}
                                className={cn('grid min-h-11 min-w-0 gap-1 rounded-2xl px-4 py-3 text-left text-sm transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring sm:grid-cols-[minmax(0,1fr)_auto] sm:gap-x-4 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none',
                                    job.id === selectedID ? 'bg-primary/10 ring-1 ring-inset ring-primary/30' : 'bg-surface-region hover:bg-muted')}>
                                <span className="min-w-0 break-all font-mono text-xs">{job.id}</span>
                                <span className="flex min-w-0 items-center gap-2">
                                    <span aria-hidden="true" className={cn('size-2 shrink-0 rounded-full',
                                        job.status === 'succeeded' && 'bg-primary',
                                        job.status === 'failed' && 'bg-destructive',
                                        job.status !== 'succeeded' && job.status !== 'failed' && 'bg-muted-foreground/40')} />
                                    <span className="min-w-0 break-words">{isDryRunJob(job) ? '试运行' : '正式导入'} · {statusLabels[job.status]}</span>
                                </span>
                                <span className="min-w-0 break-words text-xs tabular-nums text-muted-foreground">活跃用户 {formatNumber(job.summary?.active_users)}</span>
                                <span className="min-w-0 break-words text-xs text-muted-foreground">{formatDate(job.updated_at)}</span>
                            </button>
                        ))}
                    </div>
                )}
            </section>
        </PageWrapper>
    );
}
