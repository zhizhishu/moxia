// Run from web/: node --test tests/mobile-css-layer.test.cjs
// (also picked up by `npm test` -> node --test tests/*.test.cjs)
//
// Pure source regression locks for the Team UI-1 mobile CSS contract. No TS
// loader, no build, no browser, no network: fs/path + node:test only, so it is
// safe to run on the Linux runner right after checkout.
//
//  (a) globals.css: the 44x44 hit-area @media block must live INSIDE @layer base
//      (base loses to utilities, so an explicit min-h-*/min-w-* still wins) and
//      every selector must carry the data-compact="true" opt-out without
//      dropping the checkbox/radio/range/color/hidden exclusions.
//  (b) Toolbar search slot + expanded shell: 44px tall on mobile, opaque/frosted
//      paint, viewport-bounded width, real 44x44 close target, desktop untouched.
//  (c) dialog.tsx: the built-in close button is a centered 44px mobile target and
//      DialogHeader reserves mobile-only right clearance for it.
//  (d) command-palette.tsx: dvh sizing on mobile, vh sizing on desktop, internal
//      scrolling kept.
//  (f) Five large dialogs: definite mobile height + intrinsic flex-auto scroll
//      bodies prevent WebKit collapse; desktop padding and transform-free DnD.
//  (g) Model list prices: mobile short labels, both price pairs unclipped, and
//      all three locales keep the compact and full label keys.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

const css = read('src/app/globals.css');
const toolbar = read('src/components/modules/toolbar/index.tsx');
const dialog = read('src/components/ui/dialog.tsx');
const palette = read('src/components/modules/command/command-palette.tsx');

// ------------------------------- source helpers ------------------------------
// Balanced-brace scanner. `open` may point at an at-rule prelude; the first "{"
// at/after it is the block opener. Braces inside comments and quoted strings are
// ignored, so nesting is resolved structurally instead of by regex luck.
function blockAt(source, open) {
    const start = source.indexOf('{', open);
    assert.notEqual(start, -1, `expected an opening brace after index ${open}`);
    let depth = 0;
    for (let i = start; i < source.length; i += 1) {
        const ch = source[i];
        if (ch === '/' && source[i + 1] === '*') {
            const close = source.indexOf('*/', i + 2);
            assert.notEqual(close, -1, 'unterminated CSS comment');
            i = close + 1;
            continue;
        }
        if (ch === '"' || ch === "'") {
            let j = i + 1;
            while (j < source.length && source[j] !== ch) j += source[j] === '\\' ? 2 : 1;
            i = j;
            continue;
        }
        if (ch === '{') depth += 1;
        else if (ch === '}') {
            depth -= 1;
            if (depth === 0) return { start, end: i, body: source.slice(start + 1, i) };
        }
    }
    throw new Error('unbalanced braces in CSS source');
}

// Every top-level occurrence of `atRule` with its balanced block.
function blocksOf(source, atRule) {
    const out = [];
    let from = 0;
    for (;;) {
        const at = source.indexOf(atRule, from);
        if (at === -1) return out;
        const { start, end } = blockAt(source, at);
        out.push({ at, start, end, body: source.slice(start + 1, end) });
        from = end + 1;
    }
}

// Split a selector list on commas that are not inside (), [] or a string.
function splitSelectors(list) {
    const out = [];
    let depth = 0;
    let current = '';
    for (const ch of list) {
        if (ch === '(' || ch === '[') depth += 1;
        else if (ch === ')' || ch === ']') depth -= 1;
        if (ch === ',' && depth === 0) {
            out.push(current.trim());
            current = '';
            continue;
        }
        current += ch;
    }
    if (current.trim()) out.push(current.trim());
    return out;
}

