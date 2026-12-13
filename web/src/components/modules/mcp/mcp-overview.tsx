import { useLocale, useTranslations } from 'next-intl';
import type { MCPStats } from '@/api/endpoints/mcp';
import { MicroBars } from '../../ui/micro-bars';
import { NumberTicker } from '../../ui/number-ticker';
import { money } from './mcp-format';

export function Overview({ data }: { data: MCPStats }) {
    const t = useTranslations('mcp');
    const locale = useLocale().replace('_', '-');
    const { totals, prev_totals, starts, bucket, series, failed_series } = data;
    const axis = new Intl.DateTimeFormat(locale, bucket === 'hour'
        ? { hour: '2-digit', minute: '2-digit' }
        : { month: 'short', day: 'numeric' });
    const titles = starts.map((when, i) => `${new Date(when * 1000).toLocaleString(locale)} · ${t('calls')} ${series[i]} · ${t('failed')} ${failed_series[i]}`);
    return <>
        <dl className="grid min-w-0 grid-cols-2 gap-4 md:grid-cols-4 md:gap-6">
            {(['calls', 'images', 'cost', 'failed'] as const).map(key => {
                const value = totals[key];
                const diff = value - prev_totals[key];
                const display = (n: number) => key === 'cost' ? money(n) : n.toLocaleString(locale);
                const change = diff === 0 ? t('unchanged') : `${diff > 0 ? '+' : '−'}${display(Math.abs(diff))}`;
                return <div key={key} className="min-w-0 space-y-1 tabular-nums">
                    <dt className="text-sm text-muted-foreground">{t(key)}</dt>
                    <dd className={`text-xl font-semibold tracking-tight lg:text-2xl ${key === 'failed' && value > 0 ? 'text-destructive' : ''}`}>
                        <NumberTicker className="max-w-full" value={display(value)} />
                    </dd>
                    <dd className="text-xs text-muted-foreground">
                        {t('vsPrevious')}{' '}
                        <span className={key === 'failed' && diff > 0 ? 'text-destructive' : undefined}>{change}</span>
                    </dd>
                </div>;
            })}
        </dl>
        {starts.length > 0 && <div className="min-w-0 space-y-2">
            <MicroBars values={series} failedValues={failed_series} titles={titles} label={t('trend')} />
            <div className="flex justify-between gap-2 text-xs text-muted-foreground tabular-nums">
                <span>{axis.format(starts[0] * 1000)}</span>
                <span>{axis.format(starts[starts.length - 1] * 1000)}</span>
            </div>
        </div>}
    </>;
}
