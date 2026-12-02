'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { entryTimeRange, useLogPresetStore } from './log-preset';

import { type RelayLog, useExportLogs, useLogSeverityCounts, useLogs, useRequestStateStream } from '@/api/endpoints/log';
import { useLogAutoRefresh } from './use-log-auto-refresh';
import { logAutoRefreshFlushMs, logAutoRefreshPollMs } from '@/lib/log-auto-refresh';
import { useSensitiveStore } from './Item';
// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
import { useTranslations } from 'next-intl';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useChannelList } from '@/api/endpoints/channel';
import { useModelList } from '@/api/endpoints/model';
import { useAuthStore, useUserList } from '@/api/endpoints/user';
import { toast } from '@/components/common/Toast';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { useDebouncedValue, localDateInput, resolveDateRangeShortcut, resolveLogTimeRange, type LogSeverityFilter } from './log-page-model';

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
    const [entryPreset] = useState(() => useLogPresetStore.getState().preset);
    useEffect(() => {
        useLogPresetStore.getState().clear();
    }, []);
    const [selectedUserID, setSelectedUserID] = useState<number | undefined>(entryPreset?.userId);
    const [selectedAPIKeyID, setSelectedAPIKeyID] = useState<number | undefined>(entryPreset?.apiKeyId);
    const [selectedEndpoint, setSelectedEndpoint] = useState('');
    const [selectedProvider, setSelectedProvider] = useState('');
    const [selectedModel, setSelectedModel] = useState(entryPreset?.model ?? '');
    const [startDate, setStartDate] = useState(entryPreset?.startDate ?? defaultRange.startDate);
    const [endDate, setEndDate] = useState(entryPreset?.endDate ?? defaultRange.endDate);
    // 严重程度是服务端过滤，翻页/总数都对得上。
    const [severityFilter, setSeverityFilter] = useState<LogSeverityFilter>('all');
    const [mismatchFilter, setMismatchFilter] = useState<'all' | 'mismatch' | 'match'>('all');
    const [searchKeyword, setSearchKeyword] = useState(entryPreset?.search ?? '');
    // 手机端默认只留搜索框、其余筛选控件折叠；桌面靠 sm: 断点强制常显，两种视口互不影响。
    const [mobileFiltersOpen, setMobileFiltersOpen] = useState(false);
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
    const { data: modelList = [] } = useModelList();
    const { data: channelRows = [] } = useChannelList({ enabled: isAdmin });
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
    const effectiveSelectedAPIKeyID = selectedAPIKey && (!selectedUserID || selectedAPIKey.user_id === selectedUserID)
        ? selectedAPIKeyID
        : undefined;
    // 从仪表盘带着统计时区的起止进来、日期没改过：按那个精确范围查，不按浏览器时区切天。
    const { startTime, endTime } = entryTimeRange(entryPreset, startDate, endDate) ?? resolveLogTimeRange(startDate, endDate);
    const mismatchParam = isAdmin && mismatchFilter !== 'all' ? mismatchFilter === 'mismatch' : undefined;

    // 全量严重程度计数（成功/警告/错误 + 总数）。与列表查询共享过滤参数，不含
    // page/page_size/severity，所以徽章数字与分页页数都是"全量"、不受当前页限制。
    const { data: severityCounts, isError: countsError, refetch: refreshCounts } = useLogSeverityCounts({
        userID: selectedUserID,
        apiKeyID: effectiveSelectedAPIKeyID,
        endpoint: selectedEndpoint || undefined,
        provider: selectedProvider || undefined,
        model: selectedModel || undefined,
        startTime,
        endTime,
        retried: false,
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
        endpoint: selectedEndpoint || undefined,
        provider: selectedProvider || undefined,
        model: selectedModel || undefined,
        startTime,
        endTime,
        retried: false,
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

    // 点击行时用它拿快照：回调必须保持稳定引用（行卡片按引用比 memo），所以不把 logs 塞进 deps。
    const logsRef = useRef<RelayLog[]>(logs);
    useEffect(() => {
        logsRef.current = logs;
    }, [logs]);

    // 收集当前可用模型候选：来自 modelList、channelRows、当前选中的模型、以及当前已经拉到的日志里的模型名
    const availableModelOptions = useMemo(() => {
        const set = new Set<string>();
        if (selectedModel?.trim()) {
            set.add(selectedModel.trim());
        }
        for (const m of modelList) {
            if (m.name?.trim()) set.add(m.name.trim());
        }
        for (const ch of channelRows) {
            const raw = ch.raw;
            for (const m of raw.selected_models || []) {
                if (m?.trim()) set.add(m.trim());
            }
            for (const m of raw.discovered_models || []) {
                if (m?.trim()) set.add(m.trim());
            }
        }
        for (const l of logs) {
            if (l.request_model_name?.trim()) set.add(l.request_model_name.trim());
            if (l.actual_model_name?.trim()) set.add(l.actual_model_name.trim());
        }
        return Array.from(set).sort((a, b) => a.localeCompare(b));
    }, [channelRows, logs, modelList, selectedModel]);

    return { t, isAdmin, todayLabel, defaultRange, listScrollerRef, detailSnapshot, setDetailSnapshot, detailDialogOpen, setDetailDialogOpen, listShellRef, autoRefresh, autoRefreshFlushMs, autoRefreshPollMs, freshLogIDs, setFreshLogIDs, handleLiveInserted, logPanel, setLogPanel, entryPreset, selectedUserID, setSelectedUserID, selectedAPIKeyID, setSelectedAPIKeyID, selectedEndpoint, setSelectedEndpoint, selectedProvider, setSelectedProvider, selectedModel, setSelectedModel, startDate, setStartDate, endDate, setEndDate, severityFilter, setSeverityFilter, mismatchFilter, setMismatchFilter, searchKeyword, setSearchKeyword, mobileFiltersOpen, setMobileFiltersOpen, debouncedSearch, deferredSearch, isLiveMode, currentPage, setCurrentPage, pageJumpInput, setPageJumpInput, sensitiveVisible, setSensitiveVisible, users, apiKeys, modelList, channelRows, exportLogs, exportBytes, setExportBytes, exportAbortRef, requestStates, requestStateConnected, settings, setSetting, persistenceOff, handleEnablePersistence, apiKeysForSelectedUser, selectedAPIKey, effectiveSelectedAPIKeyID, startTime, endTime, mismatchParam, severityCounts, countsError, refreshCounts, LOG_PAGE_SIZE, activeTotal, totalPages, logs, hasMore, isLoading, isLoadingMore, isRefreshing, isFetching, isQueryError, isConnected, streamError, loadMore, pendingLogCount, pendingOverflow, isLiveFrozen, isResumingLive, freezeLiveInsert, resumeLiveInsert, logsRef, availableModelOptions };
}
