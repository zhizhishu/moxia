import type { ReactNode } from 'react';
import { Brain, Clock, DollarSign, KeyRound, User, Zap } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { cn } from '@/lib/utils';
import { MonoSafeText } from '@/components/common/SafeText';
import { formatDuration, formatTime, formatTokensSummary, latencyTextColor, maskSensitive } from './format';
import type { CardTranslations, LogPresentation } from './presentation';

export function renderCardSummary(log: RelayLog, p: LogPresentation, canViewDetails: boolean, sensitiveVisible: boolean, tpsSlot: ReactNode, t: CardTranslations) {
    const { isModelTest, reasoningEffort, requestAPIKeyName, userName } = p;
    return (
        <div className="flex min-w-0 flex-col gap-2.5 md:gap-3 text-xs tabular-nums text-muted-foreground">
            <div data-log-row="3" className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
                    <span className="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap">
                        <Clock className="size-3.5 shrink-0 text-muted-foreground" /><span>{formatTime(log.time)}</span>
                    </span>
                    {log.request_ip?.trim() && (
                        <span className="inline-flex min-w-0 items-center gap-1.5">
                            <span className="shrink-0 text-muted-foreground/60">·</span>
                            <span className="min-w-0 break-all font-mono" title={log.request_ip.trim()}>{log.request_ip.trim()}</span>
                        </span>
                    )}
                </div>
                {!isModelTest && (
                    <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
                        <span className="min-w-0 break-words" title={formatTokensSummary(log)}>{formatTokensSummary(log)}</span>
                        {reasoningEffort && (
                            <span className="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap">
                                <span className="text-muted-foreground/60">·</span><Brain className="size-3.5 shrink-0 text-muted-foreground" />
                                <span>{t('thinking')} {reasoningEffort}</span>
                            </span>
                        )}
                    </div>
                )}
                {isModelTest && reasoningEffort && (
                    <div className="flex min-w-0 shrink-0 items-center gap-1 whitespace-nowrap">
                        <Brain className="size-3.5 shrink-0 text-muted-foreground" /><span>{t('thinking')} {reasoningEffort}</span>
                    </div>
                )}
            </div>
            <div data-log-row="4" className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
                    <span className={cn("inline-flex shrink-0 items-center gap-1 whitespace-nowrap font-medium", latencyTextColor(log.ftut, 1500, 4000))}
                        title={`${t('firstToken')} ${Number.isFinite(log.ftut) && log.ftut > 0 ? formatDuration(log.ftut) : '--'}`}>
                        <Zap className="size-3.5 shrink-0" /><span>{t('firstToken')} {Number.isFinite(log.ftut) && log.ftut > 0 ? formatDuration(log.ftut) : '--'}</span>
                    </span>
                    <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
                        <span className="text-muted-foreground/60">·</span>
                        <span className={cn("inline-flex items-center gap-1 font-medium", latencyTextColor(log.use_time, 5000, 15000))}
                            title={`${t('totalTime')} ${formatDuration(log.use_time)}`}>
                            <Clock className="size-3.5 shrink-0 text-muted-foreground" /><span>{t('totalTime')} {formatDuration(log.use_time)}</span>
                        </span>
                    </span>
                    {tpsSlot}
                    {!isModelTest && (
                        <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
                            <span className="text-muted-foreground/60">·</span>
                            <span className="inline-flex items-center gap-1 font-medium tabular-nums text-emerald-600 dark:text-emerald-400" title={`$${Number(log.cost || 0).toFixed(6)}`}>
                                <DollarSign className="size-3.5 shrink-0 text-emerald-500" /><span>{Number(log.cost) > 0 ? `$${Number(log.cost).toFixed(6)}` : '$0.000000'}</span>
                            </span>
                        </span>
                    )}
                </div>
                {(requestAPIKeyName || (canViewDetails && userName)) && (
                    <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
                        {requestAPIKeyName && (
                            <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
                                <KeyRound className="size-3.5 shrink-0 text-muted-foreground" />
                                <MonoSafeText value={maskSensitive(requestAPIKeyName, sensitiveVisible)} className="max-w-[140px] truncate" />
                            </span>
                        )}
                        {canViewDetails && userName && (
                            <span className="inline-flex min-w-0 items-center gap-1">
                                {requestAPIKeyName && <span className="shrink-0 text-muted-foreground/60">·</span>}
                                <User className="size-3.5 shrink-0 text-muted-foreground" /><span className="min-w-0 max-w-[120px] truncate" title={userName}>{userName}</span>
                            </span>
                        )}
                    </div>
                )}
            </div>
        </div>
    );
}
