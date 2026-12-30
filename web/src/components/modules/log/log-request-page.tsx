'use client';

import { formatBytes } from '@/lib/log-export';
import { AutoRefreshControl, AutoRefreshStatus, PendingLogsPill } from './AutoRefreshControl';
import { LogCard } from './Item';
import { AlertTriangle, Calendar as CalendarIcon, ChevronLeft, ChevronRight, Download, Eye, EyeOff, Loader2, RefreshCw, RotateCcw, Search, SlidersHorizontal, X } from 'lucide-react';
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
import { ExactRequest } from './ExactRequest';
import { pastedLogID } from './request-number';

import type { useLogPageState } from './use-log-page-state';
import type { useLogPageControls } from './use-log-page-controls';
type LogPageState = ReturnType<typeof useLogPageState> & ReturnType<typeof useLogPageControls>;

/** 请求日志页：手机保留分类与搜索/筛选/实时两行，其余控件进弹层；桌面保持密排筛选卡。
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

    // 端点 / 厂商 / 模型 /（管理员）回显：控件本体在 LogFilterBar（UI13 抽出）。
    // 同一个元素两处摆放——手机筛选弹层（2 列网格）与桌面筛选卡（md:contents 落进筛选行）。
    const filterSelects = <LogFilterBar state={state} />;

    // 日期快捷 + 日历 | 状态计数。
    // 同一个元素两处用：桌面筛选行（状态文字常显）与手机筛选弹层（状态文字也显）。
    // 两者都需要可读名：只靠图标的按钮一律带 aria-label（含计数）。
    const renderDateSeverityBlock = ({ showSeverityLabels }: { showSeverityLabels: boolean }) => (
        <div className="flex min-w-0 flex-col gap-2 md:flex-row md:flex-wrap md:items-center">
            <div className="flex min-w-0 items-center gap-2 md:shrink-0">
                <div className="flex min-w-0 flex-1 items-center gap-1 rounded-lg bg-muted/60 p-1 md:flex-none">
                    {dateRangeShortcuts.map((shortcut) => {
                        const active = activeDateShortcut === shortcut.id;
                        return (
                            <button
                                key={shortcut.id}
                                type="button"
                                aria-pressed={active}
                                onClick={() => applyDateRangeShortcut(shortcut.id)}
                                className={cn(
                                    'inline-flex h-11 flex-1 items-center justify-center rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-8 md:flex-none md:px-3',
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
                                'h-11 w-11 shrink-0 rounded-lg md:h-8 md:w-8',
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
            <div className={cn('min-w-0 items-center gap-1 rounded-lg bg-muted/60 p-1',
                showSeverityLabels ? 'grid grid-cols-2' : 'flex max-w-full flex-wrap')}>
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
                                'inline-flex h-11 min-w-0 flex-1 items-center justify-center gap-2 rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-8 md:flex-none md:px-2',
                                active
                                    ? 'bg-background text-foreground shadow-sm'
                                    : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                            )}
                        >
                            <Icon className={cn('size-4 shrink-0 md:size-3.5', filter.className)} />
                            {/* 手机顶部两行内不摆状态文字（宽度不够），但 aria-label 保住可读名；
                                手机筛选弹层里换成 showSeverityLabels=true，文字直接显示。 */}
                            <span className={showSeverityLabels ? 'inline' : 'hidden md:inline'}>{t(`list.filters.${filter.id}`)}</span>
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
            <span className="tabular-nums">{totalPages !== undefined ? `第 ${currentPage} / ${totalPages} 页` : `第 ${currentPage} 页`}</span>
            <Button
                variant="ghost"
                size="icon"
                onClick={() => setCurrentPage((p) => totalPages !== undefined ? Math.min(totalPages, p + 1) : p + 1)}
                disabled={!canGoNextPage || isLoading}
                className="h-6 w-6 rounded-md"
                aria-label="下一页"
            >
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

    // 眼睛 / 下载 / 实时：桌面在筛选卡右侧，手机是筛选弹层里的两个整行按钮 + 顶部 48px 行的实时开关。
    const desktopActions = (
        <div className="ml-auto flex shrink-0 flex-nowrap items-center gap-2 @min-[45rem]/logbar:col-start-3">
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
                    {!mobileFiltersOpen && hasActiveFilter && <span className="absolute right-2 top-2 size-2 rounded-full bg-primary" />}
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
            {/* 桌面（md=768px 起，跟 shell 侧边栏同断点）筛选卡；<768 一律走上面那行 48px + 筛选弹层（否则侧边栏一出现搜索框就被五列固定宽度挤成 0）。 */}
            <div className="@container/logbar hidden min-w-0 flex-none flex-col gap-2 rounded-2xl border border-border bg-card p-4 shadow-sm md:flex">
                {/* 按侧栏以外的实际空间排版：管理员 1+7 项，中屏各 4 项；普通用户只有 1+4 项。 */}
                <div data-log-filters className={cn('grid min-w-0 items-center gap-2',
                    isAdmin
                        ? 'grid-cols-[1.45fr_1fr_1.25fr_1fr] @min-[60rem]/logbar:grid-cols-[minmax(14rem,2.5fr)_1fr_1.25fr_repeat(5,minmax(0,1fr))]'
                        : 'grid-cols-4 @min-[40rem]/logbar:grid-cols-[2fr_repeat(4,minmax(0,1fr))]',
                )}>
                    <div className={cn('flex min-w-0', !isAdmin && 'col-span-full @min-[40rem]/logbar:col-span-1')}>
                        {searchField}
                    </div>
                    {filterSelects}
                </div>
                {/* 日期和状态按组换行，避免两组互相挤压。 */}
                {renderDateSeverityBlock({ showSeverityLabels: false })}
                {/* 宽屏中间分页；窄屏按内容换行。 */}
                <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 @min-[45rem]/logbar:grid @min-[45rem]/logbar:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)]">
                    {countStatusBlock}
                    {desktopPagination}
                    {desktopActions}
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
