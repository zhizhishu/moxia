// Run from web/: node --test tests/track7-layout-and-modules.test.cjs
//
// Fix Track 7 — layout / usage / dashboard / settings slice:
//   - container-based 1/2/3 grid calibration for channel + model
//   - Y-axis money ticks (concise >=1, 2–4 decimals <1)
//   - dashboard custom range rejects a start year before 2000 (backend parity)
//   - settings tabs wrap into aligned 44px rows at 390px
//   - usage mobile cards replace the nine-column table below md, date/group
//     controls are real 44px targets
// Pure source contracts where a full component load would need the whole
// store/query mock graph; VirtualizedGrid and both list pages are executed.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');
const moduleFile = (rel) => `src/components/modules/${rel}`;
const physicalLines = (code) => code.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n').length;
const cn = (...args) => args.filter(Boolean).join(' ');
const jsx = (type, props) => ({ type, props });
const JSX_RUNTIME = { jsx, jsxs: jsx, Fragment: 'Fragment' };

function find(node, pred, out = []) {
    if (Array.isArray(node)) { node.forEach((child) => find(child, pred, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (pred(node)) out.push(node);
    find(node.props?.children, pred, out);
    return out;
}

function reactStubs() {
    return {
        useState: (initial) => [typeof initial === 'function' ? initial() : initial, () => {}],
        useEffect: () => {},
        useMemo: (fn) => fn(),
        useCallback: (fn) => fn,
        useRef: (initial) => ({ current: initial }),
        useId: () => ':r0:',
    };
}

function loadVirtualizedGrid() {
    return load('src/components/common/VirtualizedGrid.tsx', {
        react: reactStubs(),
        '@tanstack/react-virtual': {
            useVirtualizer: () => ({ getVirtualItems: () => [], getTotalSize: () => 0, measureElement: () => {} }),
        },
        '@/lib/utils': { cn },
    });
}

// A tiny stateful hook harness: lets the real VirtualizedGrid component render,
// attach its callback ref and re-render after a measured width, without React DOM.
function mountVirtualizedGrid({ items, scrollerRef }) {
    const slots = [];
    let cursor = 0;
    let virtualizerOptions = null;
    const sameDeps = (a, b) => Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((value, i) => Object.is(value, b[i]));
    const react = {
        useState(initial) {
            const i = cursor++;
            if (!slots[i] || slots[i].kind !== 'state') {
                slots[i] = { kind: 'state', value: typeof initial === 'function' ? initial() : initial };
            }
            return [slots[i].value, (next) => { slots[i].value = typeof next === 'function' ? next(slots[i].value) : next; }];
        },
        useRef(initial) {
            const i = cursor++;
            if (!slots[i] || slots[i].kind !== 'ref') slots[i] = { kind: 'ref', value: { current: initial } };
            return slots[i].value;
        },
        useCallback(fn, deps) {
            const i = cursor++;
            if (!slots[i] || slots[i].kind !== 'callback' || !sameDeps(slots[i].deps, deps)) {
                slots[i] = { kind: 'callback', value: fn, deps };
            }
            return slots[i].value;
        },
        useMemo(fn) { cursor++; return fn(); },
        useEffect(fn) { const i = cursor++; slots[i] = { kind: 'effect', value: fn }; },
    };
    const { VirtualizedGrid } = load('src/components/common/VirtualizedGrid.tsx', {
        react,
        // Keep the mount harness on the same deterministic JSX runtime used by the
        // other component loads in this file; ref stays an ordinary prop either way.
        'react/jsx-runtime': JSX_RUNTIME,
        '@tanstack/react-virtual': {
            useVirtualizer: (options) => {
                virtualizerOptions = options;
                return {
                    getVirtualItems: () => (options.count > 0 ? [{ index: 0, key: 'row-0', start: options.scrollMargin ?? 0 }] : []),
                    getTotalSize: () => options.count * 100,
                    measureElement: () => {},
                };
            },
        },
        '@/lib/utils': { cn },
    });
    const props = {
        items,
        columns: { default: 1, xs: 2, md: 3 },
        estimateItemHeight: 100,
        getItemKey: (item) => item.id,
        renderItem: () => null,
        scrollerRef,
    };
    return {
        VirtualizedGrid,
        props,
        render() {
            cursor = 0;
            return VirtualizedGrid(props);
        },
        runEffects() {
            for (const slot of slots) {
                if (slot?.kind === 'effect') slot.value();
            }
        },
        get virtualizerOptions() { return virtualizerOptions; },
    };
}

const scrollerOf = (tree) => find(tree, (node) =>
    typeof node.props?.className === 'string' && node.props.className.includes('overflow-y-auto'))[0];
const gridColumnsOf = (tree) => find(tree, (node) => typeof node.props?.style?.gridTemplateColumns === 'string')[0]?.props.style.gridTemplateColumns;

test('VirtualizedGrid derives 1/2/3 columns from its own container width, not the viewport', () => {
    const { getColumnsForWidth } = loadVirtualizedGrid();
    const columns = { default: 1, xs: 2, md: 3 }; // channel/model share this calibration
    const expectations = [
        [0, 1], [390, 1], [559, 1],             // <560: one full-width card
        [560, 2], [700, 2], [839, 2],           // 560–839: two cards
        [840, 3], [900, 3], [1019, 3], [1020, 3], [1440, 3], // >=840: stable three
    ];
    for (const [width, expected] of expectations) {
        assert.equal(getColumnsForWidth(width, columns), expected, `container ${width}px`);
    }
    // 900–1020 container with the shared 16px gap must land at 280–330px cards.
    for (const width of [900, 960, 1020]) {
        const card = (width - 2 * 16) / 3;
        assert.ok(card >= 280 && card <= 330, `${width}px container -> ${card.toFixed(1)}px card`);
    }
    // List layout callers (log) keep a single column at every width.
    for (const width of [390, 900, 1440]) {
        assert.equal(getColumnsForWidth(width, { default: 1 }), 1);
    }
});

function renderModelPage() {
    const model = { name: 'gpt-x', source: 'manual', input: 1, output: 2, cache_read: 0.5, cache_write: 0.25, per_call: 0 };
    const { Model } = load('src/components/modules/model/index.tsx', {
        react: reactStubs(),
        '@/api/endpoints/model': { useModelList: () => ({ data: [model] }) },
        '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: [] }) },
        './plan-pricing-bar': { PlanPricingBar: 'PlanPricingBar' },
        './Item': { ModelItem: 'ModelItem' },
        './PriceCatalog': { ModelPriceCatalog: 'ModelPriceCatalog' },
        '@/components/modules/toolbar': {
            useSearchStore: (selector) => selector({ getSearchTerm: () => '' }),
            useToolbarViewOptionsStore: (selector) => selector({
                getLayout: () => 'grid', getSortOrder: () => 'asc', modelFilter: 'all',
            }),
        },
        '@/components/common/VirtualizedGrid': { VirtualizedGrid: 'VirtualizedGrid' },
        'next-intl': { useTranslations: () => (key) => key },
    });
    return Model();
}

function renderChannelPage() {
    const channel = { raw: { id: 1, name: 'relay-a', enabled: true }, formatted: {} };
    const { Channel } = load('src/components/modules/channel/index.tsx', {
        '@/hooks/useIsMobile': { useIsMobile: () => false },
        react: reactStubs(),
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/channel': {
            useChannelList: () => ({ data: [channel] }),
            useChannelRPMs: () => ({ data: [] }),
            channelRPMOf: () => 0,
        },
        '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: [] }) },
        './Card': { Card: 'Card' },
        '@/components/modules/logo': { __esModule: true, default: 'Logo' },
        '@/components/modules/toolbar': {
            Toolbar: 'Toolbar',
            useSearchStore: (selector) => selector({ getSearchTerm: () => '' }),
            useToolbarViewOptionsStore: (selector) => selector({
                getLayout: () => 'grid', getSortField: () => 'id', getSortOrder: () => 'asc', channelFilter: 'all',
            }),
        },
        '@/components/common/VirtualizedGrid': { VirtualizedGrid: 'VirtualizedGrid' },
        '@/components/common/PillTabButton': { PillTabButton: 'PillTabButton' },
        './channel-utils': {
            CHANNEL_ENDPOINT_FAMILIES: [{ id: 'claude', shortLabel: 'Claude' }],
            filterChannel: () => true,
            getChannelEndpointFamily: () => ({ id: 'claude' }),
        },
    });
    return Channel();
}

test('VirtualizedGrid renders a deterministic default, then measures its own element before paint', () => {
    const previousWindow = global.window;
    const previousResizeObserver = global.ResizeObserver;
    const observed = [];
    global.window = { innerWidth: 1440 };
    global.ResizeObserver = class {
        constructor(callback) { this.callback = callback; this.el = null; observed.push(this); }
        observe(el) { this.el = el; }
        disconnect() { this.disconnected = true; }
    };
    try {
        const scrollerRef = { current: null };
        const items = Array.from({ length: 3 }, (_, i) => ({ id: String(i) }));
        const h = mountVirtualizedGrid({ items, scrollerRef });
        const tree = h.render();
        assert.equal(gridColumnsOf(tree), 'repeat(1, minmax(0, 1fr))', 'initial render ignores window.innerWidth');
        const scroller = scrollerOf(tree);
        assert.ok(scroller, 'non-virtual scroller path mounts');
        const attach = scroller.props.ref;
        const el = { clientWidth: 559 };
        attach(el);
        assert.equal(scrollerRef.current, el, 'scrollerRef receives the same element');
        h.runEffects();
        assert.equal(observed.length, 1, 'ResizeObserver is still attached by the effect');
        assert.equal(observed[0].el, el);
        let next = h.render();
        assert.equal(scrollerOf(next).props.ref, attach, 'callback ref identity stays stable');
        assert.equal(gridColumnsOf(next), 'repeat(1, minmax(0, 1fr))', '559px -> 1 column');
        for (const [width, columns] of [[560, 2], [839, 2], [840, 3], [900, 3], [1020, 3]]) {
            el.clientWidth = width;
            attach(el);
            next = h.render();
            assert.equal(gridColumnsOf(next), `repeat(${columns}, minmax(0, 1fr))`, `${width}px -> ${columns} columns`);
        }
        el.clientWidth = 839;
        observed[0].callback();
        next = h.render();
        assert.equal(gridColumnsOf(next), 'repeat(2, minmax(0, 1fr))', 'observer resize still updates columns');
        attach(null);
        assert.equal(scrollerRef.current, null, 'detach still clears scrollerRef');
    } finally {
        global.window = previousWindow;
        global.ResizeObserver = previousResizeObserver;
    }
});

test('channel filters share the actual scrollport; wrapped filters do not shift virtual rows twice', () => {
    const saved = global.ResizeObserver;
    const watched = [];
    let resize;
    global.ResizeObserver = class {
        constructor(fn) { resize = fn; }
        observe(el) { watched.push(el); }
        disconnect() {}
    };
    try {
        for (const count of [80, 81]) {
            const h = mountVirtualizedGrid({ items: Array.from({ length: count }, (_, id) => ({ id })) });
            h.props.header = 'filter controls';
            const tree = h.render();
            const port = scrollerOf(tree);
            const header = find(port, node => node.props?.['data-grid-header'])[0];
            const measured = { offsetHeight: 232 };
            header.props.ref.current = measured;
            port.props.ref({ clientWidth: 358 });
            h.runEffects();
            assert.ok(watched.includes(measured));
            for (const height of [232, 420, 136]) {
                measured.offsetHeight = height;
                resize();
                const view = h.render();
                assert.equal(h.virtualizerOptions.scrollMargin, height);
                assert.equal(h.virtualizerOptions.count, count);
                const row = find(view, node => node.props?.['data-index'] === 0)[0];
                if (count === 81) assert.equal(row.props.style.transform, 'translateY(0px)');
                else assert.equal(row, undefined);
            }
            h.props.header = null;
            h.render();
            assert.equal(h.virtualizerOptions.scrollMargin, 0, 'desktop has no filter offset');
        }
    } finally { global.ResizeObserver = saved; }
});

test('VirtualizedGrid mounts the virtual path and keeps scrollerRef attached', () => {
    const scrollerRef = { current: null };
    const items = Array.from({ length: 81 }, (_, i) => ({ id: String(i) }));
    const h = mountVirtualizedGrid({ items, scrollerRef });
    const tree = h.render();
    const scroller = scrollerOf(tree);
    assert.ok(scroller, 'virtual scroller path mounts');
    const attach = scroller.props.ref;
    const el = { clientWidth: 900 };
    attach(el);
    assert.equal(scrollerRef.current, el);
    const next = h.render();
    assert.equal(h.virtualizerOptions.count, 27, '81 items at 3 columns -> 27 virtual rows');
    assert.equal(gridColumnsOf(next), 'repeat(3, minmax(0, 1fr))');
    assert.equal(scrollerOf(next).props.ref, attach);
    // The log caller keeps its list layout / single-column contract.
    const logPage = read('src/components/modules/log/log-request-page.tsx');
    assert.match(logPage, /layout="list" columns=\{\{ default: 1 \}\}/);
});

test('channel and model pages both opt into the shared 1/2/3 container grid', () => {
    const expected = { default: 1, xs: 2, md: 3 };
    const modelGrid = find(renderModelPage(), (node) => node.type === 'VirtualizedGrid');
    assert.equal(modelGrid.length, 1);
    assert.deepEqual(modelGrid[0].props.columns, expected);
    const channelGrid = find(renderChannelPage(), (node) => node.type === 'VirtualizedGrid');
    assert.equal(channelGrid.length, 1);
    assert.deepEqual(channelGrid[0].props.columns, expected);
});

test('Y-axis money is concise at >=1 and keeps 2–4 decimals below 1', () => {
    const { formatMoneyAxis } = load(moduleFile('dashboard/format.ts'));
    assert.equal(formatMoneyAxis(280), '$280');
    assert.equal(formatMoneyAxis(70), '$70');
    assert.equal(formatMoneyAxis(1019.6), '$1.0K');
    assert.equal(formatMoneyAxis(1200), '$1.2K');
    assert.equal(formatMoneyAxis(999_000), '$999.0K');
    assert.equal(formatMoneyAxis(999_949), '$999.9K');
    assert.equal(formatMoneyAxis(999_999), '$1.0M', '999999 must not render as $1000.0K');
    assert.equal(formatMoneyAxis(1_000_000), '$1.0M');
    assert.equal(formatMoneyAxis(0.5), '$0.50');
    assert.equal(formatMoneyAxis(0.05), '$0.05');
    assert.equal(formatMoneyAxis(0.005), '$0.005');
    assert.equal(formatMoneyAxis(0.0005), '$0.0005');
    assert.equal(formatMoneyAxis(0), '$0');
    assert.equal(formatMoneyAxis(Number.NaN), '—');
    // Usage report daily-cost chart uses the same axis formatter, never money(v)
    // (which would print $280.0000 / $0.0000).
    const usage = read(moduleFile('usage.tsx'));
    assert.match(usage, /tickFormatter=\{v => formatMoneyAxis\(v\)\}/);
    assert.doesNotMatch(usage, /tickFormatter=\{v => money\(v\)\}/);
    // Reviewer/UX contract: tooltips keep the 4-decimal money() value; only the axis is shortened.
    assert.match(usage, /<Tooltip formatter=\{v => money\(v\)\} \/>/);
});

test('dashboard custom range rejects a start year before 2000 like the Go parser', () => {
    const m = load(moduleFile('dashboard/model.ts'));
    const bar = read(moduleFile('dashboard/range-bar.tsx'));
    assert.match(bar, /min="2000-01-01"/, 'date inputs advertise the backend lower bound');
    const today = '2000-02-01';
    assert.equal(m.validateRange({ from: '2000-01-01', to: today }, today), null, 'year 2000 is allowed');
    assert.equal(m.validateRange({ from: '1999-12-31', to: today }, today), 'format', 'start <2000 is rejected');
    assert.equal(m.validateRange({ from: '0001-01-01', to: today }, today), 'format');
});

function renderSetting() {
    const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
    const PillTabButtonModule = load('src/components/common/PillTabButton.tsx', {
        'react/jsx-runtime': JSX_RUNTIME,
        '@/lib/utils': { cn },
    });
    const { Setting } = load('src/components/modules/setting/index.tsx', {
        react: reactStubs(),
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': new Proxy({}, { get: (_, name) => String(name) }),
        '@/components/common/PageWrapper': 'PageWrapper',
        '@/components/common/PillTabButton': PillTabButtonModule,
        './Appearance': widgets('SettingAppearance'),
        './System': widgets('SettingSystem'),
        './FingerprintProfile': widgets('SettingFingerprintProfile'),
        './Account': widgets('SettingAccount'),
        './AccessToken': widgets('SettingAccessToken'),
        './Info': widgets('SettingInfo'),
        './Log': widgets('SettingLog'),
        './Backup': widgets('SettingBackup'),
        './CircuitBreaker': widgets('SettingCircuitBreaker'),
        './RequestLimit': widgets('SettingRequestLimit'),
        './UserAccessAlert': widgets('SettingUserAccessAlert'),
    });
    const previousWindow = global.window;
    global.window = { location: { hash: '' }, history: { replaceState() {} } };
    try {
        return { tree: Setting(), PillTabButton: PillTabButtonModule.PillTabButton };
    } finally {
        global.window = previousWindow;
    }
}

test('settings tabs wrap into two aligned 44px rows at 390px', () => {
    const setting = read(moduleFile('setting/index.tsx'));
    assert.match(setting, /max-md:grid max-md:w-full max-md:grid-cols-2/);
    assert.match(setting, /max-md:\[&>button\]:w-full/);
    assert.match(setting, /max-md:\[&>button\]:max-w-none/);
    assert.match(setting, /max-md:\[&>button\]:min-h-11/);
    assert.match(setting, /max-md:overflow-visible/);
    assert.doesNotMatch(setting, /SettingRouteModeMoved/);
    // PillTabButton already carries the real mobile height and must not opt out.
    const pill = read('src/components/common/PillTabButton.tsx');
    assert.match(pill, /h-8 max-sm:h-11/);
    assert.doesNotMatch(pill, /data-compact/);
    // All six tabs still render as real PillTabButton buttons (wrap is layout only).
    const rendered = renderSetting();
    const tabs = find(rendered.tree, (node) => node.type === rendered.PillTabButton);
    assert.deepEqual(tabs.map((tab) => tab.props.label), [
        'tabs.general.label', 'tabs.relay.label', 'tabs.identity.label',
        'tabs.users.label', 'tabs.system.label', 'tabs.logs.label',
    ]);
    const tablist = find(rendered.tree, (node) => node.props?.role === 'tablist')[0];
    assert.match(tablist.props.className, /max-md:\[&>button\]:max-w-none/, 'parent does not cap tab width');
    assert.match(tablist.props.className, /max-md:\[&>button\]:w-full/, 'tabs fill each wrapped column');
    for (const tab of tabs) {
        assert.equal(tab.props.role, 'tab');
        const button = rendered.PillTabButton(tab.props);
        assert.equal(button.type, 'button');
        assert.match(button.props.className, /max-sm:h-11/, 'real 44px mobile target');
        assert.equal(button.props['data-compact'], undefined, 'settings tabs must not opt out of 44px');
        // Label and count badge are actually rendered, not just passed through.
        assert.equal(find(button, (node) => node.props?.children === tab.props.label).length, 1);
        assert.equal(find(button, (node) => node.props?.children === tab.props.count).length, 1);
    }
});

test('usage has mobile cards below md, keeps the desktop table and 44px date/group controls', () => {
    const usage = read(moduleFile('usage.tsx'));
    const cards = read(moduleFile('usage-mobile-cards.tsx'));
    assert.match(usage, /<UsageMobileCards\b/);
    assert.match(usage, /className="hidden md:block" data-usage-table="true"/);
    assert.match(usage, /type="date"[^>]*max-md:min-h-11/); // custom date inputs keep 44px
    assert.doesNotMatch(usage, /ArrowLeftRight|min-w-\[44rem\]/);
    assert.match(cards, /className="space-y-2 p-2 md:hidden"/);
    assert.match(cards, /data-usage-mobile="true"/);
    assert.match(cards, /<MetricGrid cells=\{row\.cells\} labels=\{labels\} \/>/);
    assert.match(cards, /min-h-11/); // expand target
    assert.match(cards, /row\.cells\.share/);

    const parts = read(moduleFile('dashboard/parts.tsx'));
    const segmented = parts.slice(parts.indexOf('export function Segmented'));
    assert.match(segmented, /max-md:min-h-11/);
    assert.doesNotMatch(segmented, /data-compact/);
    assert.doesNotMatch(segmented, /max-(?:sm|md):min-h-(?:7|8)/);

    const bar = read(moduleFile('dashboard/range-bar.tsx'));
    assert.match(bar, /max-md:min-h-11/); // custom-range trigger / quick ranges / date inputs
    assert.match(bar, /max-md:size-11/); // mobile refresh
    assert.match(bar, /md:hidden/); // mobile granularity row
    const trigger = bar.slice(bar.indexOf('<PopoverTrigger'), bar.indexOf('</PopoverTrigger>'));
    assert.doesNotMatch(trigger, /data-compact/);
    assert.match(trigger, /max-md:min-h-11/);
    const quick = bar.slice(bar.indexOf('<div className="flex flex-wrap gap-2">'), bar.indexOf('</div>', bar.indexOf('<div className="flex flex-wrap gap-2">')));
    assert.doesNotMatch(quick, /data-compact/);
    assert.match(quick, /max-md:min-h-11/);
});

test('dashboard KPI amount is responsive and never hard-truncated', () => {
    const dashboard = read(moduleFile('dashboard/index.tsx'));
    const stat = dashboard.slice(dashboard.indexOf('function StatCard'), dashboard.indexOf('export function Dashboard'));
    const valueStart = stat.indexOf('mt-1.5 flex min-w-0 flex-wrap');
    assert.notEqual(valueStart, -1, 'KPI amount row exists');
    const valueLine = stat.slice(valueStart, stat.indexOf('{value}'));
    assert.doesNotMatch(valueLine, /truncate/);
    assert.match(valueLine, /tabular-nums/);
    assert.match(valueLine, /sm:text-xl/);
    assert.match(valueLine, /md:text-2xl/);
    assert.match(stat, /\[overflow-wrap:anywhere\]/);
});

test('track7 production files stay within the physical-line cap and zero design debt', () => {
    const files = [
        'src/components/common/VirtualizedGrid.tsx',
        'src/components/modules/channel/index.tsx',
        'src/components/modules/model/index.tsx',
        'src/components/modules/dashboard/index.tsx',
        'src/components/modules/dashboard/range-bar.tsx',
        'src/components/modules/dashboard/parts.tsx',
        'src/components/modules/dashboard/sections.tsx',
        'src/components/modules/dashboard/format.ts',
        'src/components/modules/dashboard/model.ts',
        'src/components/modules/usage.tsx',
        'src/components/modules/usage-mobile-cards.tsx',
        'src/components/modules/setting/index.tsx',
    ];
    for (const file of files) {
        const code = read(file);
        assert.ok(physicalLines(code) <= 500, `${file}: ${physicalLines(code)} lines`);
        assert.ok(!code.startsWith('\uFEFF'), `${file}: no BOM`);
        assert.doesNotMatch(code, /[\t ]+\r?$/m, `${file}: no trailing whitespace`);
        assert.doesNotMatch(code, /<select\b/, `${file}: use Radix Select, not native select`);
        assert.doesNotMatch(code, /(?<![\w-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)(?![\w-])/, `${file}: 8pt spacing`);
        assert.doesNotMatch(code, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])|(?<![\w-])z-\[\d+\]/, `${file}: design-system ghosts`);
    }
    assert.ok(physicalLines(read(moduleFile('usage-mobile-cards.tsx'))) <= 350);
});
