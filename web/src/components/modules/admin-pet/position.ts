// Geometry and persistence for the admin pet. Everything here is framework-free so the
// placement rules can be checked without a browser; the hook supplies measurements.

export interface Size {
    width: number;
    height: number;
}

export interface Rect {
    left: number;
    top: number;
    width: number;
    height: number;
}

export interface Insets {
    top: number;
    right: number;
    bottom: number;
    left: number;
}

export interface PetAnchor {
    x: number;
    y: number;
}

export interface TriggerPlacement {
    left: number;
    top: number;
    width: number;
    height: number;
}

export interface PanelPlacement {
    placement: 'above' | 'below';
    left: number;
    width: number;
    maxHeight: number;
    /** Layout-viewport `top` for the below placement; null when anchored by `bottom`. */
    top: number | null;
    /** Layout-viewport `bottom` distance for the above placement; null when anchored by `top`. */
    bottom: number | null;
}

export interface PetEnvironment {
    layout: Size;
    visible: Rect;
    usable: Rect;
    insets: Insets;
    dock: Rect | null;
}

export const TRIGGER_SIZE: { desktop: Size; mobile: Size } = {
    desktop: { width: 72, height: 64 },
    mobile: { width: 64, height: 56 },
};

export const PANEL_IDEAL_WIDTH = 360;
export const PANEL_MAX_HEIGHT = 540;
export const PANEL_GAP = 8;
export const EDGE_MARGIN = 8;
export const DOCK_GAP = 8;
export const DRAG_THRESHOLD = 5;
export const DEFAULT_PET_ANCHOR: PetAnchor = { x: 1, y: 1 };
export const PET_POSITION_STORAGE_PREFIX = 'moxia.admin-pet.position.v1.';

const SAFE_AREA_PROBE_STYLE = [
    'position:fixed',
    'left:0',
    'top:0',
    'width:0',
    'height:0',
    'visibility:hidden',
    'pointer-events:none',
    'padding-top:env(safe-area-inset-top,0px)',
    'padding-right:env(safe-area-inset-right,0px)',
    'padding-bottom:env(safe-area-inset-bottom,0px)',
    'padding-left:env(safe-area-inset-left,0px)',
].join(';');

function finiteNumber(value: unknown, fallback: number): number {
    return typeof value === 'number' && Number.isFinite(value) ? value : fallback;
}

export function clampNumber(value: number, min: number, max: number): number {
    if (!Number.isFinite(value) || max < min) return min;
    return Math.min(Math.max(value, min), max);
}

export function triggerSizeFor(mobile: boolean): Size {
    return mobile ? TRIGGER_SIZE.mobile : TRIGGER_SIZE.desktop;
}

export function normalizePetAnchor(anchor?: Partial<PetAnchor> | null): PetAnchor {
    return {
        x: clampNumber(finiteNumber(anchor?.x, DEFAULT_PET_ANCHOR.x), 0, 1),
        y: clampNumber(finiteNumber(anchor?.y, DEFAULT_PET_ANCHOR.y), 0, 1),
    };
}

export function fitTriggerSize(usable: Rect, size: Size): Size {
    const usableWidth = Math.max(0, finiteNumber(usable.width, 0));
    const usableHeight = Math.max(0, finiteNumber(usable.height, 0));
    return {
        width: Math.max(0, Math.min(finiteNumber(size.width, 0), usableWidth)),
        height: Math.max(0, Math.min(finiteNumber(size.height, 0), usableHeight)),
    };
}

/**
 * Convert the raw viewport, visual viewport, safe-area insets and mobile dock into the
 * rectangle the pet and panel are allowed to occupy. Inset margins never go below
 * EDGE_MARGIN, and the dock is subtracted from the bottom edge when it is visible.
 */
