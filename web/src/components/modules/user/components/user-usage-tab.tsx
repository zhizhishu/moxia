'use client';

import { useState } from 'react';
import { ArrowRight, Logs } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useUserUsage, type User, type UserUsage, type UserUsageRange } from '@/api/endpoints/user';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useStatsAPIKey } from '@/api/endpoints/stats';
import { SafeText } from '@/components/common/SafeText';
import { cn } from '@/lib/utils';
import { formatUSD } from '../lib/balance-preview';
import { formatCount, formatTokens } from '../lib/format';
import { LoadFailure, LoadPending } from './query-state';
import { Bar, HelpTip, Pill, Seg } from './ui-bits';
import { NumberTicker } from '../../../ui/number-ticker';

const MODEL_TONES = ['primary', 'chart3', 'chart5'] as const;

export function UsageRangeSeg({ value, onChange }: { value: UserUsageRange; onChange: (v: UserUsageRange) => void }) {
    const t = useTranslations('user.usage');
    return (
        <Seg
            glide
            size="sm"
            value={value}
            onChange={onChange}
            options={(['today', '7d', '30d', 'all'] as const).map((v) => ({ value: v, label: t(`range.${v}`) }))}
        />
    );
}

function dayLabel(date: string, isToday: boolean, todayText: string) {
    if (isToday) return todayText;
    const [, m, d] = date.split('-');
    return `${Number(m)}/${Number(d)}`;
}

