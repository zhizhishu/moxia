'use client';

import type { ReactNode } from 'react';
import { Search, Ticket } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { cn } from '@/lib/utils';
import type { CardState, StatusFilter, UserFilters, UserRoleValue } from '../lib/user-filters';
import { FacetFilter } from './facet-filter';
import { planLabel } from './shared';
import { Seg, btn, chip, chipOn } from './ui-bits';

const CARD_STATES: CardState[] = ['active', 'soon', 'exhausted', 'expired', 'none'];

export function useCardOptions() {
    const t = useTranslations('user.cardFilter');
    return CARD_STATES.map((value) => ({ value, label: t(value) }));
}

// 工具条：全部/启用/停用（带人数）· 搜索 · 角色 / 方案 / 月卡 筛选。
// 手机：筛选项默认收起，开关在页面搜索行里；展开后是两行胶囊 + 兑换码（不再横向滚一排）。
export function UsersToolbar({ filters, setFilters, counts, plans, mobile, open = false, onRedeem }: {
    filters: UserFilters;
    setFilters: (f: UserFilters) => void;
    counts: { all: number; active: number; disabled: number };
    plans: AccessPlan[];
    mobile?: boolean;
    /** 手机筛选面板是否展开。 */
    open?: boolean;
    /** 手机筛选面板里的兑换码入口。 */
    onRedeem?: () => void;
}) {
    const t = useTranslations('user');
    const cardOptions = useCardOptions();
    const planOptions = plans.map((p) => ({ value: p.id, label: planLabel(p) }));
    const roleOptions: { value: UserRoleValue; label: string }[] = [
        { value: 'user', label: t('role.user') },
        { value: 'admin', label: t('role.admin') },
    ];
    const statusOptions: { value: StatusFilter; label: ReactNode }[] = (['all', 'active', 'disabled'] as const).map((v) => ({
        value: v,
        label: <>{t(`toolbar.${v}`)}<span className="ml-1 text-xs tabular-nums text-muted-foreground">{counts[v]}</span></>,
    }));

    if (mobile) {
        if (!open) return null;
        // 手机上每个可点胶囊 44px 高；一行放不下就自然换行，不靠横向滚动夹住内容。
        const chipCls = 'h-11 shrink-0 px-3 text-[13px]';
        return (
            <div className="space-y-3 rounded-2xl border border-border/70 bg-muted/20 p-3">
                <div className="flex flex-wrap gap-2">
                    {(['all', 'active', 'disabled'] as const).map((v) => (
                        <button key={v} type="button" onClick={() => setFilters({ ...filters, status: v })} className={cn(chip, chipCls, filters.status === v && chipOn)}>
                            {t(`toolbar.${v}`)} <span className="tabular-nums">{counts[v]}</span>
                        </button>
                    ))}
                </div>
                <div className="flex flex-wrap gap-2">
                    <FacetFilter title={t('toolbar.role')} options={roleOptions} selected={filters.roles} onChange={(roles) => setFilters({ ...filters, roles })} className={chipCls} />
                    <FacetFilter title={t('toolbar.plan')} options={planOptions} selected={filters.planIDs} onChange={(planIDs) => setFilters({ ...filters, planIDs })} className={chipCls} />
                    <FacetFilter title={t('toolbar.card')} options={cardOptions} selected={filters.cards} onChange={(cards) => setFilters({ ...filters, cards })} className={chipCls} />
                </div>
                {onRedeem && (
                    <button type="button" className={cn(btn, 'h-11 w-full justify-center')} onClick={onRedeem}>
                        <Ticket className="size-4" />{t('page.redeem')}
                    </button>
                )}
            </div>
        );
    }

    return (
        <div className="flex flex-wrap items-center gap-2 border-b border-border/70 p-4">
            <Seg glide value={filters.status} options={statusOptions} onChange={(status) => setFilters({ ...filters, status })} />
            <label className="flex h-9 w-64 items-center gap-2 rounded-xl border border-input bg-background px-3 text-sm focus-within:border-ring">
                <Search className="size-4 shrink-0 text-muted-foreground" />
                <input
                    value={filters.search}
                    onChange={(e) => setFilters({ ...filters, search: e.target.value })}
                    placeholder={t('toolbar.searchPlaceholder')}
                    className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted-foreground"
                />
            </label>
            <FacetFilter title={t('toolbar.role')} options={roleOptions} selected={filters.roles} onChange={(roles) => setFilters({ ...filters, roles })} />
            <FacetFilter title={t('toolbar.plan')} options={planOptions} selected={filters.planIDs} onChange={(planIDs) => setFilters({ ...filters, planIDs })} />
            <FacetFilter title={t('toolbar.card')} options={cardOptions} selected={filters.cards} onChange={(cards) => setFilters({ ...filters, cards })} />
        </div>
    );
}
