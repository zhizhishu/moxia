'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { entryTimeRange, useLogPresetStore } from './log-preset';

import { type RelayLog, matchProviderKeyword, modelFacetSearchKeywords, useExportLogs, useLogModelFacets, useLogSeverityCounts, useLogs, useRequestStateStream } from '@/api/endpoints/log';
import { useLogAutoRefresh } from './use-log-auto-refresh';
import { logAutoRefreshFlushMs, logAutoRefreshPollMs } from '@/lib/log-auto-refresh';
import { useSensitiveStore } from './Item';
// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
import { useTranslations } from 'next-intl';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useAuthStore, useUserList } from '@/api/endpoints/user';
import { toast } from '@/components/common/Toast';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { useDebouncedValue, localDateInput, resolveDateRangeShortcut, resolveLogTimeRange, type LogSeverityFilter } from './log-page-model';

/**
 * 模型下拉的一项：结构与冻结的 SearchableSelectOption 逐字对齐（badge/muted 是那张冻结接口里的可选字段），
 * 不引入别的形状 —— UI 换成 SearchableSelect 后可以直接吃。
 */
export interface LogModelFacetOption {
    value: string;
    label: string;
    keywords?: string;
    group?: string;
    badge?: string | number;
    muted?: boolean;
    disabled?: boolean;
}

/** 没有实时新增模型时的固定空数组：引用稳定，下游 useMemo 不会每帧重算。 */
const EMPTY_RECENT_MODELS: readonly string[] = [];

/**
 * 页面最多记多少个「实时新插入」的模型（只用来给下拉加一条「实时」文案徽标，不是统计）。
 * 12 够覆盖一眼能认出的一段新增；再多候选就成噪声了。
 */
const MODEL_FACET_LIVE_CAP = 12;

/**
 * 与后端 q 对齐的本地匹配：整段关键词的小写子串命中 value 或 keywords（不拆多词）。
 * 后端 q 就是模型名子串，这里故意不扩成模糊多词语义 —— 两边都说同一种话。
 */
function matchesModelQuery(value: string, keywords: string, query: string): boolean {
    const term = query.trim().toLowerCase();
    if (!term) return true;
    return `${value} ${keywords}`.toLowerCase().includes(term);
}

