import { Activity, CheckCircle2, DollarSign, FileText, TrendingUp, XCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { StatsMetricsFormatted } from '@/api/endpoints/stats';
import { NumberTicker } from '../../ui/number-ticker';

export function ChannelDetailMetrics({ stats }: { stats: StatsMetricsFormatted }) {
    const t = useTranslations('channel.detail');
    return (
        <>
            <dl className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0">
                <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                    <dt className="flex items-center gap-2 mb-2 text-xs font-medium text-muted-foreground">
                        <Activity className="size-4 text-muted-foreground" />
                        {t('metrics.totalRequests')}
                    </dt>
                    <dd className="text-xl sm:text-2xl font-bold text-foreground">
                        <NumberTicker value={stats.request_count.formatted.value} />
                        <span className="text-xs font-normal ml-1 text-muted-foreground">{stats.request_count.formatted.unit}</span>
                    </dd>
                </div>

                <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                    <dt className="flex items-center gap-2 mb-2 text-xs font-medium text-muted-foreground">
                        <FileText className="size-4 text-muted-foreground" />
                        {t('metrics.totalToken')}
                    </dt>
                    <dd className="text-xl sm:text-2xl font-bold text-foreground">
                        <NumberTicker value={stats.total_token.formatted.value} />
                        <span className="text-xs font-normal ml-1 text-muted-foreground">{stats.total_token.formatted.unit}</span>
                    </dd>
                </div>

                <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                    <dt className="flex items-center gap-2 mb-2 text-xs font-medium text-muted-foreground">
                        <DollarSign className="size-4 text-muted-foreground" />
                        {t('metrics.totalCost')}
                    </dt>
                    <dd className="whitespace-nowrap text-xl font-bold tabular-nums text-foreground sm:text-2xl">
                        <NumberTicker value={stats.total_cost.formatted.value} />
                        <span className="text-xs font-normal ml-1 text-muted-foreground">{stats.total_cost.formatted.unit}</span>
                    </dd>
                </div>
            </dl>

            {/* 请求详情 */}
            <section className="space-y-3">
                <h4 className="flex items-center gap-2 text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                    <TrendingUp className="size-3.5" />
                    {t('sections.requests')}
                </h4>
                <dl className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                            <CheckCircle2 className="size-4 text-accent" />
                            {t('metrics.successRequests')}
                        </dt>
                        <dd className="text-2xl font-bold text-accent">
                            <NumberTicker value={stats.request_success.formatted.value} />
                            <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.request_success.formatted.unit}</span>
                        </dd>
                    </div>

                    <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                            <XCircle className="size-4 text-destructive" />
                            {t('metrics.failedRequests')}
                        </dt>
                        <dd className="text-2xl font-bold text-destructive">
                            <NumberTicker value={stats.request_failed.formatted.value} />
                            <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.request_failed.formatted.unit}</span>
                        </dd>
                    </div>
                </dl>
            </section>

            {/* Token 使用 */}
            <section className="space-y-3">
                <h4 className="flex items-center gap-2 text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                    <FileText className="size-3.5" />
                    {t('sections.tokens')}
                </h4>
                <dl className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                            <div className="size-2 rounded-full bg-chart-1" />
                            {t('metrics.inputToken')}
                        </dt>
                        <dd className="whitespace-nowrap text-2xl font-bold tabular-nums text-card-foreground">
                            <NumberTicker value={stats.input_token.formatted.value} />
                            <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.input_token.formatted.unit}</span>
                        </dd>
                    </div>

                    <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                            <div className="size-2 rounded-full bg-chart-3" />
                            {t('metrics.outputToken')}
                        </dt>
                        <dd className="whitespace-nowrap text-2xl font-bold tabular-nums text-card-foreground">
                            <NumberTicker value={stats.output_token.formatted.value} />
                            <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.output_token.formatted.unit}</span>
                        </dd>
                    </div>
                </dl>
            </section>

            {/* 成本详情 */}
            <section className="space-y-3">
                <h4 className="flex items-center gap-2 text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                    <DollarSign className="size-3.5" />
                    {t('sections.costs')}
                </h4>
                <dl className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                            <div className="size-2 rounded-full bg-chart-2" />
                            {t('metrics.inputCost')}
                        </dt>
                        <dd className="whitespace-nowrap text-2xl font-bold tabular-nums text-card-foreground">
                            <NumberTicker value={stats.input_cost.formatted.value} />
                            <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.input_cost.formatted.unit}</span>
                        </dd>
                    </div>

                    <div className="rounded-2xl bg-surface-region p-4" data-slot="region">
                        <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                            <div className="size-2 rounded-full bg-chart-5" />
                            {t('metrics.outputCost')}
                        </dt>
                        <dd className="whitespace-nowrap text-2xl font-bold tabular-nums text-card-foreground">
                            <NumberTicker value={stats.output_cost.formatted.value} />
                            <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.output_cost.formatted.unit}</span>
                        </dd>
                    </div>
                </dl>
            </section>
        </>
    );
}
