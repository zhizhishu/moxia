'use strict';
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');
const position = () => load('src/components/modules/admin-pet/position.ts');
const HOOK = 'src/components/modules/admin-pet/use-pet-position.ts';
const ORIGINAL_WINDOW = Object.getOwnPropertyDescriptor(globalThis, 'window');
const ORIGINAL_DOCUMENT = Object.getOwnPropertyDescriptor(globalThis, 'document');

function createHookRuntime() {
    const slots = [];
    let cursor = 0;
    let dirty = false;
    const changed = (slot, deps) => !slot.deps || !deps || deps.length !== slot.deps.length
        || deps.some((value, index) => !Object.is(value, slot.deps[index]));
    const react = {
        useState(initial) {
            const index = cursor++;
            if (!(index in slots)) slots[index] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[index];
            return [slot.value, (next) => {
                const value = typeof next === 'function' ? next(slot.value) : next;
                if (!Object.is(value, slot.value)) {
                    slot.value = value;
                    dirty = true;
                }
            }];
        },
        useRef(initial) {
            const index = cursor++;
            if (!(index in slots)) slots[index] = { current: initial };
            return slots[index];
        },
        useCallback(fn, deps) {
            const index = cursor++;
            const slot = slots[index] || (slots[index] = { deps: null, value: fn });
            if (changed(slot, deps)) {
                slot.deps = deps;
                slot.value = fn;
            }
            return slot.value;
        },
        useEffect(fn, deps) {
            const index = cursor++;
            const slot = slots[index] || (slots[index] = { deps: null, fn: null, cleanup: null, dirty: true });
            if (changed(slot, deps)) {
                slot.deps = deps;
                slot.fn = fn;
                slot.dirty = true;
            }
        },
    };
    const render = (component) => {
        cursor = 0;
        return component();
    };
    const run = (component, setup) => {
        dirty = false;
        let out = render(component);
        for (let round = 0; round < 40; round++) {
            if (dirty) {
                dirty = false;
                out = render(component);
            }
            setup?.(out);
            for (const slot of slots) {
                if (!slot?.dirty) continue;
                slot.dirty = false;
                if (typeof slot.cleanup === 'function') {
                    const cleanup = slot.cleanup;
                    slot.cleanup = null;
                    cleanup();
                }
                const cleanup = slot.fn();
                slot.cleanup = typeof cleanup === 'function' ? cleanup : null;
            }
            if (!dirty) return out;
        }
        throw new Error('hook runtime did not settle');
    };
    return {
        react,
        run,
        unmount() {
            for (const slot of slots) {
                if (typeof slot?.cleanup === 'function') {
                    const cleanup = slot.cleanup;
                    slot.cleanup = null;
                    cleanup();
                }
            }
        },
    };
}

