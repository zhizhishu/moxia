'use client';

import { memo } from 'react';
import { Handle, Position, type NodeProps, type NodeTypes } from '@xyflow/react';
import { PencilLine } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { PLAN_W, PLAN_H, REQ_W, REQ_H, TGT_W, TGT_H } from '../flow-layout';
import type { PlanFlowNode, RequestFlowNode, TargetFlowNode, FamilyBandFlowNode, MapFromFlowNode, MapToFlowNode, ChannelMapBandFlowNode } from '../flow-types';
import { activityTime } from '../canvas-activity';
import { clampRoutePriority, formatMultiplier, isSpreadMode } from '../helpers';
import { FAMILY_STYLES } from '../model-family';
import { MODE_SPREAD_TIERED } from '../route-mode';

const PlanFlowCard = memo(function PlanFlowCard({ data }: NodeProps<PlanFlowNode>) {
    return (
        <div className="rounded-2xl border border-primary/25 bg-primary/10 p-3" style={{ width: PLAN_W, height: PLAN_H }}>
            <div className="truncate text-[10px] font-bold uppercase tracking-[0.2em] text-primary" title={data.slug}>{data.slug}</div>
            {/* 长方案名不截断成谜语：完整名字留在 title 里，视觉上收一行。 */}
            <div className="mt-1 truncate text-sm font-black text-foreground" title={data.name}>{data.name}</div>
            <div className="mt-2 text-xs text-muted-foreground">{formatMultiplier(data.multiplier)}×</div>
            <Handle type="source" position={Position.Right} className="!size-2 !border-2 !border-background !bg-primary" />
        </div>
    );
});

const RequestFlowCard = memo(function RequestFlowCard({ data }: NodeProps<RequestFlowNode>) {
    const accessPlanText = useTranslations('accessPlan');
    const modeKey = data.mode === undefined ? null
        : data.mode === MODE_SPREAD_TIERED ? 'routes.modeTiered'
            : isSpreadMode(data.mode) ? 'routes.modeSpread' : 'routes.modeFillFirst';
    const modeLabel = modeKey ? accessPlanText(modeKey) : null;
    const modeHint = modeKey ? accessPlanText(`${modeKey}Hint`) : undefined;
    return (
        // 请求卡：中性底 + 语义边框，琥珀色只留在标题小圆点 / 模式小标签 / 编辑按钮上做点缀。
        <div className="rounded-2xl border border-border/70 bg-card/90 px-3 py-2 shadow-sm" style={{ width: REQ_W, height: REQ_H }}>
            <Handle type="target" position={Position.Left} className="!size-2 !border-2 !border-background !bg-amber-500" />
            <div className="flex items-center justify-between gap-2">
                <span className="inline-flex min-w-0 items-center gap-1.5 text-[10px] font-bold uppercase tracking-[0.16em] text-amber-600 dark:text-amber-300">
                    <span className="size-1.5 shrink-0 rounded-full bg-amber-500" />
                    <span className="truncate">{accessPlanText('routes.requestModel')}</span>
                    {modeLabel !== null && (
                        <span title={modeHint} className="ml-0.5 shrink-0 cursor-help rounded-full bg-muted/60 px-1.5 py-px font-normal normal-case tracking-normal text-muted-foreground">
                            {modeLabel}
                        </span>
                    )}
                </span>
                {/* 手机上也要能直接编辑：这张卡右侧的编辑按钮始终显示，手机 h-7 比桌面 h-6 略高一档。
                    data-compact 只绕过 globals.css 的 44px 热区；shared Button 自带的
                    max-sm:min-h-11 / max-sm:min-w-11 还得本地归零，卡片几何才真的保持紧凑。 */}
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-compact="true"
                    className="nodrag nopan pointer-events-auto inline-flex h-7 shrink-0 gap-1 rounded-lg border-amber-500/30 bg-transparent px-2 text-[11px] text-amber-700 hover:bg-amber-500/15 dark:text-amber-200 max-sm:min-h-0 max-sm:min-w-0 sm:h-6"
                    onClick={() => data.onEditRequest(data.editTarget)}
                    onPointerDown={(event) => event.stopPropagation()}
                >
                    <PencilLine className="size-3" />{accessPlanText('routes.quickEdit')}
                </Button>
            </div>
            <div className="mt-1 flex min-w-0 items-center gap-2">
                <div className="min-w-0 line-clamp-2 break-all font-mono text-[13px] font-black leading-snug text-foreground" title={data.requestModel}>{data.requestModel}</div>
                {data.sharedMultiplier != null && <span className="ml-auto max-w-[11ch] shrink-0 truncate text-xs font-semibold tabular-nums" title={formatMultiplier(data.sharedMultiplier) + '×'}>{formatMultiplier(data.sharedMultiplier)}×</span>}
            </div>
            <Handle type="source" position={Position.Right} className="!size-2 !border-2 !border-background !bg-amber-500" />
        </div>
    );
});

