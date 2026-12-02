'use client';

import { AlertCircle, ChevronDown, ChevronUp, RotateCw } from 'lucide-react';
import { motion, AnimatePresence } from 'motion/react';
import type { RelayLog } from '@/api/endpoints/log';
import { getModelIcon } from '@/lib/model-icons';
import { marketModelName } from '@/lib/model-aliases';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { CopyIconButton } from '@/components/common/CopyButton';
import { ErrorSafeText, MonoSafeText, SafeText } from '@/components/common/SafeText';
import { attemptShowsOutputIncomplete } from '../output-incomplete';
import { attemptStatusBadgeClass, formatAttemptStatus, formatDuration } from './format';
import type { CardTranslations, LogPresentation } from './presentation';

export function Diagnostics({ log, p, t, isDiagnosticExpanded, setIsDiagnosticExpanded }: {
    log: RelayLog; p: LogPresentation; t: CardTranslations;
    isDiagnosticExpanded: boolean; setIsDiagnosticExpanded: (expanded: boolean) => void;
}) {
    const { hasError, hasPartialFailure, shouldShowAttempts, hasMultipleAttempts, attemptCount, attempts } = p;
    if (!(hasError || hasPartialFailure || shouldShowAttempts)) return null;
    return (
        <div className={cn(
            "flex-initial min-h-0 flex flex-col rounded-lg border overflow-hidden max-h-64 md:max-h-[40%]",
            hasError ? "bg-destructive/5 border-destructive/20" : hasPartialFailure ? "bg-amber-500/5 border-amber-500/20" : "bg-secondary/30 border-border/50"
        )}>
            <div className={cn(
                "flex items-center gap-2 px-3 py-2.5 shrink-0 cursor-pointer select-none hover:bg-muted/50 transition-colors",
                hasError && "hover:bg-destructive/10", hasPartialFailure && "hover:bg-amber-500/10"
            )} onClick={() => setIsDiagnosticExpanded(!isDiagnosticExpanded)}>
                {hasError ? <AlertCircle className="size-4 text-destructive" /> : hasPartialFailure ? <AlertCircle className="size-4 text-amber-600 dark:text-amber-300" /> : <RotateCw className="size-4 text-muted-foreground" />}
                <span className={cn("text-sm font-medium", hasError ? "text-destructive" : hasPartialFailure ? "text-amber-700 dark:text-amber-300" : "text-secondary-foreground")}>
                    {hasError ? t('errorInfo') : hasPartialFailure ? t('warningInfo') : t('retryDetails')}
                </span>
                <div className="ml-auto flex min-w-0 items-center gap-2">
                    {hasMultipleAttempts && (
                        <Badge variant="outline" className={cn("text-xs border-0", hasError ? "bg-destructive/10 text-destructive" : hasPartialFailure ? "bg-amber-500/10 text-amber-700 dark:text-amber-300" : "bg-secondary text-secondary-foreground")}>
                            {attemptCount} {t('attempts')}
                        </Badge>
                    )}
                    {isDiagnosticExpanded ? <ChevronUp className="size-4 text-muted-foreground" /> : <ChevronDown className="size-4 text-muted-foreground" />}
                </div>
            </div>
            <AnimatePresence initial={false}>
                {isDiagnosticExpanded && (
                    <motion.div initial={{ height: 0, opacity: 0 }} animate={{ height: "auto", opacity: 1 }} exit={{ height: 0, opacity: 0 }}
                        transition={{ duration: 0.2, ease: "easeInOut" }} className="overflow-hidden flex flex-col min-h-0">
                        <div className="flex-1 overflow-auto p-2.5 md:p-3 flex flex-col gap-4">
                            {hasError && (
                                <div className="relative min-w-0 pl-1">
                                    <div className="absolute right-0 top-0"><CopyIconButton text={log.error ?? ''}
                                        className="p-1 rounded-md text-destructive/60 hover:text-destructive hover:bg-destructive/10 transition-colors"
                                        copyIconClassName="size-4" checkIconClassName="size-4" /></div>
                                    <ErrorSafeText value={log.error} className="block pr-8 text-sm" />
                                </div>
                            )}
                            {shouldShowAttempts && (
                                <div className="flex min-w-0 flex-col gap-2">
                                    {attempts.map((attempt, idx) => (
                                        <div key={idx} className={cn(
                                            "text-xs p-2.5 rounded-xl border transition-colors flex min-w-0 flex-col gap-2",
                                            attempt.status === 'success' ? "bg-primary/5 border-primary/20 hover:bg-primary/10" : "bg-destructive/5 border-destructive/20 hover:bg-destructive/10"
                                        )}>
                                            <div className="flex min-w-0 flex-col gap-1 sm:flex-row sm:items-start sm:gap-2">
                                                <Badge className={cn("h-5 w-fit shrink-0 px-1.5 text-[10px] font-bold uppercase shadow-none border-0", attemptStatusBadgeClass(attempt.status))}>
                                                    {formatAttemptStatus(attempt.status, t)}
                                                </Badge>
                                                {attemptShowsOutputIncomplete(attempts, idx) && <Badge variant="outline" data-output-incomplete="" className="h-5 w-fit shrink-0 border-0 bg-muted px-1.5 text-[10px] font-normal text-muted-foreground">{t('outputIncomplete')}</Badge>}
                                                <SafeText mode="wrap" value={attempt.channel_name} className="min-w-0 text-xs font-semibold text-foreground sm:flex-1" />
                                                <div className="flex min-w-0 items-center gap-1 sm:flex-1">
                                                    {(() => {
                                                        const modelName = attempt.model_name || log.actual_model_name || log.request_model_name || '';
                                                        const { Avatar: AttemptAvatar } = getModelIcon(modelName);
                                                        return AttemptAvatar ? <AttemptAvatar size={14} className="shrink-0" /> : null;
                                                    })()}
                                                    <MonoSafeText mode="wrap" value={marketModelName(attempt.model_name)} className="min-w-0 text-[11px] text-muted-foreground" />
                                                </div>
                                                {attempt.upstream_path && <MonoSafeText mode="wrap" value={attempt.upstream_path} className="min-w-0 text-[11px] text-muted-foreground sm:flex-1" />}
                                                <MonoSafeText value={`#${attempt.attempt_num || idx + 1} - ${formatDuration(attempt.duration)}`} className="shrink-0 text-[11px] text-muted-foreground" />
                                            </div>
                                            {attempt.msg && <ErrorSafeText value={attempt.msg} className="block min-w-0 border-l-2 border-destructive/30 pl-2 text-[11px] text-destructive/90" />}
                                        </div>
                                    ))}
                                </div>
                            )}
                        </div>
                    </motion.div>
                )}
            </AnimatePresence>
        </div>
    );
}

