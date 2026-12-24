'use client';

import { useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react';
import type { RequestState } from '@/api/endpoints/log';
import { LiveVirtualRows } from './live-virtual-rows';

const useLayout = typeof window === 'undefined' ? useEffect : useLayoutEffect;

export function FinishedLiveList({ states, viewport, embedded, renderRow }: {
    states: RequestState[];
    viewport: HTMLElement | null;
    embedded: RefObject<HTMLDivElement | null>;
    renderRow: (state: RequestState) => ReactNode;
}) {
    const host = useRef<HTMLDivElement | null>(null);
    const [position, setPosition] = useState<{ element: HTMLElement; margin: number } | null>(null);
    useLayout(() => {
        const el = viewport ?? embedded.current, list = host.current;
        if (!el || !list) return;
        const measure = () => {
            const margin = Math.max(0, Math.round(list.getBoundingClientRect().top - el.getBoundingClientRect().top
                + el.scrollTop - el.clientTop));
            setPosition(prev => prev?.element === el && prev.margin === margin ? prev : { element: el, margin });
        };
        measure();
        if (typeof ResizeObserver === 'undefined') return;
        const resize = new ResizeObserver(measure);
        // A preceding section can change height without resizing the viewport.
        const bind = () => {
            resize.disconnect();
            resize.observe(el);
            for (let node: Element | null = list; node && node !== el; node = node.parentElement) {
                for (let prev: Element | null = node.previousElementSibling; prev; prev = prev.previousElementSibling) resize.observe(prev);
            }
        };
        bind();
        const mutation = typeof MutationObserver === 'undefined' ? null : new MutationObserver(records => {
            if (records.every(r => list.contains(r.target))) return;
            bind(); measure();
        });
        mutation?.observe(el, { childList: true, subtree: true });
        return () => { resize.disconnect(); mutation?.disconnect(); };
    }, [viewport, embedded]);
    return <div ref={host} className="relative min-w-0 max-w-full">
        {position && <LiveVirtualRows states={states} scrollElement={position.element}
            scrollMargin={position.margin} renderRow={renderRow} />}
    </div>;
}
