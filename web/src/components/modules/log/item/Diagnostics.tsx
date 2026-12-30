'use client';

import { AlertCircle, ChevronDown, ChevronUp, RotateCw } from 'lucide-react';
import { motion, AnimatePresence } from 'motion/react';
import type { RelayLog } from '@/api/endpoints/log';
import { getModelIcon } from '@/lib/model-icons';
import { marketModelName } from '@/lib/model-aliases';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { CopyIconButton } from '@/components/common/CopyButton';
import { MonoSafeText, SafeText } from '@/components/common/SafeText';
import { attemptShowsOutputIncomplete } from '../output-incomplete';
import { logAttemptLabel } from './RetryBadgeWithPopover';
import { attemptStatusBadgeClass, formatDuration } from './format';
import type { CardTranslations, LogPresentation } from './presentation';
import { attemptHTTP, attemptKind, cancellationKind } from './attempt-evidence';

export function Diagnostics({ log, p, t, isDiagnosticExpanded, setIsDiagnosticExpanded }: {
    log: RelayLog; p: LogPresentation; t: CardTranslations;
    isDiagnosticExpanded: boolean; setIsDiagnosticExpanded: (expanded: boolean) => void;
}) {
    const { hasError, hasPartialFailure, shouldShowAttempts, hasMultipleAttempts, attemptCount, attempts } = p;
    const blocked = log.error_code === 'moxia_request_audit_blocked';
    const canceled = cancellationKind(log);
    if (!(blocked || canceled || hasError || hasPartialFailure || shouldShowAttempts)) return null;
    return (
        <div className={cn(
            "flex-initial min-h-0 flex flex-col rounded-lg border overflow-hidden md:max-h-[40%]",
            hasError ? "bg-destructive/5 border-destructive/20" : hasPartialFailure ? "bg-amber-500/5 border-amber-500/20" : "bg-secondary/30 border-border/50"
        )}>
            <div className="flex min-w-0 shrink-0 items-center gap-2 px-3">
                <button type="button" aria-expanded={isDiagnosticExpanded} className="flex min-h-11 min-w-0 flex-1 items-center gap-2 text-left text-sm font-medium"
                    onClick={() => setIsDiagnosticExpanded(!isDiagnosticExpanded)}>
                    {hasError || hasPartialFailure ? <AlertCircle className="size-4 shrink-0" /> : <RotateCw className="size-4 shrink-0" />}
                    {canceled ? t(canceled) : hasError ? t('errorInfo') : hasPartialFailure ? t('warningInfo') : t('attemptDetails')}
                    {hasMultipleAttempts && <span className="ml-auto text-xs font-normal text-muted-foreground">{attemptCount} {t('attempts')}</span>}
                    {isDiagnosticExpanded ? <ChevronUp className="size-4 shrink-0" /> : <ChevronDown className="size-4 shrink-0" />}
                </button>
                {blocked && Number.isSafeInteger(log.id) && <button type="button" className="min-h-11 text-xs text-primary hover:underline" onClick={() => {
                    void import('../../risk-audit/risk-audit-preset').then(({ openAuditRecords }) => openAuditRecords(log.id));
                }}>{t('auditRecords')}</button>}
            </div>
            <AnimatePresence initial={false}>
                {isDiagnosticExpanded && (
                    <motion.div initial={{ height: 0, opacity: 0 }} animate={{ height: "auto", opacity: 1 }} exit={{ height: 0, opacity: 0 }}
                        transition={{ duration: 0.2, ease: "easeInOut" }} className="overflow-hidden flex flex-col min-h-0">
                        <div className="flex flex-col gap-4 p-3 md:flex-1 md:overflow-auto">
                            {hasError && (
                                <div className="relative min-w-0 pl-1">
                                    <div className="absolute right-0 top-0"><CopyIconButton text={log.error ?? ''}
                                        className="p-1 rounded-md text-destructive/60 hover:text-destructive hover:bg-destructive/10 transition-colors"
                                        copyIconClassName="size-4" checkIconClassName="size-4" /></div>
                                    <SafeText mode="wrap" value={log.error} className="block pr-8 text-sm" />
                                </div>
                            )}
                            {shouldShowAttempts && (
                                <div className="flex min-w-0 flex-col gap-2">
                                    {attempts.map((attempt, idx) => {
                                        const kind = attemptKind(attempt);
                                        const http = attemptHTTP(attempt);
                                        return (
                                        <div key={idx} className={cn(
                                            "text-xs p-3 rounded-xl border transition-colors flex min-w-0 flex-col gap-2",
                                            kind === 'raceLost' || (attempt.status !== 'failed' && attempt.status !== 'success')
                                                ? 'bg-muted/50' : attempt.status === 'success' ? 'bg-primary/5' : 'bg-destructive/5'
                                        )}>
                                            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                                                <Badge className={cn('h-5 w-fit shrink-0 border-0 px-2 text-[11px] font-medium shadow-none',
                                                    kind === 'raceLost' ? 'bg-muted text-muted-foreground' : attemptStatusBadgeClass(attempt.status))}>
                                                    {kind === 'raceLost' ? t(kind) : logAttemptLabel(attempt.status, t)}
                                                </Badge>
                                                {kind && kind !== 'raceLost' && <span className="text-muted-foreground">{t(kind)}</span>}
                                                {http && <span className="font-mono">{http}</span>}
                                                <MonoSafeText value={`#${attempt.attempt_num || idx + 1} - ${formatDuration(attempt.duration)}`} className="ml-auto shrink-0 text-[11px] text-muted-foreground" />
                                                {attemptShowsOutputIncomplete(attempts, idx) && <Badge variant="outline" data-output-incomplete="" className="h-5 w-fit shrink-0 border-0 bg-muted px-2 text-[10px] font-normal text-muted-foreground">{t('outputIncomplete')}</Badge>}
                                                <SafeText mode="wrap" value={attempt.channel_name} className="min-w-0 text-xs font-semibold text-foreground md:flex-1" />
                                                <div className="flex min-w-0 items-center gap-1 md:flex-1">
                                                    {(() => {
                                                        const modelName = attempt.model_name || log.actual_model_name || log.request_model_name || '';
                                                        const { Avatar: AttemptAvatar } = getModelIcon(modelName);
                                                        return AttemptAvatar ? <AttemptAvatar size={14} className="shrink-0" /> : null;
                                                    })()}
                                                    <MonoSafeText mode="wrap" value={marketModelName(attempt.model_name)} className="min-w-0 text-[11px] text-muted-foreground" />
                                                </div>
                                                {attempt.upstream_path && <MonoSafeText mode="wrap" value={attempt.upstream_path} className="min-w-0 text-[11px] text-muted-foreground md:flex-1" />}
                                            </div>
                                            {attempt.msg && kind !== 'raceLost' && <div className="flex min-w-0 items-start gap-2">
                                                <SafeText mode="wrap" value={attempt.msg} className="min-w-0 flex-1 text-xs text-foreground" />
                                                <CopyIconButton text={attempt.msg} className="size-11 shrink-0 justify-center" />
                                            </div>}
                                        </div>
                                    ); })}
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
            <div className="flex cursor-pointer select-none items-center gap-2 px-4 py-3 transition-colors hover:bg-muted/50" onClick={() => setIsTechExpanded(!isTechExpanded)}>
                <AlertCircle className="size-4 text-muted-foreground" /><span className="text-sm font-medium text-muted-foreground">技术详情</span>
                <div className="ml-auto">{isTechExpanded ? <ChevronUp className="size-4 text-muted-foreground" /> : <ChevronDown className="size-4 text-muted-foreground" />}</div>
            </div>
            <AnimatePresence initial={false}>
                {isTechExpanded && (
                    <motion.div initial={{ height: 0, opacity: 0 }} animate={{ height: "auto", opacity: 1 }} exit={{ height: 0, opacity: 0 }}
                        transition={{ duration: 0.2, ease: "easeInOut" }} className="overflow-hidden">
                        <div className="grid grid-cols-1 gap-2 p-3 md:grid-cols-2">
                            {items.map((item) => (
                                <div key={item.label} className="min-w-0 rounded-lg border border-border/60 bg-card/50 px-3 py-2">
                                    <div className="text-[10px] uppercase tracking-wide text-muted-foreground">{item.label}</div>
                                    <MonoSafeText mode="wrap" value={item.value} className="mt-1 block text-[11px] text-foreground/80" />
                                </div>
                            ))}
                        </div>
                    </motion.div>
                )}
            </AnimatePresence>
        </div>
    );
}
