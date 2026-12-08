import type { AuditJob } from '@/api/endpoints/model-audit';
import { hlwyJobBucket, isHlwyJob } from './hlwy';
import { queueJobBucket } from './queue-model';

export type RecentJobTone = 'ok' | 'warn' | 'ref' | 'run';
export type RecentJobRow = { title: string; sub: string; status: string; tone: RecentJobTone };

/**
 * 「最近检测」的时间：当天只写时分，别的日期写**真实日期**。
 *
 * 以前非当天一律写「昨天」——前天、上周、上个月的记录都被说成昨天，用户按这个
 * 判断「刚测过」就会看错。跨年再补上年份，避免 12/31 和 1/1 分不清。
 */
export function recentWhenLabel(value: string | undefined, now: Date = new Date()): string {
    if (!value) return '';
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return '';
    if (date.toDateString() === now.toDateString()) {
        const clock = (n: number) => String(n).padStart(2, '0');
        return `${clock(date.getHours())}:${clock(date.getMinutes())}`;
    }
    const stamp = `${date.getMonth() + 1}/${date.getDate()}`;
    return date.getFullYear() === now.getFullYear() ? stamp : `${date.getFullYear()}/${stamp}`;
}

function canceledRow(): { status: string; tone: 'ref' } {
    return { status: '已取消', tone: 'ref' };
}

function hlwyRow(job: AuditJob): { status: string; tone: 'ref' } {
    switch (hlwyJobBucket(job)) {
        case 'failed':
            return { status: '对照失败', tone: 'ref' };
        case 'stopped':
            return { status: '对照已停止', tone: 'ref' };
        case 'insufficient':
            return { status: '样本不足', tone: 'ref' };
        case 'complete':
            // 对照只比数字分布，没有风险档位；「完成」不等于「没问题」。
            return { status: '对照完成', tone: 'ref' };
        default:
            return { status: '对照状态未知', tone: 'ref' };
    }
}

/**
 * 结论 → 文案/颜色。绿色只留给「只有 none」这一种情况；
 * low 是小疑点，unknown 是数据不够，取消/跳过/失败一律不是干净结论。
 */
function verdictRow(job: AuditJob): { status: string; tone: 'ok' | 'warn' | 'ref' } {
    const bucket = queueJobBucket(job);
    if (bucket === 'failed') return { status: '没测成', tone: 'ref' };
    if (bucket === 'suspect') return { status: '有可疑点', tone: 'warn' };
    if (bucket === 'insufficient') return { status: '数据不够', tone: 'ref' };
    const skipped = job.single_status === 'skipped' || (job.verdict_counts?.skipped ?? 0) > 0;
    if (skipped) return { status: '已取消', tone: 'ref' };
    const low = job.single_verdict === 'low' || (job.verdict_counts?.low ?? 0) > 0;
    if (low) return { status: '有小疑点', tone: 'warn' };
    // 走到这里时 medium/high/unknown/failed/skipped 都已在前面的桶里处理过，
    // 因此 none 是唯一能下「没发现问题」结论的档位。
    const noneOnly = job.single_verdict === 'none' || (job.verdict_counts?.none ?? 0) > 0;
    if (noneOnly) return { status: '没发现问题', tone: 'ok' };
    // 跑完但没有可读结论（空 verdict / 脏数据）：不能涂成绿色「已完成」。
    return { status: '已完成', tone: 'ref' };
}

export function recentJobLabel(job: AuditJob, now: Date = new Date()): RecentJobRow {
    const running = job.status === 'running' || job.status === 'queued';
    if (running) {
        return {
            title: `${job.channel_name || '渠道'} · 全部 ${job.total} 个`,
            sub: '',
            status: `${job.finished}/${job.total}`,
            tone: 'run',
        };
    }
    const model = job.single_model || (job.total > 1 ? `${job.total} 个模型` : '检测');
    const row = job.status === 'canceled'
        ? canceledRow()
        : isHlwyJob(job)
            ? hlwyRow(job)
            : verdictRow(job);
    const when = job.report_at || job.ended_at || job.created_at;
    return {
        title: model,
        sub: [job.channel_name, recentWhenLabel(when, now)].filter(Boolean).join(' · '),
        status: row.status,
        tone: row.tone,
    };
}
