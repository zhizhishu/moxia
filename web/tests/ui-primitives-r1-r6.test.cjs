// Run from web/: node --test tests/ui-primitives-r1-r6.test.cjs
//
// Stage-0 shared primitives (R1 flat surfaces, R5 intent actions, R6 menu,
// hover delays, motion tokens). Exercise components through the same TS loader as the slices.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findAll, findElement, text, widgets } = require('./hlwy-harness.cjs');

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

test('Surface and Region expose their styling slots and preserve caller content and attributes', () => {
    const { Surface, Region } = load('src/components/ui/surface.tsx');
    const tree = Surface({ 'aria-label': 'metrics', children: Region({ id: 'trend', children: '42' }) });
    assert.equal(tree.type, 'section');
    assert.equal(tree.props['aria-label'], 'metrics');
    assert.equal(tree.props['data-slot'], 'surface');
    const region = findElement(tree, (n) => n.props.id === 'trend');
    assert.equal(region.props['data-slot'], 'region');
    assert.ok(region.props.className.includes('bg-surface-region'));
    assert.equal(text(region), '42');
});

test('pinning row actions changes presentation without swallowing focus or hiding the action group', () => {
    const { IntentActions } = load('src/components/ui/intent-actions.tsx');
    const focused = [];
    const render = (pinned) => IntentActions({ pinned, role: 'group', onFocus: () => focused.push(pinned) });
    const normal = render(false);
    const pinned = render(true);
    assert.notEqual(normal.props.className, pinned.props.className);
    for (const action of [normal, pinned]) {
        assert.equal(action.props.role, 'group');
        assert.equal(action.props['data-slot'], 'intent-actions');
        assert.ok(!action.props.hidden && !action.props.inert);
        action.props.onFocus();
    }
    assert.deepEqual(focused, [false, true]);
});

test('zero @/ imports in the six Stage-0 primitives (G3 test-loader rule)', () => {
    for (const rel of PRIMITIVES) {
        assert.equal(read(rel).includes("from '@/"), false, `${rel} imports no @/ alias`);
    }
});

