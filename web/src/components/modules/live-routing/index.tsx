'use client';

import './routing-stage.css';

import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { Eye, EyeOff, Play, RefreshCw } from 'lucide-react';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { useUserList } from '@/api/endpoints/user';
import { useRoutingStream, type RoutingTrace } from '@/api/endpoints/routing';
import { buildCaptionSummary, buildDecisionSteps, type Translate } from './decision-copy';
import { StageView, type StageReplay } from './stage-view';
import { HistoryPanels, METRIC_ORDER, type RequestRow } from './history-panels';
import {
    buildHealthRows,
    buildRequestRows,
    buildStageFromTraces,
    formatClock,
    rankUsers,
    traceMetric,
    traceStatusOf,
} from './stage-data';

type Scope = { kind: 'all' } | { kind: 'user'; userID: number };

interface ReplayState {
    frames: RoutingTrace[];
    index: number;
    speed: number;
    playing: boolean;
    nonce: number;
}

const REPLAY_LIMIT = 15;

function cx(...parts: Array<string | false | null | undefined>): string {
    return parts.filter(Boolean).join(' ');
}

export function LiveRouting() {
    const t = useTranslations('liveRouting');
    const translate: Translate = useCallback((key, values) => t(key as never, values as never), [t]);
    const scrollRef = useRef<HTMLDivElement>(null);

    const { data: users } = useUserList({ enabled: true });
    const [scope, setScope] = useState<Scope>({ kind: 'all' });
    const [masking, setMasking] = useState(false);
    const [selectedId, setSelectedId] = useState<number | null>(null);
    const [replay, setReplay] = useState<ReplayState | null>(null);
    const [nowMs, setNowMs] = useState(() => Date.now());

    const activeUserID = scope.kind === 'user' ? scope.userID : 0;
    const { routes, summary, usersSeen, gatewayLabel, serverTimeSkewMs, isConnected, isLoading, refresh } =
        useRoutingStream({ enabled: true, userID: activeUserID });

    const hasRunning = useMemo(() => routes.some((r) => !r.done), [routes]);
    useEffect(() => {
        if (!hasRunning) return;
        const id = window.setInterval(() => setNowMs(Date.now()), 1000);
        return () => window.clearInterval(id);
    }, [hasRunning]);

    useEffect(() => {
        setSelectedId(null);
        setReplay(null);
    }, [activeUserID]);

    const rankedUsers = useMemo(() => rankUsers(users ?? [], usersSeen), [users, usersSeen]);
    const userOptions = useMemo(
        () =>
            rankedUsers.map((u) => ({
                value: String(u.id),
                label: u.username,
                keywords: `${u.username} ${u.role} #${u.id}`,
                badge: u.recent > 0 ? u.recent : undefined,
            })),
        [rankedUsers]
    );
    const selectedUserName = useMemo(
        () => (activeUserID > 0 ? rankedUsers.find((u) => u.id === activeUserID)?.username ?? `#${activeUserID}` : undefined),
        [activeUserID, rankedUsers]
    );

    const switchToUserScope = useCallback(() => {
        const firstId = rankedUsers[0]?.id;
        if (firstId) setScope({ kind: 'user', userID: firstId });
    }, [rankedUsers]);

    useEffect(() => {
        if (!replay || !replay.playing) return;
        const frame = replay.frames[replay.index];
        if (!frame) return;
        const stepMs = Math.max(450, Math.round(2400 / replay.speed));
        const timer = window.setTimeout(() => {
            setReplay((cur) => {
                if (!cur) return null;
                const next = cur.index + 1;
                return next >= cur.frames.length
                    ? { ...cur, playing: false }
                    : { ...cur, index: next, nonce: cur.nonce + 1 };
            });
        }, stepMs);
        return () => window.clearTimeout(timer);
    }, [replay]);

    const replayTrace = replay ? replay.frames[replay.index] : undefined;
    const selectedTrace = selectedId !== null ? routes.find((r) => r.id === selectedId) : undefined;
    const focusTrace = replayTrace ?? selectedTrace ?? routes.find((r) => !r.done) ?? routes[0];

    const adjustedNow = nowMs + serverTimeSkewMs;
    const stageData = useMemo(
        () => buildStageFromTraces(focusTrace, replayTrace ? [replayTrace] : routes, masking, adjustedNow, translate),
        [focusTrace, replayTrace, routes, masking, adjustedNow, translate]
    );

    const flightTraces = useMemo(() => {
        if (replayTrace) return [replayTrace];
        const live = routes.filter((r) => !r.done);
        if (live.length > 0) return live;
        const recent = routes[0];
        if (recent && !recent.hydrated) {
            const started = recent.started_at ? Date.parse(recent.started_at) : 0;
            if (started > 0 && adjustedNow - started < 12000) return [recent];
        }
        return [];
    }, [replayTrace, routes, adjustedNow]);

    const rows = useMemo(() => buildRequestRows(routes, masking, translate), [routes, masking, translate]);
    const healthRows = useMemo(() => buildHealthRows(routes), [routes]);

    const startReplay = useCallback(
        (target?: RequestRow) => {
            const completed = [...routes].filter((r) => r.done).slice(0, REPLAY_LIMIT).reverse();
            if (completed.length === 0) return;
            const index = target ? Math.max(0, completed.findIndex((r) => r.id === target.id)) : 0;
            setSelectedId(null);
            setReplay((prev) => ({ frames: completed, index, speed: 1, playing: true, nonce: (prev?.nonce ?? 0) + 1 }));
        },
        [routes]
    );

    const replayView = useMemo<StageReplay | undefined>(() => {
        if (!replay) return undefined;
        const currentFrame = replay.frames[replay.index];
        return {
            playing: replay.playing,
            current: replay.index,
            total: replay.frames.length,
            speed: replay.speed,
            clock: formatClock(currentFrame?.started_at),
            marks: replay.frames.map(traceStatusOf),
            onJump: (index) =>
                setReplay((cur) =>
                    cur
                        ? { ...cur, index: Math.min(Math.max(index, 0), cur.frames.length - 1), playing: false, nonce: cur.nonce + 1 }
                        : null
                ),
            onSpeed: (speed) => setReplay((cur) => (cur ? { ...cur, speed, playing: true } : null)),
            onStop: () => setReplay(null),
        };
    }, [replay]);

    const jumpLatestError = useCallback(() => {
        const latestErr = routes.find((r) => traceStatusOf(r) === 'failed');
        if (latestErr) {
            setReplay(null);
            setSelectedId(latestErr.id);
        }
    }, [routes]);

    const scopeHint = scope.kind === 'all'
        ? null
        : t('viewingUserHint', { user: selectedUserName ?? t('selectUserPlaceholder') });
    const captionText = focusTrace ? buildCaptionSummary(focusTrace, translate, masking) : t('noRequestYet');
    const storySteps = useMemo(() => (focusTrace ? buildDecisionSteps(focusTrace, translate, masking) : []), [focusTrace, translate, masking]);
    const figures = useMemo(() => (focusTrace ? METRIC_ORDER.map((id) => ({ id, value: traceMetric(focusTrace, id) })) : []), [focusTrace]);
    const selectedTitle =
        selectedTrace || replayTrace
            ? `${formatClock((selectedTrace ?? replayTrace)?.started_at)} ${(selectedTrace ?? replayTrace)?.model ?? ''}`
            : undefined;

    return (
        <div
            ref={scrollRef}
            className={cx(
                'moxia-rt flex h-full min-h-0 min-w-0 max-w-full flex-col overflow-y-auto px-1 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-6',
                '[overflow-wrap:anywhere] [&_.rt-accts>li]:gap-y-[6px]! [&_.rt-log]:border-t-0!',
                '[&_.rt-telemetry]:max-w-[560px] [&_.rt-time-head]:flex-wrap [&_.rt-coin_.sign]:fill-primary-foreground!',
                masking && 'masking'
            )}
        >
            <header className="rt-head">
                <div className="rt-head-row">
                    <div className="rt-head-title">
                        <p className="rt-head-sub">
                            <span className={cx('rt-livedot', isConnected ? (hasRunning ? 'on' : '') : 'off')} aria-hidden="true" />
                            <button
                                type="button"
                                data-compact="true"
                                className={cx('rt-conn', isConnected ? 'on' : 'off')}
                                onClick={() => void refresh()}
                            >
                                <RefreshCw size={11} aria-hidden="true" />
                                <span data-slot="state-stack">
                                    <span key={isConnected ? 'on' : 'off'} data-state-label="">{isConnected ? t('connected') : t('reconnecting')}</span>
                                    <span aria-hidden="true" data-ghost={t('connected')} />
                                    <span aria-hidden="true" data-ghost={t('reconnecting')} />
                                </span>
                            </button>
                        </p>
                        {scopeHint ? <p className="rt-hint" title={scopeHint}>{scopeHint}</p> : null}
                    </div>

                    <div className="rt-head-tools">
                        <div
                            className="rt-scope"
                            role="tablist"
                            aria-label={t('title')}
                            data-slot="seg-glide"
                            style={{ '--seg-n': 2, '--seg-i': scope.kind === 'all' ? 0 : 1, '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
                        >
                            <span aria-hidden="true" data-seg-pill="" />
                            <button
                                type="button"
                                role="tab"
                                className={cx('rt-scope-btn', scope.kind === 'all' && 'on')}
                                aria-selected={scope.kind === 'all'}
                                onClick={() => setScope({ kind: 'all' })}
                            >
                                {t('scopeAll')}
                            </button>
                            <button
                                type="button"
                                role="tab"
                                className={cx('rt-scope-btn', scope.kind === 'user' && 'on')}
                                aria-selected={scope.kind === 'user'}
                                disabled={rankedUsers.length === 0}
                                onClick={switchToUserScope}
                            >
                                {t('scopeUser')}
                            </button>
                        </div>

                        {scope.kind === 'user' ? (
                            <div className="rt-user-picker">
                                <SearchableSelect
                                    className="w-full"
                                    value={String(scope.userID)}
                                    onValueChange={(value) => {
                                        const parsed = Number(value);
                                        if (Number.isFinite(parsed) && parsed > 0) setScope({ kind: 'user', userID: parsed });
                                    }}
                                    options={userOptions}
                                    ariaLabel={t('selectUserPlaceholder')}
                                    placeholder={t('selectUserPlaceholder')}
                                    searchPlaceholder={t('searchUserPlaceholder')}
                                    emptyText={t('noUsersFound')}
                                    loading={isLoading}
                                />
                            </div>
                        ) : null}

                        <button
                            type="button"
                            className={cx('rt-tool-btn', Boolean(replay) && 'on')}
                            disabled={routes.filter((r) => r.done).length === 0}
                            onClick={() => (replay ? setReplay(null) : startReplay())}
                        >
                            <Play size={13} aria-hidden="true" />
                            <span data-slot="state-stack">
                                <span key={replay ? 'stop' : 'play'} data-state-label="">{replay ? t('replayStop') : t('replayBtn')}</span>
                                <span aria-hidden="true" data-ghost={t('replayBtn')} />
                                <span aria-hidden="true" data-ghost={t('replayStop')} />
                            </span>
                        </button>

                        <button
                            type="button"
                            className={cx('rt-tool-btn', masking && 'on')}
                            aria-pressed={masking}
                            onClick={() => setMasking((v) => !v)}
                        >
                            {masking ? <EyeOff size={13} aria-hidden="true" /> : <Eye size={13} aria-hidden="true" />}
                            <span data-slot="state-stack">
                                <span key={masking ? 'on' : 'off'} data-state-label="">{masking ? t('maskActive') : t('maskToggle')}</span>
                                <span aria-hidden="true" data-ghost={t('maskToggle')} />
                                <span aria-hidden="true" data-ghost={t('maskActive')} />
                            </span>
                        </button>
                    </div>
                </div>
            </header>

            <StageView
                key={`stage-${activeUserID}`}
                plan={focusTrace?.access_plan_name || focusTrace?.group_name}
                peerPlans={stageData.peerPlans}
                routeMode={focusTrace?.route_mode}
                candidateCount={stageData.accounts.length}
                activeCount={stageData.callers.length}
                callers={stageData.callers}
                accounts={stageData.accounts}
                gatewayLabel={gatewayLabel}
                captionText={captionText}
                figures={figures}
                stats={{ requests: summary.total ?? routes.length, rerouted: summary.rerouted ?? 0, errors: summary.errors ?? 0 }}
                timing={stageData.timing}
                context={stageData.context}
                story={storySteps}
                selectedTitle={selectedTitle}
                onBackToLive={() => { setSelectedId(null); setReplay(null); }}
                onJumpLatestError={jumpLatestError}
                onSelectTrace={(id) => { setReplay(null); setSelectedId(id); }}
                replay={replayView}
                flightTraces={flightTraces}
                flightNonce={replay?.nonce ?? 0}
                flightSpeed={replay?.speed ?? 1}
                emptyUser={selectedUserName}
                scrollHostRef={scrollRef}
            />

            <HistoryPanels
                key={`history-${activeUserID}`}
                rows={rows}
                health={healthRows}
                selectedId={selectedId}
                onSelect={(id) => { setReplay(null); setSelectedId(id); }}
                onReplay={startReplay}
            />
        </div>
    );
}

export default LiveRouting;
