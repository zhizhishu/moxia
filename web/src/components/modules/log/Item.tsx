'use client';

import React, { useMemo, useState, useCallback, type ReactNode } from 'react';
import { ArrowUpFromLine, Loader2, MessageSquare, Send, X } from 'lucide-react';
import { Close as SheetClose } from '@radix-ui/react-dialog';
import { useTranslations } from 'next-intl';
import { create } from 'zustand';
import { useQuery } from '@tanstack/react-query';
import { fetchLogById, type RelayLog } from '@/api/endpoints/log';
import { useAuthStore } from '@/api/endpoints/user';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { SafeText } from '@/components/common/SafeText';
import {
    MorphingDialog, MorphingDialogTrigger, MorphingDialogContainer, MorphingDialogContent,
    MorphingDialogClose, MorphingDialogTitle, MorphingDialogDescription,
} from '@/components/ui/morphing-dialog';
import { isCircuitProbeLog } from './humanize';
import { logOutputIncomplete } from './output-incomplete';
import { passiveVerdict } from '../../../lib/passive-verdict';
import { isMobileViewport } from '../../../hooks/useIsMobile';
import { BottomSheet } from '../../ui/bottom-sheet';
import { AuditReportPanel } from './AuditReportPanel';
import { DebugInfoPanel } from './DebugInfoPanel';
import { ProbeEvidenceList } from './ProbeEvidenceList';
import { LogImagePlaceholderText, renderLogImageJsonString } from './LogImagePlaceholder';
import { LogAttachmentPanel } from './LogAttachmentPanel';
import { DeferredJsonContent as DeferredJsonContentView } from './item/DeferredJsonContent';
import { LogRouteHeader } from './item/LogRouteHeader';
import { useLogPresentation } from './item/presentation';
import { useHeaderBadges } from './item/badges';
import { renderPassiveBadge } from './item/passive';
import { useThroughputBadge } from './item/throughput';
import { renderCardIdentity, renderCardSummary } from './item/card-summary';
import { DetailTiles } from './item/DetailTiles';
import { Diagnostics, TechnicalDetails } from './item/Diagnostics';
import { DetailNavigation, renderDetailFooter } from './item/detail-chrome';
export { shouldShowFastServiceTier } from './item/format';

/** Shared with the log filter bar; visible by default, temporarily maskable for screenshots. */
interface SensitiveState {
    sensitiveVisible: boolean;
    setSensitiveVisible: (visible: boolean) => void;
}
export const useSensitiveStore = create<SensitiveState>((set) => ({
    sensitiveVisible: true,
    setSensitiveVisible: (sensitiveVisible) => set({ sensitiveVisible }),
}));

function DeferredJsonContent(props: { content: string | undefined; fallbackText: string; imagePlaceholders?: boolean }) {
    return <DeferredJsonContentView {...props} imageText={LogImagePlaceholderText} imageString={renderLogImageJsonString} />;
}

type LogDetailQueryValue = { data?: RelayLog; isLoading: boolean; error: string | null };
const LogDetailQueryContext = React.createContext<LogDetailQueryValue>({ isLoading: false, error: null });

/** One GET per open detail: bodies, audit and debug all consume this same provider. */
function LogDetailQuery({ logId, supplied, children }: { logId: number; supplied?: RelayLog; children: ReactNode }) {
    const canViewDetails = useAuthStore((state) => state.user?.role === 'admin');
    const query = useQuery({
        enabled: canViewDetails && !supplied,
        queryKey: ['relay-log-detail', logId],
        queryFn: () => fetchLogById(logId),
        staleTime: 0,
        refetchOnWindowFocus: false,
    });
    const value = useMemo<LogDetailQueryValue>(() => supplied ? { data: supplied, isLoading: false, error: null } : ({
        data: query.data,
        isLoading: query.isLoading,
        error: query.error ? (query.error instanceof Error ? query.error.message : String(query.error)) : null,
    }), [supplied, query.data, query.error, query.isLoading]);
    if (!canViewDetails) return <>{children}</>;
    return <LogDetailQueryContext.Provider value={value}>{children}</LogDetailQueryContext.Provider>;
}

