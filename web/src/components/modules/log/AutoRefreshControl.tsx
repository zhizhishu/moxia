'use client';

import { ArrowUp, PauseCircle, Radio } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import type { LogAutoRefresh, LogAutoRefreshPauseReason } from '@/lib/log-auto-refresh';
import { pendingUnreadLabel } from '@/lib/log-live-buffer';

const PAUSE_LABEL_KEY: Record<LogAutoRefreshPauseReason, string> = {
    hidden: 'pausedHidden',
    detail: 'pausedDetail',
    selecting: 'pausedSelecting',
    scrolled: 'pausedScrolled',
};

/**
 * 「实时」开关：点一下开、再点一下关（aria-pressed 表示状态）。
 * 外观与旁边的导出/隐藏按钮同一套描边方块；开着时变绿，圆点表示连接状态。
 */
export function AutoRefreshControl({
    mode,
    onChange,
    connected,
    errored,
    paused,
    pauseReason = null,
    onFirstPage = true,
}: {
    mode: LogAutoRefresh;
    onChange: (mode: LogAutoRefresh) => void;
    connected: boolean;
    errored: boolean;
    paused: boolean;
    pauseReason?: LogAutoRefreshPauseReason | null;
    onFirstPage?: boolean;
}) {
    const t = useTranslations('log.autoRefresh');
    const on = mode === 'live';
    const interrupted = on && (!onFirstPage || paused || !connected);
    const failed = onFirstPage && !paused && !connected && errored;
    const reason = !onFirstPage ? t('onlyFirstPage') : paused
        ? [t('paused'), pauseReason && t(PAUSE_LABEL_KEY[pauseReason])].filter(Boolean).join(' · ')
        : t('reconnecting');
    return (
        <button
            type="button"
            aria-pressed={on}
            aria-label={interrupted ? `${t('live')} · ${reason}` : t('live')}
            title={t('hint')}
            onClick={() => onChange(on ? 'off' : 'live')}
            className={cn(
                'inline-flex h-8 w-20 shrink-0 items-center justify-center gap-2 rounded-lg border px-2 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring max-md:h-12 @min-[66rem]/logbar:w-28',
                !on ? 'border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card'
                    : failed ? 'border-destructive/40 bg-destructive/5 text-destructive'
                    : interrupted ? 'border-amber-500/40 bg-amber-500/5 text-amber-700 dark:text-amber-300'
                    : 'border-emerald-500/40 bg-emerald-500/[0.08] text-emerald-700 hover:bg-emerald-500/[0.14] dark:text-emerald-300'
            )}
        >
            {interrupted ? (
                <span className="flex min-w-0 items-center text-left [&>span]:max-w-full [&>span]:shrink [&>span]:truncate">
                    <AutoRefreshStatus mode={mode} onFirstPage={onFirstPage} connected={connected} pauseReason={pauseReason} frozen={paused} />
                </span>
            ) : on ? (
                <span className="relative flex size-2 shrink-0" aria-hidden>
                    <span className="relative inline-flex size-2 rounded-full bg-emerald-500" />
                </span>
            ) : (
                <Radio className="size-3.5 shrink-0" aria-hidden />
            )}
            {!interrupted && <span className="truncate">{t('live')}</span>}
        </button>
    );
}

/** 暂停、断流时直接在实时开关内说明状态，未读只在 PendingLogsPill 显示。 */
export function AutoRefreshStatus({
    mode,
    onFirstPage,
    connected,
    pauseReason,
    frozen = false,
}: {
    mode: LogAutoRefresh;
    onFirstPage: boolean;
    connected: boolean;
    pauseReason: LogAutoRefreshPauseReason | null;
    /** 详情关闭后的冻结闩仍在：插入依旧暂停，等用户点「显示」或手动刷新。 */
    frozen?: boolean;
}) {
    const t = useTranslations('log.autoRefresh');
    if (mode === 'off') return null;
    if (!onFirstPage) {
        return <span className="text-xs text-muted-foreground" title={t('onlyFirstPage')}>{t('onlyFirstPage')}</span>;
    }
    // The running/paused labels differ greatly in width. A fluid inline
    // status pushes the count/pagination toolbar onto another flex row when
    // details open, shifting the frozen list by 12-50px despite zero inserts.
    // Reserve the same footprint for every live state and truncate only its
    // presentation; title retains the full pause reason on narrow screens.
    const stableSlot = 'inline-flex h-4 w-36 max-w-[38vw] shrink-0 items-center overflow-hidden whitespace-nowrap text-xs';    // 这里仅展示单行、定高的状态，不能再放重复的未读按钮：缓冲
    // 200 条后会把工具栏挤成两行，详情关闭时整个日志列表下跳。
    // 明确的 GET 恢复入口由不占文档流的 PendingLogsPill 提供。
    if (pauseReason || frozen) {
        const label = `${t('paused')}${pauseReason ? ` · ${t(PAUSE_LABEL_KEY[pauseReason])}` : ''}`;
        return (
            <span className={`${stableSlot} gap-1 text-amber-700 dark:text-amber-300`} title={label}>
                <PauseCircle className="size-3.5 shrink-0" aria-hidden />
                <span className="min-w-0 truncate">{label}</span>
            </span>
        );
    }
    return (
        <span title={connected ? t('runningLive') : t('reconnecting')} className={`${stableSlot} justify-center`}>
            <span className="min-w-0 truncate">{connected ? t('runningLive') : t('reconnecting')}</span>
        </span>
    );
}

/** 列表上方悬浮的「↑ N 条新日志」：暂停/冻结时出现，点了回顶并按显式恢复插入。 */
export function PendingLogsPill({ count, visible, overflowed = false, busy = false, onClick }: { count: number; visible: boolean; overflowed?: boolean; busy?: boolean; onClick: () => void }) {
    const t = useTranslations('log.autoRefresh');
    if (!visible || count <= 0) return null;
    return (
        <div className="pointer-events-none absolute inset-x-0 top-2 z-20 flex justify-center">
            <button
                type="button"
                onClick={onClick}
                disabled={busy}
                aria-busy={busy}
                className="pointer-events-auto inline-flex h-9 items-center gap-2 rounded-full border border-primary/30 bg-background/95 px-4 text-xs font-medium text-primary shadow-md backdrop-blur transition-colors hover:bg-primary/10 disabled:opacity-60 max-md:h-11"
            >
                <ArrowUp className="size-3.5" aria-hidden />
                {t('newCount', { count: pendingUnreadLabel(count, overflowed) })}
                {overflowed && <span className="ml-1">{t('overflowReload')}</span>}
            </button>
        </div>
    );
}
