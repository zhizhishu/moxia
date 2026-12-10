'use client';

import { Ban, ChartColumn, CircleCheck, Copy, Ellipsis, Logs, ShieldOff, Trash2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { GuestKey } from '@/api/endpoints/guest-key';
import { Menu, MenuContent, MenuItem, MenuSeparator, MenuTrigger } from '../../../ui/menu';
import { iconBtn } from '@/components/modules/user/components/ui-bits';

export interface GuestRowHandlers {
    onEdit: (k: GuestKey) => void;
    onDetail: (k: GuestKey) => void;
    onCopy: (k: GuestKey) => void;
    onLogs: (k: GuestKey) => void;
    onToggle: (k: GuestKey) => void;
    onRevoke: (k: GuestKey) => void;
    onDelete: (k: GuestKey) => void;
}

// 行尾「⋯」：用量和 IP、请求日志、复制、停用/启用、作废、删除。已作废的只剩看和删。
export function GuestRowActions({ apiKey, handlers }: { apiKey: GuestKey; handlers: GuestRowHandlers }) {
    const t = useTranslations('keys.guest.menu');
    const revoked = (apiKey.revoked_at ?? 0) > 0;
    return (
        <Menu>
            <MenuTrigger asChild>
                <button type="button" aria-label={t('more')} className={iconBtn}>
                    <Ellipsis className="size-4" />
                </button>
            </MenuTrigger>
            <MenuContent align="end" className="w-48">
                <MenuItem icon={<ChartColumn />} onSelect={() => handlers.onDetail(apiKey)}>{t('detail')}</MenuItem>
                <MenuItem icon={<Logs />} onSelect={() => handlers.onLogs(apiKey)}>{t('logs')}</MenuItem>
                {!revoked && <MenuItem icon={<Copy />} onSelect={() => handlers.onCopy(apiKey)}>{t('copy')}</MenuItem>}
                {!revoked && (
                    <MenuItem
                        icon={apiKey.enabled ? <Ban /> : <CircleCheck />}
                        onSelect={() => handlers.onToggle(apiKey)}
                    >
                        {apiKey.enabled ? t('disable') : t('enable')}
                    </MenuItem>
                )}
                <MenuSeparator />
                {!revoked && <MenuItem destructive icon={<ShieldOff />} onSelect={() => handlers.onRevoke(apiKey)}>{t('revoke')}</MenuItem>}
                <MenuItem destructive icon={<Trash2 />} onSelect={() => handlers.onDelete(apiKey)}>{t('delete')}</MenuItem>
            </MenuContent>
        </Menu>
    );
}
