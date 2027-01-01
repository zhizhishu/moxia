// Run from web/: node --test tests/mobile-touch-targets.test.cjs
//
// Mobile (max-sm) touch-target acceptance: every REAL clickable target must be
// >=44x44 on mobile while desktop paint/variants stay unchanged. Components are
// executed as actual TSX through tests/load-typescript.cjs with mocked React
// hooks/runtime, following tests/model-editor-dialog.test.cjs. The log page is
// locked with source assertions: loading the whole Log component would require
// the entire store/API/stream mock graph, which is out of scope here.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

// ---- tiny JSX/render helpers (same style as model-editor-dialog.test.cjs) ----
const jsx = (type, props) => (typeof type === 'function' ? type(props) : { type, props });
const jsxs = jsx;
const JSX_RUNTIME = { jsx, jsxs, Fragment: 'Fragment' };
const cnMock = (...args) => args.filter(Boolean).join(' ');

function find(node, pred, out = []) {
    if (Array.isArray(node)) { node.forEach((c) => find(c, pred, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (pred(node)) out.push(node);
    find(node.props?.children, pred, out);
    return out;
}

const reactStubs = (extra = {}) => ({
    useState: extra.useState ?? ((initial) => [typeof initial === 'function' ? initial() : initial, () => {}]),
    useEffect: () => {},
    useRef: () => ({ current: null }),
    useMemo: extra.useMemo,
    useCallback: extra.useCallback,
    useId: () => ':r0:',
    ...extra.direct,
});

const src = (rel) => readFileSync(path.resolve(__dirname, '..', rel), 'utf8');

// ------------------------------ shared Button -------------------------------
test('Button base: mobile min 44x44, desktop sizes intact', () => {
    const { buttonVariants, Button } = load('src/components/ui/button.tsx', {
        react: reactStubs(),
        'react/jsx-runtime': JSX_RUNTIME,
        '@radix-ui/react-slot': { Slot: 'slot' },
        '@/lib/utils': { cn: cnMock },
    });
    const base = buttonVariants();
    assert.match(base, /max-sm:min-h-11/);
    assert.match(base, /max-sm:min-w-11/);
    // Desktop variants/sizes preserved.
    assert.match(base, /h-9 px-4 py-2/);
    assert.match(buttonVariants({ size: 'icon' }), /size-9/);
    assert.match(buttonVariants({ size: 'icon-sm' }), /size-8/);
    assert.match(buttonVariants({ size: 'lg' }), /h-10/);
    const el = Button({ variant: 'outline', size: 'icon-sm' });
    assert.equal(el.type, 'button');
    assert.match(el.props.className, /size-8/);
    assert.match(el.props.className, /max-sm:min-h-11/);
    assert.match(el.props.className, /max-sm:min-w-11/);
});

// --------------------------------- Input ------------------------------------
test('Input: mobile min-height 44, desktop h-9 kept', () => {
    const { Input } = load('src/components/ui/input.tsx', {
        react: reactStubs(),
        'react/jsx-runtime': JSX_RUNTIME,
        '@/lib/utils': { cn: cnMock },
    });
    const el = Input({});
    assert.equal(el.type, 'input');
    assert.match(el.props.className, /h-9 w-full/);
    assert.match(el.props.className, /max-sm:min-h-11/);
    assert.match(el.props.className, /md:text-sm/);
});

// --------------------------------- Select -----------------------------------
test('Select trigger + items: mobile min-height 44, viewport semantics kept', () => {
    const { SelectTrigger, SelectItem, SelectContent } = load('src/components/ui/select.tsx', {
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { CheckIcon: 'CheckIcon', ChevronDownIcon: 'ChevronDownIcon', ChevronUpIcon: 'ChevronUpIcon' },
        '@/lib/utils': { cn: cnMock },
        // Radix internals call React hooks; stub every primitive select.tsx touches
        // so the real class composition is executed without a React runtime.
        '@radix-ui/react-select': Object.fromEntries(
            ['Root', 'Group', 'Trigger', 'Value', 'Icon', 'Portal', 'Content', 'Viewport',
             'Item', 'ItemText', 'ItemIndicator', 'Label', 'Separator', 'ScrollUpButton', 'ScrollDownButton']
                .map((k) => [k, (props) => ({ type: `select.${k}`, props })])
        ),
    });
    const trigger = SelectTrigger({});
    assert.match(trigger.props.className, /max-sm:min-h-11/);
    assert.match(trigger.props.className, /data-\[size=default\]:h-9 data-\[size=sm\]:h-8/);
    assert.match(trigger.props.className, /max-w-full/);
    const popup = SelectContent({});
    const content = find(popup, (node) => node.type === 'select.Content')[0];
    assert.match(content.props.className, /max-w-\[calc\(100vw-1rem\)\]/);
    const item = SelectItem({});
    assert.equal(item.type, 'select.Item');
    assert.match(item.props.className, /max-sm:min-h-11/);
    assert.match(item.props.className, /py-1\.5/);
});

// --------------------------------- Switch -----------------------------------
// Radix stub: Root/Thumb render plain elements so the real switch.tsx layout can
// be inspected (Root is the interactive element; rail must be noninteractive).
test('Switch: Root is a real 44x44 mobile target; painted rail stays 32x18; no nested interactive', () => {
    const { Switch } = load('src/components/ui/switch.tsx', {
        react: reactStubs(),
        'react/jsx-runtime': JSX_RUNTIME,
        '@radix-ui/react-switch': {
            Root: (props) => ({ type: 'button', props }),
            Thumb: (props) => ({ type: 'span', props }),
        },
        '@/lib/utils': { cn: cnMock },
    });
    const root = Switch({ checked: true, 'aria-label': 'live' });
    assert.equal(root.type, 'button');
    // Root itself is the target: mobile 44x44, focus/disabled behavior intact.
    assert.match(root.props.className, /max-sm:h-11 max-sm:w-11/);
    assert.match(root.props.className, /focus-visible:ring-\[3px\]/);
    assert.match(root.props.className, /disabled:opacity-50/);
    // Desktop Root keeps its original compact footprint.
    assert.match(root.props.className, /h-\[1\.15rem\] w-8/);

    const rail = find(root, (n) => n.type === 'span' && n.props['aria-hidden'] === true)[0];
    assert.ok(rail, 'painted rail span must exist');
    assert.equal(rail.type, 'span');
    assert.match(rail.props.className, /pointer-events-none/);
    assert.match(rail.props.className, /group-data-\[state=checked\]\/switch:bg-primary/);
    assert.match(rail.props.className, /group-data-\[state=unchecked\]\/switch:bg-input/);
    assert.match(rail.props.className, /max-sm:h-\[1\.15rem\] max-sm:w-8/);

    const thumb = find(root, (n) => n.props?.['data-slot'] === 'switch-thumb')[0];
    assert.ok(thumb, 'thumb must exist');
    assert.equal(thumb.type, 'span');
    assert.match(thumb.props.className, /size-4/);
    assert.match(thumb.props.className, /data-\[state=checked\]:translate-x-\[calc\(100%-2px\)\]/);
    assert.match(thumb.props.className, /max-sm:absolute max-sm:left-1\.5 max-sm:top-1\/2/);

    // No nested interactive element inside the Radix Root.
    assert.deepEqual(find(root.props.children, (n) => n.type === 'button'), []);
});

// -------------------------- ui-bits: Checkbox / Seg / HelpTip ----------------
test('Checkbox: real mobile button 44, 16px painted box, mixed + stopPropagation + onChange', () => {
    const { Checkbox } = load('src/components/modules/user/components/ui-bits.tsx', {
        'next-intl': { useTranslations: () => (key) => key },
        '@/components/ui/popover': { Popover: 'Popover', PopoverTrigger: 'PopoverTrigger', PopoverContent: 'PopoverContent' },
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { Check: 'Check', CircleHelp: 'CircleHelp', Minus: 'Minus' },
        '@/lib/utils': { cn: cnMock },
    });
    const calls = [];
    const el = Checkbox({ checked: false, indeterminate: true, onChange: (v) => calls.push(v), label: 'select row' });
    assert.equal(el.type, 'button');
    assert.equal(el.props.role, 'checkbox');
    assert.equal(el.props['aria-checked'], 'mixed');
    assert.equal(el.props['aria-label'], 'select row');
    assert.match(el.props.className, /max-md:size-11/);

    // The painted 16px box is a noninteractive decoration inside the button.
    const box = find(el, (n) => n.type === 'span' && n.props['aria-hidden'] === true)[0];
    assert.ok(box, 'painted box must exist');
    assert.equal(box.type, 'span');
    assert.match(box.props.className, /size-4/);
    assert.match(box.props.className, /group-hover\/chk:border-primary\/60/);
    assert.match(box.props.className, /border-primary bg-primary text-primary-foreground/);

    let stopped = false;
    el.props.onClick({ stopPropagation: () => { stopped = true; } });
    assert.ok(stopped, 'stopPropagation must be preserved');
    assert.deepEqual(calls, [true]);

    const off = Checkbox({ checked: false, onChange: (v) => calls.push(v), label: 'x' });
    assert.equal(off.props['aria-checked'], false);
});

test('CheckMark is decorative and only paints a check in the selected state', () => {
    const { CheckMark } = load('src/components/modules/user/components/ui-bits.tsx', {
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { Check: 'Check' },
        '@/components/ui/popover': {},
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: cnMock },
    });
    for (const checked of [false, true]) {
        const mark = CheckMark({ checked });
        assert.equal(mark.type, 'span');
        assert.equal(mark.props['aria-hidden'], true);
        assert.equal(mark.props.onClick, undefined);
        assert.equal(find(mark, (n) => n.type === 'Check').length, Number(checked));
    }
});

test('HelpTip: compact inline button and portaled popover do not inflate form labels', () => {
    const { HelpTip } = load('src/components/modules/user/components/ui-bits.tsx', {
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { Check: 'Check', CircleHelp: 'CircleHelp', Minus: 'Minus' },
        '@/lib/utils': { cn: cnMock },
        '@/components/ui/popover': { Popover: 'Popover', PopoverTrigger: 'PopoverTrigger', PopoverContent: 'PopoverContent' },
        'next-intl': { useTranslations: () => (key) => key },
    });
    const tip = HelpTip({ content: 'why', align: 'end' });
    const target = find(tip, (n) => n.type === 'button')[0];
    assert.ok(target, 'native focusable button must exist');
    assert.equal(target.props['aria-label'], 'why');
    assert.equal(target.props['data-compact'], 'true');
    assert.match(target.props.className, /size-4/);
    assert.doesNotMatch(target.props.className, /max-sm:size-11/);
    const content = find(tip, (n) => n.type === 'PopoverContent')[0];
    assert.equal(content.props.align, 'end');
    assert.equal(content.props.children, 'why');
    const drawer = src('src/components/modules/user/components/users-mutate-drawer.tsx');
    assert.match(drawer, /\[&>button\]:size-11/, 'standalone heading action enlarges the actual trigger');
});

test('Seg: mobile auto-height contains real 44px buttons, desktop stays compact', () => {
    const { Seg } = load('src/components/modules/user/components/ui-bits.tsx', {
        'next-intl': { useTranslations: () => (key) => key },
        '@/components/ui/popover': { Popover: 'Popover', PopoverTrigger: 'PopoverTrigger', PopoverContent: 'PopoverContent' },
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { Check: 'Check', CircleHelp: 'CircleHelp', Minus: 'Minus' },
        '@/lib/utils': { cn: cnMock },
    });
    const picked = [];
    const list = Seg({
        value: 'a',
        options: [{ value: 'a', label: 'A' }, { value: 'b', label: 'B' }],
        onChange: (v) => picked.push(v),
        size: 'md',
    });
    assert.equal(list.type, 'div');
    assert.equal(list.props.role, 'tablist');
    assert.match(list.props.className, /h-auto/);
    assert.match(list.props.className, /p-1/);
    assert.match(list.props.className, /md:h-9/);
    assert.doesNotMatch(list.props.className, /p-\[3px\]/);
    const tabs = find(list, (n) => n.props?.role === 'tab');
    assert.equal(tabs.length, 2);
    assert.equal(tabs[0].props['aria-selected'], true);
    for (const tab of tabs) assert.match(tab.props.className, /min-h-11/);
    tabs[1].props.onClick();
    assert.deepEqual(picked, ['b']);
});

// -------------------- Dashboard / usage segmented controls ------------------
test('Dashboard/usage Segmented: every option is a real 44px mobile target, no data-compact opt-out', () => {
    const { Segmented } = load('src/components/modules/dashboard/parts.tsx', {
        react: reactStubs(),
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { CircleHelp: 'CircleHelp' },
        recharts: new Proxy({}, { get: () => 'Chart' }),
        '@/components/ui/popover': { Popover: 'Popover', PopoverContent: 'PopoverContent', PopoverTrigger: 'PopoverTrigger' },
        '@/lib/utils': { cn: cnMock },
    });
    const list = Segmented({
        value: 'a',
        options: [{ value: 'a', label: 'A' }, { value: 'b', label: 'B', disabled: true }],
        onChange: () => {},
        size: 'sm',
    });
    assert.equal(list.props.role, 'tablist');
    const tabs = find(list, (n) => n.props?.role === 'tab');
    assert.equal(tabs.length, 2);
    for (const tab of tabs) {
        assert.match(tab.props.className, /max-md:min-h-11/);
        assert.doesNotMatch(tab.props.className, /max-(?:sm|md):min-h-(?:7|8)/);
        assert.equal(tab.props['data-compact'], undefined, 'primary mobile filters must not opt out of the 44px floor');
    }
});

// ---------------------------------- Navbar ----------------------------------
function routeConfig() {
    return load('src/route/config.tsx', {
        './lazy-with-preload': { lazyWithPreload: () => ({}) },
        'lucide-react': new Proxy({}, { get: (_, name) => String(name) }),
    });
}

function renderNav(role, activeItem, setActiveItem = () => {}) {
    const { NavBar } = load('src/components/modules/navbar/navbar.tsx', {
        react: { ...reactStubs(), Fragment: 'Fragment' },
        'react/jsx-runtime': JSX_RUNTIME,
        '@/lib/utils': { cn: cnMock },
        'lucide-react': { Menu: 'Menu' },
        'motion/react': { motion: new Proxy({}, { get: (_, k) => (props) => ({ type: `motion.${String(k)}`, props }) }) },
        './nav-store': { useNavStore: () => ({ activeItem, setActiveItem }) },
        './nav-more-drawer': { NavMoreDrawer: 'NavMoreDrawer' },
        '@/route/config': routeConfig(),
        '@/route/use-preload': { usePreload: () => ({ preload: () => Promise.resolve() }) },
        '@/lib/animations/fluid-transitions': { ENTRANCE_VARIANTS: { navbar: {} } },
        '@/api/endpoints/user': { useAuthStore: (sel) => sel({ user: { role } }) },
        'next-intl': { useTranslations: () => (key) => key },
    });
    return NavBar({ activeItem, setActiveItem });
}

test('NavBar: admin dock is fixed full-width five slots; sidebar and dock routes are addressable', async () => {
    let picked;
    const nav = renderNav('admin', 'dashboard', (id) => { picked = id; });
    const dock = find(nav, (n) => n.props?.['aria-label'] === 'Mobile Navigation')[0];
    for (const token of ['fixed', 'inset-x-0', 'bottom-0', 'grid-cols-5', 'bg-background', 'border-t', 'md:hidden']) {
        assert.ok(dock.props.className.split(' ').includes(token), token);
    }
    assert.match(dock.props.className, /z-\[var\(--z-dock\)\]/);
    assert.match(dock.props.className, /pb-\[env\(safe-area-inset-bottom,0px\)\]/);
    assert.doesNotMatch(dock.props.className, /overflow-x-auto|translate-x|backdrop-blur/);
    const buttons = find(dock, (n) => n.type === 'button');
    assert.equal(buttons.length, 5);
    assert.deepEqual(buttons.slice(0, 4).map((n) => n.props['data-route-id']), ['home', 'user', 'channel', 'log']);
    for (const button of buttons) {
        assert.match(button.props.className, /h-14 min-w-0/);
        assert.ok(button.props['aria-label']);
    }
    assert.equal(buttons[4].props['data-nav-more'], 'true');
    assert.equal(buttons[4].props['data-active'], 'true', 'overflow route highlights More');
    const desktop = find(nav, (n) => n.type === 'motion.button');
    assert.equal(desktop.length, 17);
    assert.deepEqual(new Set(desktop.map((n) => n.props['data-route-id'])), new Set(routeConfig().ADMIN_ROUTE_IDS));
    buttons[1].props.onClick();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(picked, 'user', 'preload still leads to route selection');
    const primary = renderNav('admin', 'home');
    assert.equal(find(primary, (n) => n.props?.['data-nav-more'] === 'true')[0].props['data-active'], undefined);
});

test('NavBar: normal-user dock follows USER_ROUTE_IDS exactly, without More or overflow', () => {
    const nav = renderNav('user', 'key');
    const dock = find(nav, (n) => n.props?.['aria-label'] === 'Mobile Navigation')[0];
    const buttons = find(dock, (n) => n.type === 'button');
    assert.deepEqual(buttons.map((n) => n.props['data-route-id']), ['home', 'usage', 'key', 'log', 'mcp']);
    assert.equal(find(dock, (n) => n.props?.['data-nav-more']).length, 0);
    assert.equal(buttons[2].props['aria-current'], 'page');
});

test('More drawer: all 17 routes in five groups, four columns, complete labels and close-on-select', () => {
    const config = routeConfig();
    const events = [];
    const { NavMoreDrawer } = load('src/components/modules/navbar/nav-more-drawer.tsx', {
        react: reactStubs(),
        'react/jsx-runtime': JSX_RUNTIME,
        'lucide-react': { Compass: 'Compass', X: 'X' },
        'next-intl': { useTranslations: () => (key) => key === 'redact' ? '凭据脱敏' : key },
        '@/lib/utils': { cn: cnMock },
        '@/route/config': config,
        '@/components/ui/dialog': Object.fromEntries(['Dialog', 'DialogContent', 'DialogDescription', 'DialogHeader', 'DialogTitle'].map((name) => [name, name])),
        '@/components/modules/command/command-palette': { CommandSearchButton: 'CommandSearchButton' },
    });
    const drawer = NavMoreDrawer({ open: true, activeItem: 'redact', routes: config.routesForRole('admin'), onSelect: (id) => events.push(id), onOpenChange: (open) => events.push(open) });
    assert.equal(find(drawer, (n) => n.type === 'section').length, 5);
    const routes = find(drawer, (n) => n.type === 'button' && n.props['data-route-id']);
    assert.equal(routes.length, 17);
    assert.deepEqual(new Set(routes.map((n) => n.props['data-route-id'])), new Set(config.ADMIN_ROUTE_IDS));
    for (const route of routes) {
        assert.match(route.props.className, /min-h-16 min-w-0/);
        const label = find(route, (n) => n.type === 'span')[0];
        assert.match(label.props.className, /whitespace-normal/);
        assert.doesNotMatch(label.props.className, /truncate|line-clamp/);
    }
    const redact = routes.find((n) => n.props['data-route-id'] === 'redact');
    assert.equal(redact.props['aria-label'], '凭据脱敏');
    redact.props.onClick();
    assert.deepEqual(events, ['redact', false]);
    assert.equal(find(drawer, (n) => n.type === 'CommandSearchButton').length, 1);
    assert.ok(find(drawer, (n) => n.props?.className?.split(/\s+/).includes('grid-cols-4')).length > 0);
});

// ------------------------ Log page (source-level locks) ----------------------
// Whole-component load would need the full log store/API/stream mock graph; the
// responsive primitives and their exact call sites are locked at source level.
test('Log page: 48px tabs and single mobile search/filter/live row; advanced actions live in Dialog', () => {
    const tabs = src('src/components/modules/log/index.tsx');
    const page = src('src/components/modules/log/log-request-page.tsx');
    assert.match(tabs, /grid-cols-3/);
    assert.match(tabs, /h-12/);
    assert.match(page, /h-12 w-full/);
    assert.match(page, /grid size-12 shrink-0/);
    assert.match(page, /md:hidden/);
    const dialog = page.slice(page.indexOf('<Dialog open={mobileFiltersOpen}'), page.indexOf('</Dialog>') + 9);
    // 端点/厂商/模型控件抽出 <LogFilterBar/> 后，弹层里引用的是同一个 filterSelects 变量。
    // 光看到变量名不算数：必须证明它的定义体就是 <LogFilterBar/>，否则可以拿别的元素冒名。
    const barDefinition = /const\s+filterSelects\s*=\s*<LogFilterBar\b/.test(page);
    // 弹层必须真的摆上筛选块：只看「整个文件里定义过 <LogFilterBar/>」是空条件——
    // 弹层里什么都不放也能过。所以引用变量时必须同时拿到定义体，单独 barDefinition 不算数。
    const usesSharedBar = dialog.includes('{filterSelects}');
    if (usesSharedBar) {
        assert.ok(barDefinition, 'filterSelects 的定义体必须是 <LogFilterBar .../>，不能换成别的元素');
    }
    const sharedFilterBlock = (usesSharedBar && barDefinition)
        || /<LogFilterBar\b/.test(dialog)
        || ['list.filters.endpoint', 'list.filters.provider', 'list.filters.model'].every((key) => dialog.includes(key));
    assert.ok(sharedFilterBlock, 'phone sheet must reuse the shared endpoint/provider/model filter block');
    assert.match(dialog, /renderDateSeverityBlock\(\{ showSeverityLabels: true \}\)/, 'phone sheet reuses the same date+severity block with its labels visible');
    assert.match(dialog, /setSensitiveVisible/);
    assert.match(dialog, /toggleExport/);
    assert.match(dialog, /t\('list\.confirmFilters'\)/, 'phone filter dialog provides an explicit primary confirm button');
    assert.match(dialog, /overflow-y-auto/, 'phone filters can scroll inside the dialog');
    assert.doesNotMatch(dialog, /max-md:bottom-0/, 'phone filter dialog is not pinned to the bottom');
    assert.match(page, /data-log-more-filters/, 'desktop filter bar folds secondary filters into an inline collapsible row');
    const controls = src('src/components/modules/log/use-log-page-controls.tsx');
    assert.match(controls, /data-log-pagination/);
    assert.match(page, /footer=\{footer\}/, 'pagination uses the virtual list footer, not an outside toolbar');
    const grid = src('src/components/common/VirtualizedGrid.tsx');
    assert.equal((grid.match(/h-\[calc\(var\(--mobile-nav-height\)\+1rem\)\] shrink-0 md:h-4/g) || []).length, 2);
    assert.ok(grid.indexOf('{footer}') < grid.indexOf('h-[calc(var(--mobile-nav-height)+1rem)]'));
});

test('AutoRefreshControl: live toggle 48 and pending pill 44; frozen status footprint stays stable', () => {
    const s = src('src/components/modules/log/AutoRefreshControl.tsx');
    assert.match(s, /max-md:h-12/);
    assert.match(s, /max-md:h-11/);
    assert.match(s, /stableSlot = 'inline-flex h-4 w-36/);
    assert.match(s, /pauseReason \|\| frozen/);
});

test('CSS guards preserve the brand, all nine mobile target selectors and compatibility utilities', () => {
    const css = src('src/app/globals.css');
    assert.match(css, /@layer base\s*\{/);
    for (const selector of ['button:not', '[role="button"]:not', '[role="tab"]:not', '[role="switch"]:not', '[role="combobox"]:not', 'summary:not', 'select:not', 'textarea:not', 'input:not([type="hidden"])']) {
        assert.ok(css.includes(selector), selector);
    }
    assert.match(css, /min-height: 44px;/);
    assert.match(css, /min-width: 44px;/);
    assert.match(css, /--background: oklch\(0\.9331 0\.0081 98\.8844\)/);
    assert.match(css, /--primary: oklch\(0\.6205 0\.1199 144\.8607\)/);
    assert.match(css, /\.custom-shadow\s*\{/);
    assert.match(css, /--color-card-border: var\(--card-border\)/);
    assert.match(css, /--mobile-nav-height: calc\(3\.5rem \+ env\(safe-area-inset-bottom, 0px\)\)/);
    assert.match(css, /--z-lightbox: 90/);
});

test('User drawer: six full mobile sections, aligned month inputs and Safari scroll contract', () => {
    const s = src('src/components/modules/user/components/users-mutate-drawer.tsx');
    // 手机六页签选择器已从原生 select 换成 Radix Select：同一份 aria-label 与 44px 单行
    // 触发器契约必须还在，且这里不能再退回原生下拉。
    assert.doesNotMatch(s, /<select\b/);
    assert.match(s, /<SelectTrigger\b[^>]*aria-label=\{t\('drawer\.tabs'\)\}[^>]*min-h-11/);
    assert.match(s, /TAB_ORDER\.map/);
    assert.match(s, /bodyRef\.current\.scrollTop = 0/);
    assert.match(s, /min-h-0 flex-auto overflow-y-auto/);
    assert.match(s, /\bh-\S*dvh/, 'drawer responds to the visible viewport');
    assert.match(s, /\bgrid-cols-3\b/);
    assert.match(s, /grid grid-cols-2/);
    assert.match(s, /<p[^>]+>[\s\S]*?drawer.applyOnSave/);
});

test('Animated tabs reserve padding around real 44px mobile triggers', () => {
    const s = src('src/components/animate-ui/components/animate/tabs.tsx');
    assert.match(s, /max-md:h-auto/);
    assert.match(s, /max-md:min-h-\[3\.25rem\]/);
    assert.match(s, /max-md:min-h-11/);
    assert.doesNotMatch(s, /p-\[3px\]|max-sm:h-11/);
});
