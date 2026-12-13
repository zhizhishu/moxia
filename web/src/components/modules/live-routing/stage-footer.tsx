'use client';

import { useTranslations } from 'next-intl';
import { NumberTicker } from '../../ui/number-ticker';
import { formatDurationMs, type DecisionStep } from './decision-copy';
import type { MetricId } from './history-panels';
import { TapReveal } from './tap-reveal';
import { ContextWindowCard } from './context-window-card';
import type { ContextSessionPoint, ContextUsage, RoutingPromptData } from './context-window-math';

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
    model?: string;
    callerLabel?: string;
    prompt?: RoutingPromptData;
    inputTokens: number;
    outputTokens: number;
    cacheReadTokens: number;
    cacheWriteTokens: number;
    live: boolean;
    activeTraceId?: number;
    sessionSeries?: ContextSessionPoint[];
    sessionScoped?: boolean;
    previousUsage?: ContextUsage;
    hydrated?: boolean;
    attempt?: boolean;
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
    onSelectTrace?: (id: number) => void;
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
    onSelectTrace,
}: StageFooterProps) {
    const t = useTranslations('liveRouting');
    const storyTitle = selectedTitle ? `${t('storySelectedTitle')} · ${selectedTitle}` : t('storyTitle');
    const timeTotal = timing ? Math.max(1, timing.gatewayMs + timing.upstreamMs) : 1;

    return (
        <>
            <footer className="rt-foot">
                <div className="rt-cap">
                    {Array.from(captionText).length > 36 ? (
                        <TapReveal fullText={captionText} className="rt-cap-tap">
                            <span className="rt-cap-line block">{captionText}</span>
                        </TapReveal>
                    ) : (
                        <p className="rt-cap-line" title={captionText || undefined}>{captionText || t('noRequestYet')}</p>
                    )}
                    {figures.length > 0 ? (
                        <div className="rt-done">
                            {figures.map((fig) => (
                                <span key={fig.id} className="fig">
                                    <span>{t(FIGURE_LABEL[fig.id])}</span>
                                    <b title={fig.value}>{fig.value}</b>
                                </span>
                            ))}
                        </div>
                    ) : null}
                </div>
                <div className="rt-stats">
                    <span>
                        <b><NumberTicker value={stats.requests} /></b>
                        <span>{t('statRequests')}</span>
                    </span>
                    <span>
                        <b><NumberTicker value={stats.rerouted} /></b>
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
                        <b><NumberTicker value={stats.errors} /></b>
                        <span>{t('statErrors')}</span>
                    </button>
                </div>
            </footer>

            <div className="rt-log">
                <div className="rt-log-head">
                    {selectedTitle ? (
                        <TapReveal fullText={storyTitle} className="rt-log-title-tap">
                            <span className="rt-log-title">{storyTitle}</span>
                        </TapReveal>
                    ) : (
                        <span className="rt-log-title" title={storyTitle}>{storyTitle}</span>
                    )}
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
                            <li key={index} className={step.kind} title={step.text}>
                                {step.text}
                            </li>
                        ))
                    )}
                </ol>

                {timing && timing.totalMs > 0 ? (
                    <div className="rt-telemetry">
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
                    </div>
                ) : null}

                {context ? (
                    <ContextWindowCard
                        model={context.model}
                        callerLabel={context.callerLabel}
                        prompt={context.prompt}
                        inputTokens={context.inputTokens}
                        outputTokens={context.outputTokens}
                        cacheReadTokens={context.cacheReadTokens}
                        cacheWriteTokens={context.cacheWriteTokens}
                        live={context.live}
                        sessionSeries={context.sessionSeries}
                        sessionScoped={context.sessionScoped}
                        previousUsage={context.previousUsage}
                        hydrated={context.hydrated}
                        attempt={context.attempt}
                        activeTraceId={context.activeTraceId}
                        onSelectTrace={onSelectTrace}
                    />
                ) : null}
            </div>
        </>
    );
}
