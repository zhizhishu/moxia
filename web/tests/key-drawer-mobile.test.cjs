const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const dir = 'src/components/modules/key/components/';
const read = (file) => readFileSync(path.join(__dirname, '..', dir, file), 'utf8');
const flat = (tree) => Array.isArray(tree) ? tree.flatMap(flat)
    : tree?.props ? [tree, ...flat(tree.props.children)] : [];

function modelsHarness(mobile) {
    const available = Array.from({ length: 60 }, (_, i) => `fixture/model-${i}`);
    const stale = 'offline-' + 'x'.repeat(180);
    let models = [stale];
    const states = [];
    let cursor = 0;
    const { ModelsField } = load(dir + 'key-models-field.tsx', {
        react: {
            useId: () => 'fixture-list',
            useMemo: (make) => make(),
            useState: (initial) => {
                const i = cursor++;
                if (!(i in states)) states[i] = initial;
                return [states[i], (next) => { states[i] = next; }];
            },
        },
        'lucide-react': { ChevronDown: 'Down', Loader2: 'Loader', Search: 'Search' },
        'next-intl': { useTranslations: () => (k) => k },
        '@/api/endpoints/apikey': { useAPIKeyModels: () => ({ data: available, isLoading: false }) },
        '@/lib/utils': { cn: (...cls) => cls.filter(Boolean).join(' ') },
        '@/hooks/useIsMobile': { useIsMobile: () => mobile },
        '@/components/modules/user/components/ui-bits': { CheckMark: 'CheckMark', HelpTip: 'HelpTip', Seg: 'Seg' },
    });
    const render = () => {
        cursor = 0;
        const nodes = flat(ModelsField({ mode: 'only', models, onModels: (next) => { models = next; } }));
        return {
            rows: nodes.filter((n) => n.type === 'button' && typeof n.props['aria-pressed'] === 'boolean'),
            expand: nodes.find((n) => n.type === 'button' && n.props['aria-controls'] === 'fixture-list'),
            search: nodes.find((n) => n.type === 'input'),
            list: nodes.find((n) => n.props.id === 'fixture-list'),
        };
    };
    return { render, stale, selected: () => models };
}

test('phone: collapsed preview searches the complete catalogue, retains selections and stale names', () => {
    const { render, stale, selected } = modelsHarness(true);
    let view = render();
    assert.equal(view.rows.length, 8);
    assert.equal(view.expand.props['aria-expanded'], false);
    assert.equal(view.rows[0].key, stale);
    assert.equal(view.rows[0].props['aria-pressed'], true);
    assert.ok(flat(view.rows[0]).some((n) => n.props.children === 'modelGone'));
    assert.doesNotMatch(view.list.props.className, /(?:^|\s)(?:max-h-\S+|overflow-y-auto)(?=\s|$)/);
    view.search.props.onChange({ target: { value: ' MODEL-59 ' } });
    view = render();
    assert.deepEqual(view.rows.map((n) => n.key), ['fixture/model-59']);
    view.rows[0].props.onClick();
    assert.deepEqual(selected(), [stale, 'fixture/model-59']);
    view.search.props.onChange({ target: { value: '' } });
    view = render();
    view.expand.props.onClick();
    view = render();
    assert.equal(view.expand.props['aria-expanded'], true);
    assert.equal(view.rows.length, 61);
    assert.equal(view.rows.at(-1).props['aria-pressed'], true);
    view.rows[0].props.onClick();
    assert.deepEqual(selected(), ['fixture/model-59']);
    render().expand.props.onClick();
    assert.equal(render().rows.length, 8);
});

test('desktop: full bounded list still displays every choice without a disclosure', () => {
    const view = modelsHarness(false).render();
    assert.equal(view.rows.length, 61);
    assert.equal(view.expand, undefined);
    assert.match(view.list.props.className, /\bmd:max-h-\S+/, 'desktop list has a height limit');
    assert.match(view.list.props.className, /\bmd:overflow-y-auto\b/);
});

