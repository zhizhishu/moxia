'use client';

import type { StatsMetricsFormatted } from '@/api/endpoints/stats';
import { ChartContainer, ChartTooltip, ChartTooltipContent } from '@/components/ui/chart';
import { useMemo, type CSSProperties } from 'react';
import { Area, AreaChart, CartesianGrid, XAxis, YAxis } from 'recharts';
import { useTranslations } from 'next-intl';
import { formatCount, formatMoney, formatPercent } from '@/lib/utils';
import dayjs from 'dayjs';
import { Tabs, TabsList, TabsTrigger } from '@/components/animate-ui/components/animate/tabs';
import { useHomeViewStore, type ChartMetricType, type ChartPeriod } from '@/components/modules/home/store';
import { NumberTicker } from '../../ui/number-ticker';
import { useHomeStatsDaily, useHomeStatsHourly } from './use-home-stats';

const PERIODS: readonly ChartPeriod[] = ['1', '7', '30'];

function getChartDataKey(type: ChartMetricType) {
    if (type === 'cost') return 'total_cost';
    if (type === 'count') return 'request_count';
    if (type === 'cache') return 'cache_hit_rate';
    return 'total_token';
}

function getMetricValue(stat: StatsMetricsFormatted, type: ChartMetricType) {
    if (type === 'cost') return stat.total_cost.raw;
    if (type === 'count') return stat.request_count.raw;
    if (type === 'cache') return stat.cache_hit_rate.raw * 100;
    return stat.total_token.raw;
}

function getAggregateCacheRate(stats: StatsMetricsFormatted[]) {
    const cacheInput = stats.reduce((acc, stat) => acc + stat.cache_rate_base_token.raw, 0);
    if (cacheInput <= 0) return 0;
    const cacheHit = stats.reduce((acc, stat) => acc + stat.cache_hit_token.raw, 0);
    return cacheHit / cacheInput;
}

