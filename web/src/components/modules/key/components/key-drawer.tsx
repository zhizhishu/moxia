'use client';

import { useMemo, useState } from 'react';
import { ArrowRight, BookOpen, Check, Copy, Loader2, Logs, Search, Trash2, X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useCopyToClipboard } from '@uidotdev/usehooks';
import { toast } from '@/components/common/Toast';
import {
    useAPIKeyModels,
    useAPIKeyUsage,
    useCreateAPIKey,
    useUpdateAPIKey,
    type APIKey,
    type CreateAPIKeyRequest,
} from '@/api/endpoints/apikey';
import { useAuthStore, type User, type UserUsageRange } from '@/api/endpoints/user';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { Switch } from '@/components/ui/switch';
import { cn } from '@/lib/utils';
import { formatUSD } from '@/components/modules/user/lib/balance-preview';
import { userPlanIDs } from '@/components/modules/user/lib/user-filters';
import { PlanPicker } from '@/components/modules/user/components/plan-picker';
import { useRelTime } from '@/components/modules/user/components/shared';
import { UsageOverview, UsageRangeSeg } from '@/components/modules/user/components/user-usage-tab';
import { Bar, CheckMark, HelpTip, Pill, Seg, btn, btnDanger, btnPrimary, chip, chipOn, iconBtn, label } from '@/components/modules/user/components/ui-bits';
import { isPastExpire } from '../lib/expire';
import {
    KEY_FAMILIES,
    expiryState,
    expireAfterDays,
    isAllFamilies,
    keyFamilies,
    keyModels,
    keyPlanIDs,
    keyStatus,
    localInputToUnix,
    matchExpirePreset,
    maskKeyLong,
    normalizeMoneyInput,
    spendState,
    unixToLocalInput,
    type KeyFamily,
} from '../lib/key-filters';
import { KeyStatusPill, inputCls, useFamilyLabel } from './bits';

export type KeyDrawerTab = 'settings' | 'usage';
const EXPIRE_PRESETS = [1, 30, 90];

interface Draft {
    requestAudit: boolean;
    requestAuditThreshold: string;
    name: string;
    userID?: number;
    enabled: boolean;
    expireAt: number;
    cap: string;
    /** 每分钟请求上限（数字字符串，空 = 0 = 不限）。 */
    maxRPM: string;
    modelMode: 'all' | 'only';
    models: string[];
    families: KeyFamily[];
    planIDs: number[];
    defaultPlanID?: number;
}

function draftFrom(key: APIKey | null, owner: User | undefined, plans: AccessPlan[], nowSec: number): Draft {
    const models = keyModels(key);
    let planIDs: number[] = key ? keyPlanIDs(key) : owner ? userPlanIDs(owner) : [];
    if (planIDs.length === 0 && !key) {
        const enabled = plans.filter((p) => p.enabled);
        const fallback = enabled.find((p) => p.is_default) ?? enabled[0];
        planIDs = fallback ? [fallback.id] : [];
    }
    return {
        name: key?.name ?? '',
        userID: key?.user_id ?? owner?.id,
        enabled: key?.enabled ?? true,
        // 新建默认 30 天（和原来一样）；编辑保持原样。
        expireAt: key ? key.expire_at ?? 0 : expireAfterDays(30, nowSec),
        cap: key?.max_cost ? String(key.max_cost) : '',
        // 频率上限：存 0 = 不限，所以 0 在输入框里显示为空（与花费上限同一套写法）。
        maxRPM: key?.max_rpm ? String(key.max_rpm) : '',
        modelMode: models.length > 0 ? 'only' : 'all',
        models,
        families: key ? keyFamilies(key) : [...KEY_FAMILIES],
        requestAudit: key?.request_audit ?? false,
        requestAuditThreshold: key?.request_audit_threshold ? String(key.request_audit_threshold) : '',
        planIDs,
        defaultPlanID: key?.default_access_plan_id || (owner && !key ? owner.default_access_plan_id : undefined) || planIDs[0],
    };
}

