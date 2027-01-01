'use client';

import { useCallback, useEffect, useMemo } from 'react';

import { type RelayLog, useLogSeverityCounts } from '@/api/endpoints/log';
import { useLogDetailNavigation } from './use-log-detail-navigation';
import { LogCard } from './Item';
// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
import { nextDetailSnapshot } from '@/lib/log-live-buffer';
import { ChevronLeft, ChevronRight, Loader2, RotateCcw, ScrollText } from 'lucide-react';
import type { DateRange } from 'react-day-picker';
import { Button } from '@/components/ui/button';
import { toast } from '@/components/common/Toast';
import { providerFilters, dateRangeShortcuts, DATE_RANGE_MAX_DAYS, localDateInput, parseLocalDateInput, addLocalDays, clampDateRangeToMaxDays, resolveDateRangeShortcut, type LogSeverityFilter, type LogDateRangeShortcut } from './log-page-model';

import type { useLogPageState } from './use-log-page-state';
export function useLogPageControls(state: ReturnType<typeof useLogPageState>) {
    const { t, isAdmin, todayLabel, defaultRange, listScrollerRef, setDetailSnapshot, setDetailDialogOpen, listShellRef, freshLogIDs, logPanel, setEntryPreset, requestSource, setRequestSource, selectedUserID, setSelectedUserID, setSelectedAPIKeyID, selectedEndpoint, setSelectedEndpoint, selectedProvider, setSelectedProvider, selectedModel, setSelectedModel, setModelPickerOpen, setModelSearchQuery, startDate, setStartDate, endDate, setEndDate, severityFilter, setSeverityFilter, retriedOnly, setRetriedOnly, retriedParam, mismatchFilter, setMismatchFilter, searchKeyword, setSearchKeyword, deferredSearch, setCurrentPage, currentPage, totalPages, users, exportLogs, setExportBytes, exportAbortRef, selectedAPIKey, effectiveSelectedAPIKeyID, startTime, endTime, mismatchParam, severityCounts, countsError, refreshCounts, logs, hasMore, isLoading, isLoadingMore, isQueryError, loadMore, freezeLiveInsert, resumeLiveInsert, logsRef, canGoPrevPage, canGoNextPage, hasPagination } = state;
    const handleSelectEndpoint = (value: string) => {
        setSelectedEndpoint(value);
        setCurrentPage(1);
    };
    const handleSelectProvider = (value: string) => {
        setSelectedProvider(value);
        // 换厂商不清 selectedModel：模型名是用户自己的选择，厂商只换统计口径。
        // 当前候选里没有它时，下拉会把它排在「全部模型」后面继续显示（见 use-log-page-state 的合并）。
        setCurrentPage(1);
    };
    const handleSelectModel = (value: string) => {
        setSelectedModel(value);
        setCurrentPage(1);
    };
    const applyDateRangeShortcut = useCallback((shortcut: LogDateRangeShortcut) => {
        setEntryPreset(null);
        const nextRange = resolveDateRangeShortcut(shortcut, todayLabel);
        setStartDate(nextRange.startDate);
        setEndDate(nextRange.endDate);
        setCurrentPage(1);
    }, [setEntryPreset, todayLabel]);

    // 所有筛选一键回默认（近 7 天、不限用户/Key/端点/厂商/模型、全部状态、清空搜索）。
    const handleResetFilters = useCallback(() => {
        setEntryPreset(null);
        setRequestSource(undefined);
        setSelectedUserID(undefined);
        setSelectedAPIKeyID(undefined);
        setSelectedEndpoint('');
        setSelectedProvider('');
        setSelectedModel('');
        // 重置是唯一该清模型下拉的地方：搜索词与展开状态一起收掉，下次打开不用带着上次的词。
        setModelSearchQuery('');
        setModelPickerOpen(false);
        setSeverityFilter('all');
        setRetriedOnly(false);
        setMismatchFilter('all');
        setSearchKeyword('');
        setStartDate(defaultRange.startDate);
        setEndDate(defaultRange.endDate);
        setCurrentPage(1);
    }, [defaultRange, setEntryPreset, setRequestSource, setRetriedOnly]);
    const isDefaultRange = startDate === defaultRange.startDate && endDate === defaultRange.endDate;
    // 有任何非默认筛选在生效（决定是否显示「重置」+ 空状态提示是否算「被筛掉」）。
    const hasActiveFilter =
        !!requestSource ||
        !!selectedEndpoint ||
        !!selectedProvider ||
        !!selectedModel ||
        !!selectedUserID ||
        !!effectiveSelectedAPIKeyID ||
        severityFilter !== 'all' ||
        retriedParam ||
        mismatchFilter !== 'all' ||
        !!searchKeyword.trim() ||
        !isDefaultRange;
    const advancedFilterCount =
        (selectedEndpoint ? 1 : 0) +
        (selectedProvider ? 1 : 0) +
        (requestSource ? 1 : 0) +
        (retriedParam ? 1 : 0) +
        (isAdmin && mismatchFilter !== 'all' ? 1 : 0);

    // 「生效筛选」药丸：把当前每一维筛选摊开成一个可一键删除的小标签，让人清楚现在到底在看什么。
    // 文案一律走 log.list.chips.*（三个语言包同键、占位符一致），这里只决定放哪些维度。
    const activePills: Array<{ key: string; label: string; onClear: () => void }> = [];
    if (!startDate && !endDate) {
        activePills.push({ key: 'alldate', label: t('list.chips.dateAll'), onClear: () => { setEntryPreset(null); setStartDate(defaultRange.startDate); setEndDate(defaultRange.endDate); setCurrentPage(1); } });
    } else if (!isDefaultRange) {
        const dl = startDate && endDate ? (startDate === endDate ? startDate : `${startDate} ~ ${endDate}`) : (startDate || endDate);
        activePills.push({ key: 'date', label: t('list.chips.date', { range: dl }), onClear: () => { setEntryPreset(null); setStartDate(defaultRange.startDate); setEndDate(defaultRange.endDate); setCurrentPage(1); } });
    }
    if (searchKeyword.trim()) activePills.push({ key: 'search', label: t('list.chips.search', { keyword: searchKeyword.trim() }), onClear: () => { setSearchKeyword(''); setCurrentPage(1); } });
    if (requestSource) activePills.push({ key: 'source', label: t('list.filters.sourceMcp'), onClear: () => { setRequestSource(undefined); setCurrentPage(1); } });
    if (selectedEndpoint) activePills.push({ key: 'ep', label: t('list.chips.endpoint', { value: selectedEndpoint }), onClear: () => { setSelectedEndpoint(''); setCurrentPage(1); } });
    if (selectedProvider) activePills.push({ key: 'prov', label: t('list.chips.provider', { value: providerFilters.find((p) => p.value === selectedProvider)?.label ?? selectedProvider }), onClear: () => { setSelectedProvider(''); setCurrentPage(1); } });
    if (selectedModel) activePills.push({ key: 'mod', label: t('list.chips.model', { model: selectedModel }), onClear: () => { setSelectedModel(''); setCurrentPage(1); } });
    if (severityFilter !== 'all') activePills.push({ key: 'sev', label: t('list.chips.status', { value: t(`list.filters.${severityFilter}`) }), onClear: () => { setSeverityFilter('all'); setCurrentPage(1); } });
    if (retriedParam) activePills.push({ key: 'retried', label: t('list.filters.retriedOnly'), onClear: () => { setRetriedOnly(false); setCurrentPage(1); } });
    if (mismatchFilter !== 'all') activePills.push({ key: 'mismatch', label: t(`list.filters.${mismatchFilter}`), onClear: () => { setMismatchFilter('all'); setCurrentPage(1); } });
    if (selectedUserID) activePills.push({ key: 'user', label: t('list.chips.user', { name: users.find((u) => u.id === selectedUserID)?.username ?? String(selectedUserID) }), onClear: () => { setSelectedUserID(undefined); setCurrentPage(1); } });
    if (effectiveSelectedAPIKeyID) activePills.push({ key: 'key', label: t('list.chips.key', { name: selectedAPIKey?.name ?? String(effectiveSelectedAPIKeyID) }), onClear: () => { setSelectedAPIKeyID(undefined); setCurrentPage(1); } });
    const activeDateShortcut = useMemo(() => {
        return dateRangeShortcuts.find((shortcut) => {
            const shortcutRange = resolveDateRangeShortcut(shortcut.id, todayLabel);
            return shortcutRange.startDate === startDate && shortcutRange.endDate === endDate;
        })?.id;
    }, [endDate, startDate, todayLabel]);
    const calendarSelected = useMemo<DateRange | undefined>(() => {
        const from = parseLocalDateInput(startDate);
        const to = parseLocalDateInput(endDate);
        if (!from && !to) return undefined;
        return { from: from ?? to, to: to ?? from };
    }, [endDate, startDate]);
    const todayDate = useMemo(() => parseLocalDateInput(todayLabel) ?? new Date(), [todayLabel]);
    const calendarEarliest = useMemo(() => addLocalDays(todayDate, -(DATE_RANGE_MAX_DAYS - 1)), [todayDate]);
    const handleCalendarSelect = useCallback((range: DateRange | undefined) => {
        if (!range?.from) {
            applyDateRangeShortcut('all');
            return;
        }
        const end = range.to ?? range.from;
        const clamped = clampDateRangeToMaxDays(range.from, end, todayDate);
        setEntryPreset(null);
        setStartDate(localDateInput(clamped.from));
        setEndDate(localDateInput(clamped.to));
        setCurrentPage(1);
    }, [applyDateRangeShortcut, setEntryPreset, todayDate]);

    // 徽章数字：全部→total，其余取对应严重程度的全量计数（后端返回，非当前页）。
    const badgeCount = useCallback((id: LogSeverityFilter): number | undefined => {
        if (!severityCounts || countsError) return undefined;
        return id === 'all' ? severityCounts.total : severityCounts[id];
    }, [countsError, severityCounts]);

    // endpoint 筛选已完全由服务端 family 匹配（RelayLogEndpointMatches：
    // request_endpoint = ? OR request_endpoint LIKE 'family\_%'），
    // 前端不再二次过滤——双重过滤曾导致存储 variant 命名与 startsWith 语义不一致时整页被筛空、
    // 与 activeTotal 分页数互相矛盾。保留别名以减小调用点 diff。
    const filteredLogs = logs;


    // 当前历史日志中已包含的 log ID 集合，供 LiveActivityPanel 过滤救援列表（避免已落库日志的救援条目重复呈现）
    const historyLogIDs = useMemo(() => {
        const set = new Set<number>();
        for (const log of logs) {
            if (typeof log.id === 'number') set.add(log.id);
        }
        return set;
    }, [logs]);

    // 空状态智能提示的依据：列表真空时，查一下「不限日期」下总共有多少历史，
    // 好把「不是坏了、是被日期/筛选挡住了」说破。仅在真的空时才发这个请求。
    const listIsEmpty = !isLoading && !isQueryError && filteredLogs.length === 0;
    const { data: allTimeCounts, isError: allTimeCountsError, refetch: refreshAllTimeCounts } = useLogSeverityCounts({
        userID: selectedUserID,
        apiKeyID: effectiveSelectedAPIKeyID,
        requestSource,
        endpoint: selectedEndpoint || undefined,
        provider: selectedProvider || undefined,
        model: selectedModel || undefined,
        retried: retriedParam,
        hideModelTest: false,
        upstreamModelMismatch: mismatchParam,
        // 列表真空时才需要「不限日期一共有多少」。只取一次：这条查询没有时间范围，
        // 跟着 60 秒轮询会把整表再扫一遍。筛选一变 queryKey 会自己再要；手动刷新也重取。
        enabled: logPanel === 'requests' && listIsEmpty,
        poll: false,
    });
    const canLoadMore = hasMore && !isLoading && !isLoadingMore && logs.length > 0;
    const handleReachEnd = useCallback(() => {
        if (!canLoadMore) return;
        void loadMore();
    }, [canLoadMore, loadMore]);
    const handleRefresh = useCallback(() => {
        // 手动刷新也算显式恢复：一次明确的恢复（整段 GET 期间仍冻结，成功后合并去重再解冻）。
        void resumeLiveInsert();
        void refreshCounts();
        if (listIsEmpty) void refreshAllTimeCounts();
    }, [listIsEmpty, refreshAllTimeCounts, refreshCounts, resumeLiveInsert]);
    const handleExport = useCallback(() => {
        const controller = new AbortController();
        exportAbortRef.current = controller;
        setExportBytes(0);
        exportLogs.mutate(
            {
                onProgress: (progress) => setExportBytes(progress.bytes),
                signal: controller.signal,
                start_time: startTime,
                end_time: endTime,
                user_id: selectedUserID,
                api_key_id: effectiveSelectedAPIKeyID,
                request_source: requestSource,
                endpoint: selectedEndpoint || undefined,
                provider: selectedProvider || undefined,
                model: selectedModel || undefined,
                search: deferredSearch || undefined,
                severity: severityFilter === 'all' ? undefined : severityFilter,
                retried: retriedParam,
                hide_model_test: false,
                upstream_model_mismatch: mismatchParam,
            },
            {
                onSuccess: () => toast.success('日志已导出'),
                onError: (error) => {
                    // 主动取消不算失败，别弹红框吓人。
                    if (error instanceof DOMException && error.name === 'AbortError') return;
                    toast.error('日志导出失败', { description: error instanceof Error ? error.message : String(error) });
                },
                onSettled: () => {
                    setExportBytes(null);
                    exportAbortRef.current = null;
                },
    }
        );
    }, [deferredSearch, effectiveSelectedAPIKeyID, endTime, exportLogs, mismatchParam, requestSource, retriedParam, selectedEndpoint, selectedModel, selectedProvider, selectedUserID, severityFilter, startTime]);

    // 详情弹窗的「左右键连着翻」：翻到页边界时自动拉下一页，把分页缝掉。
    const {
        activeId: detailActiveId,
        open: openDetail,
        close: closeDetail,
        navigate: navigateDetail,
        canPrev: detailCanPrev,
        canNext: detailCanNext,
    } = useLogDetailNavigation({ logs, hasMore, loadMore, isLoadingMore });

    // 快照只在「换条」时换：同一 id 的新数据（SSE 插入/重排/后端回写）一律不覆盖
    // ——正在读的那一条不能因为列表动了就换内容。关掉后保留上一份，供关闭动画/焦点返回。
    // 同一 id 时 helper 原样返回旧对象，setState 同一引用不会触发重渲染。
    useEffect(() => {
        setDetailSnapshot((current) => nextDetailSnapshot(current, detailActiveId, logs));
    }, [detailActiveId, logs]);

    // 关闭后把焦点还给触发那一行（可能已被虚拟列表回收）：
    // 先在本页列表里找行锚点，再退到它可聚焦的触发器，最后落到列表壳，不把焦点丢在 body。
    const focusLogRow = useCallback((logId: number) => {
        const anchor = listShellRef.current?.querySelector<HTMLElement>(`[data-log-id="${logId}"]`) ?? null;
        const target = anchor?.closest<HTMLElement>('[role="button"]') ?? listShellRef.current;
        target?.focus?.();
    }, []);
    const onDetailOpenChange = useCallback((logId: number, open: boolean) => {
        if (open) {
            // 第一步同步冻结：不经过渲染/effect/DOM 观察——liveFlushMs=0（来一条插一条）时
            // 下一条 SSE 就在同一拍里，靠异步暂停必然漏一拍、把行插到正在读的列表顶部。
            freezeLiveInsert();
            // 快照：打开这一刻的这一条，之后列表怎么变都不动它。
            setDetailSnapshot(logsRef.current.find((log) => log.id === logId) ?? null);
            setDetailDialogOpen(true);
            openDetail(logId);
            return;
        }
        // 关闭不解冻、不插积压：闩一直保持到用户点「N 条新日志」或手动刷新，
        // 否则关弹窗后的下一条 SSE 会把积压一次性顶到刚回来的列表上。
        setDetailDialogOpen(false);
        closeDetail(false);
        window.setTimeout(() => focusLogRow(logId), 0);
    }, [closeDetail, focusLogRow, freezeLiveInsert, openDetail]);

    const renderLogCard = useCallback(
        (log: RelayLog) => (
            <LogCard
                log={log}
                onDetailOpenChange={onDetailOpenChange}
            />
        ),
        [onDetailOpenChange],
    );
    // 自动刷新新插进来的行：只给列表格子加一次性的淡高亮 class，卡片本身（及其 memo 比较）不受影响。
    const getLogRowClassName = useCallback(
        (log: RelayLog) => (freshLogIDs.has(log.id) ? 'log-row-fresh' : undefined),
        [freshLogIDs],
    );
    // 「显示 N 条新日志」：回到列表顶部，并按显式恢复统一处理
    // （异步：整段 GET 期间仍冻结，成功后合并去重再解冻；重复点单飞）。
    const showPendingLogs = useCallback(() => {
        listScrollerRef.current?.scrollTo({ top: 0 });
        void resumeLiveInsert();
    }, [resumeLiveInsert]);
    const getLogRowKey = useCallback((log: RelayLog) => log.id, []);

    const footer = useMemo(() => {
        // 手机端分页：作为虚拟列表的页脚渲染——位于滚动容器内、排在 dock 占位（spacer）之前。
        // 这里不加任何底部留白：底部让位统一由 VirtualizedGrid 的 spacer 负责，避免双份 padding。
        // 放在 memo 内构建，footer 的引用才不会因为页面级重渲染（实时刷新等）每次都变。
        // 总数不可用时 hasPagination/canGoNextPage 已由 state 按「上一页状态 + 本页是否满页」兜底，
        // 分页块不再因为 totalPages 缺失就整块消失。
        const mobilePagination = hasPagination ? (
            <div data-log-pagination="" className="flex items-center gap-2 pt-2 md:hidden">
                <Button
                    variant="outline"
                    size="sm"
                    onClick={() => setCurrentPage((p) => Math.max(1, p - 1))}
                    disabled={!canGoPrevPage || isLoading}
                    className="h-11 flex-1 gap-2 rounded-lg"
                >
                    <ChevronLeft className="size-4" />
                    <span>上一页</span>
                </Button>
                <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{totalPages !== undefined ? `第 ${currentPage} / ${totalPages} 页` : `第 ${currentPage} 页`}</span>
                <Button
                    variant="outline"
                    size="sm"
                    onClick={() => setCurrentPage((p) => totalPages !== undefined ? Math.min(totalPages, p + 1) : p + 1)}
                    disabled={!canGoNextPage || isLoading}
                    className="h-11 flex-1 gap-2 rounded-lg"
                >
                    <span>下一页</span>
                    <ChevronRight className="size-4" />
                </Button>
            </div>
        ) : null;

        if (isLoading || isLoadingMore) {
            return (
                <>
                    <div className="flex justify-center py-4">
                        <Loader2 className="h-6 w-6 animate-spin text-muted-foreground" />
                    </div>
                    {mobilePagination}
                </>
            );
        }
        if (isQueryError) return mobilePagination;
        if (filteredLogs.length === 0) {
            const historyTotal = allTimeCountsError ? undefined : allTimeCounts?.total;
            // 当前范围空、但不限日期时其实有货 → 说破「被日期/筛选挡住了」并给一键放开。
            const hiddenByFilter = historyTotal !== undefined && historyTotal > 0;
            return (
                <>
                    <div className="flex flex-col items-center justify-center gap-3 rounded-xl border border-dashed border-border bg-card/50 px-4 py-10 text-center">
                        <ScrollText className="size-8 text-muted-foreground/40" />
                        <div className="space-y-1">
                            <p className="text-sm font-medium text-foreground">
                                当前筛选条件下暂无日志
                            </p>
                            <p className="text-xs text-muted-foreground">
                                {hiddenByFilter
                                    ? `共有 ${historyTotal.toLocaleString()} 条记录，不在当前筛选范围。`
                                    : historyTotal === undefined
                                        ? '历史总数尚未取得，可重试或调整筛选。'
                                        : '当前筛选条件下没有匹配记录，可调整筛选。'}
                            </p>
                        </div>
                        {hiddenByFilter && (
                            <div className="flex flex-wrap items-center justify-center gap-2">
                                <Button variant="default" size="sm" className="rounded-lg" onClick={() => { setStartDate(''); setEndDate(''); setCurrentPage(1); }}>
                                    查看全部
                                </Button>
                                {hasActiveFilter && (
                                    <Button variant="outline" size="sm" className="rounded-lg" onClick={handleResetFilters}>
                                        <RotateCcw className="size-4" />
                                        重置筛选
                                    </Button>
                                )}
                            </div>
                        )}
                        {hasMore && (
                            <Button variant="ghost" size="sm" onClick={() => void loadMore()}>
                                {t('list.loadMoreForFilter')}
                            </Button>
                        )}
                    </div>
                    {mobilePagination}
                </>
            );
        }
        // 始终分页：导航交给分页控件（手机在页脚、桌面在筛选卡）；实时模式下也不显示"已全部加载"（还有新日志会来）。
        return mobilePagination;
    }, [allTimeCounts?.total, allTimeCountsError, canGoNextPage, canGoPrevPage, currentPage, filteredLogs.length, hasActiveFilter, hasMore, handleResetFilters, hasPagination, isLoading, isLoadingMore, isQueryError, loadMore, t, totalPages]);

    return { handleSelectEndpoint, handleSelectProvider, handleSelectModel, applyDateRangeShortcut, handleResetFilters, isDefaultRange, hasActiveFilter, advancedFilterCount, activePills, activeDateShortcut, calendarSelected, todayDate, calendarEarliest, handleCalendarSelect, badgeCount, filteredLogs, historyLogIDs, listIsEmpty, allTimeCounts, allTimeCountsError, refreshAllTimeCounts, canLoadMore, handleReachEnd, handleRefresh, handleExport, detailActiveId, openDetail, closeDetail, navigateDetail, detailCanPrev, detailCanNext, focusLogRow, onDetailOpenChange, renderLogCard, getLogRowClassName, showPendingLogs, getLogRowKey, footer };
}
