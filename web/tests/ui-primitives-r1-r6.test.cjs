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

// ----------------- Lane A · D3 tokens + public primitives (source-only) -------
// read() + regex/includes only: these assertions never call load(), so the
// `d3-motion:` subset runs without node_modules/typescript (CI name filter).
const cssSource = read('src/app/globals.css');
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
    const darkBlock = cssBlockOf('html.dark,\n.dark {');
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
        ':is([data-slot="surface"], section.rounded-3xl.bg-card) { box-shadow: var(--card-lift); }',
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

test('d3-motion: REGION_CLASS paints the token and keeps no border/shadow', () => {
    const src = read('src/components/ui/surface.tsx');
    const region = /REGION_CLASS\s*=\s*'([^']*)'/.exec(src);
    assert.ok(region, 'REGION_CLASS is declared');
    assert.ok(region[1].includes('bg-surface-region'), 'region paints the D3 token');
    assert.doesNotMatch(region[1], /\bborder/);
    assert.doesNotMatch(region[1], /shadow/);
    assert.match(src, /data-slot="region"/);
    assert.doesNotMatch(src, /\buse[A-Z]\w*\s*\(/);
    assert.doesNotMatch(src, /from\s+['"]@\//, 'surface stays alias-free');
});

test('d3-motion: the four new primitives are alias-free and keep their locked signatures', () => {
    const files = {
        ticker: 'src/components/ui/number-ticker.tsx',
        bars: 'src/components/ui/micro-bars.tsx',
        sheet: 'src/components/ui/bottom-sheet.tsx',
        slide: 'src/components/ui/slide-confirm.tsx',
    };
    for (const rel of Object.values(files)) {
        assert.doesNotMatch(read(rel), /from\s+['"]@\//, `${rel} imports no @/ alias`);
    }
    const ticker = read(files.ticker);
    assert.match(ticker, /export function NumberTicker\(\{\s*value,\s*className\s*\}\s*:\s*\{\s*value:\s*string\s*\|\s*number;\s*className\?:\s*string;?\s*\}\): ReactElement/);
    assert.match(ticker, /<span className="sr-only">\{text\}<\/span>/);
    assert.ok(ticker.includes('motion-reduce:animate-none'), 'ticker ships a motion-reduce fallback');
    assert.match(ticker, /data-ticker-digit=\{ch\}/);
    assert.match(ticker, /data-ticker-strip=""/);
    assert.doesNotMatch(ticker, /\buse[A-Z]\w*\s*\(/);
    assert.doesNotMatch(ticker, /window\.|document\./);

    const bars = read(files.bars);
    assert.match(bars, /export function MicroBars\(\{\s*values,\s*className,\s*label\s*\}\s*:\s*\{\s*values:\s*number\[\];\s*className\?:\s*string;\s*label\?:\s*string;?\s*\}\): ReactElement/);
    assert.ok(bars.includes('data-slot="micro-bars"'));
    assert.ok(bars.includes('motion-reduce:animate-none'), 'bars ship a motion-reduce fallback');
    assert.ok(bars.includes('bg-primary/28'), 'today stays the only primary bar');
    assert.doesNotMatch(bars, /\buse[A-Z]\w*\s*\(/);
    assert.doesNotMatch(bars, /window\.|document\./);

    assert.match(read(files.sheet), /export function BottomSheet\(\{ open, onOpenChange, title, description, children, className, fullOnly = false \}/);
    assert.match(read(files.slide), /export function SlideConfirm\(\{ label, confirmedLabel, onConfirm, disabled, className \}/);
});

test('d3-motion: log details opt out of the half stop on open and release', () => {
    const sheet = read('src/components/ui/bottom-sheet.tsx');
    assert.match(read('src/components/modules/log/Item.tsx'), /<BottomSheet\s+fullOnly\b/);
    assert.match(sheet, /openSnap = fullOnly \? 'full' : 'half'/);
    assert.match(sheet, /fullOnly \? \['full', 'closed'\] : \['full', 'half', 'closed'\]/);
});

test('d3-motion: bottom-sheet mirrors the sheet physics, slide-confirm the drag threshold', () => {
    const sheet = read('src/components/ui/bottom-sheet.tsx');
    for (const token of [
        "'use client'", '@radix-ui/react-dialog', "'(prefers-reduced-motion: reduce)'",
        '0.54', '0.84', '0.92', '0.22', '0.55', '0.42', '64',
        'z-[var(--z-overlay)]', 'z-[var(--z-dialog)]', '-bottom-16', 'pb-16', 'h-[calc(100dvh+4rem)]',
        'DialogPrimitive.Title', 'DialogPrimitive.Description', 'setPointerCapture', 'getComputedStyle',
    ]) {
        assert.ok(sheet.includes(token), `bottom-sheet keeps ${token}`);
    }
    const slide = read('src/components/ui/slide-confirm.tsx');
    for (const token of [
        "'use client'", 'role="slider"', 'THRESHOLD = 0.88', '280',
        "'ArrowRight'", "'ArrowLeft'", "'End'", "'Enter'",
        'aria-valuenow', 'aria-valuemin', 'aria-valuemax', 'setPointerCapture', 'ChevronsRight', 'opacity-50',
    ]) {
        assert.ok(slide.includes(token), `slide-confirm keeps ${token}`);
    }
    assert.equal(/<button\b/.test(slide), false, 'the thumb must not be a <button> (mobile 44px min-height)');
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
