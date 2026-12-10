'use client';

import { useEffect, useState } from 'react';
import {
    AlertCircle,
    CalendarDays,
    ChevronLeft,
    ChevronRight,
    Download,
    Image as ImageIcon,
    Loader2,
    Play,
    RefreshCw,
    Video,
} from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Progress } from '@/components/ui/progress';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, fromSelectValue, toSelectValue } from '@/components/ui/select';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { CopyIconButton } from '@/components/common/CopyButton';
import { ClientBadge } from '../../../lib/client-icons';
import { MediaTaskMobileFilter } from './MediaTaskMobileFilter';
import { humanizeClient } from './humanize';
import { cn } from '@/lib/utils';
import {
    useMediaTaskList,
    type MediaTaskItem,
    type MediaTaskKind,
} from '@/api/endpoints/media-task';
import { useAuthStore, useUserList } from '@/api/endpoints/user';

/**
 * 「图片/视频任务」合并视图（fix-ui1127a）：日志页的第三个标签。
 *
 * 沿用 new-api usage-logs 的 task 分类展示口径：一条任务展示
 * task_id、模型、状态、进度、失败原因、结果链接、时间，词表不新造。类型筛选
 * （全部/图片/视频）+ 状态 + 模型 + 时间都在后端 SQL 层过滤，分页对合并后的整列成立。
 */
const MEDIA_TASK_PAGE_SIZE = 20;

// fix-ui1127a-r1 第 3 条：状态显示统一一套词（排队中/进行中/成功/失败/未知），
// 后端原始状态不改，只在前端映射——image 的 processing/completed/failed 与
// video 的 not_start…failure 全部归入这五桶，不再出现两套词并存。
type StatusBucket = 'queued' | 'in_progress' | 'success' | 'failed' | 'unknown';

const STATUS_BUCKET: Record<string, StatusBucket> = {
    not_start: 'queued',
    submitted: 'queued',
    queued: 'queued',
    in_progress: 'in_progress',
    processing: 'in_progress',
    success: 'success',
    completed: 'success',
    failure: 'failed',
    failed: 'failed',
    unknown: 'unknown',
};

function statusBucket(status: string): StatusBucket {
    return STATUS_BUCKET[status] ?? 'unknown';
}

const BUCKET_LABEL_KEYS: Record<StatusBucket, string> = {
    queued: 'statusQueued',
    in_progress: 'statusInProgress',
    success: 'statusSuccess',
    failed: 'statusFailed',
    unknown: 'statusUnknown',
};

const BUCKET_BADGE_CLASS: Record<StatusBucket, string> = {
    queued: 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300',
    in_progress: 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300',
    success: 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300',
    failed: 'border-destructive/40 bg-destructive/10 text-destructive',
    unknown: 'border-border bg-muted text-muted-foreground',
};

// 筛选桶 → 后端原始状态集合（逗号分隔，后端按 IN 过滤）。
const BUCKET_FILTER_STATUSES: Record<StatusBucket, string> = {
    queued: 'not_start,submitted,queued',
    in_progress: 'in_progress,processing',
    success: 'success,completed',
    failed: 'failure,failed',
    unknown: 'unknown',
};

// Track14：所有筛选控件内联在同一块栅格（手机不再有「更多筛选」弹层）。手机 grid-cols-2：
// 管理员 5 控两两成行、模型搜索跨两列；普通用户 4 控铺满 2×2。桌面按整行填满：
// md 8 列＝(类型2+用户4+状态2) / (日期4+模型4)，lg 12 列＝(2+3+2+2+3)。
const FILTER_CELL_SPANS = {
    admin: { type: 'md:col-span-2 lg:col-span-2', user: 'md:col-span-4 lg:col-span-3', status: 'md:col-span-2 lg:col-span-2', date: 'md:col-span-4 lg:col-span-2', model: 'col-span-2 md:col-span-4 lg:col-span-3' },
    user: { type: 'md:col-span-4 lg:col-span-3', status: 'md:col-span-4 lg:col-span-3', date: 'md:col-span-4 lg:col-span-3', model: 'md:col-span-4 lg:col-span-3' },
} as const;

