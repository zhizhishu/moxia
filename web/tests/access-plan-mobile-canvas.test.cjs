// Run from web/: node --test tests/access-plan-mobile-canvas.test.cjs
// (also picked up by `npm test` -> node --test tests/*.test.cjs)
//
// Round-3 Team-2 mobile locks for the access-plan topology canvas. Pure source
// regression: fs/path + node:test only — no TS loader, no build, no browser, no
// network, so it is safe to run on the Linux runner right after checkout.
//
//  (a) RequestFlowCard: the quick-edit Button is visible on phones, opts out of
//      the 44px hit-area contract, and still cancels node drag/pan.
//  (b) TargetFlowCard: BOTH priority steppers (优先 order / 轮询 tier) are visible
//      on phones, all four native buttons are compact, the 轮询 numeric priority
//      stays on screen, and the mobile-only first column is wide enough for
//      "#32 · 优先级 − 10 + ⇄轮流" without eating the 实际模型 column.
//  (c) route-flow-canvas: the React Flow Controls sit above the mobile bottom
//      nav unless the canvas is fullscreen, and Controls/pill buttons keep their
//      desktop geometry while staying compact on phones.
//
// The regression cases below (hidden + sm:inline-flex steppers, size-4 buttons
// without data-compact, no mobile grid columns, no Controls className) fail on
// the pre-fix source; unchanged invariants beside them are guards, not locks.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

const CARDS = 'src/components/modules/access-plan/components/flow-cards.tsx';
const CANVAS = 'src/components/modules/access-plan/components/route-flow-canvas.tsx';
const LAYOUT = 'src/components/modules/access-plan/flow-layout.ts';
const BUTTON = 'src/components/ui/button.tsx';
const NAVBAR = 'src/components/modules/navbar/navbar.tsx';

const cards = read(CARDS);
const canvas = read(CANVAS);
const layout = read(LAYOUT);

// ------------------------------- source helpers ------------------------------
const escapeRe = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
// Exact class token (no substring hits like h-7 matching h-70 or sm:h-7)
const hasToken = (cls, token) => new RegExp(`(^|\\s)${escapeRe(token)}(\\s|$)`).test(cls);
const occurrences = (hay, needle) => hay.split(needle).length - 1;
const physicalLines = (src) => src.split('\n').length - (src.endsWith('\n') ? 1 : 0);

// Slice a component/branch by literal markers so a class asserted in one branch
// can never be satisfied by the sibling branch.
function sliceBetween(src, start, end, label) {
    const at = src.indexOf(start);
    assert.notEqual(at, -1, `missing start marker for ${label}: ${start}`);
    const stop = src.indexOf(end, at + start.length);
    assert.notEqual(stop, -1, `missing end marker for ${label}: ${end}`);
    return src.slice(at, stop);
}

const classNameOf = (block, label) => {
    const match = block.match(/className="([^"]+)"/);
    assert.ok(match, `${label} must carry a plain className string`);
    return match[1];
};

const requestCard = sliceBetween(cards, 'const RequestFlowCard', 'const TargetFlowCard', 'RequestFlowCard');
const targetCard = sliceBetween(cards, 'const TargetFlowCard', 'const FamilyBandCard', 'TargetFlowCard');

