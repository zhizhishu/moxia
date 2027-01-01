'use client';

// 日志页「实时」标签（fix-ui1127a；Track 18 重排）：正在进行的请求占满整页。
//
// 整页只有这一个原生纵向滚动容器：紧凑状态条 / 生效 chips / 桌面筛选格 / 救援与在途列表
// 全在同一个 scroll owner 里，宿主（log/index.tsx 的 plain shell）不再叠第二层滚动，
// 手机上也不会出现「页面滚一下、列表再滚一下」的双滚。
// 数据与 LiveActivityPanel 同一套（SSE 在途状态 + 救援干预）。筛选选项取当前在途集合里
// 出现过真实的用户/Key、渠道、模型、端点——文本框让人猜值，下拉直接列实际存在的值。
// 默认按已耗时倒序（开始最早的在最前）；结束的请求不立刻消失，而是在「刚结束」分区里
// 留服务端给的一小段保留期（relay_live_finished_retention_seconds，30–60s，默认 45）。
// 手机：状态条一行（计数 / 连接 / 筛选入口带数量角标与清空），筛选收进底部弹层；
// md 起：筛选格 4 / 12 栏铺开，计数贴在右端，没有弹层入口。

import { useCallback, useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useRequestStateStream, type RequestState } from '@/api/endpoints/log';
import { useAuthStore } from '@/api/endpoints/user';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import { RotateCcw, SlidersHorizontal, WifiOff } from 'lucide-react';
import { FilterPill, endpointFilterFamily, endpointLabel, endpointFilters } from './log-page-model';
import { LiveActivityPanel } from './LiveActivityPanel';

// 在途面板永远没有历史日志可对照（它显示的是还没落库的请求），共用一份空集合即可，
// 不必每次渲染都造一个新的 Set。
const NO_HISTORY_LOG_IDS: ReadonlySet<number> = new Set<number>();

/** 一个维度都没选时 activeFilters 为空，chips 与「清空」就都不出现。 */
export type LiveFilters = {
    userKey: string;
    channel: string;
    model: string;
    endpoint: string;
};

function uniq(values: (string | number | undefined)[]): string[] {
    const set = new Set<string>();
    for (const v of values) {
        if (v === undefined || v === null || v === '') continue;
        set.add(String(v));
    }
    return [...set].sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
}

/** 生效筛选的数量：决定筛选按钮上的角标与「清空」是否出现。 */
export function countLiveFilters(filters: LiveFilters): number {
    return (filters.userKey ? 1 : 0) + (filters.channel ? 1 : 0) + (filters.model ? 1 : 0) + (filters.endpoint ? 1 : 0);
}

/**
 * 用户/Key 下拉选项（仅管理员）：值永远是 id（`u:` / `k:` 前缀不变，过滤口径一个字不动）。
 * 标签 = 可读名 + `(#id)`（没名字就只给 `#id`）：同名不同 ID 的两个人/两把 Key 在列表里也分得开。
 * keywords 同时带「自己的名字 + 同一批请求上关联到的另一维名字 + 自己的 ID」，知道用户名、Key
 * 名或 ID 都能搜到；一次遍历建表，不在每个选项里回查全表。同一个 id 可能既有带名字的新请求、
 * 又有命名之前的旧无名请求：名字取第一个非空值，不会被无名请求盖掉。
 */
export function liveUserKeyOptions(
    states: RequestState[],
    isAdmin: boolean,
    tLog: ReturnType<typeof useTranslations>
): SearchableSelectOption[] {
    if (!isAdmin) return [];
    type Bucket = Map<string, { name: string; related: Set<string> }>;
    const users: Bucket = new Map();
    const keys: Bucket = new Map();
    const remember = (bucket: Bucket, id: number | undefined, name: string | undefined, related: string) => {
        if (!id) return;
        const key = String(id);
        const entry = bucket.get(key) ?? { name: '', related: new Set<string>() };
        const trimmed = (name ?? '').trim();
        if (!entry.name && trimmed) entry.name = trimmed;
        if (related) entry.related.add(related);
        bucket.set(key, entry);
    };
    for (const state of states) {
        const userName = (state.user_name ?? '').trim();
        const keyName = (state.api_key_name ?? '').trim();
        remember(users, state.user_id, userName, keyName);
        remember(keys, state.api_key_id, keyName, userName);
    }
    const toOptions = (kind: 'u' | 'k', bucket: Bucket): SearchableSelectOption[] => [...bucket.entries()]
        .sort((a, b) => a[0].localeCompare(b[0], undefined, { numeric: true }))
        .map(([id, entry]) => ({
            value: `${kind}:${id}`,
            label: kind === 'u'
                ? tLog('list.chips.user', { name: entry.name ? `${entry.name} (#${id})` : `#${id}` })
                : tLog('list.chips.key', { name: entry.name ? `${entry.name} (#${id})` : `#${id}` }),
            keywords: [...new Set([entry.name, ...entry.related, id].filter(Boolean))].join(' '),
        }));
    return [...toOptions('u', users), ...toOptions('k', keys)];
}

