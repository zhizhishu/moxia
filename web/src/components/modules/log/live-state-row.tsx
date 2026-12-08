'use client';
import type { RequestState } from '@/api/endpoints/log';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { ChevronRight, Loader2, X } from 'lucide-react';
import { useTranslations } from 'next-intl';

export function renderLiveStateRow(state: RequestState, { abortingIDs, rescuingIDs, isAdmin, t, abortRunning, rescueRunning }: {
    abortingIDs: Set<number>; rescuingIDs: Set<number>; isAdmin: boolean;
    t: ReturnType<typeof useTranslations>;
    abortRunning: (state: RequestState) => Promise<void>; rescueRunning: (state: RequestState) => Promise<void>;
}) {
const stopping = abortingIDs.has(state.id);
                    const startedTimestamp = new Date(state.started_at).getTime();
                    const elapsedSeconds = Number.isFinite(startedTimestamp)
                        ? Math.max(0, Math.round(((state.finished_at ? new Date(state.finished_at).getTime() : Date.now()) - startedTimestamp) / 1000))
                        : null;
                    const isRescue = Boolean(state.intervention_id) || state.round > 1;
                    const totalAttempts = Math.max(state.round, state.attempts?.length ?? 1);
                    const retries = Math.max(0, totalAttempts - 1);

                    return (
                        <div key={state.id} className="flex min-w-0 max-w-full items-start gap-2 py-2 first:pt-0">
                            <details className="group min-w-0 flex-1">
                                {/* 手机（390px）两栏就是 1fr + auto：auto 栏只放固定宽度的时间，
                                    渠道名/状态独占第二行整行，不再把模型名挤成 0 宽；
                                    sm 以上回到三栏（模型 | 状态 | 时间），跟原来一样。 */}
                                <summary className="grid min-h-11 min-w-0 max-w-full cursor-pointer list-none grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 gap-y-1 rounded-md px-2 py-2 transition-[background-color,box-shadow,transform] duration-200 hover:bg-muted/70 hover:shadow-sm active:scale-[0.99] outline-none focus-visible:ring-2 focus-visible:ring-ring sm:min-h-8 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] sm:px-2 sm:py-1">
                                    <span className="col-start-1 row-start-1 flex min-w-0 items-center gap-2">
                                        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground transition-transform duration-200 ease-out group-open:rotate-90 group-hover:text-foreground" />
                                        {isRescue ? (
                                            <Badge variant="outline" className="shrink-0 border-amber-500/40 bg-amber-500/10 text-[10px] text-amber-700 dark:text-amber-300">
                                                {t('autoRescue')}
                                            </Badge>
                                        ) : (
                                            <Badge variant="outline" className="shrink-0 border-sky-500/40 bg-sky-500/10 text-[10px] text-sky-700 dark:text-sky-300 animate-pulse">
                                                {t('running')}
                                            </Badge>
                                        )}
                                        <span className="min-w-0 truncate font-mono text-xs" title={state.model}>
                                            {state.model || 'unknown'}
                                        </span>
                                    </span>
                                    <span className={cn('col-span-2 row-start-2 min-w-0 truncate text-xs sm:col-span-1 sm:col-start-2 sm:row-start-1', isRescue ? 'text-amber-600 dark:text-amber-300' : 'text-sky-600 dark:text-sky-300')}>
                                        {isAdmin && state.sending && state.target_channel
                                            ? state.target_channel
                                            : state.round > 1
                                                ? t('retryRound', { count: state.round })
                                                : t('requesting')}
                                    </span>
                                    <time dateTime={state.started_at} className="col-start-2 row-start-1 shrink-0 whitespace-nowrap text-xs tabular-nums text-muted-foreground sm:col-start-3 sm:text-right">
                                        {new Date(state.started_at).toLocaleTimeString()}
                                    </time>
                                </summary>
                                <div className="details-content min-w-0 max-w-full space-y-2 px-3 pb-2 pt-1 text-xs sm:px-2">
                                    {isAdmin && (
                                        <Button variant="outline" size="sm" className="h-9 text-xs sm:h-7"
                                            disabled={!state.rescuable || stopping || rescuingIDs.has(state.id)}
                                            onClick={(event) => { event.stopPropagation(); rescueRunning(state); }}
                                            title={state.rescuable ? '停止当前尝试，保留请求并交给自动救援' : '仅未开始返回内容的运行请求可转救援'}
                                            aria-busy={rescuingIDs.has(state.id)}>
                                            {rescuingIDs.has(state.id) ? (<><Loader2 className="size-3.5 animate-spin" />正在转入…</>) : '转自动救援'}
                                        </Button>
                                    )}
                                    <div className="grid min-w-0 max-w-full grid-cols-2 gap-3 rounded-md border border-border/60 bg-muted/20 p-3 sm:grid-cols-4 sm:gap-2 sm:p-2">
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">端点</span>
                                            <p className="break-all font-mono text-foreground" title={state.endpoint}>{state.endpoint || '-'}</p>
                                        </div>
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">模型</span>
                                            <p className="break-all font-mono text-foreground" title={state.model}>{state.model || '-'}</p>
                                        </div>
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">开始时间</span>
                                            <p className="truncate tabular-nums text-foreground">{new Date(state.started_at).toLocaleTimeString()}</p>
                                        </div>
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">状态 / 耗时</span>
                                            <p className="truncate tabular-nums text-foreground">
                                                <span className={state.status === 'running' ? 'font-medium text-sky-600 dark:text-sky-400' : 'text-muted-foreground'}>
                                                    {state.status}
                                                </span>
                                                {elapsedSeconds !== null && (
                                                    <span className={elapsedSeconds > 30 ? 'font-bold text-amber-600 dark:text-amber-400' : 'text-muted-foreground'}>
                                                        {' · '}{elapsedSeconds}s
                                                    </span>
                                                )}
                                            </p>
                                        </div>
                                        {isAdmin && state.intervention_id && (
                                            <div className="col-span-2 min-w-0 sm:col-span-4">
                                                <span className="text-[10px] text-muted-foreground">救援 ID</span>
                                                <p className="truncate font-mono text-amber-600 dark:text-amber-400" title={state.intervention_id}>
                                                    {state.intervention_id}
                                                </p>
                                            </div>
                                        )}
                                    </div>
                                    {state.error && <p className="break-words text-destructive">{state.error}</p>}

                                    {isAdmin && (
                                        <div className="divide-y divide-border/60 rounded border border-border/60 bg-muted/20 px-2 py-1">
                                            <div className="flex items-center justify-between py-1 text-[11px] font-medium text-muted-foreground">
                                                <span>渠道尝试 ({state.attempts?.length ?? 0})</span>
                                                <span className="tabular-nums">总调用 {totalAttempts} 次 · 重试 {retries} 次</span>
                                            </div>
                                            {(state.attempts ?? []).map((attempt, index) => (
                                                <div key={`${attempt.round}-${index}`} className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 py-1 text-xs">
                                                    <span className="min-w-0 break-all">
                                                        #{attempt.round} {attempt.channel_name || 'Channel'}
                                                        {attempt.upstream_model && (
                                                            <span className="ml-1 font-mono text-[11px] text-muted-foreground">
                                                                ({attempt.upstream_model})
                                                            </span>
                                                        )}
                                                    </span>
                                                    <span className="shrink-0 tabular-nums text-muted-foreground">
                                                        {attempt.status} {attempt.latency_ms !== undefined ? `${attempt.latency_ms}ms` : ''}
                                                    </span>
                                                    {attempt.error_msg && (
                                                        <p className="w-full break-words text-[11px] text-destructive">{attempt.error_msg}</p>
                                                    )}
                                                </div>
                                            ))}
                                        </div>
                                    )}
                                </div>
                            </details>
                            {isAdmin && (
                                <Button
                                    variant="ghost"
                                    size="icon"
                                    className="size-11 shrink-0 self-start text-destructive transition-all duration-200 hover:scale-105 hover:text-destructive sm:size-8"
                                    disabled={stopping}
                                    onClick={(event) => { event.stopPropagation(); abortRunning(state); }}
                                    title={t('stop')}
                                    aria-label={t('stop')}
                                    aria-busy={stopping}
                                >
                                    {stopping ? <Loader2 className="size-4 animate-spin sm:size-3.5" /> : <X className="size-4 transition-transform duration-200 hover:scale-110 sm:size-3.5" />}
                                </Button>
                            )}
                        </div>
                    );
}
