'use client';

import { useState } from 'react';
import { CalendarDays, Check, Loader2, Trash2, Wallet, X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { toast } from '@/components/common/Toast';
import {
    useCreateUser,
    usePatchUser,
    useResetUserPassword,
    useUserBalanceLog,
    type PatchUserRequest,
    type User,
    type UserRole,
    type UserStatus,
    type UserUsageRange,
} from '@/api/endpoints/user';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Calendar } from '@/components/ui/calendar';
import { Switch } from '@/components/ui/switch';
import { cn } from '@/lib/utils';
import { computeBalancePreview, formatUSD } from '../lib/balance-preview';
import { dateToEndOfDayUnix, daysLeft, extendExpire, nowUnix, unixToDateInput } from '../lib/format';
import { cardState, userPlanIDs } from '../lib/user-filters';
import { PlanPicker } from './plan-picker';
import { formatDateShort, useRelTime } from './shared';
import { UserUsageTab, UsageRangeSeg } from './user-usage-tab';
import { UserAccessTab } from './user-access';
import { UserLimitsPanel } from './user-limits';
import { ClientTelemetryPanel } from './user-client';
import { Bar, HelpTip, Pill, Seg, btn, btnDanger, btnPrimary, chip, iconBtn, label } from './ui-bits';

export type DrawerTab = 'profile' | 'period' | 'usage' | 'access' | 'client' | 'limits';

const input = 'flex h-9 w-full rounded-xl border border-input bg-background px-3 text-sm outline-none focus:border-ring disabled:opacity-60';

interface Draft {
    username: string;
    note: string;
    role: UserRole;
    status: UserStatus;
    password: string;
    dailyLimit: string;
    expireAt: number;
    /** 请求次数限制的单用户例外（示意 mock3-user-dialog.html）：开关 + 三个数字字符串。 */
    requestLimitEnabled: boolean;
    requestLimitWindow: string;
    requestLimitRequests: string;
    requestLimitSuccess: string;
    planIDs: number[];
    defaultPlanID?: number;
    initialBalance: string;
}

function draftFrom(user: User | null, plans: AccessPlan[]): Draft {
    const enabled = plans.filter((p) => p.enabled);
    const fallback = enabled.find((p) => p.is_default) ?? enabled[0];
    const ids = user ? userPlanIDs(user) : fallback ? [fallback.id] : [];
    return {
        username: user?.username ?? '',
        note: user?.note ?? '',
        role: user?.role ?? 'user',
        status: user?.status ?? 'active',
        password: '',
        dailyLimit: user && user.monthly_limit > 0 ? String(user.monthly_limit) : '',
        expireAt: user?.monthly_expire_at ?? 0,
        requestLimitEnabled: user?.request_limit_enabled ?? false,
        requestLimitWindow: user?.request_limit_window_minutes ? String(user.request_limit_window_minutes) : '',
        requestLimitRequests: user?.request_limit_requests ? String(user.request_limit_requests) : '',
        requestLimitSuccess: user?.request_limit_success ? String(user.request_limit_success) : '',
        planIDs: ids,
        defaultPlanID: user?.default_access_plan_id || ids[0],
        initialBalance: '',
    };
}

function sameIDs(a: number[], b: number[]) {
    return a.length === b.length && [...a].sort().every((v, i) => v === [...b].sort()[i]);
}

