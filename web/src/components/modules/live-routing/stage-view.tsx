'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Bot, Terminal } from 'lucide-react';
import Logo from '@/components/modules/logo';
import type { RoutingTrace } from '@/api/endpoints/routing';
import {
    callerKeyOf,
    estimateCacheSavings,
    formatBytes,
    formatCostUsd,
    formatRelativeSec,
    strategyKeys,
    type DecisionStep,
} from './decision-copy';
import { RoutingFlightEngine, callerColor, type WireStyle } from './flight-engine';
import type { MetricId, RequestStatus } from './history-panels';
import { StageFooter, type StageContext, type StageStats, type StageTiming } from './stage-footer';

export type { StageContext, StageStats, StageTiming };
export type StageAccountState = 'healthy' | 'cooldown' | 'tripped' | 'idle';

export interface StageCaller {
    key: string;
    title: string;
    subtitle: string;
    color: string;
    type: 'agent' | 'client';
    model: string;
    effort: string;
    isYou: boolean;
}

export interface StagePick {
    status: RequestStatus;
    silent: boolean;
    bytes: number;
    tokens: number;
    ageMs: number;
    error?: string;
}

export interface StageAccount {
    channelId: number;
    key: string;
    channel: string;
    model: string;
    state: StageAccountState;
    restMs: number;
    priority: number;
    availableKeys: number;
    sticky: boolean;
    racing: boolean;
    lit: boolean;
    live: boolean;
    color: string;
    pick?: StagePick;
}

export interface StageReplay {
    playing: boolean;
    current: number;
    total: number;
    speed: number;
    clock: string;
    marks: RequestStatus[];
    onJump: (index: number) => void;
    onSpeed: (speed: number) => void;
    onStop: () => void;
}

export interface StageViewProps {
    plan?: string;
    routeMode?: string;
    candidateCount: number;
    activeCount: number;
    callers: StageCaller[];
    accounts: StageAccount[];
    gatewayLabel: string;
    captionText: string;
    figures: Array<{ id: MetricId; value: string }>;
    stats: StageStats;
    timing?: StageTiming;
    context?: StageContext;
    story: DecisionStep[];
    selectedTitle?: string;
    onBackToLive: () => void;
    onJumpLatestError: () => void;
    replay?: StageReplay;
    flightTraces: RoutingTrace[];
    flightNonce: number;
    flightSpeed: number;
    emptyUser?: string;
    scrollHostRef?: React.RefObject<HTMLDivElement | null>;
}

const MAX_CALLERS = 4;
const ACCOUNT_FOLD = 6;
const REPLAY_SPEEDS = [1, 2, 4, 8];
const PICK_LABEL: Record<RequestStatus, string> = {
    running: 'answering',
    answered: 'answered',
    failed: 'failedStatus',
    canceled: 'canceledStatus',
    skipped: 'skippedStatus',
};

function cx(...parts: Array<string | false | null | undefined>): string {
    return parts.filter(Boolean).join(' ');
}

