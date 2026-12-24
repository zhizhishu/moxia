'use client';

import { useEffect, useRef, useState } from 'react';
import { BookOpen, Check, Copy, Loader2, Trash2, X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useCopyToClipboard } from '@uidotdev/usehooks';
import { toast } from '@/components/common/Toast';
import { logger } from '@/lib/logger';
import {
    useCreateAPIKey,
    useUpdateAPIKey,
    type APIKey,
} from '@/api/endpoints/apikey';
import { useAuthStore, type User, type UserUsageRange } from '@/api/endpoints/user';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { Switch } from '@/components/ui/switch';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import { formatUSD } from '@/components/modules/user/lib/balance-preview';
import { userPlanIDs } from '@/components/modules/user/lib/user-filters';
import { PlanPicker } from '@/components/modules/user/components/plan-picker';
import { useRelTime } from '@/components/modules/user/components/shared';
import { UsageRangeSeg } from '@/components/modules/user/components/user-usage-tab';
import { Bar, HelpTip, Pill, Seg, btn, btnDanger, btnPrimary, chip, chipOn, iconBtn, label } from '@/components/modules/user/components/ui-bits';
import { isPastExpire } from '../lib/expire';
import { keySaveBody } from '../lib/key-save';
import {
    expiryState,
    expireAfterDays,
    inspectKeyFamilies,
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
import { KeyFamilyPicker, type KeyFamilyMode } from './key-family-picker';
import { KeyCreatedPanel } from './key-created-panel';
import { ModelsField } from './key-models-field';
import { KeyUsageTab } from './key-usage-tab';
import { KeyStatusPill, keyEditInputCls } from './bits';
import { useKeyDialogFrame } from './key-dialog-frame';

export type KeyDrawerTab = 'settings' | 'usage';
const EXPIRE_PRESETS = [1, 30, 90];

/**
 * 锁定的归属（用户详情页给某个人新建 Key 时传）：只要求这三格，所以整条 User、
 * 当前登录用户（useAuthStore 的 user）都能直接传进来，不需要调用方先去裁字段。
 */
export interface KeyDrawerOwner {
    id: number;
    username: string;
    access_plans?: User['access_plans'];
}

/** 草稿里的归属：锁定的精简形状（+ 整条 User 会带来的方案 / 主档字段），planIDs 另算。 */
type DraftOwner = KeyDrawerOwner & { access_plan_ids?: number[]; default_access_plan_id?: number };

interface Draft {
    name: string;
    userID?: number;
    enabled: boolean;
    expireAt: number;
    cap: string;
    modelMode: 'all' | 'only';
    models: string[];
    familyMode: KeyFamilyMode;
    families: KeyFamily[];
    familyUnknown: string[];
    familyLegacy: boolean;
    planIDs: number[];
    defaultPlanID?: number;
}

function draftFrom(key: APIKey | null, owner: DraftOwner | undefined, ownerPlanIDs: number[], plans: AccessPlan[], nowSec: number): Draft {
    const models = keyModels(key);
    const family = inspectKeyFamilies(key);
    let planIDs: number[] = key ? keyPlanIDs(key) : ownerPlanIDs;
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
        modelMode: models.length > 0 ? 'only' : 'all',
        models,
        // 协议：没配 = 不限制；认得出 = 白名单；一条都认不出也停在空白名单，不自动扩成全部。
        familyMode: family.mode === 'all' ? 'all' : 'allowlist',
        families: family.families,
        familyUnknown: family.unknown,
        familyLegacy: family.isLegacySnapshot,
        planIDs,
        defaultPlanID: key?.default_access_plan_id || (owner && !key ? owner.default_access_plan_id : undefined) || planIDs[0],
    };
}

