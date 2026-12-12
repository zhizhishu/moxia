'use client';

/** 最近真实脱敏实证流：按结果/渠道筛选，桌面行内展开对比，手机底部抽屉；清空走滑动确认。 */

import { useEffect, useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { AlertTriangle, ChevronDown, ChevronRight, Loader2, Trash2 } from 'lucide-react';
import { BottomSheet } from '@/components/ui/bottom-sheet';
import { Button } from '@/components/ui/button';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { SlideConfirm } from '@/components/ui/slide-confirm';
import { Surface } from '@/components/ui/surface';
import { INTENT_ACTIONS_CLASS, INTENT_ROW } from '../../ui/intent-actions';
import { toast } from '@/components/common/Toast';
import { getApiErrorMessage } from '@/api/error-message';
import { cn } from '@/lib/utils';
import {
    useClearRedactEvents,
    type RedactEvent,
    type RedactEventFilter,
    type RedactEventsPage,
    type RedactOutcome,
    type RedactOutcomeFilter,
} from '@/api/endpoints/redact';
import { isRedactMobileWidth, mergeRedactEventPages, redactOutcomeKey, splitHighlightedContext } from './redact-model';
import { SegmentedTabs } from './SegmentedTabs';

/** 结果徽章的色调：还原/脱敏走鼠尾草绿，失败走暖红，无命中保持中性。 */
const OUTCOME_BADGE: Record<RedactOutcome, string> = {
    restored: 'bg-primary/15 text-primary',
    redacted: 'bg-primary/10 text-primary',
    failed: 'bg-destructive/10 text-destructive',
    clean: 'bg-muted text-muted-foreground',
};

function formatEventTime(seconds: number): string {
    if (!seconds) return '—';
    return new Date(seconds * 1000).toLocaleString([], { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

/** 单条实证的对比面板：原文 ↔ 发往上游的占位符，上下文里高亮占位符。 */
function EventDetail({ event }: { event: RedactEvent }) {
    const t = useTranslations('redact');
    const snippets = event.snippets ?? [];
    return (
        <div className="min-w-0 space-y-4 pb-4">
            {event.error_msg ? (
                <p role="alert" className="rounded-xl bg-destructive/10 px-3 py-2 text-xs leading-5 text-destructive [overflow-wrap:anywhere]">
                    {event.error_msg}
                </p>
            ) : null}
            {event.restored_count > 0 ? (
                <p className="text-xs text-muted-foreground">{t('events.restoredCount', { count: event.restored_count })}</p>
            ) : null}
            {snippets.length === 0 && event.hit_count > 0 ? (
                <p className="text-xs leading-5 text-muted-foreground">{t('events.noSnippets')}</p>
            ) : null}
            {snippets.length === 0 && event.hit_count === 0 ? (
                <p className="text-xs leading-5 text-muted-foreground">{t('events.outcome.clean')}</p>
            ) : null}
            {snippets.map((snippet, index) => (
                <div key={`${snippet.detector}-${index}`} className="min-w-0 space-y-2">
                    <span className="inline-block rounded bg-primary/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-primary" title={snippet.detector}>
                        {snippet.detector}
                    </span>
                    {snippet.raw_in_upstream === true ? (
                        <p role="alert" className="flex items-start gap-2 rounded-xl bg-destructive/10 px-3 py-2 text-xs font-medium leading-5 text-destructive">
                            <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
                            <span className="min-w-0">{t('events.rawInUpstream')}</span>
                        </p>
                    ) : null}
                    <div className="grid min-w-0 grid-cols-1 gap-3 md:grid-cols-2">
                        <div className="min-w-0">
                            <p className="text-xs font-medium text-muted-foreground">{t('events.original')}</p>
                            <p data-slot="code-region" className="mt-1 min-w-0 whitespace-pre-wrap break-words rounded-xl p-3 font-mono text-xs leading-5 text-foreground [overflow-wrap:anywhere]">
                                {snippet.before}
                            </p>
                        </div>
                        <div className="min-w-0">
                            <p className="text-xs font-medium text-primary">{t('events.upstream')}</p>
                            <p data-slot="code-region" className="mt-1 min-w-0 whitespace-pre-wrap break-words rounded-xl p-3 font-mono text-xs leading-5 text-foreground [overflow-wrap:anywhere]">
                                {snippet.after}
                            </p>
                        </div>
                    </div>
                    <div className="min-w-0">
                        <p className="text-xs font-medium text-muted-foreground">{t('events.context')}</p>
                        <p data-slot="code-region" className="mt-1 min-w-0 whitespace-pre-wrap break-words rounded-xl p-3 font-mono text-xs leading-5 text-foreground [overflow-wrap:anywhere]">
                            {splitHighlightedContext(snippet.context, snippet.after).map((segment, at) => (
                                segment.hit
                                    ? <mark key={at} className="rounded bg-primary/20 px-0.5 text-foreground">{segment.text}</mark>
                                    : <span key={at}>{segment.text}</span>
                            ))}
                        </p>
                    </div>
                </div>
            ))}
        </div>
    );
}

export function EventStream({
    filter,
    onFilterChange,
    pages,
    loading,
    hasMore,
    loadingMore,
    onLoadMore,
    channels,
}: {
    filter: RedactEventFilter;
    onFilterChange: (filter: RedactEventFilter) => void;
    pages: ReadonlyArray<RedactEventsPage>;
    loading: boolean;
    hasMore: boolean;
    loadingMore: boolean;
    onLoadMore: () => void;
    channels: Array<{ id: number; name: string }>;
}) {
    const t = useTranslations('redact');
    const clearEvents = useClearRedactEvents();
    const [expandedId, setExpandedId] = useState<number | null>(null);
    const [sheetEvent, setSheetEvent] = useState<RedactEvent | null>(null);
    const [confirmClear, setConfirmClear] = useState(false);
    const items = useMemo(() => mergeRedactEventPages(pages.map((page) => page.items)), [pages]);

    // 顶部检测器分布也能改筛选：条件一变就收起旧的展开/抽屉，避免详情与列表对不上。
    useEffect(() => {
        setExpandedId(null);
        setSheetEvent(null);
    }, [filter]);

    // 时间窗/清空会把分页 reset 成第一页；数据清空的这一拍把旧详情一起收掉。
    useEffect(() => {
        if (pages.length === 0) {
            setExpandedId(null);
            setSheetEvent(null);
        }
    }, [pages.length]);

    const updateFilter = (next: RedactEventFilter) => {
        setExpandedId(null);
        setSheetEvent(null);
        onFilterChange(next);
    };

    // 桌面行内展开、手机拉底部抽屉：按点击时的真实视口定，SSR 首帧不参与。
    const openRow = (event: RedactEvent) => {
        if (isRedactMobileWidth(typeof window === 'undefined' ? Number.POSITIVE_INFINITY : window.innerWidth)) {
            setExpandedId(null);
            setSheetEvent(event);
            return;
        }
        setSheetEvent(null);
        setExpandedId((current) => (current === event.id ? null : event.id));
    };

    const runClear = async () => {
        try {
            await clearEvents.mutateAsync(undefined);
            setConfirmClear(false);
            toast.success(t('events.cleared'));
        } catch (error) {
            toast.error(t('events.clearFailed'), { description: getApiErrorMessage(error) });
            throw error;
        }
    };

    const outcomeOptions: Array<{ value: RedactOutcomeFilter; label: string }> = [
        { value: 'all', label: t('events.filterAll') },
        { value: 'hit', label: t('events.filterHit') },
        { value: 'failed', label: t('events.filterFailed') },
    ];
    const channelOptions = [
        { value: '', label: t('events.allChannels') },
        ...channels.map((channel) => ({ value: String(channel.id), label: channel.name, keywords: `#${channel.id}` })),
    ];

    return (
        <Surface>
            <div className={cn(INTENT_ROW, 'flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2')}>
                <h2 className="min-w-0 flex-1 truncate text-sm font-semibold text-foreground">{t('events.title')}</h2>
                {items.length > 0 ? (confirmClear ? (
                    <SlideConfirm
                        className="w-44 shrink-0"
                        label={t('events.clearSlide')}
                        disabled={clearEvents.isPending}
                        onConfirm={runClear}
                    />
                ) : (
                    <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className={cn(INTENT_ACTIONS_CLASS, 'text-muted-foreground')}
                        onClick={() => setConfirmClear(true)}
                        aria-label={t('events.clear')}
                        title={t('events.clear')}
                    >
                        <Trash2 className="size-4" aria-hidden="true" />
                        <span className="max-sm:hidden">{t('events.clear')}</span>
                    </Button>
                )) : null}
            </div>

            <div className="mt-6 flex min-w-0 flex-wrap items-center gap-2 md:gap-3">
                <SegmentedTabs
                    className="w-full sm:w-auto sm:min-w-56"
                    value={filter.outcome}
                    options={outcomeOptions}
                    onChange={(outcome) => updateFilter({ ...filter, outcome })}
                    ariaLabel={t('events.title')}
                />
                <SearchableSelect
                    className="w-full sm:w-56"
                    ariaLabel={t('events.channelFilter')}
                    value={filter.channelId ? String(filter.channelId) : ''}
                    onValueChange={(value) => updateFilter({ ...filter, channelId: value ? Number(value) : undefined })}
                    options={channelOptions}
                    placeholder={t('events.allChannels')}
                    searchPlaceholder={t('channel.searchPlaceholder')}
                    emptyText={t('channel.searchEmpty')}
                />
                {filter.detector ? (
                    <button
                        type="button"
                        onClick={() => updateFilter({ ...filter, detector: undefined })}
                        className="shrink-0 rounded-full bg-primary/15 px-3 py-1 text-xs font-medium text-primary transition-colors hover:bg-primary/25 max-md:min-h-11"
                    >
                        {t('events.detectorFilter', { letter: filter.detector })}
                    </button>
                ) : null}
            </div>

            {loading && items.length === 0 ? (
                <p role="status" className="py-6 text-center text-sm text-muted-foreground">{t('events.loading')}</p>
            ) : null}
            {!loading && items.length === 0 ? (
                <p className="py-6 text-center text-sm text-muted-foreground">{t('events.empty')}</p>
            ) : null}

            {items.length > 0 ? (
                <div data-slot="reveal-rows" className="mt-4 min-w-0 space-y-2">
                    {items.map((event, index) => {
                        const open = expandedId === event.id;
                        return (
                            <div
                                key={event.id}
                                style={{ animationDelay: `${Math.min(index, 8) * 30}ms` }}
                                className="min-w-0 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none"
                            >
                                <button
                                    type="button"
                                    aria-expanded={open}
                                    onClick={() => openRow(event)}
                                    className="flex min-h-11 w-full min-w-0 items-center gap-2 py-2 text-left md:min-h-9"
                                >
                                    <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{formatEventTime(event.created_at)}</span>
                                    <span className="min-w-0 flex-1">
                                        <span className="block truncate text-sm font-medium text-foreground" title={event.channel_name}>{event.channel_name}</span>
                                        <span className="block truncate text-xs text-muted-foreground" title={event.request_model}>
                                            {event.request_model}
                                            {event.detectors.length > 0 ? (
                                                <span className="ml-1 font-mono text-[10px] font-semibold tracking-wider text-primary">{event.detectors.join('')}</span>
                                            ) : null}
                                        </span>
                                    </span>
                                    <span className={cn('shrink-0 rounded-full px-2 py-0.5 text-[10px] font-medium', OUTCOME_BADGE[event.outcome] ?? OUTCOME_BADGE.clean)}>
                                        {t(redactOutcomeKey(event.outcome))}
                                    </span>
                                    <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                                        {t('test.count', { count: event.hit_count })}
                                    </span>
                                    <ChevronRight
                                        className={cn(
                                            'size-4 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none',
                                            open ? 'rotate-90 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                                        )}
                                        aria-hidden="true"
                                    />
                                </button>
                                {open ? (
                                    <div className="grid min-w-0 grid-rows-[1fr] animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                                        <div className="min-w-0 overflow-hidden">
                                            <div className="py-2">
                                                <EventDetail event={event} />
                                            </div>
                                        </div>
                                    </div>
                                ) : null}
                            </div>
                        );
                    })}
                </div>
            ) : null}

            {items.length > 0 && hasMore ? (
                <div className="mt-4 flex min-w-0 justify-center">
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        onClick={onLoadMore}
                        disabled={loadingMore}
                    >
                        {loadingMore
                            ? <Loader2 className="size-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
                            : <ChevronDown className="size-4" aria-hidden="true" />}
                        <span>{t('events.loadMore')}</span>
                    </Button>
                </div>
            ) : null}

            <BottomSheet
                open={sheetEvent !== null}
                onOpenChange={(open) => { if (!open) setSheetEvent(null); }}
                title={sheetEvent ? sheetEvent.channel_name : t('events.title')}
                description={sheetEvent ? sheetEvent.request_model : undefined}
            >
                {sheetEvent ? <EventDetail event={sheetEvent} /> : null}
            </BottomSheet>
        </Surface>
    );
}
