// Run from web/: node --test tests/safe-triangle.test.cjs
//
// Unit coverage for the pure R6 safe-triangle geometry and the submenu state
// machine (src/lib/safe-triangle.ts, zero imports, no DOM).
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const {
    SUBMENU,
    SUB_IDLE,
    distToRect,
    inSafeZone,
    nextAnchor,
    pointInTriangle,
    stepSubmenu,
} = load('src/lib/safe-triangle.ts');

const PANEL = { left: 200, top: 100, right: 360, bottom: 220 };
const ANCHOR = { x: 150, y: 150 };
const inside = (p) => inSafeZone(p, ANCHOR, PANEL, 'right');

test('constants', () => {
    assert.deepEqual(SUBMENU, { openDelay: 100, stall: 80, grace: 220, buffer: 10, pad: 4 });
    assert.deepEqual(SUB_IDLE, { open: null, cold: null, pending: null, anchor: null });
});

test('pointInTriangle rejects degenerate triangles', () => {
    assert.equal(pointInTriangle({ x: 5, y: 5 }, { x: 0, y: 0 }, { x: 1, y: 1 }, { x: 2, y: 2 }), false);
    assert.equal(pointInTriangle({ x: 1, y: 1 }, { x: 0, y: 0 }, { x: 4, y: 0 }, { x: 0, y: 4 }), true);
});

test('distToRect is zero inside the rect', () => {
    assert.equal(distToRect({ x: 250, y: 150 }, PANEL), 0);
    assert.equal(distToRect({ x: 190, y: 150 }, PANEL), 10);
});

// The 7 verified geometry vectors from §I.8.1 (panel 200..360 × 100..220, anchor 150,150, side right).
test('geometry vectors', () => {
    assert.equal(inside({ x: 170, y: 160 }), true, 'inside the wedge');
    assert.equal(inside({ x: 170, y: 120 }), false, 'drifted above the A→T edge');
    assert.equal(inside({ x: 150, y: 400 }), false, 'far below');
    assert.equal(inside({ x: 145, y: 152 }), true, 'inside the 10px halo');
    assert.equal(inside({ x: 130, y: 150 }), false, 'U-turn past the halo');
    assert.equal(inside({ x: 210, y: 160 }), true, 'over the panel');
    assert.equal(inside({ x: 198, y: 98 }), true, 'inside the 4px panel pad');
});

test('nextAnchor advances only when closer to the panel', () => {
    const far = { x: 100, y: 150 };
    const near = { x: 180, y: 150 };
    assert.deepEqual(nextAnchor(far, ANCHOR, PANEL), ANCHOR);
    assert.deepEqual(nextAnchor(near, ANCHOR, PANEL), near);
    assert.deepEqual(nextAnchor({ x: 200, y: 160 }, near, PANEL), { x: 200, y: 160 });
});

const state = (over) => ({ ...SUB_IDLE, ...over });
const withPanel = (over = {}) => state({ open: 0, anchor: { x: 150, y: 150 }, ...over });
const enter = (index, p, hasSub = true) => ({ type: 'enter', index, hasSub, p, panel: PANEL, side: 'right' });
const move = (p, onOpenTrigger = false) => ({ type: 'move', p, onOpenTrigger, panel: PANEL, side: 'right' });

test('idle + enter(sub) → cold, starts open timer', () => {
    const step = stepSubmenu(SUB_IDLE, enter(0, { x: 150, y: 150 }));
    assert.equal(step.state.cold, 0);
    assert.equal(step.state.open, null);
    assert.deepEqual(step.start, ['open']);
});

test('idle + enter(no sub) → no cold, clears open timer', () => {
    const step = stepSubmenu(SUB_IDLE, enter(3, { x: 150, y: 150 }, false));
    assert.equal(step.state.cold, null);
    assert.deepEqual(step.clear, ['open']);
});

test('timer open → open=cold', () => {
    const step = stepSubmenu(state({ cold: 0 }), { type: 'timer', timer: 'open' });
    assert.equal(step.state.open, 0);
    assert.equal(step.state.cold, null);
    assert.equal(step.state.anchor, null);
});

test('open=0 + enter(1) inside the zone defers to pending + stall, open stays 0', () => {
    const step = stepSubmenu(withPanel(), enter(1, { x: 170, y: 160 }));
    assert.equal(step.state.open, 0);
    assert.deepEqual(step.state.pending, { index: 1, hasSub: true });
    assert.deepEqual(step.start, ['stall']);
});

test('timer stall commits pending', () => {
    const step = stepSubmenu(withPanel({ pending: { index: 1, hasSub: true } }), { type: 'timer', timer: 'stall' });
    assert.equal(step.state.open, 1);
    assert.equal(step.state.pending, null);
    assert.equal(step.state.anchor, null);
});

test('enter(1) outside the zone switches at once, no timer', () => {
    const step = stepSubmenu(withPanel(), enter(1, { x: 150, y: 400 }));
    assert.equal(step.state.open, 1);
    assert.equal(step.start, undefined);
    assert.deepEqual(step.clear, ['stall']);
});

test('pending + move outside the zone commits (U-turn), clears stall', () => {
    const s = withPanel({ pending: { index: 1, hasSub: true } });
    const step = stepSubmenu(s, move({ x: 150, y: 400 }));
    assert.equal(step.state.open, 1);
    assert.equal(step.state.pending, null);
    assert.deepEqual(step.clear, ['stall']);
});

test('pending + move over the panel cancels pending', () => {
    const s = withPanel({ pending: { index: 1, hasSub: true } });
    const step = stepSubmenu(s, move({ x: 210, y: 160 }));
    assert.equal(step.state.pending, null);
    assert.equal(step.state.open, 0);
    assert.deepEqual(step.clear, ['stall']);
});

test('move on the open trigger re-anchors without switching', () => {
    const s = withPanel({ pending: { index: 1, hasSub: true } });
    const step = stepSubmenu(s, move({ x: 150, y: 150 }, true));
    assert.equal(step.state.open, 0);
    assert.deepEqual(step.state.anchor, { x: 150, y: 150 });
});

test('leave starts grace and reenter clears it', () => {
    const left = stepSubmenu(withPanel(), { type: 'leave' });
    assert.deepEqual(left.start, ['grace']);
    assert.deepEqual(left.clear, ['open']);
    assert.equal(left.state.cold, null);
    const back = stepSubmenu(left.state, { type: 'reenter' });
    assert.deepEqual(back.clear, ['grace']);
});

test('timer grace closes the submenu', () => {
    const step = stepSubmenu(withPanel(), { type: 'timer', timer: 'grace' });
    assert.deepEqual(step.state, SUB_IDLE);
    assert.deepEqual(step.clear, ['open', 'stall']);
});

test('keyOpen sets open and clears every timer', () => {
    const step = stepSubmenu(SUB_IDLE, { type: 'keyOpen', index: 2 });
    assert.equal(step.state.open, 2);
    assert.deepEqual(step.clear, ['open', 'stall', 'grace']);
});

test('keyClose returns to idle and clears every timer', () => {
    const step = stepSubmenu(withPanel({ open: 1 }), { type: 'keyClose' });
    assert.deepEqual(step.state, SUB_IDLE);
    assert.deepEqual(step.clear, ['open', 'stall', 'grace']);
});