// The double-quoted string literal containing `marker`, plus its offset, so an
// assertion can prove WHICH element carries a class.
function dqLiteral(source, marker) {
    const at = source.indexOf(marker);
    assert.notEqual(at, -1, `source must contain "${marker}"`);
    const open = source.lastIndexOf('"', at);
    const close = source.indexOf('"', at + marker.length);
    assert.ok(open !== -1 && close > at, `"${marker}" must sit inside a double-quoted literal`);
    return { at, value: source.slice(open + 1, close) };
}

const hasToken = (cls, token) =>
    new RegExp(`(^|\\s)${token.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(\\s|$)`).test(cls);

// Every double-quoted class literal in a source, in file order.
const dqLiterals = (source) => [...source.matchAll(/"([^"\n]*)"/g)].map((match) => match[1]);

// The double-quoted class literal carrying EVERY identifying token. Class order is
// a formatting detail, so extraction keys on the tokens that identify the element
// instead of one exact ordered prefix; the caller still asserts the full contract.
function classLiteralWith(source, tokens, label) {
    const value = dqLiterals(source).find((cls) => tokens.every((token) => hasToken(cls, token)));
    assert.ok(value, `source must contain the ${label} class literal (tokens: ${tokens.join(' ')})`);
    return value;
}

// ------------------- (a) globals.css mobile hit-area layer -------------------
test('globals.css: the <40rem 44px hit-area block is nested inside @layer base', () => {
    const layers = blocksOf(css, '@layer base');
    assert.ok(layers.length >= 1, 'globals.css must declare @layer base');

    const owners = layers.filter((layer) => blocksOf(layer.body, '@media (width < 40rem)')
        .some((media) => /min-height:\s*44px/.test(media.body)));
    assert.equal(owners.length, 1, 'exactly one @layer base owns the <40rem hit-area block');

    const body = owners[0].body;
    const hits = blocksOf(body, '@media (width < 40rem)')
        .filter((media) => /min-height:\s*44px/.test(media.body));
    assert.equal(hits.length, 1, 'exactly one continuous <40rem hit-area @media block');
    const media = hits[0];
    assert.match(media.body, /min-height:\s*44px/, 'min-height 44px kept');
    assert.match(media.body, /min-width:\s*44px/, 'min-width 44px kept');
    assert.doesNotMatch(media.body, /!important/, 'no !important escape hatch');
    // Lands in the same layer as the existing mobile typography rule.
    const typography = blocksOf(body, '@media (width < 40rem)')
        .find((block) => /font-size:\s*16px/.test(block.body));
    assert.ok(typography, 'mobile 16px typography block keeps its layer and continuous breakpoint');
    assert.doesNotMatch(css, /max-width:\s*(?:639|640)px/, 'no legacy breakpoint gap');

    // No unlayered copy may survive: an unlayered rule would out-rank utilities
    // and re-freeze every min-h-36/32/28/20 control at 44px.
    let outside = css;
    for (let i = layers.length - 1; i >= 0; i -= 1) {
        outside = outside.slice(0, layers[i].at) + outside.slice(layers[i].end + 1);
    }
    assert.doesNotMatch(outside, /@media\s*\(width\s*<\s*40rem\)/, 'the mobile defaults must not be an unlayered @media block');
    assert.doesNotMatch(outside, /min-(?:height|width):\s*44px/, 'no stray unlayered 44px rule');
});

