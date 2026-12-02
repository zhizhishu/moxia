'use client';

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { ReactFlow, ReactFlowProvider, Background, BackgroundVariant, Controls, ControlButton, MiniMap, Panel, useNodesState, useEdgesState, useReactFlow, type Edge } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import { GitBranch, MapIcon, Maximize2, Minimize2, PencilLine, Search } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { buildRouteFlow } from '../build-route-flow';
import { canvasViewSignature, decideCanvasViewport, rememberCanvasViewport, savedCanvasViewport, type CanvasViewKey } from '../canvas-viewport';
import { flowNodeSize, miniMapNodeColor } from '../flow-layout';
import type { FlowNode, RouteFlowCanvasProps, RouteViewMode } from '../flow-types';
import { buildChannelModelIndex, clampRoutePriority, isSpreadMode, planTitle } from '../helpers';
import { displayPriority } from '../route-mode';
import { accessPlanText } from '../text';
import type { RouteTargetGroup } from '../types';
import { flowNodeTypes } from './flow-cards';

// 宽屏（≥ sm）判定：小地图默认开关跟它走。服务端快照 = 窄屏（不画小地图），水合后按真实宽度。
const WIDE_QUERY = '(min-width: 640px)';
function subscribeWide(onChange: () => void) {
    const mq = window.matchMedia(WIDE_QUERY);
    mq.addEventListener('change', onChange);
    return () => mq.removeEventListener('change', onChange);
}
function useIsWideScreen(): boolean {
    return useSyncExternalStore(subscribeWide, () => window.matchMedia(WIDE_QUERY).matches, () => false);
}

