'use client';

import { useEffect, useState } from 'react';
import {
    AlertCircle,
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
import { MediaTaskMobileFilter } from './MediaTaskMobileFilter';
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

    return (
        <div className="flex flex-col gap-2 rounded-xl border border-border bg-card p-3 shadow-sm">
            <div className="flex min-w-0 flex-wrap items-start gap-x-2 gap-y-1">
                <KindIcon className="mt-1 size-4 shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1 truncate font-mono text-xs text-foreground" title={task.task_id}>
                    {task.task_id || '—'}
                </span>
                {task.task_id && <CopyIconButton text={task.task_id} className="size-5" copyIconClassName="size-3" checkIconClassName="size-3" />}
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
    const [mobileFiltersOpen, setMobileFiltersOpen] = useState(false);
    const startTime = date ? Math.floor(new Date(`${date}T00:00:00`).getTime() / 1000) : 0;
    const endTime = date ? Math.floor(new Date(`${date}T23:59:59`).getTime() / 1000) : 0;
    const query = useMediaTaskList({ page, pageSize: MEDIA_TASK_PAGE_SIZE, kind, status, model, startTime, endTime, userId: isAdmin ? filterUserId : 0 });
    // 管理员的「用户」下拉：全量用户列表（fix-ui1127a-r1 第 6 条，普通用户不渲染）。
    const usersQuery = useUserList({ enabled: isAdmin });
    const userOptions = usersQuery.data ?? [];
    const items = query.data?.items ?? [];
    const total = query.data?.total ?? 0;
    const totalPages = Math.max(1, Math.ceil(total / MEDIA_TASK_PAGE_SIZE));

    // 筛选/轮询让总条数缩到本页之外时，把页码收回最后一页。
    useEffect(() => {
        if (!query.data || query.isPlaceholderData) return;
        if (page > totalPages) setPage(totalPages);
    }, [page, totalPages, query.data, query.isPlaceholderData]);

    const resetPage = () => setPage(1);
    // 手机首屏只留类型 + 刷新 + 更多筛选；状态/用户/模型/日期收进底部弹层（桌面 display:contents 原样平铺）。
    const hasAdvancedFilter = Boolean(filterUserId || status || model || date);

    const renderAdvancedFilters = (mobile: boolean) => (
        <>
            {isAdmin && (
                <SearchableSelect
                    ariaLabel={t('userFilter')}
                    value={filterUserId ? String(filterUserId) : ''}
                    onValueChange={(next) => {
                        setFilterUserId(Number(next));
                        resetPage();
                    }}
                    options={[
                        { value: '', label: t('userAll') },
                        ...userOptions.map((user) => ({
                            value: String(user.id),
                            label: String(user.username ?? user.id),
                            keywords: String(user.id),
                        })),
                    ]}
                    placeholder={t('userAll')}
                    className={mobile ? 'min-h-11 w-full min-w-0 text-xs' : 'min-w-0 text-xs'}
                />
            )}
            <Select
                value={toSelectValue(status)}
                onValueChange={(next) => {
                    setStatus(fromSelectValue(next));
                    resetPage();
                }}
            >
                <SelectTrigger size="sm" aria-label={t('statusFilter')} className={cn('min-w-0 rounded-lg text-xs', mobile ? 'min-h-11 w-full px-3' : 'px-2 sm:px-3')}>
                    <SelectValue />
                </SelectTrigger>
                <SelectContent>
                    <SelectItem value={toSelectValue('')}>{t('statusAll')}</SelectItem>
                    {(['queued', 'in_progress', 'success', 'failed', 'unknown'] as const).map((bucket) => (
                        <SelectItem key={bucket} value={BUCKET_FILTER_STATUSES[bucket]}>
                            {t(BUCKET_LABEL_KEYS[bucket] as never)}
                        </SelectItem>
                    ))}
                </SelectContent>
            </Select>
            <input
                type="text"
                value={model}
                onChange={(event) => {
                    setModel(event.target.value);
                    resetPage();
                }}
                placeholder={t('modelFilter')}
                aria-label={t('modelFilter')}
                className={cn('min-w-0 rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none placeholder:text-muted-foreground', mobile ? 'h-11 w-full' : 'h-8 w-32')}
            />
            <input
                type="date"
                value={date}
                onChange={(event) => {
                    setDate(event.target.value);
                    resetPage();
                }}
                aria-label={t('dateFilter')}
                className={cn('min-w-0 rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none', mobile ? 'h-11 w-full' : 'h-8')}
            />
            <span className="text-xs text-muted-foreground">{t('total', { count: total })}</span>
            <span role="status" aria-live="polite" className="min-w-0 text-xs text-muted-foreground">
                {query.isLoading ? t('loading') : query.isFetching ? t('updating') : ''}
            </span>
        </>
    );

    return (
        <div className="flex min-h-0 flex-1 flex-col gap-3">
            <div className="flex flex-none flex-wrap items-center gap-2 rounded-2xl border border-border bg-card p-3 shadow-sm sm:px-4">
                <Select
                    value={toSelectValue(kind)}
                    onValueChange={(next) => {
                        setKind(fromSelectValue(next) as MediaTaskKind | '');
                        resetPage();
                    }}
                >
                    <SelectTrigger size="sm" aria-label={t('typeFilter')} className="min-w-0 rounded-lg px-2 text-xs max-md:min-h-11 max-md:flex-1 sm:px-3">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                        <SelectItem value={toSelectValue('')}>{t('typeAll')}</SelectItem>
                        <SelectItem value="image">{t('typeImage')}</SelectItem>
                        <SelectItem value="video">{t('typeVideo')}</SelectItem>
                    </SelectContent>
                </Select>
                <div className="contents max-md:hidden">
                    {renderAdvancedFilters(false)}
                </div>
                <div className="ml-auto flex shrink-0 items-center gap-2">
                    <Button
                        variant="ghost"
                        size="icon"
                        onClick={() => void query.refetch()}
                        disabled={query.isFetching}
                        title={t('refresh')}
                        aria-label={t('refresh')}
                        className="h-8 w-8 max-md:size-11 rounded-lg border border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card"
                    >
                        <RefreshCw className={cn('size-4', query.isFetching && 'animate-spin')} />
                    </Button>
                    <MediaTaskMobileFilter
                        open={mobileFiltersOpen}
                        onOpenChange={setMobileFiltersOpen}
                        hasActiveFilter={hasAdvancedFilter}
                    >
                        {mobileFiltersOpen ? renderAdvancedFilters(true) : null}
                    </MediaTaskMobileFilter>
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

            <div className="min-h-0 flex-1 overflow-y-auto pr-1 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4" aria-busy={query.isFetching}>
                {query.isLoading ? (
                    <div className="flex flex-col gap-2" aria-label={t('loading')}>
                        {[0, 1, 2].map((row) => (
                            <div key={row} className="h-20 animate-pulse rounded-xl border border-border bg-muted/40" />
                        ))}
                    </div>
                ) : items.length === 0 ? (
                    <div className="flex h-full min-h-40 flex-col items-center justify-center gap-1 rounded-xl border border-dashed border-border p-6 text-center">
                        <ImageIcon className="size-6 text-muted-foreground" />
                        <p className="text-sm font-medium text-foreground">
                            {status || kind || model || date ? t('emptyFiltered') : t('empty')}
                        </p>
                        <p className="text-xs text-muted-foreground">{t('emptyHint')}</p>
                    </div>
                ) : (
                    <div className="flex flex-col gap-2">
                        {items.map((task) => (
                            <MediaTaskCard key={`${task.kind}-${task.task_id}`} task={task} />
                        ))}
                    </div>
                )}
            </div>

            {totalPages > 1 && (
                <div className="flex flex-none items-center gap-2 border-t border-border/60 pt-2">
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
    );
}
