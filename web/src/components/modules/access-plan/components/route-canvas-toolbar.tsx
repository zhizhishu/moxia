'use client';

import { GitBranch, Loader2, Save, Search } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import type { RouteViewMode } from '../flow-types';
import type { RouteCanvasFilters, UnboundEntry } from '../route-canvas-projection';
import { accessPlanText } from '../text';
import { RouteUnboundEntry } from './route-unbound-popover';

// 三档视图（全部 / 按渠道 / 按模型）：文案键仍只从 text.ts 取，这里只放顺序。
const VIEW_MODES: Array<{ mode: RouteViewMode; textKey: string }> = [
    { mode: 'all', textKey: 'routes.viewAll' },
    { mode: 'channel', textKey: 'routes.viewByChannel' },
    { mode: 'mapping', textKey: 'routes.viewByModel' },
];

// 筛选下拉沿用旧的圆角胶囊几何（桌面 28px），手机仍是 44px 热区。
const filterSelectClass = 'h-7 max-w-[160px] shrink-0 rounded-full border-border/70 bg-background/60 px-2 text-xs text-foreground max-sm:min-h-11';

export type RouteCanvasToolbarProps = {
    filters: RouteCanvasFilters;
    onFiltersChange: (patch: Partial<RouteCanvasFilters>) => void;
    channelOptions: SearchableSelectOption[];
    modelOptions: SearchableSelectOption[];
    pending: {
        entries: UnboundEntry[];
        open: boolean;
        onOpenChange: (open: boolean) => void;
        onEditRequest: (requestModel: string) => void;
    };
    onOpenJson?: () => void;
    /** 手机上的「查看拓扑画布 / 返回列表」开关（md+ 不渲染）。 */
    paneToggle?: { label: string; pressed: boolean; onToggle: () => void };
    save: { disabled: boolean; busy: boolean; onSave: () => void };
    staleTargetCount: number;
    liveStatus?: import('react').ReactNode;
};

/**
 * 画布唯一一条顶栏：JSON、三档视图、筛选、搜索、待配渠道入口、保存全在同一行（窄屏自适应折行）。
 * 刻意不渲染方案名，也不渲染方案级线路数：那两样在方案栏已经各有一份，重复只会挤掉筛选。
 */
export function RouteCanvasToolbar({
    filters, onFiltersChange, channelOptions, modelOptions, pending, onOpenJson, paneToggle, save, staleTargetCount, liveStatus,
}: RouteCanvasToolbarProps) {
    const t = accessPlanText;
    return (
        <div className="flex min-w-0 flex-wrap items-center gap-2 border-b border-border/70 px-3 py-2">
            <div className="flex min-w-0 flex-wrap items-center gap-2 text-sm font-black">
                <GitBranch className="size-4 shrink-0 text-primary" />
                <span className="min-w-0 truncate">{t('routes.canvasTitle')}</span>
                {liveStatus}
                {onOpenJson ? (
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        data-compact="true"
                        className="h-6 rounded-full px-2 text-xs font-medium max-sm:min-h-0 max-sm:min-w-0"
                        onClick={() => onOpenJson?.()}
                        title={t('routes.batchButtonHint')}
                    >
                        JSON
                    </Button>
                ) : null}
                <RouteUnboundEntry
                    entries={pending.entries}
                    open={pending.open}
                    onOpenChange={pending.onOpenChange}
                    onEditRequest={pending.onEditRequest}
                />
                {staleTargetCount > 0 ? (
                    <Badge variant="secondary" className="min-w-0 max-w-full whitespace-normal break-words rounded-full text-left text-amber-600 dark:text-amber-300">
                        {t('routes.hiddenStale', { count: staleTargetCount })}
                    </Badge>
                ) : null}
                {paneToggle ? (
                    <button
                        type="button"
                        data-compact="true"
                        onClick={() => paneToggle?.onToggle()}
                        aria-pressed={paneToggle.pressed}
                        className="h-6 shrink-0 whitespace-nowrap rounded-full border border-border/70 bg-background/60 px-2 text-xs font-medium text-foreground md:hidden max-sm:h-9"
                    >
                        {paneToggle.label}
                    </button>
                ) : null}
            </div>
            <div className="flex min-w-0 flex-1 flex-wrap items-center justify-end gap-2 text-[11px] text-muted-foreground max-md:basis-full">
                <div className="inline-flex shrink-0 items-center rounded-full border border-border/70 bg-background/60 p-0.5 text-xs">
                    {VIEW_MODES.map((item) => (
                        <button
                            key={item.mode}
                            type="button"
                            data-compact="true"
                            className={cn(
                                'h-6 shrink-0 whitespace-nowrap rounded-full px-2 text-xs font-medium transition-colors',
                                filters.viewMode === item.mode ? 'bg-card text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'
                            )}
                            onClick={() => onFiltersChange({ viewMode: item.mode })}
                        >
                            {t(item.textKey)}
                        </button>
                    ))}
                </div>

                {filters.viewMode === 'channel' ? (
                    <SearchableSelect
                        value={filters.channelId}
                        onValueChange={(value) => onFiltersChange({ channelId: value })}
                        ariaLabel={t('routes.filterChannel')}
                        placeholder={t('routes.filterChannelAll')}
                        searchPlaceholder={t('routes.filterChannel')}
                        className={filterSelectClass}
                        options={channelOptions}
                    />
                ) : null}

                {filters.viewMode === 'mapping' ? (
                    <SearchableSelect
                        value={filters.model}
                        onValueChange={(value) => onFiltersChange({ model: value })}
                        ariaLabel={t('routes.filterModel')}
                        placeholder={t('routes.filterModelAll')}
                        searchPlaceholder={t('routes.filterModel')}
                        className={filterSelectClass}
                        options={modelOptions}
                    />
                ) : null}

                <div className="relative w-full min-w-0 max-sm:min-w-32 max-sm:flex-1 sm:w-auto sm:min-w-[10rem] sm:flex-1 sm:max-w-[14rem] lg:w-44 lg:flex-none">
                    <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                    <input
                        value={filters.query}
                        onChange={(event) => onFiltersChange({ query: event.target.value })}
                        placeholder={t('routes.searchPlaceholder')}
                        className="h-7 w-full min-w-0 rounded-full border border-border/70 bg-background/60 pl-7 pr-2 text-xs text-foreground outline-none focus:border-primary/50"
                    />
                </div>

                <Button
                    type="button"
                    size="sm"
                    className="shrink-0 rounded-xl"
                    disabled={save.disabled}
                    onClick={() => save.onSave()}
                >
                    {save.busy ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                    <span className="min-w-0 truncate">{t('actions.save')}</span>
                </Button>
            </div>
        </div>
    );
}
