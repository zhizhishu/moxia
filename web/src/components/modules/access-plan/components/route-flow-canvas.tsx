'use client';

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { ReactFlow, ReactFlowProvider, Background, BackgroundVariant, Controls, ControlButton, MiniMap, Panel, useNodesState, useEdgesState, useReactFlow, type Edge } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import { MapIcon, Maximize2, Minimize2 } from 'lucide-react';
import { cn } from '@/lib/utils';
import { buildRouteFlow } from '../build-route-flow';
import { sameActivity, type CanvasActivity } from '../canvas-activity';
import { RouteCanvasLive } from './route-canvas-live';
import { canvasViewSignature, decideCanvasViewport, rememberCanvasViewport, savedCanvasViewport, type CanvasViewKey } from '../canvas-viewport';
import { flowNodeSize, miniMapNodeColor } from '../flow-layout';
import type { FlowNode, RouteFlowCanvasProps } from '../flow-types';
import { EMPTY_ROUTE_FILTERS, filterBoundRows, filterChannelMappings, matchedUnboundCount, splitRouteRows, unboundEntries, withChannelState, type RouteCanvasFilters } from '../route-canvas-projection';
import { accessPlanText } from '../text';
import { flowNodeTypes } from './flow-cards';
import { RouteCanvasEmpty } from './route-canvas-empty';
import { RouteCanvasToolbar } from './route-canvas-toolbar';
import { RouteMobileList } from './route-mobile-list';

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

