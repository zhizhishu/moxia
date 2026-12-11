'use client';

import { useState } from 'react';
import { Ban, CircleCheck, Copy, Loader2, Logs, Pencil, Plus, Trash2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useCopyToClipboard } from '@uidotdev/usehooks';
import { toast } from '@/components/common/Toast';
import { useAPIKeyList, useBatchAPIKeys, useDeleteAPIKey, type APIKey } from '@/api/endpoints/apikey';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { useStatsAPIKey } from '@/api/endpoints/stats';
import type { User } from '@/api/endpoints/user';
import { SafeText } from '@/components/common/SafeText';
import { useNavStore } from '@/components/modules/navbar/nav-store';
import { useLogPresetStore } from '@/components/modules/log/log-preset';
import { AccessCell, KeyStatusPill, MaskedKey, PlanCell } from '@/components/modules/key/components/bits';
import { KeyDrawer, type KeyDrawerTab } from '@/components/modules/key/components/key-drawer';
import { KeyGuideDialog } from '@/components/modules/key/components/key-guide-dialog';
import { keyStatus } from '@/components/modules/key/lib/key-filters';
import { cn } from '@/lib/utils';
import { IntentActions, INTENT_ROW } from '../../../ui/intent-actions';
import { nowUnix } from '../lib/format';
import { ConfirmDialog } from './confirm-dialog';
import { btnPrimary, iconBtn } from './ui-bits';

/** 一行一把 Key 上的五个动作：复制 / 编辑 / 启停 / 看日志 / 删除。 */
interface KeyRowHandlers {
    onCopy: (key: APIKey) => void;
    onEdit: (key: APIKey) => void;
    onToggle: (key: APIKey) => void;
    onViewLogs: (key: APIKey) => void;
    onDelete: (key: APIKey) => void;
}

/**
 * 用户抽屉第 7 页签：这个人自己的 API Key。
 *
 * - 列表只拉他的：`useAPIKeyList({ userID })`，不再把全站 Key 拉下来在浏览器里筛。
 * - 编辑 / 新建复用 Key 页同一个 `KeyDrawer`，归属锁死在这个人身上（`lockedUser`）；新建成功后
 *   KeyDrawer 自己停在「明文只显示一次」的回显页，这里不关它（不传 onCreated）。
 * - 复制 / 状态 / 方案 / 协议徽标全部复用 key 模块的 bits，不另写一套。
 */