export function StageView(props: StageViewProps) {
    const {
        plan, routeMode, candidateCount, activeCount, callers, accounts, gatewayLabel,
        captionText, figures, stats, timing, context, story, selectedTitle,
        onBackToLive, onJumpLatestError, replay, flightTraces, flightNonce, flightSpeed,
        emptyUser, scrollHostRef,
    } = props;

    const t = useTranslations('liveRouting');
    const cardRef = useRef<HTMLElement>(null);
    const stageRef = useRef<HTMLDivElement>(null);
    const wiresRef = useRef<SVGSVGElement>(null);
    const flowsRef = useRef<SVGSVGElement>(null);
    const skyRef = useRef<SVGSVGElement>(null);
    const hubRef = useRef<HTMLDivElement>(null);
    const agentElsRef = useRef<Map<string, HTMLElement>>(new Map());
    const rowElsRef = useRef<Map<string, HTMLElement>>(new Map());
    const channelRowRef = useRef<Map<number, HTMLElement>>(new Map());
    const engineRef = useRef<RoutingFlightEngine | null>(null);
    const launchedRef = useRef<Set<string>>(new Set());

    const [collapsed, setCollapsed] = useState(false);
    const [expanded, setExpanded] = useState(false);
    const [width, setWidth] = useState(0);
    const [hubTick, setHubTick] = useState(false);
    const [tickedCaller, setTickedCaller] = useState<string | null>(null);
    const [hitBadge, setHitBadge] = useState<Record<number, string>>({});

    const strategy = strategyKeys(routeMode);
    const shownCallers = useMemo(() => callers.slice(0, MAX_CALLERS), [callers]);
    const shownAccounts = useMemo(() => (expanded ? accounts : accounts.slice(0, ACCOUNT_FOLD)), [accounts, expanded]);
    const foldedCount = Math.max(accounts.length - ACCOUNT_FOLD, 0);
    const stageTone = cx(width > 0 && width <= 720 && 'max720', width > 0 && width <= 560 && 'max560');

    const activeWires = useMemo(() => {
        const map = new Map<string, WireStyle>();
        const hasLive = accounts.some((a) => a.live);
        for (const caller of shownCallers) {
            map.set(`agent:${caller.key}`, { color: caller.color, live: hasLive, lit: !hasLive, rest: false });
        }
        for (const acc of shownAccounts) {
            map.set(`row:${acc.key}`, {
                color: acc.color,
                live: acc.live,
                lit: acc.lit && !acc.live,
                rest: acc.state === 'cooldown' || acc.state === 'tripped',
            });
        }
        return map;
    }, [shownCallers, shownAccounts, accounts]);

    const syncStageGeometry = useCallback(() => {
        engineRef.current?.syncGeometry(agentElsRef.current, rowElsRef.current, undefined, activeWires);
    }, [activeWires]);

    useEffect(() => {
        if (collapsed) return;
        const stageEl = stageRef.current;
        const wiresSvg = wiresRef.current;
        const flowsSvg = flowsRef.current;
        const skySvg = skyRef.current;
        const hubEl = hubRef.current;
        if (!stageEl || !wiresSvg || !flowsSvg || !skySvg || !hubEl) return;

        const engine = new RoutingFlightEngine({ stageEl, wiresSvg, flowsSvg, skySvg, hubEl });
        engineRef.current = engine;
        launchedRef.current.clear();

        const observer = new ResizeObserver((entries) => {
            const entry = entries[0];
            if (entry) setWidth(entry.contentRect.width);
            engine.syncGeometry(agentElsRef.current, rowElsRef.current, undefined, activeWires);
        });
        observer.observe(stageEl);
        if (cardRef.current) setWidth(cardRef.current.getBoundingClientRect().width);

        const onVisibility = () => engine.setVisible(!document.hidden);
        document.addEventListener('visibilitychange', onVisibility);
        const host = scrollHostRef?.current;
        const onScroll = () => engine.onScroll();
        host?.addEventListener('scroll', onScroll, { passive: true });

        return () => {
            host?.removeEventListener('scroll', onScroll);
            document.removeEventListener('visibilitychange', onVisibility);
            observer.disconnect();
            engine.destroy();
            if (engineRef.current === engine) engineRef.current = null;
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [collapsed]);

    useEffect(() => {
        if (collapsed) return;
        const id = requestAnimationFrame(() => syncStageGeometry());
        return () => cancelAnimationFrame(id);
    }, [collapsed, shownCallers, shownAccounts, activeWires, width, syncStageGeometry]);

    useEffect(() => {
        if (collapsed) return;
        const engine = engineRef.current;
        if (!engine) return;
        if (flightNonce > 0) {
            engine.clearFlights();
            launchedRef.current.clear();
        }
        const rafId = requestAnimationFrame(() => {
            syncStageGeometry();
            for (const trace of flightTraces) {
                const launchKey = `${flightNonce}:${trace.id}`;
                if (engine.hasFlight(trace.id)) {
                    engine.updateRoute(trace);
                    continue;
                }
                if (launchedRef.current.has(launchKey)) continue;
                launchedRef.current.add(launchKey);
                const cKey = callerKeyOf(trace);
                const saved = estimateCacheSavings(trace);
                const savedText = saved >= 0.0005 ? t('savedCost', { cost: formatCostUsd(saved) }) : undefined;
                engine.launchRouteFlight(trace, {
                    callerKey: cKey,
                    color: callerColor(cKey),
                    getRowEl: (channelId) => channelRowRef.current.get(channelId) ?? null,
                    onTickCaller: () => {
                        setTickedCaller(cKey);
                        window.setTimeout(() => setTickedCaller((cur) => (cur === cKey ? null : cur)), 420);
                    },
                    onTickHub: () => {
                        setHubTick(true);
                        window.setTimeout(() => setHubTick(false), 420);
                    },
                    onHitChannel: (channelId, badgeText) => {
                        setHitBadge((prev) => ({ ...prev, [channelId]: badgeText }));
                        window.setTimeout(() => {
                            setHitBadge((prev) => {
                                const next = { ...prev };
                                delete next[channelId];
                                return next;
                            });
                        }, 1800);
                    },
                    savedCostText: savedText,
                    speed: flightSpeed,
                });
            }
        });
        return () => cancelAnimationFrame(rafId);
    }, [collapsed, flightTraces, flightNonce, flightSpeed, syncStageGeometry, t]);

    return (
        <section ref={cardRef} className={cx('rt', stageTone)} aria-label={t('title')}>
            <div className="rt-top">
                <div className="rt-toprow">
                    <div className="rt-what">
                        <b>{plan || t(strategy.labelKey)}</b>
                        <span className="rt-what-sep" aria-hidden="true">·</span>
                        <span>{t('enabledCandidates', { count: candidateCount })}</span>
                        <span className="rt-what-sep" aria-hidden="true">·</span>
                        <span>{t('activeCallers', { count: activeCount })}</span>
                    </div>
                    <button
                        type="button"
                        data-compact="true"
                        className="rt-fold-btn"
                        aria-expanded={!collapsed}
                        onClick={() => setCollapsed((v) => !v)}
                    >
                        {collapsed ? t('expandBtn') : t('collapseBtn')}
                    </button>
                </div>
                {strategy.descKey ? <p className="rt-mode">{t(strategy.descKey)}</p> : null}
            </div>

            {replay ? (
                <div className="rt-replay" role="group" aria-label={t('replayTag')}>
                    <div className="rp-top">
                        <span className="rp-tag">{t('replayTag')}</span>
                        <span className="rp-clock">{replay.clock}</span>
                        <span className="rp-count">
                            {t('replayProgress', { current: Math.min(replay.current + 1, replay.total), total: replay.total })}
                        </span>
                        {replay.speed > 1 ? <span className="rp-count">{t('replaySkipping', { factor: replay.speed })}</span> : null}
                        <div className="rp-speeds">
                            {REPLAY_SPEEDS.map((speed) => (
                                <button
                                    key={speed}
                                    type="button"
                                    data-compact="true"
                                    className={cx('rp-speed', speed === replay.speed && 'on')}
                                    aria-pressed={speed === replay.speed}
                                    aria-label={t('replaySpeed', { speed })}
                                    onClick={() => replay.onSpeed(speed)}
                                >
                                    {speed}×
                                </button>
                            ))}
                        </div>
                        <button type="button" data-compact="true" className="rp-stop" onClick={replay.onStop}>
                            {replay.playing ? t('replayStop') : t('replayStarting')}
                        </button>
                    </div>
                    <ol className="rp-track">
                        {replay.marks.map((status, index) => (
                            <li key={index}>
                                <button
                                    type="button"
                                    data-compact="true"
                                    className={cx('rp-mark', `is-${status}`, index === replay.current && 'on')}
                                    aria-current={index === replay.current ? 'step' : undefined}
                                    aria-label={t('replayProgress', { current: index + 1, total: replay.total })}
                                    onClick={() => replay.onJump(index)}
                                />
                            </li>
                        ))}
                    </ol>
                </div>
            ) : null}

            {collapsed ? null : (
                <>
                    <div ref={stageRef} className="rt-stage">
                        <svg ref={wiresRef} className="rt-wires" aria-hidden="true" />
                        <svg ref={flowsRef} className="rt-flows" aria-hidden="true" />
                        <svg ref={skyRef} className="rt-sky" aria-hidden="true" />

                        <div className={cx('rt-srcs', shownCallers.length > 2 && 'many')}>
                            {shownCallers.length === 0 ? (
                                <div className="rt-node idle-src">
                                    <span className="rt-src-ic" aria-hidden="true"><Terminal size={15} /></span>
                                    <b>{emptyUser ? t('waitingUserTitle', { user: emptyUser }) : t('waitingTitle')}</b>
                                    <small>{emptyUser ? t('waitingUserDesc') : t('waitingDesc')}</small>
                                </div>
                            ) : (
                                shownCallers.map((caller) => (
                                    <article
                                        key={caller.key}
                                        ref={(el) => {
                                            if (el) agentElsRef.current.set(caller.key, el);
                                            else agentElsRef.current.delete(caller.key);
                                        }}
                                        className={cx('rt-node rt-src', tickedCaller === caller.key && 'tick')}
                                        style={{ '--rt-agent': caller.color } as React.CSSProperties}
                                    >
                                        <span className="rt-src-ic" aria-hidden="true">
                                            {caller.type === 'agent' ? <Bot size={15} /> : <Terminal size={15} />}
                                        </span>
                                        <b className="pii">{caller.title}</b>
                                        <small className="rt-src-sub">
                                            <span className="m">{caller.model || caller.subtitle}</span>
                                            {caller.effort ? <span className="ef">{caller.effort}</span> : null}
                                        </small>
                                        {caller.isYou ? <span className="rt-chip accent">{t('yourClient')}</span> : null}
                                    </article>
                                ))
                            )}
                        </div>

                        <div ref={hubRef} className={cx('rt-node rt-hub', hubTick && 'tick')}>
                            <Logo size={26} />
                            <b>{gatewayLabel || 'moxia'}</b>
                            <small>{t('candidatesCount', { count: candidateCount })}</small>
                            <i>{t(strategy.labelKey)}</i>
                        </div>

                        <ol className="rt-accts" aria-label={t('candidatesCount', { count: accounts.length })}>
                            {shownAccounts.length === 0 ? (
                                <li className="idle">{t('noRequestYet')}</li>
                            ) : (
                                shownAccounts.map((account) => {
                                    const badge = hitBadge[account.channelId];
                                    const isResting = account.state === 'cooldown' || account.state === 'tripped';
                                    const isRunning = account.pick?.status === 'running';
                                    return (
                                        <li
                                            key={account.key}
                                            ref={(el) => {
                                                if (el) {
                                                    rowElsRef.current.set(account.key, el);
                                                    channelRowRef.current.set(account.channelId, el);
                                                } else {
                                                    rowElsRef.current.delete(account.key);
                                                    channelRowRef.current.delete(account.channelId);
                                                }
                                            }}
                                            className={cx(
                                                (account.lit || account.live) && 'on',
                                                isRunning && 'now',
                                                account.pick?.silent && 'quiet',
                                                isResting && 'rest',
                                                badge && 'hit tagged'
                                            )}
                                        >
                                            <span className="dot" aria-hidden="true" />
                                            <div className="rt-acct-head">
                                                <span className="rt-acct-name">{account.channel}</span>
                                                {account.model ? <code className="mdl">{account.model}</code> : null}
                                                {account.priority > 0 ? <span className="rt-chip">{t('priorityTag', { n: account.priority })}</span> : null}
                                                {account.sticky ? <span className="rt-chip accent">{t('stickyTag')}</span> : null}
                                                {account.racing ? <span className="rt-chip accent">{t('raceTag')}</span> : null}
                                                {account.state === 'tripped' ? <span className="rt-chip bad">{t('tripped')}</span> : null}
                                            </div>
                                            <em>
                                                {account.state === 'cooldown' && account.restMs > 0
                                                    ? t('restingUntil', { dur: formatRelativeSec(account.restMs) })
                                                    : account.availableKeys > 0
                                                      ? t('availableKeys', { count: account.availableKeys })
                                                      : account.pick
                                                        ? t(account.pick.silent ? 'answeringSilent' : PICK_LABEL[account.pick.status])
                                                        : ''}
                                            </em>
                                            <span className="bar" aria-hidden="true">
                                                <i style={{ width: account.live ? '100%' : account.lit ? '68%' : isResting ? '15%' : '32%' }} />
                                            </span>
                                            {account.pick ? (
                                                <p className="pick">
                                                    <span>{t(account.pick.silent ? 'answeringSilent' : PICK_LABEL[account.pick.status])}</span>
                                                    {account.pick.bytes > 0 ? <span>{formatBytes(account.pick.bytes)}</span> : null}
                                                    {account.pick.tokens > 0 ? <span>{t('figTokens')} {account.pick.tokens}</span> : null}
                                                    {account.pick.ageMs > 0 ? <span>{t('ago', { dur: formatRelativeSec(account.pick.ageMs) })}</span> : null}
                                                    {account.pick.error ? <span className="rt-chip bad">{account.pick.error}</span> : null}
                                                </p>
                                            ) : null}
                                            <span className="tag" aria-hidden="true">{badge ?? ''}</span>
                                        </li>
                                    );
                                })
                            )}
                            {foldedCount > 0 ? (
                                <li className="rt-fold">
                                    <button type="button" data-compact="true" aria-expanded={expanded} onClick={() => setExpanded((v) => !v)}>
                                        {expanded ? t('collapseBtn') : `${t('expandBtn')} (+${foldedCount})`}
                                    </button>
                                </li>
                            ) : null}
                        </ol>
                    </div>

                    <StageFooter
                        captionText={captionText}
                        figures={figures}
                        stats={stats}
                        timing={timing}
                        context={context}
                        story={story}
                        selectedTitle={selectedTitle}
                        onBackToLive={onBackToLive}
                        onJumpLatestError={onJumpLatestError}
                    />
                </>
            )}
        </section>
    );
}
