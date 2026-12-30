'use client';

import { formatBytes } from '@/lib/log-export';
import { AutoRefreshControl, PendingLogsPill } from './AutoRefreshControl';
import { LogCard } from './Item';
import { AlertTriangle, Calendar as CalendarIcon, ChevronDown, ChevronLeft, ChevronRight, Download, Eye, EyeOff, Loader2, RefreshCw, RotateCcw, Search, SlidersHorizontal, X } from 'lucide-react';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Calendar } from '@/components/ui/calendar';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { cn } from '@/lib/utils';
import { TooltipProvider } from '@/components/animate-ui/components/animate/tooltip';
import { formatBadgeCount, severityFilters, dateRangeShortcuts, DATE_RANGE_MAX_DAYS, FilterPill } from './log-page-model';
import { LogFilterBar } from './log-filter-bar';
import { MoreFiltersLabel } from './item/reader-copy';
import { ExactRequest } from './ExactRequest';
import { pastedLogID } from './request-number';

import type { useLogPageState } from './use-log-page-state';
import type { useLogPageControls } from './use-log-page-controls';
type LogPageState = ReturnType<typeof useLogPageState> & ReturnType<typeof useLogPageControls>;

/** 请求日志页：手机保留分类与搜索/筛选/实时两行，其余控件进弹层；桌面按可用宽度收纳日期和状态。
 * 手机分页由 use-log-page-controls 的 footer 放在虚拟列表内、dock 占位之前。 */