// 编辑 / 新建 API Key（稿 02）：原来是右侧最宽 960px 的抽屉，现在是 1040px 居中弹窗：
// 左栏这把 Key 本身（名称、归属、开关、Key、上游前风控审查、能用的协议），
// 右栏它能用什么（模型、方案），花费上限 + 有效期沉到弹窗底部通栏一条，
// 底部 删除 Key · 取消 · 保存。key=null 时是「新建 Key」。
export function KeyDrawer({ open, onOpenChange, apiKey, tab, onTabChange, users, plans, spentOf, onDelete, onGuide, onViewLogs }: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    apiKey: APIKey | null;
    tab: KeyDrawerTab;
    onTabChange: (tab: KeyDrawerTab) => void;
    users: User[];
    plans: AccessPlan[];
    spentOf: (id: number) => number;
    onDelete: (key: APIKey) => void;
    onGuide: (key: APIKey) => void;
    onViewLogs: (key: APIKey) => void;
}) {
    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            {open && (
                // 居中用 inset-0 + m-auto + h-fit（与用户弹窗、方案页整块编辑弹窗同一套外壳）。
                <DialogContent
                    showCloseButton={false}
                    aria-describedby={undefined}
                    data-key-dialog
                    className="top-0 right-0 bottom-0 left-0 m-auto flex h-fit max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:max-h-[calc(100dvh-3rem)] sm:max-w-[min(1040px,calc(100vw-3rem))]"
                >
                    <DialogBody
                        key={apiKey?.id ?? 'new'}
                        apiKey={apiKey}
                        tab={apiKey ? tab : 'settings'}
                        onTabChange={onTabChange}
                        users={users}
                        plans={plans}
                        spentOf={spentOf}
                        onClose={() => onOpenChange(false)}
                        onDelete={onDelete}
                        onGuide={onGuide}
                        onViewLogs={onViewLogs}
                    />
                </DialogContent>
            )}
        </Dialog>
    );
}

