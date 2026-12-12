'use client';

import { type ModelHealthHour, type ModelHealthModel } from '@/api/endpoints/stats';
import { cn, formatPercent } from '@/lib/utils';
import { ChevronDown } from 'lucide-react';
import { Fragment, useMemo, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslations } from 'next-intl';
import { modelHealthBrandGroups, type ModelBrandKey } from './model-brand';
import { useHomeModelHealth } from './use-home-stats';

const HOUR_LEVELS = [
    { min: 15, level: 4 },
    { min: 8, level: 3 },
    { min: 3, level: 2 },
    { min: 1, level: 1 },
];

function requestCount(item: ModelHealthHour) {
    return item.request_success + item.request_failed;
}

function getHourLevel(value: number): number {
    if (value === 0) return 0;
    return HOUR_LEVELS.find(level => value >= level.min)?.level || 1;
}

function getHourColor(item: ModelHealthHour) {
    const total = requestCount(item);
    if (total === 0) return 'var(--muted)';

    const level = getHourLevel(total);
    const intensity = level * 22 + 12;
    const failRate = item.request_failed / total;
    if (failRate >= 0.5) {
        return `color-mix(in oklch, var(--destructive) ${intensity}%, var(--muted))`;
    }
    if (failRate > 0) {
        return `color-mix(in oklch, var(--destructive) ${Math.max(35, failRate * 100)}%, color-mix(in oklch, var(--primary) ${intensity}%, var(--muted)))`;
    }
    return `color-mix(in oklch, var(--primary) ${intensity}%, var(--muted))`;
}

function formatLatency(ms: number) {
    // 后端 0 为无有效首字样本哨兵，显示 -- 而不是假 0.00s。
    if (!Number.isFinite(ms) || ms <= 0) return '--';
    return `${(ms / 1000).toFixed(2)}s`;
}

function formatThroughput(value: number, samples?: number) {
    // 无有效样本或非正无效值时显示 --，绝不显示假 0.0 tok/s。
    if ((samples !== undefined && samples <= 0) || !Number.isFinite(value) || value <= 0) return '--';
    return `${value.toFixed(1)} tok/s`;
}

function formatCacheRate(value: number) {
    const formatted = formatPercent(value);
    return `${formatted.formatted.value}${formatted.formatted.unit}`;
}

function metricLine(model: ModelHealthModel, t: ReturnType<typeof useTranslations>) {
    // 没有有效样本的指标整段不渲染，不留「标签 --」的空壳。
    const metrics: string[] = [];
    const latency = formatLatency(model.summary.first_token_p90_ms);
    if (latency !== '--') metrics.push(`${t('firstTokenP90')} ${latency}`);
    const throughput = formatThroughput(model.summary.avg_throughput, model.summary.avg_throughput_samples);
    if (throughput !== '--') metrics.push(`${t('avgThroughput')} ${throughput}`);
    metrics.push(`${t('cacheRate')} ${formatCacheRate(model.summary.cache_hit_rate)}`);
    return metrics.map(metric => <span key={metric} className="whitespace-nowrap">{metric}</span>);
}

