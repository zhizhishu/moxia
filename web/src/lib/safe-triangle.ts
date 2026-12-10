// web/src/lib/safe-triangle.ts — pure, zero imports, node:test-able
export type Pt = { x: number; y: number };
export type Side = 'right' | 'left';
export type Rect = { left: number; top: number; right: number; bottom: number };
export const SUBMENU = { openDelay: 100, stall: 80, grace: 220, buffer: 10, pad: 4 } as const;

const cross = (a: Pt, b: Pt, p: Pt) => (b.x - a.x) * (p.y - a.y) - (b.y - a.y) * (p.x - a.x);
export function pointInTriangle(p: Pt, a: Pt, b: Pt, c: Pt): boolean {
    if (Math.abs(cross(a, b, c)) < 1) return false;                 // degenerate
    const d1 = cross(a, b, p), d2 = cross(b, c, p), d3 = cross(c, a, p);
    return !((d1 < 0 || d2 < 0 || d3 < 0) && (d1 > 0 || d2 > 0 || d3 > 0));
}
export const distToRect = (p: Pt, r: Rect) =>
    Math.hypot(Math.max(r.left - p.x, 0, p.x - r.right), Math.max(r.top - p.y, 0, p.y - r.bottom));

/** R6 literal: triangle = exit ANCHOR (cursor sample) + submenu near-edge TOP + BOTTOM endpoints (inflated by buffer).
 *  The apex is the anchor, NOT the current point (an apex at the tested point is always "inside"). */
export function inSafeZone(p: Pt, anchor: Pt, panel: Rect, side: Side, k = SUBMENU): boolean {
    if (distToRect(p, panel) <= k.pad) return true;                           // over the (padded) panel
    if (Math.hypot(p.x - anchor.x, p.y - anchor.y) <= k.buffer) return true;   // 10px pointer halo
    const x = side === 'right' ? panel.left : panel.right;
    return pointInTriangle(p, anchor, { x, y: panel.top - k.buffer }, { x, y: panel.bottom + k.buffer });
}
/** One-way anchor: advance only when the pointer got closer to the panel. */
export const nextAnchor = (p: Pt, anchor: Pt, panel: Rect) =>
    distToRect(p, panel) <= distToRect(anchor, panel) ? p : anchor;

export type Pending = { index: number; hasSub: boolean } | null;
export type SubState = { open: number | null; cold: number | null; pending: Pending; anchor: Pt | null };
export const SUB_IDLE: SubState = { open: null, cold: null, pending: null, anchor: null };
export type SubTimer = 'open' | 'stall' | 'grace';
export type SubEvent =
    | { type: 'enter'; index: number; hasSub: boolean; p: Pt; panel: Rect | null; side: Side }
    | { type: 'move'; p: Pt; onOpenTrigger: boolean; panel: Rect | null; side: Side }
    | { type: 'timer'; timer: SubTimer }
    | { type: 'leave' } | { type: 'reenter' }
    | { type: 'keyOpen'; index: number } | { type: 'keyClose' };
export type SubStep = { state: SubState; start?: SubTimer[]; clear?: SubTimer[] }; // start = (re)start that timer
const commit = (s: SubState, p: NonNullable<Pending>): SubState => ({ ...s, open: p.hasSub ? p.index : null, pending: null, anchor: null });

export function stepSubmenu(s: SubState, e: SubEvent): SubStep {
    switch (e.type) {
        case 'enter':
            if (s.open === null) return e.hasSub ? { state: { ...s, cold: e.index }, start: ['open'] } : { state: { ...s, cold: null }, clear: ['open'] };
            if (s.open === e.index) return { state: { ...s, pending: null }, clear: ['stall'] };
            if (s.anchor && e.panel && inSafeZone(e.p, s.anchor, e.panel, e.side))
                return { state: { ...s, pending: { index: e.index, hasSub: e.hasSub } }, start: ['stall'] };   // defer (R6)
            return { state: commit(s, { index: e.index, hasSub: e.hasSub }), clear: ['stall'] };           // warm switch, 0ms
        case 'move':
            if (s.open === null) return { state: s };
            if (e.onOpenTrigger || !s.anchor || !e.panel) return { state: { ...s, anchor: e.p } };
            if (distToRect(e.p, e.panel) <= SUBMENU.pad) return { state: { ...s, pending: null, anchor: e.p }, clear: ['stall'] }; // reached panel
            if (inSafeZone(e.p, s.anchor, e.panel, e.side))
                return { state: { ...s, anchor: nextAnchor(e.p, s.anchor, e.panel) }, start: s.pending ? ['stall'] : [] };       // moving: reset stall
            return s.pending ? { state: commit(s, s.pending), clear: ['stall'] } : { state: { ...s, anchor: e.p } };          // U-turn: 0ms
        case 'timer':
            if (e.timer === 'open') return s.cold === null ? { state: s } : { state: { ...s, open: s.cold, cold: null, anchor: null } };
            if (e.timer === 'stall') return s.pending ? { state: commit(s, s.pending) } : { state: s };
            return { state: SUB_IDLE, clear: ['open', 'stall'] };                                            // grace elapsed: close submenu
        case 'leave': return { state: { ...s, cold: null }, start: ['grace'], clear: ['open'] };
        case 'reenter': return { state: s, clear: ['grace'] };
        case 'keyOpen': return { state: { ...SUB_IDLE, open: e.index }, clear: ['open', 'stall', 'grace'] };
        case 'keyClose': return { state: SUB_IDLE, clear: ['open', 'stall', 'grace'] };
    }
}