function makeEnv(options = {}) {
    const width = options.width ?? 1440;
    const height = options.height ?? 900;
    const view = new EventTarget();
    view.innerWidth = width;
    view.innerHeight = height;
    const visual = Object.assign(new EventTarget(), {
        width: options.visualWidth ?? width,
        height: options.visualHeight ?? height,
        offsetLeft: options.visualLeft ?? 0,
        offsetTop: options.visualTop ?? 0,
    });
    view.visualViewport = visual;
    const frames = new Map();
    let nextFrame = 1;
    view.requestAnimationFrame = (fn) => {
        const id = nextFrame++;
        frames.set(id, fn);
        return id;
    };
    view.cancelAnimationFrame = (id) => frames.delete(id);
    const runFrames = () => {
        const pending = [...frames.values()];
        frames.clear();
        pending.forEach((fn) => fn());
    };
    const store = options.storage ?? new Map();
    if (options.throwingStorage) {
        Object.defineProperty(view, 'localStorage', { configurable: true, get() { throw new Error('denied'); } });
    } else {
        view.localStorage = options.localStorage ?? {
            getItem: (key) => (store.has(key) ? store.get(key) : null),
            setItem: (key, value) => store.set(key, String(value)),
            removeItem: (key) => store.delete(key),
        };
    }
    const insets = { top: 0, right: 0, bottom: 0, left: 0, ...(options.insets ?? {}) };
    view.getComputedStyle = () => ({
        paddingTop: `${insets.top}px`, paddingRight: `${insets.right}px`,
        paddingBottom: `${insets.bottom}px`, paddingLeft: `${insets.left}px`,
    });
    const dock = options.dock ? { ...options.dock } : null;
    const dockEl = dock && {
        getBoundingClientRect: () => ({
            left: 0, top: dock.top, width: dock.width ?? width, height: dock.height, bottom: dock.top + dock.height,
        }),
    };
    const doc = {
        defaultView: view,
        documentElement: { clientWidth: width, clientHeight: height },
        querySelector: (selector) => (selector === '[data-mobile-dock]' ? dockEl : null),
        createElement: () => ({ style: {}, setAttribute() {}, remove() {} }),
        body: { appendChild() {} },
    };
    const captured = new Set();
    const released = [];
    const triggerEl = {
        ownerDocument: doc,
        setPointerCapture: (id) => captured.add(id),
        releasePointerCapture: (id) => { captured.delete(id); released.push(id); },
        hasPointerCapture: (id) => captured.has(id),
    };
    Object.defineProperty(globalThis, 'window', { value: view, configurable: true, writable: true });
    Object.defineProperty(globalThis, 'document', { value: doc, configurable: true, writable: true });
    const restore = () => {
        if (ORIGINAL_WINDOW) Object.defineProperty(globalThis, 'window', ORIGINAL_WINDOW);
        else delete globalThis.window;
        if (ORIGINAL_DOCUMENT) Object.defineProperty(globalThis, 'document', ORIGINAL_DOCUMENT);
        else delete globalThis.document;
    };
    return { view, doc, visual, dock, store, triggerEl, captured, released, frames, runFrames, restore };
}

function mountPet(t, options = {}) {
    const env = makeEnv(options);
    t.after(env.restore);
    const runtime = createHookRuntime();
    let mobile = options.mobile ?? false;
    const { usePetPosition } = load(HOOK, {
        react: runtime.react,
        '@/hooks/useIsMobile': { useIsMobile: () => mobile },
    });
    let toggles = 0;
    let props = { userID: options.userID ?? 7, open: options.open ?? false, onToggle: () => { toggles += 1; } };
    const panelEl = { getBoundingClientRect: () => ({ height: options.panelHeight ?? 0 }) };
    const component = () => usePetPosition(props);
    const setup = (out) => {
        if (!out.triggerProps.ref.current) out.triggerProps.ref.current = env.triggerEl;
        out.panelProps.ref.current = props.open ? panelEl : null;
    };
    let out = runtime.run(component, setup);
    const rerender = () => {
        out = runtime.run(component, setup);
    };
    return {
        env,
        get out() { return out; },
        get toggles() { return toggles; },
        update: rerender,
        setProps(next) {
            props = { ...props, ...next };
            rerender();
        },
        resize(patch) {
            if (patch.width !== undefined) {
                env.view.innerWidth = patch.width;
                env.doc.documentElement.clientWidth = patch.width;
                env.visual.width = patch.width;
            }
            if (patch.height !== undefined) {
                env.view.innerHeight = patch.height;
                env.doc.documentElement.clientHeight = patch.height;
                env.visual.height = patch.height;
            }
            env.view.dispatchEvent(new Event('resize'));
            env.runFrames();
            rerender();
        },
        visual(patch) {
            Object.assign(env.visual, patch);
            env.visual.dispatchEvent(new Event('resize'));
            env.runFrames();
            rerender();
        },
        scroll() { env.view.dispatchEvent(new Event('scroll')); env.runFrames(); rerender(); },
        unmount() { runtime.unmount(); },
    };
}

function pointer(h, overrides = {}) {
    return {
        pointerId: 1, pointerType: 'mouse', button: 0, isPrimary: true,
        clientX: 0, clientY: 0, currentTarget: h.env.triggerEl, ...overrides,
    };
}

function drag(h, from, to, pointerId = 1) {
    const start = pointer(h, { pointerId, clientX: from.x, clientY: from.y });
    const end = pointer(h, { pointerId, clientX: to.x, clientY: to.y });
    h.out.triggerProps.onPointerDown(start);
    h.out.triggerProps.onPointerMove(end);
    h.update();
    h.out.triggerProps.onPointerUp(end);
    h.update();
}