export function computeUsableRect(input: {
    layout: Size;
    visible?: Rect | null;
    insets?: Partial<Insets> | null;
    dock?: Rect | null;
    margin?: number;
}): Rect {
    const layoutWidth = Math.max(0, finiteNumber(input.layout?.width, 0));
    const layoutHeight = Math.max(0, finiteNumber(input.layout?.height, 0));
    const raw = input.visible;
    const visibleLeft = clampNumber(finiteNumber(raw?.left, 0), 0, layoutWidth);
    const visibleTop = clampNumber(finiteNumber(raw?.top, 0), 0, layoutHeight);
    const visibleWidth = Math.max(0, finiteNumber(raw?.width, layoutWidth));
    const visibleHeight = Math.max(0, finiteNumber(raw?.height, layoutHeight));
    const visibleRight = clampNumber(visibleLeft + visibleWidth, visibleLeft, layoutWidth);
    const visibleBottom = clampNumber(visibleTop + visibleHeight, visibleTop, layoutHeight);

    const margin = Math.max(0, finiteNumber(input.margin, EDGE_MARGIN));
    const insets: Partial<Insets> = input.insets ?? {};
    const left = visibleLeft + Math.max(margin, finiteNumber(insets.left, 0));
    const top = visibleTop + Math.max(margin, finiteNumber(insets.top, 0));
    let right = visibleRight - Math.max(margin, finiteNumber(insets.right, 0));
    let bottom = visibleBottom - Math.max(margin, finiteNumber(insets.bottom, 0));

    const dock = input.dock;
    if (dock && finiteNumber(dock.width, 0) > 0 && finiteNumber(dock.height, 0) > 0) {
        const dockTop = finiteNumber(dock.top, 0);
        if (dockTop < bottom) bottom = dockTop - DOCK_GAP;
    }

    if (right < left) right = left;
    if (bottom < top) bottom = top;
    return {
        left,
        top,
        width: Math.max(0, right - left),
        height: Math.max(0, bottom - top),
    };
}

/** Anchor is a fraction (0..1) of the available travel inside the usable rectangle. */
export function placeTrigger(input: {
    usable: Rect;
    size: Size;
    anchor?: Partial<PetAnchor> | null;
}): TriggerPlacement {
    const usableLeft = finiteNumber(input.usable.left, 0);
    const usableTop = finiteNumber(input.usable.top, 0);
    const usableWidth = Math.max(0, finiteNumber(input.usable.width, 0));
    const usableHeight = Math.max(0, finiteNumber(input.usable.height, 0));
    const anchor = normalizePetAnchor(input.anchor);
    const { width, height } = fitTriggerSize(input.usable, input.size);
    const travelX = Math.max(0, usableWidth - width);
    const travelY = Math.max(0, usableHeight - height);
    const left = clampNumber(Math.round(usableLeft + anchor.x * travelX), usableLeft, usableLeft + travelX);
    const top = clampNumber(Math.round(usableTop + anchor.y * travelY), usableTop, usableTop + travelY);
    return { left, top, width, height };
}

export function anchorFromTrigger(input: {
    usable: Rect;
    size: Size;
    left: number;
    top: number;
}): PetAnchor {
    const usableLeft = finiteNumber(input.usable.left, 0);
    const usableTop = finiteNumber(input.usable.top, 0);
    const usableWidth = Math.max(0, finiteNumber(input.usable.width, 0));
    const usableHeight = Math.max(0, finiteNumber(input.usable.height, 0));
    const { width, height } = fitTriggerSize(input.usable, input.size);
    const travelX = Math.max(0, usableWidth - width);
    const travelY = Math.max(0, usableHeight - height);
    return {
        x: travelX > 0 ? clampNumber((finiteNumber(input.left, usableLeft) - usableLeft) / travelX, 0, 1) : DEFAULT_PET_ANCHOR.x,
        y: travelY > 0 ? clampNumber((finiteNumber(input.top, usableTop) - usableTop) / travelY, 0, 1) : DEFAULT_PET_ANCHOR.y,
    };
}