export function useLogPageState() {
    const t = useTranslations('log');
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    // 模型检测徽标只读每行自己的审计字段（见 LogCard）：日志页不再拉定时快检快照，
    // 避免把「同渠道同模型的最近快检」冒充成「这一条日志被检测过」。独立检测栏仍展示历史列表。
    const todayLabel = useMemo(() => localDateInput(new Date()), []);
    // 默认区间放宽到「近 7 天」而非「今天」：日志常是前一两天产生的，默认只查今天会让页面一开屏就空、
    // 显得「筛选无效」。近 7 天在「够聚焦」和「开屏能看到东西」之间取平衡。
    const defaultRange = useMemo(() => resolveDateRangeShortcut('last7Days', todayLabel), [todayLabel]);
    // 自动刷新（关闭 / 实时 / 5·10·30 秒），本地记住。复用日志 SSE：新日志先进缓冲，
    // 没被打扰（没开详情/弹窗、列表在顶部、没在选字、标签页在前台）时才按节奏插到顶部。
    const listScrollerRef = useRef<HTMLDivElement | null>(null);
    // 页面级单例详情弹窗：一份快照 + 一个开关。
    // 弹窗不再挂在每一行上——行会被虚拟列表回收、也会被新日志整块重排，
    // 弹窗跟着行走就会在看的时候被带走。
    const [detailSnapshot, setDetailSnapshot] = useState<RelayLog | null>(null);
    const [detailDialogOpen, setDetailDialogOpen] = useState(false);
    // 关闭后焦点要还给触发那一行（可能已被回收），都不在就落到列表壳上。
    const listShellRef = useRef<HTMLDivElement | null>(null);
    const autoRefresh = useLogAutoRefresh({ scrollerRef: listScrollerRef, detailOpen: detailDialogOpen });
    const autoRefreshFlushMs = logAutoRefreshFlushMs(autoRefresh.mode);
    const autoRefreshPollMs = logAutoRefreshPollMs(autoRefresh.mode);
    // 刚插进来的新行：淡淡高亮几秒再褪掉。
    const [freshLogIDs, setFreshLogIDs] = useState<ReadonlySet<number>>(() => new Set());
    const handleLiveInserted = useCallback((ids: number[]) => {
        setFreshLogIDs((previous) => new Set([...previous, ...ids]));
        window.setTimeout(() => {
            setFreshLogIDs((previous) => {
                const next = new Set(previous);
                for (const id of ids) next.delete(id);
                return next;
            });
        }, 6000);
    }, []);
    // 日志页的两个分类：请求日志（现有列表）/ 视频任务（异步视频任务的进度与结果）。
    // 照参考项目 new-api 的做法，视频任务不是一个独立页面，而是日志的一个分类。
    const [logPanel, setLogPanel] = useState<'live' | 'requests' | 'tasks'>('requests');
    // 所有筛选都「即选即生效」——改了立刻查，不再需要点「搜索」。这正是过去让人觉得「筛选无效」的
    // 另一半原因：改了接口下拉/用户/Key 却要再点搜索才生效，看起来像没反应。
    // 别的页面带着「先选好的筛选」跳过来（用户页「看他的日志」、仪表盘点一行）：读一次就清掉，下次进来不再带。
    const [entryPreset, setEntryPreset] = useState(() => useLogPresetStore.getState().preset);
    useEffect(() => {
        useLogPresetStore.getState().clear();
    }, []);
    const [selectedUserID, setSelectedUserID] = useState<number | undefined>(entryPreset?.userId);
    const [selectedAPIKeyID, setSelectedAPIKeyID] = useState<number | undefined>(entryPreset?.apiKeyId);
    const [requestSource, setRequestSource] = useState(entryPreset?.requestSource);
    const [selectedEndpoint, setSelectedEndpoint] = useState('');
    const [selectedProvider, setSelectedProvider] = useState('');
    const [selectedModel, setSelectedModel] = useState(entryPreset?.model ?? '');
    // 模型下拉的开关与搜索词放页面状态里：重置筛选要能一并关掉/清空，
    // 候选查询也只在真打开下拉时发生（enabled = modelPickerOpen）。
    const [modelPickerOpen, setModelPickerOpen] = useState(false);
    const [modelSearchQuery, setModelSearchQuery] = useState('');
    const [startDate, setStartDate] = useState(entryPreset?.startDate ?? defaultRange.startDate);
    const [endDate, setEndDate] = useState(entryPreset?.endDate ?? defaultRange.endDate);
    // 严重程度是服务端过滤，翻页/总数都对得上。
    const [severityFilter, setSeverityFilter] = useState<LogSeverityFilter>('all');
    const [retriedOnly, setRetriedOnly] = useState(false);
    const [mismatchFilter, setMismatchFilter] = useState<'all' | 'mismatch' | 'match'>('all');
    const [searchKeyword, setSearchKeyword] = useState(entryPreset?.search ?? '');
    const [directRequest, setDirectRequest] = useState<string>();
    // 手机端默认只留搜索框、其余筛选控件折叠；桌面端默认展示高频主筛选项，低频项按需行内展开（避免遮挡浮层）。
    const [mobileFiltersOpen, setMobileFiltersOpen] = useState(false);
    const [desktopMoreOpen, setDesktopMoreOpen] = useState(() => Boolean(entryPreset?.requestSource));
    // 网络层 debounce（300ms）：真节流，替代 useDeferredValue（那只是渲染优先级，
    // 每个键入仍会改 queryKey 立即发请求）。参考 clearTimeout+setTimeout 模式。
    const debouncedSearch = useDebouncedValue(searchKeyword.trim(), 300);
    const deferredSearch = debouncedSearch;
    // 此开关只刷新已完成请求的日志；在途请求由独立「实时」标签订阅。
    const isLiveMode = autoRefresh.enabled;
    // 分页状态：当前页（从 1 开始）+ 跳页输入框草稿值。
    const [currentPage, setCurrentPage] = useState(1);
    const [pageJumpInput, setPageJumpInput] = useState('');
    const sensitiveVisible = useSensitiveStore((state) => state.sensitiveVisible);
    const setSensitiveVisible = useSensitiveStore((state) => state.setSensitiveVisible);
    const { data: users = [] } = useUserList({ enabled: isAdmin });
    const { data: apiKeys = [] } = useAPIKeyList();
    const exportLogs = useExportLogs();
    // 导出进度与中断：后端是流式的，前端边收边落盘。生产库十几 GB，
    // 不给进度和取消就等于让用户对着转圈干等、还没法停。
    const [exportBytes, setExportBytes] = useState<number | null>(null);
    const exportAbortRef = useRef<AbortController | null>(null);
    const { states: requestStates, isConnected: requestStateConnected } = useRequestStateStream(false);
    // 历史日志持久化状态：关闭时后端只留最近 ~100 条内存记录、重启即失，按日期查历史必然是空的。
    // 日志页过去对此零提示（静默显示内存缓存），用户会误以为“日志功能坏了”。这里显式暴露 + 一键开启。
    const { data: settings } = useSettingList({ enabled: isAdmin });
    const setSetting = useSetSetting();
    const persistenceOff = isAdmin && (settings?.some((s) => s.key === SettingKey.RelayLogKeepEnabled && s.value === 'false') ?? false);
    const handleEnablePersistence = useCallback(() => {
        setSetting.mutate(
            { key: SettingKey.RelayLogKeepEnabled, value: 'true' },
            {
                onSuccess: () => toast.success('已开启历史日志持久化，此后新日志会写入数据库、可按日期回查'),
                onError: (e) => toast.error(e instanceof Error ? e.message : String(e)),
            }
        );
    }, [setSetting]);
    const apiKeysForSelectedUser = useMemo(() => {
        return apiKeys
            .filter((apiKey) => !selectedUserID || apiKey.user_id === selectedUserID)
            .sort((a, b) => a.name.localeCompare(b.name));
    }, [apiKeys, selectedUserID]);
    const selectedAPIKey = useMemo(() => {
        if (!selectedAPIKeyID) return undefined;
        return apiKeys.find((apiKey) => apiKey.id === selectedAPIKeyID);
    }, [apiKeys, selectedAPIKeyID]);
    // History stores these IDs even after deletion. Never widen to all keys just
    // because the current catalogue is loading, unavailable or no longer matches.
    const effectiveSelectedAPIKeyID = selectedAPIKeyID;
    // 从仪表盘带着统计时区的起止进来、日期没改过：按那个精确范围查，不按浏览器时区切天。
    const { startTime, endTime } = entryTimeRange(entryPreset, startDate, endDate) ?? resolveLogTimeRange(startDate, endDate);
    const retriedParam = isAdmin && retriedOnly;
    const mismatchParam = isAdmin && mismatchFilter !== 'all' ? mismatchFilter === 'mismatch' : undefined;

    // 全量严重程度计数（成功/警告/错误 + 总数）。与列表查询共享过滤参数，不含
    // page/page_size/severity，所以徽章数字与分页页数都是"全量"、不受当前页限制。
    const { data: severityCounts, isError: countsError, isPending: countsPending, refetch: refreshCounts } = useLogSeverityCounts({
        userID: selectedUserID,
        apiKeyID: effectiveSelectedAPIKeyID,
        requestSource,
        endpoint: selectedEndpoint || undefined,
        provider: selectedProvider || undefined,
        model: selectedModel || undefined,
        startTime,
        endTime,
        retried: retriedParam,
        hideModelTest: false,
        search: deferredSearch || undefined,
        upstreamModelMismatch: mismatchParam,
        // 视频任务视图下不需要日志总数：那个查询 15 秒一轮，切过去还照跑就是白扫库。
        enabled: logPanel === 'requests',
    });
    const LOG_PAGE_SIZE = 20;
    // 当前生效筛选下的总条数：全部→total，否则取该严重程度的计数。分页页数据此算。
    const activeTotal = severityCounts && !countsError
        ? (severityFilter === 'all' ? severityCounts.total : severityCounts[severityFilter])
        : undefined;
    const totalPages = activeTotal === undefined ? undefined : Math.max(1, Math.ceil(activeTotal / LOG_PAGE_SIZE));

    const {
        logs,
        hasMore,
        isLoading,
        isLoadingMore,
        isRefreshing,
        isFetching,
        isQueryError,
        isConnected,
        error: streamError,
        loadMore,
        pendingCount: pendingLogCount,
        pendingOverflow,
        isLiveFrozen,
        isResuming: isResumingLive,
        freeze: freezeLiveInsert,
        resume: resumeLiveInsert,
    } = useLogs({
        enabled: logPanel === 'requests',
        pageSize: LOG_PAGE_SIZE,
        // 始终分页；实时刷新只是往第 1 页实时插入新日志，分页导航永远保留。
        page: currentPage,
        // 严重程度改为服务端过滤：翻页/总数都对得上，不再是"只筛当前页"。
        severity: severityFilter === 'all' ? undefined : severityFilter,
        userID: selectedUserID,
        apiKeyID: effectiveSelectedAPIKeyID,
        requestSource,
        endpoint: selectedEndpoint || undefined,
        provider: selectedProvider || undefined,
        model: selectedModel || undefined,
        startTime,
        endTime,
        retried: retriedParam,
        hideModelTest: false,
        search: deferredSearch || undefined,
        upstreamModelMismatch: mismatchParam,
        // 自动刷新只在第 1 页（最新）生效；翻到历史页自然暂停，回第 1 页恢复。
        live: logPanel === 'requests' && isLiveMode && currentPage === 1,
        liveFlushMs: autoRefreshFlushMs ?? 0,
        livePaused: autoRefresh.pauseReason !== null,
        livePollFallbackMs: autoRefreshPollMs ?? undefined,
        onLiveInserted: handleLiveInserted,
    });

    // 分页判据：总数可用时用精确总页数；总数请求失败或还没回来时不假装有 0 条，
    // 退回「本页是否满页」：上一页看 currentPage>1，下一页只在当前页正好满 pageSize 时开。
    const pageHasFullRows = logs.length === LOG_PAGE_SIZE;
    const canGoPrevPage = currentPage > 1;
    const canGoNextPage = totalPages !== undefined ? currentPage < totalPages : pageHasFullRows;
    const hasPagination = currentPage > 1 || (totalPages !== undefined ? totalPages > 1 : logs.length > 0);

    // 点击行时用它拿快照：回调必须保持稳定引用（行卡片按引用比 memo），所以不把 logs 塞进 deps。
    const logsRef = useRef<RelayLog[]>(logs);
    useEffect(() => {
        logsRef.current = logs;
    }, [logs]);

    // 模型候选：后端按当前筛选口径统计的真实条数（GET /api/v1/log/model-facets）。
    // 故意不带 selectedModel —— 候选不能因为「已选模型」而收缩；只在打开下拉时才请求。
    const modelFacets = useLogModelFacets({
        userID: selectedUserID,
        apiKeyID: effectiveSelectedAPIKeyID,
        requestSource,
        endpoint: selectedEndpoint || undefined,
        provider: selectedProvider || undefined,
        severity: severityFilter === 'all' ? undefined : severityFilter,
        startTime,
        endTime,
        retried: retriedParam,
        hideModelTest: false,
        search: deferredSearch || undefined,
        upstreamModelMismatch: mismatchParam,
        q: modelSearchQuery,
    }, logPanel === 'requests' && modelPickerOpen);
    const modelFacetsLoading = modelPickerOpen && modelFacets.isFetching;

    // 「实时新插入」的模型：只有真的经 SSE / 自动刷新插进列表的行才算（freshLogIDs 仅由 onLiveInserted 填），
    // 并且跟着 facet 作用域走：记着是哪个作用域（时间/角色/用户/Key/端点/厂商/状态/回显/搜索）收上来的，
    // 换作用域当场作废 —— 服务端候选换了口径，把上一段的实时模型带过来就是跨作用域泄漏。
    const [recentTracking, setRecentTracking] = useState<{ scope: string; models: readonly string[] }>({ scope: '', models: [] });
    const handledFreshLogIdsRef = useRef<Set<number>>(new Set());
    useEffect(() => {
        const scope = modelFacets.scopeSignature;
        if (recentTracking.scope !== scope) {
            // 作用域变了：旧的那批实时模型当场丢掉，本轮插入也不记（它们属于旧作用域的日志）。
            setRecentTracking({ scope, models: [] });
            return;
        }
        if (freshLogIDs.size === 0) return;
        // 长跑页面里 id 集合别无限涨：超出上限就把已经滑出高亮窗口的 id 清掉，它们不会再被处理第二次。
        if (handledFreshLogIdsRef.current.size > 512) {
            handledFreshLogIdsRef.current = new Set([...handledFreshLogIdsRef.current].filter((id) => freshLogIDs.has(id)));
        }
        const inserted: string[] = [];
        for (const log of logs) {
            if (!freshLogIDs.has(log.id) || handledFreshLogIdsRef.current.has(log.id)) continue;
            handledFreshLogIdsRef.current.add(log.id);
            // 请求模型名与实际模型名都要收：两者都可能是一个服务端候选里还没有的模型。
            const requestModel = (log.request_model_name ?? '').trim();
            const actualModel = (log.actual_model_name ?? '').trim();
            if (requestModel) inserted.push(requestModel);
            if (actualModel) inserted.push(actualModel);
        }
        if (inserted.length === 0) return;
        setRecentTracking((previous) => {
            // 迟到的插入不许写进新作用域（effect 与渲染之间还有一拍）。
            if (previous.scope !== scope) return previous;
            const next = [...previous.models];
            for (const model of inserted) if (!next.includes(model)) next.push(model);
            const capped = next.slice(-MODEL_FACET_LIVE_CAP);
            return capped.length === previous.models.length && capped.every((model, index) => model === previous.models[index])
                ? previous
                : { scope, models: capped };
        });
    }, [freshLogIDs, logs, modelFacets.scopeSignature, recentTracking.scope]);
    // 只有开着自动刷新（真的会插新行）且作用域未变时，这批模型才算数。
    const liveRecentModels = isLiveMode && recentTracking.scope === modelFacets.scopeSignature
        ? recentTracking.models
        : EMPTY_RECENT_MODELS;

    // 请求真失败时的兜底：只拿当前已加载日志里出现过的模型名去重（一个计数都没有，不冒充统计）。
    const modelFacetFallbackModels = useMemo(() => {
        const names = new Set<string>();
        for (const log of logs) {
            const requestModel = (log.request_model_name ?? '').trim();
            const actualModel = (log.actual_model_name ?? '').trim();
            if (requestModel) names.add(requestModel);
            if (actualModel) names.add(actualModel);
        }
        return Array.from(names).sort((a, b) => a.localeCompare(b));
    }, [logs]);

    // 下拉候选：'' 恒为「全部模型」，其次是被选中的模型（当前候选里没有它也得留住，
    // 否则下拉里显示不出当前筛选），再往后才是后端按条数倒序的候选。
    // 计数只认后端字段：占位（上一份候选）与请求失败期间一律不挂数字；实时/兜底条目也不挂数字。
    const availableModelOptions = useMemo<LogModelFacetOption[]>(() => {
        const options: LogModelFacetOption[] = [{ value: '', label: t('list.filters.allModels') }];
        const seen = new Set<string>(['']);
        const failed = modelFacets.isError;
        // 失败时不再摆服务端的旧候选（哪怕它还留在缓存里）：该退回「当前已加载日志里真出现过的模型」。
        const serverItems = modelFacets.items
            .filter((item) => !failed && item.value.trim().length > 0)
            .sort((a, b) => b.count - a.count || a.value.localeCompare(b.value));
        // 厂商关键字：providerKeyword 来自防抖后的词，刚敲的字可能还没生效，所以以「当前期望的」为准。
        // 关键字命中时后端是按行筛的（一行两个列都可能返回），光靠服务端挡不干净：
        // 没选厂商 / 已选同 id / 已选另一个 id，三种情况候选得一律再过一遍。
        const providerKeyword = matchProviderKeyword(modelSearchQuery) ?? modelFacets.providerKeyword;
        const visibleServerItems = providerKeyword
            ? serverItems.filter((item) => {
                const value = item.value.trim();
                return matchesModelQuery(value, modelFacetSearchKeywords(value), providerKeyword);
            })
            : serverItems;
        const selected = selectedModel.trim();
        // 被厂商关键字筛掉的当前选中项也要留住（否则下拉里显示不出当前筛选）：插在「全部模型」之后。
        if (selected && !visibleServerItems.some((item) => item.value.trim() === selected)) {
            options.push({ value: selected, label: selected, muted: true });
            seen.add(selected);
        }
        const showCounts = !failed && modelFacets.queryMatched && !modelFacets.isPlaceholderData;
        for (const item of visibleServerItems) {
            const value = item.value.trim();
            if (seen.has(value)) continue;
            const keywords = modelFacetSearchKeywords(value);
            seen.add(value);
            options.push({ value, label: value, badge: showCounts ? item.count : undefined, keywords });
        }
        // 实时新增只在开着自动刷新时算数（liveRecentModels 已经按作用域/开关过滤过），
        // 而且必须与当前搜索词（value/厂商关键字）匹配：远端搜索在跑时塞进无关模型，
        // 就是把用户没搜的东西摆到眼前。
        for (const model of liveRecentModels) {
            if (!model || seen.has(model)) continue;
            const keywords = modelFacetSearchKeywords(model);
            if (!matchesModelQuery(model, keywords, modelSearchQuery)) continue;
            seen.add(model);
            options.push({ value: model, label: model, badge: t('list.filters.modelsLiveRecent') });
        }
        if (failed) {
            for (const model of modelFacetFallbackModels) {
                if (seen.has(model)) continue;
                // 兜底也不是「一古脑全上」：远端搜索在跑时它同样只能给跟当前关键词匹配的。
                if (!matchesModelQuery(model, modelFacetSearchKeywords(model), modelSearchQuery)) continue;
                seen.add(model);
                options.push({ value: model, label: model, muted: true });
            }
        }
        return options;
    }, [liveRecentModels, modelFacetFallbackModels, modelFacets.isError, modelFacets.isPlaceholderData, modelFacets.items, modelFacets.providerKeyword, modelFacets.queryMatched, modelSearchQuery, selectedModel, t]);

    // 下拉页脚提示：真失败优先说失败；否则说「在取 / 还有更多 / 只有内存记录」，全部只用后端给的字段。
    const modelFacetsFooterHint = useMemo(() => {
        if (!modelPickerOpen) return undefined;
        if (modelFacets.isError) return t('list.filters.modelsErrorHint');
        const parts: string[] = [];
        if (modelFacets.isFetching) parts.push(t('list.filters.modelsLoading'));
        // 「还有更多」里的数字说「眼下列了多少」：只数真挂了后端数字的项，不用原始 items.length
        // （厂商关键字/失败时本地会筛掉一些，原始长度会说谎）；选中项（muted）与实时新增（文案徽标）不算。
        const visibleCount = availableModelOptions.filter((option) => typeof option.badge === 'number').length;
        if (modelFacets.hasMore) parts.push(t('list.filters.moreModelsHint', { count: visibleCount }));
        if (modelFacets.source === 'memory') parts.push(t('list.filters.modelsMemorySource'));
        return parts.length > 0 ? parts.join(' · ') : undefined;
    }, [availableModelOptions, modelFacets.hasMore, modelFacets.isError, modelFacets.isFetching, modelFacets.source, modelPickerOpen, t]);

    return { t, isAdmin, directRequest, setDirectRequest, todayLabel, defaultRange, listScrollerRef, detailSnapshot, setDetailSnapshot, detailDialogOpen, setDetailDialogOpen, listShellRef, autoRefresh, autoRefreshFlushMs, autoRefreshPollMs, freshLogIDs, setFreshLogIDs, handleLiveInserted, logPanel, setLogPanel, entryPreset, setEntryPreset, requestSource, setRequestSource, selectedUserID, setSelectedUserID, selectedAPIKeyID, setSelectedAPIKeyID, selectedEndpoint, setSelectedEndpoint, selectedProvider, setSelectedProvider, selectedModel, setSelectedModel, startDate, setStartDate, endDate, setEndDate, severityFilter, setSeverityFilter, retriedOnly, setRetriedOnly, retriedParam, mismatchFilter, setMismatchFilter, searchKeyword, setSearchKeyword, mobileFiltersOpen, setMobileFiltersOpen, desktopMoreOpen, setDesktopMoreOpen, debouncedSearch, deferredSearch, isLiveMode, currentPage, setCurrentPage, pageJumpInput, setPageJumpInput, sensitiveVisible, setSensitiveVisible, users, apiKeys, exportLogs, exportBytes, setExportBytes, exportAbortRef, requestStates, requestStateConnected, settings, setSetting, persistenceOff, handleEnablePersistence, apiKeysForSelectedUser, selectedAPIKey, effectiveSelectedAPIKeyID, startTime, endTime, mismatchParam, severityCounts, countsError, countsPending, refreshCounts, LOG_PAGE_SIZE, activeTotal, totalPages, canGoPrevPage, canGoNextPage, hasPagination, logs, hasMore, isLoading, isLoadingMore, isRefreshing, isFetching, isQueryError, isConnected, streamError, loadMore, pendingLogCount, pendingOverflow, isLiveFrozen, isResumingLive, freezeLiveInsert, resumeLiveInsert, logsRef, availableModelOptions, modelPickerOpen, setModelPickerOpen, modelSearchQuery, setModelSearchQuery, modelFacetsLoading, modelFacetsFooterHint };
}
