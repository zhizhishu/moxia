'use client';


import { formatBytes } from '@/lib/log-export';
import { AutoRefreshControl, AutoRefreshStatus, PendingLogsPill } from './AutoRefreshControl';
import { LogCard } from './Item';
// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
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
import { formatBadgeCount, severityFilters, endpointFilters, providerFilters, dateRangeShortcuts, DATE_RANGE_MAX_DAYS, FilterPill } from './log-page-model';

import type { useLogPageState } from './use-log-page-state';
import type { useLogPageControls } from './use-log-page-controls';
type LogPageState = ReturnType<typeof useLogPageState> & ReturnType<typeof useLogPageControls>;

/** 请求日志页：手机保留分类与搜索/筛选/实时两行，其余控件进弹层；桌面保持密排筛选卡。
 * 手机分页由 use-log-page-controls 的 footer 放在虚拟列表内、dock 占位之前。 */
export function renderLogRequestPage(state: LogPageState, logPanelSwitcher: React.ReactNode) {
    const { t, isAdmin, listScrollerRef, detailSnapshot, detailDialogOpen, listShellRef, autoRefresh, selectedEndpoint, selectedProvider, selectedModel, startDate, endDate, severityFilter, setSeverityFilter, mismatchFilter, setMismatchFilter, searchKeyword, setSearchKeyword, mobileFiltersOpen, setMobileFiltersOpen, isLiveMode, currentPage, setCurrentPage, pageJumpInput, setPageJumpInput, sensitiveVisible, setSensitiveVisible, exportLogs, exportBytes, exportAbortRef, setSetting, persistenceOff, handleEnablePersistence, countsError, activeTotal, totalPages, logs, isLoading, isFetching, isQueryError, isConnected, streamError, pendingLogCount, pendingOverflow, isLiveFrozen, isResumingLive, availableModelOptions, handleSelectEndpoint, handleSelectProvider, handleSelectModel, applyDateRangeShortcut, handleResetFilters, hasActiveFilter, activePills, activeDateShortcut, calendarSelected, todayDate, calendarEarliest, handleCalendarSelect, badgeCount, filteredLogs, canLoadMore, handleReachEnd, handleRefresh, handleExport, navigateDetail, detailCanPrev, detailCanNext, onDetailOpenChange, renderLogCard, getLogRowClassName, showPendingLogs, getLogRowKey, footer } = state;

    const hasPagination = currentPage > 1 || (totalPages !== undefined && totalPages > 1);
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
    const selectClass = 'h-12 min-w-0 w-full rounded-lg border border-input bg-background px-3 text-sm text-foreground outline-none md:h-9 md:w-[8.5rem] md:flex-none md:px-3 md:text-xs';

    // 手机 48px 搜索行与桌面筛选卡共用同一个搜索框（同一份受控状态）。
    const searchField = (
        <label className="relative flex min-w-0 flex-1 items-center">
            <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <input
                type="text"
                value={searchKeyword}
                onChange={(e) => { setSearchKeyword(e.target.value); setCurrentPage(1); }}
                placeholder={isAdmin ? t('list.searchPlaceholder') : t('list.searchPlaceholderUser')}
                title={isAdmin ? t('list.searchTitle') : t('list.searchTitleUser')}
                className="h-12 w-full rounded-lg border border-input bg-background pl-9 pr-12 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:ring-1 focus:ring-ring md:h-9 md:pr-8 md:text-xs"
            />
            {searchKeyword && (
                <button
                    type="button"
                    onClick={() => { setSearchKeyword(''); setCurrentPage(1); }}
                    aria-label={t('list.clearSearch')}
                    className="absolute right-0 top-1/2 grid size-12 -translate-y-1/2 place-items-center rounded-full text-muted-foreground transition-colors hover:text-foreground md:right-1 md:size-6"
                >
                    <X className="size-4 md:size-3" />
                </button>
            )}
        </label>
    );

    // 端点 / 厂商 / 模型 /（管理员）回显。手机弹层里是 2 列网格；桌面 md:contents 直接
    // 落进筛选行那一排 flex 里（每个固定 8.5rem，不动搜索框的最小宽度）。
    const filterSelects = (
        <div className="grid min-w-0 grid-cols-2 gap-2 md:contents">
            <select
                aria-label={t('list.filters.endpoint')} value={selectedEndpoint}
                onChange={(event) => handleSelectEndpoint(event.target.value)} className={selectClass}
            >
                {endpointFilters.map((endpoint) => (
                    <option key={endpoint.value || 'all'} value={endpoint.value}>
                        {endpoint.value ? endpoint.label : t('list.filters.allEndpoints')}
                    </option>
                ))}
            </select>
            <select
                aria-label={t('list.filters.provider')} value={selectedProvider}
                onChange={(event) => handleSelectProvider(event.target.value)} className={selectClass}
            >
                {providerFilters.map((provider) => (
                    <option key={provider.value || 'all'} value={provider.value}>
                        {provider.value ? provider.label : t('list.filters.allProviders')}
                    </option>
                ))}
            </select>
            <select
                aria-label={t('list.filters.model')} value={selectedModel}
                onChange={(event) => handleSelectModel(event.target.value)} className={selectClass}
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
                    className={selectClass}
                >
                    <option value="all">{t('list.filters.echoAll')}</option>
                    <option value="mismatch">{t('list.filters.mismatch')}</option>
                    <option value="match">{t('list.filters.match')}</option>
                </select>
            )}
        </div>
    );

    // 日期快捷 + 日历 | 状态计数。
    // 同一个元素两处用：桌面筛选行（状态文字常显）与手机筛选弹层（状态文字也显）。
    // 两者都需要可读名：只靠图标的按钮一律带 aria-label（含计数）。
    const renderDateSeverityBlock = ({ showSeverityLabels }: { showSeverityLabels: boolean }) => (
        <div className="flex min-w-0 flex-col gap-2 md:flex-row md:items-center">
            <div className="flex min-w-0 items-center gap-2">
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
            <div className="flex min-w-0 flex-wrap items-center gap-1 rounded-lg bg-muted/60 p-1">
                {severityFilters.map((filter) => {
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
                : <span className="text-xs text-muted-foreground">{countsError ? '总数统计暂不可用' : '总数计算中…'}</span>}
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
    const desktopPagination = hasPagination ? (
        <div className="flex items-center gap-1 text-xs text-muted-foreground">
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
        <div className="ml-auto flex shrink-0 flex-nowrap items-center gap-2">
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
        // Bottom clearance and mobile pagination live inside VirtualizedGrid, before the dock spacer.
        // PageWrapper wraps children in motion.div: top blocks shrink-0; the last list shell flex-1.
            <PageWrapper className="box-border flex h-full min-h-0 flex-col gap-2 overflow-hidden rounded-t-3xl [&>*]:min-h-0 [&>*]:shrink-0 [&>*:last-child]:flex [&>*:last-child]:min-h-0 [&>*:last-child]:flex-1 [&>*:last-child]:flex-col">
            {logPanelSwitcher}
            {persistenceOff && (
                <div className="flex flex-none flex-col gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm md:flex-row md:items-center md:justify-between">
                    <div className="flex items-start gap-2 text-amber-700 dark:text-amber-300">
                        <AlertTriangle className="mt-1 size-4 shrink-0" />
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
            {/* 手机：单行 48px（搜索 + 筛选 + 实时）；桌面：原筛选卡。
                两者放同一个父块里——PageWrapper 会给每个直属子项包 motion.div 并加 gap，
                拆成两个子项时隐藏那一侧仍会占一份 gap，列表白丢 8px。 */}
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
            {/* 桌面（md=768px 起，跟 shell 侧边栏同一个断点）筛选卡：结构与行为都不变，只是不再承担手机端的展开/收起。
                <768 一律走上面那行 48px + 筛选弹层，否则侧边栏一出现搜索框就会被五列固定宽度挤成 0。 */}
            <div className="hidden flex-none shrink-0 flex-col gap-2 rounded-2xl border border-border bg-card p-4 shadow-sm md:flex">
                {/* 第一块：搜索 + 端点/厂商/模型（+ 回显）。md 起是「可换行 flex」：搜索框 flex-1 且
                    最小 10rem，下拉各自固定 8.5rem，放不下就整列换行，永不会把搜索框压成 0。 */}
                <div className="flex min-w-0 flex-col gap-2 md:flex-row md:flex-wrap md:items-center">
                    <div className="flex min-w-0 md:min-w-40 md:flex-1">
                        {searchField}
                    </div>
                    {filterSelects}
                </div>
                {/* 第二块：1/7/30 + 日历 | 状态计数 */}
                {renderDateSeverityBlock({ showSeverityLabels: false })}
                {/* 第三块：总数/状态/重置 + 分页靠左；右下角固定 眼睛 / 下载 / 实时动态 */}
                <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
                    {countStatusBlock}
                    {desktopPagination}
                    {desktopActions}
                </div>
                {activePillsBlock}
            </div>
            </div>
            {(isQueryError || countsError) && (
                <div role="alert" className="flex flex-none flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/40 bg-destructive/5 px-4 py-2 text-sm">
                    <span>{isQueryError
                        ? logs.length > 0 ? '日志更新失败，当前显示已缓存的记录。' : '日志加载失败，请重试。'
                        : '日志总数统计失败，列表仍可查看。'}</span>
                    <Button variant="outline" size="sm" onClick={handleRefresh} disabled={isFetching}>
                        <RefreshCw className={cn('size-3.5', isFetching && 'animate-spin')} />
                        重试
                    </Button>
                </div>
            )}
            {/* 手机端给列表一个下限：顶部已经收成两行，正常竖屏下这条不生效；只在极矮视口
                （横屏/小屏 + 提示条同时出现）时兜住，避免虚拟列表被压成 0 高。 */}
            <div ref={listShellRef} tabIndex={-1} className="relative min-h-0 flex-1 outline-none max-md:min-h-[9rem]" aria-busy={isFetching}>
                {/* 页面级单例详情弹窗：内容由快照驱动，不跟随任何一行被虚拟回收/新日志重排而卸载。
                    它 portal 到 body。必须留在现有列表壳内：PageWrapper 会为每个直属子项
                        增加真实 motion.div；把弹窗放到外层会凭空插入 gap-2，导致列表下跳。 */}
                {detailSnapshot && (
                    <LogCard
                        log={detailSnapshot} detailOnly detailOpen={detailDialogOpen}
                        onDetailOpenChange={onDetailOpenChange} onNavigate={navigateDetail}
                        canNavigatePrev={detailCanPrev} canNavigateNext={detailCanNext}
                    />
                )}
                {/* 手机筛选弹层：门户到 body，放在列表壳里只为不额外撑出 PageWrapper 的间距。
                    只收条件/导出/敏感开关/生效筛选/总数，不重复顶部搜索框和实时开关。 */}
                <Dialog open={mobileFiltersOpen} onOpenChange={setMobileFiltersOpen}>
                    <DialogContent
                        className={cn(
                            'max-md:top-auto max-md:bottom-0 max-md:max-h-[85dvh] max-md:max-w-full',
                            'max-md:translate-y-0 max-md:rounded-b-none max-md:rounded-t-2xl',
                            'max-md:pb-[max(1rem,env(safe-area-inset-bottom))]',
                            '[&_[data-slot=dialog-close]]:size-11'
                        )}
                    >
                        <DialogHeader>
                            <DialogTitle className="text-sm">{filtersSheetTitle}</DialogTitle>
                        </DialogHeader>
                        <div className="flex min-w-0 flex-col gap-3 overflow-y-auto overscroll-contain">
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
