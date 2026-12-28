'use client';

import {
    useCallback,
    useEffect,
    useRef,
    useState,
    type CSSProperties,
    type DragEvent as ReactDragEvent,
    type KeyboardEvent as ReactKeyboardEvent,
    type MouseEvent as ReactMouseEvent,
    type PointerEvent as ReactPointerEvent,
    type RefObject,
} from 'react';
import { useIsMobile } from '@/hooks/useIsMobile';
import {
    DEFAULT_PET_ANCHOR,
    DRAG_THRESHOLD,
    PANEL_MAX_HEIGHT,
    anchorFromTrigger,
    clearPetAnchor,
    computeUsableRect,
    fitTriggerSize,
    loadPetAnchor,
    measurePetEnvironment,
    normalizePetAnchor,
    placePanel,
    placeTrigger,
    savePetAnchor,
    triggerSizeFor,
    type PetAnchor,
    type PetEnvironment,
    type Rect,
} from './position';

export interface UsePetPositionOptions {
    userID: number;
    open: boolean;
    onToggle: () => void;
}

export interface PetPositionTriggerProps {
    ref: RefObject<HTMLButtonElement | null>;
    type: 'button';
    'aria-expanded': boolean;
    style: CSSProperties;
    onClick: (event?: ReactMouseEvent<HTMLButtonElement>) => void;
    onDragStart: (event: ReactDragEvent<HTMLButtonElement>) => void;
    onPointerDown: (event: ReactPointerEvent<HTMLButtonElement>) => void;
    onPointerMove: (event: ReactPointerEvent<HTMLButtonElement>) => void;
    onPointerUp: (event: ReactPointerEvent<HTMLButtonElement>) => void;
    onPointerCancel: (event: ReactPointerEvent<HTMLButtonElement>) => void;
    onLostPointerCapture: (event: ReactPointerEvent<HTMLButtonElement>) => void;
    onKeyDown: (event: ReactKeyboardEvent<HTMLButtonElement>) => void;
}

export interface PetPositionPanelProps {
    ref: RefObject<HTMLDivElement | null>;
    style: CSSProperties;
}

export interface UsePetPositionResult {
    triggerProps: PetPositionTriggerProps;
    panelProps: PetPositionPanelProps;
    dragging: boolean;
    reset: (position?: PetAnchor) => void;
}

interface DragState {
    pointerId: number;
    startX: number;
    startY: number;
    startLeft: number;
    startTop: number;
    moved: boolean;
}

const FALLBACK_LAYOUT = { width: 1024, height: 768 };

function fallbackEnvironment(): PetEnvironment {
    const layout = { ...FALLBACK_LAYOUT };
    const visible = { left: 0, top: 0, width: layout.width, height: layout.height };
    return {
        layout,
        visible,
        usable: computeUsableRect({ layout, visible }),
        insets: { top: 0, right: 0, bottom: 0, left: 0 },
        dock: null,
    };
}

function sameRect(a: Rect, b: Rect): boolean {
    return a.left === b.left && a.top === b.top && a.width === b.width && a.height === b.height;
}

function sameEnvironment(a: PetEnvironment, b: PetEnvironment): boolean {
    if (a.layout.width !== b.layout.width || a.layout.height !== b.layout.height) return false;
    if (!sameRect(a.visible, b.visible) || !sameRect(a.usable, b.usable)) return false;
    if (a.insets.top !== b.insets.top || a.insets.right !== b.insets.right
        || a.insets.bottom !== b.insets.bottom || a.insets.left !== b.insets.left) return false;
    if (!a.dock !== !b.dock) return false;
    return !a.dock || !b.dock || sameRect(a.dock, b.dock);
}

function releasePointerCapture(element: HTMLElement | null, pointerId: number): void {
    try {
        if (typeof element?.releasePointerCapture !== 'function') return;
        if (typeof element.hasPointerCapture === 'function' && !element.hasPointerCapture(pointerId)) return;
        element.releasePointerCapture(pointerId);
    } catch {
        // Synthetic pointers and already-released captures are harmless.
    }
}

function browserStorage(element?: HTMLElement | null): Storage | null {
    try {
        if (typeof window !== 'undefined' && window.localStorage) return window.localStorage;
    } catch {
        // Accessing localStorage itself can throw in restricted browser modes.
    }
    try {
        const view = element?.ownerDocument?.defaultView;
        if (view?.localStorage) return view.localStorage;
    } catch {
        // Ignore restricted embedded windows.
    }
    return null;
}