/**
 * 生效筛选的 chips：值一律用真实值（模型名 / 渠道名 / 端点显示名 / 用户或 Key 的 id），
 * 文案复用 log.list.chips.*（三语已有键），不新造键、不改写、不缩写。
 */
export function liveFilterChips(
    filters: LiveFilters,
    tLiveTab: ReturnType<typeof useTranslations>,
    tLog: ReturnType<typeof useTranslations>
): Array<{ key: keyof LiveFilters; label: string }> {
    const chips: Array<{ key: keyof LiveFilters; label: string }> = [];
    if (filters.userKey) {
        const [kind, id] = filters.userKey.split(':');
        chips.push({
            key: 'userKey',
            label: kind === 'k' ? tLog('list.chips.key', { name: id }) : tLog('list.chips.user', { name: id }),
        });
    }
    if (filters.channel) chips.push({ key: 'channel', label: `${tLiveTab('filterChannel')} ${filters.channel}` });
    if (filters.model) chips.push({ key: 'model', label: tLog('list.chips.model', { model: filters.model }) });
    if (filters.endpoint) chips.push({ key: 'endpoint', label: tLog('list.chips.endpoint', { value: endpointLabel(filters.endpoint, tLog) }) });
    return chips;
}

export function LiveTab() {
    const t = useTranslations('log.liveTab');
    // 端点显示名复用请求日志页那一套（log.list.filters.endpointLabels.*），
    // 「全部渠道」也只有语言包里已有的那份（toolbar.popover.filter.channel.all）——
    // 这份修复不加键、不改语言包，「全部用户/模型/端点」同理走已有的 all 文案。
    const tLog = useTranslations('log');
    const tToolbar = useTranslations('toolbar.popover.filter');
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    const { states: requestStates, isConnected: requestStateConnected, hasGap } = useRequestStateStream(true);

    const [userKeyFilter, setUserKeyFilter] = useState('');
    const [channelFilter, setChannelFilter] = useState('');
    const [modelFilter, setModelFilter] = useState('');
    const [endpointFilter, setEndpointFilter] = useState('');
    // 手机筛选弹层（md 起筛选常显，入口自动隐藏）。
    const [mobileFiltersOpen, setMobileFiltersOpen] = useState(false);
    // 唯一滚动视口：用 state 收元素，引用在卸载前恒定，虚拟列表拿到的一直是同一个 viewport。
    const [scrollElement, setScrollElement] = useState<HTMLDivElement | null>(null);

    // 在途 + 刚结束都参与筛选：筛选某个渠道/模型时，刚结束的那条也要能落在同一口径里。
    // 顶部计数仍然只算 running（「在途 N 条」不能把已结束的算进去），且跟随当前筛选。
    const liveRows = requestStates;

    // 下拉选项来自当前实时集合：用户/Key 合并为一个下拉（u:/k: 前缀区分），其余各一列。
    // 用户/Key 的选项优先可读名（无名回退 #ID），值仍是 id：过滤逻辑与权限范围不变。
    const userKeyOptions = useMemo(() => liveUserKeyOptions(liveRows, isAdmin, tLog), [isAdmin, liveRows, tLog]);
    const channelOptions = useMemo(() => uniq(liveRows.map((s) => s.target_channel)), [liveRows]);
    const modelOptions = useMemo(() => uniq(liveRows.flatMap((s) => [s.model, s.target_model])), [liveRows]);
    // 端点选项：认识的族合并成一项（与后端 <family>_<variant> 口径一致），认不出的保留原始
    // 端点本身——不能因为没登记就让人选不到在途请求。机器族名与在途的真实变体都进搜索池。
    const endpointOptions = useMemo<SearchableSelectOption[]>(() => {
        // 规范次序索引：endpointFilters 已经按 core → media → extended → internal 排好，且 internal 在最后。
        const canonicalOrder = new Map(endpointFilters.map((item, index) => [item.value, index]));
        const variants = new Map<string, Set<string>>();
        for (const state of liveRows) {
            const raw = state.endpoint?.trim();
            if (!raw) continue;
            const key = endpointFilterFamily(raw) ?? raw;
            const seen = variants.get(key) ?? new Set<string>();
            seen.add(raw);
            variants.set(key, seen);
        }
        return [...variants.entries()]
            // 顺序跟随 endpointFilters 的规范次序（core → media → extended → internal），不按字母排：
            // 字母序会把 media 排到 core 前、model_test 排到 extended 前。认不出的原始端点追加在后面。
            .sort(([a], [b]) => (canonicalOrder.get(a) ?? Number.MAX_SAFE_INTEGER) - (canonicalOrder.get(b) ?? Number.MAX_SAFE_INTEGER)
                || a.localeCompare(b, undefined, { numeric: true }))
            .map(([key, raws]) => {
                const entry = endpointFilters.find((item) => item.value === key);
                return {
                    value: key,
                    label: endpointLabel(key, tLog),
                    keywords: [...new Set([key, ...raws])].join(' '),
                    // 分组名在 log.list.filters.endpointGroups.* 下，必须用 log 命名空间的 tLog。
                    group: entry?.group ? tLog(`list.filters.endpointGroups.${entry.group}`) : undefined,
                    muted: entry?.group === 'internal' ? true : undefined,
                };
            });
    }, [liveRows, tLog]);

    const filtered = useMemo(() => {
        return liveRows.filter((state) => {
            if (userKeyFilter) {
                const [kind, id] = userKeyFilter.split(':');
                if (kind === 'u' && String(state.user_id ?? '') !== id) return false;
                if (kind === 'k' && String(state.api_key_id ?? '') !== id) return false;
            }
            if (channelFilter && state.target_channel !== channelFilter) return false;
            if (modelFilter && state.model !== modelFilter && state.target_model !== modelFilter) return false;
            // 端点按族筛选（与后端 <family>_<variant> 匹配口径一致）：同族变体合成一项，
            // 认不出的族回落到原始端点，两边都用同一个 key。
            if (endpointFilter && (endpointFilterFamily(state.endpoint) ?? state.endpoint?.trim()) !== endpointFilter) return false;
            return true;
        });
    }, [liveRows, userKeyFilter, channelFilter, modelFilter, endpointFilter]);

    // 默认按已耗时倒序：开始最早（=跑得最久）的排最前。
    const sorted = useMemo(() => {
        return [...filtered].sort((a, b) => {
            const ta = new Date(a.started_at).getTime();
            const tb = new Date(b.started_at).getTime();
            return ta - tb;
        });
    }, [filtered]);

    const filters = useMemo<LiveFilters>(
        () => ({ userKey: userKeyFilter, channel: channelFilter, model: modelFilter, endpoint: endpointFilter }),
        [userKeyFilter, channelFilter, modelFilter, endpointFilter]
    );
    const activeFilters = useMemo(() => liveFilterChips(filters, t, tLog), [filters, t, tLog]);
    const activeFilterCount = countLiveFilters(filters);
    const clearFilters = useCallback(() => {
        setUserKeyFilter('');
        setChannelFilter('');
        setModelFilter('');
        setEndpointFilter('');
    }, []);
    // 维度 → 清除动作：chip 上的 × 只清自己那一维。
    const clearFilter = useCallback((key: keyof LiveFilters) => {
        if (key === 'userKey') setUserKeyFilter('');
        else if (key === 'channel') setChannelFilter('');
        else if (key === 'model') setModelFilter('');
        else setEndpointFilter('');
    }, []);
    const inFlightCount = useMemo(() => sorted.filter((state) => state.status === 'running').length, [sorted]);
    const inFlightLabel = t('inFlight', { count: inFlightCount });

    // 下拉触发器：手机 44px 高、桌面 36px，宽度撑满所在栅格列。管理员 4 个下拉各占 3 栏铺满 12 栏；
    // 普通用户只有 3 个下拉、各占 4 栏，同样铺满。长文案由 SearchableSelect 自己 truncate 收住。
    // 触发器底色统一走暖石（亮色 bg-muted / 暗色 bg-card），压过 SearchableSelect 基类的米纸白，
    // 与顶栏的 bg-background 分出层次，不需要再加半透明或模糊层。
    const triggerClass = 'min-h-11 w-full min-w-0 max-w-full bg-muted dark:bg-card text-xs md:min-h-9 lg:col-span-3';
    const triggerClassUser = 'min-h-11 w-full min-w-0 max-w-full bg-muted dark:bg-card text-xs md:min-h-9 lg:col-span-4';
    const triggerClassForViewer = isAdmin ? triggerClass : triggerClassUser;

    // 同一组筛选控件只定义一份：桌面筛选格与手机弹层都摆这一份，两种布局不各维护一套。
    const filterFields = (
        <>
            {/* 用户/Key 合并成一个下拉：ariaLabel 保留「用户/Key」语义，默认项用已有的「全部用户」。 */}
            {isAdmin && (
                <SearchableSelect
                    ariaLabel={t('filterUserKey')}
                    value={userKeyFilter}
                    onValueChange={setUserKeyFilter}
                    options={[{ value: '', label: tLog('mediaTasks.userAll') }, ...userKeyOptions]}
                    placeholder={tLog('mediaTasks.userAll')}
                    className={triggerClass}
                />
            )}
            <SearchableSelect
                ariaLabel={t('filterChannel')}
                value={channelFilter}
                onValueChange={setChannelFilter}
                options={[{ value: '', label: tToolbar('channel.all') }, ...channelOptions.map((value) => ({ value, label: value }))]}
                placeholder={tToolbar('channel.all')}
                className={triggerClassForViewer}
            />
            <SearchableSelect
                ariaLabel={t('filterModel')}
                value={modelFilter}
                onValueChange={setModelFilter}
                options={[{ value: '', label: tLog('list.filters.allModels') }, ...modelOptions.map((value) => ({ value, label: value }))]}
                placeholder={tLog('list.filters.allModels')}
                className={triggerClassForViewer}
            />
            <SearchableSelect
                ariaLabel={t('filterEndpoint')}
                value={endpointFilter}
                onValueChange={setEndpointFilter}
                options={[{ value: '', label: tLog('list.filters.allEndpoints') }, ...endpointOptions]}
                placeholder={tLog('list.filters.allEndpoints')}
                className={triggerClassForViewer}
            />
        </>
    );

    // 手机筛选入口：数量角标 + 可访问名；筛选生效时按钮高亮（不靠角标颜色单独表意）。
    const filtersToggleLabel = mobileFiltersOpen ? tLog('list.filtersToggleAriaOn') : tLog('list.filtersToggleAriaOff');
    const filtersToggleTitle = mobileFiltersOpen ? tLog('list.filtersToggleOn') : tLog('list.filtersToggleOff');

    // 连接状态只定义一次：手机与 md 两处备放，各自只在对应断点可见（绿点呼吸只在 motion-safe 下动）。
    // 胶囊是实底暖石 + 一像素细边框：不压顶栏的米纸白，窄屏遇到长语言时允许收缩，由内层 truncate 收尾，
    // 不会把计数挤没（离线换琥珀字 + WifiOff，不冒充绿色在线）。
    const connectionStatus = (
        <span
            data-live-connection
            role="status"
            aria-live="polite"
            className={cn(
                'flex max-w-[55%] min-w-0 shrink items-center gap-1 rounded-full border border-border bg-secondary dark:bg-card px-2 py-0.5 text-xs',
                requestStateConnected ? 'text-muted-foreground' : 'text-amber-600 dark:text-amber-400'
            )}
        >
            {requestStateConnected ? (
                <>
                    <span aria-hidden className="size-2 shrink-0 rounded-full bg-emerald-500 motion-safe:animate-pulse" />
                    <span className="min-w-0 truncate">{hasGap ? tLog('live.historyGap') : tLog('autoRefresh.live')}</span>
                </>
            ) : (
                <>
                    <WifiOff className="size-3 shrink-0" />
                    <span className="min-w-0 truncate">{tLog('live.reconnecting')}</span>
                </>
            )}
        </span>
    );
    // 清空条件：有任何一维生效才出现（手机与 md 共用同一个元素）。
    const clearFiltersButton = activeFilterCount > 0 ? (
        <Button
            variant="ghost"
            size="sm"
            onClick={clearFilters}
            aria-label={tLog('list.reset')}
            className="h-9 shrink-0 rounded-lg px-2 text-xs md:h-8"
        >
            <RotateCcw className="size-3.5" />
            <span>{tLog('list.reset')}</span>
        </Button>
    ) : null;

    // 空态：fullPage 不返回 null。文案只用三语已有的键：在途计数（0 条）本身就是最准确的
    // 「现在没有在途请求」。断连不在空态里再报一遍：顶栏那行状态条已经逐字点名，同屏不重复。
    // 视觉上是一个克制的待命圆徽：米纸圆 + 中心小点，动效只在 motion-safe 下呼吸；离线时圆点退回中性灰，
    // 不用绿色冒充在线。徽章里不写第二句连接文案。
    const emptyState = (
        <div data-live-empty className="flex min-h-40 min-w-0 max-w-full flex-col items-center justify-center gap-2 px-4 py-10 text-center">
            <span aria-hidden className="grid size-12 place-items-center rounded-full border border-border bg-background">
                <span className={cn(
                    'size-2.5 rounded-full motion-safe:animate-pulse',
                    requestStateConnected ? 'bg-primary/70' : 'bg-muted-foreground/40'
                )} />
            </span>
            <p className="min-w-0 break-words text-sm font-medium text-foreground">{t('inFlight', { count: 0 })}</p>
            {activeFilterCount > 0 && (
                <Button variant="outline" size="sm" onClick={clearFilters} className="mt-1 h-9 rounded-lg text-xs">
                    <RotateCcw className="size-3.5" />
                    {tLog('list.reset')}
                </Button>
            )}
        </div>
    );

    return (
        // 根只负责高度分配，自己不滚：日志页外壳给了确定高度，滚动全部发生在下面那一层。
        <div className="flex min-h-0 min-w-0 max-w-full flex-1 flex-col overflow-hidden">
            {/* 唯一原生纵滚容器（外层没有第二个）。overscroll-y-contain + touch-pan-y 做滚动链隔离，
                [-webkit-overflow-scrolling:touch] 保留 iOS 惯性；底栏余量只在这里留一次：
                --mobile-nav-height 本身已经包含 env(safe-area-inset-bottom)（见 globals.css），
                再加一次安全区就会双计，所以这里只补一行 16px 余量，md 起底栏消失收成 16px。 */}
            <div
                ref={setScrollElement}
                data-live-scroll
                className="relative min-h-0 min-w-0 max-w-full flex-1 overflow-y-auto overscroll-y-contain touch-pan-y pb-[calc(var(--mobile-nav-height)+1rem)] [-webkit-overflow-scrolling:touch] md:pb-4"
            >
                {/* 顶栏：手机一行 48px（计数 / 连接 / 清空 / 筛选入口），md 起一行（筛选格 + 计数 + 连接）。
                    手机只用水平内边距和内嵌底线，保持 48px；桌面改用完整卡片边框。 */}
                <div className="sticky top-0 z-[var(--z-sticky)] min-w-0 max-w-full bg-background px-3 [box-shadow:inset_0_-1px_0_0_var(--border)] md:rounded-2xl md:border md:border-border md:bg-card md:p-3 md:[box-shadow:none]">
                    <div className="flex h-12 min-w-0 max-w-full items-center gap-2 md:hidden">
                        <span data-live-count className="min-w-0 truncate text-xs tabular-nums text-muted-foreground">
                            {inFlightLabel}
                        </span>
                        {connectionStatus}
                        <div className="ml-auto flex shrink-0 items-center gap-1">
                            {clearFiltersButton}
                            <button
                                type="button"
                                onClick={() => setMobileFiltersOpen((open) => !open)}
                                aria-expanded={mobileFiltersOpen}
                                aria-label={activeFilterCount > 0 ? `${filtersToggleLabel} (${activeFilterCount})` : filtersToggleLabel}
                                title={filtersToggleTitle}
                                className={cn(
                                    'relative grid size-11 shrink-0 place-items-center rounded-lg border transition-colors',
                                    mobileFiltersOpen || activeFilterCount > 0
                                        ? 'border-primary/40 bg-primary/10 text-primary'
                                        : 'border-input bg-background text-muted-foreground'
                                )}
                            >
                                <SlidersHorizontal className="size-4" />
                                {activeFilterCount > 0 && (
                                    <span
                                        data-live-filter-count
                                        className="absolute -right-1 -top-1 grid size-5 place-items-center rounded-full bg-primary text-[10px] font-medium leading-none text-primary-foreground tabular-nums"
                                    >
                                        {activeFilterCount}
                                    </span>
                                )}
                            </button>
                        </div>
                    </div>
                    {/* md 起：筛选格 4 栏（lg 12 栏）+ 右端计数 / 连接 / 清空，全部在同一行，不常驻多占一行。 */}
                    <div className="hidden min-w-0 max-w-full items-center gap-2 md:flex">
                        <div className="grid min-w-0 flex-1 grid-cols-2 gap-2 md:grid-cols-4 lg:grid-cols-12">
                            {filterFields}
                        </div>
                        <span data-live-count className="shrink-0 text-xs tabular-nums text-muted-foreground">{inFlightLabel}</span>
                        {connectionStatus}
                        {clearFiltersButton}
                    </div>
                </div>
                {/* 生效 chips：非空才出现，轻量单项可关（复用请求日志同一套 FilterPill）。 */}
                {activeFilters.length > 0 && (
                    <div data-live-chips className="flex min-w-0 max-w-full flex-wrap items-center gap-2 px-3 pt-2">
                        {activeFilters.map((chip) => (
                            <FilterPill
                                key={chip.key}
                                label={chip.label}
                                clearLabel={tLog('list.clearFilterAria')}
                                onClear={() => clearFilter(chip.key)}
                            />
                        ))}
                    </div>
                )}
                {/* 列表宿主：只给内边距，高度与滚动都属于上面那一个视口。 */}
                <div className="min-w-0 max-w-full pt-2 md:pt-3">
                    <LiveActivityPanel
                        isAdmin={isAdmin}
                        enabled
                        fullPage
                        requestStates={sorted}
                        requestStateConnected={requestStateConnected}
                        historyLogIDs={NO_HISTORY_LOG_IDS}
                        scrollElement={scrollElement}
                        emptyFallback={emptyState}
                    />
                </div>
            </div>
            {/* 手机筛选弹层：按 D-UI-05 居中弹窗，左右各留 16px，高度跟随内容，关闭按钮 44px。 */}
            <Dialog open={mobileFiltersOpen} onOpenChange={setMobileFiltersOpen}>
                <DialogContent
                    className={cn(
                        'max-md:max-h-[85dvh] max-md:w-[calc(100vw-2rem)] max-md:max-w-[calc(100vw-2rem)] max-md:rounded-2xl',
                        '[&_[data-slot=dialog-close]]:size-11'
                    )}
                >
                    <DialogHeader>
                        <DialogTitle className="text-sm">{tLog('list.filtersTitle')}</DialogTitle>
                    </DialogHeader>
                    <div className="flex min-w-0 flex-col gap-3 overflow-y-auto overscroll-contain">
                        <div className="flex min-w-0 flex-col gap-2">{filterFields}</div>
                        <div className="grid grid-cols-2 items-center gap-2 border-t border-border pt-3">
                            <Button
                                type="button"
                                variant="outline"
                                onClick={clearFilters}
                                disabled={activeFilterCount === 0}
                                className="h-11 w-full gap-1 rounded-lg px-4 text-sm font-medium shadow-none"
                            >
                                <RotateCcw className="size-3.5" />
                                <span>{tLog('list.reset')}</span>
                            </Button>
                            <Button
                                type="button"
                                onClick={() => setMobileFiltersOpen(false)}
                                className="h-11 w-full rounded-lg text-sm font-medium shadow-none"
                            >
                                {tLog('list.confirmFilters')}
                            </Button>
                        </div>
                    </div>
                </DialogContent>
            </Dialog>
        </div>
    );
}
