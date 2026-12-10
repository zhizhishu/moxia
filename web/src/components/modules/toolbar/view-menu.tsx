'use client';

import { ArrowUpAZ, Clock3, LayoutGrid, List, SlidersHorizontal } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { buttonVariants } from '@/components/ui/button';
import { Menu, MenuContent, MenuItem, MenuTrigger, SubMenu } from '../../ui/menu';
import {
    useToolbarViewOptionsStore,
    type ChannelFilter,
    type ModelFilter,
    type ToolbarPage,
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

const CHANNEL_FILTER_LABEL_KEYS: Record<ChannelFilter, string> = {
    all: 'popover.filter.channel.all',
    enabled: 'popover.filter.channel.enabled',
    disabled: 'popover.filter.channel.disabled',
};
const MODEL_FILTER_LABEL_KEYS: Record<ModelFilter, string> = {
    all: 'popover.filter.model.all',
    priced: 'popover.filter.model.priced',
    free: 'popover.filter.model.free',
};

/** View options for the toolbar: layout, sort and page filter, each behind a submenu. */
export function ToolbarViewMenu({ page }: { page: ToolbarPage }) {
    const t = useTranslations('toolbar');
    const layout = useToolbarViewOptionsStore((s) => s.getLayout(page));
    const sortField = useToolbarViewOptionsStore((s) => (page === 'channel' ? s.getSortField(page) : 'name'));
    const sortOrder = useToolbarViewOptionsStore((s) => s.getSortOrder(page));
    const channelFilter = useToolbarViewOptionsStore((s) => s.channelFilter);
    const modelFilter = useToolbarViewOptionsStore((s) => s.modelFilter);
    const setLayout = useToolbarViewOptionsStore((s) => s.setLayout);
    const setSortConfig = useToolbarViewOptionsStore((s) => s.setSortConfig);
    const setSortOrder = useToolbarViewOptionsStore((s) => s.setSortOrder);
    const setChannelFilter = useToolbarViewOptionsStore((s) => s.setChannelFilter);
    const setModelFilter = useToolbarViewOptionsStore((s) => s.setModelFilter);

    const filterOptions: { value: string; label: string }[] = page === 'channel'
        ? CHANNEL_FILTER_OPTIONS.map((value) => ({ value, label: t(CHANNEL_FILTER_LABEL_KEYS[value]) }))
        : MODEL_FILTER_OPTIONS.map((value) => ({ value, label: t(MODEL_FILTER_LABEL_KEYS[value]) }));
    const activeFilter = page === 'channel' ? channelFilter : modelFilter;

    const handleFilterChange = (value: string) => {
        switch (page) {
            case 'channel':
                setChannelFilter(value as ChannelFilter);
                break;
            case 'model':
                setModelFilter(value as ModelFilter);
                break;
        }
    };

    return (
        <Menu>
            <MenuTrigger
                aria-label={t('popover.ariaLabel')}
                className={buttonVariants({
                    variant: 'ghost',
                    size: 'icon',
                    className: 'rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground',
                })}
            >
                <SlidersHorizontal className="size-4 transition-colors duration-300" />
            </MenuTrigger>
            <MenuContent align="end">
                <SubMenu icon={<LayoutGrid className="size-4" />} label={t('popover.layout')}>
                    <MenuItem checked={layout === 'grid'} onSelect={() => setLayout(page, 'grid')}>
                        {t('popover.grid')}
                    </MenuItem>
                    <MenuItem checked={layout === 'list'} onSelect={() => setLayout(page, 'list')}>
                        {t('popover.list')}
                    </MenuItem>
                </SubMenu>

                <SubMenu icon={<ArrowUpAZ className="size-4" />} label={t('popover.sort')}>
                    {page === 'channel' ? COMBINED_SORT_OPTIONS.map((option) => (
                        <MenuItem
                            key={option.value}
                            icon={option.field === 'name' ? <ArrowUpAZ className="size-4" /> : <Clock3 className="size-4" />}
                            checked={sortField === option.field && sortOrder === option.order}
                            onSelect={() => {
                                if (page === 'channel') setSortConfig(page, option.field, option.order);
                            }}
                        >
                            {t(option.labelKey)}
                        </MenuItem>
                    )) : (
                        <>
                            <MenuItem checked={sortOrder === 'asc'} onSelect={() => setSortOrder(page, 'asc')}>
                                {t('popover.nameAsc')}
                            </MenuItem>
                            <MenuItem checked={sortOrder === 'desc'} onSelect={() => setSortOrder(page, 'desc')}>
                                {t('popover.nameDesc')}
                            </MenuItem>
                        </>
                    )}
                </SubMenu>

                <SubMenu icon={<List className="size-4" />} label={t('popover.filter.title')}>
                    {filterOptions.map((option) => (
                        <MenuItem
                            key={option.value}
                            checked={activeFilter === option.value}
                            onSelect={() => handleFilterChange(option.value)}
                        >
                            {option.label}
                        </MenuItem>
                    ))}
                </SubMenu>
            </MenuContent>
        </Menu>
    );
}