interface KeyDrawerProps {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    apiKey: APIKey | null;
    tab: KeyDrawerTab;
    onTabChange: (tab: KeyDrawerTab) => void;
    users: User[];
    plans: AccessPlan[];
    spentOf: (id: number) => number;
    /**
     * 传了就锁定归属（用户详情页给这个人新建 Key）：只读显示用户名、不渲全站用户下拉，
     * 可选模型按这个人的 id 拉，保存也一定发这个 id。不传 = 现有行为（管理员可选人）。
     */
    lockedUser?: KeyDrawerOwner;
    /** 新建成功回调（父页面用来刷新 / 选中）；它不影响弹窗里的一次性创建成功区。 */
    onCreated?: (created: APIKey) => void;
    onDelete: (key: APIKey) => void;
    onGuide: (key: APIKey) => void;
    onViewLogs: (key: APIKey) => void;
}
type DialogFields = Omit<KeyDrawerProps, 'open' | 'onOpenChange'> & { onClose: () => void };

// 编辑 / 新建 API Key：左栏这把 Key 本身，右栏它能用什么（模型、方案），钱和期限沉到底栏。key=null 是「新建」。
// 风控审查的两个旧字段已退役（next-1129b）：不显示、不从草稿取、不按旧对象回传（见 lib/key-save.ts）。
export function KeyDrawer({ open, onOpenChange, apiKey, tab, onTabChange, users, plans, spentOf, lockedUser, onCreated, onDelete, onGuide, onViewLogs }: KeyDrawerProps) {
    const frame = useKeyDialogFrame(open, !apiKey);
    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            {open && (
                // 无 VisualViewport 时仍有 dvh 定高；桌面沿用固有高度与无 transform 的居中。
                <DialogContent {...frame} showCloseButton={false} aria-describedby={undefined} data-key-dialog
                    className="top-0 right-0 bottom-0 left-0 m-auto flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:p-0 sm:h-fit sm:max-h-[calc(100dvh-3rem)] sm:max-w-[min(1040px,calc(100vw-3rem))]"
                >
                    <DialogBody
                        key={apiKey?.id ?? 'new'}
                        apiKey={apiKey}
                        tab={apiKey ? tab : 'settings'}
                        onTabChange={onTabChange}
                        users={users}
                        plans={plans}
                        spentOf={spentOf}
                        lockedUser={lockedUser}
                        onCreated={onCreated}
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

function DialogBody({ apiKey, tab, onTabChange, users, plans, spentOf, lockedUser, onCreated, onClose, onDelete, onGuide, onViewLogs }: DialogFields) {
    const t = useTranslations('keys.drawer');
    const me = useAuthStore((s) => s.user);
    const isAdmin = me?.role === 'admin';
    const [nowSec] = useState(() => Math.floor(Date.now() / 1000));
    // 归属：锁定就一定是锁定的那个人（连 user_id 也从这里发）；否则自己那条记录。
    const selfUser = users.find((u) => u.id === me?.id) ?? me ?? undefined;
    const draftOwner: DraftOwner | undefined = lockedUser ?? selfUser;
    // 方案 id 跟 user/lib 同一口径（userPlanIDs）；锁定的精简归属只能看到自己绑定的方案。
    const draftPlanIDs = lockedUser ? lockedUser.access_plans?.map((p) => p.id) ?? [] : selfUser ? userPlanIDs(selfUser) : [];
    const [draft, setDraft] = useState<Draft>(() => draftFrom(apiKey, draftOwner, draftPlanIDs, plans, nowSec));
    const [range, setRange] = useState<UserUsageRange>('7d');
    // 方案：只有真勾过方案 / 改过默认项才是「显式选择」。新建不出手就不发方案字段（后端让 Key 跟随主人主档）。
    const [plansTouched, setPlansTouched] = useState(false);
    // 新建成功后的一次性回显：完整 Key 只存这一次（不落存储），点完成 / 关窗就清。
    const [created, setCreated] = useState<APIKey | null>(null);
    // 协议这次动没动过：新建就是弹窗里的选择（true）；编辑从 false 起，只有真换模式 / 真勾选才算。
    const [familiesTouched, setFamiliesTouched] = useState(!apiKey);
    const create = useCreateAPIKey();
    const update = useUpdateAPIKey();
    const pending = create.isPending || update.isPending;
    // 明文 Key 只活一次：mutation 里那份（create.data）拿走后 / 组件卸载时都 reset 掉，不写任何存储。
    const dropCreateData = create.reset;
    useEffect(() => () => { dropCreateData(); }, [dropCreateData]);
    const set = (p: Partial<Draft>) => setDraft((d) => ({ ...d, ...p }));
    const spent = apiKey ? spentOf(apiKey.id) : 0;

    const capNum = draft.cap.trim() === '' ? 0 : Number(draft.cap);
    const capOk = Number.isFinite(capNum) && capNum >= 0;

    const changeOwner = (id: number) => {
        const owner = users.find((u) => u.id === id);
        const ids = owner ? userPlanIDs(owner) : [];
        // 换了人：方案跟着换成他自己的（他用不了的方案配上也没用）；限定的模型也清掉，因为能选的模型跟着人变。
        // 编辑：归属迁移照旧算一次显式方案写入（旧行为，换成他的方案）。
        // 新建：换归属只是换人，不算显式选择——顺手清掉给旧主人勾过的方案，仍然让 Key 继承新主人主档。
        setPlansTouched(!!apiKey);
        set({ userID: id, planIDs: ids.length > 0 ? ids : draft.planIDs, defaultPlanID: owner?.default_access_plan_id || ids[0] || draft.defaultPlanID, models: [], modelMode: 'all' });
    };

    // 重新定过清单：库里认不出的写法和老快照提示都不再成立（保存时整格覆盖）。
    const changeFamilies = (next: { mode: KeyFamilyMode; families: KeyFamily[] }) => {
        setFamiliesTouched(true);
        set({ familyMode: next.mode, families: next.families, familyUnknown: [], familyLegacy: false });
    };

    const save = async () => {
        if (!draft.name.trim()) { toast.error(t('needName')); return; }
        if (!capOk) { toast.error(t('badCap')); return; }
        if (draft.modelMode === 'only' && draft.models.length === 0) { toast.error(t('needModel')); return; }
        // 白名单至少留一个：只在真改过协议时拦。没动过就不发这一格，认不出的旧配置也能先改名字 / 额度。
        if (draft.familyMode === 'allowlist' && familiesTouched && draft.families.length === 0) { toast.error(t('needFamily')); return; }
        const expireChanged = !apiKey || (apiKey.expire_at ?? 0) !== draft.expireAt;
        if (expireChanged && isPastExpire(draft.expireAt)) { toast.error(t('pastExpire')); return; }
        // 整行 body 的拼法（含哪些旧字段不回传）见 lib/key-save.ts。锁定归属时归属一律用锁定的那个 id。
        const body = keySaveBody({
            existing: apiKey, isAdmin, name: draft.name, userID: lockedUser ? lockedUser.id : draft.userID,
            enabled: draft.enabled, expireAt: draft.expireAt, maxCost: capNum,
            modelMode: draft.modelMode, models: draft.models, families: draft.families,
            familyMode: draft.familyMode, familiesTouched, planIDs: draft.planIDs,
            defaultPlanID: draft.defaultPlanID, plansTouched,
        });
        try {
            if (apiKey) {
                await update.mutateAsync({ ...body, id: apiKey.id });
                toast.success(t('saved', { name: body.name }));
                onClose();
            } else {
                // 新建成功不关窗：把完整 Key 一次性回显出来（关掉就清）。
                const made = await create.mutateAsync(body);
                toast.success(t('created', { name: body.name }));
                // 先把明文落进成功区并清掉 mutation 副本，最后才回调父页面：
                // 回调是别人的代码，抛错也不能把这份 Key 弄丢（明文只在这里出现一次）。
                setCreated(made);
                dropCreateData();
                try { onCreated?.(made); } catch (err) { logger.error('onCreated callback failed (key already created):', err); }
            }
        } catch (error) {
            toast.error(t('saveFailed'), { description: (error as { message?: string } | null)?.message });
        }
    };

    // 一次性创建成功区：点「完成」先清掉手里这份完整 Key（state + mutation 副本），再关窗。
    const finish = () => { setCreated(null); dropCreateData(); onClose(); };
    if (created) return <KeyCreatedPanel created={created} onDone={finish} />;

    return (
        <>
            <div data-key-scroll className="min-h-0 min-w-0 flex-auto overflow-y-auto overscroll-contain [-webkit-overflow-scrolling:touch] max-md:[overflow-wrap:anywhere] md:contents">
            <DialogHead apiKey={apiKey} spent={spent} nowSec={nowSec} isAdmin={isAdmin} onClose={onClose} />
            {apiKey && (
                <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/60 px-4 py-3 sm:px-6">
                    <Seg glide value={tab} onChange={onTabChange} options={[{ value: 'settings', label: t('settings') }, { value: 'usage', label: t('usage') }]} />
                    {tab === 'usage'
                        ? <UsageRangeSeg value={range} onChange={setRange} />
                        : <button type="button" data-compact="true" className={cn(btn, 'h-8')} onClick={() => onGuide(apiKey)}><BookOpen className="size-4" />{t('guide')}</button>}
                </div>
            )}
            <div className="min-h-0 min-w-0 flex-auto px-4 pt-4 pb-6 sm:px-6 md:overflow-y-auto md:overscroll-contain md:pt-5">
                <div key={apiKey ? tab : 'new'} className="animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                {apiKey && tab === 'usage' ? (
                    <KeyUsageTab apiKey={apiKey} range={range} spent={spent} nowSec={nowSec} onViewLogs={() => onViewLogs(apiKey)} />
                ) : (
                    <div className="space-y-4">
                        <div className="grid grid-cols-4 gap-4 lg:grid-cols-8 lg:items-start">
                            <div className="col-span-4 min-w-0 space-y-4">
                                <section className="space-y-3">
                                    <div className="grid grid-cols-4 items-start gap-3">
                                        <label className={cn('col-span-4 block min-w-0', (isAdmin || lockedUser) && 'sm:col-span-2')}>
                                            <div className={label}>{t('name')}</div>
                                            <input data-key-name className={keyEditInputCls} value={draft.name} maxLength={100} placeholder={t('namePlaceholder')} onChange={(e) => set({ name: e.target.value })} />
                                        </label>
                                        {lockedUser ? (
                                            <div className="col-span-4 block min-w-0 sm:col-span-2">
                                                <div className={label}>{t('owner')}<HelpTip content={t('ownerTip')} align="end" /></div>
                                                {/* 锁定的归属：只读显示这个人，不摆全站用户下拉；保存时发的也是这个 id。 */}
                                                <div data-key-owner-locked className="flex h-9 min-w-0 items-center gap-2 rounded-xl border border-input bg-muted/40 px-3 text-sm max-sm:min-h-11">
                                                    <span className="min-w-0 flex-1 truncate">{lockedUser.username}</span>
                                                    <span className="shrink-0 text-xs text-muted-foreground">{t('ownerLocked')}</span>
                                                </div>
                                            </div>
                                        ) : isAdmin && (
                                            <div className="col-span-4 block min-w-0 sm:col-span-2">
                                                <div className={label}>{t('owner')}<HelpTip content={t('ownerTip')} align="end" /></div>
                                                {/* 用户多了原生 select 没法搜：换成能按用户名搜的下拉（值仍是 user id）。 */}
                                                <SearchableSelect
                                                    id="key-owner"
                                                    ariaLabel={t('owner')}
                                                    className="w-full min-w-0"
                                                    contentClassName="max-md:[&_input]:text-base"
                                                    value={draft.userID === undefined ? '' : String(draft.userID)}
                                                    onValueChange={(value) => changeOwner(Number(value))}
                                                    options={users.map((u) => ({ value: String(u.id), label: u.role === 'admin' ? `${u.username}（${t('roleAdmin')}）` : u.username, keywords: `${u.username} #${u.id}` }))}
                                                    placeholder={t('owner')}
                                                    searchPlaceholder={t('owner')}
                                                />
                                            </div>
                                        )}
                                    </div>
                                    <label className="flex items-center gap-3 rounded-2xl bg-surface-region px-4 py-3" data-slot="region">
                                        <div className="min-w-0 flex-1">
                                            <div className="text-sm font-medium">{draft.enabled ? t('enabledOn') : t('enabledOff')}</div>
                                            <div className="text-xs text-muted-foreground">{t('enabledHint')}</div>
                                        </div>
                                        <Switch checked={draft.enabled} onCheckedChange={(enabled) => set({ enabled })} />
                                    </label>
                                    {apiKey && <KeyLine value={apiKey.api_key} />}
                                </section>

                                <KeyFamilyPicker mode={draft.familyMode} families={draft.families} unknown={draft.familyUnknown} legacySnapshot={draft.familyLegacy} onChange={changeFamilies} />
                            </div>

                            <div className="col-span-4 min-w-0 space-y-4">
                                <ModelsField
                                    ownerID={lockedUser ? lockedUser.id : isAdmin ? draft.userID : undefined}
                                    mode={draft.modelMode}
                                    models={draft.models}
                                    onMode={(modelMode) => set({ modelMode })}
                                    onModels={(models) => set({ models })}
                                />
                                <section className="rounded-2xl bg-surface-region p-4" data-slot="region">
                                    <div className="mb-2 flex min-w-0 flex-wrap items-center justify-between gap-2">
                                        <h4 className="flex min-w-0 items-center gap-1 text-sm font-semibold">{t('plans')}<HelpTip content={isAdmin ? t('plansTip') : t('plansTipUser')} /></h4>
                                        {isAdmin && <span className="min-w-0 text-xs text-muted-foreground">{t('plansHint')}</span>}
                                    </div>
                                    {isAdmin ? (
                                        <PlanPicker
                                            plans={plans.filter((p) => p.enabled || draft.planIDs.includes(p.id))}
                                            value={draft.planIDs}
                                            defaultID={draft.defaultPlanID}
                                            onChange={(planIDs, defaultPlanID) => { set({ planIDs, defaultPlanID }); setPlansTouched(true); }}
                                        />
                                    ) : (
                                        <div className="flex flex-wrap gap-1.5">
                                            {(apiKey?.access_plans ?? []).length === 0
                                                ? <span className="text-xs text-muted-foreground">{t('plansAuto')}</span>
                                                : apiKey!.access_plans!.map((p) => (
                                                    <Pill key={p.id} className="max-md:whitespace-normal max-md:[overflow-wrap:anywhere]" tone={p.id === (apiKey!.default_access_plan_id || apiKey!.access_plans![0].id) ? 'pri' : 'outline'}>{p.display_name?.trim() || p.slug}</Pill>
                                                ))}
                                        </div>
                                    )}
                                    {/* 绑定模式：跟随主档 / 显式绑定。管理员一动手选方案就变显式，这里如实标出来。 */}
                                    <div className="mt-2 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground" data-key-plan-follows={apiKey?.access_plan_follows_user ? 'true' : 'false'}>
                                        {apiKey == null
                                            ? <><Pill tone="outline">{t('planFollows')}</Pill><span>{t('planFollowsNewHint')}</span></>
                                            : apiKey.access_plan_follows_user
                                                ? <><Pill tone="pri">{t('planFollows')}</Pill><span>{t('planFollowsHint')}</span></>
                                                : null}
                                    </div>
                                </section>
                            </div>
                        </div>

                        <section className="rounded-2xl bg-surface-region p-4" data-slot="region">
                            <div className="grid grid-cols-4 gap-4">
                                <CapField className="col-span-4 min-w-0 sm:col-span-2" cap={draft.cap} capOk={capOk} capNum={capNum} spent={spent} showSpent={!!apiKey} onChange={(cap) => set({ cap })} />
                                <ExpiryField className="col-span-4 min-w-0 sm:col-span-2" expireAt={draft.expireAt} nowSec={nowSec} onChange={(expireAt) => set({ expireAt })} />
                            </div>
                        </section>
                    </div>
                )}
                </div>
            </div>
            </div>
            {(!apiKey || tab === 'settings') && (
                <div data-key-actions className="flex min-w-0 shrink-0 flex-wrap items-center gap-2 border-t border-border bg-card px-4 py-2 sm:px-6 md:py-4">
                    {apiKey && <button type="button" className={btnDanger} onClick={() => onDelete(apiKey)}><Trash2 className="size-4" />{t('delete')}</button>}
                    <button type="button" className={cn(btn, 'ml-auto')} onClick={onClose}>{t('cancel')}</button>
                    <button type="button" className={btnPrimary} disabled={pending} onClick={save}>
                        {pending ? <Loader2 className="size-4 animate-spin" /> : <Check className="size-4" />}
                        <span data-slot="state-stack"><span key={apiKey ? 'save' : 'create'} data-state-label="">{apiKey ? t('save') : t('create')}</span><span aria-hidden="true" data-ghost={t('save')} /><span aria-hidden="true" data-ghost={t('create')} /></span>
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
        <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-4 py-2 sm:px-6 md:py-5">
            <div className="min-w-0">
                <DialogTitle tabIndex={-1} className="flex min-w-0 items-center gap-2 outline-none">
                    <span className="min-w-0 truncate text-lg font-semibold" title={apiKey?.name}>{apiKey ? apiKey.name : t('createTitle')}</span>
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
    // 复制后就地给一句「已复制」（1600ms 后回到「复制」），不弹 toast 跳宽度；卸载时清定时器。
    const [copied, setCopied] = useState(false);
    const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
    useEffect(() => () => { if (timer.current) clearTimeout(timer.current); }, []);
    const flash = () => { setCopied(true); if (timer.current) clearTimeout(timer.current); timer.current = setTimeout(() => setCopied(false), 1600); };
    return (
        <div className="flex items-center gap-2 rounded-xl p-3" data-slot="code-region">
            <div className="min-w-0 flex-1">
                <div className="text-[11px] text-muted-foreground">{t('keyLabel')}</div>
                <code className="block truncate font-mono text-sm">{maskKeyLong(value)}</code>
            </div>
            <button type="button" data-compact="true" className={cn(btn, 'h-8')} onClick={async () => { await copy(value); flash(); toast.success(t('copied')); }}>
                {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
                {t('copy')}
            </button>
        </div>
    );
}


function CapField({ cap, capOk, capNum, spent, showSpent, onChange, className }: { cap: string; capOk: boolean; capNum: number; spent: number; showSpent: boolean; onChange: (v: string) => void; className?: string }) {
    const t = useTranslations('keys.drawer');
    const s = spendState(spent, capOk ? capNum : 0);
    const unlimited = cap.trim() === '' || capNum === 0;
    return (
        <div className={className}>
            <div className={label}>{t('cap')}<HelpTip content={t('capTip')} /></div>
            <div className="flex items-center gap-2">
                <label className={cn('flex h-11 min-w-0 flex-1 items-center gap-1 rounded-xl border border-input bg-background px-3 text-sm focus-within:border-ring md:h-9', !capOk && 'border-destructive')}>
                    <span className="text-muted-foreground">$</span>
                    <input inputMode="decimal" className="h-full min-h-0 min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground md:text-sm" value={cap} placeholder={t('capPlaceholder')} onChange={(e) => onChange(normalizeMoneyInput(e.target.value))} />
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

function ExpiryField({ expireAt, nowSec, onChange, className }: { expireAt: number; nowSec: number; onChange: (v: number) => void; className?: string }) {
    const t = useTranslations('keys.drawer');
    const te = useTranslations('keys.expiry');
    const preset = matchExpirePreset(expireAt, EXPIRE_PRESETS, nowSec);
    const e = expiryState(expireAt, nowSec);
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return (
        <div className={className}>
            <div className={label}>{t('expire')}<HelpTip content={t('expireTip')} /></div>
            <div className="flex flex-wrap items-center gap-2">
                <input
                    type="datetime-local"
                    className={cn(keyEditInputCls, 'basis-full md:w-auto md:min-w-[13rem] md:flex-1', e.kind === 'past' && 'border-destructive')}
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