// 用户编辑（稿 01）：原来是右侧 520px 抽屉，现在是 860px 居中弹窗，「资料」页把字段摊成
// 左「人」（基本信息 + 能用的方案）右「钱」（余额 + 月卡）两列，底部 删除用户 · 取消 · 保存。
// 字段、校验、提交逻辑与抽屉时代一致；user=null 时是「添加用户」。
export function UsersMutateDrawer({ open, onOpenChange, user, plans, tab, onTabChange, onBalance, onDelete, onViewLogs, alertCount = 0 }: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    user: User | null;
    plans: AccessPlan[];
    tab: DrawerTab;
    onTabChange: (tab: DrawerTab) => void;
    onBalance: (user: User) => void;
    onDelete: (user: User) => void;
    onViewLogs: (user: User) => void;
    /** 这个人当前有几条 IP / 客户端异常提示（页签上点个小点）。 */
    alertCount?: number;
}) {
    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            {open && (
                // 居中用 inset-0 + m-auto + h-fit（不用 translate），与方案页的整块编辑弹窗同一套外壳。
                <DialogContent
                    showCloseButton={false}
                    aria-describedby={undefined}
                    data-user-dialog
                    className="top-0 right-0 bottom-0 left-0 m-auto flex h-fit max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:max-h-[calc(100dvh-3rem)] sm:max-w-[860px]"
                >
                    <DialogBody
                        key={user?.id ?? 'new'}
                        user={user}
                        plans={plans}
                        tab={user ? tab : 'profile'}
                        onTabChange={onTabChange}
                        onClose={() => onOpenChange(false)}
                        onBalance={onBalance}
                        onDelete={onDelete}
                        onViewLogs={onViewLogs}
                        alertCount={alertCount}
                    />
                </DialogContent>
            )}
        </Dialog>
    );
}

