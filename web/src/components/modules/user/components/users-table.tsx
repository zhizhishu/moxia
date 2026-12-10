'use client';

import { Pencil, Wallet } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { User, UserAccessSummary } from '@/api/endpoints/user';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { UserUsageSummary } from '@/api/endpoints/stats';
import { SafeText } from '@/components/common/SafeText';
import { cn } from '@/lib/utils';
import { IntentActions, INTENT_ROW } from '../../../ui/intent-actions';
import { formatUSD } from '../lib/balance-preview';
import { formatCount } from '../lib/format';
import { CardCell, planLabel, userPlans } from './shared';
import { userMasterPlanID } from '../lib/user-filters';
import { DataTableRowActions, type UserRowHandlers } from './data-table-row-actions';
import { Checkbox, Pill, iconBtn } from './ui-bits';
import { AccessCell } from './user-access';

const th = 'h-10 px-2 text-left align-middle text-xs font-medium whitespace-nowrap text-muted-foreground';
const td = 'px-2 py-3 align-middle';
// 表可以横向溢出时，行尾操作列必须整格钉在右侧，不能被裁掉一半。
const stickyActions = 'sticky right-0 z-[var(--z-sticky)] w-28 bg-card pl-2 pr-4 shadow-[-8px_0_8px_-8px_rgb(0_0_0/0.08)]';

