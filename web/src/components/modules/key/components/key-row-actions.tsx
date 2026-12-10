'use client';

import { Ban, BookOpen, ChartColumn, CircleCheck, Copy, Ellipsis, Logs, Trash2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { APIKey } from '@/api/endpoints/apikey';
import { cn } from '@/lib/utils';
import { Menu, MenuContent, MenuItem, MenuSeparator, MenuTrigger, SubMenu } from '../../../ui/menu';
import { iconBtn } from '@/components/modules/user/components/ui-bits';

export interface KeyRowHandlers {
    onEdit: (key: APIKey, tab?: 'settings' | 'usage') => void;
    onGuide: (key: APIKey) => void;
    onToggle: (key: APIKey) => void;
    onCopy: (key: APIKey) => void;
    onViewLogs: (key: APIKey) => void;
    onDelete: (key: APIKey) => void;
}

// 行尾「⋯」：复制完整 Key、查看 ›（接入说明/看用量/看它的请求）、停用/启用、删除。
export function KeyRowActions({ apiKey, handlers, className }: { apiKey: APIKey; handlers: KeyRowHandlers; className?: string }) {
    const t = useTranslations('keys.menu');
    return (
        <Menu>
            <MenuTrigger asChild>
                <button type="button" aria-label={t('more')} className={cn(iconBtn, className)}>
                    <Ellipsis className="size-4" />
                </button>
            </MenuTrigger>
            <MenuContent align="end" className="w-48">
                <MenuItem icon={<Copy />} onSelect={() => handlers.onCopy(apiKey)}>{t('copy')}</MenuItem>
                <SubMenu icon={<BookOpen />} label={t('viewGroup')}>
                    <MenuItem icon={<BookOpen />} onSelect={() => handlers.onGuide(apiKey)}>{t('guide')}</MenuItem>
                    <MenuItem icon={<ChartColumn />} onSelect={() => handlers.onEdit(apiKey, 'usage')}>{t('usage')}</MenuItem>
                    <MenuItem icon={<Logs />} onSelect={() => handlers.onViewLogs(apiKey)}>{t('logs')}</MenuItem>
                </SubMenu>
                <MenuItem
                    icon={apiKey.enabled ? <Ban /> : <CircleCheck />}
                    onSelect={() => handlers.onToggle(apiKey)}
                >
                    {apiKey.enabled ? t('disable') : t('enable')}
                </MenuItem>
                <MenuSeparator />
                <MenuItem destructive icon={<Trash2 />} onSelect={() => handlers.onDelete(apiKey)}>{t('delete')}</MenuItem>
            </MenuContent>
        </Menu>
    );
}