function DialogBody({ apiKey, tab, onTabChange, users, plans, spentOf, onClose, onDelete, onGuide, onViewLogs }: {
    apiKey: APIKey | null;
    tab: KeyDrawerTab;
    onTabChange: (tab: KeyDrawerTab) => void;
    users: User[];
    plans: AccessPlan[];
    spentOf: (id: number) => number;
    onClose: () => void;
    onDelete: (key: APIKey) => void;
    onGuide: (key: APIKey) => void;
    onViewLogs: (key: APIKey) => void;
}) {
    const t = useTranslations('keys.drawer');
    const me = useAuthStore((s) => s.user);
    const isAdmin = me?.role === 'admin';
    const [nowSec] = useState(() => Math.floor(Date.now() / 1000));
    const [draft, setDraft] = useState<Draft>(() => draftFrom(apiKey, users.find((u) => u.id === me?.id) ?? (me as User | undefined), plans, nowSec));
    const [range, setRange] = useState<UserUsageRange>('7d');
    const create = useCreateAPIKey();
    const update = useUpdateAPIKey();
    const pending = create.isPending || update.isPending;
    const set = (p: Partial<Draft>) => setDraft((d) => ({ ...d, ...p }));
    const spent = apiKey ? spentOf(apiKey.id) : 0;

    const capNum = draft.cap.trim() === '' ? 0 : Number(draft.cap);
    const capOk = Number.isFinite(capNum) && capNum >= 0;
    const rpmNum = draft.maxRPM.trim() === '' ? 0 : Number(draft.maxRPM);
    const rpmOk = Number.isInteger(rpmNum) && rpmNum >= 0;

    const changeOwner = (id: number) => {
        const owner = users.find((u) => u.id === id);
        const ids = owner ? userPlanIDs(owner) : [];
        // 换了人：方案跟着换成他自己的（他用不了的方案配上也没用）；限定的模型也清掉，因为能选的模型跟着人变。
        set({ userID: id, planIDs: ids.length > 0 ? ids : draft.planIDs, defaultPlanID: owner?.default_access_plan_id || ids[0] || draft.defaultPlanID, models: [], modelMode: 'all' });
    };

    const save = async () => {
        if (!draft.name.trim()) { toast.error(t('needName')); return; }
        if (!capOk) { toast.error(t('badCap')); return; }
        if (!rpmOk) { toast.error(t('badRpm')); return; }
        if (draft.modelMode === 'only' && draft.models.length === 0) { toast.error(t('needModel')); return; }
        if (draft.families.length === 0) { toast.error(t('needFamily')); return; }
        const expireChanged = !apiKey || (apiKey.expire_at ?? 0) !== draft.expireAt;
        if (expireChanged && isPastExpire(draft.expireAt)) { toast.error(t('pastExpire')); return; }
        const body: CreateAPIKeyRequest = {
            name: draft.name.trim(),
            user_id: isAdmin ? draft.userID : undefined,
            enabled: draft.enabled,
            expire_at: draft.expireAt,
            max_cost: capNum,
            max_rpm: rpmNum,
            supported_models: draft.modelMode === 'only' ? draft.models.join(',') : '',
            endpoint_families: draft.families,
            request_audit: draft.requestAudit,
            request_audit_threshold: Number.parseFloat(draft.requestAuditThreshold) || 0,
        };
        if (isAdmin && draft.planIDs.length > 0) {
            body.access_plan_ids = draft.planIDs;
            body.default_access_plan_id = draft.defaultPlanID && draft.planIDs.includes(draft.defaultPlanID) ? draft.defaultPlanID : draft.planIDs[0];
        }
        try {
            if (apiKey) {
                await update.mutateAsync({ ...body, id: apiKey.id });
                toast.success(t('saved', { name: body.name }));
            } else {
                await create.mutateAsync(body);
                toast.success(t('created', { name: body.name }), { description: t('createdHint') });
            }
            onClose();
        } catch (error) {
            toast.error(t('saveFailed'), { description: (error as { message?: string } | null)?.message });
        }
    };

    return (
        <>
            <DialogHead apiKey={apiKey} spent={spent} nowSec={nowSec} isAdmin={isAdmin} onClose={onClose} />
            {apiKey && (
                <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/60 px-6 py-3">
                    <Seg value={tab} onChange={onTabChange} options={[{ value: 'settings', label: t('settings') }, { value: 'usage', label: t('usage') }]} />
                    {tab === 'usage'
                        ? <UsageRangeSeg value={range} onChange={setRange} />
                        : <button type="button" className={cn(btn, 'h-8')} onClick={() => onGuide(apiKey)}><BookOpen className="size-4" />{t('guide')}</button>}
                </div>
            )}
            <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-6 pt-5 pb-6">
                {apiKey && tab === 'usage' ? (
                    <KeyUsageTab apiKey={apiKey} range={range} spent={spent} nowSec={nowSec} onViewLogs={() => onViewLogs(apiKey)} />
                ) : (
                    <div className="space-y-4">
                        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2 lg:items-start">
                            <div className="space-y-4">
                                <section className="space-y-3">
                                    <div className={cn('grid grid-cols-1 gap-3', isAdmin && 'sm:grid-cols-2')}>
                                        <label className="block">
                                            <div className={label}>{t('name')}</div>
                                            <input className={inputCls} value={draft.name} maxLength={100} placeholder={t('namePlaceholder')} onChange={(e) => set({ name: e.target.value })} autoFocus={!apiKey} />
                                        </label>
                                        {isAdmin && (
                                            <label className="block">
                                                <div className={label}>{t('owner')}<HelpTip content={t('ownerTip')} align="end" /></div>
                                                <select className={inputCls} value={draft.userID ?? ''} onChange={(e) => changeOwner(Number(e.target.value))}>
                                                    {users.map((u) => (
                                                        <option key={u.id} value={u.id}>{u.username}{u.role === 'admin' ? `（${t('roleAdmin')}）` : ''}</option>
                                                    ))}
                                                </select>
                                            </label>
                                        )}
                                    </div>
                                    <label className="flex items-center gap-3 rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
                                        <div className="min-w-0 flex-1">
                                            <div className="text-sm font-medium">{draft.enabled ? t('enabledOn') : t('enabledOff')}</div>
                                            <div className="text-xs text-muted-foreground">{t('enabledHint')}</div>
                                        </div>
                                        <Switch checked={draft.enabled} onCheckedChange={(enabled) => set({ enabled })} />
                                    </label>
                                    {apiKey && <KeyLine value={apiKey.api_key} />}
                                    <div className="rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
                                        <div className="flex items-center gap-3">
                                            <div className="min-w-0 flex-1">
                                                <div className="text-sm font-medium">{t('requestAudit')}</div>
                                                <div className="text-xs text-muted-foreground">{t('requestAuditHint')}</div>
                                            </div>
                                            <Switch checked={draft.requestAudit} onCheckedChange={(requestAudit) => set({ requestAudit })} />
                                        </div>
                                        {draft.requestAudit && (
                                            <div className="mt-2.5 flex items-center gap-2">
                                                <span className="shrink-0 text-xs text-muted-foreground">{t('requestAuditThreshold')}</span>
                                                <input
                                                    type="number" min={0} max={1} step={0.05}
                                                    value={draft.requestAuditThreshold}
                                                    onChange={(e) => set({ requestAuditThreshold: e.target.value })}
                                                    placeholder={t('requestAuditThresholdPh')}
                                                    aria-label={t('requestAuditThreshold')}
                                                    className="h-9 w-24 rounded-xl border border-border bg-background px-3 text-sm"
                                                />
                                                <span className="text-xs text-muted-foreground">{t('requestAuditThresholdHint')}</span>
                                            </div>
                                        )}
                                    </div>
                                </section>

                                <FamiliesField value={draft.families} onChange={(families) => set({ families })} />
                            </div>

                            <div className="space-y-4">
                                <ModelsField
                                    ownerID={isAdmin ? draft.userID : undefined}
                                    mode={draft.modelMode}
                                    models={draft.models}
                                    onMode={(modelMode) => set({ modelMode })}
                                    onModels={(models) => set({ models })}
                                />
                                <section className="rounded-2xl border border-border/70 p-4">
                                    <div className="mb-2 flex items-center justify-between">
                                        <h4 className="flex items-center gap-1 text-sm font-semibold">{t('plans')}<HelpTip content={isAdmin ? t('plansTip') : t('plansTipUser')} /></h4>
                                        {isAdmin && <span className="text-xs text-muted-foreground">{t('plansHint')}</span>}
                                    </div>
                                    {isAdmin ? (
                                        <PlanPicker
                                            plans={plans.filter((p) => p.enabled || draft.planIDs.includes(p.id))}
                                            value={draft.planIDs}
                                            defaultID={draft.defaultPlanID}
                                            onChange={(planIDs, defaultPlanID) => set({ planIDs, defaultPlanID })}
                                        />
                                    ) : (
                                        <div className="flex flex-wrap gap-1.5">
                                            {(apiKey?.access_plans ?? []).length === 0
                                                ? <span className="text-xs text-muted-foreground">{t('plansAuto')}</span>
                                                : apiKey!.access_plans!.map((p) => (
                                                    <Pill key={p.id} tone={p.id === (apiKey!.default_access_plan_id || apiKey!.access_plans![0].id) ? 'pri' : 'outline'}>{p.display_name?.trim() || p.slug}</Pill>
                                                ))}
                                        </div>
                                    )}
                                </section>
                            </div>
                        </div>

                        {/* 通栏底栏：这把 Key 的钱、期限和频率 */}
                        <section className="rounded-2xl border border-border/70 bg-muted/20 p-4">
                            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
                                <CapField cap={draft.cap} capOk={capOk} capNum={capNum} spent={spent} showSpent={!!apiKey} onChange={(cap) => set({ cap })} />
                                <ExpiryField expireAt={draft.expireAt} nowSec={nowSec} onChange={(expireAt) => set({ expireAt })} />
                                <RPMField value={draft.maxRPM} ok={rpmOk} onChange={(maxRPM) => set({ maxRPM })} />
                            </div>
                        </section>
                    </div>
                )}
            </div>
            {(!apiKey || tab === 'settings') && (
                <div className="flex shrink-0 items-center gap-2 border-t border-border bg-card px-6 py-4">
                    {apiKey && <button type="button" className={btnDanger} onClick={() => onDelete(apiKey)}><Trash2 className="size-4" />{t('delete')}</button>}
                    <button type="button" className={cn(btn, 'ml-auto')} onClick={onClose}>{t('cancel')}</button>
                    <button type="button" className={btnPrimary} disabled={pending} onClick={save}>
                        {pending ? <Loader2 className="size-4 animate-spin" /> : <Check className="size-4" />}
                        {apiKey ? t('save') : t('create')}
                    </button>
                </div>
            )}
        </>
    );
}