test('globals.css: each 44px selector keeps input exclusions plus a data-compact opt-out', () => {
    const layers = blocksOf(css, '@layer base');
    const owner = layers.find((layer) => blocksOf(layer.body, '@media (width < 40rem)')
        .some((media) => /min-height:\s*44px/.test(media.body)));
    assert.ok(owner, '<40rem hit-area block must live inside @layer base');

    const media = blocksOf(owner.body, '@media (width < 40rem)')
        .find((block) => /min-height:\s*44px/.test(block.body));
    const ruleOpen = media.body.indexOf('{');
    assert.notEqual(ruleOpen, -1, 'hit-area @media must contain a style rule');
    const selectorList = media.body.slice(0, ruleOpen).trim();
    const declarations = media.body.slice(ruleOpen + 1, media.body.indexOf('}', ruleOpen));
    assert.match(declarations, /min-height:\s*44px/);
    assert.match(declarations, /min-width:\s*44px/);

    const selectors = splitSelectors(selectorList);
    assert.equal(selectors.length, 9, 'the nine hit-area selectors are kept');

    const bases = ['button', '[role="button"]', '[role="tab"]', '[role="switch"]', '[role="combobox"]', 'summary', 'select', 'textarea'];
    for (const base of bases) {
        const hits = selectors.filter((sel) => sel === base || sel.startsWith(`${base}:`));
        assert.equal(hits.length, 1, `${base} must appear exactly once in the hit-area list`);
        assert.ok(
            hits[0].endsWith(':not([data-compact="true"])'),
            `${base} must end with the :not([data-compact="true"]) opt-out, got "${hits[0]}"`
        );
    }

    const inputSelector = selectors.find((sel) => sel.startsWith('input:'));
    assert.ok(inputSelector, 'text input selector must still exist');
    for (const excluded of ['hidden', 'checkbox', 'radio', 'range', 'color']) {
        assert.match(
            inputSelector,
            new RegExp(`:not\\(\\[type="${excluded}"\\]\\)`),
            `input selector must keep the ${excluded} exclusion`
        );
    }
    assert.ok(
        inputSelector.endsWith(':not([data-compact="true"])'),
        'input selector must end with the data-compact opt-out after its type exclusions'
    );
});

// --------------------- (b) Toolbar search slot and shell ---------------------
test('Toolbar search slot: 44x44 on mobile with h-9 w-9 desktop geometry intact', () => {
    // Keyed on the box tokens themselves, so a class reorder cannot shift the match.
    const slot = classLiteralWith(toolbar, ['relative', 'h-9', 'w-9', 'max-sm:h-11', 'max-sm:w-11'], 'search slot');
    assert.ok(hasToken(slot, 'h-9'), 'desktop slot height h-9 kept');
    assert.ok(hasToken(slot, 'w-9'), 'desktop slot width w-9 kept');
    assert.ok(hasToken(slot, 'max-sm:h-11'), 'mobile slot must be 44px tall');
    assert.ok(hasToken(slot, 'max-sm:w-11'), 'mobile slot must be 44px wide');
});

test('Toolbar expanded shell: mobile 44px height, frosted opaque paint, viewport-bound width', () => {
    // Identified by the placement + paint tokens unique to the expanded shell.
    const shell = classLiteralWith(toolbar, ['absolute', 'right-0', 'top-0', 'gap-2', 'max-sm:bg-popover/95', 'max-sm:backdrop-blur-md', 'max-sm:z-10'], 'expanded search shell');

    // >=640px geometry must stay exactly as before.
    assert.ok(hasToken(shell, 'h-9'), 'desktop shell height h-9 kept');
    assert.ok(hasToken(shell, 'px-3'), 'desktop shell padding kept');
    assert.ok(hasToken(shell, 'rounded-xl'), 'desktop radius kept');
    assert.ok(hasToken(shell, 'border'), 'desktop border kept');
    // Structure instead of one exact ordered prefix: the shell stays an absolutely
    // positioned, top-right anchored flex row with a 8px gap.
    for (const token of ['absolute', 'right-0', 'top-0', 'flex', 'items-center', 'gap-2']) {
        assert.ok(hasToken(shell, token), `expanded shell must keep its ${token} placement/structure`);
    }

    // Mobile shell: 44px tall, opaque + frosted, above content, never wider than
    // the viewport.
    assert.match(shell, /max-sm:h-11/, 'mobile shell must be 44px tall');
    assert.match(shell, /max-sm:bg-popover(?:\/\d{2,3})?(?=\s|$)/, 'mobile shell needs an opaque background paint');
    assert.match(shell, /max-sm:backdrop-blur-(?:sm|md|lg|xl)/, 'mobile shell needs a frosted backdrop');
    assert.ok(hasToken(shell, 'max-sm:shadow-sm'), 'mobile shell must keep the 8pt shadow-sm separation');
    assert.match(shell, /max-sm:z-\d+(?=\s|$)/, 'mobile shell needs explicit stacking');
    assert.match(
        shell,
        /max-sm:w-\[min\(calc\(100vw-2rem\),14rem\)\](?=\s|$)/,
        'mobile shell width must be constrained to the viewport'
    );

    // Every added paint/stacking token is mobile scoped, so desktop is untouched.
    for (const unprefixed of ['bg-', 'backdrop-blur-', 'shadow-', 'z-']) {
        assert.ok(
            !new RegExp(`(^|\\s)${unprefixed.replace(/[-]/g, '\\-')}`).test(shell),
            `no unprefixed ${unprefixed}* may be added to the shell`
        );
    }
});

