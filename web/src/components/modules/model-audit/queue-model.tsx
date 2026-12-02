'use client';

import { CheckCircle2, CircleDashed, HelpCircle, XCircle,
} from 'lucide-react';
import { type AuditJob, type AuditVerdict,
} from '@/api/endpoints/model-audit';
import { hlwyJobBucket, isHlwyJob } from './hlwy';

/** 档位 → 视觉与图标。颜色只做辅助，文字始终是主要载体（色盲可用）。 */
const VERDICT_STYLE: Record<
    AuditVerdict,
    { icon: typeof CheckCircle2; tone: string; ring: string }
> = {
    none: { icon: CheckCircle2, tone: 'text-emerald-600 dark:text-emerald-400', ring: 'bg-emerald-500/10' },
    low: { icon: CircleDashed, tone: 'text-amber-600 dark:text-amber-400', ring: 'bg-amber-500/10' },
    medium: { icon: CircleDashed, tone: 'text-orange-600 dark:text-orange-400', ring: 'bg-orange-500/10' },
    high: { icon: XCircle, tone: 'text-rose-600 dark:text-rose-400', ring: 'bg-rose-500/10' },
    unknown: { icon: HelpCircle, tone: 'text-muted-foreground', ring: 'bg-muted' },
    };

export function verdictStyle(v: string) {
    return VERDICT_STYLE[(v as AuditVerdict) ?? 'unknown'] ?? VERDICT_STYLE.unknown;
}

export function formatTime(iso?: string): string {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    return d.toLocaleString();
}

export function formatDuration(ms: number): string {
    if (!ms || ms < 0) return '';
    if (ms < 1000) return `${ms}ms`;
    const s = Math.round(ms / 1000);
    if (s < 60) return `${s}s`;
    return `${Math.floor(s / 60)}m${s % 60}s`;
}

/**
 * 任务归类：**执行状态**（done / failed）与**证据结论**（pass / fail / unknown /
 * not_applicable）分开。
 *
 * - 'failed'：执行失败——任务行 status=failed，或批次里有结果行 failed/skipped。
 * - 'insufficient'：跑完了但证据不足（done + verdict unknown，常见于探针因不适用而
 *   没拿到样本）。它不是失败：报告已落库，只是没有能下结论的证据。
 * - 'suspect'：跑出中/高风险。
 * - 'ok'：其余。
 */
export type QueueJobBucket = 'suspect' | 'failed' | 'insufficient' | 'ok';

export function queueJobBucket(job: AuditJob): QueueJobBucket {
    if (isHlwyJob(job)) return hlwyJobBucket(job) === 'failed' ? 'failed' : 'ok';
    if (job.single_status === 'failed' || (job.verdict_counts?.failed ?? 0) > 0) return 'failed';
    if (
        job.single_verdict === 'medium' ||
        job.single_verdict === 'high' ||
        (job.verdict_counts?.medium ?? 0) + (job.verdict_counts?.high ?? 0) > 0
    ) {
        return 'suspect';
    }
    // 只有 unknown 的批次（包括探针因不适用而没拿到样本的）：单立一类，
    // 既不算 ok（"没问题"），也不算 failed（"没测成"）。
    if (job.single_verdict === 'unknown' || (job.verdict_counts?.unknown ?? 0) > 0) return 'insufficient';
    return 'ok';
}

/** 「可疑」只看多探针结论。基准对照不参与风险计分，把它算进可疑等于凭空造了一个结论。 */
export function jobIsSuspect(job: AuditJob): boolean {
    return queueJobBucket(job) === 'suspect';
}

/**
 * 「没测成」只认执行失败。
 *
 * 判定全部交给 queueJobBucket：任务行 failed / 批次里有 failed 结果行才算。
 * 两件旧事在这里交代清楚：
 *   - 对照任务的结论本来就不是风险档位，不能拿 single_verdict 去套；
 *   - done + unknown（探针不适用或证据不足）与取消产生的 skipped 都不是失败，
 *     它们有各自的一类，混进来会让「取消」和「没查清」都显示成「没测成」。
 */
export function jobIsFailed(job: AuditJob): boolean {
    return queueJobBucket(job) === 'failed';
}

/** 任务状态 → 进度条文案。 */
export function jobProgressText(job: AuditJob, t: (k: string, v?: Record<string, string | number>) => string): string {
    switch (job.status) {
        case 'queued':
            return t('queue.statusQueued');
        case 'running':
            return t('queue.statusRunning', { done: job.finished, total: job.total });
        case 'canceled':
            return t('queue.statusCanceled');
        default:
            return t('queue.statusDone', { done: job.finished, total: job.total });
    }
}

/** 任务是否还在花钱：排队中、进行中。这样的任务不能勾选删除。 */
export function jobIsActive(job: AuditJob): boolean {
    return job.status === 'queued' || job.status === 'running';
}

/** 「有问题」= 可疑或没测成（对照任务只有真失败才算）。 */
export function jobHasProblem(job: AuditJob): boolean {
    return jobIsSuspect(job) || jobIsFailed(job);
}

export function triggerText(trigger: string): string {
    if (trigger === 'schedule') return '定时';
    if (trigger === 'manual' || trigger === '') return '手动';
    if (trigger === 'echo_mismatch') return '日志跟查';
    return trigger;
}

export function spentText(job: AuditJob): string {
    if (isHlwyJob(job)) {
        const started = job.hlwy_summary?.counts?.started_slots;
        return typeof started === 'number' ? `${started} 次` : '';
    }
    return typeof job.sent_requests === 'number' && job.sent_requests > 0 ? `约 ${job.sent_requests} 次` : '';
}

export function errorText(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
}