const TargetFlowCard = memo(function TargetFlowCard({ data }: NodeProps<TargetFlowNode>) {
    const accessPlanText = useTranslations('accessPlan');
    const priority = clampRoutePriority(data.priority);
    const bumpPriority = (delta: number) => {
        if (!data.targetId || !data.onPriorityChange) return;
        const next = clampRoutePriority(priority + delta);
        if (next === priority) return;
        data.onPriorityChange(data.targetId, next);
    };
    const rotating = data.role === 'primaryRotation' || data.role === 'backupRotation';
    const roleLabel = !data.enabled ? accessPlanText('routes.mappingDisabled')
        : rotating ? accessPlanText('routes.sameTierRotation')
        : data.fillFirst ? accessPlanText('routes.fixedOrder') : accessPlanText('routes.highFirst');
    const backup = data.role === 'backup' || data.role === 'backupRotation';
    const upstreamModel = data.upstreamModel || accessPlanText('routes.unset');
    return (
        <div
            className={cn(
                'grid grid-cols-[minmax(84px,1.1fr)_minmax(96px,1.4fr)_auto] max-md:grid-cols-[minmax(180px,1.1fr)_minmax(96px,1.4fr)_auto] items-center gap-3 rounded-2xl border bg-card/90 px-3 py-1',
                // 停用线路（渠道关了 / 这条线被停）：灰边 + 虚线 + 文字标，和启用线路一眼分得开。
                !data.enabled ? 'border-dashed border-border opacity-65' : backup ? 'border-primary/30' : 'border-primary/45 shadow-sm',
            )}
            style={{ width: TGT_W, height: TGT_H }}
        >
            <Handle type="target" position={Position.Left} className={cn('!size-2 !border-2 !border-background', data.enabled ? '!bg-emerald-500' : '!bg-muted-foreground')} />
            <div className="min-w-0">
                <div className="flex min-w-0 items-center gap-1.5">
                    <span className={cn('size-2 shrink-0 rounded-full', data.enabled ? 'bg-emerald-500' : 'bg-muted-foreground')} />
                    <span className="truncate text-sm font-bold text-foreground" title={data.channelName}>{data.channelName}</span>
                    <span className="max-w-[7ch] shrink-0 truncate text-[10px] text-muted-foreground" title={`#${data.channelId}`}>#{data.channelId}</span>
                </div>
                <div className={cn('truncate text-[11px] font-medium leading-4', data.enabled ? 'text-primary' : 'text-muted-foreground')} title={roleLabel}>{roleLabel}</div>
                <div className="flex min-w-0 items-center gap-1 text-[10px] text-muted-foreground">
                    {data.fillFirst ? (
                        <>
                            <span className="min-w-0 truncate font-medium text-foreground/80">{accessPlanText('routes.orderLabel', { order: data.orderIndex })}</span>
                            <div
                                className="nodrag nopan pointer-events-auto ml-0.5 inline-flex shrink-0 items-center gap-0.5"
                                onPointerDown={(event) => event.stopPropagation()}
                                onPointerEnter={(event) => { if (event.pointerType === 'mouse') data.onPriorityHover?.(true); }}
                                onPointerLeave={() => data.onPriorityHover?.(false)}
                            >
                                <button
                                    type="button"
                                    data-compact="true"
                                    className="flex size-5 items-center justify-center rounded border border-border/70 bg-background text-xs leading-none text-foreground hover:bg-muted disabled:opacity-40 sm:size-4 sm:text-[10px]"
                                    disabled={!data.targetId || priority >= Number.MAX_SAFE_INTEGER}
                                    aria-label={accessPlanText('routes.moveDown')}
                                    title={accessPlanText('routes.moveDown')}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        bumpPriority(1);
                                    }}
                                >
                                    −
                                </button>
                                <button
                                    type="button"
                                    data-compact="true"
                                    className="flex size-5 items-center justify-center rounded border border-border/70 bg-background text-xs leading-none text-foreground hover:bg-muted disabled:opacity-40 sm:size-4 sm:text-[10px]"
                                    disabled={!data.targetId || priority <= 1}
                                    aria-label={accessPlanText('routes.moveUp')}
                                    title={accessPlanText('routes.moveUp')}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        bumpPriority(-1);
                                    }}
                                >
                                    +
                                </button>
                            </div>
                        </>
                    ) : data.spreadFamily ? (
                        // 轮询：数字就是优先级，越大越先被尝试；数字一样的轮流。
                        // 这里 + 是「抬数字」= 更优先，与上面「优先」的顺位语义相反（顺位越小越先）。
                        <>
                            <div
                                className="nodrag nopan pointer-events-auto ml-0.5 inline-flex shrink-0 items-center gap-0.5 [&>span]:max-w-[15ch] [&>span]:truncate"
                                onPointerDown={(event) => event.stopPropagation()}
                                onPointerEnter={(event) => { if (event.pointerType === 'mouse') data.onPriorityHover?.(true); }}
                                onPointerLeave={() => data.onPriorityHover?.(false)}
                            >
                                <button
                                    type="button"
                                    data-compact="true"
                                    className="flex size-5 items-center justify-center rounded border border-border/70 bg-background text-xs leading-none text-foreground hover:bg-muted disabled:opacity-40 sm:size-4 sm:text-[10px]"
                                    disabled={!data.targetId || priority <= 1}
                                    aria-label={accessPlanText('routes.tierDown')}
                                    title={accessPlanText('routes.tierDown')}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        bumpPriority(-1);
                                    }}
                                >
                                    −
                                </button>
                                <span className="min-w-3.5 text-center font-semibold text-foreground" title={accessPlanText('routes.priorityLabel') + ' ' + priority}>
                                    {accessPlanText('routes.priorityLabel')} {priority}
                                </span>
                                <button
                                    type="button"
                                    data-compact="true"
                                    className="flex size-5 items-center justify-center rounded border border-border/70 bg-background text-xs leading-none text-foreground hover:bg-muted disabled:opacity-40 sm:size-4 sm:text-[10px]"
                                    disabled={!data.targetId || priority >= Number.MAX_SAFE_INTEGER}
                                    aria-label={accessPlanText('routes.tierUp')}
                                    title={accessPlanText('routes.tierUp')}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        bumpPriority(1);
                                    }}
                                >
                                    +
                                </button>
                            </div>
                        </>
                    ) : (
                        // 兜底：spreadFamily = !fillFirst，正常构造下走不到这里。留着只是为了
                        // 万一有别的构造点忘了传 spreadFamily 时不至于整行空白。
                        <span className="shrink-0 font-medium text-foreground/80">{accessPlanText('routes.modeSpread')}</span>
                    )}
                </div>
            </div>
            <div className="min-w-0">
                <div className="text-[9px] font-bold uppercase tracking-[0.14em] text-muted-foreground">{accessPlanText('routes.upstreamModel')}</div>
                <div className="mt-0.5 truncate font-mono text-xs font-semibold text-foreground" title={upstreamModel}>
                    {upstreamModel}
                </div>
                {data.activity && <div className={cn('truncate text-[11px] font-medium tabular-nums',
                    data.activity.status === 'error' ? 'text-destructive' : 'text-primary')} data-attempt={data.activity.status}>
                    {accessPlanText('routes.attempt.' + data.activity.status)} · {activityTime(data.activity)}
                </div>}
            </div>
            {data.showMultiplier !== false && <div className="max-w-[10ch] truncate text-right text-xs font-bold tabular-nums text-foreground" title={`${formatMultiplier(data.multiplier)}×`}>
                {formatMultiplier(data.multiplier)}×
            </div>}
        </div>
    );
});