export function StatsChart() {
    const { data: statsDaily } = useHomeStatsDaily();
    const { data: statsHourly } = useHomeStatsHourly();
    const t = useTranslations('home.chart');

    const chartMetricType = useHomeViewStore((state) => state.chartMetricType);
    const setChartMetricType = useHomeViewStore((state) => state.setChartMetricType);
    const period = useHomeViewStore((state) => state.chartPeriod);
    const setChartPeriod = useHomeViewStore((state) => state.setChartPeriod);

    const sortedDaily = useMemo(() => {
        if (!statsDaily) return [];
        return [...statsDaily].sort((a, b) => a.date.localeCompare(b.date));
    }, [statsDaily]);

    const chartData = useMemo(() => {
        const dataKey = getChartDataKey(chartMetricType);
        if (period === '1') {
            if (!statsHourly) return [];
            return statsHourly.map((stat) => ({
                date: `${stat.hour}:00`,
                [dataKey]: getMetricValue(stat, chartMetricType),
            }));
        } else {
            const days = Number(period);
            return sortedDaily.slice(-days).map((stat) => ({
                date: dayjs(stat.date).format('MM/DD'),
                [dataKey]: getMetricValue(stat, chartMetricType),
            }));
        }
    }, [sortedDaily, statsHourly, period, chartMetricType]);

    const totals = useMemo(() => {
        if (period === '1') {
            if (!statsHourly) return { requests: 0, cost: 0, tokens: 0, cacheRate: 0 };
            const requests = statsHourly.reduce((acc, stat) => acc + stat.request_count.raw, 0);
            const cost = statsHourly.reduce((acc, stat) => acc + stat.total_cost.raw, 0);
            const tokens = statsHourly.reduce((acc, stat) => acc + stat.total_token.raw, 0);
            return {
                requests,
                cost,
                tokens,
                cacheRate: getAggregateCacheRate(statsHourly),
            };
        } else {
            const days = Number(period);
            const recentStats = sortedDaily.slice(-days);
            const requests = recentStats.reduce((acc, stat) => acc + stat.request_success.raw + stat.request_failed.raw, 0);
            const cost = recentStats.reduce((acc, stat) => acc + stat.total_cost.raw, 0);
            const tokens = recentStats.reduce((acc, stat) => acc + stat.total_token.raw, 0);
            return {
                requests,
                cost,
                tokens,
                cacheRate: getAggregateCacheRate(recentStats),
            };
        }
    }, [sortedDaily, statsHourly, period]);

    // 汇总 KPI：格式化一次，字符串交给 NumberTicker 按位滚。只覆盖本期汇总，逐行/逐点仍用静态数字。
    const kpis = [
        { label: t('totalRequests'), formatted: formatCount(totals.requests).formatted },
        { label: t('totalCost'), formatted: formatMoney(totals.cost).formatted },
        { label: t('totalTokens'), formatted: formatCount(totals.tokens).formatted },
        { label: t('cacheHitRate'), formatted: formatPercent(totals.cacheRate).formatted },
    ];

    const chartConfig = useMemo(() => {
        const dataKey = getChartDataKey(chartMetricType);
        const labels = {
            'total_cost': t('totalCost'),
            'request_count': t('totalRequests'),
            'total_token': t('totalTokens'),
            'cache_hit_rate': t('cacheHitRate'),
        };
        return {
            [dataKey]: { label: labels[dataKey] },
        };
    }, [chartMetricType, t]);

    const getPeriodLabel = (p: ChartPeriod) => {
        const labels = {
            '1': t('period.today'),
            '7': t('period.last7Days'),
            '30': t('period.last30Days'),
        };
        return labels[p];
    };

    const getChartStroke = (type: ChartMetricType) => {
        if (type === 'cost') return 'var(--chart-1)';
        if (type === 'count') return 'var(--chart-2)';
        if (type === 'cache') return 'var(--chart-5)';
        return 'var(--chart-3)';
    };

    const getChartFill = (type: ChartMetricType) => {
        if (type === 'cost') return 'url(#fillMetric1)';
        if (type === 'count') return 'url(#fillMetric2)';
        if (type === 'cache') return 'url(#fillMetric4)';
        return 'url(#fillMetric3)';
    };

    return (
        <div className="rounded-3xl bg-card border border-border pt-4 pb-3 text-card-foreground shadow-sm">
            <div className="px-4 pb-2 space-y-2">
                <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
                    <h3 className="font-semibold text-base">{t('title')}</h3>
                    <Tabs value={chartMetricType} onValueChange={(value) => setChartMetricType(value as ChartMetricType)}>
                        <TabsList>
                            <TabsTrigger value="cost">{t('metricType.cost')}</TabsTrigger>
                            <TabsTrigger value="count">{t('metricType.count')}</TabsTrigger>
                            <TabsTrigger value="tokens">{t('metricType.tokens')}</TabsTrigger>
                            <TabsTrigger value="cache">{t('metricType.cache')}</TabsTrigger>
                        </TabsList>
                    </Tabs>
                </div>

                {/* 第二行：汇总统计 + 周期选择 */}
                <div className="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between sm:gap-4">
                    <div className="grid grid-cols-2 gap-4 text-sm sm:flex sm:flex-wrap sm:gap-6">
                        {kpis.map((kpi) => (
                            <div key={kpi.label} className="min-w-0">
                                <div className="text-xs text-muted-foreground">{kpi.label}</div>
                                <div className="flex min-w-0 items-baseline gap-0.5 text-xl font-semibold">
                                    <NumberTicker value={kpi.formatted.value} />
                                    <span className="shrink-0 text-sm font-normal text-muted-foreground">{kpi.formatted.unit}</span>
                                </div>
                            </div>
                        ))}
                    </div>
                    <div
                        role="tablist"
                        aria-label={t('timePeriod')}
                        data-slot="seg-glide"
                        style={{ '--seg-n': PERIODS.length, '--seg-i': Math.max(0, PERIODS.indexOf(period)), '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
                        className="inline-grid shrink-0 grid-flow-col auto-cols-fr self-start rounded-xl bg-muted p-0.5 sm:self-auto"
                    >
                        <span aria-hidden="true" data-seg-pill="" />
                        {PERIODS.map((value) => (
                            <button
                                key={value}
                                type="button"
                                role="tab"
                                aria-selected={period === value}
                                onClick={() => setChartPeriod(value)}
                                className={`whitespace-nowrap rounded-[10px] px-3 py-1.5 text-sm font-medium transition-colors max-md:min-h-11 ${period === value ? 'text-foreground' : 'text-muted-foreground hover:text-foreground'}`}
                            >
                                {getPeriodLabel(value)}
                            </button>
                        ))}
                    </div>
                </div>
            </div>
            <ChartContainer config={chartConfig} className="h-40 w-full" >
                <AreaChart accessibilityLayer data={chartData}>
                    <defs>
                        <linearGradient id="fillMetric1" x1="0" y1="0" x2="0" y2="1">
                            <stop offset="5%" stopColor="var(--chart-1)" stopOpacity={1.0} />
                            <stop offset="95%" stopColor="var(--chart-1)" stopOpacity={0.1} />
                        </linearGradient>
                        <linearGradient id="fillMetric2" x1="0" y1="0" x2="0" y2="1">
                            <stop offset="5%" stopColor="var(--chart-2)" stopOpacity={1.0} />
                            <stop offset="95%" stopColor="var(--chart-2)" stopOpacity={0.1} />
                        </linearGradient>
                        <linearGradient id="fillMetric3" x1="0" y1="0" x2="0" y2="1">
                            <stop offset="5%" stopColor="var(--chart-3)" stopOpacity={1.0} />
                            <stop offset="95%" stopColor="var(--chart-3)" stopOpacity={0.1} />
                        </linearGradient>
                        <linearGradient id="fillMetric4" x1="0" y1="0" x2="0" y2="1">
                            <stop offset="5%" stopColor="var(--chart-5)" stopOpacity={1.0} />
                            <stop offset="95%" stopColor="var(--chart-5)" stopOpacity={0.1} />
                        </linearGradient>
                    </defs>
                    <CartesianGrid strokeDasharray="3 3" vertical={false} />
                    <XAxis dataKey="date" tickLine={false} axisLine={false} />
                    <YAxis
                        tickLine={false}
                        axisLine={false}
                        tickFormatter={(value) => {
                            if (chartMetricType === 'cost') {
                                const formatted = formatMoney(value);
                                return `${formatted.formatted.value}${formatted.formatted.unit}`;
                            } else if (chartMetricType === 'count' || chartMetricType === 'tokens') {
                                const formatted = formatCount(value);
                                return `${formatted.formatted.value}${formatted.formatted.unit}`;
                            } else if (chartMetricType === 'cache') {
                                const formatted = formatPercent(value / 100);
                                return `${formatted.formatted.value}${formatted.formatted.unit}`;
                            }
                            return value.toString();
                        }}
                    />
                    <ChartTooltip cursor={false} content={<ChartTooltipContent indicator="line" />} />
                    <Area
                        type="monotone"
                        dataKey={getChartDataKey(chartMetricType)}
                        stroke={getChartStroke(chartMetricType)}
                        fill={getChartFill(chartMetricType)}
                    />
                </AreaChart>
            </ChartContainer>
        </div>
    );
}
