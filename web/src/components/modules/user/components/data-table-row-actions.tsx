'use client';

import { Ban, CircleCheck, Ellipsis, KeyRound, Logs, ShieldCheck, ShieldOff, Trash2, Wallet } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { User } from '@/api/endpoints/user';
import { cn } from '@/lib/utils';
import { Menu, MenuContent, MenuItem, MenuSeparator, MenuTrigger, SubMenu } from '../../../ui/menu';
import { iconBtn } from './ui-bits';

export interface UserRowHandlers {
    onEdit: (user: User, tab?: 'profile' | 'usage' | 'access' | 'client') => void;
    onBalance: (user: User) => void;
    onToggleStatus: (user: User) => void;
    onToggleRole: (user: User) => void;
    onResetPassword: (user: User) => void;
    onViewLogs: (user: User) => void;
    onDelete: (user: User) => void;
}

// 行尾「⋯」菜单（new-api 的 data-table-row-actions）：调整余额、状态与权限 ›、看他的日志、删除。
export function DataTableRowActions({ user, handlers, className }: { user: User; handlers: UserRowHandlers; className?: string }) {
    const t = useTranslations('user.menu');
    const tTable = useTranslations('user.table');
    return (
        <Menu>
            <MenuTrigger asChild>
                <button type="button" aria-label={t('more')} onKeyDown={(e) => e.stopPropagation()} className={cn(iconBtn, className)}>
                    <Ellipsis className="size-4" />
                </button>
            </MenuTrigger>
            <MenuContent align="end" className="w-52">
                <MenuItem icon={<Wallet />} onSelect={() => handlers.onBalance(user)}>{tTable('adjustBalance')}</MenuItem>
                <SubMenu icon={<ShieldCheck />} label={t('statusGroup')}>
                    <MenuItem
                        icon={user.status === 'active' ? <Ban /> : <CircleCheck />}
                        onSelect={() => handlers.onToggleStatus(user)}
                    >
                        {user.status === 'active' ? t('disable') : t('enable')}
                    </MenuItem>
                    <MenuItem
                        icon={user.role === 'admin' ? <ShieldOff /> : <ShieldCheck />}
                        onSelect={() => handlers.onToggleRole(user)}
                    >
                        {user.role === 'admin' ? t('makeUser') : t('makeAdmin')}
                    </MenuItem>
                    <MenuItem icon={<KeyRound />} onSelect={() => handlers.onResetPassword(user)}>{t('resetPassword')}</MenuItem>
                </SubMenu>
                <MenuItem icon={<Logs />} onSelect={() => handlers.onViewLogs(user)}>{t('viewLogs')}</MenuItem>
                <MenuSeparator />
                <MenuItem destructive icon={<Trash2 />} onSelect={() => handlers.onDelete(user)}>{t('delete')}</MenuItem>
            </MenuContent>
        </Menu>
    );
}