// ------------------------- (a) request card quick edit -----------------------
test('request card: quick edit renders on phones (no hidden / sm-only) and keeps drag guards', () => {
    const btn = sliceBetween(requestCard, '<Button', '</Button>', 'quick edit button');
    const cls = classNameOf(btn, 'quick edit button');

    assert.ok(hasToken(cls, 'inline-flex'), 'quick edit must be inline-flex at every width');
    assert.ok(!hasToken(cls, 'hidden'), 'quick edit must not be hidden on phones any more');
    assert.ok(!/sm:inline-flex/.test(cls), 'no sm-only reveal: the base inline-flex already covers desktop');
    assert.ok(!/max-sm:hidden|sm:hidden|max-md:hidden/.test(cls), 'no responsive hide may sneak back in');

    // Compact mobile geometry, desktop h-6 preserved.
    assert.ok(hasToken(cls, 'h-7'), 'mobile height h-7 (28px)');
    assert.ok(hasToken(cls, 'sm:h-6'), 'desktop height stays h-6');
    assert.ok(hasToken(cls, 'px-2'), 'compact horizontal padding kept');
    assert.ok(hasToken(cls, 'text-[11px]'), 'label size kept');

    // React Flow guards: a visible button inside a node must not start a drag or pan.
    for (const token of ['nodrag', 'nopan', 'pointer-events-auto']) {
        assert.ok(hasToken(cls, token), `quick edit keeps ${token}`);
    }
    assert.match(btn, /onPointerDown=\{\(event\) => event\.stopPropagation\(\)\}/, 'pointer down must not reach the node');
    assert.match(btn, /onClick=\{\(\) => data\.onEditRequest\(data\.editTarget\)\}/, 'quick edit still opens the editor');
});

test('request card: compact opt-out covers both the globals.css hit area and the shared Button minima', () => {
    const btn = sliceBetween(requestCard, '<Button', '</Button>', 'quick edit button');
    const cls = classNameOf(btn, 'quick edit button');

    // globals.css only exempts [data-compact="true"].
    assert.match(btn, /data-compact="true"/, 'globals.css 44px selector needs the data-compact opt-out');

    // buttonVariants() injects max-sm:min-h-11 / max-sm:min-w-11 on every Button and
    // data-compact does not touch utilities, so the card must reset them locally.
    const base = read(BUTTON);
    assert.match(base, /max-sm:min-h-11 max-sm:min-w-11/, 'shared Button still forces a 44px mobile minimum');
    assert.match(
        base,
        /className=\{cn\(buttonVariants\(\{ variant, size, className \}\)\)\}/,
        'cn(twMerge) must merge the caller className last so the local min-* reset wins'
    );
    assert.ok(hasToken(cls, 'max-sm:min-h-0'), 'min-height reset keeps the card compact');
    assert.ok(hasToken(cls, 'max-sm:min-w-0'), 'min-width reset keeps the card compact');
});

// ------------------------ (b) target card steppers ---------------------------
test('target card: both priority steppers are inline-flex on phones, guards and hover intact', () => {
    const wrappers = [...targetCard.matchAll(/className="([^"]*\bnodrag\b[^"]*)"/g)].map((match) => match[1]);
    assert.equal(wrappers.length, 2, '优先 and 轮询 each own exactly one stepper wrapper');
    for (const cls of wrappers) {
        assert.ok(hasToken(cls, 'inline-flex'), `stepper must be inline-flex at every width: ${cls}`);
        assert.ok(!hasToken(cls, 'hidden'), 'stepper must not be hidden on phones');
        assert.ok(!/sm:inline-flex/.test(cls), 'no sm-only reveal left in the stepper wrapper');
        for (const token of ['nodrag', 'nopan', 'pointer-events-auto', 'shrink-0', 'ml-0.5', 'gap-0.5']) {
            assert.ok(hasToken(cls, token), `stepper keeps ${token}`);
        }
    }
    // Pointer/click isolation + hover handshake must survive in both branches.
    assert.equal(occurrences(targetCard, 'onPointerDown={(event) => event.stopPropagation()}'), 2);
    assert.equal(occurrences(targetCard, 'data.onPriorityHover?.(true)'), 2);
    assert.equal(occurrences(targetCard, 'data.onPriorityHover?.(false)'), 2);
});