test('Toolbar search input: shrinks inside the narrow mobile shell, desktop sm sizing kept', () => {
    const input = dqLiteral(toolbar, 'bg-transparent text-base outline-none placeholder:text-muted-foreground').value;
    assert.match(input, /max-sm:min-w-0(?=\s|$)/, 'input must be allowed to shrink below its content width');
    assert.match(input, /max-sm:flex-1(?=\s|$)/, 'mobile input must take the remaining shell width');
    assert.match(input, /max-sm:w-0(?=\s|$)/, 'mobile base width must collapse instead of forcing overflow');
    assert.ok(hasToken(input, 'sm:w-20'), 'desktop sm width kept');
    assert.ok(hasToken(input, 'sm:text-sm'), 'desktop sm font size kept');
    assert.ok(hasToken(input, 'text-base'), '16px mobile font kept (no iOS focus zoom)');
});

test('Toolbar search close: centered real 44px mobile target, reset behavior untouched', () => {
    const resetAt = toolbar.indexOf("setExpandedSearchItem(null)");
    assert.notEqual(resetAt, -1, 'close handler must still collapse the search shell');
    const tagOpen = toolbar.lastIndexOf('<button', resetAt);
    const tagEnd = toolbar.indexOf('</button>', resetAt);
    const tag = toolbar.slice(tagOpen, tagEnd);

    assert.match(tag, /setSearchTerm\(toolbarItem, ''\)/, 'close must still clear the search term');
    assert.doesNotMatch(tag, /data-compact/, 'the close control must stay a real target, not opt out');

    const cls = classLiteralWith(tag, ['rounded', 'shrink-0', 'text-muted-foreground', 'max-sm:size-11'], 'search close button');
    assert.match(cls, /max-sm:inline-flex/, 'mobile close must center its icon in a box');
    assert.match(cls, /max-sm:items-center/);
    assert.match(cls, /max-sm:justify-center/);
    assert.match(cls, /max-sm:size-11(?=\s|$)/, 'mobile close target must be 44x44 (size-11)');
    assert.ok(hasToken(cls, 'p-1'), 'desktop close padding p-1 (4px) kept');
});

// ------------------------ (c) Dialog close button ----------------------------
test('dialog.tsx: built-in close is a centered 44px mobile target, desktop box unchanged', () => {
    const guard = dialog.indexOf('showCloseButton && (');
    assert.notEqual(guard, -1, 'built-in close button branch must exist');
    const tagOpen = dialog.indexOf('<DialogPrimitive.Close', guard);
    const tagEnd = dialog.indexOf('>', tagOpen);
    assert.ok(tagOpen !== -1 && tagEnd > tagOpen, 'close element must be a single tag');
    const tag = dialog.slice(tagOpen, tagEnd);
    assert.match(tag, /data-slot="dialog-close"/, 'centering must be on the close button itself');

    const cls = dqLiteral(tag, 'absolute top-4 right-4').value;
    assert.match(cls, /max-sm:inline-flex/, 'mobile close must be a flex box');
    assert.match(cls, /max-sm:items-center/);
    assert.match(cls, /max-sm:justify-center/);
    assert.match(cls, /max-sm:size-11(?=\s|$)/, 'mobile close target must be 44x44');

    // >=640px placement and paint stay byte-identical.
    assert.ok(hasToken(cls, 'absolute'), 'desktop positioning kept');
    assert.ok(hasToken(cls, 'top-4') && hasToken(cls, 'right-4'), 'desktop corner offset kept');
    assert.ok(hasToken(cls, 'rounded-xs') && hasToken(cls, 'opacity-70'), 'desktop paint kept');
    assert.match(cls, /\[&_svg:not\(\[class\*='size-'\]\)\]:size-4/, 'desktop icon sizing rule kept');
    assert.ok(!/(^|\s)size-\d+(\s|$)/.test(cls), 'no unprefixed size-* may be added to the desktop close box');
    assert.ok(!/(^|\s)h-\d+(\s|$)/.test(cls), 'no unprefixed h-* may be added to the desktop close box');
});

