'use client';

import type { ReactNode } from 'react';
import { ArrowRight, Pin, type LucideIcon } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { RelayLog, ChannelAttempt } from '@/api/endpoints/log';
import { marketModelName } from '@/lib/model-aliases';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { MonoSafeText, SafeText } from '@/components/common/SafeText';
import { describeEchoComparison } from '../humanize';
import { ExpandableValue } from '../ExpandableValue';
import { useAuthStore } from '@/api/endpoints/user';
import { RetryBadgeWithPopover, logAttemptLabel } from './RetryBadgeWithPopover';
import { attemptKind } from './attempt-evidence';
import { OUTPUT_INCOMPLETE_BADGE_CLASS, shouldShowFastServiceTier } from './format';

export function routeTrail(attempts: ChannelAttempt[], t: (key: string) => string) {
    const parallel = attempts.some(a => ['racing', 'raceLost'].includes(attemptKind(a) ?? ''));
    return attempts.map((attempt, index) => {
        const code = attempt.http_status || attempt.msg?.match(/(?:^\s*|\b(?:http(?:\/[\d.]+)?|status(?:[ _]code)?)\s*[:=]?\s*)([1-5]\d\d)\b/i)?.[1];
        const kind = attemptKind(attempt);
        const status = kind === 'raceLost' ? t('raceLost') : [kind === 'racing' ? t('racing') : '', code || logAttemptLabel(attempt.status, t)].filter(Boolean).join(' ');
        const elapsed = (parallel || index < attempts.length - 1) && attempt.duration > 0
            ? ' · ' + (attempt.duration < 1000 ? attempt.duration + 'ms' : Number((attempt.duration / 1000).toFixed(1)) + 's') : '';
        return [attempt.channel_name, status].filter(Boolean).join(' ') + elapsed;
    }).join(parallel ? '  /  ' : ' → ');
}

interface LogRouteHeaderProps {
    variant: 'card' | 'detail';
    log: RelayLog;
    attempts: ChannelAttempt[];
    brandColor: string;
    hasMultipleAttempts: boolean;
    StatusIcon: LucideIcon;
    statusLabel: string;
    statusToneClass: string;
    outputIncomplete?: boolean;
    requestEndpointLabel: string;
    endpointTitle: string;
    upstreamPaths: string[];
    upstreamPathTitle: string;
    autoRescueSlot?: ReactNode;
    identitySlot?: ReactNode;
    clientSlot?: ReactNode;
    auditSlot?: ReactNode;
    passiveSlot?: ReactNode;
    detailsSlot?: ReactNode;
}

