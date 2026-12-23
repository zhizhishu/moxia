'use client';

// 「刚结束」行（PR3）：终态只描述结论，不给任何取消/转救援控制——已经结束的请求
// 不接受误操作。与在途行共用同一套米纸卡 + 3px 左侧状态线；颜色按结论分
// （成功=主色 / 失败=危险色 / 已拦截=琥珀 / 取消=中性），不引入新动画与新色板。
import type { RequestState } from '@/api/endpoints/log';
import { Badge } from '@/components/ui/badge';
import { cn } from '@/lib/utils';
import type { useTranslations } from 'next-intl';
import { finishedStatusKey, firstOutputView, liveOutputView } from '../../../api/endpoints/log/hooks/request-state-feed';

/** 每个终态的徽标与左侧状态线；未登记的状态退回中性（不冒充成功，也不刷成上游故障）。 */
const STATUS_TONE: Record<string, { badge: string; border: string }> = {
    success: { badge: 'bg-primary text-primary-foreground', border: 'border-l-primary' },
    failed: { badge: 'bg-destructive text-white', border: 'border-l-destructive' },
    blocked: { badge: 'bg-amber-500 text-amber-950', border: 'border-l-amber-500' },
    canceled: { badge: 'bg-muted-foreground text-background', border: 'border-l-muted-foreground' },
};

export interface LiveFinishedRowOptions {
    isAdmin: boolean;
    t: ReturnType<typeof useTranslations>;
}

export function renderLiveFinishedRow(state: RequestState, { isAdmin, t }: LiveFinishedRowOptions) {
    const tone = STATUS_TONE[state.status] ?? STATUS_TONE.canceled;
    const output = liveOutputView(state);
    const startedAt = new Date(state.started_at).getTime();
    const finishedAt = state.finished_at ? new Date(state.finished_at).getTime() : Number.NaN;
    const elapsedSeconds = Number.isFinite(startedAt) && Number.isFinite(finishedAt)
        ? Math.max(0, Math.round((finishedAt - startedAt) / 1000))
        : null;
    // 三态必须分开说：未知 ≠ 0，估算 ≠ 上游实报。
    const outputLabel = output.tokens === null
        ? t('outputTokensUnknown')
        : output.source === 'estimated'
            ? t('outputTokensEstimated', { tokens: output.tokens })
            : t('outputTokens', { tokens: output.tokens });
    // 已经结束的请求不再承诺「还在等首字」：拿到值就报值，没拿到就按交付语义分「未交付/未采集」。
    const firstOutput = firstOutputView(state);
    const firstOutputLabel = firstOutput.kind === 'value'
        ? t('firstOutput', { ms: firstOutput.ms })
        : firstOutput.kind === 'not_delivered'
            ? t('firstOutputNotDelivered')
            : firstOutput.kind === 'unrecorded'
                ? t('firstOutputUnrecorded')
                : t('firstOutputPending');
    // 公开错误码/状态：普通用户唯一的错误线索（真实上游状态只在管理员日志里）。
    const publicError = state.error_status || state.error_code
        ? [state.error_status ? String(state.error_status) : '', state.error_code ?? ''].filter(Boolean).join(' · ')
        : '';
    // 救援轮数只对管理员下发（服务端对普通用户清零）；普通用户的失败只给结论，不给调度轨迹。
    const rescueRounds = isAdmin ? (state.rescue_rounds ?? 0) : 0;

    return (
        <article
            key={state.id}
            data-live-finished
            data-status={state.status}
            className={cn(
                'flex min-w-0 max-w-full flex-col gap-1 rounded-xl border border-border border-l-[3px] bg-background p-2 dark:bg-muted',
                tone.border
            )}
        >
            <div className="flex min-w-0 items-center gap-2">
                <Badge className={cn('shrink-0 text-[10px]', tone.badge)}>{t(finishedStatusKey(state.status))}</Badge>
                {rescueRounds > 0 && (
                    <span className="shrink-0 text-[11px] tabular-nums text-amber-600 dark:text-amber-400">
                        {t('rescueRounds', { count: rescueRounds })}
                    </span>
                )}
                <span className="min-w-0 truncate font-mono text-xs" title={state.model}>{state.model || 'unknown'}</span>
                {isAdmin && state.target_channel && (
                    <span className="min-w-0 truncate text-[11px] text-muted-foreground" title={state.target_channel}>{state.target_channel}</span>
                )}
                <time
                    dateTime={state.finished_at}
                    className="ml-auto shrink-0 whitespace-nowrap text-[11px] tabular-nums text-muted-foreground"
                >
                    {state.finished_at ? new Date(state.finished_at).toLocaleTimeString() : '-'}
                </time>
            </div>
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-[11px] tabular-nums text-muted-foreground">
                <span>{outputLabel}</span>
                <span aria-hidden>·</span>
                <span>{firstOutputLabel}</span>
                {elapsedSeconds !== null && (
                    <>
                        <span aria-hidden>·</span>
                        <span>{elapsedSeconds}s</span>
                    </>
                )}
                {isAdmin && (state.round ?? 0) > 1 && (
                    <>
                        <span aria-hidden>·</span>
                        <span>{t('round', { count: state.round ?? 0 })}</span>
                    </>
                )}
                {publicError && (
                    <>
                        <span aria-hidden>·</span>
                        <span className="font-mono" data-live-public-error>{publicError}</span>
                    </>
                )}
                {state.request_id && (
                    <>
                        <span aria-hidden>·</span>
                        <span className="font-mono" data-live-request-id title={state.request_id}>#{state.request_id}</span>
                    </>
                )}
            </div>
            {/* 上游原始错误只给管理员；普通用户的 Error 由服务端清空，这里再挡一次。 */}
            {isAdmin && state.error && (
                <p className="min-w-0 break-all font-mono text-[11px] text-destructive">{state.error}</p>
            )}
        </article>
    );
}
