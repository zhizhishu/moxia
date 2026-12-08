'use client';

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { ReactFlow, ReactFlowProvider, Background, BackgroundVariant, Controls, ControlButton, MiniMap, Panel, useNodesState, useEdgesState, useReactFlow, type Edge } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import { GitBranch, MapIcon, Maximize2, Minimize2, PencilLine, Search } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { SearchableSelect } from '@/components/ui/searchable-select';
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
// 手机（< md）默认看可读列表，按需切到拓扑；服务端快照不算手机，桌面不会先闪一帧列表。
const NARROW_QUERY = '(max-width: 767px)';

const subscribeTo = (query: string) => (onChange: () => void) => {
    const mq = window.matchMedia(query);
    mq.addEventListener('change', onChange);
    return () => mq.removeEventListener('change', onChange);
};
const subscribeWide = subscribeTo(WIDE_QUERY);
const subscribeNarrow = subscribeTo(NARROW_QUERY);
const useMediaQuery = (query: string, subscribe: (onChange: () => void) => () => void): boolean =>
    useSyncExternalStore(subscribe, () => (typeof window === 'undefined' || !window.matchMedia ? false : window.matchMedia(query).matches), () => false);
const useIsWideScreen = () => useMediaQuery(WIDE_QUERY, subscribeWide);
const useIsNarrowScreen = () => useMediaQuery(NARROW_QUERY, subscribeNarrow);

