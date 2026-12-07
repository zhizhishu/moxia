'use client';

import { X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { User } from '@/api/endpoints/user';
import { DialogTitle } from '@/components/ui/dialog';
import { formatDateShort } from './shared';
import { Pill, iconBtn } from './ui-bits';

/**
 * 用户抽屉的标题栏：用户名 + 启用/停用 · 管理员 · 备注徽标，第二行 #id、邮箱、注册时间，右侧关闭。
 *
 * 从 users-mutate-drawer.tsx 原样抽出（那份文件只做「抽屉骨架 + 表单」），结构与文案逐字不变：
 * 抽出后主文件回到 500 物理行以内，页签、字段、校验都不受影响。
 */
export function UserDrawerHead({ user, onClose }: { user: User | null; onClose: () => void }) {
    const t = useTranslations('user.drawer');
    return (
        <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-4 py-4 md:px-6 md:py-5">
            <div className="min-w-0">
                <DialogTitle className="flex min-w-0 items-center gap-2">
                    <span className="truncate text-lg font-semibold">{user ? user.username : t('createTitle')}</span>
                    {user && (user.status === 'active' ? <Pill tone="ok">{t('active')}</Pill> : <Pill tone="off">{t('disabled')}</Pill>)}
                    {user?.role === 'admin' && <Pill tone="pri">{t('admin')}</Pill>}
                    {user?.note?.trim() && <Pill className="max-w-[8rem] font-normal text-muted-foreground"><span className="truncate">{user.note}</span></Pill>}
                </DialogTitle>
                {user && (
                    <div className="mt-1 truncate text-xs text-muted-foreground" title={user.register_ip ? t('registerIP', { ip: user.register_ip }) : undefined}>#{user.id}{user.email ? ` · ${user.email}${user.email_verified ? t('verified') : ''}` : ''}{user.created_at ? ` · ${t('registered', { date: formatDateShort(user.created_at) })}` : ''}</div>
                )}
            </div>
            <button type="button" className={iconBtn} aria-label={t('close')} onClick={onClose}><X className="size-4" /></button>
        </div>
    );
}