test('geometry: trigger clamps out-of-range anchors and tiny viewports', () => {
    const { computeUsableRect, placeTrigger, triggerSizeFor } = position();
    const usable = computeUsableRect({ layout: { width: 1440, height: 900 } });
    assert.deepEqual(usable, { left: 8, top: 8, width: 1424, height: 884 });
    const size = triggerSizeFor(false);
    assert.deepEqual(placeTrigger({ usable, size, anchor: { x: 1, y: 1 } }), { left: 1360, top: 828, width: 72, height: 64 });
    assert.deepEqual(placeTrigger({ usable, size, anchor: { x: -5, y: -5 } }), { left: 8, top: 8, width: 72, height: 64 });
    assert.deepEqual(placeTrigger({ usable, size, anchor: { x: 9, y: -4 } }), { left: 1360, top: 8, width: 72, height: 64 });
    const tiny = computeUsableRect({ layout: { width: 40, height: 40 } });
    const fitted = placeTrigger({ usable: tiny, size: triggerSizeFor(true), anchor: { x: 1, y: 1 } });
    assert.deepEqual([fitted.width, fitted.height, fitted.left, fitted.top], [24, 24, 8, 8]);
});

test('geometry: usable rect avoids safe area, dock and keyboard visual viewport', () => {
    const { computeUsableRect } = position();
    const landscape = computeUsableRect({
        layout: { width: 844, height: 390 },
        visible: { left: 0, top: 0, width: 844, height: 390 },
        insets: { top: 0, right: 44, bottom: 21, left: 44 },
        dock: { left: 0, top: 320, width: 844, height: 70 },
    });
    assert.deepEqual(landscape, { left: 44, top: 8, width: 756, height: 304 });
    const hiddenDock = computeUsableRect({
        layout: { width: 844, height: 390 },
        insets: { bottom: 21 },
        dock: { left: 0, top: 390, width: 0, height: 0 },
    });
    assert.equal(hiddenDock.height, 361);
    const keyboard = computeUsableRect({
        layout: { width: 390, height: 844 },
        visible: { left: 0, top: 120, width: 390, height: 400 },
        dock: { left: 0, top: 788, width: 390, height: 56 },
    });
    assert.deepEqual(keyboard, { left: 8, top: 128, width: 374, height: 384 });
});

test('geometry: panel prefers above, falls below when needed, never overlaps trigger', () => {
    const { computeUsableRect, placeTrigger, placePanel, triggerSizeFor, PANEL_GAP } = position();
    const usable = computeUsableRect({ layout: { width: 1440, height: 900 } });
    const size = triggerSizeFor(false);
    const bottomTrigger = placeTrigger({ usable, size, anchor: { x: 1, y: 1 } });
    const above = placePanel({ usable, trigger: bottomTrigger, layoutHeight: 900 });
    assert.equal(above.placement, 'above');
    assert.equal(above.top, null);
    assert.equal(above.bottom, 900 - (bottomTrigger.top - PANEL_GAP));
    assert.equal(above.maxHeight, 540);
    assert.equal(above.left, 1072);
    assert.ok(900 - above.bottom <= bottomTrigger.top - PANEL_GAP);
    const topTrigger = placeTrigger({ usable, size, anchor: { x: 0, y: 0 } });
    const below = placePanel({ usable, trigger: topTrigger, layoutHeight: 900 });
    assert.equal(below.placement, 'below');
    assert.equal(below.bottom, null);
    assert.equal(below.top, topTrigger.top + topTrigger.height + PANEL_GAP);
    assert.equal(below.maxHeight, 540);
    const middle = placeTrigger({ usable, size, anchor: { x: 0.5, y: 0.5 } });
    const tied = placePanel({ usable, trigger: middle, layoutHeight: 900 });
    assert.equal(tied.placement, 'below');
    assert.equal(tied.top, middle.top + middle.height + PANEL_GAP);
    assert.ok(tied.top + tied.maxHeight <= usable.top + usable.height);
    const low = placeTrigger({ usable, size, anchor: { x: 0.5, y: 0.62 } });
    const aboveRoomier = placePanel({ usable, trigger: low, layoutHeight: 900 });
    assert.equal(aboveRoomier.placement, 'above');
    assert.ok(900 - aboveRoomier.bottom <= low.top - PANEL_GAP);
    assert.ok(900 - aboveRoomier.bottom - aboveRoomier.maxHeight >= usable.top);
});