/** 用量概览：三张卡（请求 / 花费 / Tokens）+ 每天花费 + 常用模型前 3。用户抽屉和 API Key 抽屉共用。 */
export function UsageOverview({ usage, loading, error, onRetry, retrying, range, costTip, wide }: {
    usage: UserUsage | undefined;
    loading: boolean;
    error?: unknown;
    onRetry?: () => void;
    retrying?: boolean;
    range: UserUsageRange;
    costTip: string;
    wide?: boolean;
}) {
    const t = useTranslations('user.usage');
    const tu = useTranslations('user');
    const [hoverDay, setHoverDay] = useState<number | null>(null);
    if (loading) return <LoadPending />;
    if (!usage) {
        return <LoadFailure error={error} fallback={tu('toast.failed')} onRetry={onRetry ?? (() => {})} retrying={retrying} />;
    }
    const requests = usage.request_success + usage.request_failed;
    const successRate = requests > 0 ? (usage.request_success / requests) * 100 : 0;
    const maxDay = Math.max(0, ...usage.daily.map((d) => d.cost));
    const many = usage.daily.length > 10;
    const topModels = usage.top_models.slice(0, 3);
    const maxModel = Math.max(0, ...topModels.map((m) => m.cost));
    // 卡片在窄屏是两列（第三张占整行），长文案用省略号 + title 保留全文。
    const requestsSub = requests > 0 ? t('successRate', { rate: `${Number(successRate.toFixed(1))}%` }) : t('noRequests');
    const costSub = requests > 0 ? t('perRequest', { cost: formatUSD(usage.total_cost / requests) }) : '—';
    const tokensSub = t('tokensSplit', { input: formatTokens(usage.input_tokens), output: formatTokens(usage.output_tokens) });

    return (
        <div key={range} className="space-y-5 animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
            {Boolean(error) && <LoadFailure error={error} fallback={tu('toast.failed')} onRetry={onRetry ?? (() => {})} retrying={retrying} />}
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                <div className="min-w-0 rounded-2xl bg-surface-region px-3 py-3" data-slot="region">
                    <div className="truncate text-xs text-muted-foreground" title={t('requests')}>{t('requests')}</div>
                    <div className="mt-1 truncate text-base font-semibold tabular-nums sm:text-lg" title={formatCount(requests)}><NumberTicker value={formatCount(requests)} /></div>
                    <div className="truncate text-[11px] text-muted-foreground" title={requestsSub}>{requestsSub}</div>
                </div>
                <div className="min-w-0 rounded-2xl bg-surface-region px-3 py-3" data-slot="region">
                    <div className="flex min-w-0 items-center gap-1 text-xs text-muted-foreground"><span className="truncate" title={t('cost')}>{t('cost')}</span><HelpTip content={costTip} /></div>
                    <div className="mt-1 truncate text-base font-semibold tabular-nums sm:text-lg" title={formatUSD(usage.total_cost)}><NumberTicker value={formatUSD(usage.total_cost)} /></div>
                    <div className="truncate text-[11px] text-muted-foreground" title={costSub}>{costSub}</div>
                </div>
                <div className="col-span-2 min-w-0 rounded-2xl bg-surface-region px-3 py-3 sm:col-span-1" data-slot="region">
                    <div className="truncate text-xs text-muted-foreground" title="Tokens">Tokens</div>
                    <div className="mt-1 truncate text-base font-semibold tabular-nums sm:text-lg" title={formatTokens(usage.input_tokens + usage.output_tokens)}><NumberTicker value={formatTokens(usage.input_tokens + usage.output_tokens)} /></div>
                    <div className="truncate text-[11px] text-muted-foreground" title={tokensSub}>{tokensSub}</div>
                </div>
            </div>

            <div className={wide ? 'grid gap-5 lg:grid-cols-[3fr_2fr]' : 'space-y-5'}>
                <section>
                    <h4 className="mb-2 flex items-center gap-1 text-sm font-semibold">
                        {range === 'all' ? t('dailyAll') : t('daily')}
                        <HelpTip content={range === 'all' ? t('dailyAllTip') : t('dailyTip')} />
                    </h4>
                    <div className={cn('flex h-32 items-end', many ? 'gap-1' : 'gap-2')} onMouseLeave={() => setHoverDay(null)}>
                        {usage.daily.map((d, i) => {
                            const isToday = i === usage.daily.length - 1;
                            const h = maxDay > 0 ? Math.max(d.cost > 0 ? 3 : 0, (d.cost / maxDay) * 80) : 0;
                            const showLabel = !many || isToday || i % 5 === (usage.daily.length - 1) % 5;
                            return (
                                <div key={d.date} className="relative flex min-w-0 flex-1 flex-col items-center gap-1" onMouseEnter={() => setHoverDay(i)} title={`${d.date} · ${formatUSD(d.cost)} · ${t('times', { n: d.requests })}`}>
                                    {!many && <span className="text-[10px] tabular-nums text-muted-foreground">{d.cost > 0 ? d.cost.toFixed(d.cost < 10 ? 2 : 1) : '0'}</span>}
                                    {many && hoverDay === i && (
                                        <span className="absolute -top-5 z-10 rounded bg-muted px-2 text-[10px] whitespace-nowrap text-foreground shadow ring-1 ring-border">{formatUSD(d.cost)}</span>
                                    )}
                                    <div className={cn('w-full rounded-t-md', isToday ? 'bg-primary' : 'bg-primary/40', d.cost === 0 && 'bg-muted')} style={{ height: d.cost === 0 ? 2 : h }} />
                                    <span className={cn('text-[10px] whitespace-nowrap text-muted-foreground', !showLabel && 'invisible')}>{dayLabel(d.date, isToday, t('today'))}</span>
                                </div>
                            );
                        })}
                    </div>
                </section>

                <section>
                    <h4 className="mb-2 text-sm font-semibold">{t('topModels')}</h4>
                    {topModels.length === 0 ? (
                        <div className="text-xs text-muted-foreground">{t('noModels')}</div>
                    ) : (
                        <div className="space-y-2 text-sm">
                            {topModels.map((m, i) => (
                                <div key={m.model} className="flex items-center gap-3" title={`${m.model} · ${t('times', { n: m.requests })} · ${formatTokens(m.tokens)} tokens`}>
                                    <SafeText value={m.model} className={cn('shrink-0', wide ? 'w-32' : 'w-40')} />
                                    <Bar value={maxModel > 0 ? (m.cost / maxModel) * 100 : 0} tone={MODEL_TONES[i]} className="flex-1" />
                                    <span className="w-16 text-right text-xs tabular-nums text-muted-foreground">{formatUSD(m.cost)}</span>
                                </div>
                            ))}
                        </div>
                    )}
                </section>
            </div>
        </div>
    );
}

