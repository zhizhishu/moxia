'use client';

import { ScrollText, Calendar, Trash2, HardDrive, Database, Send, LifeBuoy } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Progress } from '@/components/ui/progress';
import { toast } from '@/components/common/Toast';
import { SlideConfirm } from '../../ui/slide-confirm';
import { DBCompactRow } from './DBCompact';
import { formatBytes } from './log/format';
import { LogModeRow } from './log/LogModeRow';
import { useLogSettings } from './log/useLogSettings';

export { parseUpstreamRequestBodyLog, formatUpstreamRequestBodyLog } from './log/format';
export { LogModeRow } from './log/LogModeRow';

// 设置页按标签拆分后，这个组件分两块渲染：
//   'log'    → 日志设置卡（日志与备份 标签）
//   'rescue' → 自动救援卡（转发与容错 标签）
// 不传 section 时两块都渲染（保持原组件的完整行为，供测试与独立使用）。
export type SettingLogSection = 'log' | 'rescue';

export function SettingLog({ section }: { section?: SettingLogSection } = {}) {
    const {
        t, storageQuery, storage, queueQuery, queueHealth, limitGB, limitKnown, cleanupNow,
        enabled, keepPeriod, setKeepPeriod, maxStorageGB, setMaxStorageGB,
        interventionEnabled, noBreakerRetryBudget, setNoBreakerRetryBudget,
        liveRetention, setLiveRetention,
        isClearing, clearOpen, setClearOpen, reclaimEnabled, upstreamBodyLog,
        handleEnabledChange, handleReclaimEnabledChange, handleUpstreamBodyLogChange,
        handleKeepPeriodSave, handleMaxStorageSave, handleInterventionEnabledChange,
        handleNoBreakerRetryBudgetSave, handleLiveRetentionSave, handleClearLogs,
    } = useLogSettings();
    const storageValid = !storageQuery.isError && !!storage && Number.isFinite(storage.stored_bytes) && storage.stored_bytes >= 0;

    const logCard = (
        <div className="rounded-3xl border border-border bg-card p-6 space-y-5">
            <h2 className="text-lg font-bold text-card-foreground flex items-center gap-2">
                <ScrollText className="h-5 w-5" />
                {t('log.title')}
            </h2>

            {/* 日志模式：普通 / 调试。放在最上面——排查问题时第一个要找的就是它。 */}
            <LogModeRow />

            {/* 是否启用历史日志 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <ScrollText className="h-5 w-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('log.enabled.label')}</span>
                </div>
                <Switch
                    checked={enabled}
                    onCheckedChange={handleEnabledChange}
                />
            </div>

            {/* 记录发给上游的实际请求：历史日志关闭时不落库，开了也没用，所以跟着置灰 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Send className="h-5 w-5 shrink-0 text-muted-foreground" />
                    <div className="flex flex-col">
                        <span className="text-sm font-medium">{t('log.upstreamRequestBody.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('log.upstreamRequestBody.hint')}</span>
                    </div>
                </div>
                <Switch
                    checked={upstreamBodyLog}
                    onCheckedChange={handleUpstreamBodyLogChange}
                    disabled={!enabled}
                    aria-label={t('log.upstreamRequestBody.label')}
                />
            </div>

            {/* 死空间回收 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Database className="h-5 w-5 shrink-0 text-muted-foreground" />
                    <div className="flex flex-col">
                        <span className="text-sm font-medium">{t('log.reclaim.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('log.reclaim.hint')}</span>
                    </div>
                </div>
                <Switch
                    checked={reclaimEnabled}
                    onCheckedChange={handleReclaimEnabledChange}
                />
            </div>

            {/* 历史日志保存范围 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Calendar className="h-5 w-5 text-muted-foreground" />
                    <div className="flex flex-col">
                        <span className="text-sm font-medium">{t('log.keepPeriod.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('log.keepPeriod.hint')}</span>
                    </div>
                </div>
                <Input
                    type="number"
                    value={keepPeriod}
                    onChange={(e) => setKeepPeriod(e.target.value)}
                    onBlur={handleKeepPeriodSave}
                    placeholder={t('log.keepPeriod.placeholder')}
                    className="w-48 rounded-xl"
                    disabled={!enabled}
                />
            </div>

            {/* 实时页「刚结束」保留：只影响管理台实时视图，不改历史日志保留天数 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <ScrollText className="h-5 w-5 shrink-0 text-muted-foreground" />
                    <div className="flex flex-col">
                        <span className="text-sm font-medium">{t('log.liveRetention.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('log.liveRetention.hint')}</span>
                    </div>
                </div>
                <Input
                    type="number"
                    min="30"
                    max="60"
                    value={liveRetention}
                    onChange={(e) => setLiveRetention(e.target.value)}
                    onBlur={handleLiveRetentionSave}
                    aria-label={t('log.liveRetention.label')}
                    className="w-28 shrink-0 rounded-xl sm:w-32"
                />
            </div>

            {/* 历史日志容量上限 */}
            <div className="space-y-3">
                <div className="flex items-center justify-between gap-4">
                    <div className="flex items-center gap-3">
                        <HardDrive className="h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="flex flex-col gap-0.5">
                            <span className="text-sm font-medium">{t('log.maxStorage.label')}</span>
                            <span className="text-xs text-muted-foreground">{t('log.maxStorage.hint')}</span>
                        </div>
                    </div>
                    <Input
                        type="number"
                        min="0"
                        step="0.1"
                        value={maxStorageGB}
                        onChange={(e) => setMaxStorageGB(e.target.value)}
                        onBlur={handleMaxStorageSave}
                        placeholder={limitKnown ? t('log.maxStorage.placeholder') : t('log.status.unknown')}
                        className="w-32 shrink-0 rounded-xl sm:w-48"
                        disabled={!enabled || !limitKnown}
                        aria-label={t('log.maxStorage.label')}
                    />
                </div>
                <div className="pl-8 space-y-2">
                    {storageValid && limitKnown && limitGB > 0 && (
                        <Progress
                            value={Math.min(100, (storage.stored_bytes / (limitGB * 1024 ** 3)) * 100)}
                            className="h-1.5"
                        />
                    )}
                    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                        <span>{t('log.maxStorage.current')}</span>
                        <div className="flex flex-wrap items-center gap-2">
                            <span className="tabular-nums" role="status">
                                {storageQuery.isFetching ? t('log.status.loading') : storageValid ? formatBytes(storage.stored_bytes) : t(storageQuery.isError ? 'log.status.failed' : 'log.status.unknown')}
                                {` / ${limitKnown ? limitGB === 0 ? t('log.maxStorage.unlimited') : formatBytes(limitGB * 1024 ** 3) : t('log.status.unknown')}`}
                            </span>
                            <Button size="sm" variant="outline" className="h-7 rounded-lg px-2 text-xs"
                                disabled={storageQuery.isFetching}
                                onClick={() => { if (!storageQuery.isFetching) void storageQuery.refetch(); }}>
                                {t('log.status.refresh')}
                            </Button>
                            <Button
                                size="sm"
                                variant="outline"
                                className="h-7 rounded-lg px-2 text-xs"
                                disabled={!enabled || cleanupNow.isPending}
                                onClick={() => {
                                    cleanupNow.mutate(undefined, {
                                        onSuccess: (r) => {
                                            // 只删了行但 VACUUM 失败时不能报"成功"，否则用户会以为空间回来了
                                            if (r.freed_bytes > 0 && r.vacuumed) toast.success(t('log.maxStorage.cleanupFreed', { size: formatBytes(r.freed_bytes) }));
                                            else if (r.freed_bytes > 0) toast.warning(r.note || t('log.maxStorage.cleanupVacuumFailed'));
                                            else toast.info(r.note || t('log.maxStorage.cleanupNothing'));
                                        },
                                        onError: () => toast.error(t('log.maxStorage.cleanupFailed')),
                                    });
                                }}
                            >
                                {cleanupNow.isPending ? t('log.maxStorage.cleaning') : t('log.maxStorage.cleanupNow')}
                            </Button>
                        </div>
                    </div>
                    {/* 说明"已用"含哪些东西：不说清楚的话，主表删了、副本还在长，
                        用户会以为上限没用。 */}
                    <p className="text-xs text-muted-foreground/80">{t('log.maxStorage.usageHint')}</p>
                    {!!storageQuery.dataUpdatedAt && <p className="text-xs text-muted-foreground">{t('log.status.updated', { time: new Date(storageQuery.dataUpdatedAt).toLocaleTimeString() })}</p>}
                    {queueQuery.isError && <p role="status" className="text-xs text-amber-600">{t('log.status.failed')}</p>}
                    {/* 落库队列健康: 没有这一行时, “日志里查不到这条”和“请求没发生”看着一模一样。
                        计数是进程内的(重启归零), 关闭持久化是主动设置、不算故障。 */}
                    {!queueQuery.isError && queueHealth?.persistence_enabled && (
                        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                            <span className="text-muted-foreground">
                                {t('log.queueHealth.pending')}
                                <span className="ml-1 tabular-nums text-foreground">
                                    {queueHealth.pending_count} / {queueHealth.pending_capacity}
                                </span>
                            </span>
                            {queueHealth.dropped_total > 0 && (
                                <span className="text-amber-600 dark:text-amber-500">
                                    {t('log.queueHealth.dropped')}
                                    <span className="ml-1 tabular-nums">{queueHealth.dropped_total}</span>
                                </span>
                            )}
                            {queueHealth.write_failure_total > 0 && (
                                <span className="text-rose-600 dark:text-rose-500">
                                    {t('log.queueHealth.writeFailed')}
                                    <span className="ml-1 tabular-nums">{queueHealth.write_failure_total}</span>
                                    {queueHealth.last_write_failure_at > 0 &&
                                        ` · ${new Date(queueHealth.last_write_failure_at * 1000).toLocaleString('zh-CN')}`}
                                </span>
                            )}
                            {queueHealth.dropped_total === 0 && queueHealth.write_failure_total === 0 && (
                                <span className="text-muted-foreground">{t('log.queueHealth.healthy')}</span>
                            )}
                        </div>
                    )}
                </div>
            </div>

            {/* 压缩数据库（仅 SQLite；MySQL/PostgreSQL 不显示）。独立组件：自带查询/变更，不和本卡的设置保存混在一起。 */}
            <DBCompactRow />

            {/* 清空历史日志 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Trash2 className="h-5 w-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('log.clear.label')}</span>
                </div>
                <Button
                    variant="destructive"
                    size="sm"
                    onClick={() => setClearOpen(true)}
                    disabled={isClearing}
                    className="rounded-xl"
                >
                    {isClearing ? t('log.clear.clearing') : t('log.clear.button')}
                </Button>
                <Dialog open={clearOpen} onOpenChange={(open) => { if (!isClearing) setClearOpen(open); }}>
                    <DialogContent>
                        <DialogHeader>
                            <DialogTitle>{t('log.clear.label')}</DialogTitle>
                            <DialogDescription>{t('log.clear.confirm')}</DialogDescription>
                        </DialogHeader>
                        <DialogFooter>
                            <Button variant="outline" disabled={isClearing} onClick={() => setClearOpen(false)}>{t('log.status.cancel')}</Button>
                            <SlideConfirm
                                label={isClearing ? t('log.clear.clearing') : t('log.clear.button')}
                                onConfirm={handleClearLogs}
                                disabled={isClearing}
                                className="w-full sm:w-64"
                            />
                        </DialogFooter>
                    </DialogContent>
                </Dialog>
            </div>
        </div>
    );

    // 上游错误自动救援：与日志无关，单独成卡放到「转发与容错」。
    const rescueCard = (
        <div className="rounded-3xl border border-border bg-card p-6 space-y-6">
            <h2 className="text-lg font-bold text-card-foreground flex items-center gap-2">
                <LifeBuoy className="h-5 w-5" />
                {t('log.rescue.title')}
            </h2>
            <div className="space-y-4 rounded-2xl bg-surface-region p-4" data-slot="region">
                <div className="flex items-center justify-between gap-4">
                    <div className="flex flex-col gap-1">
                        <span className="text-sm font-medium" title={t('log.intervention.description')}>{t('log.intervention.label')}</span>
                    </div>
                    <Switch
                        checked={interventionEnabled}
                        onCheckedChange={handleInterventionEnabledChange}
                    />
                </div>
                <div className="flex items-center justify-between gap-4 pt-2">
                    <div className="flex flex-col gap-1">
                        <span className="text-sm font-medium" title={t('log.noBreaker.hint')}>{t('log.noBreaker.label')}</span>
                    </div>
                    <Input
                        type="number"
                        min="0"
                        max="300"
                        value={noBreakerRetryBudget}
                        onChange={(e) => setNoBreakerRetryBudget(e.target.value)}
                        onBlur={handleNoBreakerRetryBudgetSave}
                        className="w-28 shrink-0 rounded-xl sm:w-32"
                    />
                </div>
            </div>
        </div>
    );

    if (section === 'log') return logCard;
    if (section === 'rescue') return rescueCard;
    return (
        <>
            {logCard}
            {rescueCard}
        </>
    );
}