function formatUnixSeconds(seconds: number): string {
    if (!seconds) return '—';
    const date = new Date(seconds * 1000);
    const pad = (n: number) => String(n).padStart(2, '0');
    return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function formatDuration(startSeconds: number, finishSeconds: number): string | undefined {
    if (!startSeconds || !finishSeconds || finishSeconds < startSeconds) return undefined;
    const seconds = finishSeconds - startSeconds;
    if (seconds < 60) return `${seconds} 秒`;
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `${minutes} 分 ${seconds % 60} 秒`;
    return `${Math.floor(minutes / 60)} 时 ${minutes % 60} 分`;
}

function parseProgressPercent(progress: string): number | undefined {
    const match = progress.trim().match(/^(\d{1,3}(?:\.\d+)?)\s*%$/);
    if (!match) return undefined;
    const value = Number(match[1]);
    if (!Number.isFinite(value)) return undefined;
    return Math.min(100, Math.max(0, value));
}

function StatusBadge({ status }: { status: string }) {
    const t = useTranslations('log.mediaTasks');
    const bucket = statusBucket(status);
    return (
        <Badge
            variant="outline"
            className={cn('shrink-0 rounded-md px-2 py-1 text-[11px] font-medium', BUCKET_BADGE_CLASS[bucket])}
        >
            {t(BUCKET_LABEL_KEYS[bucket] as never)}
        </Badge>
    );
}

function ResultPreviewDialog({
    task,
    open,
    onOpenChange,
}: {
    task: MediaTaskItem;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}) {
    const t = useTranslations('log.mediaTasks');
    const [failed, setFailed] = useState(false);
    const [revision, setRevision] = useState(0);

    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <DialogContent className="sm:max-w-3xl">
                <DialogHeader>
                    <DialogTitle className="truncate font-mono text-sm">{task.task_id}</DialogTitle>
                </DialogHeader>
                {failed ? (
                    <div className="flex flex-col items-start gap-2 rounded-lg border border-destructive/40 bg-destructive/5 p-3 text-sm">
                        <span className="flex items-center gap-2 text-destructive">
                            <AlertCircle className="size-4" /> {t('resultLoadFailed')}
                        </span>
                        <span className="text-xs text-muted-foreground">{t('resultLoadFailedHint')}</span>
                        <Button
                            variant="outline"
                            size="sm"
                            onClick={() => {
                                setFailed(false);
                                setRevision((value) => value + 1);
                            }}
                        >
                            <RefreshCw className="size-3.5" />
                            {t('retry')}
                        </Button>
                    </div>
                ) : task.kind === 'image' ? (
                    // eslint-disable-next-line @next/next/no-img-element
                    <img
                        key={revision}
                        src={task.result_url}
                        alt={task.task_id}
                        className="max-h-[60vh] w-full rounded-md object-contain bg-black"
                        onError={() => setFailed(true)}
                    />
                ) : (
                    <video
                        key={revision}
                        src={task.result_url}
                        controls
                        preload="metadata"
                        className="max-h-[60vh] w-full rounded-md bg-black"
                        onError={() => setFailed(true)}
                    />
                )}
            </DialogContent>
        </Dialog>
    );
}