// 抽屉「用量」页：请求(成功率)、花费、Tokens；每天花费柱状图；常用模型前 3；他的 API Key；看他最近的请求。
// 「他的 API Key」只拉这个人自己的（useAPIKeyList 带 userID，不拉全站）；标题边的小按钮切到第 7 个页签去管。
export function UserUsageTab({ user, range, onRangeChange, onViewLogs, onManageKeys }: { user: User; range: UserUsageRange; onRangeChange: (value: UserUsageRange) => void; onViewLogs: () => void; onManageKeys?: () => void }) {
    const t = useTranslations('user.usage');
    const tk = useTranslations('user');
    const { data: usage, isLoading, isError, error, isFetching, refetch } = useUserUsage(user.id, range);
    const { data: keys = [], isLoading: keysLoading, isError: keysError, error: keysFetchError, isFetching: keysFetching, refetch: refetchKeys } = useAPIKeyList({ userID: user.id });
    const { data: keyStats = [], isError: keyStatsError, error: keyStatsFetchError, isFetching: keyStatsFetching, refetch: refetchKeyStats } = useStatsAPIKey();
    const userKeys = keys.filter((k) => k.user_id === user.id);
    const costOf = (id: number) => keyStats.find((s) => s.api_key_id === id)?.total_cost.raw ?? 0;

    return (
        <div className="space-y-5">
            <UsageRangeSeg value={range} onChange={onRangeChange} />
            <UsageOverview usage={usage} loading={isLoading} error={error} onRetry={() => void refetch()} retrying={isFetching} range={range} costTip={user.role === 'admin' ? t('costTipAdmin') : t('costTip')} />

            <section>
                <div className="mb-2 flex items-center justify-between gap-2">
                    <h4 className="flex min-w-0 items-center gap-1 text-sm font-semibold">{t('keys')}<HelpTip content={t('keysTip')} /></h4>
                    <div className="flex shrink-0 items-center gap-2">
                        <span className="text-xs tabular-nums text-muted-foreground">{t('keysCount', { n: userKeys.length })}</span>
                        {onManageKeys && (
                            <button type="button" onClick={onManageKeys}
                                className="inline-flex h-8 items-center gap-1 rounded-lg px-2 text-xs font-medium text-primary hover:bg-primary/10 max-sm:min-h-11">
                                {tk('keys.manageKeys')}<ArrowRight className="size-3.5" />
                            </button>
                        )}
                    </div>
                </div>
                {keyStatsError && <LoadFailure error={keyStatsFetchError} fallback={tk('toast.failed')} onRetry={() => void refetchKeyStats()} retrying={keyStatsFetching} />}
                {keysLoading ? (
                    <LoadPending />
                ) : keysError ? (
                    <LoadFailure error={keysFetchError} fallback={tk('toast.failed')} onRetry={() => void refetchKeys()} retrying={keysFetching} />
                ) : userKeys.length === 0 ? (
                    <div className="rounded-2xl border border-dashed border-border/70 px-3 py-4 text-center text-xs text-muted-foreground">{t('noKeys')}</div>
                ) : (
                    <div className="divide-y divide-hairline rounded-2xl bg-surface-region text-sm" data-slot="region">
                        {userKeys.map((k) => (
                            <div key={k.id} className="flex items-center gap-2 px-3 py-2">
                                <SafeText value={k.name} className="min-w-0 flex-1" />
                                <span className="text-xs tabular-nums text-muted-foreground">{t('keyTotal', { cost: formatUSD(costOf(k.id)) })}</span>
                                {k.enabled ? <Pill tone="ok">{t('keyOn')}</Pill> : <Pill tone="off">{t('keyOff')}</Pill>}
                            </div>
                        ))}
                    </div>
                )}
            </section>

            <button type="button" onClick={onViewLogs} className="flex w-full items-center justify-between rounded-2xl bg-surface-region px-3 py-3 text-sm hover:bg-muted" data-slot="region">
                <span className="flex items-center gap-2"><Logs className="size-4" />{t('viewLogs')}</span>
                <ArrowRight className="size-4 text-muted-foreground" />
            </button>
        </div>
    );
}