/** Shared route atoms; card uses a two-row grid, detail uses wrapping inline layout. */
export function LogRouteHeader({
    variant, log, attempts, brandColor, hasMultipleAttempts, StatusIcon, statusLabel,
    statusToneClass, outputIncomplete, requestEndpointLabel, endpointTitle,
    upstreamPaths, upstreamPathTitle, autoRescueSlot, identitySlot, clientSlot, auditSlot, passiveSlot, detailsSlot,
}: LogRouteHeaderProps) {
    const t = useTranslations('log.card');
    const admin = useAuthStore((state) => state.user?.role === 'admin');
    const trail = admin && attempts.length > 1 ? (
        <span data-route-trail="" className="min-w-0 break-words text-xs tabular-nums text-muted-foreground [overflow-wrap:anywhere]">
            {routeTrail(attempts, t)}
        </span>
    ) : null;
    const isCard = variant === 'card';
    const textMode = isCard ? 'truncate' : 'wrap';
    const requestModelDisplayName = marketModelName(log.request_model_name) || log.request_model_name;
    const actualModelDisplayName = marketModelName(log.actual_model_name) || log.actual_model_name;
    const upstreamEchoName = log.upstream_response_model?.trim() ?? '';
    const upstreamEchoDisplayName = upstreamEchoName ? (marketModelName(upstreamEchoName) || upstreamEchoName) : '';
    const statusBadge = (
        <Badge variant="secondary" className={cn(
            "gap-1 border-0 text-xs", isCard ? "shrink-0 px-2 py-0" : "px-2 py-1", statusToneClass
        )}>
            <StatusIcon className={isCard ? "size-4" : "size-3.5"} />
            {statusLabel}
        </Badge>
    );
    const outputIncompleteBadge = outputIncomplete ? (
        <Badge variant="outline" data-output-incomplete="" title={t('outputIncompleteExplain')} className={cn(
            "shrink-0 whitespace-nowrap text-xs", OUTPUT_INCOMPLETE_BADGE_CLASS, isCard ? "px-2 py-0" : "px-2 py-1"
        )}>
            {t('outputIncomplete')}
        </Badge>
    ) : null;
    const endpointBadge = requestEndpointLabel ? (
        <Badge variant="outline" className={cn(
            "min-w-0 shrink text-xs font-mono",
            isCard ? "max-w-[14rem] border-border/70 bg-muted/40 px-2 py-0" : "max-w-[16rem] border-border/70 bg-muted/40 px-2 py-1"
        )} title={endpointTitle}>
            <MonoSafeText value={requestEndpointLabel} className="text-xs" />
        </Badge>
    ) : null;
    const upstreamPathBadge = upstreamPaths.length > 0 ? (
        <Badge variant="outline" className={cn(
            "min-w-0 shrink text-xs font-mono",
            isCard ? "max-w-[14rem] border-border/70 bg-muted/40 px-2 py-0" : "max-w-[16rem] border-border/70 bg-muted/40 px-2 py-1"
        )} title={upstreamPathTitle}>
            <MonoSafeText value={upstreamPaths[0]} className="text-xs" />
        </Badge>
    ) : null;
    const requestModelText = (
        <ExpandableValue label={t('requestModelLabel')} value={log.request_model_name} className="min-w-0 font-semibold text-card-foreground">
            <SafeText mode={textMode} value={requestModelDisplayName}
                title={requestModelDisplayName === log.request_model_name ? undefined : log.request_model_name}
                className="font-semibold text-card-foreground" />
        </ExpandableValue>
    );
    // Channel identity is absent from normal-user summaries; never synthesize it.
    const channelArrow = log.channel_name ? <ArrowRight className="size-4 shrink-0 text-muted-foreground/50" /> : null;
    const channelBadge = log.channel_name ? (
        hasMultipleAttempts ? (
            <RetryBadgeWithPopover channelName={log.channel_name} brandColor={brandColor} attempts={attempts} />
        ) : (
            <Badge variant="secondary" className="min-w-0 max-w-[min(12rem,100%)] px-2 py-0 text-xs"
                style={{ backgroundColor: `${brandColor}15`, color: brandColor }}>
                <SafeText value={log.channel_name} className="text-xs" />
            </Badge>
        )
    ) : null;
    const channelGroup = log.channel_name ? (<>{channelArrow}{channelBadge}</>) : null;
    const actualModelText = (
        <ExpandableValue label={t('actualModelLabel')} value={log.actual_model_name} className="min-w-0 text-muted-foreground">
            <SafeText mode={textMode} value={actualModelDisplayName}
                title={actualModelDisplayName === log.actual_model_name ? undefined : log.actual_model_name}
                className="text-muted-foreground" />
        </ExpandableValue>
    );
    const showEcho = Boolean(log.channel_name) || Boolean(upstreamEchoName) || typeof log.upstream_model_mismatch === 'boolean';
    const mappedByUs = Boolean(log.request_model_name && log.actual_model_name && log.request_model_name !== log.actual_model_name);
    const echo = describeEchoComparison(log, (value) => marketModelName(value ?? ''));
    const echoTone = echo.tone;
    const familyVerdict = log.model_family_verdict?.trim() ?? '';
    const echoState = !upstreamEchoName ? 'silent' : (echoTone === 'trusted' || echoTone === 'equivalent' || log.upstream_model_mismatch === false) ? 'match' : 'mismatch';
    const echoComparison = echo.showComparison ? (
        <span className={cn(
            "inline-flex min-w-0 items-center gap-1 text-xs",
            echoTone === 'cross-family' ? "text-red-600 dark:text-red-300"
                : echoTone === 'alias-variant' ? "text-muted-foreground" : "text-amber-700 dark:text-amber-300"
        )} title={echoTone === 'cross-family'
            ? t('familyReplacedHint', { requested: echo.fromRaw, echo: echo.toRaw })
            : t('echoMismatchHint', { model: echo.toRaw })}>
            <SafeText value={echo.fromLabel} mode="wrap" className="min-w-0 text-xs" />
            <ArrowRight className="size-3.5 shrink-0" />
            <SafeText value={echo.toLabel} mode="wrap" className="min-w-0 text-xs font-medium" />
        </span>
    ) : null;
    const echoGroup = showEcho ? (
        <span data-echo-state={echoState} data-echo-tone={echoTone} data-upstream-echo={upstreamEchoName}
            data-family-verdict={familyVerdict} className="inline-flex min-w-0 flex-wrap items-center gap-2">
            {echoTone === 'trusted' ? (
                <SafeText value={echo.vendorPrefix ? `${echo.vendorPrefix}${t('vendorModelSeparator')}${echo.modelName}` : echo.modelName}
                    mode="wrap" title={t('familyTrustedHint')} className="text-xs text-emerald-700 dark:text-emerald-300" />
            ) : echoTone === 'equivalent' ? (
                <SafeText value={echo.toLabel || upstreamEchoDisplayName} mode="wrap" title={t('echoConsistent')} className="text-xs text-muted-foreground" />
            ) : echoTone === 'cross-family' ? (
                <>
                    {echoComparison}
                    <Badge variant="outline" className={cn(
                        "overflow-visible whitespace-normal break-words border-red-500/40 bg-red-500/10 text-xs text-red-600 dark:text-red-300",
                        isCard ? "px-2 py-0" : "px-2 py-1"
                    )} title={t('familyReplacedHint', { requested: echo.fromRaw, echo: echo.toRaw })}>
                        {t('familyReplaced')}
                    </Badge>
                </>
            ) : echoTone === 'alias-variant' ? (
                <>
                    {echoComparison}
                    <Badge variant="outline" className={cn(
                        "overflow-visible whitespace-normal break-words border-border/60 bg-muted/30 text-xs font-normal text-muted-foreground",
                        isCard ? "px-2 py-0" : "px-2 py-1"
                    )} title={t('echoAliasVariantHint', { model: echo.toRaw })}>
                        {t('echoAliasVariant')}
                    </Badge>
                </>
            ) : echoTone === 'name-mismatch' ? (
                <>
                    {!familyVerdict && mappedByUs && (
                        <Badge variant="outline" className={cn(
                            "border-border/60 bg-muted/30 text-xs font-normal text-muted-foreground",
                            isCard ? "px-2 py-0" : "px-2 py-1"
                        )} title={t('mappedByUs')}>
                            {t('mappedByUs')}
                        </Badge>
                    )}
                    {echoComparison}
                    <Popover>
                        <PopoverTrigger asChild>
                            <Badge variant="outline" role="button" tabIndex={0}
                                data-compact="true"
                                onClick={(e) => e.stopPropagation()}
                                onKeyDown={(e) => {
                                    e.stopPropagation();
                                    if (e.key === 'Enter' || e.key === ' ') {
                                        e.preventDefault();
                                        e.currentTarget.click();
                                    }
                                }}
                                className={cn(
                                    "min-h-0 min-w-0 cursor-pointer overflow-visible whitespace-normal break-words border-amber-500/40 bg-amber-500/10 text-xs text-amber-800 dark:text-amber-200",
                                    isCard ? "px-2 py-0" : "px-2 py-1"
                                )}>
                                {t('echoMismatch')}
                            </Badge>
                        </PopoverTrigger>
                        <PopoverContent align="start" className="w-72 p-3">
                            <p className="text-xs font-medium text-foreground">{t('echoMismatch')}</p>
                            <div className="mt-1 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-[11px]">
                                <span className="text-muted-foreground">{t('sentModel')}</span>
                                <span className="break-all">{echo.fromLabel || echo.fromRaw}</span>
                                <span className="text-muted-foreground">{t('upstreamEcho')}</span>
                                <span className="break-all text-amber-700 dark:text-amber-300">{echo.toLabel || echo.toRaw}</span>
                            </div>
                            {echo.toRaw && (
                                <p className="mt-2 border-t border-border pt-2 text-[11px] leading-5 text-muted-foreground">
                                    {t('echoMismatchHint', { model: echo.toRaw })}
                                </p>
                            )}
                        </PopoverContent>
                    </Popover>
                </>
            ) : upstreamEchoName ? (
                <SafeText value={upstreamEchoDisplayName} mode="wrap" title={t('upstreamEcho')} className="text-xs text-muted-foreground" />
            ) : (
                <span className="min-w-0 truncate text-xs text-muted-foreground/60" title={t('upstreamSilent')}>{t('upstreamSilent')}</span>
            )}
        </span>
    ) : null;
    const streamBadge = log.is_stream !== undefined ? (
        <Badge variant="outline" className="shrink-0 text-xs border-border/60 bg-muted/30 px-2 py-0">
            {log.is_stream ? t('stream') : t('nonStream')}
        </Badge>
    ) : null;
    const fastBadge = shouldShowFastServiceTier(log.request_service_tier) ? (
        <Badge variant="outline" className="shrink-0 text-xs border-border/60 bg-muted/30 px-2 py-0"
            title={t('fastBadgeTitle', { tier: log.request_service_tier ?? '', upstream: log.upstream_service_tier || t('fastUpstreamMissing') })}>
            {t('fastBadge')}
        </Badge>
    ) : null;
    const stickyPin = log.attempts?.some(a => a.sticky) ? <Pin className="size-4 shrink-0 text-amber-500" /> : null;
    if (isCard) {
        const hasEchoEvidence = Boolean(echoGroup || auditSlot || passiveSlot);
        // 卡片 = 四条语义带（见 item/card-summary.tsx 顶部注释）。这里出第 1、2 条；
        // 3/4 由 renderCardSummary 出。四条带都是 flex-wrap 横排：同类信息在同一行换行，
        // 不会出现“一个徽标占一行”的六格堆叠；桌面（md+）内容照旧排得很密（余量更多，几乎不换行）。
        // 带内一律不 nowrap/overflow-hidden：长模型名/长端点宁可换行，也不能被裁掉。
        return (
            <div data-log-header className="flex min-w-0 flex-col gap-2">
                {/* 第 1 条带：状态 · 端点 · 请求模型 → 渠道 → 实际模型 */}
                <div data-log-band="1" className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm">
                    <span className="inline-flex shrink-0 items-center">{statusBadge}</span>
                    {outputIncompleteBadge}
                    {autoRescueSlot}
                    {endpointBadge}
                    {upstreamPathBadge}
                    {requestModelText}
                    {channelGroup}
                    {actualModelText}
                    {stickyPin}
                    {trail}
                    {admin && log.error_code === 'moxia_request_audit_blocked' && (
                        <button type="button" className="text-xs font-medium text-primary hover:underline max-md:min-h-11"
                            onPointerDown={(event) => event.stopPropagation()} onKeyDown={(event) => event.stopPropagation()}
                            onClick={(event) => {
                                event.stopPropagation();
                                void import('../../risk-audit/risk-audit-preset').then(({ openAuditRecords }) => openAuditRecords(log.id));
                            }}>{t('auditRecords')}</button>
                    )}
                </div>
                {/* 第 2 条带：API Key · 用户 · 客户端 · Stream/Fast · 审计/回显/被动 */}
                <div data-log-band="2" className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                    {identitySlot}
                    {clientSlot ?? (
                        <Badge variant="outline" className="min-w-0 border-border/60 bg-muted/30 px-2 py-0 text-xs font-normal text-muted-foreground">
                            {t('clientUnknown')}
                        </Badge>
                    )}
                    {streamBadge}
                    {fastBadge}
                    {hasEchoEvidence ? (
                        <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                            {echoGroup}
                            {auditSlot ? <span className="min-w-0">{auditSlot}</span> : null}
                            {passiveSlot ? <span className="min-w-0">{passiveSlot}</span> : null}
                        </span>
                    ) : null}
                    {detailsSlot ? (
                        <span className="hidden min-w-0 items-center gap-2 whitespace-nowrap text-xs text-muted-foreground md:ml-auto md:inline-flex">{detailsSlot}</span>
                    ) : null}
                </div>
            </div>
        );
    }
    return (
        <>
            <span className="inline-flex shrink-0 items-center gap-2 order-first">{statusBadge}{outputIncompleteBadge}{autoRescueSlot}</span>
            {endpointBadge}
            {upstreamPathBadge}
            {requestModelText}
            {channelGroup}
            {actualModelText}
            {clientSlot}
            {echoGroup}
            {passiveSlot}
            {fastBadge}
            {streamBadge}
            {stickyPin}
            {trail}
        </>
    );
}
