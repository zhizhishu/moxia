'use client';

// LiveActivityPanel 从 log/index.tsx 抽成独立文件（fix-ui1127a）：实时标签整页复用。
// 逻辑与原实现一致——在途请求 + 救援干预的展示与操作（中止/转救援/指定渠道重试）。
//
// Track 18（整页形态）：滚动归 LiveTab 那唯一一个原生视口，本组件不再自带第二根滚动条。
// 它只产出「救援行 + 在途行」；在途超过 LIVE_VIRTUAL_THRESHOLD 且视口 ref 就绪时，把行交给
// live-virtual-rows，用的还是宿主传下来的同一个 viewport。上面（状态条 / chips / 筛选格 /
// 救援行）会动态变高，所以虚拟起点不是常量：这里量列表宿主的 offsetTop 当 scrollMargin，
// 并用 ResizeObserver + MutationObserver 跟住上面内容的变化，偏移一变就重算。
// 嵌入形态（!fullPage）保留原契约：可折叠、max-h 高限、无内容整块返回 null；视觉上与新暖石托盘共用一份。

import { renderLiveStateRow } from './live-state-row';
import { FinishedLiveList } from './live-finished-list';
import { renderLiveFinishedRow } from './live-finished-row';
import { partitionLiveStates, isFinishedState } from '../../../api/endpoints/log/hooks/request-state-feed';
import { renderLiveInterventionRow, type InterventionCandidate, type InterventionDraft } from './live-intervention-row';
import { LIVE_VIRTUAL_THRESHOLD, LiveVirtualRows } from './live-virtual-rows';
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type SyntheticEvent } from 'react';
import { type RequestState } from '@/api/endpoints/log';
import { useAbortIntervention, useAbortRunningRequest, useRescueRunningRequest, useInterventionList, useRetryIntervention, type InterventionSnapshot } from '@/api/endpoints/intervention';
// 与 model-audit/Queue.tsx 同一写法：相对路径直达共享辅助，测试可原样加载真模块。
import { getApiErrorMessage } from '../../../api/error-message';
import { useTranslations } from 'next-intl';
import { Badge } from '@/components/ui/badge';
import { cn } from '@/lib/utils';
import { toast } from '@/components/common/Toast';
import { ChevronDown, Loader2, WifiOff } from 'lucide-react';
import { LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY } from '@/lib/log-auto-refresh';

/** 读面板折叠状态的本地记忆：没有 window（SSR）/ 隐私模式都不抛错，默认展开。 */
function readCollapsedStored(): boolean {
    if (typeof window === 'undefined') return false;
    try {
        return window.localStorage.getItem(LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY) === '1';
    } catch {
        return false;
    }
}

/** 写面板折叠状态：写不进（配额满 / 只读 / 隐私模式）就只在本次会话生效。 */
function writeCollapsedStored(collapsed: boolean): void {
    if (typeof window === 'undefined') return;
    try {
        window.localStorage.setItem(LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY, collapsed ? '1' : '0');
    } catch {
        // 忽略：收起/展开本身照常生效。
    }
}

// 服务端没有布局：用同形 hook 避掉 useLayoutEffect 的 SSR 告警；客户端仍是「量完再画」的时机，
// 虚拟行不会先落到错误位置再跳一下。
const useIsomorphicLayoutEffect = typeof window === 'undefined' ? useEffect : useLayoutEffect;

const EMPTY_DRAFT: InterventionDraft = { channelID: '', keyID: '', modelName: '' };

export interface LiveActivityPanelProps {
    isAdmin: boolean;
    enabled: boolean;
    requestStates: RequestState[];
    requestStateConnected: boolean;
    historyLogIDs: ReadonlySet<number>;
    // fullPage=true：日志页「实时」标签的整页形态（fix-ui1127a）——不可折叠、
    // 不限高度、在途行做虚拟化，滚动视口由宿主（LiveTab）提供。
    fullPage?: boolean;
    // 整页形态的唯一滚动视口（LiveTab 的原生纵滚容器）。传进来后本组件不再自己滚；
    // 为空（首帧 ref 未就绪）时保持自然流，不挂虚拟列表。
    scrollElement?: HTMLElement | null;
    // 整页形态「救援与在途都空」时的兜底空态（可国际化）。嵌入形态仍然返回 null。
    emptyFallback?: ReactNode;
}