function LazyLogBodies({ fallbackRequest, fallbackResponse, fallbackUpstreamRequest, requestLabel, responseLabel, upstreamRequestLabel, upstreamRequestHint, tokensLabel, cacheHitLabel, noRequestText, noResponseText, inputTokens, outputTokens, cacheHitTokens, isModelTest }: {
    fallbackRequest?: string; fallbackResponse?: string; fallbackUpstreamRequest?: string;
    upstreamRequestLabel: string; upstreamRequestHint: string; requestLabel: string; responseLabel: string;
    tokensLabel: string; cacheHitLabel: string; noRequestText: string; noResponseText: string;
    inputTokens: number; outputTokens: number; cacheHitTokens: number; isModelTest: boolean;
}) {
    const detail = React.useContext(LogDetailQueryContext);
    const requestContent = detail.data?.request_content ?? fallbackRequest;
    const responseContent = detail.data?.response_content ?? fallbackResponse;
    const upstreamRequestBody = detail.data?.upstream_request_body ?? fallbackUpstreamRequest;
    const loading = detail.isLoading && !requestContent && !responseContent;
    const error = detail.error;
    return (
        <div className="grid grid-cols-1 gap-4 pb-2 md:h-full md:min-h-0 md:grid-cols-2 md:pb-0">
            <div className="flex min-h-[18rem] min-w-0 flex-col overflow-hidden rounded-2xl md:min-h-0" data-slot="code-region">
                <div className="flex min-w-0 shrink-0 items-center gap-2 border-b border-hairline px-4 py-2">
                    <Send className="size-4 shrink-0 text-muted-foreground" />
                    <span className="truncate text-sm font-medium text-card-foreground">{requestLabel}</span>
                    {!isModelTest && <Badge variant="secondary" className="ml-auto max-w-[55%] whitespace-normal text-left text-xs">{inputTokens.toLocaleString()} {tokensLabel} · {cacheHitLabel} {cacheHitTokens.toLocaleString()}</Badge>}
                </div>
                <div className="min-w-0 font-mono text-xs md:min-h-0 md:flex-1 md:overflow-auto md:px-4 md:pb-4">
                    {loading ? <div className="flex items-center gap-2 p-4 text-xs text-muted-foreground"><Loader2 className="size-3.5 animate-spin" />Loading…</div>
                        : error ? <div className="p-4 text-xs text-destructive">{error}</div>
                            : <DeferredJsonContent content={requestContent} fallbackText={noRequestText} imagePlaceholders />}
                </div>
            </div>
            <div className="flex min-h-[18rem] min-w-0 flex-col overflow-hidden rounded-2xl md:min-h-0" data-slot="code-region">
                <div className="flex min-w-0 shrink-0 items-center gap-2 border-b border-hairline px-4 py-2">
                    <MessageSquare className="size-4 shrink-0 text-muted-foreground" />
                    <span className="truncate text-sm font-medium text-card-foreground">{responseLabel}</span>
                    {!isModelTest && <Badge variant="secondary" className="ml-auto max-w-[55%] whitespace-normal text-left text-xs">{outputTokens.toLocaleString()} {tokensLabel}</Badge>}
                </div>
                <div className="min-w-0 font-mono text-xs md:min-h-0 md:flex-1 md:overflow-auto md:px-4 md:pb-4">
                    {loading ? <div className="flex items-center gap-2 p-4 text-xs text-muted-foreground"><Loader2 className="size-3.5 animate-spin" />Loading…</div>
                        : error ? <div className="p-4 text-xs text-destructive">{error}</div>
                            : <DeferredJsonContent content={responseContent} fallbackText={noResponseText} imagePlaceholders />}
                </div>
            </div>
            {upstreamRequestBody ? (
                <div className="flex min-h-[14rem] min-w-0 flex-col overflow-hidden rounded-2xl md:col-span-2 md:min-h-0" data-slot="code-region">
                    <div className="flex min-w-0 shrink-0 items-center gap-2 border-b border-hairline px-4 py-2">
                        <ArrowUpFromLine className="size-4 shrink-0 text-muted-foreground" />
                        <span className="truncate text-sm font-medium text-card-foreground">{upstreamRequestLabel}</span>
                        <span className="ml-auto hidden shrink-0 text-[11px] text-muted-foreground md:block">{upstreamRequestHint}</span>
                    </div>
                    <div className="min-w-0 font-mono text-xs md:min-h-0 md:flex-1 md:overflow-auto md:px-4 md:pb-4"><DeferredJsonContent content={upstreamRequestBody} fallbackText={noRequestText} imagePlaceholders /></div>
                </div>
            ) : null}
        </div>
    );
}