function DialogBody({ user, plans, tab, onTabChange, onClose, onBalance, onDelete, onViewLogs, alertCount }: {
    user: User | null;
    plans: AccessPlan[];
    tab: DrawerTab;
    onTabChange: (tab: DrawerTab) => void;
    onClose: () => void;
    onBalance: (user: User) => void;
    onDelete: (user: User) => void;
    onViewLogs: (user: User) => void;
    alertCount: number;
}) {
    const t = useTranslations('user');
    const limitsT = useTranslations('userLimits');
    const [draft, setDraft] = useState<Draft>(() => draftFrom(user, plans));
    const [range, setRange] = useState<UserUsageRange>('7d');
    const patch = usePatchUser();
    const create = useCreateUser();
    const resetPassword = useResetUserPassword();
    const enabledPlans = plans.filter((p) => p.enabled || draft.planIDs.includes(p.id));
    const pending = patch.isPending || create.isPending || resetPassword.isPending;
    const set = (p: Partial<Draft>) => setDraft((d) => ({ ...d, ...p }));

    const limitNum = draft.dailyLimit.trim() === '' ? 0 : Number(draft.dailyLimit);
    const limitOk = Number.isFinite(limitNum) && limitNum >= 0;
    // 请求次数限制（单用户例外）：数字串空 = 0（不限）。打开开关时周期必须是 1~1440 分钟，
    // 与后端 model.ValidateRequestLimitWindow / ValidateRequestLimitCounts 同一套范围。
    const limitWindowNum = draft.requestLimitWindow.trim() === '' ? 0 : Number(draft.requestLimitWindow);
    const limitRequestsNum = draft.requestLimitRequests.trim() === '' ? 0 : Number(draft.requestLimitRequests);
    const limitSuccessNum = draft.requestLimitSuccess.trim() === '' ? 0 : Number(draft.requestLimitSuccess);
    const limitWindowOk = Number.isInteger(limitWindowNum) && limitWindowNum >= 0 && limitWindowNum <= 1440 && (!draft.requestLimitEnabled || limitWindowNum >= 1);
    const limitRequestsOk = Number.isInteger(limitRequestsNum) && limitRequestsNum >= 0;
    const limitSuccessOk = Number.isInteger(limitSuccessNum) && limitSuccessNum >= 0;
    const initialPreview = computeBalancePreview(0, 'set', draft.initialBalance || '0');

    const save = async () => {
        if (!draft.username.trim()) { toast.error(t('drawer.needName')); return; }
        if (!limitOk) { toast.error(t('drawer.badLimit')); return; }
        if (!limitWindowOk) { toast.error(t('drawer.periodBadWindow')); return; }
        if (!limitRequestsOk) { toast.error(t('drawer.periodBadRequests')); return; }
        if (!limitSuccessOk) { toast.error(t('drawer.periodBadSuccess')); return; }
        // 「至少选一个方案」只在保存时拦一次，不再在选的时候标红。
        if (draft.planIDs.length === 0) { toast.error(t('plans.pickOne')); return; }
        try {
            if (!user) {
                if (!draft.password.trim()) { toast.error(t('drawer.needPassword')); return; }
                await create.mutateAsync({
                    username: draft.username.trim(),
                    password: draft.password,
                    role: draft.role,
                    status: draft.status,
                    note: draft.note,
                    balance: initialPreview.ok ? initialPreview.amount : 0,
                    monthly_limit: limitNum,
                    monthly_expire_at: draft.expireAt,
                    request_limit_enabled: draft.requestLimitEnabled,
                    request_limit_window_minutes: limitWindowNum,
                    request_limit_requests: limitRequestsNum,
                    request_limit_success: limitSuccessNum,
                    access_plan_ids: draft.planIDs,
                    default_access_plan_id: draft.defaultPlanID,
                });
                toast.success(t('drawer.created'));
                onClose();
                return;
            }
            // 只发改了的字段：没改的后端保持原值，余额和今天已用永远不随「保存」写回。
            const req: PatchUserRequest = { id: user.id };
            if (draft.username.trim() !== user.username) req.username = draft.username.trim();
            if (draft.note !== (user.note ?? '')) req.note = draft.note;
            if (draft.role !== user.role) req.role = draft.role;
            if (draft.status !== user.status) req.status = draft.status;
            if (limitNum !== user.monthly_limit) req.monthly_limit = limitNum;
            if (draft.expireAt !== user.monthly_expire_at) req.monthly_expire_at = draft.expireAt;
            // 单用户例外：只发变了的项（后端按指针处理，没发的保持原值）。
            if (draft.requestLimitEnabled !== (user.request_limit_enabled ?? false)) req.request_limit_enabled = draft.requestLimitEnabled;
            if (limitWindowNum !== (user.request_limit_window_minutes ?? 0)) req.request_limit_window_minutes = limitWindowNum;
            if (limitRequestsNum !== (user.request_limit_requests ?? 0)) req.request_limit_requests = limitRequestsNum;
            if (limitSuccessNum !== (user.request_limit_success ?? 0)) req.request_limit_success = limitSuccessNum;
            if (!sameIDs(draft.planIDs, userPlanIDs(user)) || (draft.defaultPlanID && draft.defaultPlanID !== user.default_access_plan_id)) {
                req.access_plan_ids = draft.planIDs;
                if (draft.defaultPlanID) req.default_access_plan_id = draft.defaultPlanID;
            }
            if (Object.keys(req).length > 1) await patch.mutateAsync(req);
            if (draft.password.trim()) {
                await resetPassword.mutateAsync({ id: user.id, password: draft.password });
                set({ password: '' });
            }
            toast.success(t('drawer.saved'));
            onClose();
        } catch (error) {
            toast.error(t('drawer.saveFailed'), { description: (error as { message?: string } | null)?.message });
        }
    };

    const clearToday = () => {
        if (!user) return;
        patch.mutate({ id: user.id, monthly_used: 0 }, {
            onSuccess: () => toast.success(t('drawer.clearedToday')),
            onError: (error) => toast.error(t('drawer.saveFailed'), { description: (error as { message?: string } | null)?.message }),
        });
    };

    const now = nowUnix();
    const showFoot = !user || tab === 'profile' || tab === 'period';
    return (
        <>
            <DialogHead user={user} onClose={onClose} />
            {user && (
                <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/60 px-6 py-3">
                    <Seg value={tab} onChange={onTabChange} className="max-w-full flex-wrap" options={[
                        { value: 'profile', label: t('drawer.profile') },
                        // 请求次数限制的单用户例外（示意 mock3-user-dialog.html 的「周期限制」页）
                        { value: 'period', label: t('drawer.periodTab') },
                        { value: 'usage', label: t('drawer.usage') },
                        { value: 'limits', label: limitsT('tabLabel') },
                        { value: 'access', label: <span className="inline-flex items-center gap-1">{t('access.tab')}{alertCount > 0 && <span aria-label={t('access.alertTitle')} className="size-1.5 rounded-full bg-amber-500" />}</span> },
                        { value: 'client', label: t('client.tab') },
                    ]} />
                    {tab === 'usage' && <UsageRangeSeg value={range} onChange={setRange} />}
                </div>
            )}
            <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-6 pt-5 pb-6">
                {user && tab === 'period' ? (
                    <PeriodLimitSection
                        draft={draft}
                        windowOk={limitWindowOk}
                        requestsOk={limitRequestsOk}
                        successOk={limitSuccessOk}
                        onChange={(patch) => set(patch)}
                    />
                ) : user && tab === 'limits' ? (
                    <UserLimitsPanel userID={user.id} />
                ) : user && tab === 'client' ? (
                    <ClientTelemetryPanel userId={user.id} />
                ) : user && tab === 'access' ? (
                    <UserAccessTab user={user} />
                ) : user && tab === 'usage' ? (
                    <UserUsageTab user={user} range={range} onViewLogs={() => onViewLogs(user)} />
                ) : (
                    // 左「人」右「钱」：字段一个没少，只是不再单列纵向排到屏幕外。
                    <div className="grid grid-cols-1 gap-5 lg:grid-cols-2 lg:items-start">
                        <div className="space-y-5">
                            <section>
                                <h4 className="mb-3 text-sm font-semibold">{t('drawer.basic')}</h4>
                                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                                    <label className="block"><div className={label}>{t('drawer.username')}</div><input className={input} value={draft.username} onChange={(e) => set({ username: e.target.value })} /></label>
                                    <label className="block"><div className={label}>{t('drawer.note')}</div><input className={input} value={draft.note} placeholder={t('drawer.notePlaceholder')} onChange={(e) => set({ note: e.target.value })} /></label>
                                    <div>
                                        <div className={label}>{t('drawer.role')}<HelpTip content={t('drawer.roleTip')} /></div>
                                        <Seg value={draft.role} onChange={(role) => set({ role })} className="w-full" itemClassName="flex-1" options={[{ value: 'user', label: t('role.user') }, { value: 'admin', label: t('role.admin') }]} />
                                    </div>
                                    <div>
                                        <div className={label}>{t('drawer.canUse')}<HelpTip content={t('drawer.canUseTip')} /></div>
                                        <label className="flex h-9 items-center gap-2 text-sm">
                                            <Switch checked={draft.status === 'active'} onCheckedChange={(on) => set({ status: on ? 'active' : 'disabled' })} />
                                            {draft.status === 'active' ? t('status.active') : t('status.disabled')}
                                        </label>
                                    </div>
                                    <label className="block sm:col-span-2">
                                        <div className={label}>{user ? t('drawer.newPassword') : t('drawer.password')}</div>
                                        <input className={input} type="password" autoComplete="new-password" value={draft.password} placeholder={user ? t('drawer.passwordKeep') : t('drawer.passwordRequired')} onChange={(e) => set({ password: e.target.value })} />
                                    </label>
                                </div>
                            </section>

                            <section>
                                <div className="mb-2 flex items-center justify-between">
                                    <h4 className="flex items-center gap-1 text-sm font-semibold">{t('plans.title')}<HelpTip content={t('plans.tip')} /></h4>
                                    <span className="text-xs text-muted-foreground">{t('plans.hint')}</span>
                                </div>
                                <PlanPicker plans={enabledPlans} value={draft.planIDs} defaultID={draft.defaultPlanID} onChange={(planIDs, defaultPlanID) => set({ planIDs, defaultPlanID })} />
                            </section>
                        </div>

                        <div className="space-y-5">
                            {user ? <BalanceSection user={user} onBalance={() => onBalance(user)} /> : (
                                <section className="rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
                                    <div className={label}>{t('drawer.initialBalance')}<HelpTip content={t('drawer.initialBalanceTip')} /></div>
                                    <input className={input} inputMode="decimal" placeholder="0.00" value={draft.initialBalance} onChange={(e) => set({ initialBalance: e.target.value })} />
                                </section>
                            )}

                            <section className="rounded-2xl border border-border/70 bg-muted/20 p-4">
                                <div className="flex items-center justify-between gap-2">
                                    <h4 className="flex items-center gap-1 text-sm font-semibold">{t('drawer.card')}<HelpTip content={t('drawer.cardTip')} /></h4>
                                    <CardStatusPill limit={limitNum} expireAt={draft.expireAt} used={user?.monthly_used ?? 0} role={draft.role} now={now} />
                                </div>
                                <div className="mt-3 grid grid-cols-2 gap-3">
                                    <label className="block">
                                        <div className={label}>{t('drawer.dailyLimit')}</div>
                                        <input className={cn(input, !limitOk && 'border-destructive')} inputMode="decimal" placeholder="0" value={draft.dailyLimit} onChange={(e) => set({ dailyLimit: e.target.value })} />
                                    </label>
                                    <ExpireDateField value={draft.expireAt} onChange={(expireAt) => set({ expireAt })} />
                                </div>
                                {user && (
                                    <>
                                        <div className="mt-3 flex items-center justify-between text-xs text-muted-foreground">
                                            <span>{t('drawer.usedToday', { used: formatUSD(user.monthly_used), limit: formatUSD(user.monthly_limit) })}</span>
                                            <HelpClear onClick={clearToday} disabled={patch.isPending || user.monthly_used <= 0} />
                                        </div>
                                        <Bar value={user.monthly_limit > 0 ? (user.monthly_used / user.monthly_limit) * 100 : 0} tone={user.monthly_used >= user.monthly_limit && user.monthly_limit > 0 ? 'danger' : 'primary'} className="mt-1.5" />
                                    </>
                                )}
                                <div className="mt-3 flex flex-wrap items-center gap-2">
                                    <button type="button" className={chip} onClick={() => set({ expireAt: extendExpire(draft.expireAt, 7, now) })}>{t('drawer.plus7')}</button>
                                    <button type="button" className={chip} onClick={() => set({ expireAt: extendExpire(draft.expireAt, 30, now) })}>{t('drawer.plus30')}</button>
                                    <button type="button" className={chip} onClick={() => set({ expireAt: 0, dailyLimit: '' })}>{t('drawer.stopCard')}</button>
                                    <span className="text-[11px] text-muted-foreground">{t('drawer.applyOnSave')}</span>
                                </div>
                            </section>
                        </div>
                    </div>
                )}
            </div>
            {showFoot && (
                <div className="flex shrink-0 items-center gap-2 border-t border-border bg-card px-6 py-4">
                    {user && <button type="button" className={btnDanger} onClick={() => onDelete(user)}><Trash2 className="size-4" />{t('drawer.delete')}</button>}
                    <button type="button" className={cn(btn, 'ml-auto')} onClick={onClose}>{t('common.cancel')}</button>
                    <button type="button" className={btnPrimary} disabled={pending} onClick={save}>
                        {pending ? <Loader2 className="size-4 animate-spin" /> : <Check className="size-4" />}
                        {user ? t('common.save') : t('drawer.create')}
                    </button>
                </div>
            )}
        </>
    );
}

