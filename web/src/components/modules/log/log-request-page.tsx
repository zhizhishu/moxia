'use client';

import { formatBytes } from '@/lib/log-export';
import { AutoRefreshControl, AutoRefreshStatus, PendingLogsPill } from './AutoRefreshControl';
import { LogCard } from './Item';
import { AlertTriangle, Calendar as CalendarIcon, ChevronDown, ChevronLeft, ChevronRight, Download, Eye, EyeOff, Loader2, RefreshCw, RotateCcw, Search, SlidersHorizontal, X } from 'lucide-react';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Calendar } from '@/components/ui/calendar';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { TooltipProvider } from '@/components/animate-ui/components/animate/tooltip';
import { formatBadgeCount, severityFilters, dateRangeShortcuts, DATE_RANGE_MAX_DAYS, FilterPill } from './log-page-model';
import { LogFilterBar } from './log-filter-bar';
import { ExactRequest } from './ExactRequest';
import { pastedLogID } from './request-number';

import type { useLogPageState } from './use-log-page-state';
import type { useLogPageControls } from './use-log-page-controls';
type LogPageState = ReturnType<typeof useLogPageState> & ReturnType<typeof useLogPageControls>;

/** 请求日志页：手机保留分类与搜索/筛选/实时两行，其余控件进弹层；桌面保持密排筛选卡。
 * 手机分页由 use-log-page-controls 的 footer 放在虚拟列表内、dock 占位之前。 */