function DetailDebugInfo() {
    const { data } = React.useContext(LogDetailQueryContext);
    return <DebugInfoPanel info={data?.debug_info} />;
}
function DetailAuditReport() {
    const { data, isLoading } = React.useContext(LogDetailQueryContext);
    return <AuditReportPanel report={isLoading ? undefined : data?.model_audit_report} />;
}
function DetailAttachments() {
    const { data } = React.useContext(LogDetailQueryContext);
    return <LogAttachmentPanel attachments={data?.attachments} />;
}

/**
 * 手机端紧凑徽标：客户端（Pi/CLI）与被动结论两个徽标由 item/badges.tsx
 * （useHeaderBadges 的 clientSlot）与 item/passive.tsx（renderPassiveBadge）返回，
 * 形状都是 <Popover><PopoverTrigger asChild><Badge role="button" …>…</Badge>
 * </PopoverTrigger><PopoverContent/></Popover>。
 *
 * 移动端 globals.css 的 44px 点击区规则会把 role="button" 的徽标撑成方块，两行徽标
 * 就把卡片头挤成一列豆腐块。这两个模块不在本次可改范围，所以在本文件里就地克隆
 * “触发器里的那个 Badge”：补 data-compact="true"（globals.css 留的紧凑出口）与
 * min-h-0 min-w-0，onClick / onKeyDown / title / children / 原有 className 全部透传。
 * 绝不额外套 DOM 包裹层：PopoverTrigger 用 asChild 把事件挂到唯一元素子节点上，
 * 多包一层会让点击与 Popover 触发器落到错误节点。
 */
type CompactBadgeProps = { children?: ReactNode; asChild?: boolean; className?: string; 'data-compact'?: string };
type CompactBadgeElement = React.ReactElement<CompactBadgeProps>;

function compactBadgeSlot(slot: ReactNode): ReactNode {
    if (!React.isValidElement(slot)) return slot;
    const popover = slot as CompactBadgeElement;
    let compacted = false;
    const compactChild = (child: ReactNode): ReactNode => {
        if (!React.isValidElement(child)) return child;
        const trigger = child as CompactBadgeElement;
        // 只认 PopoverTrigger 的形状（asChild + 唯一元素子节点）；其它子元素原样返回。
        if (trigger.props.asChild !== true || !React.isValidElement(trigger.props.children)) return child;
        const badge = trigger.props.children as CompactBadgeElement;
        compacted = true;
        return React.cloneElement(trigger, {
            children: React.cloneElement(badge, {
                'data-compact': 'true',
                className: cn(badge.props.className, 'min-h-0 min-w-0'),
            }),
        });
    };
    const children = Array.isArray(popover.props.children)
        ? popover.props.children.map(compactChild)
        : compactChild(popover.props.children);
    return compacted ? React.cloneElement(popover, { children }) : slot;
}

type LogCardProps = {
    log: RelayLog;
    detailOpen?: boolean;
    onDetailOpenChange?: (logId: number, open: boolean) => void;
    onNavigate?: (direction: -1 | 1) => void;
    canNavigatePrev?: boolean;
    canNavigateNext?: boolean;
    detailOnly?: boolean;
    directID?: string;
};

