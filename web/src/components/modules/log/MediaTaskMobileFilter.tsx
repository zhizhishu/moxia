'use client';

import { memo } from 'react';
import { RefreshCw, RotateCcw } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';

type MediaTaskRailActionsProps = {
    isFetching: boolean;
    canReset: boolean;
    refreshLabel: string;
    onRefresh: () => void;
    onReset: () => void;
};

/**
 * 任务页筛选排右侧的「刷新 / 重置」动作壳（Track14：文件名沿用历史 MediaTaskMobileFilter）。
 *
 * 以前这里是手机「更多筛选」弹层入口；筛选控件现在全部内联在 MediaTaskPanel 的同一块栅格里，
 * 弹层和重复控件一并删掉，只留下这排动作按钮。文案走 log.list 已有键（reset），
 * 刷新文案由 Panel 以 mediaTasks.refresh 传入，不再新增语言包键。
 *
 * memo：这排按钮是纯展示壳，props 相等时跳过重渲染；父级传入的回调是内联的，
 * 所以是否真的跳过取决于这次 props 比较的结果，不额外承诺。
 */
export const MediaTaskMobileFilter = memo(function MediaTaskMobileFilter({
    isFetching,
    canReset,
    refreshLabel,
    onRefresh,
    onReset,
}: MediaTaskRailActionsProps) {
    const t = useTranslations('log.list');
    return (
        <div data-media-task-actions className="flex shrink-0 items-center gap-2">
            <Button
                variant="ghost"
                size="icon"
                onClick={onRefresh}
                disabled={isFetching}
                title={refreshLabel}
                aria-label={refreshLabel}
                className="h-9 w-9 rounded-lg border border-border bg-background text-muted-foreground hover:text-foreground dark:bg-card"
            >
                <RefreshCw className={cn('size-4', isFetching && 'animate-spin')} />
            </Button>
            {canReset && (
                <Button variant="outline" onClick={onReset} className="h-9 rounded-lg px-2 text-xs">
                    <RotateCcw className="size-3.5" />
                    {t('reset')}
                </Button>
            )}
        </div>
    );
});
