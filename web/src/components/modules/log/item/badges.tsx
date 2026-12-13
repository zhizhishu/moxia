'use client';

import { useMemo } from 'react';
import { Eye, RotateCw } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { marketModelName } from '@/lib/model-aliases';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { stripUrls } from '../humanize';
import { ClientIcon } from '../../../../lib/client-icons';
import { formatTime } from './format';
import type { CardTranslations, LogPresentation } from './presentation';

type AuditHit = {
    channel_id: number; channel_name: string; model: string; trigger: string;
    verdict: string; score: number; finding_count: number;
};
type AuditBadge = { label: string; className: string; hit: AuditHit };

function auditVerdictStyle(verdict: string, t: (key: string) => string): { label: string; className: string } {
    switch (verdict) {
        case 'none': return { label: t('auditClean'), className: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300' };
        case 'unknown': return { label: t('auditInsufficient'), className: 'border-border/60 bg-muted/30 text-muted-foreground' };
        case 'low': return { label: t('auditLow'), className: 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-300' };
        case 'medium': return { label: t('auditMedium'), className: 'border-orange-500/30 bg-orange-500/10 text-orange-600 dark:text-orange-300' };
        default: return { label: t('auditHigh'), className: 'border-red-500/30 bg-red-500/10 text-red-600 dark:text-red-300' };
    }
}
function auditSourceLabel(trigger: string, t: (key: string) => string): string {
    const value = trigger.trim();
    if (value === 'manual') return t('auditSourceManual');
    if (value === 'schedule' || value === 'echo_mismatch') return t('auditSourceSchedule');
    return t('auditSourceUnknown');
}
// 只读本行自己的审计字段；本行没有主动结论 → 无徽标。
// 绝不回退到同渠道/同模型的定时快检快照，不拿渠道最近表现冒充本行检测。
function auditBadgeForLog(log: RelayLog, t: (key: string) => string): AuditBadge | undefined {
    const rowVerdict = log.model_audit_verdict?.trim() ?? '';
    if (!rowVerdict) return undefined;
    const trigger = log.model_audit_trigger ?? '';
    const style = auditVerdictStyle(rowVerdict, t);
    return {
        label: `${auditSourceLabel(trigger, t)} · ${style.label}`, className: style.className,
        hit: {
            channel_id: log.channel, channel_name: log.channel_name ?? '',
            model: log.actual_model_name?.trim() || log.request_model_name?.trim() || '',
            trigger, verdict: rowVerdict, score: log.model_audit_score ?? 0, finding_count: log.model_audit_finding_n ?? 0,
        },
    };
}

/** Return element slots rather than extra component boundaries: callers share the same header tree. */
export function useHeaderBadges(log: RelayLog, p: LogPresentation, canViewDetails: boolean, t: CardTranslations) {
    const actualModelDisplayName = marketModelName(log.actual_model_name) || log.actual_model_name;
    const requestModelDisplayName = marketModelName(log.request_model_name) || log.request_model_name;
    const upstreamEchoDisplayName = useMemo(() => {
        const raw = log.upstream_response_model?.trim() ?? '';
        return raw ? (marketModelName(raw) || raw) : '';
    }, [log.upstream_response_model]);
    const auditBadge = useMemo(() => auditBadgeForLog(log, t), [log, t]);
    const mcpBadgeSlot = log.request_source === 'mcp' ? (
        <Badge variant="secondary" className="shrink-0 border-0 bg-muted px-2 py-0 text-xs font-medium">MCP</Badge>
    ) : null;
    const autoRescueSlot = (p.hasMultipleAttempts && p.hasPartialFailure) ? (
        <Badge variant="secondary" className="shrink-0 gap-1 border-0 bg-amber-500/15 px-2 py-0 text-xs text-amber-700 dark:text-amber-300">
            <RotateCw className="size-3 opacity-80" />{t('autoRescue')}
        </Badge>
    ) : null;
    const clientSlot = p.clientLabel ? (
        <Popover>
            <PopoverTrigger asChild>
                <Badge variant="outline" role="button" tabIndex={0} data-compact="true" onClick={(e) => e.stopPropagation()}
                    onKeyDown={(e) => {
                        e.stopPropagation();
                        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); e.currentTarget.click(); }
                    }} title={p.clientLabel}
                    className="inline-flex min-h-0 min-w-0 max-w-full cursor-pointer items-center gap-1 overflow-visible whitespace-normal break-all border-violet-500/30 bg-violet-500/10 px-2 py-0 text-xs text-violet-600 dark:text-violet-300">
                    <ClientIcon client={log.request_user_agent || p.clientLabel} size={13} className="shrink-0" />
                    {p.clientLabel}
                </Badge>
            </PopoverTrigger>
            <PopoverContent align="start" className="w-72 p-3">
                <p className="text-xs font-medium text-foreground">{t('client')}</p>
                <p className="mt-1 break-all font-mono text-[11px] leading-5 text-muted-foreground">{stripUrls(log.request_user_agent)}</p>
            </PopoverContent>
        </Popover>
    ) : null;
    const auditSlot = auditBadge ? (
        <Popover>
            <PopoverTrigger asChild>
                <Badge variant="outline" role="button" tabIndex={0} data-compact="true" onClick={(e) => e.stopPropagation()}
                    onKeyDown={(e) => {
                        e.stopPropagation();
                        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); e.currentTarget.click(); }
                    }} className={cn('min-h-0 min-w-0 cursor-pointer overflow-visible whitespace-normal px-2 py-0 text-xs', auditBadge.className)}>
                    {auditBadge.label}
                </Badge>
            </PopoverTrigger>
            <PopoverContent align="start" className="w-80 p-3">
                <div className="space-y-2 text-xs">
                    <p className="font-medium text-foreground">{t('auditPrefix')} · {auditBadge.hit.channel_name || `渠道 ${auditBadge.hit.channel_id}`}</p>
                    <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
                        <span className="text-muted-foreground">{t('auditModel')}</span><span className="break-all">{auditBadge.hit.model}</span>
                        <span className="text-muted-foreground">{t('auditSource')}</span><span>{auditSourceLabel(auditBadge.hit.trigger, t)}</span>
                        <span className="text-muted-foreground">{t('auditRow')}</span><span className="break-all">#{log.id} · {formatTime(log.time)}</span>
                        {typeof auditBadge.hit.score === 'number' && <><span className="text-muted-foreground">{t('auditScore')}</span><span className="tabular-nums">{auditBadge.hit.score}</span></>}
                        {typeof auditBadge.hit.finding_count === 'number' && auditBadge.hit.finding_count > 0 && <><span className="text-muted-foreground">{t('auditFindings')}</span><span className="tabular-nums">{auditBadge.hit.finding_count}</span></>}
                    </div>
                    <div className="border-t border-border pt-2">
                        <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
                            <span className="text-muted-foreground">{t('sentModel')}</span><span className="break-all">{actualModelDisplayName || requestModelDisplayName}</span>
                            <span className="text-muted-foreground">{t('upstreamDeclared')}</span>
                            {upstreamEchoDisplayName ? (
                                <span className={cn('break-all', log.upstream_model_mismatch === true && 'font-medium text-amber-600 dark:text-amber-400')}>
                                    {upstreamEchoDisplayName}
                                    {log.upstream_model_mismatch === true && (log.upstream_mismatch_code === 'alias_variant' ? ` · ${t('echoAliasVariant')}` : ` · ${t('echoInconsistent')}`)}
                                    {log.upstream_model_mismatch === false && ` · ${t('echoConsistent')}`}
                                </span>
                            ) : <span className="text-muted-foreground/70">{t('upstreamSilent')}</span>}
                        </div>
                    </div>
                </div>
            </PopoverContent>
        </Popover>
    ) : null;
    const detailsSlot = canViewDetails ? <><Eye className="size-3.5" /><span className="hidden md:inline">{t('openDetails')}</span></> : null;
    return { mcpBadgeSlot, autoRescueSlot, clientSlot, auditSlot, detailsSlot };
}