test('dialog.tsx: DialogHeader reserves mobile-only right clearance for the close target', () => {
    const headerAt = dialog.indexOf('function DialogHeader');
    const footerAt = dialog.indexOf('function DialogFooter');
    assert.ok(headerAt !== -1 && footerAt > headerAt, 'DialogHeader must exist before DialogFooter');
    const headerSrc = dialog.slice(headerAt, footerAt);
    const cls = dqLiteral(headerSrc, 'text-center sm:text-left').value;

    assert.ok(hasToken(cls, 'text-center'), 'centered mobile heading kept');
    assert.ok(hasToken(cls, 'sm:text-left'), 'desktop left alignment kept');

    const clearance = cls.match(/max-sm:pr-(\d+(?:\.\d+)?)(?=\s|$)/);
    assert.ok(clearance, 'DialogHeader needs a mobile-only right padding token');
    // Tailwind spacing scale: n * 0.25rem = n * 4px.
    assert.ok(
        Number(clearance[1]) * 4 >= 44,
        `${clearance[0]} (${Number(clearance[1]) * 4}px) must clear the 44px close button`
    );
    assert.ok(!/(^|\s)pr-\d/.test(cls), 'clearance must stay mobile-scoped so >=640px padding is unchanged');

    // DialogContent padding (mobile p-4 / desktop sm:p-6) must not be touched.
    const content = dqLiteral(dialog, 'bg-background data-[state=open]:animate-in').value;
    assert.ok(hasToken(content, 'p-4'), 'mobile content padding kept');
    assert.ok(hasToken(content, 'sm:p-6'), 'desktop content padding kept');
});

// ------------------------------ (d) Palette ---------------------------------
test('command-palette: dvh sizing on mobile, vh desktop sizing and internal scrolling kept', () => {
    const sized = dqLiteral(palette, 'fixed left-1/2 top-[');
    const cls = sized.value;

    assert.match(cls, /(^|\s)top-\[8dvh\](?=\s|$)/, 'mobile top offset must use dvh');
    assert.match(cls, /(^|\s)max-h-\[85dvh\](?=\s|$)/, 'mobile max height must use dvh');
    assert.ok(!/(^|\s)top-\[8vh\]/.test(cls), 'viewport-unit top offset must be gone');
    assert.ok(!/(^|\s)max-h-\[85vh\]/.test(cls), 'viewport-unit max height must be gone');

    // Desktop (>=640px) keeps its original vh values.
    assert.match(cls, /sm:top-\[12vh\](?=\s|$)/, 'desktop top offset kept');
    assert.match(cls, /sm:max-h-\[70vh\](?=\s|$)/, 'desktop max height kept');

    // Structure + scrolling contract unchanged.
    assert.ok(hasToken(cls, 'flex') && hasToken(cls, 'flex-col'), 'palette stays a flex column');
    assert.ok(hasToken(cls, 'overflow-hidden'), 'outer overflow clipping kept');
    assert.ok(hasToken(cls, 'w-[calc(100vw-1.5rem)]'), 'mobile width kept');
    assert.match(cls, /-translate-x-1\/2/, 'centering kept');

    const contentOpen = palette.lastIndexOf('<DialogPrimitive.Content', sized.at);
    const previousClose = palette.lastIndexOf('</DialogPrimitive.Content>', sized.at);
    assert.ok(contentOpen !== -1 && contentOpen > previousClose, 'sizing must live on the palette Content element');
    assert.match(palette, /min-h-0 flex-1 overflow-y-auto/, 'list keeps the internal scroll viewport');
    assert.match(palette, /overscroll-contain/, 'list keeps overscroll containment');
});