test('geometry: narrow screens shrink the panel width instead of overflowing', () => {
    const { computeUsableRect, placeTrigger, placePanel, triggerSizeFor } = position();
    const usable = computeUsableRect({ layout: { width: 320, height: 640 }, insets: { left: 20, right: 20 } });
    assert.deepEqual(usable, { left: 20, top: 8, width: 280, height: 624 });
    const trigger = placeTrigger({ usable, size: triggerSizeFor(true), anchor: { x: 1, y: 1 } });
    const panel = placePanel({ usable, trigger, layoutHeight: 640 });
    assert.deepEqual([panel.width, panel.left, trigger.width, trigger.left], [280, 20, 64, 236]);
    assert.ok(panel.left + panel.width <= usable.left + usable.width);
    assert.ok(trigger.left + trigger.width <= usable.left + usable.width);
});

test('hook: defaults to bottom-right fixed trigger and mobile dock-safe sizing', (t) => {
    const desktop = mountPet(t, { width: 1440, height: 900, userID: 7 });
    assert.equal(desktop.out.triggerProps.type, 'button');
    assert.equal(desktop.out.triggerProps['aria-expanded'], false);
    assert.equal(desktop.out.triggerProps.style.position, 'fixed');
    assert.deepEqual([desktop.out.triggerProps.style.width, desktop.out.triggerProps.style.height], [72, 64]);
    assert.deepEqual([desktop.out.triggerProps.style.left, desktop.out.triggerProps.style.top], [1360, 828]);
    assert.equal(desktop.out.triggerProps.style.touchAction, 'none');
    assert.equal(desktop.out.triggerProps.style.userSelect, 'none');
    assert.equal(desktop.out.panelProps.style.position, 'fixed'); assert.equal(desktop.out.panelProps.style.touchAction, undefined);
    assert.equal(desktop.out.panelProps.style.width, 360);
    assert.equal(desktop.out.dragging, false);
    assert.equal(typeof desktop.out.reset, 'function');
    const mobile = mountPet(t, {
        width: 390, height: 844, mobile: true, userID: 7,
        dock: { top: 788, height: 56 }, insets: { bottom: 34 },
    });
    assert.deepEqual([mobile.out.triggerProps.style.width, mobile.out.triggerProps.style.height], [64, 56]);
    assert.deepEqual([mobile.out.triggerProps.style.left, mobile.out.triggerProps.style.top], [318, 724]);
    mobile.setProps({ open: true });
    assert.equal(mobile.out.panelProps.style.width, 360);
    assert.ok(mobile.out.panelProps.style.left >= 8);
    assert.ok(mobile.out.panelProps.style.left + mobile.out.panelProps.style.width <= 382);
    assert.equal(mobile.out.panelProps.style.top, 'auto');
    assert.equal(mobile.out.panelProps.style.bottom, 844 - (724 - 8));
});

test('hook: narrow viewport keeps trigger and panel inside the safe area', (t) => {
    const h = mountPet(t, {
        width: 320, height: 640, mobile: true, userID: 7, open: true,
        insets: { left: 20, right: 20 },
    });
    assert.equal(h.out.triggerProps.style.width, 64);
    assert.equal(h.out.triggerProps.style.left, 236);
    assert.equal(h.out.panelProps.style.width, 280);
    assert.equal(h.out.panelProps.style.left, 20);
    assert.ok(h.out.panelProps.style.left + h.out.panelProps.style.width <= 300);
});

test('hook: visualViewport keyboard and extreme short windows never cover trigger', (t) => {
    const h = mountPet(t, {
        width: 390, height: 844, mobile: true, userID: 7, open: true,
        dock: { top: 788, height: 56 },
    });
    h.visual({ height: 400, offsetTop: 120 });
    assert.equal(h.out.triggerProps.style.top, 456);
    assert.equal(h.out.panelProps.style.top, 'auto');
    assert.equal(h.out.panelProps.style.bottom, 844 - (456 - 8));
    assert.equal(h.out.panelProps.style.maxHeight, 320);
    h.visual({ height: 120, offsetTop: 400 });
    assert.equal(h.out.triggerProps.style.top, 456);
    assert.equal(h.out.panelProps.style.maxHeight, 40);
    const panelBottom = 844 - h.out.panelProps.style.bottom;
    assert.ok(panelBottom <= 456 - 8, 'panel stops before the trigger');
});

