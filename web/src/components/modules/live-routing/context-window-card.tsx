'use client';

import './context-window.css';

import { useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import { useLocale } from 'next-intl';
import { ClientIcon } from '@/lib/client-icons';
import {
    breakdownOf, cacheSummary, cellsOf, copyFor, headroom, tilesOf,
    type ContextCopy, type ContextSessionPoint, type ContextUsage, type RoutingPromptData, type RoutingPromptItem, type RoutingPromptPart,
} from './context-window-math';

export interface ContextWindowCardProps {
    model?: string;
    callerLabel?: string;
    prompt?: RoutingPromptData;
    inputTokens: number;
    outputTokens: number;
    cacheReadTokens: number;
    cacheWriteTokens: number;
    live: boolean;
    sessionSeries?: ContextSessionPoint[];
    sessionScoped?: boolean;
    previousUsage?: ContextUsage;
    hydrated?: boolean;
    attempt?: boolean;
    activeTraceId?: number;
    onSelectTrace?: (id: number) => void;
}

type Look = 'grid' | 'map';
type Highlight = { kind: string; items?: number[]; target?: HTMLElement; tileKey?: string };

// Magpie's view marks and motion (MIT, Copyright (c) 2026 yetone; see context-window-math.ts).
const LOOK_GRID = (
    <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
        {[2, 6.5, 11].flatMap((y) => [2, 6.5, 11].map((x) => <rect key={x + 16 * y} x={x} y={y} width="3" height="3" rx=".8" />))}
    </svg>
);
const LOOK_MAP = (
    <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
        <rect x="1.5" y="2" width="5.5" height="12" rx="1.6" />
        <rect x="8.5" y="2" width="6" height="6.5" rx="1.6" />
        <rect x="8.5" y="10" width="6" height="4" rx="1.4" />
    </svg>
);
const reduceMotion = () => typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
const fmtK = (value: number): string => {
    const n = Math.max(0, Math.round(Number.isFinite(value) ? value : 0));
    const short = (x: number, d: number) => x.toFixed(d).replace(/\.0+$/, '');
    return n >= 1e6 ? short(n / 1e6, n >= 1e7 ? 1 : 2) + 'M' : n >= 1e3 ? short(n / 1e3, n >= 1e5 ? 0 : 1) + 'K' : String(n);
};
const pct = (value: number) => `${Math.round((Number.isFinite(value) ? value : 0) * 100)}%`;
const fill = (text: string, values: Record<string, string | number>) => text.replace(/\{(\w+)\}/g, (_all, key: string) => String(values[key] ?? ''));
const partLabel = (kind: string, c: ContextCopy): string => ({ system: c.partSystem, tools: c.partTools, skills: c.partSkills, memory: c.partMemory, files: c.partFiles, results: c.partResults, chat: c.partChat, upstream: c.partUpstream } as Record<string, string>)[kind] ?? kind;
const itemLabel = (item: RoutingPromptItem, c: ContextCopy): string => {
    if (item.name === 'earlier' && item.tag === 'more') return fill(c.earlier, { n: item.n ?? 0 });
    if (item.tag === 'more') return fill(c.more, { n: item.n ?? 0 });
    if (item.tag === 'turn') return fill(c.turn, { n: item.name });
    const usage: Record<string, string> = { 'usage.input': c.usageInput, 'usage.cache-write': c.usageCacheWrite, 'usage.cache-read': c.usageCacheRead, 'usage.output': c.usageOutput };
    return usage[item.name] ?? ({ 'Tool result': c.toolResult, system: c.system, instructions: c.instructions, memory: c.memory, reminders: c.reminders, skills: c.skills, available_skills: c.available_skills, image: c.image, document: c.document, audio: c.audio, file: c.file, upstream: c.upstream } as Record<string, string>)[item.name] ?? item.name;
};
// Count from the last visible value without redrawing 400 cells on each frame.
function RollingTokens({ value }: { value: number }) {
    const node = useRef<HTMLSpanElement>(null);
    const current = useRef(value);
    useLayoutEffect(() => {
        const span = node.current;
        const from = current.current;
        if (!span || from === value || reduceMotion()) {
            current.current = value;
            return;
        }
        const start = performance.now();
        let frame = 0;
        const tick = (now: number) => {
            const progress = Math.max(0, Math.min(1, (now - start) / 620));
            current.current = from + (value - from) * (1 - (1 - progress) ** 4);
            span.textContent = fmtK(current.current);
            if (progress < 1) frame = requestAnimationFrame(tick);
        };
        tick(start);
        return () => cancelAnimationFrame(frame);
    }, [value]);
    return <span ref={node}>{fmtK(value)}</span>;
}

export function ContextWindowCard(props: ContextWindowCardProps) {
    const { model, callerLabel, prompt, inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens, live, sessionSeries, sessionScoped, previousUsage, hydrated, attempt, activeTraceId, onSelectTrace } = props;
    const locale = useLocale();
    const copy = copyFor(locale);
    const cardRef = useRef<HTMLDivElement>(null);
    const vizRef = useRef<HTMLDivElement>(null);
    const tipRef = useRef<HTMLDivElement>(null);
    const lastHeight = useRef(0);
    const [shut, setShut] = useState(false);
    const [look, setLook] = useState<Look>('grid');
    const [hover, setHover] = useState<Highlight | null>(null);
    const [picked, setPicked] = useState<string | null>(null);
    const [filter, setFilter] = useState<string>('all');
    const [expanded, setExpanded] = useState(false);
    const [box, setBox] = useState({ w: 640, h: 200 });
    useLayoutEffect(() => {
        try {
            setShut(window.localStorage.getItem('moxia.rt.ctxShut') === '1');
            const stored = window.localStorage.getItem('moxia.rt.ctxLook');
            if (stored === 'grid' || stored === 'map') setLook(stored);
        } catch { /* storage is optional */ }
    }, []);
    useLayoutEffect(() => {
        const viz = vizRef.current;
        const from = lastHeight.current;
        lastHeight.current = 0;
        if (!viz || !from || !viz.animate || reduceMotion()) return;
        const to = viz.offsetHeight;
        if (from === to) return;
        const animation = viz.animate([{ height: from + 'px' }, { height: to + 'px' }], {
            duration: 340, easing: 'cubic-bezier(.32,.72,0,1)',
        });
        return () => animation.cancel();
    }, [look]);
    useLayoutEffect(() => {
        const card = cardRef.current;
        if (!card || typeof ResizeObserver === 'undefined') return;
        let frame = 0, last = 0;
        const measure = (width: number) => {
            last = width;
            const height = Math.min(232, Math.max(132, width / (width <= 520 ? 2 : 3.1)));
            setBox({ w: width, h: height });
        };
        if (vizRef.current?.clientWidth) measure(vizRef.current.clientWidth);
        const observer = new ResizeObserver(([entry]) => {
            // contentRect excludes card padding. Defer layout changes outside WebKit's observer callback.
            const width = entry.contentRect.width;
            cancelAnimationFrame(frame);
            if (width && Math.abs(width - last) >= 0.5) frame = requestAnimationFrame(() => measure(width));
        });
        observer.observe(card);
        return () => { observer.disconnect(); cancelAnimationFrame(frame); };
    }, []);
    useEffect(() => {
        setHover(null); setPicked(null); setFilter('all'); setExpanded(false);
    }, [activeTraceId]);

    const breakdown = useMemo(() => breakdownOf(prompt, { inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens }), [prompt, inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens]);
    const parts = breakdown.parts;
    const total = breakdown.totalTokens;
    const contextWindow = prompt?.window ?? 0;
    const estimatedWindow = hydrated || prompt?.window_source === 'estimate' || !prompt?.window_source;
    const windowText = contextWindow > 0 ? (estimatedWindow ? '≈' : '') + fmtK(contextWindow) : '—';
    const runtime = callerLabel && ['Node.js', 'Python', 'Go'].includes(callerLabel) ? copy.runtime + ' ' + callerLabel : callerLabel;
    const displayModel = attempt && model ? copy.attempt + ' ' + model : model;
    const ratio = contextWindow > 0 ? total / contextWindow : 0;
    const measured = inputTokens > 0 && !prompt?.usage_estimated;
    const health = !contextWindow || estimatedWindow || !measured ? '' : ratio >= 0.9 ? 'bad' : ratio >= 0.75 ? 'warn' : 'ok';
    const healthLabel = !contextWindow ? copy.unknown : hydrated ? copy.history : !health ? copy.estimated : health === 'bad' ? copy.nearFull : health === 'warn' ? copy.filling : copy.healthy;
    const was = live && !measured && previousUsage ? cacheSummary(previousUsage) : null;
    const cache = measured ? cacheSummary(props) : was;
    const state = live ? copy.live : measured ? copy.counted : copy.estimated;
    const blockLabel = (kind: string) => {
        const item = parts.find((part) => part.kind === kind)?.items?.[0];
        return breakdown.fallback && item ? itemLabel(item, copy) : partLabel(kind, copy);
    };
    const active = hover?.kind ?? picked;
    const highlighted = (kind: string, index: number) =>
        kind === active && (!hover?.items || hover.items.includes(index));
    const free = Math.max(0, contextWindow - total);
    const scale = Math.max(contextWindow, total, 1);
    const cells = useMemo(() => cellsOf(parts, total, contextWindow), [parts, total, contextWindow]);
    const tiles = useMemo(() => tilesOf(parts, total, contextWindow, box.w, box.h), [parts, total, contextWindow, box.w, box.h]);
    const filters = useMemo(() => ['all', ...parts.filter((part) => part.tokens > 0).map((part) => part.kind)], [parts]);
    const rows = useMemo(() => {
        const list: Array<{ part: RoutingPromptPart; item: RoutingPromptItem; index: number }> = [];
        for (const part of parts) {
            if (filter !== 'all' && part.kind !== filter) continue;
            (part.items ?? []).forEach((item, index) => list.push({ part, item, index }));
        }
        return list.sort((a, b) => b.item.tokens - a.item.tokens);
    }, [parts, filter]);
    const visibleRows = expanded ? rows : rows.slice(0, 8);
    const highest = Math.max(1, ...rows.map((row) => row.item.tokens));
    const series = useMemo(() => sessionSeries ?? [], [sessionSeries]);
    const turns = headroom(series, free);
    const remaining = turns === null ? fill(copy.free, { tokens: fmtK(free) }) : fill(copy.headroom, { n: turns });
    const spark = useMemo(() => {
        if (series.length < 2) return null;
        const width = 240, height = 34, pad = 3;
        const peak = Math.max(...series.map((point) => Math.max(0, point.tokens)), 1);
        const top = contextWindow > 0 && peak > contextWindow * 0.6 ? Math.max(contextWindow, peak) : peak * 1.2;
        const x = (index: number) => pad + (index / (series.length - 1)) * (width - pad * 2);
        const y = (tokens: number) => height - pad - (Math.max(0, tokens) / top) * (height - pad * 2);
        const points = series.map((point, index) => `${x(index).toFixed(1)},${y(point.tokens).toFixed(1)}`);
        const area = `M${points[0]} L${points.slice(1).join(' L')} L${x(series.length - 1).toFixed(1)},${height} L${x(0).toFixed(1)},${height} Z`;
        const found = series.findIndex((point) => point.id === activeTraceId);
        return { width, height, x, y, points, area, current: found >= 0 ? found : series.length - 1, windowY: contextWindow > 0 && contextWindow <= top ? y(contextWindow) : null };
    }, [series, contextWindow, activeTraceId]);

    const toggleFold = () => {
        setHover(null);
        setShut(!shut);
        try { window.localStorage.setItem('moxia.rt.ctxShut', shut ? '0' : '1'); } catch { /* storage is optional */ }
    };
    const chooseLook = (next: Look) => {
        if (next === look) return;
        lastHeight.current = vizRef.current?.getBoundingClientRect().height ?? 0;
        setHover(null);
        setLook(next);
        try { window.localStorage.setItem('moxia.rt.ctxLook', next); } catch { /* storage is optional */ }
    };
    const chooseFilter = (kind: string) => {
        setPicked(kind === 'all' ? null : kind);
        setFilter(kind === 'free' ? 'all' : kind);
        setExpanded(false);
        setHover(null);
    };
    const showBlock = (target: HTMLElement) => {
        const node = target.closest<HTMLElement>('[data-cell], [data-tile]');
        if (!node) return;
        if (node.dataset.cell !== undefined) {
            const cell = cells[Number(node.dataset.cell)];
            setHover({ target: node, kind: cell?.kind ?? 'free', items: cell && cell.item >= 0 ? [cell.item] : undefined });
        } else {
            const tile = tiles[Number(node.dataset.tile)];
            setHover({ target: node, kind: tile.kind || 'free', items: tile.itemIndices, tileKey: tile.key });
        }
    };

    const tip = hover?.target ? hover : null;
    const tipPart = tip && parts.find((part) => part.kind === tip.kind);
    const tipTile = tip?.tileKey ? tiles.find((tile) => tile.key === tip.tileKey) : undefined;
    const tipItems = (tipPart?.items ?? []).map((item, index) => ({ item, index }))
        .filter(({ index }) => !tipTile?.itemIndices || tipTile.itemIndices.includes(index))
        .sort((a, b) => b.item.tokens - a.item.tokens);
    const shownItems = tipItems.slice(0, 4);
    if (tip?.items?.length === 1) {
        const current = tipItems.find((entry) => entry.index === tip.items?.[0]);
        if (current && !shownItems.includes(current)) shownItems[3] = current;
    }
    useLayoutEffect(() => {
        const card = cardRef.current, bubble = tipRef.current, target = tip?.target;
        if (!card || !bubble || !target) return;
        const placeTip = () => {
            const b = target.getBoundingClientRect(), rect = card.getBoundingClientRect();
            const center = b.left - rect.left + b.width / 2 - bubble.offsetWidth / 2;
            const above = b.top - rect.top - bubble.offsetHeight - 8;
            bubble.style.left = Math.max(8, Math.min(card.clientWidth - bubble.offsetWidth - 8, center)) + 'px';
            bubble.style.top = (above < 4 ? b.bottom - rect.top + 8 : above) + 'px';
        };
        if (!target.isConnected) { setHover(null); return; }
        placeTip();
        if (look !== 'map' || reduceMotion()) return;
        const until = performance.now() + 420;
        let frame = 0;
        const follow = (now: number) => {
            placeTip();
            if (now < until) frame = requestAnimationFrame(follow);
        };
        frame = requestAnimationFrame(follow);
        return () => cancelAnimationFrame(frame);
    }, [tip, box, look, total, tipTile]);

    return (
        <div ref={cardRef} className={`ctx-card${shut ? ' shut' : ''}${box.w <= 520 ? ' max520' : ''}${box.w <= 420 ? ' max420' : ''}`}>
                <div className="ctx-head">
                    <button type="button" data-compact="true" className="ctx-fold" aria-expanded={!shut} onClick={toggleFold}>
                        <span className="ctx-title">{copy.title}</span>
                        <svg className="ctx-tw" aria-hidden="true" width="10" height="10" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
                            <path d="m5.5 6.8 2.5 2.5 2.5-2.5" />
                        </svg>
                    </button>
                    <span className="ctx-short"><span className="ctx-limit"><RollingTokens value={total} /> / {windowText} · </span><b className={health ? 'ctx-health ' + health : undefined}>{contextWindow ? pct(ratio) : '—'}</b></span>
                    <span className="ctx-stack" role="img" aria-label={`${fmtK(total)} / ${windowText} ${copy.tokens}`}>
                        {parts.map((part) => <i key={part.kind} className={`k-${part.kind}`} style={{ width: `${(Math.max(0, part.tokens) / scale) * 100}%` }} />)}
                    </span>
                    <span className="ctx-end">
                        <span className="ctx-route">
                            {callerLabel ? (
                                <span className="ctx-who" title={runtime}>
                                    <ClientIcon client={callerLabel} size={14} />
                                    <span className="ctx-who-n">{runtime}</span>
                                </span>
                            ) : null}
                            {callerLabel && model ? <span className="ctx-sep" aria-hidden="true">›</span> : null}
                            {model ? <code className="ctx-model" title={displayModel}>{displayModel}</code> : null}
                        </span>
                        <span className={`ctx-state ${live ? 'live' : measured ? 'counted' : 'est'}`} aria-label={state}>
                            <i aria-hidden="true" />
                            <span className="ctx-state-w">
                                {[copy.live, copy.counted, copy.estimated].map((word) => (
                                    <span key={word} className={word === state ? 'on' : ''} aria-hidden={word !== state}>{word}</span>
                                ))}
                            </span>
                        </span>
                    </span>
                </div>
                <div className="ctx-top">
                    <div className="ctx-stat">
                        <div className="ctx-k"><span>{copy.contextUsed}</span><span className={`ctx-health ${health}`}>{healthLabel}</span></div>
                        <div className="ctx-big"><b><RollingTokens value={total} /></b><span>/ {windowText} {copy.tokens}</span></div>
                        <div className="ctx-sub">{contextWindow > 0 ? fill(copy.full, { pct: pct(ratio) }) + ' · ' + remaining : copy.unknown}</div>
                    </div>
                    <div className={`ctx-stat ctx-cache${was ? ' was' : cache ? '' : ' none'}`}>
                        <div className="ctx-k">{copy.cache}{was ? ' · ' + copy.previous : ''}</div>
                        <div className="ctx-big"><b>{cache ? pct(cache.rate) : '—'}</b>{cache ? <span>{copy.hit}</span> : null}</div>
                        <div className="ctx-bar" aria-hidden="true"><i style={{ width: `${(cache?.rate ?? 0) * 100}%` }} /></div>
                        <div className="ctx-sub">{cache
                            ? fill(copy.cacheDetail, { cached: fmtK(cache.cached), fresh: fmtK(cache.fresh) })
                            : live ? copy.cacheLive : copy.cacheUnknown}</div>
                    </div>
                </div>
                <div
                    ref={vizRef} className="ctx-viz" data-look={look} data-f={active ?? undefined}
                    data-item={hover?.items ? 'true' : undefined} data-fallback={breakdown.fallback ? 'true' : undefined}
                    onPointerOver={(event) => showBlock(event.target as HTMLElement)}
                    onPointerLeave={() => setHover(null)}
                    onClick={(event) => showBlock(event.target as HTMLElement)}
                >
                    <div className="ctx-map" role="img" aria-label={`${fmtK(total)} / ${windowText} ${copy.tokens}`}>
                        {tiles.map((tile, index) => {
                            const on = tile.itemIndices
                                ? tile.itemIndices.some((i) => highlighted(tile.kind, i))
                                : (tile.kind || 'free') === active;
                            const label = tile.free ? copy.freeSpace : tile.name
                                ? itemLabel({ name: tile.name, tokens: tile.tokens, tag: tile.tag, n: tile.n }, copy)
                                : tile.more ? fill(copy.more, { n: tile.more }) : blockLabel(tile.kind);
                            const suffix = tile.free ? pct(tile.tokens / scale) : tile.itemIndices ? blockLabel(tile.kind) : '';
                            return (
                                <div key={tile.key} data-tile={index}
                                    className={`ctx-tile ${tile.free ? 'free' : 'k-' + tile.kind}${on ? ' on' : ''}${tile.w < 54 || tile.h < 30 ? ' bare' : tile.h < 46 ? ' low' : ''}`}
                                    style={{
                                        left: `calc(${(tile.x / box.w) * 100}% + 1.5px)`,
                                        top: `calc(${(tile.y / box.h) * 100}% + 1.5px)`,
                                        width: `max(0px, calc(${(tile.w / box.w) * 100}% - 3px))`,
                                        height: `max(0px, calc(${(tile.h / box.h) * 100}% - 3px))`,
                                        animationDelay: 30 + Math.min(index, 16) * 20 + 'ms',
                                    }}>
                                    <b className="n">{label}</b>
                                    <span className="v"><RollingTokens value={tile.tokens} />{suffix && ' · ' + suffix}</span>
                                </div>
                            );
                        })}
                    </div>
                    <div className="ctx-waffle" role="img" aria-label={`${fmtK(total)} / ${windowText} ${copy.tokens}`}>
                        {cells.map((cell, i) => (
                            <i key={i} data-cell={i}
                                className={`${cell ? 'k-' + cell.kind : 'free'}${highlighted(cell?.kind ?? 'free', cell?.item ?? -1) ? ' on' : ''}`}
                                style={{ '--d': Math.round(i * 1.4) + 'ms' } as CSSProperties} />
                        ))}
                    </div>
                </div>
                {tip ? (
                    <div ref={tipRef} className="ctx-tip" role="status">
                        <div className="ctx-tip-head">
                            <i className={`dot ${tipPart ? 'k-' + tip.kind : 'free'}`} />
                            <b>{tipPart ? blockLabel(tip.kind) : copy.freeSpace}</b>
                            <span className="grow" />
                            <span>{fmtK(tipTile?.tokens ?? tipPart?.tokens ?? free)}</span>
                        </div>
                        {tipPart ? (
                            <div className="ctx-tip-sub">{pct((tipTile?.tokens ?? tipPart.tokens) / Math.max(1, total))} · {copy.contextUsed}</div>
                        ) : null}
                        {shownItems.map(({ item, index }) => (
                            <div key={index} className={`ctx-tip-row${tip.items?.includes(index) ? ' on' : ''}`}>
                                <span className="n">{itemLabel(item, copy)}</span><span>{fmtK(item.tokens)}</span>
                            </div>
                        ))}
                        {tipItems.length > shownItems.length ? <div className="ctx-tip-more">{fill(copy.more, { n: tipItems.length - shownItems.length })}</div> : null}
                    </div>
                ) : null}
                <div className="ctx-legend" role="group" aria-label={copy.contents}>
                    {parts.map((part) => (
                        <button key={part.kind} type="button" data-compact="true" className={`ctx-leg${active === part.kind ? ' on' : ''}`} aria-pressed={picked === part.kind}
                            onPointerEnter={() => setHover({ kind: part.kind })} onPointerLeave={() => setHover(null)}
                            onFocus={() => setHover({ kind: part.kind })} onBlur={() => setHover(null)}
                            onClick={() => chooseFilter(picked === part.kind ? 'all' : part.kind)}>
                            <i className={`dot k-${part.kind}`} /><span className="n">{blockLabel(part.kind)}</span><span className="v"><RollingTokens value={part.tokens} /></span>
                        </button>
                    ))}
                    {free > 0 ? (
                        <button type="button" data-compact="true" className={`ctx-leg${active === 'free' ? ' on' : ''}`} aria-pressed={picked === 'free'}
                            onPointerEnter={() => setHover({ kind: 'free' })} onPointerLeave={() => setHover(null)}
                            onFocus={() => setHover({ kind: 'free' })} onBlur={() => setHover(null)}
                            onClick={() => chooseFilter(picked === 'free' ? 'all' : 'free')}>
                            <i className="dot free" /><span className="n">{copy.freeSpace}</span><span className="v"><RollingTokens value={free} /></span>
                        </button>
                    ) : null}
                    <span className="ctx-look" role="group" aria-label={copy.view}>
                        {(['grid', 'map'] as const).map((mode) => (
                            <button key={mode} type="button" data-compact="true" title={copy[mode]} aria-label={copy[mode]}
                                className={look === mode ? 'on' : ''} aria-pressed={look === mode} onClick={() => chooseLook(mode)}>
                                {mode === 'grid' ? LOOK_GRID : LOOK_MAP}
                            </button>
                        ))}
                    </span>
                </div>
                <div className="ctx-contents">
                    <div className="ctx-contents-head">
                        <span className="ctx-k">{copy.contents}</span><span className="grow" />
                        <span className="ctx-segs" role="group" aria-label={copy.contents}>
                            {filters.map((kind) => <button key={kind} type="button" data-compact="true" className={filter === kind ? 'on' : ''} aria-pressed={filter === kind} onClick={() => chooseFilter(kind)}>{kind === 'all' ? copy.all : blockLabel(kind)}</button>)}
                        </span>
                    </div>
                    <div className="ctx-rows">
                        {visibleRows.map((row) => (
                            <div key={`${row.part.kind}-${row.index}`}
                                className={`ctx-row${hover && highlighted(row.part.kind, row.index) ? ' on' : ''}`}
                                onPointerEnter={() => setHover({ kind: row.part.kind, items: [row.index] })}
                                onPointerLeave={() => setHover(null)}>
                                <i className={`dot k-${row.part.kind}`} />
                                <span className="ctx-name"><b title={itemLabel(row.item, copy)}>{itemLabel(row.item, copy)}</b>{row.item.tag ? <code className="ctx-tag">{row.item.tag}</code> : null}</span>
                                {row.item.n && row.item.n > 1 ? <span className="ctx-count">×{row.item.n}</span> : null}
                                <span className="ctx-mini" aria-hidden="true"><i className={`k-${row.part.kind}`} style={{ width: `${Math.max(2, (row.item.tokens / highest) * 100)}%` }} /></span>
                                <span className="ctx-v">{fmtK(row.item.tokens)}</span>
                            </div>
                        ))}
                        {!rows.length ? <div className="ctx-empty">{copy.nothing}</div> : null}
                        {rows.length > 8 ? <button type="button" data-compact="true" className="ctx-more" onClick={() => setExpanded((value) => !value)}>{expanded ? copy.showFewer : fill(copy.showAll, { n: rows.length })}</button> : null}
                    </div>
                </div>
                <div className="ctx-foot"><span className="ctx-note">{breakdown.fallback ? (measured ? copy.usageNote : inputTokens ? copy.estimated : copy.nothing) : copy.partUpstream}{outputTokens > 0 ? ' · ' + copy.usageOutput + ' ' + fmtK(outputTokens) : ''}</span></div>
                {spark ? (
                    <div className="ctx-session">
                        <span className="ctx-k">{sessionScoped ? copy.session : fill(copy.callerRecent, { n: series.length })}</span>
                        <div className="ctx-spark">
                            <svg viewBox={`0 0 ${spark.width} ${spark.height}`} preserveAspectRatio="none" role="img" aria-label={fill(copy.requests, { n: series.length })}>
                                {spark.windowY !== null ? <line className="win" x1="0" x2={spark.width} y1={spark.windowY} y2={spark.windowY} /> : null}
                                <path className="area" d={spark.area} /><polyline className="line" points={spark.points.join(' ')} />
                                <circle className="at" cx={spark.x(spark.current)} cy={spark.y(series[spark.current].tokens)} r="3" />
                                {series.map((point, index) => (
                                    <rect key={point.id} className="hit" x={spark.x(index) - Math.max(2, spark.width / series.length / 2)} y="0" width={Math.max(4, spark.width / series.length)} height={spark.height} onClick={() => onSelectTrace?.(point.id)}>
                                        <title>{`${fill(copy.requests, { n: index + 1 })} · ${fmtK(point.tokens)}`}</title>
                                    </rect>
                                ))}
                            </svg>
                        </div>
                        {sessionScoped ? <span className="ctx-sub">{fill(copy.requests, { n: series.length })}</span> : null}
                    </div>
                ) : null}
            </div>
    );
}