function DialogHead({ apiKey, spent, nowSec, isAdmin, onClose }: { apiKey: APIKey | null; spent: number; nowSec: number; isAdmin: boolean; onClose: () => void }) {
    const t = useTranslations('keys.drawer');
    const rel = useRelTime();
    return (
        <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-6 py-5">
            <div className="min-w-0">
                <DialogTitle className="flex min-w-0 items-center gap-2">
                    <span className="truncate text-lg font-semibold">{apiKey ? apiKey.name : t('createTitle')}</span>
                    {apiKey && <KeyStatusPill status={keyStatus(apiKey, spent, nowSec)} />}
                </DialogTitle>
                <div className="mt-1 truncate text-xs text-muted-foreground">
                    {apiKey ? (
                        <>
                            {isAdmin && apiKey.user_name ? `${t('ownedBy', { name: apiKey.user_name })} · ` : ''}#{apiKey.id}
                            {' · '}
                            {apiKey.last_used_at ? t('lastUsed', { when: rel(apiKey.last_used_at, nowSec), ip: apiKey.last_used_ip || '—' }) : t('neverUsed')}
                        </>
                    ) : t('createHint')}
                </div>
            </div>
            <button type="button" className={iconBtn} aria-label={t('close')} onClick={onClose}><X className="size-4" /></button>
        </div>
    );
}