test('hook: follows resize and scroll, and cleans up listeners on unmount', (t) => {
    const desktop = mountPet(t, { width: 1440, height: 900, userID: 7, open: true });
    desktop.resize({ width: 1200, height: 800 });
    assert.deepEqual([desktop.out.triggerProps.style.left, desktop.out.triggerProps.style.top], [1120, 728]);
    assert.equal(desktop.out.panelProps.style.left, 832);
    const mobile = mountPet(t, {
        width: 390, height: 844, mobile: true, userID: 7, open: true,
        dock: { top: 788, height: 56 },
    });
    mobile.env.dock.top = 740;
    mobile.scroll();
    assert.equal(mobile.out.triggerProps.style.top, 676);
    mobile.env.view.dispatchEvent(new Event('resize'));
    assert.equal(mobile.env.frames.size, 1);
    mobile.unmount();
    assert.equal(mobile.env.frames.size, 0, 'unmount cancels the pending frame');
    mobile.env.view.dispatchEvent(new Event('resize'));
    mobile.env.visual.dispatchEvent(new Event('scroll'));
    assert.equal(mobile.env.frames.size, 0, 'listeners are removed on unmount');
});

test('hook: drag uses pointer capture and threshold, suppresses click, saves per admin', (t) => {
    const h = mountPet(t, { width: 1440, height: 900, userID: 7 });
    const start = pointer(h, { clientX: 100, clientY: 100 });
    h.out.triggerProps.onPointerDown(start);
    assert.deepEqual([...h.env.captured], [1]);
    h.out.triggerProps.onPointerMove(pointer(h, { clientX: 103, clientY: 103 }));
    h.update();
    assert.equal(h.out.dragging, false);
    assert.equal(h.out.triggerProps.style.left, 1360);
    h.out.triggerProps.onPointerUp(start);
    assert.deepEqual(h.env.released, [1]);
    h.out.triggerProps.onClick({ detail: 1 });
    assert.equal(h.toggles, 1, 'a click below the drag threshold still toggles');
    h.out.triggerProps.onPointerDown(pointer(h, { clientX: 200, clientY: 200 }));
    h.out.triggerProps.onPointerMove(pointer(h, { clientX: 100, clientY: 100 }));
    h.update();
    assert.equal(h.out.dragging, true);
    assert.deepEqual([h.out.triggerProps.style.left, h.out.triggerProps.style.top], [1260, 728]);
    h.out.triggerProps.onPointerUp(pointer(h, { clientX: 100, clientY: 100 }));
    h.update();
    assert.equal(h.out.dragging, false);
    const stored = JSON.parse(h.env.store.get('moxia.admin-pet.position.v1.7'));
    assert.ok(Math.abs(stored.x - (1260 - 8) / 1352) < 1e-6);
    assert.ok(Math.abs(stored.y - (728 - 8) / 820) < 1e-6);
    h.out.triggerProps.onClick({ detail: 1 });
    assert.equal(h.toggles, 1, 'the click synthesized after a drag is swallowed');
    h.out.triggerProps.onClick({ detail: 1 });
    assert.equal(h.toggles, 2);
    h.setProps({ userID: 8 });
    assert.deepEqual([h.out.triggerProps.style.left, h.out.triggerProps.style.top], [1360, 828]);
    const before = h.env.store.get('moxia.admin-pet.position.v1.7');
    drag(h, { x: 300, y: 300 }, { x: 200, y: 200 });
    assert.ok(h.env.store.has('moxia.admin-pet.position.v1.8'));
    assert.equal(h.env.store.get('moxia.admin-pet.position.v1.7'), before);
    h.setProps({ userID: 7 });
    assert.deepEqual([h.out.triggerProps.style.left, h.out.triggerProps.style.top], [1260, 728]);
    drag(h, { x: 400, y: 400 }, { x: -3000, y: 3000 });
    assert.deepEqual([h.out.triggerProps.style.left, h.out.triggerProps.style.top], [8, 828]);
    h.setProps({ userID: 8 });
    h.out.triggerProps.onPointerDown(pointer(h, { pointerId: 9, button: 2 }));
    assert.equal(h.env.captured.has(9), false, 'secondary mouse buttons do not drag');
});

