'use client';

import { useState } from 'react';
import { ArrowUpAZ, Clock3, LayoutGrid, List, Plus, Search, SlidersHorizontal, X } from 'lucide-react';
import { motion, AnimatePresence } from 'motion/react';
import {
    MorphingDialog,
    MorphingDialogTrigger,
    MorphingDialogContainer,
    MorphingDialogContent,
} from '@/components/ui/morphing-dialog';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { buttonVariants } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { useNavStore, type NavItem } from '../navbar/nav-store';
import { CreateDialogContent as ChannelCreateContent } from '@/components/modules/channel/Create';
import { CreateDialogContent as ModelCreateContent } from '@/components/modules/model/Create';
import { useTranslations } from 'next-intl';
import { useSearchStore } from './search-store';
import {
    useToolbarViewOptionsStore,
    TOOLBAR_PAGES,
    type ToolbarPage,
    type ChannelFilter,
    type ModelFilter,
    type ToolbarSortField,
    type ToolbarSortOrder,
} from './view-options-store';

const CHANNEL_FILTER_OPTIONS: ChannelFilter[] = ['all', 'enabled', 'disabled'];
const MODEL_FILTER_OPTIONS: ModelFilter[] = ['all', 'priced', 'free'];
type CombinedSortOption = {
    value: `${ToolbarSortField}-${ToolbarSortOrder}`;
    field: ToolbarSortField;
    order: ToolbarSortOrder;
    labelKey: string;
};
const COMBINED_SORT_OPTIONS: readonly CombinedSortOption[] = [
    { value: 'name-asc', field: 'name', order: 'asc', labelKey: 'popover.nameAsc' },
    { value: 'name-desc', field: 'name', order: 'desc', labelKey: 'popover.nameDesc' },
    { value: 'created-asc', field: 'created', order: 'asc', labelKey: 'popover.createdAsc' },
    { value: 'created-desc', field: 'created', order: 'desc', labelKey: 'popover.createdDesc' },
] as const;

function isToolbarPage(item: NavItem): item is ToolbarPage {
    return (TOOLBAR_PAGES as readonly NavItem[]).includes(item);
}

function CreateDialogContent({ activeItem }: { activeItem: ToolbarPage }) {
    switch (activeItem) {
        case 'channel':
            return <ChannelCreateContent />;
        case 'model':
            return <ModelCreateContent />;
    }
}

