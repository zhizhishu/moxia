import type { HlwyJobSummary } from '@/api/endpoints/model-audit';
import { readStoredReport, readHlwyComparison } from './hlwy-report';
export type HlwyJobBucket = 'running' | 'complete' | 'insufficient' | 'stopped' | 'failed';

type JobLike = {
    status?: string;
    kind?: string;
    hlwy_summary?: HlwyJobSummary;
};

export function isHlwyJob(job: JobLike | null | undefined): boolean {
    return !!job && job.kind === 'hlwy_compare';
}

/**
 * 对照任务落在哪个桶里。
 *
 * 关键一条：**对照完成但结论 unknown 不是失败**。旧的多探针逻辑用
 * `single_verdict === 'unknown'` 判失败，直接套过来会让一次跑满 100 个样本、
 * 报告齐全的对照显示成「没测成」。
 */
export function hlwyJobBucket(job: JobLike | null | undefined): HlwyJobBucket {
    const execution = job?.hlwy_summary?.execution ?? '';
    const sufficiency = job?.hlwy_summary?.sufficiency ?? '';
    if (execution === 'failed') return 'failed';
    if (execution === 'canceled' || execution === 'timed_out' || execution === 'interrupted') {
        return 'stopped';
    }
    if (execution === 'complete' && sufficiency === 'insufficient') return 'insufficient';
    if (execution === 'complete') return 'complete';
    if (job?.status === 'done') return 'complete';
    return 'running';
}

export function hlwyJobHeadline(job: JobLike | null | undefined): string {
    if (job?.status === 'paused') return '已暂停，保留已有样本';
    if (job?.status === 'pausing') return '正在收完当前格';
    switch (hlwyJobBucket(job)) {
        case 'failed':
            return '失败';
        case 'stopped':
            return '已停止，保留已有结果';
        case 'insufficient':
            return '样本不足';
        case 'complete':
            return '对照完成';
        default:
            return '对照中';
    }
}

/**
 * 队列行进度条该走多少。
 *
 * 分母是计划上限，分子是**落定的**槽位：已发起还没回的那一次（unresolved）
 * 不能算进去。用 started_slots 当分子，最后一个样本还在飞的时候进度条就
 * 顶在 100%，看起来像「跑完了但没结果」——它其实还在收尾。
 *
 * 摘要缺失或计划为 0 时返回 null：没有分母就不画百分数，不编一个 0%。
 */
export function hlwyProgressPercent(job: JobLike | null | undefined): number | null {
    const counts = job?.hlwy_summary?.counts;
    if (!counts || !(counts.planned_calls > 0)) return null;
    const settled = Math.max(0, counts.started_slots - Math.max(0, counts.unresolved));
    return Math.min(100, Math.round((settled / counts.planned_calls) * 100));
}

/**
 * 「还在收尾」的说明：已发起但有槽位没回。
 *
 * 取消/超时以后也会停在这里（已发出去的那一次还在跑），所以这条文案不写
 * 「正在检测」——它描述的是事实：有几个槽位还没确认结果。
 */
export function hlwyInFlightNote(job: JobLike | null | undefined): string {
    const counts = job?.hlwy_summary?.counts;
    if (!counts) return '';
    if (!(counts.started_slots > 0) || !(counts.unresolved > 0)) return '';
    return `正在收尾（已发起 ${counts.started_slots}，${counts.unresolved} 个样本还没回）`;
}

/** 队列行上的采样账目文案；摘要缺失时返回空串（不编数字）。 */
export function hlwyJobLedger(job: JobLike | null | undefined): string {
    const counts = job?.hlwy_summary?.counts;
    if (!counts) return '';
    // 计划数是上限，不是保证：写「最多 N 次调用」，不把上限说成一定拿到的有效样本。
    const parts = [`计划 ${counts.planned_calls} 格`, `已发起 ${counts.started_slots}`, `有效 ${counts.valid}`];
    if (counts.invalid > 0) parts.push(`无效 ${counts.invalid}`);
    if (counts.failed > 0) parts.push(`失败 ${counts.failed}`);
    if (counts.unresolved > 0) parts.push(`未确认 ${counts.unresolved}`);
    return parts.join(' · ');
}

/**
 * 一条被跳过的结果到底跑过没有。
 *
 * `skipped` 不等于「未开始」：任务被取消时，已经发出去的那一次会被标成
 * skipped，但它的报告里 started_slots > 0，钱也花了。这种要写「已取消，
 * 保留已采结果」，只有真的一槽没走才写「未开始」。报告读不出来时不敢下结论，
 * 按未开始说，但保留可以点开的部分报告入口。
 */
export function hlwySkippedText(report: string | null | undefined): string {
    const read = readStoredReport(report ?? '');
        const view = read.ok ? readHlwyComparison(read.view) : null;
    const started = view?.counts?.started_slots ?? 0;
    return started > 0 ? '已取消，保留已采结果' : '任务已停，未开始';
}

/* ------------------------------------------------------------------ *
 * 导出
 * ------------------------------------------------------------------ */