/** 「周期限制」页：请求次数限制的单用户例外（示意 mock3-user-dialog.html）。
 *
 *  三层配置里这一层优先级最高：开关打开就无视方案与全站默认，只按这里的 N 分钟最多 M 次。
 *  保存走与「基本」页同一个增量 patch（footer 在这一页也显示），只发改了的字段。 */
function PeriodLimitSection({ draft, windowOk, requestsOk, successOk, onChange }: {
    draft: Draft;
    windowOk: boolean;
    requestsOk: boolean;
    successOk: boolean;
    onChange: (patch: Partial<Draft>) => void;
}) {
    const t = useTranslations('user.drawer');
    const digits = (value: string) => value.replace(/[^\d]/g, '');
    return (
        <section className="space-y-4">
            <div className="flex items-start justify-between gap-3 rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
                <div className="min-w-0">
                    <div className="text-sm font-medium">{t('periodTitle')}</div>
                    <p className="mt-0.5 text-xs text-muted-foreground">{t('periodHint')}</p>
                </div>
                <Switch
                    checked={draft.requestLimitEnabled}
                    onCheckedChange={(requestLimitEnabled) => onChange({ requestLimitEnabled })}
                    aria-label={t('periodTitle')}
                />
            </div>
            <div className={cn('grid grid-cols-1 gap-3 sm:grid-cols-3', !draft.requestLimitEnabled && 'opacity-60')}>
                <label className="block">
                    <div className={label}>{t('periodWindow')}</div>
                    <input
                        className={cn(input, !windowOk && 'border-destructive')}
                        type="number" min={1} max={1440} step={1} inputMode="numeric"
                        placeholder="1"
                        value={draft.requestLimitWindow}
                        aria-label={t('periodWindow')}
                        onChange={(e) => onChange({ requestLimitWindow: digits(e.target.value) })}
                    />
                </label>
                <label className="block">
                    <div className={label}>{t('periodRequests')}</div>
                    <input
                        className={cn(input, !requestsOk && 'border-destructive')}
                        type="number" min={0} step={1} inputMode="numeric"
                        placeholder="0"
                        value={draft.requestLimitRequests}
                        aria-label={t('periodRequests')}
                        onChange={(e) => onChange({ requestLimitRequests: digits(e.target.value) })}
                    />
                </label>
                <label className="block">
                    <div className={label}>{t('periodSuccess')}</div>
                    <input
                        className={cn(input, !successOk && 'border-destructive')}
                        type="number" min={0} step={1} inputMode="numeric"
                        placeholder="0"
                        value={draft.requestLimitSuccess}
                        aria-label={t('periodSuccess')}
                        onChange={(e) => onChange({ requestLimitSuccess: digits(e.target.value) })}
                    />
                </label>
            </div>
            <p className="text-xs leading-5 text-muted-foreground">{t('periodFootnote')}</p>
        </section>
    );
}