function MediaTaskCard({ task }: { task: MediaTaskItem }) {
    const t = useTranslations('log.mediaTasks');
    const [previewOpen, setPreviewOpen] = useState(false);
    const percent = parseProgressPercent(task.progress);
    const duration = formatDuration(task.start_time, task.finish_time);
    const KindIcon = task.kind === 'image' ? ImageIcon : Video;
    const clientLabel = humanizeClient(task.request_user_agent);

    return (
        <div className="flex flex-col gap-2 rounded-xl border border-border bg-card p-3 shadow-sm">
            <div className="flex min-w-0 flex-wrap items-start gap-x-2 gap-y-1">
                <KindIcon className="mt-1 size-4 shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1 truncate font-mono text-xs text-foreground" title={task.task_id}>
                    {task.task_id || '—'}
                </span>
                {task.task_id && <CopyIconButton text={task.task_id} className="size-5" copyIconClassName="size-3" checkIconClassName="size-3" />}
                {clientLabel && <ClientBadge ua={task.request_user_agent} label={clientLabel} />}
                <StatusBadge status={task.status} />
            </div>

            <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-muted-foreground">
                {task.model && (
                    <span className="truncate font-mono" title={task.model}>
                        {task.model}
                    </span>
                )}
                <span className="tabular-nums" title={t('submitTime')}>
                    {t('submit')} {formatUnixSeconds(task.submit_time || task.created_at)}
                </span>
                <span className="tabular-nums" title={t('finishTime')}>
                    {t('finish')} {formatUnixSeconds(task.finish_time)}
                </span>
                {duration && <span className="tabular-nums">{t('duration')} {duration}</span>}
            </div>

            {(percent !== undefined || task.progress) && (
                <div className="flex items-center gap-2">
                    {percent !== undefined ? (
                        <>
                            <Progress value={percent} className="h-2 flex-1" />
                            <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">{percent}%</span>
                        </>
                    ) : (
                        <span className="min-w-0 truncate text-[11px] text-muted-foreground" title={task.progress}>
                            {t('progress')}：{task.progress}
                        </span>
                    )}
                </div>
            )}

            {/* 失败原因只在失败/未知态显示：成功行挂了错误文本只会误导（fix-ui1127a-r1 第 4 条）。 */}
            {task.fail_reason && (statusBucket(task.status) === 'failed' || statusBucket(task.status) === 'unknown') && (
                <p className="flex items-start gap-2 rounded-md bg-destructive/5 px-2 py-2 text-xs text-destructive">
                    <AlertCircle className="mt-1 size-3.5 shrink-0" />
                    <span className="min-w-0 break-words whitespace-pre-wrap">{task.fail_reason}</span>
                </p>
            )}

            {task.result_url && (
                <div className="flex flex-wrap items-center gap-2">
                    <Button
                        variant="outline"
                        size="sm"
                        className="h-7 rounded-md px-2 text-xs"
                        onClick={() => setPreviewOpen(true)}
                    >
                        <Play className="size-3.5" />
                        {t('preview')}
                    </Button>
                    <Button variant="outline" size="sm" className="h-7 rounded-md px-2 text-xs" asChild>
                        <a href={task.result_url} download target="_blank" rel="noopener noreferrer">
                            <Download className="size-3.5" />
                            {t('download')}
                        </a>
                    </Button>
                    <ResultPreviewDialog task={task} open={previewOpen} onOpenChange={setPreviewOpen} />
                </div>
            )}
        </div>
    );
}

