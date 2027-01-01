'use client';

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useIsMobile } from '@/hooks/useIsMobile';
import { useChannelList, useChannelRPMs, channelRPMOf } from '@/api/endpoints/channel';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { Card } from './Card';
import Logo from '@/components/modules/logo';
import { Toolbar, useSearchStore, useToolbarViewOptionsStore } from '@/components/modules/toolbar';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';
import { PillTabButton } from '@/components/common/PillTabButton';
import {
    CHANNEL_ENDPOINT_FAMILIES,
    type ChannelEndpointFilter,
    filterChannel,
    getChannelEndpointFamily,
} from './channel-utils';
import {
    type ChannelPlanFilter,
    countChannelsByPlanFilter,
    matchesChannelPlanFilter,
    sortAccessPlansForDisplay,
} from './channel-plan-utils';

// 容器宽度：<560 单列；560–839 两列；>=840 稳定三列（900–1020 容器时卡片约 280–330px）。
const GRID_COLUMNS = { default: 1, xs: 2, md: 3 } as const;

// 两行筛选条共用同一套行样式：窄屏靠 flex-wrap 换行，不再横向滚出可视区。
const FILTER_ROW = 'flex w-full min-w-0 flex-wrap items-center gap-1';
const FILTER_ROW_DIVIDED = `${FILTER_ROW} border-t border-border/60 pt-1`;
// 手机上方案与协议跟随渠道列表一起滚动，不在方案行再套一个滚动区。
const FILTER_PLAN_ROW = `${FILTER_ROW} sm:[&>button]:max-w-[12rem]`;
const FILTER_LABEL = 'shrink-0 px-1 text-xs md:text-[11px] font-medium text-muted-foreground';

// WebKit 缩放或收放浏览器栏时，固定底栏的底边不总是和 100dvh 对齐。
// 列表已留底栏及安全区高度；仅在渠道页补两条底边的差，避免重复计算。
function followDock(page: HTMLDivElement | null) {
    const dock = page?.ownerDocument.querySelector<HTMLElement>('[data-mobile-dock]');
    const view = page?.ownerDocument.defaultView;
    if (!page || !dock || !view) return;
    const viewport = view.visualViewport;
    let frame = 0;
    const measure = () => {
        frame = 0;
        const rect = dock.getBoundingClientRect();
        // --mobile-nav-height 只含按钮和安全区，顶部边框另计。
        const lift = rect.height ? Math.max(0, Math.ceil(page.getBoundingClientRect().bottom - rect.bottom + dock.clientTop)) : 0;
        page.style.setProperty('--channel-dock-lift', `${lift}px`);
    };
    const schedule = () => { if (!frame) frame = view.requestAnimationFrame(measure); };
    schedule();
    viewport?.addEventListener('resize', schedule);
    viewport?.addEventListener('scroll', schedule);
    view.addEventListener('resize', schedule);
    return () => {
        view.cancelAnimationFrame(frame);
        viewport?.removeEventListener('resize', schedule);
        viewport?.removeEventListener('scroll', schedule);
        view.removeEventListener('resize', schedule);
        page.style.removeProperty('--channel-dock-lift');
    };
}