const FamilyBandCard = memo(function FamilyBandCard({ data }: NodeProps<FamilyBandFlowNode>) {
    const accessPlanText = useTranslations('accessPlan');
    const s = FAMILY_STYLES[data.family];
    // 家族底色走中性，家族色只留小圆点 + 标题：整块铺家族色会把请求卡、目标卡的层级压平。
    return (
        <div className="rounded-2xl border border-border/70 bg-muted/30 dark:bg-muted/20" style={{ width: data.width, height: data.height }}>
            <div className="flex items-center gap-2 px-4 py-2">
                <span className={cn('size-2.5 shrink-0 rounded-full', s.dot)} />
                <span className={cn('text-sm font-black', s.text)}>{data.family === 'other' ? accessPlanText('routes.otherFamily') : data.label}</span>
                <Badge variant="secondary" className="rounded-full">{accessPlanText('routes.familyModels', { count: data.modelCount })}</Badge>
                <Badge variant="outline" className="rounded-full">{accessPlanText('routes.familyTargets', { count: data.targetCount })}</Badge>
            </div>
        </div>
    );
});

// 渠道映射：左卡（客户端请求名，复用琥珀请求卡风格，只读无编辑按钮）
const MapFromCard = memo(function MapFromCard({ data }: NodeProps<MapFromFlowNode>) {
    const accessPlanText = useTranslations('accessPlan');
    return (
        <div className="rounded-2xl border border-border/70 bg-card/90 px-3 py-2 shadow-sm" style={{ width: REQ_W, height: REQ_H }}>
            <div className="inline-flex items-center gap-1.5 text-[10px] font-bold uppercase tracking-[0.16em] text-amber-600 dark:text-amber-300">
                <span className="size-1.5 rounded-full bg-amber-500" />
                {accessPlanText('routes.redirectFrom')}
            </div>
            <div className="mt-1.5 break-all font-mono text-[13px] font-black leading-snug text-foreground line-clamp-2" title={data.fromModel}>{data.fromModel}</div>
            <Handle type="source" position={Position.Right} className="!size-2 !border-2 !border-background !bg-amber-500" />
        </div>
    );
});