// ------------------- (e) Remaining non-user mobile UI gaps -------------------
test('risk-rules: the table scroll wrapper contains absolutely positioned sr-only content', () => {
    const rules = read('src/components/modules/risk-audit/risk-rules.tsx');
    const wrapper = rules.match(/<div className="([^"]+)">\s*<table\b/);
    assert.ok(wrapper, 'rules table must have its own scroll wrapper');
    assert.ok(hasToken(wrapper[1], 'relative'), 'sr-only content must be positioned inside the scroll wrapper');
    assert.ok(hasToken(wrapper[1], 'overflow-x-auto'), 'table must keep its internal horizontal scrolling');
});

test('key-family-picker: the protocol toggles use an equal-width two-column grid', () => {
    // B2 把「能用的协议」这一段从 key-drawer 抽成了 KeyFamilyPicker：几何契约跟着搬家，
    // 抽屉这边只留接入断言（抽出去不等于可以从不界面上消失）。
    const picker = read('src/components/modules/key/components/key-family-picker.tsx');
    const drawer = read('src/components/modules/key/components/key-drawer.tsx');
    assert.match(drawer, /import \{ KeyFamilyPicker[^}]*\} from '\.\/key-family-picker'/, 'drawer imports the extracted picker');
    assert.match(drawer, /<KeyFamilyPicker\b[^>]*\bmode=\{draft\.familyMode\}[^>]*\bonChange=\{changeFamilies\}/, 'drawer still renders the picker bound to its draft');
    const wrapper = picker.match(/<div className="([^"]+)">\s*\{KEY_FAMILIES\.map\(/);
    assert.ok(wrapper, 'protocol toggles must have their own container');
    assert.ok(hasToken(wrapper[1], 'grid'), 'protocol container must stay a grid');
    assert.ok(hasToken(wrapper[1], 'gap-2'), 'protocol container must keep gap-2');
    // Two columns of full-width chips, or a four-column grid whose chips span two:
    // both render an even two-up layout, so either structure satisfies the contract.
    const twoUp = hasToken(wrapper[1], 'grid-cols-2');
    const fourUp = hasToken(wrapper[1], 'grid-cols-4');
    assert.ok(twoUp || fourUp, 'protocol container must keep an even column grid (grid-cols-2 or grid-cols-4)');
    if (fourUp) {
        const families = picker.slice(picker.indexOf('{KEY_FAMILIES.map('));
        const chips = [...families.matchAll(/className=\{cn\(chip, '([^']+)'/g)].map((match) => match[1]);
        assert.ok(chips.length > 0, 'protocol chips must live inside the family grid');
        for (const cls of chips) {
            assert.ok(hasToken(cls, 'col-span-2'), `grid-cols-4 protocol chips must span two columns, got "${cls}"`);
        }
    }
    assert.ok(!hasToken(wrapper[1], 'flex') && !hasToken(wrapper[1], 'flex-wrap'), 'protocols must not fall back to uneven flex rows');
});