/** Compare every mutable summary/evidence field and the controlled-dialog props. */
export function logCardPropsEqual(prev: LogCardProps, next: LogCardProps): boolean {
    return prev.log.id === next.log.id
        && prev.log.time === next.log.time
        && prev.log.request_source === next.log.request_source
        && prev.detailOpen === next.detailOpen
        && prev.onDetailOpenChange === next.onDetailOpenChange
        && prev.onNavigate === next.onNavigate
        && (prev.detailOnly ?? false) === (next.detailOnly ?? false)
        && prev.directID === next.directID && (!next.directID || prev.log === next.log)
        && (prev.canNavigatePrev ?? false) === (next.canNavigatePrev ?? false)
        && (prev.canNavigateNext ?? false) === (next.canNavigateNext ?? false)
        && prev.log.model_audit_verdict === next.log.model_audit_verdict
        && prev.log.model_audit_trigger === next.log.model_audit_trigger
        && prev.log.model_audit_score === next.log.model_audit_score
        && prev.log.model_audit_finding_n === next.log.model_audit_finding_n
        // 🔴 passive_source / passive_probes 必须按引用一起比：漏一个就会出现
        // 「被动结论没跟着新证据变 / 点了没反应」——这个比较器漏字段出过事故。
        && prev.log.passive_summary === next.log.passive_summary
        && prev.log.passive_source === next.log.passive_source
        && prev.log.passive_probes === next.log.passive_probes
        && logOutputIncomplete(prev.log) === logOutputIncomplete(next.log);
}