export function renderLogRequestPage(state: LogPageState, logPanelSwitcher: React.ReactNode) {
    const { t, isAdmin, listScrollerRef, detailSnapshot, detailDialogOpen, listShellRef, autoRefresh, startDate, endDate, severityFilter, setSeverityFilter, searchKeyword, setSearchKeyword, mobileFiltersOpen, setMobileFiltersOpen, isLiveMode, currentPage, setCurrentPage, pageJumpInput, setPageJumpInput, sensitiveVisible, setSensitiveVisible, exportLogs, exportBytes, exportAbortRef, setSetting, persistenceOff, handleEnablePersistence, countsError, countsPending, activeTotal, totalPages, canGoPrevPage, canGoNextPage, hasPagination, logs, isLoading, isFetching, isQueryError, isConnected, streamError, pendingLogCount, pendingOverflow, isLiveFrozen, isResumingLive, applyDateRangeShortcut, handleResetFilters, hasActiveFilter, activePills, activeDateShortcut, calendarSelected, todayDate, calendarEarliest, handleCalendarSelect, badgeCount, filteredLogs, canLoadMore, handleReachEnd, handleRefresh, handleExport, navigateDetail, detailCanPrev, detailCanNext, onDetailOpenChange, renderLogCard, getLogRowClassName, showPendingLogs, getLogRowKey, footer } = state;
    // 导出中点一下 = 取消，而不是再发一次请求。
    const toggleExport = () => {
        if (exportLogs.isPending) {
            exportAbortRef.current?.abort();
            return;
        }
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
                className="h-12 w-full rounded-lg border border-input bg-background pl-9 pr-12 text-base text-foreground placeholder:text-muted-foreground focus:outline-none focus:ring-1 focus:ring-ring md:h-9 md:pr-8 md:text-sm md:placeholder-shown:pr-2"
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
    const moreCount = activePills.filter(({ key }) => ['ep', 'prov', 'source', 'mismatch'].includes(key)).length;
    const liveControl = (
        <AutoRefreshControl mode={autoRefresh.mode} connected={isConnected} errored={!!streamError}
            paused={autoRefresh.pauseReason !== null || !!isLiveFrozen} pauseReason={autoRefresh.pauseReason}
            onFirstPage={currentPage === 1} onChange={(next) => { autoRefresh.setMode(next); setCurrentPage(1); }} />
    );
    const shortcuts = (
        <div className="grid min-w-0 flex-1 grid-cols-2 items-center gap-1 rounded-lg bg-muted/60 p-1 md:flex md:flex-none">
            {dateRangeShortcuts.map((shortcut) => {
                const active = activeDateShortcut === shortcut.id;
                return (
                    <button key={shortcut.id} type="button" aria-pressed={active}
                        onClick={() => applyDateRangeShortcut(shortcut.id)}
                        className={cn(
                            'inline-flex min-h-11 items-center justify-center rounded-lg px-2 text-xs font-medium transition-colors md:min-h-7 md:whitespace-nowrap',
                            active ? 'bg-background text-foreground shadow-sm' : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                        )}>
                        {t(`list.dateRanges.${shortcut.id}`)}
                    </button>
                );
            })}
        </div>
    );
    const renderDateSeverityBlock = ({ showSeverityLabels }: { showSeverityLabels: boolean }) => (
        <div className="flex min-w-0 flex-col gap-2 md:flex-row md:flex-wrap md:items-center">
            <div className="flex min-w-0 items-center gap-2 md:shrink-0">
                <div className={showSeverityLabels ? 'flex min-w-0 flex-1' : 'hidden @min-[65rem]/logbar:flex'}>{shortcuts}</div>
                <Popover>
                    <PopoverTrigger asChild>
                        <Button
                            variant="outline"
                            size="icon"
                            title={startDate && endDate ? `${startDate} ~ ${endDate}` : t('list.dateRangeTitle', { days: DATE_RANGE_MAX_DAYS })}
                            aria-label={t('list.dateRangeAria')}
                            className={cn(
                                'h-11 w-11 shrink-0 rounded-lg md:h-8 md:w-auto md:px-2',
                                !activeDateShortcut && startDate ? 'border-foreground/25 bg-foreground/[0.06]' : ''
                            )}
                        >
                            <CalendarIcon className="size-4 md:size-3.5" />
                            {activeDateShortcut && <span className="hidden text-xs @min-[36rem]/logbar:inline @min-[65rem]/logbar:hidden">{t(`list.dateRanges.${activeDateShortcut}`)}</span>}
                        </Button>
                    </PopoverTrigger>
                    <PopoverContent align="start" className="max-h-[var(--radix-popover-content-available-height)] w-auto max-w-[calc(100vw-0.5rem)] overflow-auto p-0">
                        {!showSeverityLabels && <div className="flex justify-center px-2 pt-2">{shortcuts}</div>}
                        <Calendar
                            className="max-md:[--cell-size:2.75rem] max-md:px-0"
                            mode="range" numberOfMonths={1} selected={calendarSelected}
                            onSelect={handleCalendarSelect} defaultMonth={calendarSelected?.from ?? todayDate}
                            disabled={(date) => date > todayDate || date < calendarEarliest}
                        />
                        <p className="border-t border-border px-3 py-2 text-[11px] text-muted-foreground">{t('list.dateRangeFoot', { days: DATE_RANGE_MAX_DAYS })}</p>
                    </PopoverContent>
                </Popover>
            </div>
            {showSeverityLabels ? renderSeverity(true) : <>
                <div className="hidden @min-[55rem]/logbar:flex">{renderSeverity(false)}</div>
                <div className="@min-[55rem]/logbar:hidden">
                    <Popover>
                        <PopoverTrigger asChild>
                            <Button variant="outline" size="sm" className="gap-2 rounded-lg text-xs">
                                {t(`list.filters.${severityFilter}`)}
                                <span className="tabular-nums @min-[36rem]/logbar:hidden">{activeTotal === undefined ? '—' : activeTotal.toLocaleString()}</span>
                                <ChevronDown className="size-3.5 text-muted-foreground" />
                            </Button>
                        </PopoverTrigger>
                        <PopoverContent align="start" className="w-72 p-2">{renderSeverity(true)}</PopoverContent>
                    </Popover>
                </div>
            </>}
        </div>
    );
    function renderSeverity(expanded: boolean) {
        return <div className={cn('min-w-0 items-center gap-1 rounded-lg bg-muted/60 p-1',
                expanded ? 'grid grid-cols-2' : 'flex max-w-full flex-wrap')}>
                {severityFilters.filter((filter) => isAdmin || filter.id !== 'warn').map((filter) => {
                    const Icon = filter.icon;
                    const active = severityFilter === filter.id;
                    return (
                        <button
                            key={filter.id}
                            type="button"
                            aria-pressed={active}
                            aria-label={badgeCount(filter.id) === undefined
                                ? t(`list.filters.${filter.id}`)
                                : `${t(`list.filters.${filter.id}`)} ${badgeCount(filter.id)}`}
                            onClick={() => {
                                setSeverityFilter(filter.id);
                                setCurrentPage(1);
                            }}
                            className={cn(
                                'inline-flex h-11 min-w-0 flex-1 items-center justify-center gap-2 rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-7 md:flex-none md:gap-1 md:px-2',
                                active
                                    ? 'bg-background text-foreground shadow-sm'
                                    : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                            )}
                        >
                            <Icon className={cn('size-4 shrink-0 md:size-3.5', !expanded && 'hidden @min-[71rem]/logbar:block', filter.className)} />
                            <span>{t(`list.filters.${filter.id}`)}</span>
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
            </div>;
    }

    // 更新只替换固定图标位，不把分页或控制组挤到下一行。
    const countStatusBlock = (
        <div className="flex min-w-0 items-center gap-1 whitespace-nowrap tabular-nums">
            {activeTotal !== undefined
                ? <span className="text-xs text-muted-foreground @max-[36rem]/logbar:hidden">共 {activeTotal.toLocaleString()} 条</span>
                : <span className="text-xs text-muted-foreground">{countsError ? '总数读取失败' : countsPending ? '统计中…' : '总数暂不可用'}</span>}
            <span role="status" aria-live="polite" className="size-3.5 text-muted-foreground">
                {(isLoading || isFetching) && <Loader2 className="size-3.5 animate-spin" />}
                <span className="sr-only">{isLoading ? '加载中…' : isFetching ? '更新中…' : ''}</span>
            </span>
        </div>
    );

    const activePillsBlock = hasActiveFilter ? (
        <div className="flex min-w-0 flex-wrap items-center gap-2" aria-label={t('list.activeFilters')}>
            <Button variant="ghost" size="sm" onClick={handleResetFilters} className="h-11 rounded-lg px-2 text-xs md:h-8">
                <RotateCcw className="size-4 md:size-3" />{t('list.reset')}
            </Button>
            {activePills.map((pill) => (
                <FilterPill key={pill.key} label={pill.label} clearLabel={t('list.clearFilterAria')} onClear={pill.onClear} />
            ))}
        </div>
    ) : null;

    // 桌面分页（手机分页在列表底部 footer 里，见 use-log-page-controls）。
    // 总数不可用时 hasPagination/canGoNextPage 由「上一页状态 + 本页是否满页」兜底，
    // 因此这里不再用 totalPages 决定分页块是否出现、下一页是否可点。
    const desktopPagination = hasPagination ? (
        <div className="flex items-center gap-1 text-xs text-muted-foreground">
            <Button
                variant="ghost"
                size="icon"
                onClick={() => setCurrentPage((p) => Math.max(1, p - 1))}
                disabled={!canGoPrevPage || isLoading}
                className="h-6 w-6 rounded-md"
                aria-label="上一页"
            >
                <ChevronLeft className="size-3" />
            </Button>
            <label className="flex items-center gap-1 whitespace-nowrap tabular-nums">
                <span className="sr-only">{`第 ${currentPage} 页，跳至`}</span>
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
                    className="h-7 w-12 rounded-md border border-input bg-background px-1 text-center text-xs text-foreground placeholder:text-foreground [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                />
                {totalPages !== undefined && <span>/ {totalPages}</span>}
            </label>
            <Button variant="ghost" size="icon" aria-label="下一页" className="h-6 w-6 rounded-md"
                onClick={() => setCurrentPage((p) => totalPages !== undefined ? Math.min(totalPages, p + 1) : p + 1)}
                disabled={!canGoNextPage || isLoading}>
                <ChevronRight className="size-3" />
            </Button>
        </div>
    ) : null;

    // 眼睛 / 下载 / 实时：桌面在筛选卡右侧，手机是筛选弹层里的两个整行按钮 + 顶部 48px 行的实时开关。
    const desktopActions = (
        <div className="flex shrink-0 flex-nowrap items-center gap-1">
            <Button
                variant="ghost"
                size="icon"
                onClick={() => setSensitiveVisible(!sensitiveVisible)}
                title={sensitiveLabel}
                aria-label={sensitiveLabel}
                className="h-8 w-8 rounded-lg border border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card"
            >
                {sensitiveVisible ? <Eye className="size-4" /> : <EyeOff className="size-4" />}
            </Button>
            <Button
                variant="ghost"
                size="icon"
                onClick={toggleExport}
                title={exportLabel}
                aria-label={exportLabel}
                className="relative h-8 w-8 rounded-lg border border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card"
            >
                {exportLogs.isPending ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
                {exportLogs.isPending && (
                    <span className="pointer-events-none absolute bottom-full right-0 whitespace-nowrap rounded bg-popover px-1 text-[10px] tabular-nums text-muted-foreground shadow-sm">
                        {formatBytes(exportBytes ?? 0)}
                    </span>
                )}
            </Button>
            {liveControl}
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
            {/* 手机：单行 48px（搜索 + 筛选 + 实时）。两种布局放同一个父块里——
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
                    {!mobileFiltersOpen && hasActiveFilter && <span className="absolute right-2 top-2 size-2 rounded-full bg-primary" />}
                </button>
                {liveControl}
            </div>
            {/* 侧栏以外的实际宽度决定日期/状态组密度，低频筛选不占常驻行。 */}
            <div className="@container/logbar hidden min-w-0 flex-none flex-col gap-3 rounded-2xl border border-border bg-card px-4 py-3 md:flex">
                <div data-log-filters className={cn('grid min-w-0 items-center gap-2', isAdmin
                    ? 'grid-cols-[minmax(0,1.8fr)_repeat(3,minmax(0,1fr))_auto] @min-[50rem]/logbar:grid-cols-[minmax(0,2.5fr)_1fr_1fr_1.35fr_auto]'
                    : 'grid-cols-[minmax(0,2fr)_minmax(0,1fr)_auto]')}>
                    {searchField}
                    <LogFilterBar state={state} group="primary" />
                    <Popover>
                        <PopoverTrigger asChild>
                            <Button variant={moreCount ? 'secondary' : 'outline'} title={filtersSheetTitle}
                                className="h-9 gap-2 rounded-xl px-3">
                                <SlidersHorizontal className="size-4" />
                                <span className="sr-only @min-[40rem]/logbar:not-sr-only"><MoreFiltersLabel /></span>
                                {moreCount > 0 && <span className="text-xs tabular-nums text-primary">{moreCount}</span>}
                            </Button>
                        </PopoverTrigger>
                        <PopoverContent align="end" className="w-[26rem] max-w-[calc(100vw-2rem)] rounded-2xl p-4">
                            <LogFilterBar state={state} group="more" />
                        </PopoverContent>
                    </Popover>
                </div>
                <div data-log-controls className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
                    {renderDateSeverityBlock({ showSeverityLabels: false })}
                    <div className="ml-auto flex min-w-0 flex-wrap items-center justify-end gap-2 @min-[55rem]/logbar:gap-4">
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
                {/* 手机筛选弹层：门户到 body，放在列表壳里只为不撑出 PageWrapper 间距；只收条件/导出/敏感开关/生效筛选/总数。 */}
                <Dialog open={mobileFiltersOpen} onOpenChange={setMobileFiltersOpen}>
                    <DialogContent
                        className={cn(
                            'max-md:top-auto max-md:bottom-0 max-md:flex max-md:max-h-[calc(100dvh-2rem)] max-md:w-full max-md:max-w-full max-md:flex-col max-md:overflow-hidden',
                            'max-md:translate-y-0 max-md:rounded-b-none max-md:rounded-t-2xl',
                            'max-md:pb-[max(1rem,env(safe-area-inset-bottom))]',
                            '[&_[data-slot=dialog-close]]:size-11'
                        )}
                    >
                        <DialogHeader className="shrink-0">
                            <DialogTitle className="text-base">{filtersSheetTitle}</DialogTitle>
                        </DialogHeader>
                        <div className="flex min-h-0 min-w-0 flex-auto flex-col gap-3 overflow-y-auto overscroll-y-contain [&>*]:shrink-0">
                            {filterSelects}
                            {renderDateSeverityBlock({ showSeverityLabels: true })}
                            {countStatusBlock}
                            {activePillsBlock}
                            {/* 导出 + 敏感信息开关：手机端从工具栏搬进弹层（两个 48px 整行按钮）。 */}
                            <Button
                                variant="outline" onClick={toggleExport} className="h-12 gap-2 rounded-lg text-xs"
                            >
                                {exportLogs.isPending ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
                                <span>{exportLabel}</span>
                                {exportLogs.isPending && <span className="text-[10px] tabular-nums">{formatBytes(exportBytes ?? 0)}</span>}
                            </Button>
                            <Button
                                variant="outline" onClick={() => setSensitiveVisible(!sensitiveVisible)}
                                aria-pressed={sensitiveVisible} className="h-12 gap-2 rounded-lg text-xs"
                            >
                                {sensitiveVisible ? <Eye className="size-4" /> : <EyeOff className="size-4" />}
                                <span>{sensitiveLabel}</span>
                            </Button>
                        </div>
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