// 渠道映射：右卡（#渠道 · 上游名，复用目标卡风格）。停用渠道的映射照样画出来，但整卡灰掉 + 「已停用」，
// 绝不亮绿点——否则看起来像这条重定向还在生效。
const MapToCard = memo(function MapToCard({ data }: NodeProps<MapToFlowNode>) {
    const accessPlanText = useTranslations('accessPlan');
    return (
        <div className={cn(
            'grid grid-cols-[minmax(84px,1.1fr)_minmax(96px,1.6fr)] items-center gap-3 rounded-2xl border bg-card/90 px-3 py-2',
            data.enabled ? 'border-emerald-500/25' : 'border-border opacity-65',
        )} style={{ width: TGT_W, height: TGT_H }}>
            <Handle type="target" position={Position.Left} className={cn('!size-2 !border-2 !border-background', data.enabled ? '!bg-emerald-500' : '!bg-muted-foreground')} />
            <div className="min-w-0">
                <div className="flex min-w-0 items-center gap-1.5">
                    <span className={cn('size-2 shrink-0 rounded-full', data.enabled ? 'bg-emerald-500' : 'bg-muted-foreground')} />
                    <span className="truncate text-sm font-bold text-foreground" title={data.channelName}>{data.channelName}</span>
                    {data.enabled ? null : (
                        <Badge variant="outline" className="shrink-0 rounded-full border-muted-foreground/40 px-1.5 py-0 text-[10px] text-muted-foreground">
                            {accessPlanText('routes.mappingDisabled')}
                        </Badge>
                    )}
                </div>
                <div className="mt-0.5 text-[10px] text-muted-foreground">#{data.channelId}</div>
            </div>
            <div className="min-w-0">
                <div className="text-[9px] font-bold uppercase tracking-[0.14em] text-muted-foreground">{accessPlanText('routes.redirectTo')}</div>
                <div className="mt-0.5 truncate font-mono text-xs font-semibold text-foreground" title={data.toModel}>{data.toModel}</div>
            </div>
        </div>
    );
});

// 渠道映射家族带（独立于方案路由带，青色区分）
const ChannelMapBandCard = memo(function ChannelMapBandCard({ data }: NodeProps<ChannelMapBandFlowNode>) {
    const accessPlanText = useTranslations('accessPlan');
    return (
        <div className="rounded-2xl border border-cyan-500/30 bg-cyan-500/[0.07]" style={{ width: data.width, height: data.height }}>
            <div className="flex items-center gap-2 px-4 py-2">
                <span className="size-2.5 shrink-0 rounded-full bg-cyan-500" />
                <span className="text-sm font-black text-cyan-600 dark:text-cyan-300">{accessPlanText('routes.redirectBand')}</span>
                <Badge variant="secondary" className="rounded-full">{accessPlanText('routes.redirectCount', { count: data.count })}</Badge>
            </div>
        </div>
    );
});

// Stable identity is required: React Flow re-renders visible nodes on pan/zoom.
// If nodeTypes is recreated each render, every custom node remounts and the canvas stutters.
export const flowNodeTypes: NodeTypes = {
    plan: PlanFlowCard,
    request: RequestFlowCard,
    target: TargetFlowCard,
    familyBand: FamilyBandCard,
    mapFrom: MapFromCard,
    mapTo: MapToCard,
    channelMapBand: ChannelMapBandCard,
};