function RouteFlowCanvasInner({
    plan, rows: configuredRows, channels, channelMappings, onEditRequest, onPriorityChange, onPriorityHover, onOpenJson,
    onSave, saveDisabled, saveBusy, draft, saveFailed, configError, staleTargetCount = 0,
}: RouteFlowCanvasProps) {
    const t = accessPlanText;
    const rows = useMemo(() => withChannelState(configuredRows, channels), [configuredRows, channels]);
    const channelNameByID = useMemo(() => new Map(channels.map((channel) => [channel.id, channel.name])), [channels]);

    const [filters, setFilters] = useState<RouteCanvasFilters>(EMPTY_ROUTE_FILTERS);
    const [unboundOpen, setUnboundOpen] = useState(false);
    // 手机（< md）默认看可读列表：整张拓扑缩到 390px 上看不清；桌面 md+ 照旧直接给整张图。
    const isNarrow = useIsNarrowScreen();
    const [mobilePane, setMobilePane] = useState<'list' | 'graph'>('list');
    const onFiltersChange = useCallback((patch: Partial<RouteCanvasFilters>) => {
        setFilters((current) => ({ ...current, ...patch }));
    }, []);

    // 完整行先拆两拨：真线路（含停用目标）画进主图 / 手机列表，待配规则只从顶栏入口打开。
    // 渠道筛选只作用在真线路上：筛掉的线路绝不会被当成待配，待配也绝不会冒充某个渠道的空行。
    const { boundRows, unboundRows } = useMemo(() => splitRouteRows(rows), [rows]);
    const filteredRows = useMemo(() => filterBoundRows(boundRows, filters, channelNameByID), [boundRows, filters, channelNameByID]);
    const filteredMappings = useMemo(() => filterChannelMappings(channelMappings, filters), [channelMappings, filters]);
    const pendingEntries = useMemo(() => unboundEntries(unboundRows, filters), [unboundRows, filters]);
    const pendingMatched = useMemo(() => matchedUnboundCount(pendingEntries), [pendingEntries]);

    // 下拉选项：渠道来自 channels；模型来自全部规则行（含待配）+ 映射的 from，待配模型也能被筛到。
    // SearchableSelect 允许空值当「全部」项，不需要 Radix 的哨兵值。
    const channelFilterOptions = useMemo(() => [
        { value: '', label: t('routes.filterChannelAll') },
        ...channels.map((channel) => ({ value: String(channel.id), label: `#${channel.id} ${channel.name}`, keywords: channel.name })),
    ], [channels]);
    const modelFilterOptions = useMemo(() => {
        const set = new Set<string>();
        rows.forEach((row) => set.add(row.requestModel));
        channelMappings.forEach((mapping) => set.add(mapping.fromModel));
        return [
            { value: '', label: t('routes.filterModelAll') },
            ...Array.from(set).sort((a, b) => a.localeCompare(b)).map((model) => ({ value: model, label: model })),
        ];
    }, [rows, channelMappings]);

    // 只有手机上「有已绑定的可读目标行且用户选了列表」才收起画布；桌面、只剩映射时都给画布。
    const hasContent = filteredRows.length > 0 || filteredMappings.length > 0;
    const showList = isNarrow && mobilePane === 'list' && filteredRows.length > 0;
    const graphVisible = hasContent && !showList;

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
    const [activity, setActivity] = useState<CanvasActivity>(() => new Map());
    const onActivity = useCallback((next: CanvasActivity) => {
        setActivity(prev => sameActivity(prev, next) ? prev : next);
    }, []);
    const visibleActivity = draft || saveBusy || saveFailed || configError || !plan.enabled ? undefined : activity;
    const markedNodes = useMemo(() => {
        if (!visibleActivity?.size) return nodes;
        return nodes.map(node => {
            if (node.type !== 'target' || !node.data.enabled || !node.data.activityKey) return node;
            const mark = visibleActivity.get(node.data.activityKey);
            return mark ? { ...node, data: { ...node.data, activity: mark } } : node;
        });
    }, [nodes, visibleActivity]);
    const live = <RouteCanvasLive planID={plan.id} onActivity={onActivity} disabled={!plan.enabled}
        busy={saveBusy} draft={draft} failed={saveFailed} configError={configError} />;

    // 视口只在「换视图」时自动 fit（首次挂载 / 换方案 / 换筛选 / 由空变有），
    // 数据编辑（+1/−1、弹窗保存、增删映射、保存后回刷）只原地换节点，平移和缩放保持不动。
    // 判定见 canvas-viewport.ts 的 decideCanvasViewport（有单测）。
    const viewSignature = canvasViewSignature(filters.viewMode, filters.channelId, filters.model, filters.query);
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
            <RouteCanvasToolbar
                filters={filters}
                onFiltersChange={onFiltersChange}
                channelOptions={channelFilterOptions}
                modelOptions={modelFilterOptions}
                pending={{ entries: pendingEntries, open: unboundOpen, onOpenChange: setUnboundOpen, onEditRequest }}
                onOpenJson={onOpenJson}
                paneToggle={filteredRows.length > 0 ? {
                    label: t(mobilePane === 'graph' ? 'routes.backToList' : 'routes.viewGraph'),
                    pressed: mobilePane === 'graph',
                    onToggle: () => setMobilePane((pane) => (pane === 'graph' ? 'list' : 'graph')),
                } : undefined}
                save={{ disabled: saveDisabled === true, busy: saveBusy === true, onSave: () => onSave?.() }}
                staleTargetCount={staleTargetCount}
                liveStatus={canvasFullscreen ? null : live}
            />
            {/* 主图没有可画的线路时：真没规则 / 全是待配 / 被筛选筛空 三种情况分开说，
                且即使只剩映射带，指引与「打开待配渠道」入口也照旧可见（不丢掉首个可绑定的入口）。 */}
            {filteredRows.length === 0 ? (
                <RouteCanvasEmpty
                    ruleCount={rows.length}
                    pendingCount={unboundRows.length}
                    matchedCount={pendingMatched}
                    mappingsVisible={filteredMappings.length > 0}
                    onOpenPending={() => setUnboundOpen(true)}
                    onOpenJson={onOpenJson}
                />
            ) : null}
            {graphVisible ? (
                <div className={cn(
                    canvasFullscreen
                        ? 'fixed inset-0 z-50 h-[100dvh] w-screen bg-background p-2 sm:p-4'
                        // 手机：整页一起滚，画布本身拿到「视口减去顶栏和底部导航」那么高（390×844 上约 590px），
                        // 往上一滑画布就占满屏；不再挤在上下两块之间只剩 300px。宽屏照旧（顶栏合并后多让出 1rem）。
                        : 'h-[max(360px,calc(100dvh-16rem))] shrink-0 sm:min-h-0 sm:flex-1 sm:shrink sm:h-[clamp(340px,calc(100dvh-21rem),860px)]',
                    'transition-[height]',
                )}>
                    <ReactFlow<FlowNode, Edge>
                        nodes={markedNodes}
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
                        {canvasFullscreen && <Panel position="top-left">{live}</Panel>}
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
            {/* 手机默认看列表：全尺寸、不缩放的优先级和编辑都在这里，只吃已绑定的行。 */}
            {showList ? (
                <RouteMobileList
                    activity={visibleActivity}
                    rows={filteredRows}
                    channelNameByID={channelNameByID}
                    onEditRequest={onEditRequest}
                    onPriorityChange={onPriorityChange}
                />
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