test('row actions render on the server and keep their button in both pinned and reveal modes', () => {
    const { createElement } = require('react');
    const { renderToStaticMarkup } = require('react-dom/server');
    const { IntentActions } = load('src/components/ui/intent-actions.tsx');
    for (const pinned of [true, false]) {
        const button = createElement('button', { type: 'button' }, 'Edit');
        const html = renderToStaticMarkup(createElement(IntentActions, { pinned }, button));
        assert.match(html, /<button\b[^>]*>Edit<\/button>/);
        assert.doesNotMatch(html, /\s(?:hidden|inert|aria-hidden="true")[\s=>]/);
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

test('tooltip wrapper forwards the shared delay defaults and explicit overrides', () => {
    const { HOVER_DELAY } = load('src/lib/hover-delays.ts');
    const { TooltipProvider } = load('src/components/animate-ui/components/animate/tooltip.tsx', {
        'motion/react-client': {},
        '@/components/animate-ui/primitives/animate/tooltip': widgets('TooltipProvider'),
    });
    const defaults = TooltipProvider({ children: 'tip' });
    assert.equal(defaults.type, 'TooltipProvider');
    assert.equal(defaults.props.openDelay, HOVER_DELAY.tooltip.open);
    assert.equal(defaults.props.closeDelay, HOVER_DELAY.tooltip.close);
    assert.equal(defaults.props.children, 'tip');
    const custom = TooltipProvider({ openDelay: 0, closeDelay: 50 });
    assert.equal(custom.props.openDelay, 0);
    assert.equal(custom.props.closeDelay, 50);
});

test('dashboard InfoTip delays mouse hover, cancels closing over content and ignores touch hover', (t) => {
    const runtime = createRuntime();
    const { HOVER_DELAY: { infoTip } } = load('src/lib/hover-delays.ts');
    const { InfoTip } = load('src/components/modules/dashboard/parts.tsx', {
        react: runtime.react, recharts: {}, 'lucide-react': widgets('CircleHelp'),
        '@/components/ui/popover': widgets('Popover PopoverTrigger PopoverContent'),
    });
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const previous = globalThis.window;
    globalThis.window = { setTimeout, clearTimeout };
    t.after(() => {
        if (previous === undefined) delete globalThis.window;
        else globalThis.window = previous;
    });
    const render = () => runtime.render(InfoTip, { children: 'help' });
    const trigger = findElement(render(), (n) => n.type === 'PopoverTrigger');
    const mouse = { pointerType: 'mouse' };
    trigger.props.onPointerEnter({ pointerType: 'touch' });
    t.mock.timers.tick(infoTip.open);
    assert.equal(render().props.open, false);
    trigger.props.onPointerEnter(mouse);
    t.mock.timers.tick(infoTip.open - 1);
    assert.equal(render().props.open, false);
    t.mock.timers.tick(1);
    assert.equal(render().props.open, true);
    trigger.props.onPointerLeave(mouse);
    const content = findElement(render(), (n) => n.type === 'PopoverContent');
    content.props.onPointerEnter(mouse);
    t.mock.timers.tick(infoTip.close);
    assert.equal(render().props.open, true);
    content.props.onPointerLeave(mouse);
    t.mock.timers.tick(infoTip.close - 1);
    assert.equal(render().props.open, true);
    t.mock.timers.tick(1);
    assert.equal(render().props.open, false);
});

test('theme easing variables resolve to the corresponding root curves regardless of declaration order', () => {
    const root = cssBlockOf(':root {');
    const theme = cssBlockOf('@theme inline {');
    for (const phase of ['enter', 'exit', 'soft']) {
        const token = `--motion-${phase}-ease`;
        assert.match(root, new RegExp(`${token}:\\s*cubic-bezier\\([^)]+\\)`));
        assert.match(theme, new RegExp(`--ease-${phase}:\\s*var\\(\\s*${token}\\s*\\)`));
    }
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

// ----------------- Lane A · D3 tokens + public primitives --------------------
const cssSource = read('src/app/globals.css').replace(/\r\n/g, '\n');
const cssBlockOf = (start) => {
    const at = cssSource.indexOf(start);
    assert.notEqual(at, -1, `${start} block must exist`);
    const end = cssSource.indexOf('\n}', at);
    assert.notEqual(end, -1, `${start} block must close at column 0`);
    return cssSource.slice(at, end);
};

test('d3-motion: D3 light/dark tokens are static literals and color-mix is gone', () => {
    const bare = cssSource.replace(/\/\*[\s\S]*?\*\//g, '');
    assert.equal(bare.includes('color-mix('), false, 'globals.css ships static tokens only');
    const light = {
        '--surface-region': 'oklch(0.9813 0.0026 344.25)',
        '--surface-code': 'oklch(0.9757 0.0032 357.58)',
        '--hairline': 'oklch(0.8795 0.0142 88.6926 / 0.48)',
        '--hairline-code': 'oklch(0.8795 0.0142 88.6926 / 0.42)',
        '--raised': 'oklch(1 0 0)',
        '--raised-border': 'oklch(0.8795 0.0142 88.6926 / 0.85)',
        '--raised-shadow': '0 1px 2px 0 oklch(0.3514 0.0250 84.4589 / 0.06)',
        '--card-lift': '0 1px 2px 0 oklch(0.3514 0.0250 84.4589 / 0.04)',
    };
    const dark = {
        '--surface-region': 'oklch(0.3142 0.0224 150.77)',
        '--surface-code': 'oklch(0.3103 0.0228 151.07)',
        '--hairline': 'oklch(0.4006 0.0210 145.1704 / 0.48)',
        '--hairline-code': 'oklch(0.4006 0.0210 145.1704 / 0.42)',
        '--raised': 'oklch(0.3548 0.0207 148.93)',
        '--raised-border': 'oklch(0.4006 0.0210 145.1704 / 0.85)',
        '--raised-shadow': 'inset 0 1px 0 0 oklch(1 0 0 / 0.04), 0 1px 2px 0 oklch(0 0 0 / 0.20)',
        '--card-lift': '0 0 0 0 transparent',
    };
    const rootBlock = cssBlockOf(':root {');
    const darkBlock = cssBlockOf('.dark {');
    for (const [name, value] of Object.entries(light)) {
        assert.equal(rootBlock.split(`${name}:`).length - 1, 1, `${name} declared once in :root`);
        assert.ok(rootBlock.includes(`${name}: ${value};`), `:root ${name} is the static literal`);
    }
    for (const [name, value] of Object.entries(dark)) {
        assert.equal(darkBlock.split(`${name}:`).length - 1, 1, `${name} declared once in .dark`);
        assert.ok(darkBlock.includes(`${name}: ${value};`), `.dark ${name} is the symmetric literal`);
    }
});

test('d3-motion: motion tokens follow --motion-soft-ease and @theme maps them once', () => {
    const rootBlock = cssBlockOf(':root {');
    const softAt = rootBlock.indexOf('--motion-soft-ease: cubic-bezier(0.22, 1, 0.36, 1);');
    assert.notEqual(softAt, -1, '--motion-soft-ease keeps its value');
    let cursor = softAt;
    for (const decl of [
        '--motion-enter-dur: 220ms;',
        '--motion-exit-dur: 150ms;',
        '--motion-press-dur: 80ms;',
        '--motion-morph-dur: 360ms;',
        '--motion-pop-ease: cubic-bezier(0.34, 1.45, 0.64, 1);',
    ]) {
        const at = rootBlock.indexOf(decl, cursor);
        assert.ok(at > cursor, `${decl} follows --motion-soft-ease`);
        assert.equal(rootBlock.split(`${decl.split(':')[0]}:`).length - 1, 1, `${decl} declared once`);
        cursor = at;
    }
    const theme = cssBlockOf('@theme inline {');
    const mapped = {
        '--ease-pop': 'var(--motion-pop-ease)',
        '--color-surface-region': 'var(--surface-region)',
        '--color-surface-code': 'var(--surface-code)',
        '--color-raised': 'var(--raised)',
        '--color-raised-border': 'var(--raised-border)',
        '--color-hairline': 'var(--hairline)',
        '--shadow-raised': 'var(--raised-shadow)',
        '--shadow-lift': 'var(--card-lift)',
    };
    for (const [name, value] of Object.entries(mapped)) {
        assert.equal(theme.split(`${name}:`).length - 1, 1, `@theme ${name} mapped once`);
        assert.ok(theme.includes(`${name}: ${value};`), `@theme ${name} = ${value}`);
    }
    for (const hit of theme.matchAll(/(--[\w-]+):\s*var\((--[\w-]+)\)/g)) {
        assert.notEqual(hit[1], hit[2], `${hit[1]} must not reference itself`);
    }
});

test('d3-motion: globals ships the D3 slots, live dot, reveal, ghost and seg glide', () => {
    for (const snippet of [
        '[data-slot="region"] { box-shadow: inset 0 0 0 1px var(--hairline); }',
        '[data-slot="code-region"] { background-color: var(--surface-code);',
        '[data-slot="kpi-cell"] + [data-slot="kpi-cell"]::before',
        '[data-live-dot] {',
        '[data-live-dot="ok"]::after',
        '[data-live-dot="off"] {',
        '@keyframes live-breathe',
        '@keyframes reveal-rows',
        '@keyframes reveal-in',
        '[data-slot="accordion-content"][data-state="open"] { animation-duration: 280ms;',
        '[data-slot="accordion-content"][data-state="closed"] { animation-duration: 180ms;',
        '[data-ghost]::before { content: attr(data-ghost); }',
        '[data-slot="seg-glide"] > [data-seg-pill]',
        '[data-slot="seg-glide"] > [role="tab"] {',
    ]) {
        assert.ok(cssSource.includes(snippet), `globals keeps ${snippet}`);
    }
    assert.match(cssSource, /\[data-slot="surface"\][^{}]*\{[^}]*box-shadow:\s*var\(--card-lift\)/);
    const reducedAt = cssSource.lastIndexOf('@media (prefers-reduced-motion: reduce)');
    assert.ok(reducedAt > cssSource.indexOf('[data-slot="seg-glide"] > [data-seg-pill]'), 'reduced motion closes the file');
    const reduced = cssSource.slice(reducedAt);
    for (const snippet of [
        '[data-live-dot="ok"]::after { animation: none; opacity: 0; }',
        '[data-slot="accordion-content"] > div { animation: none; }',
        '[data-seg-pill] { transition: none; }',
        '[data-state-label] { animation: none; }',
        '--tw-enter-scale: 1;',
        '--tw-exit-translate-y: 0;',
    ]) {
        assert.ok(reduced.includes(snippet), `reduced motion block disables ${snippet}`);
    }
});

test('NumberTicker exposes the full value once and paints the corresponding digits', () => {
    const { NumberTicker } = load('src/components/ui/number-ticker.tsx');
    for (const value of [0, 120, '-1,024.5%']) {
        const tree = NumberTicker({ value });
        assert.equal(text(tree), String(value));
        const mask = findElement(tree, (n) => String(n.props['aria-hidden']) === 'true');
        assert.ok(mask, 'painted digits are hidden from assistive technology');
        const digits = findAll(mask, (n) => n.props['data-ticker-digit'] !== undefined);
        assert.equal(digits.map((n) => n.props['data-ticker-digit']).join(''), String(value).replace(/\D/g, ''));
    }
});

test('MicroBars labels meaningful charts, hides decorations and scales valid samples', () => {
    const { MicroBars } = load('src/components/ui/micro-bars.tsx');
    const values = [4, 2, -1, NaN];
    const chart = MicroBars({ values, label: 'traffic', titles: ['A', 'B', 'C', 'D'], failedValues: [1, 9, 0, 0] });
    assert.equal(chart.props.role, 'img');
    assert.equal(chart.props['aria-label'], 'traffic');
    assert.equal(MicroBars({ values }).props['aria-hidden'], true);
    const bars = findAll(chart, (n) => n.props.title);
    assert.deepEqual(bars.map((n) => n.props.title), ['A', 'B', 'C', 'D']);
    const percent = (n) => Number(n.props.style.height.match(/([\d.]+)%/)[1]);
    assert.deepEqual(bars.map(percent), [100, 50, 0, 0]);
    assert.equal(percent(bars[0].props.children), 25);
    assert.equal(percent(bars[1].props.children), 100);
});

test('d3-motion: primitives stay alias-free and support reduced motion', () => {
    const files = {
        ticker: 'src/components/ui/number-ticker.tsx',
        bars: 'src/components/ui/micro-bars.tsx',
        sheet: 'src/components/ui/bottom-sheet.tsx',
        slide: 'src/components/ui/slide-confirm.tsx',
    };
    for (const rel of Object.values(files)) {
        assert.doesNotMatch(read(rel), /from\s+['"]@\//, `${rel} imports no @/ alias`);
    }
    for (const file of [files.ticker, files.bars]) {
        assert.ok(read(file).includes('motion-reduce:animate-none'), `${file} ships a motion-reduce fallback`);
    }

});

test('d3-motion: log details opt out of the half stop on open and release', () => {
    const sheet = read('src/components/ui/bottom-sheet.tsx');
    assert.match(read('src/components/modules/log/Item.tsx'), /<BottomSheet\s+fullOnly\b/);
    assert.match(sheet, /openSnap = fullOnly \? 'full' : 'half'/);
    assert.match(sheet, /fullOnly \? \['full', 'closed'\] : \['full', 'half', 'closed'\]/);
});

test('d3-motion: bottom-sheet exposes accessible dialog content and supports reduced motion', () => {
    const sheet = read('src/components/ui/bottom-sheet.tsx');
    for (const token of [
        "'use client'", '@radix-ui/react-dialog', "'(prefers-reduced-motion: reduce)'",
        'z-[var(--z-overlay)]', 'z-[var(--z-dialog)]',
        'DialogPrimitive.Title', 'DialogPrimitive.Description', 'setPointerCapture', 'getComputedStyle',
    ]) {
        assert.ok(sheet.includes(token), `bottom-sheet keeps ${token}`);
    }
});

test('SlideConfirm resets a short drag, accepts keyboard input and only confirms once', () => {
    const runtime = createRuntime();
    const { SlideConfirm } = load('src/components/ui/slide-confirm.tsx', { react: runtime.react });
    let confirmations = 0;
    const render = (disabled = false) => runtime.render(SlideConfirm, {
        label: 'Submit', confirmedLabel: 'Done', disabled, onConfirm: () => { confirmations++; },
    });
    const slider = (tree) => findElement(tree, (n) => n.props.role === 'slider');
    const press = (key, disabled) => slider(render(disabled)).props.onKeyDown({ key, preventDefault() {} });
    press('Enter', true);
    const track = render();
    const thumb = slider(track);
    track.props.ref.current = { clientWidth: 200 };
    thumb.props.ref.current = { offsetWidth: 40 };
    thumb.props.onPointerDown({ clientX: 10, pointerId: 1, currentTarget: { setPointerCapture() {} } });
    thumb.props.onPointerMove({ clientX: 30 });
    assert.ok(slider(render()).props['aria-valuenow'] > 0);
    thumb.props.onPointerUp();
    assert.equal(slider(render()).props['aria-valuenow'], 0);
    press('ArrowRight');
    assert.ok(slider(render()).props['aria-valuenow'] > 0);
    press('ArrowLeft');
    assert.equal(slider(render()).props['aria-valuenow'], 0);
    assert.equal(confirmations, 0);
    press('End');
    assert.equal(slider(render()).props['aria-valuenow'], 100);
    press('Enter');
    assert.equal(confirmations, 1);
});

test('d3-motion: Seg glide + btn raised surfaces', () => {
    const src = read('src/components/modules/user/components/ui-bits.tsx');
    assert.match(src, /glide\?:\s*boolean/);
    for (const token of ['--seg-n', '--seg-i', 'data-slot={glide ? \'seg-glide\' : undefined}', 'data-seg-pill', 'inline-grid grid-flow-col auto-cols-fr', "glide ? 'text-foreground' : 'bg-raised text-foreground shadow-raised'"]) {
        assert.ok(src.includes(token), `ui-bits Seg keeps ${token}`);
    }
    const btn = /export const btn = '([^']*)'/.exec(src);
    assert.ok(btn, 'btn constant exists');
    for (const token of ['bg-raised', 'border-raised-border', 'shadow-raised', 'active:not-disabled:scale-[0.97]', 'motion-reduce:active:scale-100', 'max-md:min-h-11', 'h-9']) {
        assert.ok(btn[1].includes(token), `btn keeps ${token}`);
    }
});

test('d3-motion: press damping, popover/select asymmetric timing and theme sync', () => {
    const button = read('src/components/ui/button.tsx');
    assert.ok(button.includes('transition-[color,background-color,border-color,box-shadow,opacity,transform]'), 'press damping shares the existing transition list');
    for (const token of ['active:not-disabled:scale-[0.97]', 'motion-reduce:active:scale-100', 'bg-raised', 'border-raised-border', 'shadow-raised', 'dark:bg-raised']) {
        assert.ok(button.includes(token), `button keeps ${token}`);
    }
    assert.equal(button.includes('transition-all'), false);
    for (const rel of ['src/components/ui/popover.tsx', 'src/components/ui/select.tsx']) {
        const src = read(rel);
        for (const token of ['data-[state=open]:duration-200', 'data-[state=open]:ease-enter', 'data-[state=closed]:duration-150', 'data-[state=closed]:ease-exit']) {
            assert.ok(src.includes(token), `${rel} keeps ${token}`);
        }
    }
    assert.match(read('src/app/layout.tsx'), /<ThemeProvider[^>]*disableTransitionOnChange/);
});