export function LiveActivityPanel({
    isAdmin,
    enabled,
    requestStates,
    requestStateConnected,
    historyLogIDs,
    fullPage = false,
    scrollElement = null,
    emptyFallback = null,
}: LiveActivityPanelProps) {
    const t = useTranslations('log.live');
    // 「用户名 · Key 名」的文案复用日志页已有的 log.list.chips.user / key（三语都有），
    // 不在这里新造键：面板只负责把真实名字（或 #ID 回退）交给行渲染。
    const tLog = useTranslations('log');
    const { data: interventions = [], isSuccess } = useInterventionList({ enabled: isAdmin && enabled });
    const retryIntervention = useRetryIntervention();
    const abortIntervention = useAbortIntervention();
    const abortRunningRequest = useAbortRunningRequest();
    const rescueRunningRequest = useRescueRunningRequest();
    const [rescuingIDs, setRescuingIDs] = useState<Set<number>>(() => new Set());
    const [abortingIDs, setAbortingIDs] = useState<Set<number>>(() => new Set());
    const [drafts, setDrafts] = useState<Record<string, InterventionDraft>>({});
    // 可折叠，本地记住：手机上三五条实时请求就能占掉三分之一屏，收起后只留一行计数。
    const [collapsedStateValue, setCollapsedState] = useState<boolean>(readCollapsedStored);
    const collapsed = fullPage ? false : collapsedStateValue;
    const toggleCollapsed = () => {
        if (fullPage) return;
        setCollapsedState((previous) => {
            const next = !previous;
            writeCollapsedStored(next);
            return next;
        });
    };

    useEffect(() => {
        if (!enabled || !isSuccess) return;
        const activeIDs = new Set(interventions.map((item) => item.id));
        setDrafts((previous) => {
            if (Object.keys(previous).every((id) => activeIDs.has(id))) return previous;
            return Object.fromEntries(Object.entries(previous).filter(([id]) => activeIDs.has(id)));
        });
    }, [enabled, interventions, isSuccess]);
    // 嵌入形态自己的滚动视口（max-h 高限那一个）。
    const scrollParentRef = useRef<HTMLDivElement | null>(null);
    // 整页形态里在途行的起点：它上面的一切（状态条 / chips / 筛选格 / 救援行）多高，虚拟偏移就是多少。
    const runningListRef = useRef<HTMLDivElement | null>(null);
    const [scrollMargin, setScrollMargin] = useState(0);

    useIsomorphicLayoutEffect(() => {
        if (!fullPage || !scrollElement) return;
        const measure = () => {
            const host = runningListRef.current;
            if (!host) return;
            // offsetTop 相对视口（滚动容器是 relative 的 offsetParent），与滚动位置无关。
            const next = Math.max(0, Math.round(host.offsetTop || 0));
            setScrollMargin((previous) => (previous === next ? previous : next));
        };
        measure();
        if (typeof ResizeObserver === 'undefined') return;
        const resize = new ResizeObserver(measure);
        // 视口每个直属块（状态条 / chips / 桌面筛选 / 面板）尺寸一变就重量：换行、筛选出现、
        // 救援行增删、iOS 工具栏让位都会走到这里。
        const watchBlocks = () => {
            resize.disconnect();
            resize.observe(scrollElement);
            for (const block of Array.from(scrollElement.children)) resize.observe(block);
        };
        watchBlocks();
        // 直属块本身会新增/移除（chips 与筛选格是有条件渲染的）：childList 一变就重新挂观察。
        const mutation = typeof MutationObserver === 'undefined'
            ? null
            : new MutationObserver(() => { watchBlocks(); measure(); });
        mutation?.observe(scrollElement, { childList: true });
        return () => {
            resize.disconnect();
            mutation?.disconnect();
        };
    }, [fullPage, scrollElement]);

    const candidatesFor = (item: InterventionSnapshot): InterventionCandidate[] =>
        (item.allowed_channels ?? []).map((entry) => ({
            id: entry.channel_id, name: entry.channel_name || `ch#${entry.channel_id}`,
            modelName: entry.model_name, keys: entry.keys ?? [],
        }));
    const activeInterventions = useMemo(() => {
        if (!isAdmin || !enabled) return [];
        return interventions.filter(
            (item) => item.log_id === undefined || !historyLogIDs.has(item.log_id)
        );
    }, [enabled, historyLogIDs, interventions, isAdmin]);
    const activeInterventionIDs = useMemo(() => {
        return new Set(activeInterventions.map((item) => item.id));
    }, [activeInterventions]);
    // 进行中 / 刚结束分区：服务端按 finished_at + 保留期(30–60s) 保留终态，前端只读不再自己猜 TTL。
    // 终态区用分区后的 finished（按完成时间倒序，「最新结束的排最前」是那一段的展示口径）。
    const groupedStates = useMemo(() => partitionLiveStates(enabled ? requestStates : []), [enabled, requestStates]);
    // 在途行的顺序归数据层（LiveTab 默认按已耗时/started_at 排序后传进来）：面板不得重排。
    // 重排会换掉行的渲染次序，而虚拟列表的 key 是「该行自己的 id」（Track 18 契约）——
    // 同一行在增删/重排后必须继续用同一个 key，展开中的 details 不能被结构变化顶回去。
    const runningStates = useMemo(() => {
        const visible = enabled ? requestStates : [];
        return visible.filter((state) => !isFinishedState(state)
            && (!state.intervention_id || !activeInterventionIDs.has(state.intervention_id)));
    }, [activeInterventionIDs, enabled, requestStates]);
    const finishedStates = groupedStates.finished;

    const updateDraft = (id: string, patch: Partial<InterventionDraft>) => {
        setDrafts((previousDrafts) => {
            const currentDraft = previousDrafts[id] ?? EMPTY_DRAFT;
            return { ...previousDrafts, [id]: { ...currentDraft, ...patch } };
        });
    };
    const retryHeldRequest = (intervention: InterventionSnapshot) => {
        const draft = drafts[intervention.id];
        const channelID = Number(draft?.channelID);
        if (!Number.isFinite(channelID) || channelID <= 0) {
            toast.error('先选一个要重试的渠道');
            return;
        }
        const keyID = Number(draft?.keyID);
        const option = candidatesFor(intervention).find((entry) => entry.id === channelID && entry.modelName === draft?.modelName);
        if (!option || !option.keys.some((key) => key.id === keyID)) {
            toast.error(t('noAllowedChannel'));
            return;
        }
        retryIntervention.mutate(
            {
                id: intervention.id,
                request: {
                    channel_id: channelID,
                    key_id: keyID,
                    model_name: option.modelName,
                },
            },
            {
                onSuccess: () => toast.success('已指定渠道立即重试'),
                onError: (error) => toast.error('人工指定重试失败', { description: getApiErrorMessage(error) }),
            }
        );
    };
    const abortHeldRequest = (intervention: InterventionSnapshot) => {
        abortIntervention.mutate(intervention.id, {
            onSuccess: () => toast.success(t('stopSent')),
            onError: (error) => toast.error(t('stopFailed'), { description: getApiErrorMessage(error) }),
        });
    };
    const abortRunning = async (state: RequestState) => {
        if (!isAdmin) return;
        setAbortingIDs((previous) => new Set(previous).add(state.id));
        try {
            await abortRunningRequest.mutateAsync({
                id: state.id,
                started_at: state.started_at,
            });
            toast.success(t('stopSent'));
        } catch (error) {
            toast.error(t('stopFailed'), { description: getApiErrorMessage(error) });
        } finally {
            setAbortingIDs((previous) => {
                const next = new Set(previous);
                next.delete(state.id);
                return next;
            });
        }
    };
    const rescueRunning = async (state: RequestState) => {
        if (!isAdmin || !state.rescuable) return;
        setRescuingIDs(previous => new Set(previous).add(state.id));
        try {
            await rescueRunningRequest.mutateAsync({ id: state.id, started_at: state.started_at });
            toast.success('已转入自动救援');
        } catch (error) {
            toast.error('转入自动救援失败', { description: getApiErrorMessage(error) });
        } finally {
            setRescuingIDs(previous => {
                const next = new Set(previous);
                next.delete(state.id);
                return next;
            });
        }
    };

    // renderStateRow / renderInterventionRow 是单条行的渲染体：两种形态共用同一份字段与操作代码。
    const renderStateRow = (state: RequestState, onToggle?: (event: SyntheticEvent<HTMLDetailsElement>) => void) => renderLiveStateRow(state, { abortingIDs, rescuingIDs, isAdmin, t, tLog, onToggle, abortRunning, rescueRunning });
    const renderInterventionRow = (intervention: InterventionSnapshot) => renderLiveInterventionRow(intervention, {
        draft: drafts[intervention.id] ?? EMPTY_DRAFT,
        candidates: candidatesFor(intervention),
        stopping: abortIntervention.isPending && abortIntervention.variables === intervention.id,
        retrying: retryIntervention.isPending && retryIntervention.variables?.id === intervention.id,
        t,
        onDraftChange: (patch) => updateDraft(intervention.id, patch),
        onRetry: () => retryHeldRequest(intervention),
        onAbort: () => abortHeldRequest(intervention),
    });

    const totalCount = runningStates.length + activeInterventions.length;
    const rescueCount = activeInterventions.length;
    // round/intervention 只对管理员下发；普通用户这里恒为 0（服务端字段白名单已擦除）。
    const retryingCount = runningStates.filter((state) => Boolean(state.intervention_id) || (state.round ?? 0) > 1).length;
    const empty = runningStates.length === 0 && activeInterventions.length === 0 && finishedStates.length === 0;
    if (!enabled) return null;
    // 嵌入形态维持原契约：没有在途也没有救援时整块不渲染（!fullPage 返回 null）。
    if (empty && !fullPage) return null;
    // 整页形态：小样本与首帧（视口 ref 未就绪）走自然流，超过阈值才挂虚拟列表。
    const virtualRows = fullPage && runningStates.length > LIVE_VIRTUAL_THRESHOLD && Boolean(scrollElement);
    // 「刚结束」分区：两种形态共用一份（只在有终态时出现），终态行不带取消/转救援按钮。
    const finishedSection = finishedStates.length > 0 ? (
        <div data-live-finished-section className="min-w-0 max-w-full space-y-2">
            <div className="flex min-w-0 items-center gap-2 text-[11px] font-medium text-muted-foreground">
                <span className="shrink-0">{t('finishedTitle')}</span>
                <span className="shrink-0 tabular-nums">{t('finishedCount', { count: finishedStates.length })}</span>
            </div>
            {finishedStates.length > LIVE_VIRTUAL_THRESHOLD ? (
                <FinishedLiveList states={finishedStates} viewport={scrollElement} embedded={scrollParentRef}
                    renderRow={state => renderLiveFinishedRow(state, { isAdmin, t })} />
            ) : finishedStates.map((state) => renderLiveFinishedRow(state, { isAdmin, t }))}
        </div>
    ) : null;

    return (
        <section
            aria-label={t('activeActivity')}
            className={cn(
                // 整页形态是被动的内容块：高度由 LiveTab 的滚动内容决定（它才是滚动主人），
                // 所以这里只保留宽度约束；嵌入形态仍按内容自然撑开，保持可折叠面板的原有排版。
                // 两种形态共用同一块暖石托盘（亮色 bg-secondary / 暗色 bg-card）+ 实体边框：
                // 不透明、不模糊，里层的米纸行与它叠成清楚的两层，不靠半透明白色硬拉层级。
                'live-activity-panel flex min-h-0 flex-col rounded-2xl border border-border bg-secondary dark:bg-card',
                fullPage ? 'min-w-0 max-w-full' : 'flex-none',
                // 展开时整块跟实时标签的 8pt 节奏走（gap-2 / p-4）；折叠只留表头那一行，纵向收到 py-1。
                collapsed ? 'px-4 py-1' : 'gap-2 p-4'
            )}
        >
            {/* fix-ui1127a-r1 第 1 条：整页形态没有可折叠表头——计数已在状态条显示，折叠无意义。 */}
            {!fullPage && (
            <div className={cn('flex items-center justify-between gap-2', !collapsed && 'border-b border-border pb-2')}>
                <button
                    type="button"
                    onClick={toggleCollapsed}
                    aria-expanded={!collapsed}
                    aria-label={collapsed ? t('expand') : t('collapse')}
                    title={collapsed ? t('expand') : t('collapse')}
                    className="-mx-1 flex min-h-9 min-w-0 flex-1 items-center gap-2 rounded-md px-1 text-left text-sm font-medium outline-none transition-colors hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring max-md:min-h-10"
                >
                    <ChevronDown className={cn('size-4 shrink-0 text-muted-foreground transition-transform duration-200', collapsed && '-rotate-90')} aria-hidden />
                    <Loader2 className="size-4 shrink-0 animate-spin text-sky-500" aria-hidden />
                    <span className="shrink-0">{t('activeActivity')}</span>
                    <Badge variant="secondary" className="shrink-0 tabular-nums px-2 py-0 text-xs">
                        {totalCount}
                    </Badge>
                    {collapsed && (rescueCount > 0 || retryingCount > 0) && (
                        <span className="flex min-w-0 items-center gap-2 truncate text-xs font-normal text-amber-700 dark:text-amber-300">
                            {rescueCount > 0 && <span className="shrink-0">{t('collapsedRescue', { count: rescueCount })}</span>}
                            {retryingCount > 0 && <span className="shrink-0">{t('collapsedRetrying', { count: retryingCount })}</span>}
                        </span>
                    )}
                </button>
                {!requestStateConnected && (
                    <span className="flex shrink-0 items-center gap-1 text-xs text-amber-600 dark:text-amber-400">
                        <WifiOff className="size-3" />
                        {t('reconnecting')}
                    </span>
                )}
            </div>
            )}
            {fullPage && (empty ? emptyFallback : (
                // 整页形态：救援行与在途行都在这层自然流里，滚动由宿主的唯一视口负责。
                // 间距只在这里给一次（行本身是卡片，不再用分割线）：自然流与虚拟行同一套节奏。
                <div className="min-w-0 max-w-full space-y-2">
                    {activeInterventions.map((intervention) => renderInterventionRow(intervention))}
                    <div ref={runningListRef} className={virtualRows ? 'relative min-w-0 max-w-full' : 'min-w-0 max-w-full space-y-2'}>
                        {virtualRows ? (
                            <LiveVirtualRows
                                states={runningStates}
                                scrollElement={scrollElement}
                                scrollMargin={scrollMargin}
                                renderRow={renderStateRow}
                            />
                        ) : runningStates.map((state) => renderStateRow(state))}
                    </div>
                    {finishedSection}
                </div>
            ))}
            {/* 嵌入形态：收起时不渲染列表（只留表头那行计数）——这里必须带上 !collapsed 门控。 */}
            {!fullPage && !collapsed && (
                // 嵌入形态的唯一滚动视口：max-h 封顶 + 自身滚动。
                <div ref={scrollParentRef} className="max-h-60 space-y-2 overflow-y-auto overscroll-contain sm:max-h-48">
                    {activeInterventions.map((intervention) => renderInterventionRow(intervention))}
                    {runningStates.map((state) => renderStateRow(state))}
                    {finishedSection}
                </div>
            )}
        </section>
    );
}
