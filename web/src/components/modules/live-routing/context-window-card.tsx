'use client';

import './context-window.css';

import { useEffect, useMemo, useRef, useState } from 'react';
import { useLocale } from 'next-intl';
import {
    breakdownOf, cacheRate, cellsOf, copyFor, tilesOf,
    type ContextCopy, type ContextSessionPoint, type ContextTile, type RoutingPromptData, type RoutingPromptItem, type RoutingPromptPart,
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
    hydrated?: boolean;
    attempt?: boolean;
    activeTraceId?: number;
    onSelectTrace?: (id: number) => void;
}

type Look = 'grid' | 'map';
type Tip = { kind: string; item?: number; name?: string; tokens?: number; n?: number; x: number; y: number };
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
const byTokens = (items: RoutingPromptItem[]) => [...items].sort((a, b) => b.tokens - a.tokens);

export function ContextWindowCard(props: ContextWindowCardProps) {
    const { model, callerLabel, prompt, inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens, live, sessionSeries, sessionScoped, hydrated, attempt, activeTraceId, onSelectTrace } = props;
    const locale = useLocale();
    const copy = copyFor(locale);
    const cardRef = useRef<HTMLDivElement>(null);
    const [shut, setShut] = useState(true);
    const [look, setLook] = useState<Look>('grid');
    const [hover, setHover] = useState<string | null>(null);
    const [picked, setPicked] = useState<string | null>(null);
    const [filter, setFilter] = useState<string>('all');
    const [expanded, setExpanded] = useState(false);
    const [tip, setTip] = useState<Tip | null>(null);
    const [itemFocus, setItemFocus] = useState<{ kind: string; item: number } | null>(null);
    const [pinned, setPinned] = useState(false);
    const [box, setBox] = useState({ w: 640, h: 200 });
    useEffect(() => {
        try {
            const stored = window.localStorage.getItem('moxia.rt.ctxLook');
            if (stored === 'grid' || stored === 'map') setLook(stored);
        } catch { /* storage is optional */ }
    }, []);
    useEffect(() => {
        const card = cardRef.current;
        if (!card || typeof ResizeObserver === 'undefined') return;
        let frame = 0, last = 0;
        const observer = new ResizeObserver((entries) => {
            const width = entries[0]?.contentRect.width ?? card.clientWidth;
            if (!width || Math.abs(width - last) < 0.5) return;
            last = width;
            cancelAnimationFrame(frame);
            frame = requestAnimationFrame(() => {
                card.classList.toggle('max520', width <= 520);
                card.classList.toggle('max420', width <= 420);
                const inner = Math.max(0, width - 32);
                const height = width <= 520 ? Math.min(220, inner / 2) : Math.min(232, Math.max(132, inner / 3.1));
                setBox((previous) => (previous.w === inner && previous.h === height ? previous : { w: inner, h: height }));
            });
        });
        observer.observe(card);
        return () => { observer.disconnect(); cancelAnimationFrame(frame); };
    }, []);
    useEffect(() => {
        setHover(null); setPicked(null); setTip(null); setItemFocus(null); setPinned(false); setFilter('all'); setExpanded(false);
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
    const cache = cacheRate({ inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens });
    const state = measured ? copy.counted : copy.estimated;
    const blockLabel = (kind: string) => {
        const item = parts.find((part) => part.kind === kind)?.items?.[0];
        return breakdown.fallback && item ? itemLabel(item, copy) : partLabel(kind, copy);
    };
    const active = hover ?? picked;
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
    const visibleRows = expanded ? rows : rows.slice(0, 6);
    const highest = Math.max(1, ...rows.map((row) => row.item.tokens));
    const series = useMemo(() => sessionSeries ?? [], [sessionSeries]);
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

    const placeTip = (element: HTMLElement) => {
        const rect = element.getBoundingClientRect();
        const vw = typeof window === 'undefined' ? 1024 : window.innerWidth;
        const vh = typeof window === 'undefined' ? 768 : window.innerHeight;
        const tw = Math.min(280, vw - 16);
        return { x: Math.max(8, Math.min(vw - tw - 8, rect.left + rect.width / 2 - tw / 2)), y: rect.bottom + 8 + 180 > vh ? Math.max(8, rect.top - 188) : rect.bottom + 8 };
    };
    const showCell = (index: number, element: HTMLElement) => {
        const cell = cells[index], point = placeTip(element);
        setItemFocus(cell ? { kind: cell.kind, item: cell.item } : null);
        setTip(cell ? { kind: cell.kind, item: cell.item, ...point } : { kind: '', tokens: free, ...point });
    };
    const showTile = (tile: ContextTile, element: HTMLElement) => {
        const point = placeTip(element);
        setItemFocus(null);
        setTip(tile.free ? { kind: '', tokens: tile.tokens, ...point } : { kind: tile.kind, name: tile.name, n: tile.more ?? tile.n, tokens: tile.tokens, ...point });
    };
    const pick = (kind: string) => {
        setPicked((previous) => (previous === kind ? null : kind));
        if (kind && kind !== 'free') setFilter(kind);
        setPinned(false); setItemFocus(null); setTip(null); setExpanded(false);
    };
    const chooseLook = (next: Look) => {
        setLook(next);
        try { window.localStorage.setItem('moxia.rt.ctxLook', next); } catch { /* storage is optional */ }
    };
    const tipPart = tip?.kind ? parts.find((part) => part.kind === tip.kind) : undefined;
    const tipItems = tipPart ? byTokens(tipPart.items ?? []).slice(0, 4) : [];
    const tipCurrent = tip?.item !== undefined && tipPart ? (tipPart.items ?? [])[tip.item] : undefined;

    return (
        <div ref={cardRef} className={`ctx-card${shut ? ' shut' : ''}`}>
                <div className="ctx-head">
                    <button type="button" data-compact="true" className="ctx-fold" aria-expanded={!shut} onClick={() => setShut((value) => !value)}>
                        <span className="ctx-title">{copy.title}</span><span className="ctx-tw" aria-hidden="true">⌄</span>
                    </button>
                    <span className="ctx-short"><span className="ctx-limit">{fmtK(total)} / {windowText} · </span><b className={health ? 'ctx-health ' + health : undefined}>{contextWindow ? pct(ratio) : '—'}</b></span>
                    <span className="ctx-stack" role="img" aria-label={`${fmtK(total)} / ${windowText} ${copy.tokens}`}>
                        {parts.map((part) => <i key={part.kind} className={`k-${part.kind}`} style={{ width: `${(Math.max(0, part.tokens) / scale) * 100}%` }} />)}
                    </span>
                    <span className="grow" />
                    <span className="ctx-route">
                        {callerLabel ? <span className="ctx-who">{runtime}</span> : null}
                        {callerLabel && model ? <span className="ctx-sep" aria-hidden="true">›</span> : null}
                        {model ? <code className="ctx-model" title={displayModel}>{displayModel}</code> : null}
                    </span>
                    <span className={`ctx-state ${live ? 'live' : measured ? 'counted' : ''}`}><i aria-hidden="true" /><span>{state}</span></span>
                </div>
                <div className="ctx-top">
                    <div className="ctx-stat">
                        <div className="ctx-k"><span>{copy.contextUsed}</span><span className={`ctx-health ${health}`}>{healthLabel}</span></div>
                        <div className="ctx-big"><b>{fmtK(total)}</b><span>/ {windowText} {copy.tokens}</span></div>
                        <div className="ctx-sub">{contextWindow > 0 ? fill(copy.full, { pct: pct(ratio) }) + ' · ' + fill(copy.free, { tokens: fmtK(free) }) : copy.unknown}</div>
                    </div>
                    <div className={`ctx-stat ctx-cache${cache === null ? ' none' : ''}`}>
                        <div className="ctx-k">{copy.cache}</div>
                        <div className="ctx-big"><b>{cache === null ? '—' : pct(cache)}</b><span>{copy.hit}</span></div>
                        <div className="ctx-bar" aria-hidden="true"><i style={{ width: `${cache === null ? 0 : cache * 100}%` }} /></div>
                        <div className="ctx-sub">{cache === null ? (live ? copy.cacheLive : copy.cacheUnknown) : `${copy.read} ${fmtK(cacheReadTokens)} · ${copy.write} ${fmtK(cacheWriteTokens)}`}</div>
                    </div>
                </div>
                <div className="ctx-viz" data-look={look} data-f={itemFocus ? 'item' : active ?? undefined} data-fallback={breakdown.fallback ? 'true' : undefined}>
                    <div
                        className="ctx-map" role="img" aria-label={`${fmtK(total)} / ${windowText} ${copy.tokens}`}
                        onPointerOver={(event) => {
                            const node = (event.target as HTMLElement).closest<HTMLElement>('[data-tile]');
                            const tile = node ? tiles.find((entry) => entry.key === node.dataset.tile) : undefined;
                            if (tile) { setHover(tile.kind || 'free'); showTile(tile, node as HTMLElement); }
                        }}
                        onPointerLeave={() => { if (!pinned) { setHover(null); setItemFocus(null); setTip(null); } }}
                        onClick={(event) => {
                            const node = (event.target as HTMLElement).closest<HTMLElement>('[data-tile]');
                            const tile = node ? tiles.find((entry) => entry.key === node.dataset.tile) : undefined;
                            if (tile && !tile.free) { setPicked(tile.kind); setPinned(true); showTile(tile, node as HTMLElement); }
                        }}
                    >
                        {tiles.map((tile) => (
                            <div key={tile.key} data-tile={tile.key} className={`ctx-tile${tile.free ? ' free' : ` k-${tile.kind}`}${tile.w < 54 || tile.h < 30 ? ' bare' : tile.h < 46 ? ' low' : ''}`}
                                style={{ left: `calc(${(tile.x / box.w) * 100}% + 1.5px)`, top: `calc(${(tile.y / box.h) * 100}% + 1.5px)`, width: `max(0px, calc(${(tile.w / box.w) * 100}% - 3px))`, height: `max(0px, calc(${(tile.h / box.h) * 100}% - 3px))` }}>
                                <b className="n">{tile.free ? copy.freeSpace : tile.name ? itemLabel({ name: tile.name, tokens: tile.tokens, tag: tile.tag, n: tile.n }, copy) : tile.more ? fill(copy.more, { n: tile.more }) : blockLabel(tile.kind)}</b>
                                <span className="v">{fmtK(tile.tokens)}</span>
                            </div>
                        ))}
                    </div>
                    <div
                        className="ctx-waffle" role="img" aria-label={`${fmtK(total)} / ${windowText} ${copy.tokens}`}
                        onPointerOver={(event) => {
                            const node = (event.target as HTMLElement).closest<HTMLElement>('[data-cell]');
                            if (node) { const index = Number(node.dataset.cell); setHover(cells[index]?.kind ?? 'free'); showCell(index, node); }
                        }}
                        onPointerLeave={() => { if (!pinned) { setHover(null); setItemFocus(null); setTip(null); } }}
                        onClick={(event) => {
                            const node = (event.target as HTMLElement).closest<HTMLElement>('[data-cell]');
                            const cell = node ? cells[Number(node.dataset.cell)] : null;
                            if (node && cell) { setPicked(cell.kind); setPinned(true); showCell(Number(node.dataset.cell), node); }
                        }}
                    >
                        {cells.map((cell, index) => <i key={index} data-cell={index} className={`${cell ? `k-${cell.kind}` : 'free'}${cell && itemFocus && itemFocus.kind === cell.kind && itemFocus.item === cell.item ? ' on' : ''}`} />)}
                    </div>
                    {tip ? (
                        <div className="ctx-tip" role="status" style={{ left: tip.x, top: tip.y }}>
                            <div className="ctx-tip-head"><i className={`dot ${tip.kind ? `k-${tip.kind}` : 'free'}`} /><b>{tip.kind ? blockLabel(tip.kind) : copy.freeSpace}</b><span className="grow" /><span>{fmtK(tip.tokens ?? 0)}</span></div>
                            {tip.name ? <div className="ctx-tip-sub">{itemLabel({ name: tip.name, tokens: tip.tokens ?? 0, n: tip.n }, copy)}</div> : null}
                            {tipPart ? (
                                <>
                                    <div className="ctx-tip-sub">{fmtK(tipPart.tokens)} · {pct(tipPart.tokens / Math.max(1, total))}</div>
                                    {tipItems.map((item) => <div key={item.name + (item.tag ?? '')} className={`ctx-tip-row${tipCurrent?.name === item.name ? ' on' : ''}`}><span className="n">{itemLabel(item, copy)}</span><span>{fmtK(item.tokens)}</span></div>)}
                                    {(tipPart.items?.length ?? 0) > tipItems.length ? <div className="ctx-tip-more">{fill(copy.more, { n: (tipPart.items?.length ?? 0) - tipItems.length })}</div> : null}
                                </>
                            ) : null}
                        </div>
                    ) : null}
                </div>
                <div className="ctx-legend" role="group" aria-label={copy.contents}>
                    {parts.map((part) => (
                        <button key={part.kind} type="button" data-compact="true" className={`ctx-leg${active === part.kind ? ' on' : ''}`} aria-pressed={picked === part.kind}
                            onPointerEnter={() => setHover(part.kind)} onPointerLeave={() => setHover(null)} onFocus={() => setHover(part.kind)} onBlur={() => setHover(null)} onClick={() => pick(part.kind)}>
                            <i className={`dot k-${part.kind}`} /><span className="n">{blockLabel(part.kind)}</span><span className="v">{fmtK(part.tokens)}</span>
                        </button>
                    ))}
                    {free > 0 ? <button type="button" data-compact="true" className={`ctx-leg${active === 'free' ? ' on' : ''}`} aria-pressed={picked === 'free'} onPointerEnter={() => setHover('free')} onPointerLeave={() => setHover(null)} onClick={() => pick('free')}><i className="dot free" /><span className="n">{copy.freeSpace}</span><span className="v">{fmtK(free)}</span></button> : null}
                    <span className="ctx-look" role="group" aria-label={copy.view}>
                        <button type="button" data-compact="true" className={look === 'grid' ? 'on' : ''} aria-pressed={look === 'grid'} aria-label={copy.grid} onClick={() => chooseLook('grid')}>▦</button>
                        <button type="button" data-compact="true" className={look === 'map' ? 'on' : ''} aria-pressed={look === 'map'} aria-label={copy.map} onClick={() => chooseLook('map')}>▤</button>
                    </span>
                </div>
                <div className="ctx-contents">
                    <div className="ctx-contents-head">
                        <span className="ctx-k">{copy.contents}</span><span className="grow" />
                        <span className="ctx-segs" role="group" aria-label={copy.contents}>
                            {filters.map((kind) => <button key={kind} type="button" data-compact="true" className={filter === kind ? 'on' : ''} aria-pressed={filter === kind} onClick={() => { setFilter(kind); setPinned(false); setItemFocus(null); setExpanded(false); }}>{kind === 'all' ? copy.all : blockLabel(kind)}</button>)}
                        </span>
                    </div>
                    <div className="ctx-rows">
                        {visibleRows.map((row) => (
                            <div key={`${row.part.kind}-${row.index}`} className="ctx-row">
                                <i className={`dot k-${row.part.kind}`} />
                                <span className="ctx-name"><b title={itemLabel(row.item, copy)}>{itemLabel(row.item, copy)}</b>{row.item.tag ? <code className="ctx-tag">{row.item.tag}</code> : null}</span>
                                {row.item.n && row.item.n > 1 ? <span className="ctx-count">×{row.item.n}</span> : null}
                                <span className="ctx-mini" aria-hidden="true"><i className={`k-${row.part.kind}`} style={{ width: `${Math.max(2, (row.item.tokens / highest) * 100)}%` }} /></span>
                                <span className="ctx-v">{fmtK(row.item.tokens)}</span>
                            </div>
                        ))}
                        {!rows.length ? <div className="ctx-empty">{copy.nothing}</div> : null}
                        {rows.length > 6 ? <button type="button" data-compact="true" className="ctx-more" onClick={() => setExpanded((value) => !value)}>{expanded ? copy.showFewer : fill(copy.showAll, { n: rows.length })}</button> : null}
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