export function usePetPosition({ userID, open, onToggle }: UsePetPositionOptions): UsePetPositionResult {
    const mobile = useIsMobile();
    const triggerSize = triggerSizeFor(mobile);
    const triggerRef = useRef<HTMLButtonElement>(null);
    const panelRef = useRef<HTMLDivElement>(null);
    const [environment, setEnvironment] = useState<PetEnvironment>(fallbackEnvironment);
    const [anchor, setAnchor] = useState<PetAnchor>(() => ({ ...DEFAULT_PET_ANCHOR }));
    const [dragging, setDragging] = useState(false);
    const [panelHeight, setPanelHeight] = useState(0);
    const anchorRef = useRef<PetAnchor>(anchor);
    const environmentRef = useRef<PetEnvironment>(environment);
    const dragRef = useRef<DragState | null>(null);
    const suppressClickRef = useRef(false);
    anchorRef.current = anchor;
    environmentRef.current = environment;

    const measurePanel = useCallback(() => {
        const element = panelRef.current;
        let height = 0;
        if (element) {
            try {
                const rect = typeof element.getBoundingClientRect === 'function'
                    ? element.getBoundingClientRect()
                    : null;
                height = Math.round(rect ? rect.height : element.offsetHeight);
            } catch {
                height = 0;
            }
        }
        const next = Number.isFinite(height) && height > 0 ? Math.min(PANEL_MAX_HEIGHT, height) : 0;
        setPanelHeight((previous) => (previous === next ? previous : next));
    }, []);

    // Load the stored relative position for the current admin. Switching admins also
    // aborts an in-flight drag so it cannot be written to the wrong storage key.
    useEffect(() => {
        const drag = dragRef.current;
        if (drag) {
            dragRef.current = null;
            releasePointerCapture(triggerRef.current, drag.pointerId);
            setDragging(false);
        }
        suppressClickRef.current = false;
        const stored = loadPetAnchor(browserStorage(triggerRef.current), userID);
        const next = stored ?? { ...DEFAULT_PET_ANCHOR };
        anchorRef.current = next;
        setAnchor(next);
    }, [userID]);

    // Track window resize, visualViewport resize/scroll (software keyboard), page scroll
    // and the mobile dock so the trigger and panel always stay inside the usable area.
    useEffect(() => {
        const element = triggerRef.current;
        const doc = element?.ownerDocument ?? (typeof document !== 'undefined' ? document : null);
        const view = doc?.defaultView ?? (typeof window !== 'undefined' ? window : null);
        if (!doc || !view) return undefined;

        let frame = 0;
        const measure = () => {
            frame = 0;
            const next = measurePetEnvironment(doc, view);
            environmentRef.current = next;
            setEnvironment((previous) => (sameEnvironment(previous, next) ? previous : next));
            measurePanel();
        };
        const schedule = () => {
            if (frame) return;
            if (typeof view.requestAnimationFrame === 'function') {
                frame = view.requestAnimationFrame(measure);
            } else {
                measure();
            }
        };

        measure();
        view.addEventListener('resize', schedule);
        view.addEventListener('scroll', schedule);
        const visual = view.visualViewport;
        visual?.addEventListener('resize', schedule);
        visual?.addEventListener('scroll', schedule);
        return () => {
            if (frame && typeof view.cancelAnimationFrame === 'function') view.cancelAnimationFrame(frame);
            view.removeEventListener('resize', schedule);
            view.removeEventListener('scroll', schedule);
            visual?.removeEventListener('resize', schedule);
            visual?.removeEventListener('scroll', schedule);
        };
    }, [measurePanel]);

    // Measure the rendered panel while open so "fits above" follows its real height, and
    // remeasure when its content grows or shrinks.
    useEffect(() => {
        if (!open) {
            setPanelHeight(0);
            return undefined;
        }
        measurePanel();
        const element = panelRef.current;
        if (!element || typeof ResizeObserver !== 'function') return undefined;
        const observer = new ResizeObserver(() => measurePanel());
        observer.observe(element);
        return () => observer.disconnect();
    }, [open, measurePanel]);

    const trigger = placeTrigger({ usable: environment.usable, size: triggerSize, anchor });
    const desiredPanelHeight = open && panelHeight > 0 ? panelHeight : PANEL_MAX_HEIGHT;
    const panel = placePanel({
        usable: environment.usable,
        trigger,
        layoutHeight: environment.layout.height,
        desiredHeight: desiredPanelHeight,
    });

    const triggerStyle: CSSProperties = {
        position: 'fixed',
        left: trigger.left,
        top: trigger.top,
        width: trigger.width,
        height: trigger.height,
        boxSizing: 'border-box',
        touchAction: 'none',
        userSelect: 'none',
    };
    const panelStyle: CSSProperties = {
        position: 'fixed',
        left: panel.left,
        width: panel.width,
        maxHeight: panel.maxHeight,
        boxSizing: 'border-box',
        ...(panel.placement === 'above'
            ? { bottom: panel.bottom ?? 0, top: 'auto' }
            : { top: panel.top ?? 0, bottom: 'auto' }),
    };

    const onPointerDown = (event: ReactPointerEvent<HTMLButtonElement>) => {
        if (dragRef.current || event.isPrimary === false) return;
        if (typeof event.button === 'number' && event.button > 0) return;
        if (event.pointerType === 'mouse' && event.button !== 0) return;
        suppressClickRef.current = false;
        const usable = environmentRef.current.usable;
        const current = placeTrigger({ usable, size: triggerSize, anchor: anchorRef.current });
        dragRef.current = {
            pointerId: event.pointerId,
            startX: event.clientX,
            startY: event.clientY,
            startLeft: current.left,
            startTop: current.top,
            moved: false,
        };
        try {
            event.currentTarget?.setPointerCapture?.(event.pointerId);
        } catch {
            // Synthetic pointer events have no active pointer; dragging still works.
        }
    };

    const onPointerMove = (event: ReactPointerEvent<HTMLButtonElement>) => {
        const drag = dragRef.current;
        if (!drag || drag.pointerId !== event.pointerId) return;
        const dx = event.clientX - drag.startX;
        const dy = event.clientY - drag.startY;
        if (!drag.moved) {
            if (Math.hypot(dx, dy) < DRAG_THRESHOLD) return;
            drag.moved = true;
            setDragging(true);
        }
        const usable = environmentRef.current.usable;
        const size = fitTriggerSize(usable, triggerSize);
        const maxLeft = usable.left + Math.max(0, usable.width - size.width);
        const maxTop = usable.top + Math.max(0, usable.height - size.height);
        const left = Math.min(Math.max(drag.startLeft + dx, usable.left), maxLeft);
        const top = Math.min(Math.max(drag.startTop + dy, usable.top), maxTop);
        const next = anchorFromTrigger({ usable, size, left, top });
        anchorRef.current = next;
        setAnchor(next);
    };

    const onPointerUp = (event: ReactPointerEvent<HTMLButtonElement>) => {
        const drag = dragRef.current;
        if (!drag || drag.pointerId !== event.pointerId) return;
        dragRef.current = null;
        releasePointerCapture(triggerRef.current, event.pointerId);
        if (drag.moved) {
            suppressClickRef.current = true;
            setDragging(false);
            savePetAnchor(browserStorage(triggerRef.current), userID, anchorRef.current);
        }
    };

    const onPointerCancel = (event: ReactPointerEvent<HTMLButtonElement>) => {
        const drag = dragRef.current;
        if (!drag || drag.pointerId !== event.pointerId) return;
        dragRef.current = null;
        releasePointerCapture(triggerRef.current, event.pointerId);
        setDragging(false);
        if (drag.moved) savePetAnchor(browserStorage(triggerRef.current), userID, anchorRef.current);
    };

    const onLostPointerCapture = (event: ReactPointerEvent<HTMLButtonElement>) => {
        const drag = dragRef.current;
        if (!drag || drag.pointerId !== event.pointerId) return;
        dragRef.current = null;
        setDragging(false);
        if (drag.moved) savePetAnchor(browserStorage(triggerRef.current), userID, anchorRef.current);
    };

    const onClick = (event?: ReactMouseEvent<HTMLButtonElement>) => {
        const keyboard = event?.detail === 0;
        if (!keyboard && suppressClickRef.current) {
            suppressClickRef.current = false;
            return;
        }
        suppressClickRef.current = false;
        onToggle();
    };

    const onDragStart = (event: ReactDragEvent<HTMLButtonElement>) => {
        // A pet image inside the button must not start a native drag and cancel pointer capture.
        event.preventDefault();
    };

    const onKeyDown = (event: ReactKeyboardEvent<HTMLButtonElement>) => {
        if (event.key === 'Enter' || event.key === ' ') suppressClickRef.current = false;
    };

    const reset = useCallback((position?: PetAnchor) => {
        const drag = dragRef.current;
        if (drag) {
            dragRef.current = null;
            releasePointerCapture(triggerRef.current, drag.pointerId);
            setDragging(false);
        }
        suppressClickRef.current = false;
        const storage = browserStorage(triggerRef.current);
        const next = normalizePetAnchor(position ?? null);
        if (position) savePetAnchor(storage, userID, next);
        else clearPetAnchor(storage, userID);
        anchorRef.current = next;
        setAnchor(next);
    }, [userID]);

    const triggerProps: PetPositionTriggerProps = {
        ref: triggerRef,
        type: 'button',
        'aria-expanded': open,
        style: triggerStyle,
        onClick,
        onDragStart,
        onPointerDown,
        onPointerMove,
        onPointerUp,
        onPointerCancel,
        onLostPointerCapture,
        onKeyDown,
    };
    const panelProps: PetPositionPanelProps = { ref: panelRef, style: panelStyle };

    return { triggerProps, panelProps, dragging, reset };
}
