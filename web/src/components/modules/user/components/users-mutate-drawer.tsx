'use client';

import { useRef, useState } from 'react';
import { CalendarDays, Check, ChevronDown, Loader2, Trash2, Wallet, X } from 'lucide-react';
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
import { formatDateShort, planLabel, useRelTime } from './shared';
import { UserUsageTab, UsageRangeSeg } from './user-usage-tab';
import { UserAccessTab } from './user-access';
import { UserLimitsPanel } from './user-limits';
import { ClientTelemetryPanel } from './user-client';
import { Bar, HelpTip, Pill, Seg, btn, btnDanger, btnPrimary, chip, iconBtn, input, label } from './ui-bits';

export type DrawerTab = 'profile' | 'period' | 'usage' | 'access' | 'client' | 'limits';

/** 六个页签的顺序：手机原生 select 与桌面 Seg 共用同一份，避免两处顺序漂移。 */
const TAB_ORDER = ['profile', 'period', 'usage', 'limits', 'access', 'client'] as const;

/**
 * 分区：桌面仍是浅色卡片；手机不再套第二层卡片（弹窗本身已经是圆角大卡），
 * 改为「标题 + 父级分隔线」分区。
 */
const panel = 'md:rounded-2xl md:border md:border-border/70 md:bg-muted/20 md:px-4 md:py-3';
/** 分区标题右侧的动作位：手机 44x44 独立命中区（真实触发器一起放大）；桌面 32x32。 */
const actionSlot = 'inline-flex size-11 shrink-0 items-center justify-center [&>button]:size-11 [&>button]:rounded-xl md:size-8 md:[&>button]:size-8';
/** 手机竖向堆叠：6×4px=24px 间距 + 分隔线，替代层层内嵌卡片。 */
const stack = 'space-y-6 max-md:divide-y max-md:divide-border/70';
/** 月卡三个快捷动作：一行三等分，文案允许换行，不截断。 */
const actionChip = 'h-auto min-h-9 w-full justify-center px-2 py-2 text-center whitespace-normal leading-4 max-md:min-h-11';
/** 月卡两列的标签：纯文本、固定行高，两列标签同高，控件顶边对齐；手机和平板竖屏都是 44px。 */
const fieldLabel = `${label} min-h-4 leading-4`;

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
        // 编辑：主档只认后端那一个（0/缺省 = 待确认），与列表同口径，不拿首项顶；新建：预选默认方案。
        defaultPlanID: user ? user.default_access_plan_id || undefined : ids[0],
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
    open: boolean; onOpenChange: (open: boolean) => void; user: User | null; plans: AccessPlan[]; tab: DrawerTab; onTabChange: (tab: DrawerTab) => void;
    onBalance: (user: User) => void; onDelete: (user: User) => void; onViewLogs: (user: User) => void;
    /** 这个人当前有几条 IP / 客户端异常提示（页签上点个小点）。 */ alertCount?: number;
}) {
    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            {open && (
                // 居中用 inset-0 + m-auto（不用 translate）：手机定高（dvh-2rem）、桌面 sm:h-fit，中间区用 flex-auto 拿固有高度。
                <DialogContent showCloseButton={false} aria-describedby={undefined} data-user-dialog
                    className="top-0 right-0 bottom-0 left-0 m-auto flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:p-0 sm:h-fit sm:max-h-[calc(100dvh-3rem)] sm:max-w-[860px]">
                    <DialogBody key={user?.id ?? 'new'} user={user} plans={plans} tab={user ? tab : 'profile'} onTabChange={onTabChange}
                        onClose={() => onOpenChange(false)} onBalance={onBalance} onDelete={onDelete} onViewLogs={onViewLogs} alertCount={alertCount} />
                </DialogContent>
            )}
        </Dialog>
    );
}

