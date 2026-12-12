'use client';

/** 脱敏实证总控：全局开关、片段留存、时间窗、手动刷新、四格关键数字与七类检测器分布。 */

import { useTranslations } from 'next-intl';
import { RefreshCw, ShieldCheck } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { MicroBars } from '@/components/ui/micro-bars';
import { NumberTicker } from '@/components/ui/number-ticker';
import { Surface } from '@/components/ui/surface';
import { cn } from '@/lib/utils';
import type { RedactRange, RedactStats } from '@/api/endpoints/redact';
import { DETECTORS } from './flags';
import { normalizeDetectorDistribution, redactKeepDayChoices, REDACT_RETENTION_OPTIONS } from './redact-model';
import { SegmentedTabs, type SegmentOption } from './SegmentedTabs';

/** 「—」= 还没拿到数据：不滚数位、不拿 0 冒充真值。 */
function Kpi({ label, value, tone }: { label: string; value: string; tone?: string }) {
    const numeric = /^\d+$/.test(value);
    return (
        <div data-slot="kpi-cell" className="relative min-w-0 px-4 pb-4 pt-3">
            <p className="truncate text-xs leading-4 text-muted-foreground" title={label}>{label}</p>
            <div className={cn('mt-1 flex h-8 items-center text-2xl font-semibold leading-8 tracking-tight tabular-nums', tone)} title={value}>
                {numeric ? <NumberTicker value={value} /> : value}
            </div>
        </div>
    );
}

export function TelemetryPanel({
    range,
    onRange,
    keepDays,
    onKeepDays,
    retentionPending,
    masterEnabled,
    onMasterChange,
    masterPending,
    masterHint,
    stats,
    refreshing,
    onRefresh,
    activeDetector,
    onDetector,
}: {
    range: RedactRange;
    onRange: (range: RedactRange) => void;
    keepDays: number;
    onKeepDays: (days: number) => void;
    retentionPending: boolean;
    masterEnabled: boolean;
    onMasterChange: (enabled: boolean) => void;
    masterPending: boolean;
    masterHint: string;
    stats: RedactStats | undefined;
    refreshing: boolean;
    onRefresh: () => void;
    activeDetector: string | undefined;
    onDetector: (letter: string) => void;
}) {
    const t = useTranslations('redact');
    const distribution = normalizeDetectorDistribution(stats?.detectors);
    const rangeOptions: SegmentOption<RedactRange>[] = [
        { value: '24h', label: t('audit.range24h') },
        { value: '7d', label: t('audit.range7d') },
        { value: '30d', label: t('audit.range30d') },
    ];
    // 五档 ∪ 服务端当前值：库里存了 10 天也要显示 10，而不是假装成 7。
    const retentionOptions: SegmentOption<number>[] = redactKeepDayChoices(keepDays).map((days) => ({
        value: days,
        label: days === 0
            ? t('audit.keep0')
            : REDACT_RETENTION_OPTIONS.some((preset) => preset === days)
                ? t(`audit.keep${days}`)
                : t('audit.keepN', { days }),
    }));
    const refreshLabel = refreshing ? t('audit.refreshing') : t('audit.refresh');

    return (
        <Surface>
            <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
                <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                    <ShieldCheck className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                    <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{t('audit.title')}</h2>
                    <span className="shrink-0 text-xs text-muted-foreground">
                        {t('audit.adminOnly')}
                    </span>
                </div>
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="ml-auto"
                    onClick={onRefresh}
                    disabled={refreshing}
                    aria-label={t('audit.refresh')}
                >
                    <RefreshCw className={cn('size-4', refreshing && 'animate-spin motion-reduce:animate-none')} aria-hidden="true" />
                    <span data-slot="state-stack">
                        <span key={refreshLabel} data-state-label="">{refreshLabel}</span>
                        <span aria-hidden="true" data-ghost={t('audit.refresh')} />
                        <span aria-hidden="true" data-ghost={t('audit.refreshing')} />
                    </span>
                </Button>
            </div>

            <div className="mt-6 flex min-w-0 flex-wrap items-center gap-4">
                <p className="min-w-0 flex-1 truncate text-sm font-medium text-foreground" title={masterHint}>{t('global.master')}</p>
                <Switch
                    checked={masterEnabled}
                    onCheckedChange={onMasterChange}
                    disabled={masterPending}
                    aria-label={t('global.master')}
                />
            </div>

            <div className="mt-6 flex min-w-0 flex-wrap items-end gap-4">
                <div className="min-w-0 flex-1 basis-56">
                    <p className="text-xs text-muted-foreground">{t('audit.keepLabel')}</p>
                    <SegmentedTabs
                        className="mt-2"
                        value={keepDays}
                        options={retentionOptions}
                        onChange={onKeepDays}
                        ariaLabel={t('audit.keepLabel')}
                        disabled={retentionPending}
                    />
                </div>
                <div className="min-w-0 flex-1 basis-48">
                    <p className="text-xs text-muted-foreground">{t('audit.rangeLabel')}</p>
                    <SegmentedTabs className="mt-2" value={range} options={rangeOptions} onChange={onRange} ariaLabel={t('audit.rangeLabel')} />
                </div>
            </div>

            <div className="mt-6 grid min-w-0 grid-cols-2 gap-y-4 sm:grid-cols-4">
                <Kpi label={t('audit.scans')} value={stats ? String(stats.scans) : '—'} />
                <Kpi label={t('audit.hits')} value={stats ? String(stats.hits) : '—'} tone="text-primary" />
                <Kpi label={t('audit.restored')} value={stats ? String(stats.restored) : '—'} tone="text-primary" />
                <Kpi label={t('audit.failed')} value={stats ? String(stats.failed) : '—'} tone={stats && stats.failed > 0 ? 'text-destructive' : undefined} />
            </div>

            <div className="mt-6 min-w-0">
                <p className="text-xs font-medium text-muted-foreground">{t('audit.detectorTitle')}</p>
                <MicroBars values={distribution.map((entry) => entry.hits)} label={t('audit.detectorTitle')} className="mt-2 h-6 w-full" />
                <div className="mt-2 grid min-w-0 grid-cols-4 gap-2 sm:grid-cols-8">
                    {distribution.map(({ letter, hits, share }) => {
                        const detector = DETECTORS.find((entry) => entry.letter === letter);
                        const active = activeDetector === letter;
                        return (
                            <button
                                key={letter}
                                type="button"
                                aria-pressed={active}
                                onClick={() => onDetector(letter)}
                                title={detector ? `${detector.name} — ${detector.hint}` : letter}
                                className={cn(
                                    'flex min-w-0 flex-col items-start gap-1 rounded-xl px-2 py-2 text-left transition-colors max-md:min-h-11',
                                    active ? 'bg-primary/15 text-primary' : 'text-muted-foreground hover:bg-muted hover:text-foreground',
                                )}
                            >
                                <span className="flex w-full min-w-0 items-baseline justify-between gap-1">
                                    <span className="text-sm font-semibold">{letter}</span>
                                    <span className="text-[10px] tabular-nums">{Math.round(share * 100)}%</span>
                                </span>
                                <span className="w-full truncate text-xs tabular-nums" title={String(hits)}>{hits}</span>
                            </button>
                        );
                    })}
                </div>
            </div>
        </Surface>
    );
}
