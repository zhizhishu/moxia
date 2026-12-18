'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import { Trash2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import { useAuditJobs, useCancelAuditJob, useClearFinishedAuditJobs, useDeleteAuditJob, useDeleteAuditJobs, type AuditResult } from '@/api/endpoints/model-audit';
import { getApiErrorMessage } from '../../../api/error-message';
import { NumberTicker } from '../../ui/number-ticker';
import { JobRow } from './QueueRows';
import { jobIsActive, jobHasProblem, errorText } from './queue-model';
export { queueJobBucket } from './queue-model';
export type { QueueJobBucket } from './queue-model';

/**
 * 取消失败时的单一提示入口。
 *
 * 任务没停下来就还在花钱，失败必须让人看见。Queue（记录页的行内取消）和
 * TasksView（进行中卡片的取消）都用这一份 options，不各自再写一遍 toast，
 * 也就不会出现一次失败弹两条的情况。
 */
export function cancelFailureOptions(): { onError: (error: unknown) => void } {
    return {
        onError: (error) => toast.error('取消失败，任务可能还在跑', { description: getApiErrorMessage(error) }),
    };
}

export function hlwyControlFailureOptions(title: string): { onError: (error: unknown) => void } {
    return {
        onError: (error) => toast.error(title, { description: getApiErrorMessage(error) }),
    };
}