function DialogBody({ user, plans, tab, onTabChange, onClose, onBalance, onDelete, onViewLogs, alertCount }: {
    user: User | null; plans: AccessPlan[]; tab: DrawerTab; onTabChange: (tab: DrawerTab) => void; onClose: () => void;
    onBalance: (user: User) => void; onDelete: (user: User) => void; onViewLogs: (user: User) => void; alertCount: number;
}) {
    const t = useTranslations('user');
    const limitsT = useTranslations('userLimits');
    const [draft, setDraft] = useState<Draft>(() => draftFrom(user, plans));
    // 开窗快照：列表每 30 秒刷新一次（useUserList），user 是活对象，draft 只初始化这一次。
    // 「改了哪一项」一律与这份快照比；比刷新后的 user，别人改过的字段会被我们原样写回去。
    const [openedWith] = useState<Draft>(() => draftFrom(user, plans));
    const [range, setRange] = useState<UserUsageRange>('7d');
    const patch = usePatchUser();
    const create = useCreateUser();
    const resetPassword = useResetUserPassword();
    const enabledPlans = plans.filter((p) => p.enabled || draft.planIDs.includes(p.id));
    // 手上还留着已停用方案：后端会整体拒掉「含停用档的授权」，只能提示先取消勾选，绝不静默删授权。
    const disabledGranted = enabledPlans.filter((p) => !p.enabled);
    const pending = patch.isPending || create.isPending || resetPassword.isPending;
    const set = (p: Partial<Draft>) => setDraft((d) => ({ ...d, ...p }));
    // 切页签后内容整块换掉：滚动位置回到顶部，不要停在上一页的滚动位置。
    const bodyRef = useRef<HTMLDivElement>(null);
    const changeTab = (next: DrawerTab) => {
        onTabChange(next);
        if (bodyRef.current) bodyRef.current.scrollTop = 0;
    };
    // 六页签的全名：手机 select 与桌面 Seg 同源，不写两套文案。
    const tabLabel = (value: DrawerTab) => (value === 'profile' ? t('drawer.profile')
        : value === 'period' ? t('drawer.periodTab')
            : value === 'usage' ? t('drawer.usage')
                : value === 'limits' ? limitsT('tabLabel')
                    : value === 'access' ? t('access.tab')
                        : t('client.tab'));
    const tabOptions = TAB_ORDER.map((value) => ({
        value,
        // 手机 select 画不了小圆点，用文本把这个人的异常提示带出来（桌面 Seg 仍是圆点）。
        label: value === 'access' && alertCount > 0 ? `${tabLabel(value)} •` : tabLabel(value),
    }));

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
        // 方案只在真动过时才校验/提交：编辑一个「未指派」的人只改备注，不该被方案拦住。
        const planIDsChanged = !!user && !sameIDs(draft.planIDs, openedWith.planIDs);
        const masterChanged = !!user && (draft.defaultPlanID ?? 0) !== (openedWith.defaultPlanID ?? 0);
        const plansTouched = planIDsChanged || masterChanged;
        // 快路径：轮询已经把「别人改过」带过来了就先提示；权威判定在服务端事务里（409）。
        const planConflict = !!user && plansTouched && (!sameIDs(openedWith.planIDs, userPlanIDs(user)) || (openedWith.defaultPlanID ?? 0) !== (user.default_access_plan_id ?? 0));
        if (planConflict) { toast.error(t('plans.conflict')); return; }
        // 「至少选一个方案」：新建必拦；编辑只有真把方案改成空（撤销全部授权）时才拦。
        if (draft.planIDs.length === 0 && (!user || planIDsChanged)) { toast.error(t('plans.pickOne')); return; }
        // 授权里还带着停用档时后端会拒：先提示取消勾选，不静默删授权。
        if (plansTouched && disabledGranted.length > 0) { toast.error(t('plans.disabledGranted', { names: disabledGranted.map(planLabel).join(' · ') })); return; }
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
            // 只发改了的字段：与开窗快照比，且按归一化后的值比（首尾空格、100 vs 100.0、清空本就是 0 的额度都不算改）。
            // 余额和今天已用永远不随「保存」写回。
            const openLimit = openedWith.dailyLimit.trim() === '' ? 0 : Number(openedWith.dailyLimit);
            const openWindow = openedWith.requestLimitWindow.trim() === '' ? 0 : Number(openedWith.requestLimitWindow);
            const openRequests = openedWith.requestLimitRequests.trim() === '' ? 0 : Number(openedWith.requestLimitRequests);
            const openSuccess = openedWith.requestLimitSuccess.trim() === '' ? 0 : Number(openedWith.requestLimitSuccess);
            const req: PatchUserRequest = { id: user.id };
            if (draft.username.trim() !== openedWith.username.trim()) req.username = draft.username.trim();
            if (draft.note !== openedWith.note) req.note = draft.note;
            if (draft.role !== openedWith.role) req.role = draft.role;
            if (draft.status !== openedWith.status) req.status = draft.status;
            if (limitNum !== openLimit) req.monthly_limit = limitNum;
            if (draft.expireAt !== openedWith.expireAt) req.monthly_expire_at = draft.expireAt;
            // 单用户例外：只发变了的项（后端按指针处理，没发的保持原值）。
            if (draft.requestLimitEnabled !== openedWith.requestLimitEnabled) req.request_limit_enabled = draft.requestLimitEnabled;
            if (limitWindowNum !== openWindow) req.request_limit_window_minutes = limitWindowNum;
            if (limitRequestsNum !== openRequests) req.request_limit_requests = limitRequestsNum;
            if (limitSuccessNum !== openSuccess) req.request_limit_success = limitSuccessNum;
            // 方案成对发全 + 带上开窗时看到的旧方案：服务端在同一事务里比对后才落库，别人先改过就 409。
            // 后端只接受「期望值 + 方案字段」一起发，这里正是这么发的。
            if (plansTouched) {
                req.access_plan_ids = draft.planIDs;
                req.default_access_plan_id = draft.defaultPlanID ?? 0;
                req.expected_access_plan_ids = openedWith.planIDs;
                req.expected_default_access_plan_id = openedWith.defaultPlanID ?? 0;
            }
            if (Object.keys(req).length > 1) await patch.mutateAsync(req);
            if (draft.password.trim()) {
                await resetPassword.mutateAsync({ id: user.id, password: draft.password });
                set({ password: '' });
            }
            toast.success(t('drawer.saved'));
            onClose();
        } catch (error) {
            // 409 = 服务端在同一事务里发现方案被别人先改了：提示关掉重开，不显示成普通保存失败、也不要重试。
            // 刻意不在这里刷列表（列表读进程内绑定缓存，刷新链路见待办）。
            if ((error as { code?: number } | null)?.code === 409) { toast.error(t('plans.conflict')); return; }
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
                // 手机：原生 select，六项全名、44px 高，永远不可能被横向裁掉；桌面：六段 Seg。
                <div className="flex shrink-0 flex-col gap-2 border-b border-border/60 px-4 py-2 md:flex-row md:flex-wrap md:items-center md:justify-between md:px-6 md:py-3">
                    <div className="relative w-full min-w-0 md:hidden">
                        <select value={tab} aria-label={t('drawer.tabs')} onChange={(e) => changeTab(e.target.value as DrawerTab)} className={cn(input, 'h-11 appearance-none pr-9 font-medium')}>
                            {tabOptions.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
                        </select>
                        <ChevronDown className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted-foreground" />
                    </div>
                    <Seg value={tab} onChange={changeTab} className="hidden max-w-full md:inline-flex" options={[
                        { value: 'profile', label: tabLabel('profile') },
                        // 请求次数限制的单用户例外（示意 mock3-user-dialog.html 的「周期限制」页）
                        { value: 'period', label: tabLabel('period') },
                        { value: 'usage', label: tabLabel('usage') },
                        { value: 'limits', label: tabLabel('limits') },
                        { value: 'access', label: <span className="inline-flex items-center gap-1">{tabLabel('access')}{alertCount > 0 && <span aria-label={t('access.alertTitle')} className="size-1.5 rounded-full bg-amber-500" />}</span> },
                        { value: 'client', label: tabLabel('client') },
                    ]} />
                    {tab === 'usage' && <UsageRangeSeg value={range} onChange={setRange} />}
                </div>
            )}
            <div ref={bodyRef} className="min-h-0 flex-auto overflow-y-auto overscroll-contain px-4 pt-4 pb-6 md:px-6">
                {user && tab === 'period' ? (
                    <PeriodLimitSection draft={draft} windowOk={limitWindowOk} requestsOk={limitRequestsOk} successOk={limitSuccessOk}
                        onChange={(patch) => set(patch)} />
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
                    <div className="grid grid-cols-1 gap-4 max-lg:divide-y max-lg:divide-border/70 lg:grid-cols-2 lg:items-start lg:gap-6">
                        <div className={stack}>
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
                                        <label className="flex h-9 items-center gap-2 text-sm max-md:min-h-11">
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
                                <div className="mb-2 flex items-center justify-between gap-2">
                                    {/* 编辑已有用户：旧「新建 Key 先用默认」的提示不成立，主档说明只留选择器那一处。 */}
                                    <h4 className="flex min-w-0 items-center gap-1 text-sm font-semibold">{t('plans.title')}{!user && <HelpTip content={t('plans.tip')} />}</h4>
                                    {!user && <span className="shrink-0 text-xs text-muted-foreground">{t('plans.hint')}</span>}
                                </div>
                                <PlanPicker plans={enabledPlans} value={draft.planIDs} defaultID={draft.defaultPlanID} explicitMaster={!!user} onChange={(planIDs, defaultPlanID) => set({ planIDs, defaultPlanID })} />
                                {user && disabledGranted.length > 0 && (
                                    <p className="mt-2 text-xs leading-5 text-amber-700 dark:text-amber-400">
                                        {t('plans.disabledGranted', { names: disabledGranted.map(planLabel).join(' · ') })}
                                    </p>
                                )}
                            </section>
                        </div>

                        <div className={stack}>
                            {user ? <BalanceSection user={user} onBalance={() => onBalance(user)} /> : (
                                <section className={panel}>
                                    <div className={label}>{t('drawer.initialBalance')}<HelpTip content={t('drawer.initialBalanceTip')} /></div>
                                    <input className={input} inputMode="decimal" placeholder="0.00" value={draft.initialBalance} onChange={(e) => set({ initialBalance: e.target.value })} />
                                </section>
                            )}

                            <section className={panel}>
                                {/* 月卡分区标题行：左边标题，右边「状态胶囊 + 44px 动作位里的说明」。 */}
                                <div className="flex items-center gap-2">
                                    <h4 className="min-w-0 text-sm font-semibold">{t('drawer.card')}</h4>
                                    <div className="ml-auto flex shrink-0 items-center gap-2">
                                        <CardStatusPill limit={limitNum} expireAt={draft.expireAt} used={user?.monthly_used ?? 0} role={draft.role} now={now} />
                                        <div className={actionSlot}>
                                            <HelpTip content={t('drawer.cardTip')} align="end" />
                                        </div>
                                    </div>
                                </div>
                                {/* 两列始终对齐（390px 手机也不堆）：标签是纯文本且同高，控件高度一致、顶边对齐。 */}
                                <div className="mt-3 grid grid-cols-2 items-start gap-2">
                                    <label className="block min-w-0">
                                        <div className={fieldLabel}>{t('drawer.dailyLimit')}</div>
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
                                        <Bar value={user.monthly_limit > 0 ? (user.monthly_used / user.monthly_limit) * 100 : 0} tone={user.monthly_used >= user.monthly_limit && user.monthly_limit > 0 ? 'danger' : 'primary'} className="mt-2" />
                                    </>
                                )}
                                {/* 三个快捷动作：一行三等分；文案允许换行，不截断。 */}
                                <div className="mt-3 grid grid-cols-3 gap-2">
                                    <button type="button" className={cn(chip, actionChip)} onClick={() => set({ expireAt: extendExpire(draft.expireAt, 7, now) })}>{t('drawer.plus7')}</button>
                                    <button type="button" className={cn(chip, actionChip)} onClick={() => set({ expireAt: extendExpire(draft.expireAt, 30, now) })}>{t('drawer.plus30')}</button>
                                    <button type="button" className={cn(chip, actionChip)} onClick={() => set({ expireAt: 0, dailyLimit: '' })}>{t('drawer.stopCard')}</button>
                                </div>
                                {/* 保存才生效的提示单独一行，不挤在按钮里。 */}
                                <p className="mt-2 text-[11px] leading-5 text-muted-foreground">{t('drawer.applyOnSave')}</p>
                            </section>
                        </div>
                    </div>
                )}
            </div>
            {showFoot && (
                // 三个动作视觉上必须能一眼分开：删除（危险色，靠左）/ 取消（描边）/ 保存（实心主色）。
                <div className="flex shrink-0 items-center gap-2 border-t border-border bg-card px-4 py-3 md:px-6 md:py-4">
                    {user && (
                        <button type="button" className={btnDanger} onClick={() => onDelete(user)}>
                            <Trash2 className="size-4" />{t('drawer.delete')}
                        </button>
                    )}
                    <div className="ml-auto flex shrink-0 items-center gap-2">
                        <button type="button" className={btn} onClick={onClose}>{t('common.cancel')}</button>
                        <button type="button" className={btnPrimary} disabled={pending} onClick={save}>
                            {pending ? <Loader2 className="size-4 animate-spin" /> : <Check className="size-4" />}
                            {user ? t('common.save') : t('drawer.create')}
                        </button>
                    </div>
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
    draft: Draft; windowOk: boolean; requestsOk: boolean; successOk: boolean; onChange: (patch: Partial<Draft>) => void;
}) {
    const t = useTranslations('user.drawer');
    const digits = (value: string) => value.replace(/[^\d]/g, '');
    return (
        <section className="space-y-4">
            <div className="flex items-start justify-between gap-3 md:rounded-2xl md:border md:border-border/70 md:bg-muted/20 md:px-4 md:py-3">
                <div className="min-w-0">
                    <div className="text-sm font-medium">{t('periodTitle')}</div>
                    <p className="mt-1 text-xs text-muted-foreground">{t('periodHint')}</p>
                </div>
                <Switch checked={draft.requestLimitEnabled} aria-label={t('periodTitle')} onCheckedChange={(requestLimitEnabled) => onChange({ requestLimitEnabled })} />
            </div>
            <div className={cn('grid grid-cols-1 gap-3 sm:grid-cols-3', !draft.requestLimitEnabled && 'opacity-60')}>
                <label className="block">
                    <div className={label}>{t('periodWindow')}</div>
                    <input className={cn(input, !windowOk && 'border-destructive')} type="number" min={1} max={1440} step={1} inputMode="numeric" placeholder="1" value={draft.requestLimitWindow}
                        aria-label={t('periodWindow')} onChange={(e) => onChange({ requestLimitWindow: digits(e.target.value) })} />
                </label>
                <label className="block">
                    <div className={label}>{t('periodRequests')}</div>
                    <input className={cn(input, !requestsOk && 'border-destructive')} type="number" min={0} step={1} inputMode="numeric" placeholder="0" value={draft.requestLimitRequests}
                        aria-label={t('periodRequests')} onChange={(e) => onChange({ requestLimitRequests: digits(e.target.value) })} />
                </label>
                <label className="block">
                    <div className={label}>{t('periodSuccess')}</div>
                    <input className={cn(input, !successOk && 'border-destructive')} type="number" min={0} step={1} inputMode="numeric" placeholder="0" value={draft.requestLimitSuccess}
                        aria-label={t('periodSuccess')} onChange={(e) => onChange({ requestLimitSuccess: digits(e.target.value) })} />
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
        <div className="block min-w-0">
            {/* 到期日标签是纯文本：说明放在日历弹层底部（与日号一起看），不再贴在标签上把行高顶开。 */}
            <div className={fieldLabel}>{t('expire')}</div>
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
                    <Calendar mode="single" numberOfMonths={1} selected={selected} defaultMonth={selected}
                        onSelect={(date: Date | undefined) => onChange(date ? dateToEndOfDayUnix(date) : 0)} />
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
        <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-4 py-4 md:px-6 md:py-5">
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
        <section className={panel}>
            {/* 标题行：分区名在左，调整余额 + 44px 动作位里的说明在右。 */}
            <div className="flex items-center gap-2">
                <h4 className="min-w-0 text-sm font-semibold">{t('balance')}</h4>
                <div className="ml-auto flex shrink-0 items-center gap-2">
                    <button type="button" className={cn(btn, 'h-8')} onClick={onBalance}><Wallet className="size-4" />{t('adjustBalance')}</button>
                    <div className={actionSlot}>
                        <HelpTip content={user.role === 'admin' ? t('balanceTipAdmin') : t('balanceTip')} align="end" />
                    </div>
                </div>
            </div>
            <div className="mt-2 text-xl font-semibold tabular-nums">{formatUSD(user.balance)}</div>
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