/** 到期日：项目里统一用 Popover + Calendar（日志页日期筛选同一套），选的当天 23:59:59 生效。 */
function ExpireDateField({ value, onChange }: { value: number; onChange: (ts: number) => void }) {
    const t = useTranslations('user.drawer');
    const selected = value > 0 ? new Date(value * 1000) : undefined;
    return (
        <div className="block">
            <div className={label}>{t('expire')}<HelpTip content={t('expireTip')} align="end" /></div>
            <Popover>
                <PopoverTrigger asChild>
                    <button type="button" aria-label={t('expire')} className={cn(input, 'items-center justify-between gap-2 text-left')}>
                        <span className={cn('truncate tabular-nums', value <= 0 && 'text-muted-foreground')}>
                            {value > 0 ? unixToDateInput(value) : t('expireEmpty')}
                        </span>
                        <CalendarDays className="size-4 shrink-0 text-muted-foreground" />
                    </button>
                </PopoverTrigger>
                <PopoverContent align="end" className="w-auto p-0">
                    <Calendar
                        mode="single"
                        numberOfMonths={1}
                        selected={selected}
                        onSelect={(date: Date | undefined) => onChange(date ? dateToEndOfDayUnix(date) : 0)}
                        defaultMonth={selected}
                    />
                    <div className="flex items-center justify-between gap-3 border-t border-border px-3 py-2 text-xs text-muted-foreground">
                        <span>{t('expireTip')}</span>
                        {value > 0 && (
                            <button type="button" className="shrink-0 font-medium text-primary hover:underline" onClick={() => onChange(0)}>{t('expireClear')}</button>
                        )}
                    </div>
                </PopoverContent>
            </Popover>
        </div>
    );
}

