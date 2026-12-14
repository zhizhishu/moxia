'use client';

import { useEffect, useRef, useState, type CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { Play } from 'lucide-react';
import { ClientIcon } from '@/lib/client-icons';
import { TapReveal } from './tap-reveal';

export type MetricId = 'duration' | 'ttft' | 'tokens' | 'cache' | 'speed' | 'cost';
export type RequestStatus = 'running' | 'answered' | 'failed' | 'canceled' | 'skipped' | 'circuit_open' | 'resting' | 'risk_stop' | 'blocked';
export type GroupMode = 'request' | 'user' | 'key';
export type ChannelHealthState = 'healthy' | 'cooldown' | 'tripped' | 'idle';

export interface RequestRow {
    id: number;
    time: string;
    callerKey: string;
    callerTitle: string;
    callerSubtitle: string;
    callerColor: string;
    clientLabel: string;
    /** 这次请求走的是哪一档方案（VIP / SVIP）；没有方案语义时缺省，不渲染徽章。 */
    planName?: string;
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
    circuit_open: 'circuitOpenStatus',
    resting: 'restingStatus',
    risk_stop: 'riskStopStatus',
    blocked: 'blockedStatus',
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
    const reqsPanelRef = useRef<HTMLElement>(null);
    const metricsRef = useRef<HTMLDivElement>(null);
    const metricsBtnRef = useRef<HTMLButtonElement>(null);
    const [wide, setWide] = useState(false);
    const [reqsWidth, setReqsWidth] = useState(0);
    const [group, setGroup] = useState<GroupMode>('request');
    const [metrics, setMetrics] = useState<MetricId[]>(['duration', 'tokens', 'cost']);
    const [metricsOpen, setMetricsOpen] = useState(false);

    useEffect(() => {
        const more = moreRef.current;
        const reqs = reqsPanelRef.current;
        if (!more || !reqs) return;
        const measure = () => {
            setWide(more.getBoundingClientRect().width >= 1080);
            setReqsWidth(reqs.getBoundingClientRect().width);
        };
        const observer = new ResizeObserver(measure);
        observer.observe(more);
        observer.observe(reqs, { box: 'border-box' });
        measure();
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
    const reqsCompact = reqsWidth > 0 && (reqsWidth < 700 || (visibleMetrics.length > 4 && reqsWidth < 860));
    // 状态和指标各自限宽换行，给调用方和模型保留可伸缩的列。
    const requestColumns = reqsCompact
        ? 'auto minmax(0, 1fr) fit-content(45%)'
        : '56px minmax(0, 1fr) minmax(0, 1.15fr) minmax(0, 1fr) fit-content(24%) fit-content(30%)';

    function toggleMetric(id: MetricId) {
        setMetrics((prev) => METRIC_ORDER.filter((m) => (m === id ? !prev.includes(id) : prev.includes(m))));
    }

    function renderGroupHead(rowGroup: RowGroup) {
        if (group === 'request') return null;
        const groupTitle = rowGroup.title || t(group === 'user' ? 'unknownUser' : 'unknownKey');
        return (
            <h3 className="rt-rq-group-head">
                <TapReveal fullText={groupTitle} className="rt-rq-group-title">
                    <span className="pii">{groupTitle}</span>
                </TapReveal>
                {rowGroup.detail ? (
                    <TapReveal fullText={rowGroup.detail} className="rt-rq-group-detail">
                        <small>{rowGroup.detail}</small>
                    </TapReveal>
                ) : null}
                <b>{rowGroup.rows.length}</b>
            </h3>
        );
    }

    return (
        <div ref={moreRef} className={cx('rt-more', wide && 'min1150')}>
            <div className="rt-cols gap-y-4!">
                <section
                    ref={reqsPanelRef}
                    className={cx('rt-panel rt-panel-reqs', reqsCompact && 'reqs-compact')}
                    aria-label={t('recentRequests')}
                >
                    <header className="rt-panel-head">
                        <div>
                            <h2>{t('recentRequests')}</h2>
                            <p>{t('recentRequestsHint', { count: rows.length })}</p>
                        </div>
                        <div className="rt-reqs-tools min-w-0 max-w-full">
                            <div
                                className="rt-group min-w-0 max-w-full"
                                role="tablist"
                                aria-label={t('recentRequests')}
                                data-slot="seg-glide"
                                style={{ '--seg-n': GROUP_ORDER.length, '--seg-i': GROUP_ORDER.indexOf(group), '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
                            >
                                <span aria-hidden="true" data-seg-pill="" />
                                {GROUP_ORDER.map((mode) => (
                                    <button
                                        key={mode}
                                        type="button"
                                        role="tab"
                                        className={cx('rt-group-btn min-w-0 truncate', group === mode && 'on')}
                                        aria-selected={group === mode}
                                        onClick={() => setGroup(mode)}
                                    >
                                        {t(GROUP_LABEL[mode])}
                                    </button>
                                ))}
                            </div>
                            <div className="rt-metrics ml-auto">
                                <button
                                    ref={metricsBtnRef}
                                    type="button"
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
                                            <label key={id} className="rt-metric-opt max-sm:min-h-11">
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
                                    {renderGroupHead(rowGroup)}
                                    <ol className="rt-rq-list">
                                        {rowGroup.rows.map((row, rowIndex) => (
                                            <li
                                                key={row.id}
                                                data-reveal=""
                                                style={{ animationDelay: `${Math.min(rowIndex, 8) * 40}ms` }}
                                                className={cx('rt-rq animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none', selectedId === row.id && 'sel')}
                                            >
                                                <button
                                                    type="button"
                                                    className="rt-rq-open"
                                                    style={{ gridTemplateColumns: requestColumns }}
                                                    aria-pressed={selectedId === row.id}
                                                    onClick={() => onSelect(row.id)}
                                                >
                                                    <span className="rt-rq-time">{row.time}</span>
                                                    <span className="rt-rq-caller" title={row.callerTitle}>
                                                        <span className="rt-rq-dot" style={{ background: row.callerColor }} aria-hidden="true" />
                                                        <ClientIcon client={row.clientLabel} size={14} className="rt-rq-client-ic" />
                                                        <span className="rt-rq-caller-name pii">{row.callerTitle}</span>
                                                    </span>
                                                    <span className="rt-rq-model" title={row.model}>
                                                        <code className="mdl">{row.model}</code>
                                                    </span>
                                                    <span className="rt-rq-target" title={row.channel}>
                                                        <span className="rt-rq-channel">{row.channel}</span>
                                                        {row.retries > 0 ? (
                                                            <em className="rt-retry">{t('retryBadge', { count: row.retries })}</em>
                                                        ) : null}
                                                    </span>
                                                    <span className="rt-rq-badges min-w-0 max-w-full flex-wrap justify-end">
                                                        {row.planName ? (
                                                            <span className="rt-plan-tag" title={row.planName}>{row.planName}</span>
                                                        ) : null}
                                                        <span className={cx('rt-rq-status', `is-${row.status}`)}>
                                                            {t(STATUS_LABEL[row.status])}
                                                        </span>
                                                        {row.hydrated ? <span className="rt-hydrated">{t('hydratedTag')}</span> : null}
                                                    </span>
                                                    <span className="rt-rq-metrics min-w-0 max-w-full flex-wrap">
                                                        {visibleMetrics.map((id) => (
                                                            <span
                                                                key={id}
                                                                className="rt-rq-metric min-w-0 truncate"
                                                                title={`${t(METRIC_LABEL[id])}: ${row.metrics[id]}`}
                                                            >
                                                                {row.metrics[id]}
                                                            </span>
                                                        ))}
                                                    </span>
                                                </button>
                                                <button
                                                    type="button"
                                                    className="rt-rq-replay inline-flex items-center justify-center sm:min-h-8 sm:min-w-8"
                                                    aria-label={t('replayOne')}
                                                    title={t('replayOne')}
                                                    onClick={() => onReplay(row)}
                                                >
                                                    <Play size={14} aria-hidden="true" />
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
                        <ul className="rt-h-list grid-cols-1">
                            {health.map((item, rowIndex) => (
                                <li
                                    key={item.key}
                                    data-reveal=""
                                    style={{ animationDelay: `${Math.min(rowIndex, 8) * 40}ms` }}
                                    className={cx('rt-h animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none', `is-${item.state}`)}
                                >
                                    <span className="dot" aria-hidden="true" />
                                    <TapReveal fullText={item.channel} className="rt-h-name-tap">
                                        <span className="rt-h-name">{item.channel}</span>
                                    </TapReveal>
                                    <span className="rt-h-state">{t(HEALTH_LABEL[item.state])}</span>
                                    <div className="rt-h-sub">
                                        {item.model ? (
                                            <TapReveal fullText={item.model} mono className="rt-mdl-tap">
                                                <code className="mdl">{item.model}</code>
                                            </TapReveal>
                                        ) : (
                                            <span />
                                        )}
                                        <span className="rt-h-tally">{t('channelTally', { ok: item.ok, err: item.err })}</span>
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