export function ModelHealth() {
    const { data, isPending, isError } = useHomeModelHealth();
    const t = useTranslations('home.modelHealth');
    const [expanded, setExpanded] = useState<Partial<Record<ModelBrandKey, boolean>>>({
        openai: true,
        claude: true,
        gemini: true,
    });
    const [modelsExpanded, setModelsExpanded] = useState<Record<string, boolean>>({});
    const [activeHours, setActiveHours] = useState<Record<string, number>>({});
    const [tooltip, setTooltip] = useState<{
        provider: string;
        model: string;
        hour: ModelHealthHour;
        x: number;
        y: number;
        visible: boolean;
    } | null>(null);

    // 后端 providers 按渠道适配器类型分组；这里按模型品牌重分组，避免 DeepSeek 等
    // 走 OpenAI 兼容渠道的模型被误归到 OpenAI 家族。
    const groups = useMemo(() => modelHealthBrandGroups(data?.providers ?? []), [data]);
    const hasModels = groups.length > 0;

    return (
        <div className="rounded-3xl bg-card border border-border p-4 text-card-foreground shadow-sm">
            <h3 className="font-semibold text-base mb-3">{t('title')}</h3>
            {isPending ? (
                <p className="text-sm text-muted-foreground">{t('loading')}</p>
            ) : isError ? (
                <p className="text-sm text-muted-foreground">{t('loadFailed')}</p>
            ) : !hasModels ? (
                <p className="text-sm text-muted-foreground">{t('noData')}</p>
            ) : (
            <div className="space-y-3">
                {groups.map((group) => {
                    const isExpanded = expanded[group.key] ?? true;
                    const hasMoreModels = group.models.length > 2;
                    const isModelListExpanded = modelsExpanded[group.key] ?? false;
                    const visibleModels = hasMoreModels && !isModelListExpanded ? group.models.slice(0, 2) : group.models;
                    return (
                        <section
                            key={group.key}
                            data-slot="region"
                            data-reveal=""
                            className="min-w-0 rounded-2xl bg-surface-region p-3 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none"
                            style={{ animationDelay: `${Math.min(groups.indexOf(group), 8) * 40}ms` }}
                        >
                            <button
                                type="button"
                                onClick={() => setExpanded(prev => ({ ...prev, [group.key]: !isExpanded }))}
                                className="flex w-full items-center justify-between gap-3 text-left"
                            >
                                <div className="flex items-center gap-2">
                                    <ChevronDown className={cn('size-4 text-muted-foreground transition-transform', !isExpanded && '-rotate-90')} />
                                    <span className="font-medium">{group.label}</span>
                                </div>
                                <span className="text-xs text-muted-foreground">{group.models.length} {t('models')}</span>
                            </button>

                            {isExpanded && (
                                <div className="space-y-3 pt-3">
                                    {group.models.length === 0 ? (
                                        <p className="text-sm text-muted-foreground">{t('noData')}</p>
                                    ) : (
                                        <>
                                            {visibleModels.map((model) => {
                                                const rowKey = `${group.key}:${model.sourceProvider}:${model.model}`;
                                                return (
                                            <div key={rowKey} className="grid min-w-0 gap-2 md:grid-cols-[minmax(7rem,12rem)_1fr]">
                                                <div className="min-w-0 text-sm font-medium truncate md:pt-0.5" title={model.model}>
                                                    {model.model}
                                                </div>
                                                <div className="min-w-0">
                                                    <div role="group" aria-label={model.model} className="grid w-full grid-cols-[repeat(24,minmax(0,1fr))] gap-1">
                                                        {model.hours.map((hour, index) => (
                                                            <button
                                                                key={hour.hour}
                                                                type="button"
                                                                data-compact="true"
                                                                className="aspect-square w-full min-h-0 min-w-0 rounded-sm transition-all sm:hover:scale-125 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                                                                style={{ backgroundColor: getHourColor(hour) }}
                                                                aria-label={`${model.model} ${hour.hour}:00`}
                                                                tabIndex={index === (activeHours[rowKey] ?? 0) ? 0 : -1}
                                                                onKeyDown={(e) => {
                                                                    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
                                                                    e.preventDefault();
                                                                    const target = e.key === 'ArrowLeft'
                                                                        ? e.currentTarget.previousElementSibling
                                                                        : e.currentTarget.nextElementSibling;
                                                                    if (target instanceof HTMLButtonElement) target.focus();
                                                                }}
                                                                onMouseEnter={(e) => {
                                                                    const rect = e.currentTarget.getBoundingClientRect();
                                                                    setTooltip({
                                                                        provider: group.label,
                                                                        model: model.model,
                                                                        hour,
                                                                        x: rect.left + rect.width / 2,
                                                                        y: rect.top,
                                                                        visible: true,
                                                                    });
                                                                }}
                                                                onFocus={(e) => {
                                                                    setActiveHours(prev => ({ ...prev, [rowKey]: index }));
                                                                    const rect = e.currentTarget.getBoundingClientRect();
                                                                    setTooltip({
                                                                        provider: group.label,
                                                                        model: model.model,
                                                                        hour,
                                                                        x: rect.left + rect.width / 2,
                                                                        y: rect.top,
                                                                        visible: true,
                                                                    });
                                                                }}
                                                                onMouseLeave={() => setTooltip(prev => prev ? { ...prev, visible: false } : null)}
                                                                onBlur={() => setTooltip(prev => prev ? { ...prev, visible: false } : null)}
                                                            />
                                                        ))}
                                                    </div>
                                                    <p className="mt-2 flex flex-wrap gap-x-3 text-xs leading-relaxed tabular-nums text-muted-foreground">
                                                        {metricLine(model, t)}
                                                    </p>
                                                </div>
                                            </div>
                                                );
                                            })}
                                            {hasMoreModels && (
                                                <button
                                                    type="button"
                                                    className="text-xs font-medium text-primary hover:text-primary/80"
                                                    onClick={() => setModelsExpanded(prev => ({ ...prev, [group.key]: !isModelListExpanded }))}
                                                >
                                                    {isModelListExpanded ? t('collapseModels') : t('expandModels', { count: group.models.length - 2 })}
                                                </button>
                                            )}
                                        </>
                                    )}
                                </div>
                            )}
                        </section>
                    );
                })}
            </div>
            )}

            {tooltip && typeof document !== 'undefined' && createPortal(
                (() => {
                    const isLeft = tooltip.x < 220;
                    const isRight = tooltip.x > window.innerWidth - 220;
                    const isTop = tooltip.y < window.innerHeight / 2;

                    let transform = 'translate(-50%, 15%)';
                    if (!isTop && !isLeft && !isRight) {
                        transform = 'translate(-50%, -105%)';
                    } else if (isTop && isLeft) {
                        transform = 'translate(10%, 15%)';
                    } else if (isTop && isRight) {
                        transform = 'translate(-110%, 15%)';
                    } else if (!isTop && isLeft) {
                        transform = 'translate(10%, -105%)';
                    } else if (!isTop && isRight) {
                        transform = 'translate(-110%, -105%)';
                    }

                    return (
                        <div
                            className={`fixed z-[var(--z-overlay)] w-[min(22rem,calc(100vw-1rem))] max-w-[calc(100vw-1rem)] rounded-3xl border border-border bg-popover p-3 text-sm text-popover-foreground shadow-sm transition-opacity duration-500 pointer-events-none ${tooltip.visible ? 'opacity-100' : 'opacity-0'}`}
                            style={{ left: tooltip.x, top: tooltip.y, transform }}
                        >
                            <div className="space-y-2">
                                <p className="break-words font-semibold text-foreground">
                                    {tooltip.provider} · {tooltip.model} · {tooltip.hour.hour.toString().padStart(2, '0')}:00
                                </p>
                                <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 tabular-nums text-muted-foreground">
                                    {[
                                        [t('requestCount'), requestCount(tooltip.hour).toLocaleString()],
                                        [t('successFailed'), `${tooltip.hour.request_success.toLocaleString()} / ${tooltip.hour.request_failed.toLocaleString()}`],
                                        [t('firstTokenP90'), formatLatency(tooltip.hour.first_token_p90_ms)],
                                        [t('avgThroughput'), formatThroughput(tooltip.hour.avg_throughput, tooltip.hour.avg_throughput_samples)],
                                        [t('cacheRate'), formatCacheRate(tooltip.hour.cache_hit_rate)],
                                    ].map(([label, value]) => (
                                        <Fragment key={label}>
                                            <span className="min-w-0 break-words">{label}</span>
                                            <span className="text-right font-medium text-foreground">{value}</span>
                                        </Fragment>
                                    ))}
                                </div>
                            </div>
                        </div>
                    );
                })(),
                document.body
            )}
        </div>
    );
}