/** 编辑时显示这把 Key（遮住中间）+ 复制完整 Key。 */
function KeyLine({ value }: { value: string }) {
    const t = useTranslations('keys.drawer');
    const [, copy] = useCopyToClipboard();
    return (
        <div className="flex items-center gap-2 rounded-2xl border border-border/70 px-4 py-2.5">
            <div className="min-w-0 flex-1">
                <div className="text-[11px] text-muted-foreground">{t('keyLabel')}</div>
                <code className="block truncate font-mono text-sm">{maskKeyLong(value)}</code>
            </div>
            <button type="button" className={cn(btn, 'h-8')} onClick={async () => { await copy(value); toast.success(t('copied')); }}>
                <Copy className="size-4" />{t('copy')}
            </button>
        </div>
    );
}

function CapField({ cap, capOk, capNum, spent, showSpent, onChange }: { cap: string; capOk: boolean; capNum: number; spent: number; showSpent: boolean; onChange: (v: string) => void }) {
    const t = useTranslations('keys.drawer');
    const s = spendState(spent, capOk ? capNum : 0);
    const unlimited = cap.trim() === '' || capNum === 0;
    return (
        <div>
            <div className={label}>{t('cap')}<HelpTip content={t('capTip')} /></div>
            <div className="flex items-center gap-2">
                <label className={cn('flex h-9 min-w-0 flex-1 items-center gap-1 rounded-xl border border-input bg-background px-3 text-sm focus-within:border-ring', !capOk && 'border-destructive')}>
                    <span className="text-muted-foreground">$</span>
                    <input inputMode="decimal" className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted-foreground" value={cap} placeholder={t('capPlaceholder')} onChange={(e) => onChange(normalizeMoneyInput(e.target.value))} />
                </label>
                <button type="button" className={cn(chip, 'h-9', unlimited && chipOn)} onClick={() => onChange('')}>{t('noCap')}</button>
            </div>
            {showSpent && (
                unlimited ? (
                    <div className="mt-2 text-xs text-muted-foreground">{t('spentOnly', { spent: formatUSD(spent) })}</div>
                ) : (
                    <>
                        <div className="mt-2 flex items-center justify-between text-xs">
                            <span className="text-muted-foreground">{t('spentLeft', { spent: formatUSD(spent), left: formatUSD(s.left) })}</span>
                            {s.level === 'over' && <span className="text-destructive">{t('usedUp')}</span>}
                            {s.level === 'near' && <span className="text-amber-700 dark:text-amber-400">{t('nearCap')}</span>}
                        </div>
                        <Bar value={s.pct} tone={s.level === 'over' ? 'danger' : 'primary'} className={cn('mt-1.5', s.level === 'near' && '[&>i]:bg-amber-500')} />
                    </>
                )
            )}
        </div>
    );
}

