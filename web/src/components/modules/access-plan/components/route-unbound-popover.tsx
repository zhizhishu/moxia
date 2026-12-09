'use client';

import { ChevronDown } from 'lucide-react';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';
import { matchedUnboundCount, type UnboundEntry } from '../route-canvas-projection';
import { accessPlanText } from '../text';

export type RouteUnboundListProps = {
    entries: UnboundEntry[];
    /** 点某个模型：直接进原有编辑弹窗（这里只转手，不自己造第二套编辑 UI）。 */
    onPick: (requestModel: string) => void;
};

/** 待配模型清单：顶栏 Popover 与空态入口共用这一份渲染，「所有模型都能从这里打开」。 */
export function RouteUnboundList({ entries, onPick }: RouteUnboundListProps) {
    const t = accessPlanText;
    return (
        <div className="flex flex-col gap-1">
            <div className="px-1 pb-1 text-[11px] leading-snug text-muted-foreground">{t('routes.unboundHint')}</div>
            {entries.map(({ row, matched }) => (
                <button
                    key={row.requestKey || row.requestModel}
                    type="button"
                    data-compact="true"
                    title={matched ? t('routes.unboundMatchedHint') : row.requestModel}
                    className={cn(
                        'flex w-full min-w-0 items-center justify-between gap-2 rounded-lg border px-2 py-1 text-left transition-colors max-sm:min-h-11 max-sm:py-2',
                        matched ? 'border-amber-500/60 bg-amber-500/10' : 'border-transparent hover:bg-muted',
                    )}
                    onClick={() => onPick(row.requestModel)}
                >
                    <span className="min-w-0 flex-1">
                        {/* 模型名一个字都不缩：完整 requestModel 换行显示，title 里也是全名。 */}
                        <span className="block break-all font-mono text-[11px] font-semibold text-foreground">{row.requestModel}</span>
                        <span className="mt-0.5 block text-[10px] text-amber-700 dark:text-amber-300">{t('routes.unboundChannel')}</span>
                    </span>
                    {/* 右侧是明确动作，不只写状态：这一行点下去就进原有弹窗补渠道。 */}
                    <span className="shrink-0 whitespace-nowrap rounded-full border border-amber-500/50 px-1.5 text-[10px] text-amber-700 dark:text-amber-300">
                        {t('routes.addOrEditChannel')}
                    </span>
                </button>
            ))}
        </div>
    );
}

export type RouteUnboundEntryProps = {
    entries: UnboundEntry[];
    open: boolean;
    onOpenChange: (open: boolean) => void;
    onEditRequest: (requestModel: string) => void;
};

/** 顶栏唯一一枚琥珀点入口：零个待配时整块 null（不占位、不渲染空 Popover）。 */
export function RouteUnboundEntry({ entries, open, onOpenChange, onEditRequest }: RouteUnboundEntryProps) {
    const t = accessPlanText;
    if (entries.length === 0) return null;
    const count = entries.length;
    const matched = matchedUnboundCount(entries);
    return (
        <Popover open={open} onOpenChange={onOpenChange}>
            <PopoverTrigger asChild>
                <button
                    type="button"
                    data-compact="true"
                    aria-label={t('routes.unboundEntry', { count })}
                    title={t('routes.unboundHint')}
                    className="inline-flex h-7 min-w-0 max-w-[16rem] shrink items-center gap-1 rounded-full border border-amber-500/60 bg-amber-500/10 px-2 text-xs font-medium text-amber-700 hover:bg-amber-500/20 dark:text-amber-300 max-sm:min-h-11 max-sm:min-w-0"
                >
                    <span className="size-1.5 shrink-0 rounded-full bg-amber-500" />
                    <span className="min-w-0 truncate">{t('routes.unboundEntry', { count })}</span>
                    {matched > 0 ? <span className="shrink-0 opacity-80">{t('routes.unboundMatch', { count: matched })}</span> : null}
                    <ChevronDown className="size-3 shrink-0" />
                </button>
            </PopoverTrigger>
            <PopoverContent align="end" className="max-h-[min(60vh,var(--radix-popover-content-available-height))] w-[min(20rem,calc(100vw-1rem))] overflow-y-auto overscroll-contain p-2">
                {/* 收起后转原有弹窗：先关收纳再开编辑，避免两个浮层抢焦点。 */}
                <RouteUnboundList
                    entries={entries}
                    onPick={(requestModel) => {
                        onOpenChange(false);
                        onEditRequest(requestModel);
                    }}
                />
            </PopoverContent>
        </Popover>
    );
}
