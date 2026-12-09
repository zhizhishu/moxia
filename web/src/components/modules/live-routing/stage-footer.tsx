'use client';

import { useTranslations } from 'next-intl';
import { formatDurationMs, type DecisionStep } from './decision-copy';
import type { MetricId } from './history-panels';

export interface StageStats {
    requests: number;
    rerouted: number;
    errors: number;
}

export interface StageTiming {
    gatewayMs: number;
    upstreamMs: number;
    totalMs: number;
}

export interface StageContext {
    inputTokens: number;
    outputTokens: number;
    cacheReadTokens: number;
    cacheWriteTokens: number;
    live: boolean;
}

export interface StageFooterProps {
    captionText: string;
    figures: Array<{ id: MetricId; value: string }>;
    stats: StageStats;
    timing?: StageTiming;
    context?: StageContext;
    story: DecisionStep[];
    selectedTitle?: string;
    onBackToLive: () => void;
    onJumpLatestError: () => void;
}

const FIGURE_LABEL: Record<MetricId, string> = {
    duration: 'figDuration',
    ttft: 'figTtft',
    tokens: 'figTokens',
    cache: 'figCache',
    speed: 'figSpeed',
    cost: 'figCost',
};

export function StageFooter({
    captionText,
    figures,
    stats,
    timing,
    context,
    story,
    selectedTitle,
    onBackToLive,
    onJumpLatestError,
}: StageFooterProps) {
    const t = useTranslations('liveRouting');
    const cacheBase = context ? context.inputTokens + context.cacheReadTokens : 0;
    const cacheRate = context && cacheBase > 0 ? Math.round((context.cacheReadTokens / cacheBase) * 100) : 0;
    const ctxTotal = context
        ? Math.max(1, context.inputTokens + context.cacheReadTokens + context.cacheWriteTokens + context.outputTokens)
        : 1;
    const hasCtxTokens =
        Boolean(context) &&
        ((context?.inputTokens ?? 0) +
            (context?.outputTokens ?? 0) +
            (context?.cacheReadTokens ?? 0) +
            (context?.cacheWriteTokens ?? 0)) > 0;
    const timeTotal = timing ? Math.max(1, timing.gatewayMs + timing.upstreamMs) : 1;

    return (
        <>
            <footer className="rt-foot">
                <div className="rt-cap">
                    <p className="rt-cap-line">{captionText || t('noRequestYet')}</p>
                    {figures.length > 0 ? (
                        <div className="rt-done">
                            {figures.map((fig) => (
                                <span key={fig.id} className="fig">
                                    <span>{t(FIGURE_LABEL[fig.id])}</span>
                                    <b>{fig.value}</b>
                                </span>
                            ))}
                        </div>
                    ) : null}
                </div>
                <div className="rt-stats">
                    <span>
                        <b>{stats.requests}</b>
                        <span>{t('statRequests')}</span>
                    </span>
                    <span>
                        <b>{stats.rerouted}</b>
                        <span>{t('statRerouted')}</span>
                    </span>
                    <button
                        type="button"
                        data-compact="true"
                        className="rt-stat-err"
                        disabled={stats.errors === 0}
                        onClick={onJumpLatestError}
                        title={t('jumpLatestError')}
                        aria-label={t('jumpLatestError')}
                    >
                        <b>{stats.errors}</b>
                        <span>{t('statErrors')}</span>
                    </button>
                </div>
            </footer>

            <div className="rt-log">
                <div className="rt-log-head">
                    <span>{selectedTitle ? `${t('storySelectedTitle')} · ${selectedTitle}` : t('storyTitle')}</span>
                    {selectedTitle ? (
                        <button type="button" data-compact="true" className="rt-back" onClick={onBackToLive}>
                            {t('storyBackToLive')}
                        </button>
                    ) : null}
                </div>
                <ol className="rt-steps">
                    {story.length === 0 ? (
                        <li className="aside">{t('noRequestYet')}</li>
                    ) : (
                        story.map((step, index) => (
                            <li key={index} className={step.kind}>
                                {step.text}
                            </li>
                        ))
                    )}
                </ol>

                <div className="rt-telemetry">
                    {timing && timing.totalMs > 0 ? (
                        <div className="rt-time">
                            <div className="rt-time-head">
                                <span>{t('timingTitle')}</span>
                                <span>
                                    {t('timingTotal')} {formatDurationMs(timing.totalMs)}
                                </span>
                            </div>
                            <div className="rt-time-bar" aria-hidden="true">
                                <span className="gw" style={{ width: `${(timing.gatewayMs / timeTotal) * 100}%` }} />
                                <span className="up" style={{ width: `${(timing.upstreamMs / timeTotal) * 100}%` }} />
                            </div>
                            <ul className="rt-time-parts">
                                <li>
                                    <span className="rt-swatch" style={{ background: 'var(--rt-accent)' }} />
                                    <span>
                                        {t('timingGateway')} {formatDurationMs(timing.gatewayMs)}
                                    </span>
                                </li>
                                <li>
                                    <span className="rt-swatch" style={{ background: 'var(--rt-fg-2)' }} />
                                    <span>
                                        {t('timingUpstream')} {formatDurationMs(timing.upstreamMs)}
                                    </span>
                                </li>
                            </ul>
                        </div>
                    ) : null}

                    <div className="rt-ctx">
                        <div className="rt-ctx-head">
                            <span>{t('ctxTitle')}</span>
                            {context?.live ? <span className="rt-chip accent">{t('ctxLiveBadge')}</span> : null}
                        </div>
                        {context && hasCtxTokens ? (
                            <>
                                <div className="rt-ctx-bar" aria-hidden="true">
                                    {context.inputTokens > 0 ? (
                                        <span className="in" style={{ width: `${(context.inputTokens / ctxTotal) * 100}%` }} />
                                    ) : null}
                                    {context.cacheReadTokens > 0 ? (
                                        <span className="cr" style={{ width: `${(context.cacheReadTokens / ctxTotal) * 100}%` }} />
                                    ) : null}
                                    {context.cacheWriteTokens > 0 ? (
                                        <span className="cw" style={{ width: `${(context.cacheWriteTokens / ctxTotal) * 100}%` }} />
                                    ) : null}
                                    {context.outputTokens > 0 ? (
                                        <span className="out" style={{ width: `${(context.outputTokens / ctxTotal) * 100}%` }} />
                                    ) : null}
                                </div>
                                <ul className="rt-ctx-parts">
                                    <li>
                                        <span className="rt-swatch" style={{ background: 'var(--rt-c2)' }} />
                                        <span>
                                            {t('ctxInputTokens')} {context.inputTokens}
                                        </span>
                                    </li>
                                    <li>
                                        <span className="rt-swatch" style={{ background: 'var(--rt-green)' }} />
                                        <span>
                                            {t('ctxCacheRead')} {context.cacheReadTokens}
                                        </span>
                                    </li>
                                    <li>
                                        <span className="rt-swatch" style={{ background: 'var(--rt-amber)' }} />
                                        <span>
                                            {t('ctxCacheWrite')} {context.cacheWriteTokens}
                                        </span>
                                    </li>
                                    <li>
                                        <span className="rt-swatch" style={{ background: 'var(--rt-c4)' }} />
                                        <span>
                                            {t('ctxOutputTokens')} {context.outputTokens}
                                        </span>
                                    </li>
                                    <li>
                                        <span>
                                            {t('ctxCacheRate')} {cacheRate}%
                                        </span>
                                    </li>
                                </ul>
                            </>
                        ) : (
                            <p className="rt-mode">{t('ctxEmpty')}</p>
                        )}
                    </div>
                </div>
            </div>
        </>
    );
}
