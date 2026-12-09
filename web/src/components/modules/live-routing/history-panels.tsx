'use client';

import { useEffect, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';

export type MetricId = 'duration' | 'ttft' | 'tokens' | 'cache' | 'speed' | 'cost';
export type RequestStatus = 'running' | 'answered' | 'failed' | 'canceled' | 'skipped';
export type GroupMode = 'request' | 'user' | 'key';
export type ChannelHealthState = 'healthy' | 'cooldown' | 'tripped' | 'idle';

export interface RequestRow {
    id: number;
    time: string;
    callerKey: string;
    callerTitle: string;
    callerSubtitle: string;
    callerColor: string;
    userKey: string;
    userTitle: string;
    model: string;
    channel: string;
    retries: number;
    status: RequestStatus;
    hydrated: boolean;
    durationMs: number;
    metrics: Record<MetricId, string>;
}

export interface ChannelHealthRow {
    key: string;
    channel: string;
    model: string;
    state: ChannelHealthState;
    ok: number;
    err: number;
}

export interface HistoryPanelsProps {
    rows: RequestRow[];
    health: ChannelHealthRow[];
    selectedId: number | null;
    onSelect: (id: number) => void;
    onReplay: (row: RequestRow) => void;
}

interface RowGroup {
    key: string;
    title: string;
    detail: string;
    rows: RequestRow[];
}

export const METRIC_ORDER: MetricId[] = ['duration', 'ttft', 'tokens', 'cache', 'speed', 'cost'];
const GROUP_ORDER: GroupMode[] = ['request', 'user', 'key'];

const METRIC_LABEL = {
    duration: 'metricDuration',
    ttft: 'metricTtft',
    tokens: 'metricTokens',
    cache: 'metricCache',
    speed: 'metricSpeed',
    cost: 'metricCost',
} as const;
const GROUP_LABEL = { request: 'groupByRequest', user: 'groupByUser', key: 'groupByKey' } as const;
const STATUS_LABEL = {
    running: 'answering',
    answered: 'answered',
    failed: 'failedStatus',
    canceled: 'canceledStatus',
    skipped: 'skippedStatus',
} as const;
const HEALTH_LABEL = {
    healthy: 'channelHealthy',
    cooldown: 'channelCooldown',
    tripped: 'channelTripped',
    idle: 'channelIdle',
} as const;

function cx(...parts: Array<string | false | null | undefined>): string {
    return parts.filter(Boolean).join(' ');
}

function groupRows(rows: RequestRow[], mode: GroupMode): RowGroup[] {
    if (mode === 'request') return [{ key: 'all', title: '', detail: '', rows }];
    const groups = new Map<string, RowGroup>();
    for (const row of rows) {
        const key = mode === 'user' ? row.userKey : row.callerKey;
        const title = mode === 'user' ? row.userTitle : row.callerTitle;
        const detail = mode === 'user' ? '' : row.callerSubtitle;
        const existing = groups.get(key);
        if (existing) existing.rows.push(row);
        else groups.set(key, { key, title, detail, rows: [row] });
    }
    return Array.from(groups.values());
}

export function HistoryPanels({ rows, health, selectedId, onSelect, onReplay }: HistoryPanelsProps) {
    const t = useTranslations('liveRouting');
    const moreRef = useRef<HTMLDivElement>(null);
    const metricsRef = useRef<HTMLDivElement>(null);
    const metricsBtnRef = useRef<HTMLButtonElement>(null);
    const [wide, setWide] = useState(false);
    const [group, setGroup] = useState<GroupMode>('request');
    const [metrics, setMetrics] = useState<MetricId[]>(['duration', 'tokens', 'cost']);
    const [metricsOpen, setMetricsOpen] = useState(false);

    useEffect(() => {
        const el = moreRef.current;
        if (!el) return;
        const observer = new ResizeObserver((entries) => {
            const entry = entries[0];
            if (entry) setWide(entry.contentRect.width >= 1020);
        });
        observer.observe(el);
        setWide(el.getBoundingClientRect().width >= 1020);
        return () => observer.disconnect();
    }, []);

    useEffect(() => {
        if (!metricsOpen) return;
        metricsRef.current?.querySelector<HTMLInputElement>('input[type="checkbox"]')?.focus();
        const onPointerDown = (event: PointerEvent) => {
            const target = event.target as Node;
            if (metricsRef.current?.contains(target) || metricsBtnRef.current?.contains(target)) return;
            setMetricsOpen(false);
        };
        const onKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                event.preventDefault();
                setMetricsOpen(false);
                metricsBtnRef.current?.focus();
            }
        };
        document.addEventListener('pointerdown', onPointerDown);
        document.addEventListener('keydown', onKeyDown);
        return () => {
            document.removeEventListener('pointerdown', onPointerDown);
            document.removeEventListener('keydown', onKeyDown);
        };
    }, [metricsOpen]);

    const groups = groupRows(rows, group);
    const visibleMetrics = METRIC_ORDER.filter((id) => metrics.includes(id));

    function toggleMetric(id: MetricId) {
        setMetrics((prev) => METRIC_ORDER.filter((m) => (m === id ? !prev.includes(id) : prev.includes(m))));
    }

    return (
        <div ref={moreRef} className={cx('rt-more', wide && 'min1150')}>
            <div className="rt-cols">
                <section className="rt-panel" aria-label={t('recentRequests')}>
                    <header className="rt-panel-head">
                        <div>
                            <h2>{t('recentRequests')}</h2>
                            <p>{t('recentRequestsHint', { count: rows.length })}</p>
                        </div>
                        <div className="rt-reqs-tools">
                            <div className="rt-group" role="group" aria-label={t('recentRequests')}>
                                {GROUP_ORDER.map((mode) => (
                                    <button
                                        key={mode}
                                        type="button"
                                        data-compact="true"
                                        className={cx('rt-group-btn', group === mode && 'on')}
                                        aria-pressed={group === mode}
                                        onClick={() => setGroup(mode)}
                                    >
                                        {t(GROUP_LABEL[mode])}
                                    </button>
                                ))}
                            </div>
                            <div className="rt-metrics">
                                <button
                                    ref={metricsBtnRef}
                                    type="button"
                                    data-compact="true"
                                    className="rt-metrics-btn"
                                    aria-expanded={metricsOpen}
                                    aria-haspopup="true"
                                    onClick={() => setMetricsOpen((v) => !v)}
                                >
                                    {t('metricsBtn')}
                                </button>
                                {metricsOpen ? (
                                    <div ref={metricsRef} className="rt-metrics-pop" role="group" aria-label={t('metricsBtn')}>
                                        {METRIC_ORDER.map((id) => (
                                            <label key={id} className="rt-metric-opt">
                                                <input type="checkbox" checked={metrics.includes(id)} onChange={() => toggleMetric(id)} />
                                                <span>{t(METRIC_LABEL[id])}</span>
                                            </label>
                                        ))}
                                    </div>
                                ) : null}
                            </div>
                        </div>
                    </header>

                    {rows.length === 0 ? (
                        <p className="rt-empty">{t('noRequestsYet')}</p>
                    ) : (
                        <div className="rt-rq-scroll">
                            {groups.map((rowGroup) => (
                                <div key={rowGroup.key} className="rt-rq-group">
                                    {group === 'request' ? null : (
                                        <h3 className="rt-rq-group-head">
                                            <span className="pii">
                                                {rowGroup.title || t(group === 'user' ? 'unknownUser' : 'unknownKey')}
                                            </span>
                                            {rowGroup.detail ? <small>{rowGroup.detail}</small> : null}
                                            <b>{rowGroup.rows.length}</b>
                                        </h3>
                                    )}
                                    <ol className="rt-rq-list">
                                        {rowGroup.rows.map((row) => (
                                            <li key={row.id} className={cx('rt-rq', selectedId === row.id && 'sel')}>
                                                <button
                                                    type="button"
                                                    className="rt-rq-open"
                                                    aria-pressed={selectedId === row.id}
                                                    onClick={() => onSelect(row.id)}
                                                >
                                                    <span className="rt-rq-time">{row.time}</span>
                                                    <span className="rt-rq-caller">
                                                        <span className="rt-rq-dot" style={{ background: row.callerColor }} aria-hidden="true" />
                                                        <span className="rt-rq-caller-name pii">{row.callerTitle}</span>
                                                    </span>
                                                    <code className="mdl">{row.model}</code>
                                                    <span className="rt-rq-target">
                                                        <span>{row.channel}</span>
                                                        {row.retries > 0 ? (
                                                            <em className="rt-retry">{t('retryBadge', { count: row.retries })}</em>
                                                        ) : null}
                                                    </span>
                                                    <span className={cx('rt-rq-status', `is-${row.status}`)}>
                                                        {t(STATUS_LABEL[row.status])}
                                                    </span>
                                                    {row.hydrated ? <span className="rt-hydrated">{t('hydratedTag')}</span> : null}
                                                    <span className="rt-rq-metrics">
                                                        {visibleMetrics.map((id) => (
                                                            <span key={id}>{row.metrics[id]}</span>
                                                        ))}
                                                    </span>
                                                </button>
                                                <button
                                                    type="button"
                                                    data-compact="true"
                                                    className="rt-rq-replay"
                                                    aria-label={t('replayOne')}
                                                    title={t('replayOne')}
                                                    onClick={() => onReplay(row)}
                                                >
                                                    {t('replayOne')}
                                                </button>
                                            </li>
                                        ))}
                                    </ol>
                                </div>
                            ))}
                        </div>
                    )}
                </section>

                <aside className="rt-panel" aria-label={t('channelHealthTitle')}>
                    <header className="rt-panel-head">
                        <div>
                            <h2>{t('channelHealthTitle')}</h2>
                            <p>{t('channelHealthHint', { count: health.length })}</p>
                        </div>
                    </header>
                    {health.length === 0 ? (
                        <p className="rt-empty">{t('noChannelsYet')}</p>
                    ) : (
                        <ul className="rt-h-list">
                            {health.map((item) => (
                                <li key={item.key} className={cx('rt-h', `is-${item.state}`)}>
                                    <span className="dot" aria-hidden="true" />
                                    <span className="rt-h-name">{item.channel}</span>
                                    <span className="rt-h-state">{t(HEALTH_LABEL[item.state])}</span>
                                    <div className="rt-h-sub">
                                        {item.model ? <code className="mdl">{item.model}</code> : <span />}
                                        <span>{t('channelTally', { ok: item.ok, err: item.err })}</span>
                                    </div>
                                </li>
                            ))}
                        </ul>
                    )}
                </aside>
            </div>
        </div>
    );
}