export function Toolbar() {
    const t = useTranslations('toolbar');
    const { activeItem } = useNavStore();
    const toolbarItem = isToolbarPage(activeItem) ? activeItem : null;
    const searchTerm = useSearchStore((s) => (toolbarItem ? s.searchTerms[toolbarItem] || '' : ''));
    const setSearchTerm = useSearchStore((s) => s.setSearchTerm);
    const layout = useToolbarViewOptionsStore((s) => (toolbarItem ? s.getLayout(toolbarItem) : 'grid'));
    const sortField = useToolbarViewOptionsStore((s) =>
        toolbarItem === 'channel' ? s.getSortField(toolbarItem) : 'name'
    );
    const sortOrder = useToolbarViewOptionsStore((s) => (toolbarItem ? s.getSortOrder(toolbarItem) : 'asc'));
    const setLayout = useToolbarViewOptionsStore((s) => s.setLayout);
    const setSortConfig = useToolbarViewOptionsStore((s) => s.setSortConfig);
    const setSortOrder = useToolbarViewOptionsStore((s) => s.setSortOrder);
    const channelFilter = useToolbarViewOptionsStore((s) => s.channelFilter);
    const modelFilter = useToolbarViewOptionsStore((s) => s.modelFilter);
    const setChannelFilter = useToolbarViewOptionsStore((s) => s.setChannelFilter);
    const setModelFilter = useToolbarViewOptionsStore((s) => s.setModelFilter);
    const [expandedSearchItem, setExpandedSearchItem] = useState<ToolbarPage | null>(null);
    const searchExpanded = expandedSearchItem === toolbarItem;

    if (!toolbarItem) return null;
    const showLayoutOptions = true;
    const showCombinedSortOptions = toolbarItem === 'channel';
    // The channel create dialog owns its own header/body padding (one WebKit scroll
    // owner), so only that branch drops the shell padding and gets the definite mobile
    // height. Every other module keeps the original geometry byte for byte, and
    // MorphingDialogContent's cn()/tailwind-merge still resolves the max-height it puts
    // on the shell itself.
    const createDialogClassName = toolbarItem === 'channel'
        ? 'flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] sm:h-fit sm:max-h-[calc(100dvh-3rem)] p-0 sm:p-0 w-[calc(100vw-1rem)] max-w-4xl flex-col overflow-hidden rounded-3xl bg-card text-card-foreground shadow-sm md:w-fit md:max-w-[calc(100vw-2rem)]'
        : 'flex max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-4xl flex-col overflow-hidden rounded-3xl bg-card px-4 py-4 text-card-foreground shadow-sm md:w-fit md:max-w-[calc(100vw-2rem)] md:px-6';

    const channelFilterLabelKeys: Record<ChannelFilter, string> = {
        all: 'popover.filter.channel.all',
        enabled: 'popover.filter.channel.enabled',
        disabled: 'popover.filter.channel.disabled',
    };
    const modelFilterLabelKeys: Record<ModelFilter, string> = {
        all: 'popover.filter.model.all',
        priced: 'popover.filter.model.priced',
        free: 'popover.filter.model.free',
    };

    const filterOptions = toolbarItem === 'channel'
        ? CHANNEL_FILTER_OPTIONS.map((value) => ({
            value,
            label: t(channelFilterLabelKeys[value]),
        }))
        : MODEL_FILTER_OPTIONS.map((value) => ({
            value,
            label: t(modelFilterLabelKeys[value]),
        }));

    const activeFilter = toolbarItem === 'channel'
        ? channelFilter
        : modelFilter;

    const handleFilterChange = (value: string) => {
        switch (toolbarItem) {
            case 'channel':
                setChannelFilter(value as ChannelFilter);
                break;
            case 'model':
                setModelFilter(value as ModelFilter);
                break;
        }
    };

    return (
        <AnimatePresence mode="wait">
            <motion.div
                key="toolbar"
                initial={{ opacity: 0, scale: 0.9 }}
                animate={{ opacity: 1, scale: 1 }}
                exit={{ opacity: 0, scale: 0.9 }}
                transition={{ duration: 0.2 }}
                className="flex items-center gap-2"
            >
                {/* 搜索按钮/展开框
                    移动端（<640px）：槽位/壳子 44px 高，壳子用不透明+磨砂背景浮在内容之上、
                    宽度按视口封顶并给右侧按钮留位，关闭按钮是真实的 44x44 目标。所有新增的
                    底色/模糊/阴影/层级/宽度都用 max-sm: 限定，桌面几何保持原样。 */}
                <div className="relative h-9 w-9 max-sm:h-11 max-sm:w-11">
                    {!searchExpanded ? (
                        <motion.button
                            layoutId="search-box"
                            type="button"
                            aria-label={toolbarItem === 'channel' ? '搜索渠道' : toolbarItem === 'model' ? '搜索模型' : '搜索'}
                            title={toolbarItem === 'channel' ? '搜索本页渠道' : toolbarItem === 'model' ? '搜索本页模型' : '搜索本页'}
                            onClick={() => setExpandedSearchItem(toolbarItem)}
                            className={buttonVariants({ variant: "ghost", size: "icon", className: "absolute inset-0 rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground" })}
                        >
                            <motion.span layout="position"><Search className="size-4 transition-colors duration-300" /></motion.span>
                        </motion.button>
                    ) : (
                        <motion.div
                            layoutId="search-box"
                            className="absolute right-0 top-0 flex items-center gap-2 h-9 rounded-xl border px-3 max-sm:h-11 max-sm:w-[min(calc(100vw-2rem),14rem)] max-sm:bg-popover/95 max-sm:pr-1 max-sm:shadow-sm max-sm:backdrop-blur-md max-sm:z-10"
                            transition={{ type: 'spring', stiffness: 400, damping: 30 }}
                        >
                            <motion.span layout="position"><Search className="size-4 text-muted-foreground shrink-0" /></motion.span>
                            <input
                                type="text"
                                value={searchTerm}
                                onChange={(e) => setSearchTerm(toolbarItem, e.target.value)}
                                autoFocus
                                className="w-36 bg-transparent text-base outline-none placeholder:text-muted-foreground max-sm:w-0 max-sm:min-w-0 max-sm:flex-1 sm:w-20 sm:text-sm"
                            />
                            {/* 关闭按钮：图标在移动端居中放进 44x44 的盒子，而不是缩成 16px 的点击区。 */}
                            <button
                                type="button"
                                aria-label="关闭搜索"
                                onClick={() => {
                                    setSearchTerm(toolbarItem, '');
                                    setExpandedSearchItem(null);
                                }}
                                className="p-1 rounded shrink-0 text-muted-foreground hover:text-foreground transition-colors max-sm:inline-flex max-sm:size-11 max-sm:items-center max-sm:justify-center"
                            >
                                <X className="size-3.5" />
                            </button>
                        </motion.div>
                    )}
                </div>

                <Popover>
                    <PopoverTrigger asChild>
                        <button
                            type="button"
                            aria-label={t('popover.ariaLabel')}
                            className={buttonVariants({
                                variant: 'ghost',
                                size: 'icon',
                                className: 'rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground',
                            })}
                        >
                            <SlidersHorizontal className="size-4 transition-colors duration-300" />
                        </button>
                    </PopoverTrigger>
                    <PopoverContent
                        align="center"
                        side="bottom"
                        sideOffset={8}
                        className="w-64 rounded-2xl border border-border/60 bg-card p-3 shadow-xl"
                    >
                        <div className="grid gap-3">
                            {showLayoutOptions && (
                                <div className="grid gap-2">
                                    <p className="text-xs font-medium text-muted-foreground">{t('popover.layout')}</p>
                                    <div className="grid grid-cols-2 gap-2">
                                        <button
                                            type="button"
                                            onClick={() => setLayout(toolbarItem, 'grid')}
                                            className={cn(
                                                'inline-flex h-11 min-w-0 items-center justify-center gap-2 overflow-hidden rounded-lg border px-2 text-xs font-medium leading-none transition-colors sm:h-8',
                                                layout === 'grid'
                                                    ? 'border-primary/30 bg-primary text-primary-foreground'
                                                    : 'border-border bg-muted/20 text-foreground hover:bg-muted/30'
                                            )}
                                        >
                                            <LayoutGrid className="size-3.5" />
                                            <span className="min-w-0 truncate">{t('popover.grid')}</span>
                                        </button>
                                        <button
                                            type="button"
                                            onClick={() => setLayout(toolbarItem, 'list')}
                                            className={cn(
                                                'inline-flex h-11 min-w-0 items-center justify-center gap-2 overflow-hidden rounded-lg border px-2 text-xs font-medium leading-none transition-colors sm:h-8',
                                                layout === 'list'
                                                    ? 'border-primary/30 bg-primary text-primary-foreground'
                                                    : 'border-border bg-muted/20 text-foreground hover:bg-muted/30'
                                            )}
                                        >
                                            <List className="size-3.5" />
                                            <span className="min-w-0 truncate">{t('popover.list')}</span>
                                        </button>
                                    </div>
                                </div>
                            )}

                            <div className="grid gap-2">
                                <p className="text-xs font-medium text-muted-foreground">{t('popover.sort')}</p>
                                {showCombinedSortOptions ? (
                                    <div className="grid grid-cols-2 gap-2">
                                        {COMBINED_SORT_OPTIONS.map((option) => (
                                            <button
                                                key={option.value}
                                                type="button"
                                                onClick={() => {
                                                    if (toolbarItem === 'channel') {
                                                        setSortConfig(toolbarItem, option.field, option.order);
                                                    }
                                                }}
                                                className={cn(
                                                    'inline-flex h-11 min-w-0 items-center justify-center gap-2 overflow-hidden rounded-lg border px-2 text-xs font-medium leading-none transition-colors sm:h-8',
                                                    sortField === option.field && sortOrder === option.order
                                                        ? 'border-primary/30 bg-primary text-primary-foreground'
                                                        : 'border-border bg-muted/20 text-foreground hover:bg-muted/30'
                                                )}
                                            >
                                                {option.field === 'name' ? <ArrowUpAZ className="size-3.5" /> : <Clock3 className="size-3.5" />}
                                                <span className="min-w-0 truncate">{t(option.labelKey)}</span>
                                            </button>
                                        ))}
                                    </div>
                                ) : (
                                    <div className="grid grid-cols-2 gap-2">
                                        <button
                                            type="button"
                                            onClick={() => setSortOrder(toolbarItem, 'asc')}
                                            className={cn(
                                                'inline-flex h-11 min-w-0 items-center justify-center gap-2 overflow-hidden rounded-lg border px-2 text-xs font-medium leading-none transition-colors sm:h-8',
                                                sortOrder === 'asc'
                                                    ? 'border-primary/30 bg-primary text-primary-foreground'
                                                    : 'border-border bg-muted/20 text-foreground hover:bg-muted/30'
                                            )}
                                        >
                                            <ArrowUpAZ className="size-3.5" />
                                            <span className="min-w-0 truncate">{t('popover.nameAsc')}</span>
                                        </button>
                                        <button
                                            type="button"
                                            onClick={() => setSortOrder(toolbarItem, 'desc')}
                                            className={cn(
                                                'inline-flex h-11 min-w-0 items-center justify-center gap-2 overflow-hidden rounded-lg border px-2 text-xs font-medium leading-none transition-colors sm:h-8',
                                                sortOrder === 'desc'
                                                    ? 'border-primary/30 bg-primary text-primary-foreground'
                                                    : 'border-border bg-muted/20 text-foreground hover:bg-muted/30'
                                            )}
                                        >
                                            <ArrowUpAZ className="size-3.5" />
                                            <span className="min-w-0 truncate">{t('popover.nameDesc')}</span>
                                        </button>
                                    </div>
                                )}
                            </div>

                            <div className="grid gap-2">
                                <p className="text-xs font-medium text-muted-foreground">{t('popover.filter.title')}</p>
                                <div className="grid gap-2">
                                    {filterOptions.map((option) => (
                                        <button
                                            key={option.value}
                                            type="button"
                                            onClick={() => handleFilterChange(option.value)}
                                            className={cn(
                                                'flex h-11 min-w-0 items-center overflow-hidden rounded-lg border px-2 text-left text-xs font-medium leading-none transition-colors sm:h-8',
                                                activeFilter === option.value
                                                    ? 'border-primary/30 bg-primary text-primary-foreground'
                                                    : 'border-border bg-muted/20 text-foreground hover:bg-muted/30'
                                            )}
                                        >
                                            <span className="min-w-0 truncate">{option.label}</span>
                                        </button>
                                    ))}
                                </div>
                            </div>
                        </div>
                    </PopoverContent>
                </Popover>

                {/* 创建按钮 */}
                <MorphingDialog>
                    <MorphingDialogTrigger className={buttonVariants({ variant: "ghost", size: "icon", className: "rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground" })}>
                        <Plus className="size-4 transition-colors duration-300" />
                    </MorphingDialogTrigger>

                    <MorphingDialogContainer>
                        <MorphingDialogContent className={createDialogClassName}>
                            <CreateDialogContent activeItem={toolbarItem} />
                        </MorphingDialogContent>
                    </MorphingDialogContainer>
                </MorphingDialog>
            </motion.div>
        </AnimatePresence>
    );
}

export { useSearchStore } from './search-store';
export { useToolbarViewOptionsStore } from './view-options-store';