export function TechnicalDetails({ items, isTechExpanded, setIsTechExpanded }: {
    items: LogPresentation['techMeta']; isTechExpanded: boolean; setIsTechExpanded: (expanded: boolean) => void;
}) {
    if (items.length === 0) return null;
    return (
        <div className="shrink-0 rounded-lg border border-border/50 bg-muted/20 overflow-hidden">
            <div className="flex cursor-pointer select-none items-center gap-2 px-3 py-2.5 transition-colors hover:bg-muted/50" onClick={() => setIsTechExpanded(!isTechExpanded)}>
                <AlertCircle className="size-4 text-muted-foreground" /><span className="text-sm font-medium text-muted-foreground">技术详情（给技术同学排查用）</span>
                <div className="ml-auto">{isTechExpanded ? <ChevronUp className="size-4 text-muted-foreground" /> : <ChevronDown className="size-4 text-muted-foreground" />}</div>
            </div>
            <AnimatePresence initial={false}>
                {isTechExpanded && (
                    <motion.div initial={{ height: 0, opacity: 0 }} animate={{ height: "auto", opacity: 1 }} exit={{ height: 0, opacity: 0 }}
                        transition={{ duration: 0.2, ease: "easeInOut" }} className="overflow-hidden">
                        <div className="grid grid-cols-1 gap-2 p-2.5 sm:grid-cols-2">
                            {items.map((item) => (
                                <div key={item.label} className="min-w-0 rounded-lg border border-border/60 bg-card/50 px-2.5 py-1.5">
                                    <div className="text-[10px] uppercase tracking-wide text-muted-foreground">{item.label}</div>
                                    <MonoSafeText mode="wrap" value={item.value} className="mt-0.5 block text-[11px] text-foreground/80" />
                                </div>
                            ))}
                        </div>
                    </motion.div>
                )}
            </AnimatePresence>
        </div>
    );
}