export function ModelAuditQueue({
    onOpenReport,
    hideActive = false,
    focusJobId = null,
}: {
    onOpenReport?: (result: AuditResult) => void;
    /** 任务页上方已经有「进行中」卡片时，记录表只列已经停下的。 */
    hideActive?: boolean;
    /** 从「最近检测」点进来时自动展开那一条（换一条时调用方用 key 让它重新挂载）。 */
    focusJobId?: number | null;
} = {}) {
    const t = useTranslations('modelAudit');
    const { data: jobs } = useAuditJobs(50);
    const cancelJob = useCancelAuditJob();
    const deleteJob = useDeleteAuditJob();
    const deleteJobs = useDeleteAuditJobs();
    const clearFinished = useClearFinishedAuditJobs();
    const [openJobID, setOpenJobID] = useState<number | null>(focusJobId);
    const [filter, setFilter] = useState<'all' | 'problem' | 'schedule'>('all');
    const [query, setQuery] = useState('');
    const [checked, setChecked] = useState<number[]>([]);
    // 二次确认：批量删 / 清空 / 单条删 都先停一下，删了就找不回来。
    const [confirm, setConfirm] = useState<null | 'batch' | 'clear' | number>(null);
    const all = (jobs ?? []).filter((job) => !hideActive || !jobIsActive(job));
    const problemN = all.filter((j) => jobHasProblem(j)).length;
    const scheduleN = all.filter((j) => j.trigger === 'schedule').length;
    const filtered = all.filter((job) => {
        const q = query.trim().toLowerCase();
        if (q) {
            const hay = `${job.channel_name} ${job.single_model ?? ''}`.toLowerCase();
            if (!hay.includes(q)) return false;
        }
        if (filter === 'all') return true;
        if (filter === 'problem') return jobHasProblem(job);
        return job.trigger === 'schedule';
    });
    const deletable = filtered.filter((job) => !jobIsActive(job));
    const checkedVisible = checked.filter((id) => deletable.some((job) => job.id === id));
    const allChecked = deletable.length > 0 && checkedVisible.length === deletable.length;
    const toggleChecked = (id: number, on: boolean) =>
        setChecked((current) => (on ? [...new Set([...current, id])] : current.filter((item) => item !== id)));
    const reportSkipped = (skipped: number[]) => {
        if (skipped.length > 0) toast.warning(`${skipped.length} 条还在跑，没删；等它停下再删`);
    };

    const runBatchDelete = () => {
        const ids = checkedVisible;
        setConfirm(null);
        if (ids.length === 0) return;
        deleteJobs.mutate(ids, {
            onSuccess: (res) => {
                toast.success(`已删除 ${res.deleted} 条记录`);
                reportSkipped(res.skipped_busy ?? []);
                setChecked([]);
            },
            onError: (error) => toast.error('删除失败', { description: errorText(error) }),
            });
    };

    const runClear = () => {
        setConfirm(null);
        clearFinished.mutate(undefined, {
            onSuccess: (res) => {
                toast.success(res.deleted > 0 ? `已清空 ${res.deleted} 条已完成的记录` : '没有可以清的记录');
                setChecked([]);
            },
            onError: (error) => toast.error('清空失败', { description: errorText(error) }),
            });
    };
    const runDeleteOne = (id: number) => {
        setConfirm(null);
        deleteJob.mutate(id, {
            onSuccess: () => {
                toast.success('已删除这条记录');
                setChecked((current) => current.filter((item) => item !== id));
                if (openJobID === id) setOpenJobID(null);
            },
            onError: (error) => toast.error('删除失败', { description: errorText(error) }),
            });
    };
    const busy = deleteJob.isPending || deleteJobs.isPending || clearFinished.isPending;

    return (
        // 手机：本页按钮（筛选胶囊、删除/清空、确认、取消）统一 44px 命中区；
        // 规则只挂在本地容器上，桌面密度与其它路由不变。
        <div className="min-w-0 space-y-4 max-sm:[&_button]:min-h-11">
            <div className="rounded-3xl border border-border bg-card p-4 sm:p-5">
            <div className="flex flex-wrap items-center gap-2">
                    <h3 className="mr-1 text-sm font-semibold">记录</h3>
                    {([
                        ['all', `全部`],
                        ['problem', `有问题 ${problemN}`],
                        ['schedule', `定时 ${scheduleN}`],
                    ] as const).map(([key, label]) => (
                        <button
                            key={key}
                            type="button"
                            onClick={() => setFilter(key)}
                            className={cn(
                                'rounded-full px-3 py-1 text-xs',
                                filter === key ? 'bg-primary text-primary-foreground' : 'bg-muted text-muted-foreground',
                            )}
                        >
                            {label}
                        </button>
                    ))}
                    {/* 手机上搜索框真独占一行（basis-full，不靠 w-full+flex-1 的 0 basis），
                        16px 防缩放、44 高、可缩；sm 起回到右侧那条窄的。 */}
                    <input
                        value={query}
                        onChange={(e) => setQuery(e.target.value)}
                        placeholder="搜模型或渠道"
                        className="h-11 w-full min-w-0 basis-full rounded-lg border border-border bg-background px-2 text-base sm:ml-auto sm:h-8 sm:w-auto sm:min-w-[140px] sm:basis-auto sm:flex-none sm:text-xs"
                    />
                </div>
                <div className="mt-3 flex flex-wrap items-center gap-2 text-xs">
                    <label className="flex min-h-11 items-center gap-1.5 text-muted-foreground">
                        <input
                            type="checkbox"
                            aria-label="全选这一页能删的记录"
                            checked={allChecked}
                            disabled={deletable.length === 0}
                            onChange={(e) => setChecked(e.target.checked ? deletable.map((job) => job.id) : [])}
                        />
                        全选
                    </label>
                    <Button
                        variant="ghost"
                        size="sm"
                        data-compact="true"
                        className="h-7 rounded-lg text-[11px]"
                        disabled={checkedVisible.length === 0 || busy}
                        onClick={() => setConfirm('batch')}
                    >
                        <Trash2 className="size-3" />
                        删除选中的 <NumberTicker value={checkedVisible.length} /> 条
                    </Button>
                    <Button
                        variant="ghost"
                        size="sm"
                        data-compact="true"
                        className="ml-auto h-7 rounded-lg text-[11px] text-muted-foreground hover:text-destructive"
                        disabled={busy || all.every((job) => jobIsActive(job))}
                        onClick={() => setConfirm('clear')}
                    >
                        清空已完成记录
                    </Button>
                </div>
                {(confirm === 'batch' || confirm === 'clear') && (
                    <div role="alertdialog" className="mt-2 flex flex-wrap items-center gap-2 rounded-xl bg-destructive/10 px-3 py-2 text-xs text-destructive">
                        <span className="min-w-0 flex-1 break-words">
                            {confirm === 'batch'
                                ? `确定删掉选中的 ${checkedVisible.length} 条记录？报告会一起删掉，找不回来。`
                                : '确定清空所有已完成的检测记录？报告会一起删掉，找不回来；进行中、排队中的不受影响。'}
                        </span>
                        <Button size="sm" variant="destructive" data-compact="true" className="h-7 rounded-lg text-[11px] max-sm:min-h-11" onClick={confirm === 'batch' ? runBatchDelete : runClear}>
                            {confirm === 'batch' ? '确定删除' : '确定清空'}
                        </Button>
                        <Button size="sm" variant="ghost" data-compact="true" className="h-7 rounded-lg text-[11px] max-sm:min-h-11" onClick={() => setConfirm(null)}>
                            算了
                        </Button>
                    </div>
                )}

                {filtered.length === 0 ? (
                    <div data-slot="region" className="mt-3 rounded-2xl bg-surface-region p-6 text-center text-sm text-muted-foreground">
                        {t('queue.empty')}
                    </div>
                ) : (
                    <div data-slot="reveal-rows" className="mt-3 space-y-2">
                        {filtered.map((job) => (
                            <JobRow
                                key={job.id}
                                job={job}
                                open={openJobID === job.id}
                                onToggle={() => setOpenJobID(openJobID === job.id ? null : job.id)}
                                onCancel={() => cancelJob.mutate(job.id, cancelFailureOptions())}
                                canceling={cancelJob.isPending && cancelJob.variables === job.id}
                                onOpenReport={onOpenReport}
                                checked={checked.includes(job.id)}
                                onCheck={(on) => toggleChecked(job.id, on)}
                                confirmingDelete={confirm === job.id}
                                onAskDelete={() => setConfirm(job.id)}
                                onConfirmDelete={() => runDeleteOne(job.id)}
                                onCancelDelete={() => setConfirm(null)}
                                deleting={busy}
                            />
                        ))}
                    </div>
                )}
            </div>
        </div>
    );
}
