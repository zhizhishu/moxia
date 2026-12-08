'use client';

import { memo, type ReactNode } from 'react';
import { SlidersHorizontal } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { cn } from '@/lib/utils';

type MediaTaskMobileFilterProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    hasActiveFilter: boolean;
    children: ReactNode;
};

/**
 * 手机端「更多筛选」入口 + 底部弹层。文案走 log.list 已有的筛选键；
 * memo 让任务轮询引起的父级重渲染不重复触发这个纯壳组件。
 */
export const MediaTaskMobileFilter = memo(function MediaTaskMobileFilter({
    open,
    onOpenChange,
    hasActiveFilter,
    children,
}: MediaTaskMobileFilterProps) {
    const t = useTranslations('log.list');
    return (
        <>
            <Button
                variant="outline"
                size="icon"
                onClick={() => onOpenChange(!open)}
                aria-expanded={open}
                aria-haspopup="dialog"
                aria-label={open ? t('filtersToggleAriaOn') : t('filtersToggleAriaOff')}
                title={open ? t('filtersToggleOn') : t('filtersToggleOff')}
                className={cn('size-11 shrink-0 rounded-lg md:hidden', (open || hasActiveFilter) && 'border-primary/40 bg-primary/10 text-primary')}
            >
                <SlidersHorizontal className="size-4" />
            </Button>
            <Dialog open={open} onOpenChange={onOpenChange}>
                <DialogContent className="max-md:top-auto max-md:bottom-0 max-md:max-h-[85dvh] max-md:max-w-full max-md:translate-y-0 max-md:rounded-b-none max-md:rounded-t-2xl max-md:pb-[max(1rem,env(safe-area-inset-bottom))] [&_[data-slot=dialog-close]]:size-11">
                    <DialogHeader className="max-md:pr-12"><DialogTitle className="text-sm">{t('filtersTitle')}</DialogTitle></DialogHeader>
                    <div className="flex min-w-0 flex-col gap-3">{children}</div>
                </DialogContent>
            </Dialog>
        </>
    );
});