export function UserAPIKeys({ user, onClose }: { user: User; onClose: () => void }) {
    const t = useTranslations('user');
    const { data: list = [], isLoading } = useAPIKeyList({ userID: user.id });
    const { data: keyStats = [] } = useStatsAPIKey();
    const { data: plans = [] } = useAccessPlanList();
    const batch = useBatchAPIKeys();
    const remove = useDeleteAPIKey();
    const setActiveItem = useNavStore((s) => s.setActiveItem);
    const [, copy] = useCopyToClipboard();
    const [nowSec] = useState(nowUnix);
    const [drawer, setDrawer] = useState<{ open: boolean; keyID: number | null; tab: KeyDrawerTab }>({ open: false, keyID: null, tab: 'settings' });
    const [guide, setGuide] = useState<{ open: boolean; keyID: number | null; n: number }>({ open: false, keyID: null, n: 0 });
    const [deleteTarget, setDeleteTarget] = useState<APIKey | null>(null);
    // Hook 已按 userID 收过一次，这里再按 user_id 兜一层：万一回落到全站列表也不会串到别人。
    const keys = list.filter((k) => k.user_id === user.id);
    const spentOf = (id: number) => keyStats.find((s) => s.api_key_id === id)?.total_cost.raw ?? 0;
    const drawerKey = drawer.keyID ? keys.find((k) => k.id === drawer.keyID) ?? null : null;
    const fail = (error: unknown) => toast.error(t('keys.failed'), { description: (error as { message?: string } | null)?.message });

    const openGuide = (key?: APIKey | null) => {
        const pick = key ?? keys.find((k) => keyStatus(k, spentOf(k.id), nowSec) === 'ok') ?? keys[0];
        setGuide((g) => ({ open: true, keyID: pick?.id ?? null, n: g.n + 1 }));
    };
    // 启停走批量接口（单把也走它）：后端逐条回执，哪把没成、为什么，原样报出来。
    const toggle = (key: APIKey) => batch.mutate({ ids: [key.id], action: key.enabled ? 'disable' : 'enable' }, {
        onSuccess: (res) => (res.failed.length > 0
            ? toast.error(t('keys.failed'), { description: res.failed[0].error })
            : toast.success(t('keys.toggled'))),
        onError: fail,
    });
    const handlers: KeyRowHandlers = {
        onCopy: async (key) => { await copy(key.api_key); toast.success(t('keys.copied', { name: key.name })); },
        onEdit: (key) => setDrawer({ open: true, keyID: key.id, tab: 'settings' }),
        onToggle: toggle,
        // 日志页按这把 Key 筛（apiKeyId），不是只按人：点进去看到的就是它自己的请求。
        onViewLogs: (key) => {
            useLogPresetStore.getState().setPreset({ apiKeyId: key.id });
            setDrawer((d) => ({ ...d, open: false }));
            onClose();
            setActiveItem('log');
        },
        onDelete: (key) => { setDrawer((d) => ({ ...d, open: false })); setDeleteTarget(key); },
    };

    return (
        <div className="space-y-4">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
                <h4 className="flex min-w-0 flex-1 flex-wrap items-center gap-2 text-sm font-semibold">
                    <span className="min-w-0 truncate">{t('keys.title', { name: user.username })}</span>
                    <span className="shrink-0 text-xs font-normal tabular-nums text-muted-foreground">{t('keys.count', { n: keys.length })}</span>
                </h4>
                <button type="button" className={btnPrimary} onClick={() => setDrawer({ open: true, keyID: null, tab: 'settings' })}>
                    <Plus className="size-4" />{t('keys.add')}
                </button>
            </div>

            {isLoading ? (
                <div className="flex justify-center py-12 text-muted-foreground"><Loader2 className="size-5 animate-spin" /></div>
            ) : keys.length === 0 ? (
                <div className="rounded-2xl border border-dashed border-border/70 px-4 py-8 text-center text-xs text-muted-foreground">{t('keys.empty')}</div>
            ) : (
                <div className="grid min-w-0 grid-rows-[1fr] animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none"><ul data-user-keys className="-m-1 min-h-0 space-y-2 overflow-hidden p-1 text-sm">
                    {keys.map((key) => <UserKeyRow key={key.id} apiKey={key} spent={spentOf(key.id)} nowSec={nowSec} handlers={handlers} />)}
                </ul></div>
            )}

            <KeyDrawer
                open={drawer.open && (drawer.keyID === null || drawerKey !== null)}
                onOpenChange={(open) => setDrawer((d) => ({ ...d, open }))}
                apiKey={drawerKey}
                tab={drawer.tab}
                onTabChange={(tab) => setDrawer((d) => ({ ...d, tab }))}
                users={[user]}
                plans={plans}
                spentOf={spentOf}
                lockedUser={user}
                onDelete={handlers.onDelete}
                onGuide={(key) => openGuide(key)}
                onViewLogs={handlers.onViewLogs}
            />
            <KeyGuideDialog key={`${guide.keyID ?? 'none'}-${guide.n}`} open={guide.open} onOpenChange={(open) => setGuide((g) => ({ ...g, open }))}
                keys={keys} keyID={guide.keyID} spentOf={spentOf} />
            <ConfirmDialog
                open={deleteTarget !== null}
                onOpenChange={(o) => { if (!o) setDeleteTarget(null); }}
                title={t('keys.deleteTitle')}
                description={deleteTarget ? t('keys.deleteDesc', { name: deleteTarget.name }) : undefined}
                confirmLabel={t('keys.delete')}
                danger
                pending={remove.isPending}
                onConfirm={() => deleteTarget && remove.mutate(deleteTarget.id, {
                    onSuccess: () => { toast.success(t('keys.deleted', { name: deleteTarget.name })); setDeleteTarget(null); },
                    onError: fail,
                })}
            />
        </div>
    );
}

/** 一把 Key 一行：名称 + 状态 + 遮罩的 Key + 方案 / 协议徽标；右侧复制、编辑、启停、看日志、删除（手机 44px 热区）。 */
function UserKeyRow({ apiKey, spent, nowSec, handlers }: { apiKey: APIKey; spent: number; nowSec: number; handlers: KeyRowHandlers }) {
    const t = useTranslations('user');
    const status = keyStatus(apiKey, spent, nowSec);
    return (
        <li data-user-key={apiKey.id} className={cn(INTENT_ROW, 'flex flex-wrap items-start gap-2 rounded-2xl px-3 py-3', status === 'off' && 'opacity-70')}>
            <div className="min-w-0 flex-1">
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <SafeText value={apiKey.name} className="min-w-0 font-medium" />
                    <KeyStatusPill status={status} />
                </div>
                <div className="mt-1 flex min-w-0 flex-wrap items-center gap-2">
                    <MaskedKey value={apiKey.api_key} />
                    <PlanCell apiKey={apiKey} />
                </div>
                <div className="mt-1 min-w-0"><AccessCell apiKey={apiKey} /></div>
            </div>
            <div className="flex w-full shrink-0 items-center justify-end gap-1 sm:w-auto">
                <button type="button" className={iconBtn} aria-label={t('keys.copy')} onClick={() => handlers.onCopy(apiKey)}><Copy className="size-4" /></button>
                <button type="button" className={iconBtn} aria-label={t('keys.edit')} onClick={() => handlers.onEdit(apiKey)}><Pencil className="size-4" /></button>
                <button type="button" className={iconBtn} aria-label={apiKey.enabled ? t('keys.disable') : t('keys.enable')} onClick={() => handlers.onToggle(apiKey)}>
                    {apiKey.enabled ? <Ban className="size-4" /> : <CircleCheck className="size-4" />}
                </button>
                <button type="button" className={iconBtn} aria-label={t('keys.viewLogs')} onClick={() => handlers.onViewLogs(apiKey)}><Logs className="size-4" /></button>
                <IntentActions className="justify-end">
                    <button type="button" className={cn(iconBtn, 'hover:bg-destructive/10 hover:text-destructive')} aria-label={t('keys.delete')} onClick={() => handlers.onDelete(apiKey)}><Trash2 className="size-4" /></button>
                </IntentActions>
            </div>
        </li>
    );
}