function RouteFlowCanvasInner({
    plan, rows, channels, channelMappings, modelNames, channelModels, channelModelsReady, onEditRequest, onPriorityChange, onPriorityHover, onOpenJson,
}: RouteFlowCanvasProps) {
    const t = accessPlanText;
    const channelNameByID = useMemo(() => new Map(channels.map((channel) => [channel.id, channel.name])), [channels]);
    const channelModelIndex = useMemo(() => buildChannelModelIndex(channelModels, channelModelsReady), [channelModels, channelModelsReady]);

    const [viewMode, setViewMode] = useState<RouteViewMode>('all');
    const [selectedChannelId, setSelectedChannelId] = useState<string>('');
    const [selectedMappingModel, setSelectedMappingModel] = useState<string>('');
    const [query, setQuery] = useState('');
    const q = query.trim().toLowerCase();

    const mappingModelOptions = useMemo(() => {
        const set = new Set<string>();
        rows.forEach((r) => set.add(r.requestModel));
        channelMappings.forEach((m) => set.add(m.fromModel));
        return Array.from(set).sort((a, b) => a.localeCompare(b));
    }, [rows, channelMappings]);

    const filteredRows = useMemo(() => {
        const channelFilterId = viewMode === 'channel' && selectedChannelId ? Number(selectedChannelId) : null;
        const modelFilter = viewMode === 'mapping' && selectedMappingModel ? selectedMappingModel.toLowerCase() : null;

        return rows
            .map((row): RouteTargetGroup | null => {
                if (modelFilter && row.requestModel.toLowerCase() !== modelFilter) {
                    return null;
                }
                let targets = row.targets;
                if (channelFilterId !== null) {
                    targets = targets.filter((tgt) => tgt.channel_id === channelFilterId);
                }
                if (!targets.length) return null;

                if (!q) {
                    return { ...row, targets };
                }

                if (row.requestModel.toLowerCase().includes(q)) {
                    return { ...row, targets };
                }
                const matchedTargets = targets.filter((tgt) => {
                    const chName = (channelNameByID.get(tgt.channel_id) ?? '').toLowerCase();
                    return chName.includes(q) || (tgt.upstream_model ?? '').toLowerCase().includes(q);
                });
                return matchedTargets.length ? { ...row, targets: matchedTargets } : null;
            })
            .filter((row): row is RouteTargetGroup => row !== null);
    }, [rows, q, channelNameByID, viewMode, selectedChannelId, selectedMappingModel]);

    const filteredMappings = useMemo(() => {
        const channelFilterId = viewMode === 'channel' && selectedChannelId ? Number(selectedChannelId) : null;
        const modelFilter = viewMode === 'mapping' && selectedMappingModel ? selectedMappingModel.toLowerCase() : null;

        return channelMappings.filter((mapping) => {
            if (channelFilterId !== null && mapping.channelId !== channelFilterId) {
                return false;
            }
            if (modelFilter && mapping.fromModel.toLowerCase() !== modelFilter) {
                return false;
            }
            if (!q) return true;
            return (
                mapping.fromModel.toLowerCase().includes(q)
                || mapping.toModel.toLowerCase().includes(q)
                || mapping.channelName.toLowerCase().includes(q)
            );
        });
    }, [channelMappings, q, viewMode, selectedChannelId, selectedMappingModel]);

    const targetCount = rows.reduce((sum, row) => sum + row.targets.length, 0);

    // ── ReactFlow 无限画布 ──
    const { fitView, setCenter, setViewport, getViewport } = useReactFlow();

    // 全屏/清屏切换后容器尺寸变了要重新自适应。ReactFlow 靠 ResizeObserver 异步拿新尺寸，
    // 单个 rAF 会读到旧尺寸导致 fitView 对不齐，故用双 rAF 等布局与观察器都落定后再 fit（807e22b）。
    const fitSoon = useCallback(() => {
        requestAnimationFrame(() => requestAnimationFrame(() => {
            fitView({ padding: 0.14, maxZoom: 1, duration: 220 });
        }));
    }, [fitView]);

    // ── 全屏清屏切换（f0ba588 · 手机端拥挤优化）──
    const [canvasFullscreen, setCanvasFullscreen] = useState(false);
    const toggleFullscreen = useCallback((next?: boolean) => {
        setCanvasFullscreen((v) => (next === undefined ? !v : next));
        fitSoon();
    }, [fitSoon]);

    useEffect(() => {
        if (!canvasFullscreen) return;
        const handler = (event: KeyboardEvent) => {
            if (event.key === 'Escape') toggleFullscreen(false);
        };
        window.addEventListener('keydown', handler);
        return () => window.removeEventListener('keydown', handler);
    }, [canvasFullscreen, toggleFullscreen]);

    const flow = useMemo(
        () => buildRouteFlow(plan, filteredRows, channelNameByID, onEditRequest, filteredMappings, onPriorityChange, onPriorityHover),
        [plan, filteredRows, channelNameByID, onEditRequest, filteredMappings, onPriorityChange, onPriorityHover],
    );

    const [nodes, setNodes, onNodesChange] = useNodesState<FlowNode>(flow.nodes);
    const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>(flow.edges);

    // 视口只在「换视图」时自动 fit（首次挂载 / 换方案 / 换筛选 / 由空变有），
    // 数据编辑（+1/−1、弹窗保存、增删映射、保存后回刷）只原地换节点，平移和缩放保持不动。
    // 判定见 canvas-viewport.ts 的 decideCanvasViewport（有单测）。
    const viewSignature = canvasViewSignature(viewMode, selectedChannelId, selectedMappingModel, query);
    const flowEmpty = flow.nodes.length === 0;
    const lastViewKeyRef = useRef<CanvasViewKey | null>(null);
    // 同方案重挂载时直接以已存视口起步，避免先闪一帧默认视口再跳。
    const [initialViewport] = useState(() => savedCanvasViewport(plan.id) ?? undefined);
    useEffect(() => {
        setNodes(flow.nodes);
        setEdges(flow.edges);
        const nextKey: CanvasViewKey = { planId: plan.id, view: viewSignature, empty: flowEmpty };
        const saved = savedCanvasViewport(plan.id);
        const action = decideCanvasViewport(lastViewKeyRef.current, nextKey, saved !== null);
        if (action === 'keep') {
            lastViewKeyRef.current = nextKey;
            return;
        }
        // 视图键在真正执行时才落账：被取消（StrictMode 双跑 / 紧接着又一次变化）时下次仍会重新判定。
        const raf = requestAnimationFrame(() => {
            lastViewKeyRef.current = nextKey;
            if (action === 'restore' && saved) {
                void setViewport(saved);
            } else {
                void fitView({ padding: 0.14, maxZoom: 1, duration: 220 });
            }
        });
        return () => cancelAnimationFrame(raf);
    }, [flow, flowEmpty, plan.id, viewSignature, setNodes, setEdges, fitView, setViewport]);

    // 视口兜底：平移/缩放结束和卸载时记下当前方案的视口，同方案重挂载时原位恢复。
    const planIdRef = useRef(plan.id);
    planIdRef.current = plan.id;
    const rememberViewport = useCallback((_event: unknown, viewport: { x: number; y: number; zoom: number }) => {
        rememberCanvasViewport(planIdRef.current, viewport);
    }, []);
    useEffect(() => () => {
        if (lastViewKeyRef.current && !lastViewKeyRef.current.empty) {
            rememberCanvasViewport(lastViewKeyRef.current.planId, getViewport());
        }
    }, [getViewport]);

    const showAll = useCallback(() => fitView({ padding: 0.12, duration: 400 }), [fitView]);

    // 小地图：照 React Flow 的惯例放右下角，但缩小一圈，并且可以收起（控制栏里的地图按钮）。
    // 宽屏默认展开，手机默认收起——390 宽的屏上它会正好压住右边那一列目标卡片。
    const isWide = useIsWideScreen();
    const [minimapPref, setMinimapPref] = useState<boolean | null>(null);
    const showMinimap = minimapPref ?? isWide;

    const focusReadable = useCallback(() => {
        if (nodes.length === 0) return;
        let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
        for (const node of nodes) {
            const { w, h } = flowNodeSize(node);
            minX = Math.min(minX, node.position.x);
            minY = Math.min(minY, node.position.y);
            maxX = Math.max(maxX, node.position.x + w);
            maxY = Math.max(maxY, node.position.y + h);
        }
        setCenter((minX + maxX) / 2, (minY + maxY) / 2, { zoom: 0.85, duration: 400 });
    }, [nodes, setCenter]);

    return (
        <section className="flex shrink-0 flex-col overflow-hidden rounded-2xl border border-border/70 bg-background/70 sm:min-h-0 sm:flex-1 sm:shrink">
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border/70 px-4 py-3">
                <div className="min-w-0">
                    <div className="flex items-center gap-2 text-sm font-black">
                        <GitBranch className="size-4 text-primary" />
                        <span>{t('routes.canvasTitle')}</span>
                        {onOpenJson ? (
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                className="h-6 rounded-full px-2.5 text-xs font-medium"
                                onClick={onOpenJson}
                                title={t('routes.batchButtonHint')}
                            >
                                JSON
                            </Button>
                        ) : null}
                    </div>
                    <p className="mt-1 hidden text-xs text-muted-foreground sm:block">{t('routes.canvasHint')}</p>
                </div>
                <div className="flex w-full flex-wrap items-center gap-2 text-[11px] text-muted-foreground sm:w-auto">
                    <div className="inline-flex items-center rounded-full border border-border/70 bg-background/60 p-0.5 text-xs">
                        <button
                            type="button"
                            className={cn(
                                'h-6 rounded-full px-2.5 text-xs font-medium transition-colors',
                                viewMode === 'all' ? 'bg-primary text-primary-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => setViewMode('all')}
                        >
                            {t('routes.viewAll')}
                        </button>
                        <button
                            type="button"
                            className={cn(
                                'h-6 rounded-full px-2.5 text-xs font-medium transition-colors',
                                viewMode === 'channel' ? 'bg-primary text-primary-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => setViewMode('channel')}
                        >
                            {t('routes.viewByChannel')}
                        </button>
                        <button
                            type="button"
                            className={cn(
                                'h-6 rounded-full px-2.5 text-xs font-medium transition-colors',
                                viewMode === 'mapping' ? 'bg-primary text-primary-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => setViewMode('mapping')}
                        >
                            {t('routes.viewByModel')}
                        </button>
                    </div>

                    {viewMode === 'channel' && (
                        <select
                            value={selectedChannelId}
                            onChange={(e) => setSelectedChannelId(e.target.value)}
                            aria-label={t('routes.filterChannel')}
                            className="h-7 rounded-full border border-border/70 bg-background/60 px-2.5 text-xs text-foreground outline-none focus:border-primary/50 max-w-[160px]"
                        >
                            <option value="">{t('routes.filterChannelAll')}</option>
                            {channels.map((ch) => (
                                <option key={ch.id} value={String(ch.id)}>
                                    #{ch.id} {ch.name}
                                </option>
                            ))}
                        </select>
                    )}

                    {viewMode === 'mapping' && (
                        <select
                            value={selectedMappingModel}
                            onChange={(e) => setSelectedMappingModel(e.target.value)}
                            aria-label={t('routes.filterModel')}
                            className="h-7 rounded-full border border-border/70 bg-background/60 px-2.5 text-xs text-foreground outline-none focus:border-primary/50 max-w-[160px]"
                        >
                            <option value="">{t('routes.filterModelAll')}</option>
                            {mappingModelOptions.map((model) => (
                                <option key={model} value={model}>
                                    {model}
                                </option>
                            ))}
                        </select>
                    )}

                    <div className="relative min-w-0 flex-1 sm:flex-none">
                        <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                        <input
                            value={query}
                            onChange={(event) => setQuery(event.target.value)}
                            placeholder={t('routes.searchPlaceholder')}
                            className="h-7 w-full rounded-full border border-border/70 bg-background/60 pl-7 pr-2 text-xs text-foreground outline-none focus:border-primary/50 sm:w-48"
                        />
                    </div>
                    <Badge variant="secondary" className="rounded-full">{planTitle(plan)}</Badge>
                    <Badge variant="outline" className="rounded-full">{t('routes.targetCount', { count: targetCount })}</Badge>
                </div>
            </div>

            {filteredRows.length === 0 && filteredMappings.length === 0 ? (
                <div className="px-4 py-8 text-center text-sm text-muted-foreground">
                    {rows.length === 0 ? (
                        t('routes.canvasEmpty')
                    ) : (
                        t('routes.filterEmpty')
                    )}
                </div>
            ) : (
                <div className={cn(
                    canvasFullscreen
                        ? 'fixed inset-0 z-50 h-[100dvh] w-screen bg-background p-2 sm:p-4'
                        // 手机：整页一起滚，画布本身拿到「视口减去顶栏和底部导航」那么高（390×844 上约 590px），
                        // 往上一滑画布就占满屏；不再挤在上下两块之间只剩 300px。宽屏照旧。
                        : 'h-[max(360px,calc(100dvh-16rem))] shrink-0 sm:min-h-0 sm:flex-1 sm:shrink sm:h-[clamp(340px,calc(100dvh-22rem),860px)]',
                    'transition-[height]',
                )}>
                    <ReactFlow<FlowNode, Edge>
                        nodes={nodes}
                        edges={edges}
                        onNodesChange={onNodesChange}
                        onEdgesChange={onEdgesChange}
                        nodeTypes={flowNodeTypes}
                        colorMode="system"
                        onMoveEnd={rememberViewport}
                        defaultViewport={initialViewport}
                        minZoom={0.15}
                        maxZoom={1.8}
                        nodesDraggable={false}
                        nodesConnectable={false}
                        elementsSelectable={false}
                        edgesFocusable={false}
                        zoomOnDoubleClick={false}
                        proOptions={{ hideAttribution: true }}
                    >
                        <Background variant={BackgroundVariant.Dots} gap={32} size={1} />
                        <Controls showInteractive={false} showFitView={false}>
                            <ControlButton
                                onClick={() => toggleFullscreen()}
                                title={canvasFullscreen ? t('routes.exitFullscreen') : t('routes.fullscreen')}
                                aria-label={canvasFullscreen ? t('routes.exitFullscreen') : t('routes.fullscreen')}
                            >
                                {canvasFullscreen
                                    ? <Minimize2 style={{ width: 14, height: 14 }} />
                                    : <Maximize2 style={{ width: 14, height: 14 }} />}
                            </ControlButton>
                            <ControlButton
                                onClick={() => setMinimapPref(!showMinimap)}
                                title={showMinimap ? t('routes.minimapHide') : t('routes.minimapShow')}
                                aria-label={showMinimap ? t('routes.minimapHide') : t('routes.minimapShow')}
                                aria-pressed={showMinimap}
                                data-testid="minimap-toggle"
                            >
                                <MapIcon style={{ width: 14, height: 14 }} />
                            </ControlButton>
                        </Controls>
                        {showMinimap ? (
                            <MiniMap
                                pannable
                                zoomable
                                position="bottom-right"
                                onClick={(_event, position) => setCenter(position.x, position.y, { zoom: 1, duration: 400 })}
                                nodeColor={miniMapNodeColor}
                                nodeStrokeWidth={2}
                                ariaLabel={t('routes.minimap')}
                                // 默认 200×150 太占地方；缩到 150×100（手机 120×80），贴边留 8px。
                                style={isWide ? { width: 150, height: 100, margin: 8 } : { width: 120, height: 80, margin: 6 }}
                                className="!rounded-lg !border !border-border/70 !bg-background/80 opacity-90 hover:opacity-100"
                            />
                        ) : null}
                        <Panel position="top-right" className="flex gap-1.5">
                            <button
                                type="button"
                                onClick={showAll}
                                className="rounded-full border border-border/70 bg-background/85 px-2.5 py-1 text-[11px] font-medium text-foreground shadow-sm backdrop-blur hover:bg-muted"
                            >
                                {t('routes.fitAll')}
                            </button>
                            <button
                                type="button"
                                onClick={focusReadable}
                                className="rounded-full border border-border/70 bg-background/85 px-2.5 py-1 text-[11px] font-medium text-foreground shadow-sm backdrop-blur hover:bg-muted"
                            >
                                {t('routes.zoomReadable')}
                            </button>
                        </Panel>
                    </ReactFlow>
                </div>
            )}
            {/* The scaled React Flow graph is an overview on phones. Use full-sized,
                unscaled actions in document flow for route priority and editing. */}
            {filteredRows.length > 0 && (
                <div className="space-y-3 border-t border-border/70 px-3 py-4 sm:hidden" aria-label={t('routes.canvasTitle')}>
                    {filteredRows.map((row) => (
                        <article key={row.requestKey || row.requestModel} className="space-y-2 rounded-xl border border-border/70 bg-card p-3">
                            <div className="flex items-start justify-between gap-2">
                                <div className="min-w-0 flex-1">
                                    <div className="break-all font-mono text-xs font-semibold">{row.requestModel}</div>
                                    <div className="mt-1 text-xs text-muted-foreground">
                                        {t(isSpreadMode(row.mode) ? 'routes.modeSpread' : 'routes.modeFillFirst')}
                                    </div>
                                </div>
                                <Button type="button" variant="outline" size="sm" className="h-11 shrink-0"
                                    onClick={() => onEditRequest(row.requestModel)}>
                                    <PencilLine className="size-4" />{t('routes.quickEdit')}
                                </Button>
                            </div>
                            {row.targets.map((target, index) => {
                                const priority = clampRoutePriority(displayPriority(target, row.mode));
                                const spread = isSpreadMode(row.mode);
                                const lower = spread ? priority - 1 : priority + 1;
                                const higher = spread ? priority + 1 : priority - 1;
                                return (
                                    <div key={target.id || index}
                                        className="flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-lg bg-muted/40 p-2">
                                        <div className="min-w-0 flex-1">
                                            <div className="break-words text-sm font-medium">
                                                {channelNameByID.get(target.channel_id) ?? t('routes.missingChannel', { id: target.channel_id })}
                                            </div>
                                            <div className="break-all text-xs text-muted-foreground">{target.upstream_model}</div>
                                        </div>
                                        <div className="flex shrink-0 items-center gap-1">
                                            <Button type="button" variant="outline" size="icon" className="size-11"
                                                disabled={!target.id || (spread ? priority <= 1 : priority >= Number.MAX_SAFE_INTEGER)}
                                                aria-label={t(spread ? 'routes.tierDown' : 'routes.moveDown')}
                                                onClick={() => target.id && onPriorityChange?.(target.id, clampRoutePriority(lower))}>−</Button>
                                            <span className="min-w-5 text-center text-xs font-semibold"
                                                aria-label={t('routes.priorityLabel')}>{priority}</span>
                                            <Button type="button" variant="outline" size="icon" className="size-11"
                                                disabled={!target.id || (spread ? priority >= Number.MAX_SAFE_INTEGER : priority <= 1)}
                                                aria-label={t(spread ? 'routes.tierUp' : 'routes.moveUp')}
                                                onClick={() => target.id && onPriorityChange?.(target.id, clampRoutePriority(higher))}>+</Button>
                                        </div>
                                    </div>
                                );
                            })}
                        </article>
                    ))}
                </div>
            )}
        </section>
    );
}

export function RouteFlowCanvas(props: RouteFlowCanvasProps) {
    return (
        <ReactFlowProvider>
            <RouteFlowCanvasInner {...props} />
        </ReactFlowProvider>
    );
}