/** 每分钟请求上限（RPM）：滑动 60 秒窗口、0 = 不限。超了只拦这把 Key（429 + Retry-After），
 *  不熔断、不计渠道失败、也不换渠道——它和花费上限是两回事。 */
function RPMField({ value, ok, onChange }: { value: string; ok: boolean; onChange: (v: string) => void }) {
    const t = useTranslations('keys.drawer');
    const unlimited = value.trim() === '' || Number(value) === 0;
    return (
        <div>
            <div className={label}>{t('rpmLimit')}<HelpTip content={t('rpmLimitTip')} /></div>
            <div className="flex items-center gap-2">
                <input
                    type="number" min={0} step={1} inputMode="numeric"
                    className={cn(inputCls, 'min-w-0 flex-1', !ok && 'border-destructive')}
                    value={value}
                    placeholder={t('rpmLimitPlaceholder')}
                    aria-label={t('rpmLimit')}
                    onChange={(e) => onChange(e.target.value.replace(/[^\d]/g, ''))}
                />
                <button type="button" className={cn(chip, 'h-9', unlimited && chipOn)} onClick={() => onChange('')}>{t('rpmUnlimited')}</button>
            </div>
            <div className="mt-1.5 text-xs text-muted-foreground">{unlimited ? t('rpmUnlimitedHint') : t('rpmLimitHint')}</div>
        </div>
    );
}

function ExpiryField({ expireAt, nowSec, onChange }: { expireAt: number; nowSec: number; onChange: (v: number) => void }) {
    const t = useTranslations('keys.drawer');
    const te = useTranslations('keys.expiry');
    const preset = matchExpirePreset(expireAt, EXPIRE_PRESETS, nowSec);
    const e = expiryState(expireAt, nowSec);
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return (
        <div>
            <div className={label}>{t('expire')}<HelpTip content={t('expireTip')} /></div>
            <div className="flex flex-wrap items-center gap-2">
                <input
                    type="datetime-local"
                    className={cn(inputCls, 'w-auto min-w-[13rem] flex-1', e.kind === 'past' && 'border-destructive')}
                    value={unixToLocalInput(expireAt)}
                    min={unixToLocalInput(nowSec)}
                    onChange={(ev) => onChange(localInputToUnix(ev.target.value))}
                />
                <div className="flex flex-wrap gap-1.5">
                    <button type="button" className={cn(chip, preset === 0 && chipOn)} onClick={() => onChange(0)}>{te('forever')}</button>
                    {EXPIRE_PRESETS.map((d) => (
                        <button key={d} type="button" className={cn(chip, preset === d && chipOn)} onClick={() => onChange(expireAfterDays(d, nowSec))}>{t('plusDays', { n: d })}</button>
                    ))}
                </div>
            </div>
            <div className={cn('mt-1.5 text-xs', e.kind === 'past' ? 'text-destructive' : 'text-muted-foreground')}>
                {e.kind === 'forever' ? t('foreverHint') : e.kind === 'past' ? t('pastHint') : t('expireHint', { tz, n: e.days })}
            </div>
        </div>
    );
}