export function Channel() {
    const t = useTranslations('channel.list');
    // 方案行用的是现成词条：导航里的「方案」、卡片上的「未绑定方案」、Key 页公用的「清除筛选」。
    const tPlan = useTranslations('navbar');
    const tCard = useTranslations('channel.card');
    const tReset = useTranslations('keys.toolbar');
    const { data: channelsData } = useChannelList();
    // 方案列表整页只拉一次（与渠道列表同权限，都是管理员接口）：卡片靠它把方案 ID 翻成展示名。
    const { data: accessPlans } = useAccessPlanList();
    const pageKey = 'channel' as const;
    const searchTerm = useSearchStore((s) => s.getSearchTerm(pageKey));
    const layout = useToolbarViewOptionsStore((s) => s.getLayout(pageKey));
    const sortField = useToolbarViewOptionsStore((s) => s.getSortField(pageKey));
    const sortOrder = useToolbarViewOptionsStore((s) => s.getSortOrder(pageKey));
    const filter = useToolbarViewOptionsStore((s) => s.channelFilter);
    const [planFilter, setPlanFilter] = useState<ChannelPlanFilter>('all');
    const [endpointFilter, setEndpointFilter] = useState<ChannelEndpointFilter>('all');

    // 档位顺序和名字全来自方案自己（sort → display_name/slug），页面里没有任何写死的档位名。
    const orderedPlans = useMemo(() => sortAccessPlansForDisplay(accessPlans), [accessPlans]);
    // 选中的档位被删掉（或清单还没拉到）时这个值落回 'all'：既不把列表刷成空，也不让幽灵档位保持高亮。
    const activePlanFilter: ChannelPlanFilter = typeof planFilter === 'number'
        && !orderedPlans.some((plan) => plan.id === planFilter)
        ? 'all'
        : planFilter;

    const sortedChannels = useMemo(() => {
        if (!channelsData) return [];
        return [...channelsData].sort((a, b) => {
            const enabledDiff = Number(b.raw.enabled) - Number(a.raw.enabled);
            if (enabledDiff !== 0) return enabledDiff;

            const diff = sortField === 'name'
                ? a.raw.name.localeCompare(b.raw.name)
                : a.raw.id - b.raw.id;
            return sortOrder === 'asc' ? diff : -diff;
        });
    }, [channelsData, sortField, sortOrder]);

    // 搜索 + 启停是两行筛选的共同底集：下面的计数、列表、RPM 都只在它上面切。
    const visibleChannels = useMemo(() => {
        const term = searchTerm.toLowerCase().trim();
        const bySearch = !term ? sortedChannels : sortedChannels.filter((c) => filterChannel(c.raw, term));

        if (filter === 'enabled') return bySearch.filter((c) => c.raw.enabled);
        if (filter === 'disabled') return bySearch.filter((c) => !c.raw.enabled);

        return bySearch;
    }, [sortedChannels, searchTerm, filter]);

    // 双向计数：方案计数以「选中协议的渠道」为基数，协议计数以「选中方案的渠道」为基数；
    // 列表和 RPM 再取两者的交集。任一行的计数都不会被自己那一行的筛选缩水。
    const protocolChannels = useMemo(() => {
        if (endpointFilter === 'all') return visibleChannels;
        return visibleChannels.filter((item) => getChannelEndpointFamily(item.raw).id === endpointFilter);
    }, [visibleChannels, endpointFilter]);

    const planChannels = useMemo(
        () => visibleChannels.filter((item) => matchesChannelPlanFilter(item.raw, activePlanFilter, accessPlans)),
        [visibleChannels, activePlanFilter, accessPlans]
    );

    const planCounts = useMemo(
        () => countChannelsByPlanFilter(protocolChannels.map((item) => item.raw), accessPlans),
        [protocolChannels, accessPlans]
    );

    const endpointOptions = useMemo(() => {
        const counts = new Map<ChannelEndpointFilter, number>([['all', planChannels.length]]);
        planChannels.forEach((item) => {
            const family = getChannelEndpointFamily(item.raw);
            counts.set(family.id, (counts.get(family.id) ?? 0) + 1);
        });
        return counts;
    }, [planChannels]);

    const filteredChannels = useMemo(
        () => planChannels.filter((item) => endpointFilter === 'all' || getChannelEndpointFamily(item.raw).id === endpointFilter),
        [planChannels, endpointFilter]
    );

    // 方案行：方案清单到了、且真有档位（或有没绑定的渠道）才占一行，加载中/空清单不闪。
    const showPlanFilter = accessPlans !== undefined && (orderedPlans.length > 0 || planCounts.unbound > 0);
    const hasActiveFilter = activePlanFilter !== 'all' || endpointFilter !== 'all';
    // 一键重置只回退这两行筛选；搜索（工具栏）和启停（视图选项）保持用户当前的选择。
    const resetFilters = () => {
        setPlanFilter('all');
        setEndpointFilter('all');
    };

    // 「本分钟」实时 RPM（对齐 sub2api 账号页的 current_rpm）：整页一次批量拉，5 秒一轮，
    // 页面不可见时不轮询。只给当前列表里的渠道，列表外的不白拉。
    const channelIds = useMemo(() => filteredChannels.map((item) => item.raw.id), [filteredChannels]);
    const { data: rpmData } = useChannelRPMs(channelIds);

    const mobile = useIsMobile();
    const mobileTopBar = (
        <div data-channel-mobile-header className="flex h-14 items-center gap-2">
            <div className="shrink-0">
                <Logo size={32} />
            </div>
            <div className="min-w-0 flex-1">
                <span className="block truncate text-xl font-bold">{tPlan('channel')}</span>
            </div>
            <div className="ml-auto flex h-11 shrink-0 items-center gap-1">
                <Toolbar />
            </div>
        </div>
    );
    const filters = (
        <div className="flex w-full min-w-0 flex-col gap-1 rounded-lg border border-border bg-card px-2 py-1 shadow-xs max-md:rounded-2xl max-md:py-2">
            {showPlanFilter && (
                <div className={FILTER_PLAN_ROW}>
                    <span className={FILTER_LABEL}>{tPlan('access-plan')}</span>
                    <PillTabButton
                        label={t('all')}
                        count={planCounts.all}
                        active={activePlanFilter === 'all'}
                        onClick={() => setPlanFilter('all')}
                    />
                    {orderedPlans.map((plan) => {
                        const count = planCounts.byPlan.get(plan.id) ?? 0;
                        return (
                            <PillTabButton
                                key={plan.id}
                                label={plan.display_name?.trim() || plan.slug || `#${plan.id}`}
                                count={count}
                                active={activePlanFilter === plan.id}
                                disabled={count === 0 && activePlanFilter !== plan.id}
                                onClick={() => setPlanFilter(plan.id)}
                            />
                        );
                    })}
                    {(planCounts.unbound > 0 || activePlanFilter === 'unbound') && (
                        <PillTabButton
                            label={tCard('unboundPlan')}
                            count={planCounts.unbound}
                            active={activePlanFilter === 'unbound'}
                            onClick={() => setPlanFilter('unbound')}
                        />
                    )}
                </div>
            )}
            <div className={showPlanFilter ? FILTER_ROW_DIVIDED : FILTER_ROW}>
                <span className={FILTER_LABEL}>{t('endpointFilter')}</span>
                <PillTabButton
                    label={t('all')}
                    count={endpointOptions.get('all') ?? 0}
                    active={endpointFilter === 'all'}
                    onClick={() => setEndpointFilter('all')}
                />
                {CHANNEL_ENDPOINT_FAMILIES.filter((family) => (endpointOptions.get(family.id) ?? 0) > 0 || endpointFilter === family.id).map((family) => (
                    <PillTabButton
                        key={family.id}
                        label={family.shortLabel}
                        count={endpointOptions.get(family.id) ?? 0}
                        active={endpointFilter === family.id}
                        onClick={() => setEndpointFilter(family.id)}
                        disabled={(endpointOptions.get(family.id) ?? 0) === 0 && endpointFilter !== family.id}
                    />
                ))}
            </div>
        </div>
    );
    if (filteredChannels.length === 0) {
        return (
            <div ref={mobile ? followDock : undefined} className="h-full min-w-0 space-y-3 overflow-y-auto overscroll-y-contain max-md:px-1 max-md:pb-[calc(var(--mobile-nav-height)+1rem+var(--channel-dock-lift,0px))]">
                {mobile && mobileTopBar}
                {filters}
                <div className="rounded-3xl border border-dashed border-border bg-card p-10 text-center">
                    <p className="text-sm font-semibold text-foreground">
                        {!channelsData ? t('loading') : channelsData.length === 0 ? t('emptyTitle') : t('noMatchTitle')}
                    </p>
                    {channelsData && (
                        <p className="mt-1 text-sm text-muted-foreground">
                            {channelsData.length === 0 ? t('emptyHint') : t('noMatchHint')}
                        </p>
                    )}
                    {channelsData && hasActiveFilter && (
                        <button
                            type="button"
                            onClick={resetFilters}
                            className="mt-3 inline-flex h-8 max-sm:h-11 items-center rounded-md border border-border bg-background px-2 text-xs font-medium text-foreground shadow-xs hover:bg-muted/70"
                        >
                            {tReset('reset')}
                        </button>
                    )}
                </div>
            </div>
        );
    }
    return (
        <div ref={mobile ? followDock : undefined} className="flex h-full min-h-0 w-full flex-col gap-3 max-md:px-1 max-md:pb-[var(--channel-dock-lift,0px)]">
            {!mobile && <div className="min-w-0 shrink-0">{filters}</div>}
            <div className="min-h-0 w-full min-w-0 flex-1">
                <VirtualizedGrid
                    header={mobile ? <div className="flex flex-col gap-2 pb-3">{mobileTopBar}{filters}</div> : null}
                    scrollClassName={mobile ? 'rounded-none' : undefined}
                    items={filteredChannels}
                    layout={layout}
                    columns={GRID_COLUMNS}
                    estimateItemHeight={layout === 'list' ? 96 : 248}
                    getItemKey={(item) => `channel-${item.raw.id}`}
                    renderItem={(item) => (
                        <Card
                            channel={item.raw}
                            stats={item.formatted}
                            layout={layout}
                            currentRpm={channelRPMOf(rpmData, item.raw.id)}
                            accessPlans={accessPlans}
                        />
                    )}
                />
            </div>
        </div>
    );
}