export function renderLogRequestPage(state: LogPageState, logPanelSwitcher: React.ReactNode) {
    const { t, isAdmin, listScrollerRef, detailSnapshot, detailDialogOpen, listShellRef, autoRefresh, startDate, endDate, severityFilter, setSeverityFilter, searchKeyword, setSearchKeyword, mobileFiltersOpen, setMobileFiltersOpen, desktopMoreOpen, setDesktopMoreOpen, isLiveMode, currentPage, setCurrentPage, pageJumpInput, setPageJumpInput, sensitiveVisible, setSensitiveVisible, exportLogs, exportBytes, exportAbortRef, setSetting, persistenceOff, handleEnablePersistence, countsError, countsPending, activeTotal, totalPages, canGoPrevPage, canGoNextPage, hasPagination, logs, isLoading, isFetching, isQueryError, isConnected, streamError, pendingLogCount, pendingOverflow, isLiveFrozen, isResumingLive, applyDateRangeShortcut, handleResetFilters, hasActiveFilter, advancedFilterCount, activePills, activeDateShortcut, calendarSelected, todayDate, calendarEarliest, handleCalendarSelect, badgeCount, filteredLogs, canLoadMore, handleReachEnd, handleRefresh, handleExport, navigateDetail, detailCanPrev, detailCanNext, onDetailOpenChange, renderLogCard, getLogRowClassName, showPendingLogs, getLogRowKey, footer } = state;
    const toggleExport = () => {
        if (exportLogs.isPending) { exportAbortRef.current?.abort(); return; }
        handleExport();
    };
    const exportLabel = exportLogs.isPending ? '取消导出' : t('list.export');
    const filtersSheetTitle = t('list.filtersTitle');
    const sensitiveLabel = sensitiveVisible ? t('list.hideSensitive') : t('list.showSensitive');

    // 手机 48px 搜索行与桌面筛选卡共用同一个搜索框（同一份受控状态）。
    const searchField = (
        <label className="relative flex min-w-0 flex-1 items-center">
            <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <input
                type="text"
                value={searchKeyword}
                onPaste={(event) => {
                    if (!isAdmin) return;
                    const id = pastedLogID(event.clipboardData.getData('text/plain'));
                    if (!id) return;
                    // Keep the existing list filters, and never send this error as free-text search.
                    event.preventDefault();
                    state.setDirectRequest(id);
                }}
                onChange={(e) => {
                    const value = e.target.value;
                    state.setDirectRequest(isAdmin ? pastedLogID(value) : undefined);
                    setSearchKeyword(value); setCurrentPage(1);
                }}
                placeholder={isAdmin ? t('list.searchPlaceholder') : t('list.searchPlaceholderUser')}
                title={isAdmin ? t('list.searchTitle') : t('list.searchTitleUser')}
                className="h-12 w-full text-ellipsis rounded-lg border border-input bg-background pl-9 pr-12 text-base text-foreground shadow-none placeholder:text-muted-foreground placeholder-shown:pr-3 focus:outline-none focus:ring-1 focus:ring-ring md:h-9 md:pr-8 md:text-sm md:placeholder-shown:pr-3"
            />
            {searchKeyword && (
                <button
                    type="button"
                    onClick={() => { state.setDirectRequest(undefined); setSearchKeyword(''); setCurrentPage(1); }}
                    aria-label={t('list.clearSearch')}
                    className="absolute right-0 top-1/2 grid size-12 -translate-y-1/2 place-items-center rounded-full text-muted-foreground transition-colors hover:text-foreground md:right-1 md:size-6"
                >
                    <X className="size-4 md:size-3" />
                </button>
            )}
        </label>
    );

    const filterSelects = <LogFilterBar state={state} />;

    const renderDateSeverityBlock = ({ showSeverityLabels }: { showSeverityLabels: boolean }) => (
        <div className="flex min-w-0 flex-col gap-2 md:flex-row md:flex-wrap md:items-center">
            <div className="flex min-w-0 items-center gap-2 md:shrink-0">
                <div data-log-date-track className="flex min-w-0 flex-1 items-center gap-1 rounded-lg bg-muted/60 p-1 max-md:min-h-[3.25rem] md:h-8 md:flex-none">
                    {dateRangeShortcuts.map((shortcut) => {
                        const active = activeDateShortcut === shortcut.id;
                        return (
                            <button
                                key={shortcut.id}
                                type="button"
                                aria-pressed={active}
                                onClick={() => applyDateRangeShortcut(shortcut.id)}
                                className={cn(
                                    'inline-flex h-11 flex-1 items-center justify-center rounded-md px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-6 md:min-h-0 md:flex-none md:px-3',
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
                            data-log-calendar-btn
                            title={startDate && endDate ? `${startDate} ~ ${endDate}` : t('list.dateRangeTitle', { days: DATE_RANGE_MAX_DAYS })}
                            aria-label={t('list.dateRangeAria')}
                            className={cn(
                                'size-[3.25rem] shrink-0 rounded-lg border-border bg-background shadow-none md:size-8 dark:bg-card',
                                !activeDateShortcut && startDate ? 'border-foreground/25 bg-foreground/[0.06]' : ''
                            )}
                        >
                            <CalendarIcon className="size-4 md:size-3.5" />
                        </Button>
                    </PopoverTrigger>
                    <PopoverContent align="start" className="w-auto p-0">
                        <Calendar
                            mode="range" numberOfMonths={1} selected={calendarSelected}
                            onSelect={handleCalendarSelect} defaultMonth={calendarSelected?.from ?? todayDate}
                            disabled={(date) => date > todayDate || date < calendarEarliest}
                        />
                        <p className="border-t border-border px-3 py-2 text-[11px] text-muted-foreground">{t('list.dateRangeFoot', { days: DATE_RANGE_MAX_DAYS })}</p>
                    </PopoverContent>
                </Popover>
            </div>
            <div data-log-severity-track className={cn('min-w-0 items-center gap-1 rounded-lg bg-muted/60 p-1',
                showSeverityLabels ? 'grid grid-cols-2' : 'flex max-w-full flex-wrap md:h-8')}>
                {severityFilters.filter((filter) => isAdmin || filter.id !== 'warn').map((filter) => {
                    const active = severityFilter === filter.id;
                    const dotColor = filter.id === 'success' ? 'bg-emerald-500'
                        : filter.id === 'warn' ? 'bg-amber-500'
                        : filter.id === 'error' ? 'bg-destructive' : null;
                    return (
                        <button
                            key={filter.id}
                            type="button"
                            aria-pressed={active}
                            aria-label={badgeCount(filter.id) === undefined
                                ? t(`list.filters.${filter.id}`)
                                : `${t(`list.filters.${filter.id}`)} ${badgeCount(filter.id)}`}
                            onClick={() => { setSeverityFilter(filter.id); setCurrentPage(1); }}
                            className={cn(
                                'inline-flex h-11 min-w-0 flex-1 items-center justify-center gap-1 rounded-md px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-6 md:min-h-0 md:flex-none md:px-3',
                                active
                                    ? 'bg-background text-foreground shadow-sm'
                                    : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                            )}
                        >
                            {dotColor && <span aria-hidden className={cn('size-2 shrink-0 rounded-full', dotColor)} />}
                            <span className={showSeverityLabels ? 'inline' : 'hidden md:inline'}>{t(`list.filters.${filter.id}`)}</span>
                            <span
                                className={cn('text-[11px] tabular-nums', active ? 'text-foreground/75' : 'text-muted-foreground/80')}
                                title={badgeCount(filter.id)?.toLocaleString()}
                            >
                                {badgeCount(filter.id) === undefined ? '—' : formatBadgeCount(badgeCount(filter.id) as number)}
                            </span>
                        </button>
                    );
                })}
            </div>
        </div>
    );

    // 总数 / 加载态 / 实时状态 / 重置：桌面在筛选卡最后一行，手机在筛选弹层里。
    const countStatusBlock = (
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-2">
            {activeTotal !== undefined
                ? <span className="text-xs text-muted-foreground">共 {activeTotal.toLocaleString()} 条{severityFilter !== 'all' ? `（${t(`list.filters.${severityFilter}`)}）` : ''}</span>
                : <span className="text-xs text-muted-foreground">{countsError ? '总数读取失败' : countsPending ? '统计中…' : '总数暂不可用'}</span>}
            <span role="status" aria-live="polite" className="min-w-0 text-xs text-muted-foreground">
                {isLoading ? '加载中…' : isFetching ? '更新中…' : ''}
            </span>
            <AutoRefreshStatus
                mode={autoRefresh.mode} onFirstPage={currentPage === 1} connected={isConnected}
                pauseReason={autoRefresh.pauseReason} frozen={isLiveFrozen}
            />
            {hasActiveFilter && (
                <Button
                    variant="ghost"
                    size="sm"
                    onClick={handleResetFilters}
                    className="h-8 rounded-lg px-2 text-xs"
                >
                    <RotateCcw className="size-4 md:size-3" />
                    <span>{t('list.reset')}</span>
                </Button>
            )}
        </div>
    );

    const activePillsBlock = activePills.length > 0 ? (
        <div className="flex flex-wrap items-center gap-2 border-t border-border/60 pt-2">
            <span className="text-xs text-muted-foreground">{t('list.activeFilters')}</span>
            {activePills.map((pill) => (
                <FilterPill key={pill.key} label={pill.label} clearLabel={t('list.clearFilterAria')} onClear={pill.onClear} />
            ))}
        </div>
    ) : null;

    const desktopPagination = hasPagination ? (
        <div className="flex items-center gap-1 text-xs text-muted-foreground">
            <Button variant="ghost" size="icon" onClick={() => setCurrentPage((p) => Math.max(1, p - 1))}
                disabled={!canGoPrevPage || isLoading} className="h-6 w-6 rounded-md" aria-label="上一页">
                <ChevronLeft className="size-3" />
            </Button>
            <span className="tabular-nums">{totalPages !== undefined ? `第 ${currentPage} / ${totalPages} 页` : `第 ${currentPage} 页`}</span>
            <Button variant="ghost" size="icon" onClick={() => setCurrentPage((p) => totalPages !== undefined ? Math.min(totalPages, p + 1) : p + 1)}
                disabled={!canGoNextPage || isLoading} className="h-6 w-6 rounded-md" aria-label="下一页">
                <ChevronRight className="size-3" />
            </Button>
            <label className="flex items-center gap-1">
                <span>跳至</span>
                <input
                    type="number" min={1} max={totalPages}
                    disabled={totalPages === undefined} value={pageJumpInput}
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
                    className="h-6 w-10 rounded-md border border-input bg-background px-2 text-center text-xs text-foreground [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                />
                <span>页</span>
            </label>
        </div>
    ) : null;

    const desktopActions = (
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
            <Button
                type="button" variant="ghost" size="sm"
                data-log-more-toggle
                aria-expanded={desktopMoreOpen}
                aria-label={desktopMoreOpen ? t('list.filtersToggleAriaOn') : t('list.filtersToggleAriaOff')}
                onClick={() => setDesktopMoreOpen((open) => !open)}
                className={cn(
                    'h-8 shrink-0 gap-1 rounded-lg border px-3 text-xs font-medium shadow-none',
                    desktopMoreOpen || advancedFilterCount > 0
                        ? 'border-primary/40 bg-primary/10 text-primary hover:bg-primary/15 hover:text-primary'
                        : 'border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card'
                )}
            >
                <SlidersHorizontal className="size-3.5" />
                <span>{desktopMoreOpen ? t('list.lessFilters') : t('list.moreFilters')}</span>
                {advancedFilterCount > 0 && (
                    <span className="grid size-4 place-items-center rounded-full bg-primary text-[10px] font-semibold leading-none text-primary-foreground tabular-nums">
                        {advancedFilterCount}
                    </span>
                )}
                <ChevronDown className={cn('size-3.5 transition-transform', desktopMoreOpen && 'rotate-180')} />
            </Button>
            <Button variant="ghost" size="icon" onClick={() => setSensitiveVisible(!sensitiveVisible)}
                title={sensitiveLabel} aria-label={sensitiveLabel}
                className="h-8 w-8 rounded-lg border border-border bg-background text-muted-foreground shadow-none hover:text-foreground dark:bg-card">
                {sensitiveVisible ? <Eye className="size-4" /> : <EyeOff className="size-4" />}
            </Button>
            <Button variant="ghost" size="icon" onClick={toggleExport} title={exportLabel} aria-label={exportLabel}
                className="relative h-8 w-8 rounded-lg border border-border bg-background text-muted-foreground shadow-none hover:text-foreground dark:bg-card">
                {exportLogs.isPending ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
                {exportLogs.isPending && (
                    <span className="pointer-events-none absolute -bottom-4 right-0 whitespace-nowrap text-[10px] tabular-nums text-muted-foreground">
                        {formatBytes(exportBytes ?? 0)}
                    </span>
                )}
            </Button>
            <AutoRefreshControl mode={autoRefresh.mode} onChange={(next) => { autoRefresh.setMode(next); setCurrentPage(1); }}
                connected={isConnected} errored={!!streamError} paused={autoRefresh.pauseReason !== null} />
        </div>
    );

    return (
        // Bottom clearance + mobile pagination live inside VirtualizedGrid; PageWrapper wraps every child in motion.div (top shrink-0, last shell flex-1).
            <PageWrapper className="box-border flex h-full min-h-0 flex-col gap-2 overflow-hidden [&>*]:min-h-0 [&>*]:shrink-0 [&>*:last-child]:flex [&>*:last-child]:min-h-0 [&>*:last-child]:flex-1 [&>*:last-child]:flex-col">
            {logPanelSwitcher}
            {persistenceOff && (
                <div className="flex flex-none flex-col gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm md:flex-row md:items-center md:justify-between">
                    <div className="flex items-start gap-2 text-amber-700 dark:text-amber-300">
                        <AlertTriangle className="mt-1 size-4 shrink-0" />
                        <span>
                            <b className="font-semibold">未保存历史日志。</b>只显示最近约 100 条，重启后清空。
                        </span>
                    </div>
                    <Button
                        variant="outline"
                        size="sm"
                        onClick={handleEnablePersistence}
                        disabled={setSetting.isPending}
                        className="shrink-0 rounded-lg border-amber-500/50 text-amber-700 hover:bg-amber-500/10 dark:text-amber-300"
                    >
                        {setSetting.isPending ? '开启中…' : '保存历史日志'}
                    </Button>
                </div>
            )}
            {/* 手机：单行 48px（搜索 + 筛选 + 实时）；桌面：原筛选卡。两者放同一个父块里——
                PageWrapper 给每个直属子项包 motion.div 并加 gap，拆成两个时隐藏那侧仍占一份 gap。 */}
            <div className="flex min-w-0 flex-none flex-col gap-2">
            <div className="flex min-w-0 items-center gap-2 md:hidden">
                {searchField}
                {/* 48px 单行里只放得下图标：状态词走 title（长按/悬停可见），动作词走 aria-label，两边文案都走 log.list。 */}
                <button
                    type="button"
                    onClick={() => setMobileFiltersOpen((open) => !open)}
                    aria-expanded={mobileFiltersOpen}
                    aria-label={mobileFiltersOpen ? t('list.filtersToggleAriaOn') : t('list.filtersToggleAriaOff')}
                    title={mobileFiltersOpen ? t('list.filtersToggleOn') : t('list.filtersToggleOff')}
                    className={cn(
                        'relative grid size-12 shrink-0 place-items-center rounded-lg border transition-colors',
                        mobileFiltersOpen || hasActiveFilter
                            ? 'border-primary/40 bg-primary/10 text-primary'
                            : 'border-input bg-background text-muted-foreground'
                    )}
                >
                    <SlidersHorizontal className="size-4" />
                    {!mobileFiltersOpen && activePills.length > 0 && (
                        <span className="absolute -right-1 -top-1 grid size-5 place-items-center rounded-full bg-primary text-[10px] font-medium leading-none text-primary-foreground tabular-nums">
                            {activePills.length}
                        </span>
                    )}
                </button>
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
            {/* 桌面（md=768px 起）：参考 New API 渐进披露——上下两行共用同一套 4 列等宽网格（普通用户 3 列），低频项在文档流内对齐展开，控制条统一 32px 齐平。 */}
            <div className="@container/logbar hidden min-w-0 flex-none flex-col gap-2 rounded-2xl border border-border bg-card p-3 shadow-sm md:flex">
                <div data-log-filters className={cn('grid min-w-0 items-center gap-2',
                    isAdmin ? 'grid-cols-2 @min-[48rem]/logbar:grid-cols-4' : 'grid-cols-1 @min-[40rem]/logbar:grid-cols-3',
                )}>
                    <div className={cn('flex min-w-0', !isAdmin && '@min-[40rem]/logbar:col-span-2')}>
                        {searchField}
                    </div>
                    <LogFilterBar state={state} group="primary" />
                </div>
                {desktopMoreOpen && (
                    <div data-log-more-filters className={cn('grid min-w-0 items-center gap-2',
                        isAdmin ? 'grid-cols-2 @min-[48rem]/logbar:grid-cols-4' : 'grid-cols-1 @min-[40rem]/logbar:grid-cols-3',
                    )}>
                        <LogFilterBar state={state} group="advanced" />
                    </div>
                )}
                <div data-log-toolbar className="flex min-w-0 flex-wrap items-center justify-between gap-2">
                    {renderDateSeverityBlock({ showSeverityLabels: false })}
                    <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
                        {countStatusBlock}
                        {desktopPagination}
                        {desktopActions}
                    </div>
                </div>
                {activePillsBlock}
            </div>
            {isAdmin && state.directRequest && <ExactRequest key={state.directRequest} id={state.directRequest}
                freeze={state.freezeLiveInsert} onDismiss={() => state.setDirectRequest(undefined)} />}
            </div>
            {(isQueryError || countsError) && (
                <div role="alert" className="flex flex-none flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/40 bg-destructive/5 px-4 py-2 text-sm">
                    <span>{isQueryError
                        ? logs.length > 0 ? '更新失败，仍显示上次的记录。' : '日志加载失败，请重试。'
                        : '总数读取失败，仍可查看列表。'}</span>
                    <Button variant="outline" size="sm" onClick={handleRefresh} disabled={isFetching}>
                        <RefreshCw className={cn('size-3.5', isFetching && 'animate-spin')} />
                        重试
                    </Button>
                </div>
            )}
            {/* 手机端给列表一个下限：正常竖屏不生效，只在极矮视口（横屏/小屏 + 提示条）时兜住，避免虚拟列表被压成 0 高。 */}
            <div ref={listShellRef} tabIndex={-1} className="relative min-h-0 flex-1 outline-none max-md:min-h-[9rem]" aria-busy={isFetching}>
                {/* 页面级单例详情弹窗：内容由快照驱动，不跟随行被虚拟回收/新日志重排而卸载；portal 到 body。
                    必须留在列表壳内，否则 PageWrapper 的 motion.div + gap-2 会让列表下跳。 */}
                {detailSnapshot && (
                    <LogCard
                        log={detailSnapshot} detailOnly detailOpen={detailDialogOpen}
                        onDetailOpenChange={onDetailOpenChange} onNavigate={navigateDetail}
                        canNavigatePrev={detailCanPrev} canNavigateNext={detailCanNext}
                    />
                )}
                {/* 手机筛选弹层：按 D-UI-05 居中三段式卡片弹窗（左对齐标题 + 分组留白 + 左重置/右确定固定页脚）。 */}
                <Dialog open={mobileFiltersOpen} onOpenChange={setMobileFiltersOpen}>
                    <DialogContent
                        className={cn(
                            'gap-0 bg-card p-0 sm:p-0 max-md:flex max-md:max-h-[calc(100dvh-2rem)] max-md:w-[calc(100vw-2rem)] max-md:max-w-[calc(100vw-2rem)] max-md:flex-col max-md:overflow-hidden max-md:rounded-2xl',
                            '[&_[data-slot=dialog-close]]:size-11'
                        )}
                    >
                        <DialogHeader className="shrink-0 flex-row items-baseline justify-between gap-2 border-b border-border/60 px-4 py-3 pr-14 text-left sm:text-left">
                            <DialogTitle className="text-base font-semibold">{filtersSheetTitle}</DialogTitle>
                            <span className="text-xs text-muted-foreground tabular-nums">
                                {activeTotal !== undefined
                                    ? `共 ${activeTotal.toLocaleString()} 条`
                                    : countsError ? '总数读取失败' : countsPending ? '统计中…' : ''}
                            </span>
                        </DialogHeader>
                        <div className="flex min-h-0 min-w-0 flex-auto flex-col gap-4 overflow-y-auto overscroll-y-contain px-4 py-3 [&>*]:shrink-0">
                            <div className="flex min-w-0 flex-col gap-2">
                                <span className="text-xs font-medium text-muted-foreground">{t('list.sectionTimeStatus')}</span>
                                {renderDateSeverityBlock({ showSeverityLabels: true })}
                            </div>
                            <div className="flex min-w-0 flex-col gap-2">
                                <span className="text-xs font-medium text-muted-foreground">{t('list.sectionDimensions')}</span>
                                {filterSelects}
                                {activePillsBlock}
                            </div>
                            <div data-log-mobile-utils className="grid grid-cols-2 gap-2 border-t border-border/60 pt-3">
                                <Button
                                    type="button" variant="ghost" onClick={toggleExport}
                                    className="h-11 w-full gap-2 rounded-lg border border-border/60 bg-muted/40 px-3 text-xs font-normal text-muted-foreground shadow-none hover:bg-muted hover:text-foreground"
                                >
                                    {exportLogs.isPending ? <Loader2 className="size-3.5 animate-spin" /> : <Download className="size-3.5" />}
                                    <span className="truncate">{exportLabel}</span>
                                    {exportLogs.isPending && <span className="text-[10px] tabular-nums">{formatBytes(exportBytes ?? 0)}</span>}
                                </Button>
                                <Button
                                    type="button" variant="ghost" onClick={() => setSensitiveVisible(!sensitiveVisible)}
                                    aria-pressed={sensitiveVisible}
                                    className="h-11 w-full gap-2 rounded-lg border border-border/60 bg-muted/40 px-3 text-xs font-normal text-muted-foreground shadow-none hover:bg-muted hover:text-foreground"
                                >
                                    {sensitiveVisible ? <Eye className="size-3.5" /> : <EyeOff className="size-3.5" />}
                                    <span className="truncate">{sensitiveLabel}</span>
                                </Button>
                            </div>
                        </div>
                        <DialogFooter className="grid shrink-0 grid-cols-2 items-center gap-2 border-t border-border/60 bg-card px-4 py-3 sm:grid sm:grid-cols-2">
                            <Button
                                type="button" variant="outline" onClick={handleResetFilters} disabled={!hasActiveFilter}
                                className="h-11 w-full gap-1 rounded-lg px-4 text-sm font-medium shadow-none"
                            >
                                <RotateCcw className="size-3.5" />
                                <span>{t('list.reset')}</span>
                            </Button>
                            <Button
                                type="button" onClick={() => setMobileFiltersOpen(false)}
                                className="h-11 w-full rounded-lg text-sm font-medium shadow-none"
                            >
                                {t('list.confirmFilters')}
                            </Button>
                        </DialogFooter>
                    </DialogContent>
                </Dialog>
                {/* 暂停（往下翻/选字）或详情冻结闩还在 → 都要能看到「N 条新日志」这个恢复入口。 */}
                <PendingLogsPill
                    count={pendingLogCount} overflowed={pendingOverflow} busy={isResumingLive}
                    visible={isLiveMode && currentPage === 1 && (autoRefresh.pauseReason === 'scrolled' || autoRefresh.pauseReason === 'selecting' || isLiveFrozen)}
                    onClick={showPendingLogs}
                />
                <TooltipProvider>
                <VirtualizedGrid
                    scrollerRef={listScrollerRef} getItemClassName={getLogRowClassName}
                    items={filteredLogs} layout="list" columns={{ default: 1 }}
                    estimateItemHeight={80} overscan={8} getItemKey={getLogRowKey}
                    renderItem={renderLogCard} footer={footer}
                    onReachEnd={handleReachEnd} reachEndEnabled={canLoadMore} reachEndOffset={2}
                />
                </TooltipProvider>
            </div>
        </PageWrapper>
    );
}