function ModelsField({ ownerID, mode, models, onMode, onModels }: {
    ownerID?: number;
    mode: 'all' | 'only';
    models: string[];
    onMode: (m: 'all' | 'only') => void;
    onModels: (m: string[]) => void;
}) {
    const t = useTranslations('keys.drawer');
    const { data: available = [], isLoading } = useAPIKeyModels(ownerID, { enabled: mode === 'only' });
    const [q, setQ] = useState('');
    const list = useMemo(() => {
        // 已选但现在列表里没有的（下线了 / 换了人）也列出来，方便取消。
        const extra = models.filter((m) => !available.includes(m));
        return [...extra, ...available].filter((m) => !q.trim() || m.toLowerCase().includes(q.trim().toLowerCase()));
    }, [available, models, q]);
    const toggle = (m: string) => onModels(models.includes(m) ? models.filter((x) => x !== m) : [...models, m]);
    return (
        <section className="rounded-2xl border border-border/70 p-4">
            <div className="mb-2 flex items-center justify-between gap-2">
                <h4 className="flex items-center gap-1 text-sm font-semibold">{t('models')}<HelpTip content={t('modelsTip')} /></h4>
                <Seg size="sm" value={mode} onChange={onMode} options={[{ value: 'all', label: t('modelsAll') }, { value: 'only', label: t('modelsOnly') }]} />
            </div>
            {mode === 'all' ? (
                <div className="text-xs text-muted-foreground">{t('modelsAllHint')}</div>
            ) : (
                <div>
                    <div className="flex items-center gap-2">
                        <label className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-lg border border-input bg-background px-2.5 text-xs">
                            <Search className="size-3.5 shrink-0 text-muted-foreground" />
                            <input value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('modelsSearch')} className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted-foreground" />
                        </label>
                        <span className="shrink-0 text-xs text-muted-foreground">{t('modelsPicked', { n: models.length })}</span>
                        {models.length > 0 && <button type="button" className="shrink-0 text-xs text-primary hover:underline" onClick={() => onModels([])}>{t('modelsClear')}</button>}
                    </div>
                    <div className="mt-2 max-h-64 overflow-y-auto rounded-xl border border-border/70">
                        {isLoading ? (
                            <div className="flex justify-center py-6 text-muted-foreground"><Loader2 className="size-4 animate-spin" /></div>
                        ) : list.length === 0 ? (
                            <div className="px-3 py-6 text-center text-xs text-muted-foreground">{available.length === 0 ? t('modelsNone') : t('modelsNoMatch')}</div>
                        ) : list.map((m) => {
                            const on = models.includes(m);
                            const gone = !available.includes(m);
                            return (
                                <button key={m} type="button" onClick={() => toggle(m)} className={cn('flex w-full items-center gap-2 border-b border-border/50 px-3 py-1.5 text-left text-sm last:border-b-0 hover:bg-muted/50', on && 'bg-primary/5')}>
                                    <CheckMark checked={on} />
                                    <span className="min-w-0 flex-1 truncate font-mono text-xs">{m}</span>
                                    {gone && <span className="shrink-0 text-[11px] text-amber-700 dark:text-amber-400">{t('modelGone')}</span>}
                                </button>
                            );
                        })}
                    </div>
                    <div className="mt-1.5 text-xs text-muted-foreground">{t('modelsOnlyHint')}</div>
                </div>
            )}
        </section>
    );
}

