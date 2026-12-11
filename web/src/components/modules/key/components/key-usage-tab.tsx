'use client';

import { ArrowRight, Logs } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAPIKeyUsage, type APIKey } from '@/api/endpoints/apikey';
import type { UserUsageRange } from '@/api/endpoints/user';
import { cn } from '@/lib/utils';
import { formatUSD } from '@/components/modules/user/lib/balance-preview';
import { useRelTime } from '@/components/modules/user/components/shared';
import { UsageOverview } from '@/components/modules/user/components/user-usage-tab';
import { LoadFailure, LoadPending } from '@/components/modules/user/components/query-state';
import { Bar, HelpTip } from '@/components/modules/user/components/ui-bits';
import { NumberTicker } from '../../../ui/number-ticker';
import { spendState } from '../lib/key-filters';

/** 抽屉的「用量」页签（从 key-drawer 原样抽出来，只为给抽屉瘦身；逻辑不改）。 */
export function KeyUsageTab({ apiKey, range, spent, nowSec, onViewLogs }: { apiKey: APIKey; range: UserUsageRange; spent: number; nowSec: number; onViewLogs: () => void }) {
    const t = useTranslations('keys.drawer');
    const tk = useTranslations('keys.toast');
    const tu = useTranslations('user.usage');
    const rel = useRelTime();
    const { data: usage, isLoading, isError, error, isFetching, refetch } = useAPIKeyUsage(apiKey.id, range);
    const s = spendState(spent, apiKey.max_cost);
    return (
        <div className="space-y-5">
            {isError && usage && <LoadFailure error={error} fallback={tk('failed')} onRetry={() => void refetch()} retrying={isFetching} />}
            <div className="grid grid-cols-4 gap-2">
                <div className="col-span-2 min-w-0 rounded-2xl bg-surface-region px-4 py-3" data-slot="region">
                    <div className="flex items-center gap-1 text-xs text-muted-foreground">{t('total')}<HelpTip content={t('totalTip')} /></div>
                    <div className="mt-1 flex items-baseline gap-1">
                        <span className="text-lg font-semibold tabular-nums"><NumberTicker value={formatUSD(spent)} /></span>
                        {s.limited && <span className="text-xs text-muted-foreground">/ {formatUSD(apiKey.max_cost ?? 0)}</span>}
                    </div>
                    {s.limited ? <Bar value={s.pct} tone={s.level === 'over' ? 'danger' : 'primary'} className={cn('mt-1.5', s.level === 'near' && '[&>i]:bg-amber-500')} /> : <div className="text-[11px] text-muted-foreground">{t('noCap')}</div>}
                </div>
                <div className="col-span-2 min-w-0 rounded-2xl bg-surface-region px-4 py-3" data-slot="region">
                    <div className="text-xs text-muted-foreground">{t('lastUsedTitle')}</div>
                    <div className="mt-1 text-lg font-semibold">{apiKey.last_used_at ? rel(apiKey.last_used_at, nowSec) : t('neverUsed')}</div>
                    <div className="font-mono text-[11px] text-muted-foreground">{apiKey.last_used_ip || '—'}</div>
                </div>
            </div>
            {isLoading ? (
                <LoadPending />
            ) : !usage ? (
                <LoadFailure error={error} fallback={tk('failed')} onRetry={() => void refetch()} retrying={isFetching} />
            ) : (
                <UsageOverview usage={usage} loading={false} range={range} costTip={tu('costTip')} wide />
            )}
            <button type="button" onClick={onViewLogs} className="flex w-full items-center justify-between rounded-2xl bg-surface-region px-3 py-2 text-sm hover:bg-muted" data-slot="region">
                <span className="flex items-center gap-2"><Logs className="size-4" />{t('viewLogs')}</span>
                <ArrowRight className="size-4 text-muted-foreground" />
            </button>
        </div>
    );
}
