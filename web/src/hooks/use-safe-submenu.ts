'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import {
    SUB_IDLE,
    SUBMENU,
    stepSubmenu,
    type Pt,
    type Rect,
    type Side,
    type SubEvent,
    type SubState,
    type SubTimer,
} from '../lib/safe-triangle';

const DUR: Record<SubTimer, number> = { open: SUBMENU.openDelay, stall: SUBMENU.stall, grace: SUBMENU.grace };

const isFineMouse = () =>
    typeof window !== 'undefined' && window.matchMedia('(hover: hover) and (pointer: fine)').matches;
const pt = (e: { clientX: number; clientY: number }): Pt => ({ x: e.clientX, y: e.clientY });

export function useSafeSubmenu() {
    const [state, setState] = useState<SubState>(SUB_IDLE);
    const stateRef = useRef<SubState>(SUB_IDLE);
    const timers = useRef<Partial<Record<SubTimer, number>>>({});
    const sideRef = useRef<Side>('right');
    const panelEl = useRef<HTMLElement | null>(null);
    const pendingKeyFocusRef = useRef(false);
    const dispatchRef = useRef<(e: SubEvent) => void>(() => {});

    const panelRect = (): Rect | null => (panelEl.current ? panelEl.current.getBoundingClientRect() : null);
    const clearTimer = (t: SubTimer) => {
        const id = timers.current[t];
        if (id !== undefined) {
            window.clearTimeout(id);
            timers.current[t] = undefined;
        }
    };

    dispatchRef.current = (e: SubEvent) => {
        const step = stepSubmenu(stateRef.current, e);
        stateRef.current = step.state;
        setState(step.state);
        step.clear?.forEach(clearTimer);
        step.start?.forEach((t) => {
            clearTimer(t);
            timers.current[t] = window.setTimeout(() => dispatchRef.current({ type: 'timer', timer: t }), DUR[t]);
        });
    };

    useEffect(() => {
        return () => {
            (['open', 'stall', 'grace'] as SubTimer[]).forEach(clearTimer);
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []);

    const setSide = useCallback((side: Side) => {
        sideRef.current = side;
    }, []);
    const registerPanel = useCallback((el: HTMLElement | null) => {
        panelEl.current = el;
        if (el && pendingKeyFocusRef.current) {
            pendingKeyFocusRef.current = false;
            const first = el.querySelector<HTMLElement>(
                '[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])',
            );
            first?.focus();
        }
    }, []);
    const close = useCallback(() => {
        pendingKeyFocusRef.current = false;
        dispatchRef.current({ type: 'keyClose' });
    }, []);

    const itemProps = useCallback((index: number, hasSub: boolean) => ({
        'data-submenu-index': String(index),
        onPointerEnter: (e: React.PointerEvent) => {
            if (!isFineMouse()) return;
            dispatchRef.current({ type: 'enter', index, hasSub, p: pt(e), panel: panelRect(), side: sideRef.current });
        },
        onKeyDown: (e: React.KeyboardEvent) => {
            if (!hasSub) return;
            if (e.key === 'ArrowRight' || e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                pendingKeyFocusRef.current = true;
                dispatchRef.current({ type: 'keyOpen', index });
                if (panelEl.current) {
                    pendingKeyFocusRef.current = false;
                    const first = panelEl.current.querySelector<HTMLElement>(
                        '[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])',
                    );
                    first?.focus();
                }
            } else if (e.key === 'ArrowLeft' || e.key === 'Escape') {
                e.preventDefault();
                dispatchRef.current({ type: 'keyClose' });
                (e.currentTarget as HTMLElement).focus();
            }
        },
        onClick: () => {
            if (isFineMouse()) return; // mouse: hover owns the open state
            dispatchRef.current(
                stateRef.current.open === index ? { type: 'keyClose' } : { type: 'keyOpen', index },
            );
        },
    }), []);

    const rootProps = {
        onPointerEnter: () => {
            if (isFineMouse()) dispatchRef.current({ type: 'reenter' });
        },
        onPointerLeave: () => {
            if (isFineMouse()) dispatchRef.current({ type: 'leave' });
        },
        onPointerMove: (e: React.PointerEvent) => {
            if (!isFineMouse()) return;
            const open = stateRef.current.open;
            const target = e.target;
            const trigger = target instanceof Element ? target.closest('[data-submenu-index]') : null;
            const onOpenTrigger = open !== null && trigger?.getAttribute('data-submenu-index') === String(open);
            dispatchRef.current({ type: 'move', p: pt(e), onOpenTrigger, panel: panelRect(), side: sideRef.current });
        },
    };

    const panelProps = {
        onPointerEnter: () => {
            if (isFineMouse()) dispatchRef.current({ type: 'reenter' });
        },
        onPointerLeave: () => {
            if (isFineMouse()) dispatchRef.current({ type: 'leave' });
        },
    };

    return { openIndex: state.open, setSide, registerPanel, itemProps, rootProps, panelProps, close };
}