/**
 * The panel prefers above the trigger when the desired height fits there, otherwise below.
 * When neither side fits, the roomier side wins (ties go below). The chosen side's
 * maxHeight is capped by the free space on that side, so the panel can never cover the
 * trigger, even in an extremely short visual viewport.
 */
export function placePanel(input: {
    usable: Rect;
    trigger: TriggerPlacement;
    layoutHeight: number;
    desiredHeight?: number;
}): PanelPlacement {
    const usableLeft = finiteNumber(input.usable.left, 0);
    const usableTop = finiteNumber(input.usable.top, 0);
    const usableWidth = Math.max(0, finiteNumber(input.usable.width, 0));
    const usableHeight = Math.max(0, finiteNumber(input.usable.height, 0));
    const usableRight = usableLeft + usableWidth;
    const usableBottom = usableTop + usableHeight;
    const triggerLeft = finiteNumber(input.trigger.left, usableLeft);
    const triggerTop = finiteNumber(input.trigger.top, usableTop);
    const triggerWidth = Math.max(0, finiteNumber(input.trigger.width, 0));
    const triggerHeight = Math.max(0, finiteNumber(input.trigger.height, 0));
    const layoutHeight = Math.max(0, finiteNumber(input.layoutHeight, 0));

    const width = Math.min(PANEL_IDEAL_WIDTH, usableWidth);
    const center = triggerLeft + triggerWidth / 2;
    const maxLeft = Math.max(usableLeft, usableRight - width);
    const left = clampNumber(Math.round(center - width / 2), usableLeft, maxLeft);

    const desiredInput = finiteNumber(input.desiredHeight, PANEL_MAX_HEIGHT);
    const desiredHeight = desiredInput > 0 ? Math.min(PANEL_MAX_HEIGHT, desiredInput) : PANEL_MAX_HEIGHT;

    const rawAboveBottom = triggerTop - PANEL_GAP;
    const availableAbove = Math.max(0, rawAboveBottom - usableTop);
    const rawBelowTop = triggerTop + triggerHeight + PANEL_GAP;
    const availableBelow = Math.max(0, usableBottom - rawBelowTop);

    let placement: 'above' | 'below';
    if (availableAbove >= desiredHeight) placement = 'above';
    else if (availableBelow >= desiredHeight) placement = 'below';
    else placement = availableBelow >= availableAbove ? 'below' : 'above';

    if (placement === 'above') {
        const panelBottomY = Math.max(usableTop, Math.min(rawAboveBottom, usableBottom));
        const bottom = Math.max(0, Math.ceil(layoutHeight - panelBottomY));
        const bottomEdge = layoutHeight - bottom;
        const maxHeight = Math.max(0, Math.min(PANEL_MAX_HEIGHT, Math.floor(bottomEdge - usableTop)));
        return { placement, left, width, maxHeight, top: null, bottom };
    }

    const panelTopY = Math.max(usableTop, Math.min(rawBelowTop, usableBottom));
    const top = Math.max(usableTop, Math.min(Math.ceil(panelTopY), usableBottom));
    const maxHeight = Math.max(0, Math.min(PANEL_MAX_HEIGHT, Math.floor(usableBottom - top)));
    return { placement, left, width, maxHeight, top, bottom: null };
}