test('morphing-dialog: mobile close is centered and the log desktop close stays hidden', () => {
    const morphing = read('src/components/ui/morphing-dialog.tsx');
    const closeAt = morphing.indexOf('function MorphingDialogClose(');
    assert.notEqual(closeAt, -1, 'shared close component must exist');
    const close = morphing.slice(closeAt).match(/className=\{cn\('([^']+)', className\)\}/);
    assert.ok(close, 'shared close defaults must be merged before caller classes');
    for (const token of ['max-sm:inline-flex', 'max-sm:size-11', 'max-sm:items-center', 'max-sm:justify-center']) {
        assert.ok(hasToken(close[1], token), `mobile close must keep ${token}`);
    }
    for (const token of ['absolute', 'top-6', 'right-6']) {
        assert.ok(hasToken(close[1], token), `desktop close must keep ${token}`);
    }

    const item = read('src/components/modules/log/Item.tsx');
    const desktopClose = item.match(/<MorphingDialogClose\s+className="([^"]*\bmax-md:hidden\b[^"]*)"\s*\/>/);
    assert.ok(desktopClose, 'log detail must retain its desktop-only close button');
    assert.ok(hasToken(desktopClose[1], 'max-sm:hidden'), 'caller must override max-sm:inline-flex to prevent a duplicate mobile close');
});

// --------------------- (f) WebKit large-dialog sizing ------------------------
const largeDialogs = [
    // 方案 1B 抽出用户头部，新增第七页签仍须留在 485 行以内。
    ['user/components/users-mutate-drawer.tsx', 485],
    ['prompt/rule-editor.tsx', 509],
    ['access-plan/components/route-request-dialog.tsx', 500],
    ['key/components/key-drawer.tsx', 500],
    ['risk-audit/rule-dialog.tsx', 500],
];

for (const [file, cap] of largeDialogs) {
    test(`${file}: definite mobile shell and intrinsic scroll basis prevent WebKit collapse`, () => {
        const source = read(`src/components/modules/${file}`);
        const shell = source.match(/<DialogContent\b[^>]*\bclassName="([^"]+)"/);
        assert.ok(shell, 'sizing must live on DialogContent itself');
        for (const token of [
            'top-0', 'right-0', 'bottom-0', 'left-0', 'm-auto', 'translate-none',
            'flex', 'flex-col', 'overflow-hidden', 'p-0', 'sm:p-0',
            'h-[calc(100dvh-2rem)]', 'max-h-[calc(100dvh-2rem)]',
            'sm:h-fit', 'sm:max-h-[calc(100dvh-3rem)]',
        ]) {
            assert.ok(hasToken(shell[1], token), `DialogContent must keep ${token}`);
        }
        assert.ok(!hasToken(shell[1], 'h-fit'), 'mobile height must be definite, not fit-content');
        assert.doesNotMatch(
            shell[1], /(?:^|\s)(?:\S*:)?-?(?:translate-[xy]-\S+|transform(?:-\S+)?)(?=\s|$)/,
            'centering must not introduce a transformed ancestor for fixed-position DnD'
        );

        const scrolls = [...source.matchAll(/className="([^"]*\boverflow-y-auto\b[^"]*)"/g)];
        assert.ok(scrolls.length > 0, 'dialog must retain an internal scroll viewport');
        const bodies = scrolls.filter((match) => hasToken(match[1], 'min-h-0'));
        assert.ok(bodies.length > 0, 'at least one shrinking middle body must exist');
        for (const scroll of scrolls) {
            assert.ok(!hasToken(scroll[1], 'flex-1'), 'no scroll viewport may use zero-percent flex basis');
        }
        for (const body of bodies) {
            assert.ok(hasToken(body[1], 'flex-auto'), 'middle body needs intrinsic flex-basis:auto on desktop Safari too');
        }
        if (file.includes('route-request-dialog')) {
            assert.ok(bodies.some((body) => hasToken(body[1], 'grid')), 'route body remains a grid flex item');
        }
        const lines = source.split('\n').length - Number(source.endsWith('\n'));
        assert.ok(lines <= cap, `${file} must stay within ${cap} lines`);
    });
}