test('target card: all four stepper buttons opt out of 44px and keep 20px mobile / 16px desktop', () => {
    assert.equal(occurrences(targetCard, '<button'), 4, 'two buttons per branch, no extras');
    assert.equal(occurrences(targetCard, 'data-compact="true"'), 4, 'every native stepper button opts out of the 44px hit area');

    const blocks = [...targetCard.matchAll(/<button\b[\s\S]*?<\/button>/g)].map((match) => match[0]);
    assert.equal(blocks.length, 4);
    const byLabel = new Map();
    for (const block of blocks) {
        const label = block.match(/aria-label=\{accessPlanText\('(routes\.[A-Za-z]+)'\)\}/);
        assert.ok(label, 'every stepper button is labelled');
        assert.match(block, /data-compact="true"/, `${label[1]} must carry data-compact`);
        byLabel.set(label[1], block);
    }
    assert.deepEqual(
        [...byLabel.keys()].sort(),
        ['routes.moveDown', 'routes.moveUp', 'routes.tierDown', 'routes.tierUp'],
        '优先 uses 往前/往后, 轮询 uses 调高/调低'
    );

    for (const [label, block] of byLabel) {
        const cls = classNameOf(block, label);
        for (const token of ['flex', 'size-5', 'sm:size-4', 'text-xs', 'sm:text-[10px]', 'leading-none', 'hover:bg-muted', 'disabled:opacity-40']) {
            assert.ok(hasToken(cls, token), `${label} keeps ${token}`);
        }
        assert.match(block, /onClick=\{\(event\) => \{\s*event\.stopPropagation\(\);/, `${label} click must not select the node`);
    }

    // Direction semantics per mode: 优先 (smaller = earlier) and 轮询 (bigger = earlier)
    // point the same +/- glyphs at opposite bumps.
    assert.match(byLabel.get('routes.moveDown'), /bumpPriority\(1\)/, '优先 − moves down the order');
    assert.match(byLabel.get('routes.moveUp'), /bumpPriority\(-1\)/, '优先 + moves up the order');
    assert.match(byLabel.get('routes.tierDown'), /bumpPriority\(-1\)/, '轮询 − lowers the tier');
    assert.match(byLabel.get('routes.tierUp'), /bumpPriority\(1\)/, '轮询 + raises the tier');

    // Disabled guards stay at both ends of the range.
    assert.match(byLabel.get('routes.moveDown'), /disabled=\{!data\.targetId \|\| priority >= Number\.MAX_SAFE_INTEGER\}/);
    assert.match(byLabel.get('routes.moveUp'), /disabled=\{!data\.targetId \|\| priority <= 1\}/);
    assert.match(byLabel.get('routes.tierDown'), /disabled=\{!data\.targetId \|\| priority <= 1\}/);
    assert.match(byLabel.get('routes.tierUp'), /disabled=\{!data\.targetId \|\| priority >= Number\.MAX_SAFE_INTEGER\}/);
});

test('target card: the 轮询 numeric priority stays visible, the 优先 branch keeps its order label', () => {
    const fillFirst = sliceBetween(targetCard, '{data.fillFirst ? (', ') : data.spreadFamily ? (', 'fillFirst branch');
    const spread = sliceBetween(targetCard, ') : data.spreadFamily ? (', '// 兜底：spreadFamily = !fillFirst', 'spread branch');

    const numeric = /<span className="min-w-3\.5 text-center font-semibold text-foreground">\{priority\}<\/span>/;
    assert.match(spread, numeric, '轮询 shows the live tier number between − and +');
    assert.doesNotMatch(fillFirst, numeric, 'the number belongs to 轮询 only');
    assert.equal(occurrences(cards, 'min-w-3.5'), 1, 'exactly one numeric priority pill in the file');

    assert.match(fillFirst, /routes\.orderLabel/, '优先 keeps 第 N 个');
    assert.match(spread, /routes\.priorityLabel/, '轮询 keeps 优先级');
});

test('target card: mobile first column is 180px, desktop keeps minmax(84px)/minmax(96px)/auto', () => {
    const grid = targetCard.match(/'((?:grid )?grid-cols-\[[^']+)'/);
    assert.ok(grid, 'TargetFlowCard grid template must be a literal class string');
    const cls = grid[1];

    const desktop = 'grid-cols-[minmax(84px,1.1fr)_minmax(96px,1.4fr)_auto]';
    const mobile = 'max-md:grid-cols-[minmax(180px,1.1fr)_minmax(96px,1.4fr)_auto]';
    assert.ok(hasToken(cls, desktop), '>=768px keeps the original three columns');
    assert.ok(hasToken(cls, mobile), 'phones get a 180px first column');
    assert.equal(occurrences(cards, 'max-md:grid-cols-'), 1, 'only the target card moves its columns');

    // Arithmetic, in px. Node width comes from flow-layout (unchanged 430x68).
    const tgtW = Number(layout.match(/export const TGT_W = (\d+), TGT_H = (\d+);/)?.[1]);
    const tgtH = Number(layout.match(/export const TGT_W = (\d+), TGT_H = (\d+);/)?.[2]);
    assert.equal(tgtW, 430, 'node width stays 430');
    assert.equal(tgtH, 68, 'node height stays 68');

    const pad = 12; // px-3
    const gap = 12; // gap-3
    const content = tgtW - 2 * pad; // 406px of grid track space
    const first = 180;
    const modelMin = 96;
    const billingMin = 70; // 7 CJK glyphs at text-[10px] (按请求模型计费)
    assert.ok(first + modelMin + billingMin + 2 * gap <= content, `mobile minimums must fit ${content}px`);

    // First-column content: #32 (≈18) · (4) 优先级 (30) ⇄轮流 (32) + three gap-1 (12)
    // plus the stepper: ml-0.5 (2) + 20 + 2 + 14 … 14 + 2 + 20 (two size-5 buttons,
    // min-w-3.5 number, two gap-0.5) = 60.
    const labels = 18 + 4 + 30 + 32 + 3 * 4;
    const stepper = 2 + 20 + 2 + 14 + 2 + 20;
    assert.equal(stepper, 60, 'mobile stepper budget (two 20px buttons + 14px number + gaps)');
    assert.ok(labels + stepper <= first, `${labels + stepper}px of labels+stepper must fit the ${first}px column`);
});

// --------------------------- (c) canvas controls ----------------------------
test('canvas Controls: lifted above the mobile nav only when not fullscreen', () => {
    const controls = sliceBetween(canvas, '<Controls', '<ControlButton', 'Controls block');
    assert.match(controls, /className=\{cn\(/, 'Controls needs layout classes');

    const lift = "!canvasFullscreen && 'max-md:!bottom-[calc(5rem+env(safe-area-inset-bottom))]'";
    assert.ok(controls.includes(lift), 'mobile lift is guarded by the fullscreen state');
    assert.equal(occurrences(canvas, 'max-md:!bottom-['), 1, 'a single mobile bottom override');

    // Only a mobile-scoped, important bottom may be added: the upstream
    // .react-flow__panel.bottom { bottom: 0 } rule is unlayered, so a plain
    // utility would lose, and the desktop/fullscreen placement must not move.
    assert.doesNotMatch(canvas, /(^|["'\s])bottom-\[/m, 'no unprefixed bottom-[…] may exist');
    assert.match(canvas, /\? 'fixed inset-0 z-50 h-\[100dvh\] w-screen bg-background p-2 sm:p-4'/, 'fullscreen branch untouched');

    // Derive the clearance instead of comparing constants with themselves: the
    // Controls lift rem and the navbar bottom rem come from their calc() strings,
    // the dock box from the navbar's own h-11 / p-2 tokens (Tailwind n = n * 4px).
    const nav = read(NAVBAR);
    const navDock = nav.slice(nav.indexOf('aria-label="Main Navigation"'), nav.indexOf('</motion.nav'));
    const navCls = navDock.match(/"([^"]*p-\d[^"]*)"/)?.[1];
    const dockBtn = nav.match(/"relative z-20 flex ([^"]+)"/)?.[1];
    const dockH = Number(dockBtn?.match(/(?:^|\s)h-(\d+)(?=\s|$)/)?.[1]) * 4;
    const dockPad = Number(navCls?.match(/(?:^|\s)p-(\d+)(?=\s|$)/)?.[1]) * 4;
    const liftPx = Number(controls.match(/!bottom-\[calc\(([\d.]+)rem\+env/)?.[1]) * 16;
    const navPx = Number(navCls?.match(/bottom-\[calc\(([\d.]+)rem\+env/)?.[1]) * 16;
    assert.ok(liftPx >= navPx + dockH + 2 * dockPad + 2, `nav dock ${navPx}px + ${dockH}px + 2x${dockPad}px + borders must fit under the ${liftPx}px Controls lift (NaN = a token/class went missing)`);
});

test('canvas Controls: built-in +/- and custom buttons are compact on phones, untouched on desktop', () => {
    const controls = sliceBetween(canvas, '<Controls', '<ControlButton', 'Controls block');
    for (const token of ['max-md:[&_button]:min-h-0', 'max-md:[&_button]:min-w-0', 'max-md:[&_button]:!size-8'])
        assert.ok(controls.includes(token), `Controls needs ${token}`);
    // The reset must be mobile-scoped so md+ keeps React Flow's own geometry.
    assert.doesNotMatch(controls, /(^|["'\s])min-h-0/, 'no unscoped min-h-0 in the Controls className');
    // Each custom control button opts out on its own tag: read <Controls>…</Controls>
    // and every <ControlButton> block, order/format-agnostic; the Panel pills have their own test.
    const custom = [...sliceBetween(canvas, '<Controls', '</Controls>', 'Controls children').matchAll(/<ControlButton\b[\s\S]*?<\/ControlButton>/g)];
    assert.equal(custom.length, 2, 'both custom control buttons live inside Controls');
    for (const btn of custom) assert.match(btn[0], /data-compact="true"/, 'each custom control button opts out of the 44px hit area');
});

test('canvas top-right pills: fitAll / zoomReadable opt out and are h-8 on phones only', () => {
    const pill = (marker) => {
        const at = canvas.indexOf(marker);
        assert.notEqual(at, -1, `missing ${marker}`);
        const open = canvas.lastIndexOf('<button', at);
        const close = canvas.indexOf('</button>', at);
        assert.ok(open !== -1 && close > open, `${marker} must live in a native button`);
        return canvas.slice(open, close);
    };

    for (const marker of ['onClick={showAll}', 'onClick={focusReadable}']) {
        const block = pill(marker);
        const cls = classNameOf(block, marker);
        assert.match(block, /data-compact="true"/, `${marker} must opt out of the 44px mobile minimum`);
        for (const token of ['rounded-full', 'px-2.5', 'py-1', 'text-[11px]', 'hover:bg-muted', 'max-md:h-8']) {
            assert.ok(hasToken(cls, token), `${marker} keeps ${token}`);
        }
        assert.ok(!/(^|\s)h-\d/.test(cls), `${marker} must not pin a desktop height (padding-driven py-1)`);
    }
});

// ------------------------------- file budgets ------------------------------
test('file budgets: both mobile-edited components stay <= 500 physical lines, LF, no BOM', () => {
    for (const [file, source] of [[CARDS, cards], [CANVAS, canvas], [LAYOUT, layout]]) {
        const lines = physicalLines(source);
        assert.ok(lines <= 500, `${file} must stay within 500 physical lines (got ${lines})`);
    }
    // Only the two rewritten components are checked for EOL: flow-layout.ts is
    // intentionally untouched by this change.
    for (const [file, raw] of [[CARDS, cards], [CANVAS, canvas]]) {
        assert.ok(!raw.includes('\r'), `${file} must be LF-only`);
        assert.ok(!raw.startsWith('\uFEFF'), `${file} must be UTF-8 without BOM`);
    }
});