export function MediaTaskPanel() {
    const t = useTranslations('log.mediaTasks');
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    const [page, setPage] = useState(1);
    const [filterUserId, setFilterUserId] = useState(0);
    const [kind, setKind] = useState<MediaTaskKind | ''>('');
    const [status, setStatus] = useState('');
    const [model, setModel] = useState('');
    const [date, setDate] = useState('');
    const startTime = date ? Math.floor(new Date(`${date}T00:00:00`).getTime() / 1000) : 0;
    const endTime = date ? Math.floor(new Date(`${date}T23:59:59`).getTime() / 1000) : 0;
    const query = useMediaTaskList({ page, pageSize: MEDIA_TASK_PAGE_SIZE, kind, status, model, startTime, endTime, userId: isAdmin ? filterUserId : 0 });
    // 管理员的「用户」下拉：全量用户列表（fix-ui1127a-r1 第 6 条，普通用户不渲染）。
    const usersQuery = useUserList({ enabled: isAdmin });
    const userOptions = usersQuery.data ?? [];
    const items = query.data?.items ?? [];
    const total = query.data?.total ?? 0;
    const totalPages = Math.max(1, Math.ceil(total / MEDIA_TASK_PAGE_SIZE));
    const spans = isAdmin ? FILTER_CELL_SPANS.admin : FILTER_CELL_SPANS.user;

    // 筛选/轮询让总条数缩到本页之外时，把页码收回最后一页。
    useEffect(() => {
        if (!query.data || query.isPlaceholderData) return;
        if (page > totalPages) setPage(totalPages);
    }, [page, totalPages, query.data, query.isPlaceholderData]);

    const resetPage = () => setPage(1);
    // 任一筛选生效（含管理员的用户维度）才算「筛过」：空态措辞、重置按钮共用这一处判断。
    const hasActiveFilter = Boolean(kind || status || model || date || (isAdmin && filterUserId));
    const resetFilters = () => {
        setKind('');
        setStatus('');
        setModel('');
        setDate('');
        setFilterUserId(0);
        setPage(1);
    };

    return (
        <div data-media-task-panel className="flex h-full min-h-0 flex-1 flex-col gap-3">
            {/* 筛选排：一块暖纸卡片，控件直接铺在栅格里，不再藏进「更多筛选」弹层。 */}
            <div data-media-task-filters className="flex-none rounded-2xl border border-border/60 bg-card/85 p-3">
                <div data-media-task-filter-grid className="grid min-w-0 grid-cols-2 gap-2 md:grid-cols-8 lg:grid-cols-12">
                    <div className={cn('flex min-w-0', spans.type)}>
                        <Select value={toSelectValue(kind)} onValueChange={(next) => { setKind(fromSelectValue(next) as MediaTaskKind | ''); resetPage(); }}>
                            <SelectTrigger aria-label={t('typeFilter')} className="h-9 w-full min-w-0 grow bg-background">
                                <SelectValue placeholder={t('typeAll')} />
                            </SelectTrigger>
                            <SelectContent>
                                <SelectItem value={toSelectValue('')}>{t('typeAll')}</SelectItem>
                                <SelectItem value="image">{t('typeImage')}</SelectItem>
                                <SelectItem value="video">{t('typeVideo')}</SelectItem>
                            </SelectContent>
                        </Select>
                    </div>
                    {isAdmin && (
                        <div className={cn('flex min-w-0', FILTER_CELL_SPANS.admin.user)}>
                            <SearchableSelect
                                ariaLabel={t('userFilter')}
                                value={filterUserId ? String(filterUserId) : ''}
                                onValueChange={(next) => { setFilterUserId(Number(next)); resetPage(); }}
                                options={[
                                    { value: '', label: t('userAll') },
                                    ...userOptions.map((user) => ({ value: String(user.id), label: String(user.username ?? user.id), keywords: String(user.id) })),
                                ]}
                                placeholder={t('userAll')}
                                className="w-full min-w-0 grow"
                            />
                        </div>
                    )}
                    <div className={cn('flex min-w-0', spans.status)}>
                        <Select value={toSelectValue(status)} onValueChange={(next) => { setStatus(fromSelectValue(next)); resetPage(); }}>
                            <SelectTrigger aria-label={t('statusFilter')} className="h-9 w-full min-w-0 grow bg-background">
                                <SelectValue placeholder={t('statusAll')} />
                            </SelectTrigger>
                            <SelectContent>
                                <SelectItem value={toSelectValue('')}>{t('statusAll')}</SelectItem>
                                {(['queued', 'in_progress', 'success', 'failed', 'unknown'] as const).map((bucket) => (
                                    <SelectItem key={bucket} value={BUCKET_FILTER_STATUSES[bucket]}>{t(BUCKET_LABEL_KEYS[bucket] as never)}</SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                    </div>
                    {/* 原生 date 空值时 iOS 只画一块灰白空白：保留原生控件（系统选择器/键盘/焦点不变），在它内缩 1px 盖一层中文标签；聚焦编辑时让位给原生分段，失焦且仍为空时再显回来。 */}
                    <div className={cn('group relative flex min-w-0', spans.date)}>
                        <input
                            type="date"
                            value={date}
                            onChange={(event) => { setDate(event.target.value); resetPage(); }}
                            aria-label={t('dateFilter')}
                            title={t('dateFilter')}
                            className="h-9 w-full min-w-0 max-sm:min-h-11 rounded-lg border border-input bg-background px-2 text-base text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring sm:text-sm"
                        />
                        {!date && (
                            <span aria-hidden="true" className="pointer-events-none absolute inset-y-px left-px right-8 flex min-w-0 items-center gap-1 rounded-l-[7px] bg-background pl-2 text-sm text-muted-foreground group-focus-within:hidden">
                                <CalendarDays className="size-3.5 shrink-0" />
                                <span className="truncate">{t('dateFilter')}</span>
                            </span>
                        )}
                    </div>
                    <div className={cn('flex min-w-0', spans.model)}>
                        <input
                            type="text"
                            value={model}
                            onChange={(event) => { setModel(event.target.value); resetPage(); }}
                            placeholder={t('modelFilter')}
                            aria-label={t('modelFilter')}
                            className="h-9 w-full min-w-0 max-sm:min-h-11 rounded-lg border border-input bg-background px-2 text-base text-foreground outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring sm:text-sm"
                        />
                    </div>
                </div>

                {/* 计数/状态在左，刷新与（条件出现的）重置在右——一条细分隔线，不叠第二个盒子。 */}
                <div data-media-task-rail className="mt-3 flex items-center justify-between gap-2 border-t border-border/40 pt-2">
                    <div className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground">
                        <span className="min-w-0 truncate tabular-nums">{t('total', { count: total })}</span>
                        <span role="status" aria-live="polite" className="min-w-0 truncate">
                            {query.isLoading ? t('loading') : query.isFetching ? t('updating') : ''}
                        </span>
                    </div>
                    <MediaTaskMobileFilter
                        isFetching={query.isFetching}
                        canReset={hasActiveFilter}
                        refreshLabel={t('refresh')}
                        onRefresh={() => void query.refetch()}
                        onReset={resetFilters}
                    />
                </div>
            </div>

            {query.isError && (
                <div
                    role="alert"
                    className="flex flex-none flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/40 bg-destructive/5 px-3 py-2 text-sm"
                >
                    <span>{t('loadFailed')}</span>
                    <Button variant="outline" size="sm" onClick={() => void query.refetch()} disabled={query.isFetching}>
                        <RefreshCw className={cn('size-3.5', query.isFetching && 'animate-spin')} />
                        {t('retry')}
                    </Button>
                </div>
            )}

            {/* 页面唯一的纵向滚动容器；分页放在这层滚动流里、底部安全留白之前，滚到底就能点到。 */}
            <div
                data-media-task-scroller
                className="min-h-0 flex-1 overflow-y-auto overscroll-y-contain touch-pan-y pb-[calc(var(--mobile-nav-height)+env(safe-area-inset-bottom)+1.25rem)] [-webkit-overflow-scrolling:touch] md:pb-4"
                aria-busy={query.isFetching}
            >
                {query.isLoading ? (
                    <div className="flex flex-col gap-2" aria-label={t('loading')}>
                        {[0, 1, 2].map((row) => (
                            <div key={row} className="h-20 animate-pulse rounded-xl border border-border bg-muted/40" />
                        ))}
                    </div>
                ) : items.length === 0 ? (
                    <div
                        data-media-task-empty
                        className="flex flex-col items-center justify-center gap-2 rounded-2xl border border-border/50 bg-card/50 px-6 py-14 text-center"
                    >
                        <span className="flex size-10 items-center justify-center rounded-xl border border-border/60 bg-muted/50 text-muted-foreground">
                            <ImageIcon className="size-5" />
                        </span>
                        <p className="text-sm font-medium text-foreground">{hasActiveFilter ? t('emptyFiltered') : t('empty')}</p>
                        <p className="text-xs text-muted-foreground">{t('emptyHint')}</p>
                    </div>
                ) : (
                    <div className="flex flex-col gap-2">
                        {items.map((task) => (
                            <MediaTaskCard key={`${task.kind}-${task.task_id}`} task={task} />
                        ))}
                    </div>
                )}

                {totalPages > 1 && (
                    <div data-media-task-pagination className="mt-3 flex items-center gap-2 border-t border-border/40 pt-2">
                        <Button
                            variant="outline"
                            size="sm"
                            onClick={() => setPage((value) => Math.max(1, value - 1))}
                            disabled={page <= 1 || query.isFetching}
                            className="h-8 rounded-lg px-2"
                            aria-label={t('prevPage')}
                        >
                            <ChevronLeft className="size-3.5" />
                            {t('prevPage')}
                        </Button>
                        <span className="text-xs tabular-nums text-muted-foreground">
                            {t('pageOf', { page, totalPages })}
                        </span>
                        <Button
                            variant="outline"
                            size="sm"
                            onClick={() => setPage((value) => Math.min(totalPages, value + 1))}
                            disabled={page >= totalPages || query.isFetching}
                            className="h-8 rounded-lg px-2"
                            aria-label={t('nextPage')}
                        >
                            {t('nextPage')}
                            <ChevronRight className="size-3.5" />
                        </Button>
                        {query.isFetching && <Loader2 className="size-3.5 animate-spin text-muted-foreground" />}
                    </div>
                )}
            </div>
        </div>
    );
}
