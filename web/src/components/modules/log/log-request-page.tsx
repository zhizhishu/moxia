'use client';


import { formatBytes } from '@/lib/log-export';
import { AutoRefreshControl, AutoRefreshStatus, PendingLogsPill } from './AutoRefreshControl';
import { LogCard } from './Item';
// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
import { AlertTriangle, Calendar as CalendarIcon, ChevronLeft, ChevronRight, Download, Eye, EyeOff, Loader2, RefreshCw, RotateCcw, Search, SlidersHorizontal, X } from 'lucide-react';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Calendar } from '@/components/ui/calendar';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { cn } from '@/lib/utils';
import { TooltipProvider } from '@/components/animate-ui/components/animate/tooltip';
import { formatBadgeCount, severityFilters, endpointFilters, providerFilters, dateRangeShortcuts, DATE_RANGE_MAX_DAYS, FilterPill } from './log-page-model';

import type { useLogPageState } from './use-log-page-state';
import type { useLogPageControls } from './use-log-page-controls';
type LogPageState = ReturnType<typeof useLogPageState> & ReturnType<typeof useLogPageControls>;

export function renderLogRequestPage(state: LogPageState, logPanelSwitcher: React.ReactNode) {
    const { t, isAdmin, listScrollerRef, detailSnapshot, detailDialogOpen, listShellRef, autoRefresh, selectedEndpoint, selectedProvider, selectedModel, startDate, endDate, severityFilter, setSeverityFilter, mismatchFilter, setMismatchFilter, searchKeyword, setSearchKeyword, mobileFiltersOpen, setMobileFiltersOpen, isLiveMode, currentPage, setCurrentPage, pageJumpInput, setPageJumpInput, sensitiveVisible, setSensitiveVisible, exportLogs, exportBytes, exportAbortRef, setSetting, persistenceOff, handleEnablePersistence, countsError, activeTotal, totalPages, logs, isLoading, isFetching, isQueryError, isConnected, streamError, pendingLogCount, pendingOverflow, isLiveFrozen, isResumingLive, availableModelOptions, handleSelectEndpoint, handleSelectProvider, handleSelectModel, applyDateRangeShortcut, handleResetFilters, hasActiveFilter, activePills, activeDateShortcut, calendarSelected, todayDate, calendarEarliest, handleCalendarSelect, badgeCount, filteredLogs, canLoadMore, handleReachEnd, handleRefresh, handleExport, navigateDetail, detailCanPrev, detailCanNext, onDetailOpenChange, renderLogCard, getLogRowClassName, showPendingLogs, getLogRowKey, footer } = state;
    return (
        // Bottom clearance for the fixed mobile nav lives inside VirtualizedGrid's
        // scroller (not here). Outer pb on an overflow-hidden flex shell only shrinks
        // the viewport or gets clipped — last log cards still sit under the nav pill.
            // PageWrapper 会把每个直属子项包进一个真实 motion.div：顶部块（分类标签/提示条/筛选卡/错误条）
            // 一律 shrink-0 保住自己的高度，最后一块（列表壳）由 [&>*:last-child]:flex-1 吃掉剩余空间。
            // 不加这条的话所有包裹层都能按 flex-shrink 一起被压缩，手机展开筛选后列表会被挤成 0 高。
            <PageWrapper className="box-border flex h-full min-h-0 flex-col gap-3 overflow-hidden rounded-t-3xl [&>*]:min-h-0 [&>*]:shrink-0 [&>*:last-child]:flex [&>*:last-child]:min-h-0 [&>*:last-child]:flex-1 [&>*:last-child]:flex-col">
            {logPanelSwitcher}
            {persistenceOff && (
                <div className="flex flex-none flex-col gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2.5 text-sm sm:flex-row sm:items-center sm:justify-between">
                    <div className="flex items-start gap-2 text-amber-700 dark:text-amber-300">
                        <AlertTriangle className="mt-0.5 size-4 shrink-0" />
                        <span>
                            历史日志持久化<b className="font-semibold">未开启</b>：当前只显示最近内存记录（约 100 条，重启即丢），按日期查历史会是空的。
                        </span>
                    </div>
                    <Button
                        variant="outline"
                        size="sm"
                        onClick={handleEnablePersistence}
                        disabled={setSetting.isPending}
                        className="shrink-0 rounded-lg border-amber-500/50 text-amber-700 hover:bg-amber-500/10 dark:text-amber-300"
                    >
                        {setSetting.isPending ? '开启中…' : '开启持久化'}
                    </Button>
                </div>
            )}
            {/* 手机展开筛选后这块会很长（搜索/下拉/日期/状态/分页都是 44px 触控高度）。
                给它一个占屏上限并在卡片内部纵向滚动：高度封顶 → 列表永远拿得到剩余空间，
                而不是被顶部吃光。桌面（>=640px）筛选项本来就一行，不加任何限制。 */}
            <div className="flex flex-none shrink-0 flex-col gap-2.5 rounded-2xl border border-border bg-card p-3 max-sm:max-h-[42dvh] max-sm:overflow-y-auto max-sm:overscroll-contain sm:px-4 sm:py-3.5 shadow-sm">
                {/* 第一块：搜索 + 端点/厂商/模型。桌面一行；手机默认只留搜索框，其余折叠。 */}
                <div className={cn('flex flex-col gap-2 sm:grid sm:items-center sm:gap-2', isAdmin ? 'sm:grid-cols-[minmax(0,1fr)_8.5rem_8.5rem_8.5rem_8.5rem]' : 'sm:grid-cols-[minmax(0,1fr)_8.5rem_8.5rem_8.5rem]')}>
                    <div className="flex min-w-0 items-center gap-2">
                    <label className="relative flex min-w-0 flex-1 items-center">
                        <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                        <input
                            type="text"
                            value={searchKeyword}
                            onChange={(e) => { setSearchKeyword(e.target.value); setCurrentPage(1); }}
                            placeholder={isAdmin ? t('list.searchPlaceholder') : t('list.searchPlaceholderUser')}
                            title={isAdmin ? t('list.searchTitle') : t('list.searchTitleUser')}
                            className="h-11 w-full rounded-lg border border-input bg-background pl-8 pr-11 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:ring-1 focus:ring-ring sm:h-9 sm:pr-7"
                        />
                        {searchKeyword && (
                            <button
                                type="button"
                                onClick={() => { setSearchKeyword(''); setCurrentPage(1); }}
                                aria-label={t('list.clearSearch')}
                                className="absolute right-0 top-1/2 grid size-11 -translate-y-1/2 place-items-center rounded-full text-muted-foreground transition-colors hover:text-foreground sm:right-1.5 sm:size-5"
                            >
                                <X className="size-3" />
                            </button>
                        )}
                    </label>
                    <button
                        type="button"
                        onClick={() => setMobileFiltersOpen((open) => !open)}
                        aria-expanded={mobileFiltersOpen}
                        aria-label={mobileFiltersOpen ? t('list.filtersToggleAriaOn') : t('list.filtersToggleAriaOff')}
                        className={cn(
                            'inline-flex h-11 shrink-0 items-center gap-1 rounded-lg border px-3 text-xs transition-colors sm:hidden',
                            mobileFiltersOpen || hasActiveFilter
                                ? 'border-primary/40 bg-primary/10 text-primary'
                                : 'border-input bg-background text-muted-foreground'
                        )}
                    >
                        <SlidersHorizontal className="size-3.5" />
                        <span>{mobileFiltersOpen ? t('list.filtersToggleOn') : t('list.filtersToggleOff')}</span>
                        {!mobileFiltersOpen && hasActiveFilter && <span className="size-1.5 rounded-full bg-primary" />}
                    </button>
                    </div>
                    <div className={cn('grid grid-cols-3 gap-2 sm:contents', isAdmin && 'grid-cols-2', !mobileFiltersOpen && 'hidden')}>
                    <select
                        aria-label={t('list.filters.endpoint')}
                        value={selectedEndpoint}
                        onChange={(event) => handleSelectEndpoint(event.target.value)}
                        className="h-11 sm:h-9 min-w-0 w-full rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none sm:px-3"
                    >
                        {endpointFilters.map((endpoint) => (
                            <option key={endpoint.value || 'all'} value={endpoint.value}>
                                {endpoint.value ? endpoint.label : t('list.filters.allEndpoints')}
                            </option>
                        ))}
                    </select>
                    <select
                        aria-label={t('list.filters.provider')}
                        value={selectedProvider}
                        onChange={(event) => handleSelectProvider(event.target.value)}
                        className="h-11 sm:h-9 min-w-0 w-full rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none sm:px-3"
                    >
                        {providerFilters.map((provider) => (
                            <option key={provider.value || 'all'} value={provider.value}>
                                {provider.value ? provider.label : t('list.filters.allProviders')}
                            </option>
                        ))}
                    </select>
                    <select
                        aria-label={t('list.filters.model')}
                        value={selectedModel}
                        onChange={(event) => handleSelectModel(event.target.value)}
                        className="h-11 sm:h-9 min-w-0 w-full rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none sm:px-3"
                    >
                        <option value="">{t('list.filters.allModels')}</option>
                        {availableModelOptions.map((modelName) => (
                            <option key={modelName} value={modelName}>
                                {modelName}
                            </option>
                        ))}
                    </select>
                    {isAdmin && (
                        <select
                            aria-label={t('list.filters.echo')}
                            value={mismatchFilter}
                            onChange={(event) => {
                                const next = event.target.value as 'all' | 'mismatch' | 'match';
                                setMismatchFilter(next);
                                setCurrentPage(1);
                            }}
                        className="h-11 sm:h-9 min-w-0 w-full rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none sm:px-3"
                        >
                            <option value="all">{t('list.filters.echoAll')}</option>
                            <option value="mismatch">{t('list.filters.mismatch')}</option>
                            <option value="match">{t('list.filters.match')}</option>
                        </select>
                    )}
                    </div>
                </div>
                {/* 第二块：1/7/30 + 日历 | 状态计数。桌面尽量一行；手机跟着筛选一起折叠。 */}
                <div className={cn('min-w-0 flex-col gap-2 sm:flex sm:flex-row sm:items-center', mobileFiltersOpen ? 'flex' : 'hidden')}>
                    <div className="flex min-w-0 items-center gap-1.5">
                        <div className="flex min-w-0 flex-1 items-center gap-1 rounded-lg bg-muted/60 p-1 sm:flex-none">
                            {dateRangeShortcuts.map((shortcut) => {
                                const active = activeDateShortcut === shortcut.id;

                                return (
                                    <button
                                        key={shortcut.id}
                                        type="button"
                                        aria-pressed={active}
                                        onClick={() => applyDateRangeShortcut(shortcut.id)}
                                        className={cn(
                                            'inline-flex h-11 flex-1 items-center justify-center rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors sm:h-8 sm:flex-none sm:px-2.5',
                                            active
                            ? 'bg-background text-foreground shadow-sm'
                            : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                                        )}
                                    >
                                        {t(`list.dateRanges.${shortcut.id}`)}
                                    </button>
                                );
                            })}
                        </div>
                        <Popover>
                            <PopoverTrigger asChild>
                                <Button
                                    variant="outline"
                                    size="icon"
                                    title={startDate && endDate ? `${startDate} ~ ${endDate}` : t('list.dateRangeTitle', { days: DATE_RANGE_MAX_DAYS })}
                                    aria-label={t('list.dateRangeAria')}
                                    className={cn(
                                        'h-11 w-11 shrink-0 rounded-lg sm:h-8 sm:w-8',
                                        !activeDateShortcut && startDate ? 'border-foreground/25 bg-foreground/[0.06]' : ''
                                    )}
                                >
                                    <CalendarIcon className="size-3.5" />
                                </Button>
                            </PopoverTrigger>
                            <PopoverContent align="start" className="w-auto p-0">
                                <Calendar
                                    mode="range"
                                    numberOfMonths={1}
                                    selected={calendarSelected}
                                    onSelect={handleCalendarSelect}
                                    defaultMonth={calendarSelected?.from ?? todayDate}
                                    disabled={(date) => date > todayDate || date < calendarEarliest}
                                />
                                <p className="border-t border-border px-3 py-2 text-[11px] text-muted-foreground">{t('list.dateRangeFoot', { days: DATE_RANGE_MAX_DAYS })}</p>
                            </PopoverContent>
                        </Popover>
                    </div>
                    <div className="flex min-w-0 flex-wrap items-center gap-1 rounded-lg bg-muted/60 p-1 sm:min-w-0">
                        {severityFilters.map((filter) => {
                            const Icon = filter.icon;
                            const active = severityFilter === filter.id;

                            return (
                                <button
                                    key={filter.id}
                                    type="button"
                                    aria-pressed={active}
                                    onClick={() => {
                                        setSeverityFilter(filter.id);
                                        setCurrentPage(1);
                                    }}
                                    className={cn(
                                        'inline-flex h-11 min-w-0 flex-1 items-center justify-center gap-1 rounded-lg px-1.5 text-xs font-medium whitespace-nowrap transition-colors sm:h-8 sm:flex-none sm:gap-1.5 sm:px-2',
                                        active
                            ? 'bg-background text-foreground shadow-sm'
                            : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                                    )}
                                >
                                    <Icon className={cn('size-3.5 shrink-0', filter.className)} />
                                    {/* 手机端只留图标+计数，否则四个药丸在 390px 会折成两行 */}
                                    <span className="hidden sm:inline">{t(`list.filters.${filter.id}`)}</span>
                                    <Badge
                                        variant="secondary"
                                        className="h-5 min-w-5 justify-center px-1 text-[10px] tabular-nums"
                                        title={badgeCount(filter.id)?.toLocaleString()}
                                    >
                                        {badgeCount(filter.id) === undefined ? '—' : formatBadgeCount(badgeCount(filter.id) as number)}
                                    </Badge>
                                </button>
                            );
                        })}
                    </div>
                </div>
                {/* 第三块：总数/分页靠左；右下角固定 眼睛 / 下载 / 实时动态 */}
                <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5">
                    {activeTotal !== undefined
                        ? <span className="text-xs text-muted-foreground">共 {activeTotal.toLocaleString()} 条{severityFilter !== 'all' ? `（${t(`list.filters.${severityFilter}`)}）` : ''}</span>
                        : <span className="text-xs text-muted-foreground">{countsError ? '总数统计暂不可用' : '总数计算中…'}</span>}
                    <span role="status" aria-live="polite" className="min-w-0 text-xs text-muted-foreground">
                        {isLoading ? '加载中…' : isFetching ? '更新中…' : ''}
                    </span>
                    <AutoRefreshStatus
                        mode={autoRefresh.mode}
                        onFirstPage={currentPage === 1}
                        connected={isConnected}
                        pauseReason={autoRefresh.pauseReason}
                        frozen={isLiveFrozen}
                    />
                    {/* 重置跟计数同行，右下角只留 眼睛/下载/实时动态 */}
                    {hasActiveFilter && (
                        <Button
                            variant="ghost"
                            size="sm"
                            onClick={handleResetFilters}
                            className="h-6 rounded-md px-1.5 text-xs"
                        >
                            <RotateCcw className="size-3" />
                            <span>{t('list.reset')}</span>
                        </Button>
                    )}
                    {(currentPage > 1 || (totalPages !== undefined && totalPages > 1)) && (
                        <div className="hidden items-center gap-1 text-xs text-muted-foreground sm:flex">
                            <Button
                                variant="ghost"
                                size="icon"
                                onClick={() => setCurrentPage((p) => Math.max(1, p - 1))}
                                disabled={currentPage <= 1 || isLoading}
                                className="h-6 w-6 rounded-md"
                                aria-label="上一页"
                            >
                                <ChevronLeft className="size-3" />
                            </Button>
                            <span className="tabular-nums">第 {currentPage} / {totalPages ?? '—'} 页</span>
                            <Button
                                variant="ghost"
                                size="icon"
                                onClick={() => totalPages !== undefined && setCurrentPage((p) => Math.min(totalPages, p + 1))}
                                disabled={totalPages === undefined || currentPage >= totalPages || isLoading}
                                className="h-6 w-6 rounded-md"
                                aria-label="下一页"
                            >
                                <ChevronRight className="size-3" />
                            </Button>
                            <label className="flex items-center gap-1">
                                <span>跳至</span>
                                <input
                                    type="number"
                                    min={1}
                                    max={totalPages}
                                    disabled={totalPages === undefined}
                                    value={pageJumpInput}
                                    onChange={(e) => setPageJumpInput(e.target.value)}
                                    onKeyDown={(e) => {
                                        if (e.key !== 'Enter') return;
                                        const p = parseInt(pageJumpInput, 10);
                                        if (totalPages !== undefined && Number.isFinite(p) && p >= 1 && p <= totalPages) {
                                            setCurrentPage(p);
                                        }
                                        setPageJumpInput('');
                                    }}
                                    onBlur={() => setPageJumpInput('')}
                                    placeholder={String(currentPage)}
                                    className="h-6 w-10 rounded-md border border-input bg-background px-1.5 text-center text-xs text-foreground [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                                />
                                <span>页</span>
                            </label>
                        </div>
                    )}
                    <div className="ml-auto flex shrink-0 flex-nowrap items-center gap-1.5">
                        <Button
                            variant="ghost"
                            size="icon"
                            onClick={() => setSensitiveVisible(!sensitiveVisible)}
                            title={sensitiveVisible ? t('list.hideSensitive') : t('list.showSensitive')}
                            aria-label={sensitiveVisible ? t('list.hideSensitive') : t('list.showSensitive')}
                            className="h-8 w-8 rounded-lg border border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card max-sm:h-11 max-sm:w-11"
                        >
                            {sensitiveVisible ? <Eye className="size-4" /> : <EyeOff className="size-4" />}
                        </Button>
                        <Button
                            variant="ghost"
                            size="icon"
                            onClick={() => {
                                // 导出中点一下 = 取消，而不是再发一次请求。
                                if (exportLogs.isPending) {
                                    exportAbortRef.current?.abort();
                                    return;
                                }
                                handleExport();
                            }}
                            title={exportLogs.isPending ? '取消导出' : t('list.export')}
                            aria-label={exportLogs.isPending ? '取消导出' : t('list.export')}
                            className="relative h-8 w-8 rounded-lg border border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card max-sm:h-11 max-sm:w-11"
                        >
                            {exportLogs.isPending ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
                            {exportLogs.isPending && (
                                // 角标显示已导出体积。放在按钮右下角，不挤压导航栏布局。
                                <span className="pointer-events-none absolute -bottom-4 right-0 whitespace-nowrap text-[10px] tabular-nums text-muted-foreground">
                                    {formatBytes(exportBytes ?? 0)}
                                </span>
                            )}
                        </Button>
                        <AutoRefreshControl
                            mode={autoRefresh.mode}
                            onChange={(next) => {
                                autoRefresh.setMode(next);
                                setCurrentPage(1);
                            }}
                            connected={isConnected}
                            errored={!!streamError}
                            paused={autoRefresh.pauseReason !== null}
                        />
                    </div>
                </div>

                {activePills.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5 border-t border-border/60 pt-2">
                        <span className="text-xs text-muted-foreground">{t('list.activeFilters')}</span>
                        {activePills.map((pill) => (
                            <FilterPill key={pill.key} label={pill.label} clearLabel={t('list.clearFilterAria')} onClear={pill.onClear} />
                        ))}
                    </div>
                )}
                    {(currentPage > 1 || (totalPages !== undefined && totalPages > 1)) && (
                    <div className="flex items-center gap-2 border-t border-border/60 pt-2 sm:hidden">
                        <Button
                            variant="outline"
                            size="sm"
                                onClick={() => setCurrentPage((p) => Math.max(1, p - 1))}
                                disabled={currentPage <= 1 || isLoading}
                            className="h-11 flex-1 rounded-lg"
                        >
                            <ChevronLeft className="size-4" />
                            <span>上一页</span>
                        </Button>
                        <span className="shrink-0 text-xs tabular-nums text-muted-foreground">第 {currentPage} / {totalPages ?? '—'} 页</span>
                        <Button
                            variant="outline"
                            size="sm"
                                onClick={() => totalPages !== undefined && setCurrentPage((p) => Math.min(totalPages, p + 1))}
                                disabled={totalPages === undefined || currentPage >= totalPages || isLoading}
                            className="h-11 flex-1 rounded-lg"
                        >
                            <span>下一页</span>
                            <ChevronRight className="size-4" />
                        </Button>
                    </div>
                )}
            </div>
            {(isQueryError || countsError) && (
                <div role="alert" className="flex flex-none flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/40 bg-destructive/5 px-3 py-2 text-sm">
                    <span>{isQueryError
                        ? logs.length > 0 ? '日志更新失败，当前显示已缓存的记录。' : '日志加载失败，请重试。'
                        : '日志总数统计失败，列表仍可查看。'}</span>
                    <Button variant="outline" size="sm" onClick={handleRefresh} disabled={isFetching}>
                        <RefreshCw className={cn('size-3.5', isFetching && 'animate-spin')} />
                        重试
                    </Button>
                </div>
            )}
            {/* 手机端给列表一个下限：顶部已经封顶，正常竖屏下这条不生效；只在极矮视口
                （横屏/小屏 + 提示条同时出现）时兜住，避免虚拟列表被压成 0 高。 */}
            <div ref={listShellRef} tabIndex={-1} className="relative min-h-0 flex-1 outline-none max-sm:min-h-[9rem]" aria-busy={isFetching}>
                {/* 页面级单例详情弹窗：内容由快照驱动，不跟随任何一行被虚拟回收/新日志重排而卸载。
                    它 portal 到 body。必须留在现有列表壳内：PageWrapper 会为每个直属子项
                        增加真实 motion.div；把弹窗放到外层会凭空插入 gap-3，导致列表下跳 12px。 */}
                {detailSnapshot && (
                    <LogCard
                        log={detailSnapshot}
                        detailOnly
                        detailOpen={detailDialogOpen}
                onDetailOpenChange={onDetailOpenChange}
                        onNavigate={navigateDetail}
                        canNavigatePrev={detailCanPrev}
                        canNavigateNext={detailCanNext}
                    />
                )}
                {/* 暂停（往下翻/选字）或详情冻结闩还在 → 都要能看到「N 条新日志」这个恢复入口。 */}
                <PendingLogsPill
                    count={pendingLogCount}
                    overflowed={pendingOverflow}
                    busy={isResumingLive}
                    visible={isLiveMode && currentPage === 1 && (autoRefresh.pauseReason === 'scrolled' || autoRefresh.pauseReason === 'selecting' || isLiveFrozen)}
                    onClick={showPendingLogs}
                />
                <TooltipProvider>
                <VirtualizedGrid
                    scrollerRef={listScrollerRef}
                    getItemClassName={getLogRowClassName}
                    items={filteredLogs}
                    layout="list"
                    columns={{ default: 1 }}
                    estimateItemHeight={80}
                    overscan={8}
                    getItemKey={getLogRowKey}
                    renderItem={renderLogCard}
                    footer={footer}
                    onReachEnd={handleReachEnd}
                    reachEndEnabled={canLoadMore}
                    reachEndOffset={2}
                />
                </TooltipProvider>
            </div>
        </PageWrapper>
    );
}