function HelpClear({ onClick, disabled }: { onClick: () => void; disabled?: boolean }) {
    const t = useTranslations('user.drawer');
    return (
        <span className="inline-flex items-center gap-1">
            <button type="button" onClick={onClick} disabled={disabled} className="text-primary hover:underline disabled:text-muted-foreground disabled:no-underline">{t('clearToday')}</button>
            <HelpTip content={t('clearTodayTip')} align="end" />
        </span>
    );
}

function CardStatusPill({ limit, expireAt, used, role, now }: { limit: number; expireAt: number; used: number; role: UserRole; now: number }) {
    const t = useTranslations('user.card');
    if (role === 'admin') return <Pill tone="off">{t('adminFree')}</Pill>;
    const state = cardState({ id: 0, username: '', role, status: 'active', monthly_limit: limit, monthly_used: used, monthly_expire_at: expireAt }, now);
    if (state === 'none') return <Pill tone="off">{t('none')}</Pill>;
    if (state === 'expired') return <Pill tone="off">{t('expired')}</Pill>;
    if (state === 'exhausted') return <Pill tone="bad">{t('exhaustedPill', { n: daysLeft(expireAt, now) })}</Pill>;
    return <Pill tone={state === 'soon' ? 'warn' : 'ok'}>{t('activePill', { n: daysLeft(expireAt, now) })}</Pill>;
}