test('user drawer: seven full mobile sections and compact single-line desktop tabs', () => {
    const source = read('src/components/modules/user/components/users-mutate-drawer.tsx');
    const order = source.match(/const TAB_ORDER = \[([^\]]+)\] as const/);
    assert.ok(order, 'mobile and desktop must share the same tab order');
    assert.deepEqual([...order[1].matchAll(/'([^']+)'/g)].map((match) => match[1]),
        ['profile', 'keys', 'period', 'usage', 'limits', 'access', 'client']);
    assert.match(source, /<SelectTrigger\b[^>]*aria-label=\{t\('drawer\.tabs'\)\}[^>]*min-h-11/);
    assert.match(source, /<SelectItem\b[^>]*className="min-h-11"/);
    assert.match(source, /<Seg\b[^>]*glide[^>]*lg:inline-grid[^>]*itemClassName="md:px-2"/);
    assert.match(source, /<div className="w-full min-w-0 lg:hidden">\s*<Select value=\{tab\}/);
    assert.doesNotMatch(source, /<select\b/);
});
// ---------------------- (g) Mobile model price list --------------------------
test('model list: mobile short labels and both price pairs remain readable without clipping', () => {
    const source = read('src/components/modules/model/Item.tsx');
    const start = source.indexOf(') : isListLayout ? (');
    const end = source.indexOf(') : (', start + 1);
    assert.ok(start !== -1 && end > start, 'list price branch must remain distinct from the grid');
    const list = source.slice(start, end);
    const classes = [...list.matchAll(/className="([^"]+)"/g)].map((match) => match[1]);
    const block = classes[0];
    for (const token of [
        'flex', 'flex-col', 'gap-0.5', 'text-xs', 'text-muted-foreground',
        'sm:flex-row', 'sm:flex-wrap', 'sm:items-center', 'sm:gap-2', 'sm:text-sm',
    ]) {
        assert.ok(hasToken(block, token), `list price block must keep ${token}`);
    }
    for (const cls of classes) {
        for (const token of ['overflow-hidden', 'overflow-x-auto', 'whitespace-nowrap', 'truncate']) {
            assert.ok(!hasToken(cls, token), `mobile prices must not use ${token}`);
        }
    }
    for (const key of ['inputCache', 'outputCache']) {
        const short = list.match(new RegExp(`<span\\s+className="([^"]+)"[^>]*>\\s*\\{t\\('card\\.${key}Short'\\)\\}`));
        const full = list.match(new RegExp(`<span\\s+className="([^"]+)"[^>]*>\\s*\\{t\\('card\\.${key}'\\)\\}`));
        assert.ok(short && hasToken(short[1], 'sm:hidden'), `${key} short label must render on mobile`);
        assert.ok(full && hasToken(full[1], 'hidden') && hasToken(full[1], 'sm:inline'), `${key} full label must render on desktop`);
    }
    for (const field of ['input', 'cache_read', 'output', 'cache_write']) {
        assert.ok(list.includes(`shown.${field}.toFixed(2)`), `${field} price must remain visible`);
    }
    assert.ok(list.includes("t('card.placeholder')"), 'library placeholder hint must remain available');
    const lines = source.split('\n').length - Number(source.endsWith('\n'));
    assert.ok(lines <= 500, 'model Item must stay within 500 lines');
});

test('model card: all locales provide mobile short labels without replacing desktop labels', () => {
    const expected = {
        zh_hans: ['入/缓', '出/写'],
        zh_hant: ['入/快', '出/寫'],
        en: ['In/C', 'Out/W'],
    };
    for (const [locale, [input, output]] of Object.entries(expected)) {
        const card = JSON.parse(read(`public/locale/${locale}.json`)).model.card;
        assert.equal(card.inputCacheShort, input, `${locale}: compact input/cache label`);
        assert.equal(card.outputCacheShort, output, `${locale}: compact output/write label`);
        for (const key of ['inputCache', 'outputCache']) {
            assert.equal(typeof card[key], 'string', `${locale}: desktop ${key} remains`);
            assert.ok(card[key].trim(), `${locale}: desktop ${key} is not empty`);
        }
    }
});
