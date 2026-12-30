'use client';

import { ArrowDown, RotateCw } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { ChannelAttempt } from '@/api/endpoints/log';
import { getModelIcon } from '@/lib/model-icons';
import { marketModelName } from '@/lib/model-aliases';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { MonoSafeText, SafeText } from '@/components/common/SafeText';
import { attemptShowsOutputIncomplete } from '../output-incomplete';
import { attemptRouteLabel, attemptStatusBadgeClass, formatAttemptStatus, formatDuration } from './format';
import { attemptHTTP, attemptKind } from './attempt-evidence';

interface RetryBadgeWithPopoverProps {
    channelName: string;
    brandColor: string;
    attempts: ChannelAttempt[];
}

export function logAttemptLabel(status: ChannelAttempt['status'], t: (key: string) => string): string {
    if (status === 'resting' || status === 'risk_stop') return t(status);
    return formatAttemptStatus(status, t);
}

export function RetryBadgeWithPopover({ channelName, brandColor, attempts }: RetryBadgeWithPopoverProps) {
    const t = useTranslations('log.card');

    return (
        <Popover>
            <PopoverTrigger asChild>
                <Badge
                    variant="secondary"
                    role="button"
                    tabIndex={0}
                    data-compact="true"
                    onClick={(e) => e.stopPropagation()}
                    onKeyDown={(e) => {
                        // Activate locally without opening the card's detail dialog.
                        e.stopPropagation();
                        if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault();
                            e.currentTarget.click();
                        }
                    }}
                    className="min-h-0 min-w-0 max-w-[min(12rem,100%)] cursor-pointer px-2 py-0 text-xs"
                    style={{ backgroundColor: `${brandColor}15`, color: brandColor }}
                >
                    <RotateCw className="size-3 mr-1 opacity-80" />
                    <SafeText value={channelName} className="text-xs" />
                </Badge>
            </PopoverTrigger>
            <PopoverContent
                align="start"
                className="flex max-h-[min(24rem,calc(100dvh-2rem))] w-[min(20rem,calc(100vw-1rem))] max-w-[calc(100vw-1rem)] flex-col gap-1 overflow-y-auto rounded-lg border bg-card p-2 shadow-sm"
            >
                <p className="px-2 pt-1 text-xs font-medium text-foreground">{t('attemptDetails')}</p>
                {(() => {
                    // A late loser is never the selected result.
                    const parallel = attempts.some(a => attemptKind(a) === 'raceLost' || attemptKind(a) === 'racing');
                    let finalIdx = -1;
                    for (let i = attempts.length - 1; i >= 0; i--) {
                        if (attempts[i].status === 'success' && attempts[i].channel_id > 0) {
                            finalIdx = i;
                            break;
                        }
                    }
                    return attempts.map((attempt, idx) => (
                        <div key={idx} className="flex flex-col w-full">
                            <div className={cn(
                                "flex items-center gap-2 rounded-md px-3 py-2 transition-colors",
                                idx === finalIdx ? "bg-muted/60 ring-1 ring-primary/40" : "hover:bg-muted/50"
                            )}>
                                <span className="shrink-0 font-mono text-[10px] text-muted-foreground/70">#{idx + 1}</span>
                                <Badge className={cn(
                                    "h-5 shrink-0 px-2 text-[10px] font-bold uppercase shadow-none border-0",
                                    attemptKind(attempt) === 'raceLost' ? 'bg-muted text-muted-foreground' : attemptStatusBadgeClass(attempt.status)
                                )}>
                                    {attemptKind(attempt) === 'raceLost' ? t('raceLost') : logAttemptLabel(attempt.status, t)}
                                    {attemptKind(attempt) === 'racing' && ' · ' + t('racing')}
                                </Badge>
                                <div className="flex min-w-0 flex-col flex-1">
                                    <SafeText mode="wrap" value={attempt.channel_name} className="text-xs font-semibold text-foreground" />
                                    <div className="flex items-center gap-1">
                                        {(() => {
                                            const modelName = attempt.model_name || '';
                                            const { Avatar: AttemptAvatar } = getModelIcon(modelName);
                                            return AttemptAvatar ? <AttemptAvatar size={14} className="shrink-0" /> : null;
                                        })()}
                                        <MonoSafeText
                                            mode="wrap"
                                            value={`${marketModelName(attempt.model_name)} · ${attemptHTTP(attempt)} ${formatDuration(attempt.duration)}`}
                                            className="text-[10px] text-muted-foreground"
                                        />
                                    </div>
                                    {attempt.msg && attemptKind(attempt) !== 'raceLost' && attempt.status !== 'success' && (
                                        <MonoSafeText
                                            mode="wrap" value={attempt.msg}
                                            className={cn("text-[10px]", attempt.status === 'failed' ? "text-destructive/90" : "text-amber-600 dark:text-amber-400")}
                                        />
                                    )}
                                    {attempt.upstream_path && <MonoSafeText mode="wrap" value={attempt.upstream_path} className="text-[10px] text-muted-foreground" />}
                                    {attempt.proxy_used && <MonoSafeText mode="wrap" value={attemptRouteLabel(attempt)} className="text-[10px] text-amber-600 dark:text-amber-400" />}
                                    {attemptShowsOutputIncomplete(attempts, idx) && (
                                        <Badge variant="outline" data-output-incomplete="" className="h-5 w-fit shrink-0 border-0 bg-muted px-2 text-[10px] font-normal text-muted-foreground">
                                            {t('outputIncomplete')}
                                        </Badge>
                                    )}
                                </div>
                            </div>
                            {idx < attempts.length - 1 && !parallel && <div className="flex justify-center py-1"><ArrowDown className="size-3 text-muted-foreground/30" /></div>}
                        </div>
                    ));
                })()}
            </PopoverContent>
        </Popover>
    );
}