function DialogHead({ user, onClose }: { user: User | null; onClose: () => void }) {
    const t = useTranslations('user.drawer');
    return (
        <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-6 py-5">
            <div className="min-w-0">
                <DialogTitle className="flex min-w-0 items-center gap-2">
                    <span className="truncate text-lg font-semibold">{user ? user.username : t('createTitle')}</span>
                    {user && (user.status === 'active' ? <Pill tone="ok">{t('active')}</Pill> : <Pill tone="off">{t('disabled')}</Pill>)}
                    {user?.role === 'admin' && <Pill tone="pri">{t('admin')}</Pill>}
                    {user?.note?.trim() && <Pill className="max-w-[8rem] font-normal text-muted-foreground"><span className="truncate">{user.note}</span></Pill>}
                </DialogTitle>
                {user && (
                    <div className="mt-1 truncate text-xs text-muted-foreground" title={user.register_ip ? t('registerIP', { ip: user.register_ip }) : undefined}>
                        #{user.id}
                        {user.email ? ` · ${user.email}${user.email_verified ? t('verified') : ''}` : ''}
                        {user.created_at ? ` · ${t('registered', { date: formatDateShort(user.created_at) })}` : ''}
                    </div>
                )}
            </div>
            <button type="button" className={iconBtn} aria-label={t('close')} onClick={onClose}><X className="size-4" /></button>
        </div>
    );
}

function BalanceSection({ user, onBalance }: { user: User; onBalance: () => void }) {
    const t = useTranslations('user.drawer');
    const rel = useRelTime();
    const { data: logs = [] } = useUserBalanceLog(user.id, 5);
    const now = nowUnix();
    return (
        <section className="rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
            <div className="flex items-center gap-3">
                <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1 text-xs text-muted-foreground">{t('balance')}<HelpTip content={user.role === 'admin' ? t('balanceTipAdmin') : t('balanceTip')} /></div>
                    <div className="text-xl font-semibold tabular-nums">{formatUSD(user.balance)}</div>
                </div>
                <button type="button" className={cn(btn, 'h-8')} onClick={onBalance}><Wallet className="size-4" />{t('adjustBalance')}</button>
            </div>
            {logs.length > 0 && (
                <div className="mt-3 border-t border-border/70 pt-2">
                    <div className="mb-1 text-[11px] text-muted-foreground">{t('history')}</div>
                    <ul data-balance-history className="space-y-1 text-xs">
                        {logs.map((l) => (
                            <li key={l.id} className="flex items-center gap-2">
                                <span className={cn('w-16 shrink-0 font-medium tabular-nums', l.delta >= 0 ? 'text-primary' : 'text-destructive')}>{l.delta >= 0 ? '+' : ''}{formatUSD(l.delta)}</span>
                                <span className="min-w-0 flex-1 truncate text-muted-foreground" title={l.reason}>{l.reason || t(`mode.${l.mode}`)}</span>
                                <span className="shrink-0 text-muted-foreground">{l.actor_name || '—'} · {rel(l.created_at, now)}</span>
                            </li>
                        ))}
                    </ul>
                </div>
            )}
        </section>
    );
}