test('hook: keyboard activation survives drag; cancel/lost capture and reset clean up', (t) => {
    const h = mountPet(t, { width: 1440, height: 900, userID: 7 });
    drag(h, { x: 300, y: 300 }, { x: 200, y: 200 });
    assert.equal(h.toggles, 0);
    h.out.triggerProps.onKeyDown({ key: 'Enter' });
    h.out.triggerProps.onClick({ detail: 0 });
    assert.equal(h.toggles, 1, 'keyboard activation still toggles after a drag');
    const active = pointer(h, { pointerId: 2, clientX: 500, clientY: 500 });
    h.out.triggerProps.onPointerDown(active);
    h.out.triggerProps.onPointerMove(pointer(h, { pointerId: 2, clientX: 400, clientY: 400 }));
    h.update();
    assert.equal(h.out.dragging, true);
    h.out.triggerProps.onPointerCancel(active);
    h.update();
    assert.equal(h.out.dragging, false);
    assert.ok(h.env.released.includes(2));
    h.out.triggerProps.onPointerDown(pointer(h, { pointerId: 3, clientX: 500, clientY: 500 }));
    h.out.triggerProps.onPointerMove(pointer(h, { pointerId: 3, clientX: 400, clientY: 400 }));
    h.update();
    h.out.triggerProps.onLostPointerCapture(pointer(h, { pointerId: 3 }));
    h.update();
    assert.equal(h.out.dragging, false);
    h.out.reset({ x: 0, y: 0 });
    h.update();
    assert.equal(h.out.triggerProps.style.left, position().EDGE_MARGIN);
    h.out.reset();
    h.update();
    assert.deepEqual([h.out.triggerProps.style.left, h.out.triggerProps.style.top], [1360, 828]);
    assert.equal(h.env.store.has('moxia.admin-pet.position.v1.7'), false);
});

test('hook: stored anchors load, invalid values fall back, storage failures stay silent', (t) => {
    const store = new Map([['moxia.admin-pet.position.v1.7', JSON.stringify({ x: 5, y: -1 })]]);
    const clamped = mountPet(t, { width: 1440, height: 900, userID: 7, storage: store });
    assert.deepEqual([clamped.out.triggerProps.style.left, clamped.out.triggerProps.style.top], [1360, 8]);
    const broken = new Map([['moxia.admin-pet.position.v1.7', '{bad']]);
    const fallback = mountPet(t, { width: 1440, height: 900, userID: 7, storage: broken });
    assert.deepEqual([fallback.out.triggerProps.style.left, fallback.out.triggerProps.style.top], [1360, 828]);
    const denied = mountPet(t, { width: 1440, height: 900, userID: 7, throwingStorage: true });
    assert.deepEqual([denied.out.triggerProps.style.left, denied.out.triggerProps.style.top], [1360, 828]);
    assert.doesNotThrow(() => drag(denied, { x: 300, y: 300 }, { x: 200, y: 200 }));
    assert.doesNotThrow(() => denied.out.reset());
    const badMethods = {
        getItem() { throw new Error('denied'); },
        setItem() { throw new Error('denied'); },
        removeItem() { throw new Error('denied'); },
    };
    const brokenMethods = mountPet(t, { width: 1440, height: 900, userID: 7, localStorage: badMethods });
    assert.doesNotThrow(() => drag(brokenMethods, { x: 300, y: 300 }, { x: 200, y: 200 }));
    assert.doesNotThrow(() => brokenMethods.out.reset());
});

test('hook: panel switches below a low trigger using its measured content height', (t) => {
    const store = new Map([['moxia.admin-pet.position.v1.7', JSON.stringify({ x: 0.5, y: 0.05 })]]);
    const h = mountPet(t, {
        width: 1440, height: 900, userID: 7, open: true, panelHeight: 200, storage: store,
    });
    assert.deepEqual([h.out.triggerProps.style.left, h.out.triggerProps.style.top], [684, 49]);
    assert.equal(h.out.panelProps.style.top, 121);
    assert.equal(h.out.panelProps.style.bottom, 'auto');
    assert.equal(h.out.panelProps.style.maxHeight, 540);
});