export const LogCard = React.memo(function LogCard({
    log, directID, detailOpen, onDetailOpenChange, onNavigate, canNavigatePrev = false, canNavigateNext = false, detailOnly = false,
}: LogCardProps) {
    const t = useTranslations('log.card');
    const canViewDetails = useAuthStore((state) => state.user?.role === 'admin');
    const isCircuitProbe = useMemo(() => isCircuitProbeLog(log), [log]);
    const p = useLogPresentation(log, t, isCircuitProbe, t('probeMarker'));
    const { ModelAvatar } = p;
    const sensitiveVisible = useSensitiveStore((state) => state.sensitiveVisible);
    const passiveVerdictResult = useMemo(() => ((canViewDetails || log.passive_summary) ? passiveVerdict(log) : null), [log, canViewDetails]);
    // 客户端 / 被动结论徽标在手机端要紧凑（见 compactBadgeSlot）：只克隆触发器里的 Badge，
    // 不碰 item/badges.tsx 与 item/passive.tsx。
    const passiveSlot = compactBadgeSlot(renderPassiveBadge(log, passiveVerdictResult, t));
    const { mcpBadgeSlot, autoRescueSlot, clientSlot: rawClientSlot, auditSlot: rawAuditSlot, detailsSlot } = useHeaderBadges(log, p, canViewDetails, t);
    const clientSlot = compactBadgeSlot(rawClientSlot);
    const auditSlot = compactBadgeSlot(rawAuditSlot);
    const tpsSlot = useThroughputBadge(log, p.isModelTest, p.requestEndpoint, t);
    // 第 2 条带的前半段（API Key + 用户）由 card-summary 出，和客户端/审计/回显同带。
    const identitySlot = <>{mcpBadgeSlot}{renderCardIdentity(log, p, canViewDetails, sensitiveVisible, t)}</>;
    const [expanded, setExpanded] = useState<{ id: number; value: boolean }>();
    const isDiagnosticExpanded = expanded?.id === log.id ? expanded.value : p.hasMultipleAttempts || p.hasPartialFailure;
    const setIsDiagnosticExpanded = (value: boolean) => setExpanded({ id: log.id, value });
    const [isTechExpanded, setIsTechExpanded] = useState(false);
    const handleDetailOpenChange = useCallback((open: boolean) => {
        onDetailOpenChange?.(log.id, open);
    }, [log.id, onDetailOpenChange]);
    const routeProps = {
        log, attempts: p.attempts, brandColor: p.brandColor, hasMultipleAttempts: p.hasMultipleAttempts,
        StatusIcon: p.StatusIcon, statusLabel: p.statusLabel, statusToneClass: p.statusToneClass,
        outputIncomplete: p.outputIncomplete, requestEndpointLabel: p.requestEndpointLabel, endpointTitle: p.endpointTitle,
        upstreamPaths: p.upstreamPaths, upstreamPathTitle: p.upstreamPathTitle,
    };
    const cardTrigger = (
        <MorphingDialogTrigger disabled={!canViewDetails} className={cn(
            "relative w-full overflow-hidden rounded-lg border bg-card text-left shadow-sm",
            p.hasError ? "border-destructive/40" : p.hasPartialFailure ? "border-amber-500/40" : "border-border",
        )}>
            {(p.hasError || p.hasPartialFailure) && (
                <span aria-hidden className={cn("absolute inset-y-0 left-0 w-1", p.hasError ? "bg-destructive" : "bg-amber-500")} />
            )}
            {/* 手机：不再有「28px 头像 + 10px 间距」的左侧留白，直接是四条信息带（p-4 + gap-2，等于 space-y-2）；
                桌面（md+）：头像回到左侧，信息区仍是密排行。 */}
            <div data-log-id={log.id} className="p-4 md:grid md:grid-cols-[auto_minmax(0,1fr)] md:items-start md:gap-x-4">
                <div title={p.modelNameToDisplay} className="hidden shrink-0 md:block md:size-9 [&_svg]:size-full"><ModelAvatar size={36} style={{ width: '100%', height: '100%' }} /></div>
                <div data-log-body className="flex min-w-0 flex-col gap-2 md:gap-3">
                    <LogRouteHeader variant="card" {...routeProps} autoRescueSlot={autoRescueSlot} identitySlot={identitySlot} clientSlot={clientSlot} auditSlot={auditSlot} passiveSlot={passiveSlot} detailsSlot={detailsSlot} />
                    {renderCardSummary(log, p, canViewDetails, sensitiveVisible, tpsSlot, t)}
                </div>
            </div>
        </MorphingDialogTrigger>
    );

    if (!detailOnly) {
        // Rows only report open intent; the page owns the single snapshot dialog.
        return <MorphingDialog open={false} onOpenChange={handleDetailOpenChange}>{cardTrigger}</MorphingDialog>;
    }

    // 桌面弹窗和手机抽屉共用详情主体与页脚。
    const detailBody = (
        <div className="flex flex-col gap-4 max-md:[&_pre[data-slot=code-region]]:max-h-none md:min-h-full">
            <div className={cn(
                "shrink-0 rounded-xl border px-4 py-3 text-sm font-medium",
                p.verdict.kind === 'success' ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                    : p.verdict.kind === 'warn' ? "border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300" : "border-destructive/30 bg-destructive/10 text-destructive",
            )}>
                <SafeText mode="wrap" value={p.verdict.text} className="block" />
                {p.outputIncomplete && <p data-output-incomplete-explain className="mt-1 text-xs font-normal leading-5 text-muted-foreground">{t('outputIncompleteExplain')}</p>}
            </div>
            {canViewDetails && <ProbeEvidenceList probes={log.passive_probes ?? []} />}
            {canViewDetails && log.model_audit_verdict ? <DetailAuditReport /> : null}
            {canViewDetails && <Diagnostics log={log} p={p} t={t} isDiagnosticExpanded={isDiagnosticExpanded} setIsDiagnosticExpanded={setIsDiagnosticExpanded} />}
            <DetailTiles log={log} directID={directID} p={p} sensitiveVisible={sensitiveVisible} t={t} />
            {canViewDetails && <>
                <TechnicalDetails items={p.techMeta} isTechExpanded={isTechExpanded} setIsTechExpanded={setIsTechExpanded} />
                <DetailDebugInfo />
                <DetailAttachments />
                <div className="overflow-hidden md:flex-[1_1_55dvh] md:min-h-[20rem]">
                    <LazyLogBodies fallbackRequest={log.request_content} fallbackResponse={log.response_content}
                        fallbackUpstreamRequest={log.upstream_request_body} requestLabel={t('requestContent')} responseLabel={t('responseContent')}
                        upstreamRequestLabel={t('upstreamRequestBody')} upstreamRequestHint={t('upstreamRequestBodyHint')}
                        tokensLabel={t('tokens')} cacheHitLabel={t('cacheHit')} noRequestText={t('noRequestContent')} noResponseText={t('noResponseContent')}
                        inputTokens={log.input_tokens} outputTokens={log.output_tokens} cacheHitTokens={log.cache_hit_tokens ?? 0} isModelTest={p.isModelTest} />
                </div>
            </>}
        </div>
    );
    const detailFooter = (
        <div data-log-id={directID ?? log.id} className="mt-auto flex min-w-0 shrink-0 flex-wrap items-center gap-x-3 gap-y-2 pt-4 pb-[env(safe-area-inset-bottom,0px)] text-xs text-muted-foreground md:gap-4 md:pb-0">
            {renderDetailFooter(log, p, sensitiveVisible, t)}
        </div>
    );
    // 手机的导航和关闭随把手固定在滚动区外。MorphingDialog 只提供正文懒加载用的 isOpen。
    if (isMobileViewport()) {
        return (
            <MorphingDialog open={Boolean(detailOpen)} onOpenChange={handleDetailOpenChange}>
                <BottomSheet
                    fullOnly
                    open={Boolean(detailOpen)}
                    onOpenChange={handleDetailOpenChange}
                    title={
                        <span className="flex h-11 items-center gap-1 border-b border-hairline font-normal text-muted-foreground">
                            <span className="min-w-0 flex-1 truncate font-mono text-xs">#{directID ?? log.id}</span>
                            <span className="flex shrink-0 gap-1">
                                <DetailNavigation onNavigate={onNavigate} canNavigatePrev={canNavigatePrev} canNavigateNext={canNavigateNext} mobile />
                                <SheetClose aria-label={t('closeDetail')} className="grid size-11 place-items-center rounded-lg hover:text-foreground">
                                    <X className="size-5" />
                                </SheetClose>
                            </span>
                        </span>
                    }
                >
                    <LogDetailQuery logId={log.id} supplied={directID ? log : undefined}>
                        <div className="my-3 flex min-w-0 flex-wrap items-center gap-2 text-sm">
                            <ModelAvatar size={28} />
                            {mcpBadgeSlot}
                            <LogRouteHeader variant="detail" {...routeProps} passiveSlot={passiveSlot} />
                        </div>
                        {detailBody}
                        {detailFooter}
                    </LogDetailQuery>
                </BottomSheet>
            </MorphingDialog>
        );
    }
    return (
        <MorphingDialog open={Boolean(detailOpen)} onOpenChange={handleDetailOpenChange}>
            <MorphingDialogContainer>
                <LogDetailQuery logId={log.id} supplied={directID ? log : undefined}>
                    <MorphingDialogContent className="relative flex h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-[calc(100vw-1rem)] flex-col overflow-hidden rounded-3xl bg-card px-4 py-4 text-card-foreground max-md:overflow-y-auto max-md:overscroll-contain max-md:pt-0 md:w-[80vw] md:max-w-6xl md:px-6">
                        <div className="sticky top-0 z-20 -mx-4 mb-2 flex items-center gap-1 border-b border-border/60 bg-card/95 px-4 py-2 backdrop-blur md:hidden">
                            <span className="min-w-0 flex-1 truncate pl-1 font-mono text-xs text-muted-foreground">#{directID ?? log.id}</span>
                            <DetailNavigation onNavigate={onNavigate} canNavigatePrev={canNavigatePrev} canNavigateNext={canNavigateNext} mobile />
                            <MorphingDialogClose className="static grid size-11 place-items-center rounded-lg text-muted-foreground transition-colors hover:text-foreground" />
                        </div>
                        <MorphingDialogClose className="top-4 right-5 text-muted-foreground hover:text-foreground transition-colors max-sm:hidden max-md:hidden" />
                        <MorphingDialogTitle className="mb-3 flex min-w-0 flex-wrap items-center gap-2 text-sm max-md:mt-2 md:pr-9">
                            <ModelAvatar size={28} />
                            {mcpBadgeSlot}
                            <LogRouteHeader variant="detail" {...routeProps} passiveSlot={passiveSlot} />
                            {onNavigate ? <span className="ml-auto flex shrink-0 items-center gap-1 max-md:hidden"><DetailNavigation onNavigate={onNavigate} canNavigatePrev={canNavigatePrev} canNavigateNext={canNavigateNext} /></span> : null}
                        </MorphingDialogTitle>
                        <MorphingDialogDescription className="flex-1 min-h-0 overflow-y-auto max-md:flex-none max-md:overflow-visible">
                            {detailBody}
                        </MorphingDialogDescription>
                        {detailFooter}
                    </MorphingDialogContent>
                </LogDetailQuery>
            </MorphingDialogContainer>
        </MorphingDialog>
    );
}, logCardPropsEqual);
