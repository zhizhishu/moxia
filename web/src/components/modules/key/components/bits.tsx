'use client';

import { createContext, useContext, type ReactNode } from 'react';
import { useTranslations } from 'next-intl';
import type { APIKey } from '@/api/endpoints/apikey';
import { CopyIconButton } from '@/components/common/CopyButton';
import { cn } from '@/lib/utils';
import { formatUSD } from '@/components/modules/user/lib/balance-preview';
import { useRelTime } from '@/components/modules/user/components/shared';
import { Bar, Pill, Tip } from '@/components/modules/user/components/ui-bits';
import { expiryState, formatSpendPct, inspectKeyFamilies, keyModels, maskKey, spendState, type KeyFamily, type KeyStatus } from '../lib/key-filters';

export const inputCls = 'flex h-9 w-full rounded-xl border border-input bg-background px-3 text-sm outline-none focus:border-ring disabled:opacity-60';
export const keyEditInputCls = cn(inputCls, 'min-w-0 max-w-full text-base max-md:min-h-11 md:text-sm');

/**
 * 「这把 Key 到底用过没有」的判定来源：统计里有请求 / token 用量就算用过，哪怕 Key 上的
 * last_used_at 还没回写（老数据、调用没走完整链路）。列表页拿得到用量、渲染在 keys-table /
 * keys-mobile-list 里，所以用这层最小 context 桥把判定传下去：不给 APIKey 塞隐形字段，
 * 也不伪造时间戳和 IP。显式传 hasUsage 时以显式值为准。
 */
const KeyUsageContext = createContext<((id: number) => boolean) | undefined>(undefined);

export function KeyUsageProvider({ hasUsageOf, children }: { hasUsageOf?: (id: number) => boolean; children: ReactNode }) {
    return <KeyUsageContext.Provider value={hasUsageOf}>{children}</KeyUsageContext.Provider>;
}

export function useFamilyLabel() {
    const t = useTranslations('keys.family');
    return (f: KeyFamily) => t(f);
}

export function KeyStatusPill({ status }: { status: KeyStatus }) {
    const t = useTranslations('keys.status');
    const tone = status === 'ok' ? 'ok' : status === 'off' ? 'off' : status === 'expired' ? 'warn' : 'bad';
    return <Tip content={t(`${status}Tip`)}><Pill tone={tone}>{t(status)}</Pill></Tip>;
}

/** sk-…Hm4q + 复制（复制的是完整 Key）。 */
export function MaskedKey({ value, className }: { value: string; className?: string }) {
    const t = useTranslations('keys.table');
    return (
        <span className={cn('inline-flex min-w-0 shrink-0 items-center gap-0.5 whitespace-nowrap', className)}>
            <span className="min-w-0 truncate font-mono text-xs text-muted-foreground" title={t('maskedTip')}>{maskKey(value)}</span>
            <CopyIconButton
                data-compact="true"
                text={value}
                className="inline-flex size-5 shrink-0 items-center justify-center rounded-md leading-none text-muted-foreground hover:bg-muted hover:text-foreground max-sm:min-h-0 max-sm:min-w-0"
                copyIconClassName="size-3"
                checkIconClassName="size-3"
            />
        </span>
    );
}

/**
 * 已用金额：formatUSD 在 [0.01, 1) 区间只给两位小数，小额花销会读成 $0.00 或丢细节，
 * 这里多留一位（如 $0.135）；其余区间（含 <0.01 的 4 位小数）沿用 formatUSD。
 */
function formatSpentAmount(value: number): string {
    const abs = Math.abs(value);
    if (abs >= 0.01 && abs < 1) return `$${abs.toFixed(3)}`;
    return formatUSD(value);
}

export function SpendCell({ spent, cap, unpriced, className }: { spent: number; cap?: number; unpriced?: boolean; className?: string }) {
    const t = useTranslations('keys.table');
    const s = spendState(spent, cap);
    // 有 token 用量、累计费用却是 $0：徽章只敢说事实「0 元用量」（unpricedNote 已改成这个短标），
    // 「已有 token 用量、累计费用 $0」放在悬停说明（unpricedTip）里，不再把它写成「未定价」这种推断。
    const unpricedBadge = unpriced ? (
        <span title={t('unpricedTip')} className="mt-0.5 inline-flex rounded-md bg-muted px-1.5 text-[11px] leading-5 text-muted-foreground">{t('unpricedNote')}</span>
    ) : null;
    if (!s.limited) {
        return (
            <div className={className}>
                <div className="text-sm font-medium tabular-nums">{formatSpentAmount(spent)}</div>
                <div className="text-[11px] text-muted-foreground">{t('noCap')}</div>
                {unpricedBadge}
            </div>
        );
    }
    // 有花销但占比极小时，进度条至少画 2%，不然看不见条；文字和档位仍用真实 pct。
    const barPct = spent > 0 ? Math.max(s.pct, 2) : s.pct;
    return (
        <Tip content={t('spendTip', { spent: formatUSD(spent), cap: formatUSD(cap ?? 0), left: formatUSD(s.left) })}>
            <div tabIndex={0} className={cn('w-[8.5rem] outline-none', className)}>
                <div className="text-sm tabular-nums"><span className="font-medium">{formatSpentAmount(spent)}</span><span className="text-xs text-muted-foreground"> / {formatUSD(cap ?? 0)}</span><span className="text-xs text-muted-foreground"> · {formatSpendPct(s.pct)}</span></div>
                <Bar value={barPct} tone={s.level === 'over' ? 'danger' : 'primary'} className={cn('mt-1.5', s.level === 'near' && '[&>i]:bg-amber-500')} />
                {unpricedBadge}
            </div>
        </Tip>
    );
}