test('open phone frame follows a panning, shrinking keyboard; desktop has no size override', (t) => {
    const events = new EventTarget();
    const viewport = Object.assign(new EventTarget(), { height: 800, offsetTop: 0 });
    events.visualViewport = viewport;
    const oldWindow = Object.getOwnPropertyDescriptor(globalThis, 'window');
    Object.defineProperty(globalThis, 'window', { value: events, configurable: true });
    t.after(() => oldWindow ? Object.defineProperty(globalThis, 'window', oldWindow) : delete globalThis.window);
    let bounds = null;
    let effect;
    let mobile = true;
    const focused = [];
    const ref = { current: { querySelector: (selector) => ({ focus: (opts) => focused.push([selector, opts]) }) } };
    const { useKeyDialogFrame, useMobileDialogStyle } = load(dir + 'key-dialog-frame.ts', {
        react: { useRef: () => ref, useState: () => [bounds, (update) => { bounds = update(bounds); }], useEffect: (next) => { effect = next; } },
        '@/hooks/useIsMobile': { useIsMobile: () => mobile, isMobileViewport: () => mobile },
    });
    const frame = () => useKeyDialogFrame(true, true);
    const open = frame();
    assert.match(open.style.height, /100dvh/);
    const cleanup = effect();
    viewport.height = 337;
    viewport.dispatchEvent(new Event('resize'));
    viewport.offsetTop = 76;
    viewport.dispatchEvent(new Event('scroll'));
    const shown = frame();
    assert.match(shown.style.height, /337px/);
    assert.match(shown.style.height, /safe-area-inset-bottom/);
    assert.equal(shown.style.maxHeight, shown.style.height);
    assert.match(shown.style.top, /76px/);
    const userStyle = useMobileDialogStyle(true, '1rem');
    assert.match(userStyle.height, /337px/);
    assert.match(userStyle.top, /76px/);
    assert.match(userStyle.left, /max\(1rem,/);
    assert.match(shown.style.left, /max\(0\.5rem,/);
    assert.equal(useMobileDialogStyle(false, '1rem'), undefined);
    const focus = new Event('focus', { cancelable: true });
    shown.onOpenAutoFocus(focus);
    assert.equal(focus.defaultPrevented, true);
    assert.deepEqual(focused[0], ['[data-slot="dialog-title"]', { preventScroll: true }]);
    viewport.height = 800;
    viewport.offsetTop = 0;
    events.dispatchEvent(new Event('resize'));
    assert.deepEqual(bounds, { height: 800, top: 0 });
    cleanup();
    viewport.height = 400;
    for (const host of [viewport, events]) for (const type of ['resize', 'scroll']) host.dispatchEvent(new Event(type));
    assert.equal(bounds.height, 800, 'closed drawer has released its listeners');
    mobile = false;
    const desktop = frame();
    assert.equal(desktop.style, undefined);
    assert.equal(effect(), undefined);
    desktop.onOpenAutoFocus(new Event('focus', { cancelable: true }));
    assert.equal(focused.at(-1)[0], '[data-key-name]');
});

test('phone shell gives header, tabs and fields one scroll owner, with save outside it and 16px controls', () => {
    const drawer = read('key-drawer.tsx');
    const field = read('key-models-field.tsx');
    assert.match(drawer, /<DialogContent \{\.\.\.frame\}/);
    assert.match(drawer, /data-key-scroll className="[^"]*min-h-0[^"]*flex-auto overflow-y-auto[^"]*md:contents">\s*<DialogHead/);
    assert.match(drawer, /md:overflow-y-auto[^"]*">[\s\S]*?<ModelsField[\s\S]*?<ExpiryField[\s\S]*?<\/div>\s*<\/div>\s*\{\(!apiKey \|\| tab === 'settings'\) && \(\s*<div data-key-actions/);
    assert.match(drawer, /data-key-actions[\s\S]*?disabled=\{pending\} onClick=\{save\}/);
    assert.match(drawer, /<input data-key-name className=\{keyEditInputCls\}/);
    assert.match(drawer, /type="datetime-local"\s*className=\{cn\(keyEditInputCls, 'basis-full md:w-auto/);
    assert.match(read('bits.tsx'), /keyEditInputCls = cn\(inputCls, '[^']*min-w-0[^']*text-base[^']*md:text-sm/);
    assert.match(drawer, /inputMode="decimal" className="[^"]*min-h-0[^"]*text-base[^"]*md:text-sm/);
    assert.match(field, /type="search"[^\n]*className="[^"]*min-h-0[^"]*text-base[^"]*md:text-xs/);
    assert.match(field, /\[overflow-wrap:anywhere\] md:truncate/);
    assert.match(field, /max-md:min-h-11/);
});