// 画布顶栏的筛选下拉：沿用旧的圆角胶囊几何（桌面 28px），手机仍是 44px 热区。
const filterSelectClass = 'h-7 max-w-[160px] shrink-0 rounded-full border-border/70 bg-background/60 px-2 text-xs text-foreground max-sm:min-h-11';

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
    // 手机（< md）默认看可读列表：整张拓扑缩到 390px 上看不清；桌面 md+ 照旧直接给整张图。
    const isNarrow = useIsNarrowScreen();
    const [mobilePane, setMobilePane] = useState<'list' | 'graph'>('list');
    const q = query.trim().toLowerCase();

    const mappingModelOptions = useMemo(() => {
        const set = new Set<string>();
        rows.forEach((r) => set.add(r.requestModel));
        channelMappings.forEach((m) => set.add(m.fromModel));
        return Array.from(set).sort((a, b) => a.localeCompare(b));
    }, [rows, channelMappings]);

    // 下拉选项带上「全部」空串项：SearchableSelect 允许空值，不需要 Radix 的哨兵值。
    const channelFilterOptions = useMemo(() => [
        { value: '', label: t('routes.filterChannelAll') },
        ...channels.map((ch) => ({ value: String(ch.id), label: `#${ch.id} ${ch.name}`, keywords: ch.name })),
    ], [channels]);
    const modelFilterOptions = useMemo(() => [
        { value: '', label: t('routes.filterModelAll') },
        ...mappingModelOptions.map((model) => ({ value: model, label: model })),
    ], [mappingModelOptions]);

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
                    // 按渠道筛：这条规则没挂该渠道就是没东西可看。没筛渠道时 0 条也要留着（空规则）。
                    if (!targets.length) return null;
                }

                if (!q) {
                    return { ...row, targets };
                }

                if (row.requestModel.toLowerCase().includes(q)) {
                    return { ...row, targets };
                }
                // 空规则没有渠道名 / 实际模型可搜：请求模型没命中就只剩空壳，不显示。
                if (!targets.length) return null;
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

    // 只有手机上「有可读目标行且用户选了列表」才收起画布；其余情况（桌面、映射视图里只剩映射）都给画布。
    const hasContent = filteredRows.length > 0 || filteredMappings.length > 0;
    const showList = isNarrow && mobilePane === 'list' && filteredRows.length > 0;
    const graphVisible = hasContent && !showList;

    const targetCount = rows.reduce((sum, row) => sum + row.targets.length, 0);

    // ── ReactFlow 无限画布 ──
    const { fitView, setCenter, setViewport, getViewport } = useReactFlow();

    // 全屏切换、画布重新露出后容器尺寸变了要重新自适应。ReactFlow 靠 ResizeObserver 异步拿新尺寸，
    // 单个 rAF 会读到旧尺寸导致 fitView 对不齐，故用双 rAF 等布局与观察器都落定后再走（807e22b）。
    const afterLayout = useCallback((run: () => void) => {
        let inner = 0;
        const outer = requestAnimationFrame(() => { inner = requestAnimationFrame(run); });
        return () => { cancelAnimationFrame(outer); cancelAnimationFrame(inner); };
    }, []);
    const fitSoon = useCallback(() => { afterLayout(() => { fitView({ padding: 0.14, maxZoom: 1, duration: 220 }); }); }, [afterLayout, fitView]);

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
    const hiddenViewRef = useRef<string | null>(null);
    // 同方案重挂载时直接以已存视口起步，避免先闪一帧默认视口再跳。
    const [initialViewport] = useState(() => savedCanvasViewport(plan.id) ?? undefined);
    useEffect(() => {
        // 画布收起（手机看列表）时不摆节点、也不落视图键：容器是 0×0，此刻的视口不是用户的意图。
        // 记住收起前的视图签名：若在列表态切过筛选，重新露出时强制重新 fit，不恢复过期缩放。
        if (!graphVisible) {
            if (lastViewKeyRef.current !== null) hiddenViewRef.current = lastViewKeyRef.current.view;
            lastViewKeyRef.current = null;
            return;
        }
        setNodes(flow.nodes);
        setEdges(flow.edges);
        const nextKey: CanvasViewKey = { planId: plan.id, view: viewSignature, empty: flowEmpty };
        const viewChangedWhileHidden = hiddenViewRef.current !== null && hiddenViewRef.current !== viewSignature;
        hiddenViewRef.current = null;
        const saved = savedCanvasViewport(plan.id);
        const action = viewChangedWhileHidden ? 'fit' : decideCanvasViewport(lastViewKeyRef.current, nextKey, saved !== null);
        if (action === 'keep') {
            lastViewKeyRef.current = nextKey;
            return;
        }
        // 视图键在真正执行时才落账：被取消（StrictMode 双跑 / 紧接着又一次变化）时下次仍会重新判定。
        return afterLayout(() => {
            lastViewKeyRef.current = nextKey;
            if (action === 'restore' && saved) {
                void setViewport(saved);
            } else {
                void fitView({ padding: 0.14, maxZoom: 1, duration: 220 });
            }
        });
    }, [graphVisible, flow, flowEmpty, plan.id, viewSignature, setNodes, setEdges, fitView, setViewport, afterLayout]);

    // 视口兜底：平移/缩放结束和卸载时记下当前方案的视口，同方案重挂载时原位恢复。
    const planIdRef = useRef(plan.id);
    planIdRef.current = plan.id;
    const graphVisibleRef = useRef(graphVisible);
    graphVisibleRef.current = graphVisible;
    const rememberViewport = useCallback((_event: unknown, viewport: { x: number; y: number; zoom: number }) => {
        // 画布收起时不记账：0×0 容器里的平移/缩放是假的，记下会把用户的真实视口冲掉。
        if (!graphVisibleRef.current) return;
        rememberCanvasViewport(planIdRef.current, viewport);
    }, []);
    useEffect(() => () => {
        if (graphVisibleRef.current && lastViewKeyRef.current && !lastViewKeyRef.current.empty) {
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
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/70 px-3 py-2 sm:gap-3 sm:px-4 sm:py-3">
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2 text-sm font-black">
                        <GitBranch className="size-4 text-primary" />
                        <span>{t('routes.canvasTitle')}</span>
                        {onOpenJson ? (
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                data-compact="true"
                                className="h-6 rounded-full px-2 text-xs font-medium max-sm:min-h-0 max-sm:min-w-0"
                                onClick={onOpenJson}
                                title={t('routes.batchButtonHint')}
                            >
                                JSON
                            </Button>
                        ) : null}
                        {/* 手机默认看列表：一键换到拓扑画布，再一键回到列表。桌面 md+ 没这一层，直接给整张图。 */}
                        {filteredRows.length > 0 && (
                            <button type="button" data-compact="true" onClick={() => setMobilePane(mobilePane === 'graph' ? 'list' : 'graph')} aria-pressed={mobilePane === 'graph'}
                                className="h-6 shrink-0 whitespace-nowrap rounded-full border border-border/70 bg-background/60 px-2 text-xs font-medium text-foreground md:hidden">
                                {mobilePane === 'graph' ? '返回列表' : '查看拓扑画布'}
                            </button>
                        )}
                    </div>
                </div>
                <div className="flex w-full flex-wrap items-center gap-2 text-[11px] text-muted-foreground sm:w-auto">
                    <div className="inline-flex shrink-0 items-center rounded-full border border-border/70 bg-background/60 p-0.5 text-xs">
                        <button
                            type="button"
                            data-compact="true"
                            className={cn(
                                'h-6 shrink-0 whitespace-nowrap rounded-full px-2 text-xs font-medium transition-colors',
                                viewMode === 'all' ? 'bg-primary text-primary-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => setViewMode('all')}
                        >
                            {t('routes.viewAll')}
                        </button>
                        <button
                            type="button"
                            data-compact="true"
                            className={cn(
                                'h-6 shrink-0 whitespace-nowrap rounded-full px-2 text-xs font-medium transition-colors',
                                viewMode === 'channel' ? 'bg-primary text-primary-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => setViewMode('channel')}
                        >
                            {t('routes.viewByChannel')}
                        </button>
                        <button
                            type="button"
                            data-compact="true"
                            className={cn(
                                'h-6 shrink-0 whitespace-nowrap rounded-full px-2 text-xs font-medium transition-colors',
                                viewMode === 'mapping' ? 'bg-primary text-primary-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => setViewMode('mapping')}
                        >
                            {t('routes.viewByModel')}
                        </button>
                    </div>

                    {viewMode === 'channel' && (
                        <SearchableSelect value={selectedChannelId} onValueChange={setSelectedChannelId} ariaLabel={t('routes.filterChannel')}
                            placeholder={t('routes.filterChannelAll')} searchPlaceholder={t('routes.filterChannel')}
                            className={filterSelectClass} options={channelFilterOptions} />
                    )}

                    {viewMode === 'mapping' && (
                        <SearchableSelect value={selectedMappingModel} onValueChange={setSelectedMappingModel} ariaLabel={t('routes.filterModel')}
                            placeholder={t('routes.filterModelAll')} searchPlaceholder={t('routes.filterModel')}
                            className={filterSelectClass} options={modelFilterOptions} />
                    )}

                    <div className="relative w-full min-w-0 sm:w-auto sm:flex-none">
                        <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                        <input
                            value={query}
                            onChange={(event) => setQuery(event.target.value)}
                            placeholder={t('routes.searchPlaceholder')}
                            className="h-7 w-full min-w-[8rem] rounded-full border border-border/70 bg-background/60 pl-7 pr-2 text-xs text-foreground outline-none focus:border-primary/50 max-sm:w-full sm:w-44"
                        />
                    </div>
                    <Badge variant="secondary" className="max-w-full shrink-0 truncate rounded-full">{planTitle(plan)}</Badge>
                    <Badge variant="outline" className="max-w-full shrink-0 truncate rounded-full">{t('routes.targetCount', { count: targetCount })}</Badge>
                </div>
            </div>

            {!hasContent ? (
                <div className="px-4 py-8 text-center text-sm text-muted-foreground">
                    {rows.length === 0 ? (
                        t('routes.canvasEmpty')
                    ) : (
                        t('routes.filterEmpty')
                    )}
                </div>
            ) : null}
            {graphVisible ? (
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
                        <Controls
                            showInteractive={false}
                            showFitView={false}
                            // 手机（md 以下）非全屏时抬到底部导航（--mobile-nav-height）+ 16px 之上；! 压上游无 layer 的 bottom:0，
                            // min-* 压 globals 的 44px 热区，!size-8 压上游 26px。md+ 与全屏一个类都不加，零改动。
                            className={cn(!canvasFullscreen && 'max-md:!bottom-[calc(var(--mobile-nav-height)+1rem)]', 'max-md:[&_button]:min-h-0 max-md:[&_button]:min-w-0 max-md:[&_button]:!size-8')}
                        >
                            <ControlButton data-compact="true"
                                onClick={() => toggleFullscreen()}
                                title={canvasFullscreen ? t('routes.exitFullscreen') : t('routes.fullscreen')}
                                aria-label={canvasFullscreen ? t('routes.exitFullscreen') : t('routes.fullscreen')}
                            >
                                {canvasFullscreen
                                    ? <Minimize2 style={{ width: 14, height: 14 }} />
                                    : <Maximize2 style={{ width: 14, height: 14 }} />}
                            </ControlButton>
                            <ControlButton data-compact="true"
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
                                type="button" data-compact="true"
                                onClick={showAll}
                                className="rounded-full border border-border/70 bg-background/85 px-2 py-1 text-[11px] font-medium text-foreground shadow-sm backdrop-blur hover:bg-muted max-md:h-7"
                            >
                                {t('routes.fitAll')}
                            </button>
                            <button
                                type="button" data-compact="true"
                                onClick={focusReadable}
                                className="rounded-full border border-border/70 bg-background/85 px-2 py-1 text-[11px] font-medium text-foreground shadow-sm backdrop-blur hover:bg-muted max-md:h-7"
                            >
                                {t('routes.zoomReadable')}
                            </button>
                        </Panel>
                    </ReactFlow>
                </div>
            ) : null}
            {/* 手机默认看列表：全尺寸、不缩放的优先级和编辑都在这里；要看拓扑再一键切过去。 */}
            {showList ? (
                <div className="space-y-3 border-t border-border/70 px-3 py-4 md:hidden" aria-label={t('routes.canvasTitle')}>
                    {filteredRows.map((row) => (
                        <article key={row.requestKey || row.requestModel} className="space-y-2 rounded-xl border border-border/70 bg-card p-3">
                            <div className="flex items-start justify-between gap-2">
                                <div className="min-w-0 flex-1">
                                    <div className="break-all font-mono text-xs font-semibold">{row.requestModel}</div>
                                    <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                        {t(isSpreadMode(row.mode) ? 'routes.modeSpread' : 'routes.modeFillFirst')}
                                        {row.targets.length === 0 ? (
                                            <Badge variant="outline" title={t('routes.emptyRuleHint')} className="rounded-full border-amber-500/50 text-amber-700 dark:text-amber-300">{t('routes.noChannelsBound')}</Badge>
                                        ) : null}
                                    </div>
                                </div>
                                <Button type="button" variant="outline" size="sm" className="h-11 shrink-0"
                                    onClick={() => onEditRequest(row.requestModel)}>
                                    <PencilLine className="size-4" />{t(row.targets.length === 0 ? 'routes.addOrEditChannel' : 'routes.quickEdit')}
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
            ) : null}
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