function FamiliesField({ value, onChange }: { value: KeyFamily[]; onChange: (v: KeyFamily[]) => void }) {
    const t = useTranslations('keys.drawer');
    const famLabel = useFamilyLabel();
    const toggle = (f: KeyFamily) => {
        const next = value.includes(f) ? value.filter((x) => x !== f) : [...value, f];
        if (next.length > 0) onChange(KEY_FAMILIES.filter((x) => next.includes(x)));
    };
    return (
        <section className="rounded-2xl border border-border/70 p-4">
            <div className="mb-2 flex items-center justify-between">
                <h4 className="flex items-center gap-1 text-sm font-semibold">{t('families')}<HelpTip content={t('familiesTip')} /></h4>
                <span className="text-xs text-muted-foreground">{isAllFamilies(value) ? t('familiesAll') : t('familiesSome', { n: value.length })}</span>
            </div>
            <div className="flex flex-wrap gap-2">
                {KEY_FAMILIES.map((f) => {
                    const on = value.includes(f);
                    return (
                        <button key={f} type="button" onClick={() => toggle(f)} disabled={on && value.length === 1} title={t(`familyPath.${f}`)} className={cn(chip, 'h-9 px-3', on && chipOn)}>
                            {on && <Check className="size-3.5" />}{famLabel(f)}
                        </button>
                    );
                })}
            </div>
            <div className="mt-1.5 text-xs text-muted-foreground">{t('familiesHint')}</div>
        </section>
    );
}

function KeyUsageTab({ apiKey, range, spent, nowSec, onViewLogs }: { apiKey: APIKey; range: UserUsageRange; spent: number; nowSec: number; onViewLogs: () => void }) {
    const t = useTranslations('keys.drawer');
    const tu = useTranslations('user.usage');
    const rel = useRelTime();
    const { data: usage, isLoading } = useAPIKeyUsage(apiKey.id, range);
    const s = spendState(spent, apiKey.max_cost);
    return (
        <div className="space-y-5">
            <div className="grid grid-cols-2 gap-2">
                <div className="rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
                    <div className="flex items-center gap-1 text-xs text-muted-foreground">{t('total')}<HelpTip content={t('totalTip')} /></div>
                    <div className="mt-1 flex items-baseline gap-1">
                        <span className="text-lg font-semibold tabular-nums">{formatUSD(spent)}</span>
                        {s.limited && <span className="text-xs text-muted-foreground">/ {formatUSD(apiKey.max_cost ?? 0)}</span>}
                    </div>
                    {s.limited ? <Bar value={s.pct} tone={s.level === 'over' ? 'danger' : 'primary'} className={cn('mt-1.5', s.level === 'near' && '[&>i]:bg-amber-500')} /> : <div className="text-[11px] text-muted-foreground">{t('noCap')}</div>}
                </div>
                <div className="rounded-2xl border border-border/70 bg-muted/20 px-4 py-3">
                    <div className="text-xs text-muted-foreground">{t('lastUsedTitle')}</div>
                    <div className="mt-1 text-lg font-semibold">{apiKey.last_used_at ? rel(apiKey.last_used_at, nowSec) : t('neverUsed')}</div>
                    <div className="font-mono text-[11px] text-muted-foreground">{apiKey.last_used_ip || '—'}</div>
                </div>
            </div>
            <UsageOverview usage={usage} loading={isLoading} range={range} costTip={tu('costTip')} wide />
            <button type="button" onClick={onViewLogs} className="flex w-full items-center justify-between rounded-2xl bg-muted/40 px-3 py-2.5 text-sm hover:bg-muted/70">
                <span className="flex items-center gap-2"><Logs className="size-4" />{t('viewLogs')}</span>
                <ArrowRight className="size-4 text-muted-foreground" />
            </button>
        </div>
    );
}
