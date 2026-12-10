// Run from web/: node --test tests/ui-primitives-r1-r6.test.cjs
//
// Stage-0 shared primitives (R1 flat surfaces, R5 intent actions, R6 menu,
// hover delays, motion tokens). Source-level assertions plus load() for the two
// zero-import modules; rendering the TSX primitives is covered by the slices.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const root = path.join(__dirname, '..');
const read = (rel) => readFileSync(path.join(root, rel), 'utf8');
const PRIMITIVES = [
    'src/components/ui/surface.tsx',
    'src/components/ui/intent-actions.tsx',
    'src/components/ui/menu.tsx',
    'src/lib/safe-triangle.ts',
    'src/lib/hover-delays.ts',
    'src/hooks/use-safe-submenu.ts',
];

test('flat surfaces: REGION_CLASS has no border/shadow, SURFACE_CLASS has no shadow', () => {
    const src = read('src/components/ui/surface.tsx');
    const region = /REGION_CLASS\s*=\s*'([^']*)'/.exec(src);
    const surface = /SURFACE_CLASS\s*=\s*'([^']*)'/.exec(src);
    assert.ok(region && surface, 'both class constants are declared');
    assert.doesNotMatch(region[1], /\bborder/);
    assert.doesNotMatch(region[1], /shadow/);
    assert.doesNotMatch(surface[1], /shadow/);
    assert.match(src, /data-slot="surface"/);
    assert.match(src, /<section/);
});

test('INTENT_ACTIONS_CLASS is hover/focus revealed but never display-hidden', () => {
    const src = read('src/components/ui/intent-actions.tsx');
    const match = /INTENT_ACTIONS_CLASS\s*=\s*([\s\S]*?);\n/.exec(src);
    assert.ok(match, 'INTENT_ACTIONS_CLASS is declared');
    const value = match[1];
    for (const token of [
        'md:opacity-0',
        'md:group-hover/row:opacity-100',
        'md:group-focus-within/row:opacity-100',
        'pointer-coarse:opacity-100',
    ]) {
        assert.ok(value.includes(token), `${token} is present`);
    }
    assert.equal(value.includes('hidden'), false);
    assert.equal(value.includes('invisible'), false);
    assert.match(src, /export const INTENT_ROW = 'group\/row'/);
    assert.match(src, /data-slot="intent-actions"/);
});

test('zero @/ imports in the six Stage-0 primitives (G3 test-loader rule)', () => {
    for (const rel of PRIMITIVES) {
        assert.equal(read(rel).includes("from '@/"), false, `${rel} imports no @/ alias`);
    }
});

test('surface, intent-actions and safe-triangle stay hook-free', () => {
    for (const rel of ['src/components/ui/surface.tsx', 'src/components/ui/intent-actions.tsx', 'src/lib/safe-triangle.ts']) {
        const src = read(rel);
        assert.doesNotMatch(src, /\buse(State|Effect|Ref|Memo|Callback)\b/, `${rel} has no hooks`);
        assert.doesNotMatch(src, /window\.|document\./, `${rel} touches no browser globals`);
    }
});

test('hover delay table is the single source', () => {
    const { HOVER_DELAY } = load('src/lib/hover-delays.ts');
    assert.deepEqual(HOVER_DELAY, {
        tooltip: { open: 350, close: 220 },
        infoTip: { open: 350, close: 220 },
        submenu: { open: 100, close: 220, stall: 80 },
    });
});

test('safe-triangle exposes the geometry (loadable runtime)', () => {
    const { SUBMENU, inSafeZone, nextAnchor, stepSubmenu } = load('src/lib/safe-triangle.ts');
    assert.equal(SUBMENU.buffer, 10);
    assert.equal(SUBMENU.pad, 4);
    const panel = { left: 200, top: 100, right: 360, bottom: 220 };
    assert.equal(inSafeZone({ x: 170, y: 160 }, { x: 150, y: 150 }, panel, 'right'), true);
    assert.equal(typeof nextAnchor, 'function');
    assert.equal(typeof stepSubmenu, 'function');
});

test('tooltip wrapper waits 350ms and closes after 220ms', () => {
    const src = read('src/components/animate-ui/components/animate/tooltip.tsx');
    assert.match(src, /openDelay = 350/);
    assert.match(src, /closeDelay = 220/);
    assert.match(src, /<TooltipProviderPrimitive openDelay=\{openDelay\} closeDelay=\{closeDelay\} \{\.\.\.props\} \/>/);
});

test('dashboard InfoTip uses HOVER_DELAY timers, not an instant pointer-enter open', () => {
    const src = read('src/components/modules/dashboard/parts.tsx');
    assert.match(src, /import \{ HOVER_DELAY \} from '\.\.\/\.\.\/\.\.\/lib\/hover-delays'/);
    assert.equal(/setOpen\(true\)/.test(src), false, 'no direct open inside onPointerEnter');
    assert.match(src, /HOVER_DELAY\.infoTip\.open/);
    assert.match(src, /HOVER_DELAY\.infoTip\.close/);
    assert.match(src, /onPointerEnter=\{\(e\) => \{ if \(e\.pointerType === 'mouse'\) schedule\(true\); \}\}/);
    assert.match(src, /onPointerLeave=\{\(e\) => \{ if \(e\.pointerType === 'mouse'\) schedule\(false\); \}\}/);
    assert.match(src, /onPointerEnter=\{\(\) => clear\(\)\}/);
    assert.match(src, /useEffect\(\(\) => clear, \[\]\)/);
});

test('motion tokens exist once in their own blocks', () => {
    const src = read('src/app/globals.css');
    for (const token of ['--motion-enter-ease:', '--motion-exit-ease:', '--motion-soft-ease:']) {
        assert.equal(src.split(token).length - 1, 1, `${token} declared once`);
    }
    for (const token of ['--ease-enter:', '--ease-exit:', '--ease-soft:']) {
        assert.equal(src.split(token).length - 1, 1, `${token} mapped once`);
    }
    assert.match(src, /--z-lightbox: 90;\n  --motion-enter-ease: cubic-bezier\(0\.32, 0\.72, 0, 1\);/);
    assert.match(src, /--shadow-2xl: var\(--elevation-2xl\);\n  --ease-enter: var\(--motion-enter-ease\);/);
});

test('button no longer transitions every property', () => {
    const src = read('src/components/ui/button.tsx');
    assert.equal(src.includes('transition-all'), false);
    assert.match(src, /transition-\[color,background-color,border-color,box-shadow,opacity,transform\]/);
});

test('menu.tsx is a portaled role=menu panel driven by useSafeSubmenu', () => {
    const src = read('src/components/ui/menu.tsx');
    assert.match(src, /role="menu"/);
    assert.match(src, /data-morphing-dialog-ignore-outside/);
    assert.match(src, /data-slot="menu-content"/);
    assert.match(src, /use-safe-submenu/);
    assert.match(src, /FloatingPortal/);
    for (const name of ['Menu', 'MenuTrigger', 'MenuContent', 'MenuItem', 'MenuSeparator', 'SubMenu']) {
        assert.match(src, new RegExp(`export function ${name}\\b`), `${name} is exported`);
    }
});

test('design-system baseline stays empty (G2)', () => {
    const baseline = JSON.parse(read('tests/fixtures/design-system-baseline.json'));
    assert.deepEqual(baseline, { entries: {} });
});