export function readSafeAreaInsets(doc: Document | null | undefined): Insets {
    const zero: Insets = { top: 0, right: 0, bottom: 0, left: 0 };
    const view = doc?.defaultView;
    if (!doc || !view || typeof view.getComputedStyle !== 'function' || typeof doc.createElement !== 'function' || !doc.body) {
        return zero;
    }
    let probe: HTMLElement | null = null;
    try {
        probe = doc.createElement('div');
        if (typeof probe.setAttribute === 'function') probe.setAttribute('aria-hidden', 'true');
        probe.style.cssText = SAFE_AREA_PROBE_STYLE;
        doc.body.appendChild(probe);
        const computed = view.getComputedStyle(probe);
        const px = (value: string | undefined) => {
            const parsed = Number.parseFloat(value ?? '');
            return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
        };
        return {
            top: px(computed.paddingTop),
            right: px(computed.paddingRight),
            bottom: px(computed.paddingBottom),
            left: px(computed.paddingLeft),
        };
    } catch {
        return zero;
    } finally {
        try {
            probe?.remove();
        } catch {
            // Ignore teardown failures on detached or synthetic documents.
        }
    }
}

export function measurePetEnvironment(
    doc: Document | null | undefined,
    view: Window | null | undefined,
): PetEnvironment {
    const docWidth = finiteNumber(doc?.documentElement?.clientWidth, 0);
    const docHeight = finiteNumber(doc?.documentElement?.clientHeight, 0);
    const width = Math.max(0, finiteNumber(view?.innerWidth, docWidth));
    const height = Math.max(0, finiteNumber(view?.innerHeight, docHeight));
    const layout = { width, height };
    const visual = view?.visualViewport;
    const visible: Rect = visual && Number.isFinite(visual.width) && Number.isFinite(visual.height)
        ? {
            left: Math.max(0, finiteNumber(visual.offsetLeft, 0)),
            top: Math.max(0, finiteNumber(visual.offsetTop, 0)),
            width: Math.max(0, visual.width),
            height: Math.max(0, visual.height),
        }
        : { left: 0, top: 0, width, height };

    let dock: Rect | null = null;
    try {
        const node = doc?.querySelector?.('[data-mobile-dock]') as HTMLElement | null | undefined;
        const rect = node?.getBoundingClientRect?.();
        if (rect && Number.isFinite(rect.width) && Number.isFinite(rect.height) && rect.width > 0 && rect.height > 0) {
            dock = {
                left: finiteNumber(rect.left, 0),
                top: finiteNumber(rect.top, 0),
                width: rect.width,
                height: rect.height,
            };
        }
    } catch {
        dock = null;
    }

    const insets = readSafeAreaInsets(doc);
    const usable = computeUsableRect({ layout, visible, insets, dock });
    return { layout, visible, usable, insets, dock };
}

export function petPositionStorageKey(userID: number): string {
    return `${PET_POSITION_STORAGE_PREFIX}${Number.isFinite(userID) ? userID : 'unknown'}`;
}

export function sanitizePetAnchor(value: unknown): PetAnchor | null {
    if (!value || typeof value !== 'object') return null;
    const record = value as { x?: unknown; y?: unknown };
    if (typeof record.x !== 'number' || typeof record.y !== 'number') return null;
    if (!Number.isFinite(record.x) || !Number.isFinite(record.y)) return null;
    return { x: clampNumber(record.x, 0, 1), y: clampNumber(record.y, 0, 1) };
}

export function loadPetAnchor(storage: Storage | null | undefined, userID: number): PetAnchor | null {
    if (!storage) return null;
    try {
        const raw = storage.getItem(petPositionStorageKey(userID));
        if (!raw) return null;
        return sanitizePetAnchor(JSON.parse(raw) as unknown);
    } catch {
        return null;
    }
}

export function savePetAnchor(
    storage: Storage | null | undefined,
    userID: number,
    anchor: Partial<PetAnchor> | null | undefined,
): void {
    if (!storage) return;
    try {
        storage.setItem(petPositionStorageKey(userID), JSON.stringify(normalizePetAnchor(anchor)));
    } catch {
        // Private mode, disabled storage or quota errors must never break dragging.
    }
}

export function clearPetAnchor(storage: Storage | null | undefined, userID: number): void {
    if (!storage) return;
    try {
        storage.removeItem(petPositionStorageKey(userID));
    } catch {
        // Ignore storage failures; the in-memory position still resets.
    }
}