export function ExpiryCell({ expireAt, nowSec }: { expireAt?: number; nowSec: number }) {
    const t = useTranslations('keys.expiry');
    const e = expiryState(expireAt, nowSec);
    const at = expireAt ? new Date(expireAt * 1000).toLocaleString([], { year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '';
    if (e.kind === 'forever') return <span className="text-sm text-muted-foreground">{t('forever')}</span>;
    return (
        <Tip content={t('at', { at })}>
            <span tabIndex={0} className={cn('text-sm whitespace-nowrap outline-none', e.kind === 'past' ? 'text-destructive' : e.soon ? 'text-amber-700 dark:text-amber-400' : '')}>
                {e.kind === 'past' ? t('pastDays', { n: e.days }) : t('leftDays', { n: e.days })}
            </span>
        </Tip>
    );
}

const familyBadge = 'rounded-md bg-muted px-1.5 text-[11px] leading-5 text-muted-foreground';

/**
 * 能用：模型（全部 / N 个）+ 协议。协议分三种，不能混成一堆：
 *  - 不限制（没配）：「全部协议」+ 说明，不是「把四个都列出来」——以后新加的协议也自动能用；
 *  - 白名单：只列出来的那几个（四个全列也是四个徽章，一眼看得出不是不限制）；
 *    老版本只能写三个的那种快照额外挂 legacyScopeTip；
 *  - 认不出：只给告警徽章（后端会拒掉整把 Key），绝不显示成「全部」放开。
 */
export function AccessCell({ apiKey }: { apiKey: APIKey }) {
    const t = useTranslations('keys.table');
    const famLabel = useFamilyLabel();
    const models = keyModels(apiKey);
    const family = inspectKeyFamilies(apiKey);
    return (
        <div className="min-w-0">
            {models.length === 0 ? (
                <Tip content={t('allModelsTip')}><span tabIndex={0} className="text-sm outline-none">{t('allModels')}</span></Tip>
            ) : (
                <Tip content={<span className="block max-h-48 overflow-hidden font-mono">{models.slice(0, 12).map((m) => <span key={m} className="block">{m}</span>)}{models.length > 12 && <span className="block">+{models.length - 12}</span>}</span>}>
                    <span tabIndex={0} className="text-sm font-medium outline-none">{t('nModels', { n: models.length })}</span>
                </Tip>
            )}
            <div className="mt-0.5 flex flex-wrap gap-1">
                {family.mode === 'all' ? (
                    <Tip content={t('allProtocolsTip')}><span tabIndex={0} className="text-[11px] text-muted-foreground outline-none">{t('allProtocols')}</span></Tip>
                ) : family.isLegacySnapshot ? (
                    <Tip content={t('legacyScopeTip')}>
                        <span tabIndex={0} className="flex flex-wrap gap-1 outline-none">
                            {family.families.map((f) => <span key={f} className={familyBadge}>{famLabel(f)}</span>)}
                        </span>
                    </Tip>
                ) : family.families.map((f) => <span key={f} className={familyBadge}>{famLabel(f)}</span>)}
                {family.unknown.length > 0 && (
                    <Tip content={<span className="block max-h-24 overflow-hidden font-mono">{family.unknown.map((raw) => <span key={raw} className="block">{raw || '—'}</span>)}</span>}>
                        <span tabIndex={0} className="rounded-md bg-destructive/10 px-1.5 text-[11px] leading-5 text-destructive outline-none">{t('unknownProtocols')}</span>
                    </Tip>
                )}
            </div>
        </div>
    );
}

export function PlanCell({ apiKey }: { apiKey: APIKey }) {
    const plans = apiKey.access_plans ?? [];
    if (plans.length === 0) return <span className="text-muted-foreground">—</span>;
    const def = apiKey.default_access_plan_id || plans[0]?.id;
    return (
        <div className="flex flex-wrap gap-1">
            {plans.map((p) => (
                <Pill key={p.id} tone={p.id === def ? 'pri' : 'outline'} className={cn(!p.enabled && 'opacity-50 line-through')}>
                    {p.display_name?.trim() || p.slug || `#${p.id}`}
                </Pill>
            ))}
        </div>
    );
}

export function LastUsedCell({ apiKey, nowSec, hasUsage }: { apiKey: APIKey; nowSec: number; hasUsage?: boolean }) {
    const rel = useRelTime();
    const t = useTranslations('keys.table');
    const hasUsageOf = useContext(KeyUsageContext);
    if (!apiKey.last_used_at) {
        // 没有时间不等于没用过：统计里有请求 / token 用量就说明用过（只是时间没回写）。
        // 显式传入优先，没传就按 context 里的用量表兜底；两样都没有才是「没用过」。
        const used = hasUsage ?? hasUsageOf?.(apiKey.id) ?? false;
        return <span className="text-sm text-muted-foreground">{used ? t('usedPreviously') : t('neverUsed')}</span>;
    }
    return (
        <Tip content={new Date(apiKey.last_used_at * 1000).toLocaleString()} align="end">
            <div tabIndex={0} className="outline-none">
                <div className="text-sm whitespace-nowrap">{rel(apiKey.last_used_at, nowSec)}</div>
                {apiKey.last_used_ip && <div className="font-mono text-[11px] text-muted-foreground">{apiKey.last_used_ip}</div>}
            </div>
        </Tip>
    );
}