export function UsersTable({ users, plans, usage, access, nowSec, selected, onSelect, onSelectPage, handlers }: {
    users: User[];
    plans: AccessPlan[];
    usage: Map<number, UserUsageSummary>;
    access: Map<number, UserAccessSummary>;
    nowSec: number;
    selected: Set<number>;
    onSelect: (id: number, on: boolean) => void;
    onSelectPage: (on: boolean) => void;
    handlers: UserRowHandlers;
}) {
    const t = useTranslations('user');
    const enabledPlanCount = plans.filter((p) => p.enabled).length;
    const pageSelected = users.filter((u) => selected.has(u.id)).length;
    return (
        <table className="w-full text-sm">
            <thead>
                <tr className="border-b border-border/70">
                    <th className={cn(th, 'w-10 pl-4 pr-0')}>
                        <Checkbox
                            checked={users.length > 0 && pageSelected === users.length}
                            indeterminate={pageSelected > 0 && pageSelected < users.length}
                            onChange={(on) => onSelectPage(on)}
                            label={t('table.selectPage')}
                        />
                    </th>
                    <th className={th}>{t('table.user')}</th>
                    <th className={th}>{t('table.status')}</th>
                    <th className={th}>{t('table.balance')}</th>
                    <th className={th}>{t('table.card')}</th>
                    <th className={th}>{t('table.plans')}</th>
                    <th className={th}>{t('table.master')}</th>
                    <th className={th}>{t('table.usage')}</th>
                    <th className={th}>{t('table.lastRelay')}</th>
                    <th className={cn(th, stickyActions)}><span className="sr-only">{t('table.actions')}</span></th>
                </tr>
            </thead>
            <tbody>
                {users.map((u) => {
                    const dim = u.status !== 'active' ? 'opacity-60' : '';
                    const isSel = selected.has(u.id);
                    const used = usage.get(u.id);
                    const ups = userPlans(u, plans);
                    const masterID = userMasterPlanID(u);
                    const master = masterID > 0 ? ups.find((p) => p.id === masterID) : undefined;
                    // 只有「确实持有全部启用方案」才折叠成「全部方案」，否则要把持有的档名一个个列出来。
                    const holdsAllEnabled = ups.length > 1 && enabledPlanCount > 0 && plans.filter((p) => p.enabled).every((p) => ups.some((up) => up.id === p.id));
                    const allPlanTitles = ups.map(planLabel).join(' · ');
                    return (
                        <tr key={u.id} data-user-row={u.id} className={cn(INTENT_ROW, 'border-b border-border/70 transition-colors last:border-b-0 hover:bg-muted/30', isSel && 'bg-primary/5')}>
                            <td className={cn(td, 'w-10 pl-4 pr-0')}>
                                <Checkbox checked={isSel} onChange={(on) => onSelect(u.id, on)} label={t('table.selectRow', { name: u.username })} />
                            </td>
                            <td className={cn(td, dim, 'max-w-[12rem]')}>
                                <div className="flex min-w-0 items-center gap-2">
                                    <button type="button" onClick={() => handlers.onEdit(u)} className="min-w-0 truncate font-medium hover:underline">
                                        <SafeText value={u.username} />
                                    </button>
                                    {u.role === 'admin' && <Pill tone="pri" className="shrink-0">{t('role.admin')}</Pill>}
                                    {u.note?.trim() && <Pill className="max-w-[5rem] font-normal text-muted-foreground" title={u.note}><span className="truncate">{u.note}</span></Pill>}
                                </div>
                                <div className="mt-1 truncate text-xs text-muted-foreground">{u.email?.trim() || t('table.noEmail')}</div>
                            </td>
                            <td className={cn(td, dim)}>
                                {u.status === 'active' ? <Pill tone="ok">{t('status.active')}</Pill> : <Pill tone="off">{t('status.disabled')}</Pill>}
                            </td>
                            <td className={cn(td, dim, 'tabular-nums whitespace-nowrap')}>
                                {u.role === 'admin'
                                    ? <span className="text-muted-foreground">{t('table.notCharged')}</span>
                                    : <span className="font-medium">{formatUSD(u.balance)}</span>}
                            </td>
                            <td className={cn(td, dim)}><CardCell user={u} nowSec={nowSec} /></td>
                            <td className={cn(td, dim)}>
                                <div className="flex max-w-[8rem] flex-nowrap items-center gap-1">
                                    {ups.length === 0 ? <span className="text-xs text-muted-foreground">—</span> : holdsAllEnabled ? (
                                        <Pill className="font-normal" title={allPlanTitles}>{t('table.allPlans')}</Pill>
                                    ) : (
                                        <>
                                            <Pill className="font-normal" title={allPlanTitles}>
                                                <span className="truncate">{planLabel(ups[0])}</span>
                                            </Pill>
                                            {ups.length > 1 && <Pill className="font-normal text-muted-foreground" title={allPlanTitles}>{`+${ups.length - 1}`}</Pill>}
                                        </>
                                    )}
                                </div>
                            </td>
                            <td className={cn(td, dim)} data-user-master={masterID}>
                                {masterID <= 0
                                    ? <Pill tone="outline" title={t('table.masterPendingTip')}>{t('table.masterPending')}</Pill>
                                    : <Pill className="max-w-[8rem]" tone={master && master.enabled === false ? 'off' : 'pri'} title={master ? planLabel(master) : `#${masterID}`}>
                                        <span className="min-w-0 truncate">{master ? planLabel(master) : `#${masterID}`}</span>
                                    </Pill>}
                            </td>
                            <td className={cn(td, dim, 'text-xs tabular-nums whitespace-nowrap')}>
                                <div className="font-medium text-foreground">{formatUSD(used?.total_cost ?? 0)}</div>
                                <div className="mt-1 text-muted-foreground">{t('table.times', { n: formatCount((used?.request_success ?? 0) + (used?.request_failed ?? 0)) })}</div>
                            </td>
                            <td className={cn(td, dim, 'text-xs')}>
                                <AccessCell user={u} summary={access.get(u.id)} nowSec={nowSec} onOpen={() => handlers.onEdit(u, 'access')} />
                            </td>
                            <td className={cn(td, stickyActions)}>
                                <div className="flex items-center justify-end gap-1">
                                    <button type="button" className={iconBtn} aria-label={t('table.edit')} title={t('table.edit')} onClick={() => handlers.onEdit(u)}>
                                        <Pencil className="size-4" />
                                    </button>
                                    <IntentActions className="justify-end">
                                        <button type="button" className={iconBtn} aria-label={t('table.adjustBalance')} title={t('table.adjustBalance')} onClick={() => handlers.onBalance(u)}>
                                            <Wallet className="size-4" />
                                        </button>
                                        <DataTableRowActions user={u} handlers={handlers} />
                                    </IntentActions>
                                </div>
                            </td>
                        </tr>
                    );
                })}
            </tbody>
        </table>
    );
}
