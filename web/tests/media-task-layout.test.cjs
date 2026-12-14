// Run from web/: node --test tests/media-task-layout.test.cjs
//
// Track 14 —— 图片/视频任务面板（MediaTaskPanel.tsx + MediaTaskMobileFilter.tsx）的
// 筛选排 / 空态 / 滚动 / 分页 / 重置响应式契约。
//
// 真实 TSX 经 tests/load-typescript.cjs 在 node:test 里执行：无 DOM、无构建、无新依赖。
// 文案一律读 public/locale 真词表（缺键当场炸），断言用户真正看到的字与控件语义，
// 不钉行号、不钉源码格式。分页收页（isPlaceholderData 闸门）与缓存归属已由
// video-task-page-clamp / video-task-user-scope / log-tabs-1127 覆盖，这里不重复。
//
// 栅格口径（context/frontend-design-system.md 二）：手机 <768 用 grid-cols-2（390px），
// md 8 列（768px），lg 12 列（≥1024，1440px 基准）——每一档都必须是「完整填满的行」：
// 允许 md 排成一行或两行（由累计 span 判），只禁止半行空柱/跨行溢出，也不锁单个控件的档位 span。
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const React = require('react');
const { load } = require('./load-typescript.cjs');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');

const LOCALES = ['zh_hans.json', 'zh_hant.json', 'en.json'].map((name) => ({
    name,
    data: JSON.parse(read(`public/locale/${name}`)),
}));
const ZH = LOCALES[0].data;
const TASKS = ZH.log.mediaTasks;
const LIST = ZH.log.list;

// 镜像 src/components/ui/select.tsx 的哨兵值：Radix Select 不接受 value=""。
const SELECT_ALL_SENTINEL = '__moxia_all__';
const toSelectValue = (value) => (value ? value : SELECT_ALL_SENTINEL);
const fromSelectValue = (value) => (value === SELECT_ALL_SENTINEL ? '' : value);
// 「排队中」桶 → 后端原始状态集合（逗号分隔，后端按 IN 过滤）。
const QUEUED_STATUS_SET = 'not_start,submitted,queued';

// 手机 / 平板 / 桌面三档筛选栅格：控件必须在同一块栅格里，并按档位整行填满。
const FILTER_GRID = ['grid', 'grid-cols-2', 'gap-2', 'md:grid-cols-8', 'lg:grid-cols-12'];
// 筛选卡：暖纸卡片，不叠阴影。
const FILTER_CARD = ['rounded-2xl', 'border', 'border-border/60', 'bg-card/85', 'p-3'];
// 空态：自然尺寸的暖卡（不是拉满高度的虚线框）。
const EMPTY_CARD = ['rounded-2xl', 'border', 'border-border/50', 'bg-card/50', 'px-6', 'py-14'];
// 移动端唯一滚动容器：底部安全留白必须精确等于 dock 高度 + 安全区 + 1.25rem。
const SAFE_AREA_PADDING = 'pb-[calc(var(--mobile-nav-height)+env(safe-area-inset-bottom)+1.25rem)]';
const SCROLLER_TOKENS = ['min-h-0', 'flex-1', 'overflow-y-auto', 'overscroll-y-contain', 'touch-pan-y', '[-webkit-overflow-scrolling:touch]', 'md:pb-4'];

const cn = (...parts) => parts.filter(Boolean).join(' ');
const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
const lucide = new Proxy({}, { get: (_, key) => String(key) });

// ---- tree helpers -----------------------------------------------------------
function findAll(node, predicate, found = []) {
    if (Array.isArray(node)) {
        for (const child of node) findAll(child, predicate, found);
        return found;
    }
    if (!node || typeof node !== 'object') return found;
    if (predicate(node)) found.push(node);
    findAll(node.props?.children, predicate, found);
    return found;
}
const find = (node, predicate) => findAll(node, predicate)[0];
function text(node) {
    if (Array.isArray(node)) return node.map(text).join('');
    if (!node || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return text(node.props?.children);
}
function childrenOf(node) {
    const raw = node?.props?.children;
    const flat = Array.isArray(raw) ? raw.flat(Infinity) : [raw];
    return flat.filter((child) => child && typeof child === 'object' && child.type !== undefined);
}
const classOf = (node) => (typeof node?.props?.className === 'string' ? node.props.className : '');
const tokensOf = (node) => classOf(node).split(/\s+/).filter(Boolean);
const hasToken = (node, token) => tokensOf(node).includes(token);
const hasTokens = (node, list) => list.every((token) => hasToken(node, token));

// col-span-N / md:col-span-N / lg:col-span-N；缺省按 CSS 级联继承上一档。
function spanOf(node, prefix) {
    const pattern = prefix ? new RegExp(`^${prefix}col-span-(\\d+)$`) : /^col-span-(\d+)$/;
    for (const token of tokensOf(node)) {
        const match = token.match(pattern);
        if (match) return Number(match[1]);
    }
    return undefined;
}
function cellSpans(cell) {
    const mobile = spanOf(cell, '') ?? 1;
    const md = spanOf(cell, 'md:') ?? mobile;
    const lg = spanOf(cell, 'lg:') ?? md;
    return { mobile, md, lg };
}
// 逐行累加 span（按 DOM 顺序，不预设一共几行）：不许溢出，每一行都必须正好填满。
// 于是「md 一行 8」与「md 两行 2+4+2 / 4+4」都算合法，只要没有半行空柱。
function assertFilledRows(spans, columns, where) {
    assert.ok(spans.length > 0, `${where}: 没有控件可分栏`);
    let sum = 0;
    spans.forEach((span, index) => {
        assert.ok(span >= 1 && span <= columns, `${where}: 第 ${index + 1} 个控件 span=${span}，超出 ${columns} 列`);
        sum += span;
        assert.ok(sum <= columns, `${where}: 第 ${index + 1} 个控件跨行溢出（累计 ${sum} > ${columns}）`);
        if (sum === columns) sum = 0;
    });
    assert.equal(sum, 0, `${where}: 最后一行没填满，差 ${columns - sum} 列`);
}

// ---- 真实词表 ---------------------------------------------------------------
// 只认这两个命名空间；词条一律按扁平键直取，不做跨命名空间回退（新键必须真的落在
// 组件实际 useTranslations 的那个命名空间里）。
function translatorFor(namespace) {
    const dict = namespace === 'log.mediaTasks' ? TASKS : namespace === 'log.list' ? LIST : null;
    if (!dict) throw new Error(`未预期的命名空间 ${namespace}`);
    return (key, values) => {
        const template = dict[key];
        if (typeof template !== 'string') throw new Error(`缺少翻译 ${namespace}.${key}`);
        if (!values) return template;
        return template.replace(/\{(\w+)\}/g, (match, name) => (name in values ? String(values[name]) : match));
    };
}
const intl = { useTranslations: translatorFor };

// ---- 无 DOM 的 React 钩子桩 -------------------------------------------------
// 每个组件（面板 / memo 动作壳）各用一套 slot，互不串号；effect 由测试显式 flush。
function hookStore() {
    const slots = [];
    let cursor = 0;
    const sameDeps = (a, b) => a === undefined || b === undefined
        || (a.length === b.length && a.every((value, index) => Object.is(value, b[index])));
    const remember = (kind, create, deps) => {
        const index = cursor++;
        if (slots[index]?.kind !== kind || (deps !== undefined && !sameDeps(slots[index].deps, deps))) {
            slots[index] = { kind, ...create(), deps };
        }
        return slots[index];
    };
    const effect = (fn, deps) => { remember('effect', () => ({ value: fn, dirty: true }), deps); };
    return {
        hooks: {
            useState(initial) {
                const entry = remember('state', () => ({ value: typeof initial === 'function' ? initial() : initial }));
                return [entry.value, (next) => { entry.value = typeof next === 'function' ? next(entry.value) : next; }];
            },
            useRef(initial) { return remember('ref', () => ({ value: { current: initial } })).value; },
            useCallback(fn, deps) { return remember('callback', () => ({ value: fn }), deps).value; },
            useMemo(fn, deps) { return remember('memo', () => ({ value: fn() }), deps).value; },
            useEffect: effect,
            useLayoutEffect: effect,
            useId() { return remember('id', () => ({ value: `:r${cursor}:` })).value; },
        },
        reset() { cursor = 0; },
        flushEffects() {
            let ran = 0;
            for (const slot of slots) {
                if (slot?.kind !== 'effect' || !slot.dirty) continue;
                slot.dirty = false;
                slot.value();
                ran += 1;
            }
            return ran;
        },
    };
}

// ---- 面板挂载 ---------------------------------------------------------------
const row = (index) => ({
    user_id: 1,
    kind: 'video',
    task_id: `task-${index}`,
    model: 'video-model',
    status: 'success',
    progress: '100%',
    fail_reason: '',
    result_url: '',
    submit_time: 100,
    start_time: 100,
    finish_time: 200,
    created_at: 100,
});
const rows = (count) => Array.from({ length: count }, (_, index) => row(index + 1));

function createHarness(options = {}) {
    const auth = { user: { id: 1, username: 'alice', role: options.role ?? 'user' } };
    const server = { rows: options.rows ?? [], placeholder: false, isLoading: false, isFetching: false };
    const users = options.users ?? [];
    const calls = [];
    const state = { refetch: 0 };
    let response = null;

    const authStore = (selector) => selector({ user: auth.user });
    const respond = (url) => {
        const parsed = new URL(url, 'http://media-task.test');
        const call = {
            page: Number(parsed.searchParams.get('page')),
            pageSize: Number(parsed.searchParams.get('page_size')),
            kind: parsed.searchParams.get('type') ?? '',
            status: parsed.searchParams.get('status') ?? '',
            model: parsed.searchParams.get('model') ?? '',
            startTime: Number(parsed.searchParams.get('start_time') ?? 0),
            endTime: Number(parsed.searchParams.get('end_time') ?? 0),
            userId: Number(parsed.searchParams.get('user_id') ?? 0),
        };
        calls.push(call);
        const start = (call.page - 1) * call.pageSize;
        return { items: server.rows.slice(start, start + call.pageSize), total: server.rows.length, page: call.page, page_size: call.pageSize };
    };
    const useQueryStub = (queryOptions) => {
        response = null;
        void queryOptions.queryFn();
        return {
            data: server.isLoading ? undefined : response,
            isPlaceholderData: server.placeholder,
            isLoading: server.isLoading,
            isFetching: server.isFetching,
            isError: false,
            refetch: () => { state.refetch += 1; return Promise.resolve(); },
        };
    };
    const endpoint = load('src/api/endpoints/media-task.ts', {
        '@tanstack/react-query': { useQuery: useQueryStub },
        '../client': { apiClient: { get: (url) => { response = respond(url); return response; } } },
        './user': { useAuthStore: authStore },
    });

    const uiMocks = {
        '@/components/ui/badge': widgets('Badge'),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/components/ui/input': widgets('Input'),
        '@/components/ui/label': widgets('Label'),
        '@/components/ui/select': {
            ...widgets('Select SelectContent SelectItem SelectTrigger SelectValue'),
            SELECT_ALL_SENTINEL,
            toSelectValue,
            fromSelectValue,
        },
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/ui/progress': widgets('Progress'),
        '@/components/common/CopyButton': widgets('CopyIconButton'),
        '@/lib/utils': { cn },
    };

    // 面板与 memo 动作壳各一套钩子桩，但共用同一个模块缓存：面板 import 的
    // './MediaTaskMobileFilter' 命中的就是这里预载的同一个模块实例。
    const panelHooks = hookStore();
    const childHooks = hookStore();
    const cache = new Map();
    const childModule = load('src/components/modules/log/MediaTaskMobileFilter.tsx', {
        react: { ...React, ...childHooks.hooks },
        'next-intl': intl,
        'lucide-react': lucide,
        ...uiMocks,
        '@/api/endpoints/user': { useAuthStore: authStore, useUserList: () => ({ data: users }) },
    }, cache);
    const panelModule = load('src/components/modules/log/MediaTaskPanel.tsx', {
        react: { ...React, ...panelHooks.hooks },
        'next-intl': intl,
        'lucide-react': lucide,
        ...uiMocks,
        './MediaTaskResultActions': widgets('MediaTaskResultActions'),
        '@/api/endpoints/media-task': endpoint,
        '@/api/endpoints/user': { useAuthStore: authStore, useUserList: ({ enabled } = {}) => ({ data: enabled ? users : [] }) },
    }, cache);

    const childExports = Object.entries(childModule)
        .filter(([, value]) => typeof value === 'function' || (value && typeof value === 'object' && value.$$typeof));
    const childElements = (tree) => findAll(tree, (node) => childExports.some(([, exported]) => node.type === exported));
    const renderChild = (element) => {
        const entry = childExports.find(([, exported]) => exported === element.type);
        assert.ok(entry, '面板渲染的动作壳必须来自 MediaTaskMobileFilter 模块');
        const impl = typeof entry[1] === 'function' ? entry[1] : entry[1].type;
        childHooks.reset();
        return impl(element.props);
    };

    return {
        server,
        calls,
        state,
        childElements,
        renderChild,
        render() {
            panelHooks.reset();
            return panelModule.MediaTaskPanel();
        },
        // 渲染 → 跑 effect → 再渲染，跟真实 React 的提交顺序一致。
        settle() {
            panelHooks.flushEffects();
            return this.render();
        },
    };
}

// ---- 筛选控件定位（只看语义，不看实现顺序） --------------------------------
const CONTROL_TYPES = new Set(['Select', 'SearchableSelect']);
function filterControls(tree) {
    const selectAround = (label) => find(tree, (node) => CONTROL_TYPES.has(node.type)
        && findAll(node, (child) => child !== node && child.props?.['aria-label'] === label).length > 0);
    return {
        type: selectAround(TASKS.typeFilter),
        status: selectAround(TASKS.statusFilter),
        user: find(tree, (node) => node.type === 'SearchableSelect' && node.props?.ariaLabel === TASKS.userFilter),
        model: find(tree, (node) => node.type === 'input' && node.props?.type === 'text'
            && (node.props?.['aria-label'] === TASKS.modelFilter || node.props?.placeholder === TASKS.modelFilter)),
        date: find(tree, (node) => node.type === 'input' && node.props?.type === 'date'),
    };
}
const filterGrid = (tree) => find(tree, (node) => hasTokens(node, FILTER_GRID));
function cellOf(grid, control) {
    return childrenOf(grid).find((cell) => findAll(cell, (node) => node === control).length > 0);
}
const triggerOf = (select) => find(select, (node) => node.type === 'SelectTrigger');
const valueOfSelect = (select) => find(select, (node) => node.type === 'SelectValue');
const optionValues = (select) => findAll(select, (node) => node.type === 'SelectItem').map((node) => fromSelectValue(node.props?.value));
function choose(control, value) {
    if (!control) throw new Error('筛选控件不存在');
    if (typeof control.props?.onValueChange === 'function') {
        control.props.onValueChange(control.type === 'Select' ? toSelectValue(value) : value);
        return;
    }
    if (typeof control.props?.onChange === 'function') {
        control.props.onChange({ target: { value } });
        return;
    }
    throw new Error(`控件 ${String(control.type)} 既没有 onValueChange 也没有 onChange`);
}
// 共用的 44px / 36px 尺寸契约：原生输入自己写，Select/SearchableSelect 触发器由共享底座保证。
function assertNativeInput(input, label) {
    assert.ok(input, `${label}控件存在`);
    const tokens = tokensOf(input);
    assert.ok(tokens.includes('h-9'), `${label}桌面 36px 高`);
    assert.ok(tokens.includes('w-full'), `${label}占满栅格单元`);
    assert.ok(tokens.includes('min-w-0'), `${label}不撑破栅格`);
    assert.ok(tokens.includes('max-sm:min-h-11'), `${label}手机 44px 触控底线`);
}
function assertTriggerSizing(node, label) {
    assert.ok(node, `${label}控件存在`);
    const tokens = tokensOf(node);
    assert.ok(tokens.includes('min-w-0'), `${label}不撑破栅格`);
    assert.ok(tokens.includes('grow') || tokens.includes('w-full'), `${label}占满栅格单元`);
}
const localSeconds = (day, time) => Math.floor(new Date(`${day}T${time}`).getTime() / 1000);
// DOMless 渲染模拟不了 :focus / :focus-within：只看「默认（未聚焦）」的类。
// 生产在原生日期聚焦时用 group-focus-within:hidden 让空值标签让位，属于默认可见。
function isHiddenByDefault(node) {
    return tokensOf(node)
        .filter((token) => !token.includes(':'))
        .some((token) => ['hidden', 'sr-only', 'invisible', 'opacity-0'].includes(token));
}
const emptyCard = (tree) => find(tree, (node) => hasTokens(node, EMPTY_CARD));
function goToPage2(h) {
    const tree = h.render();
    const next = find(tree, (node) => node.type === 'Button' && text(node).includes(TASKS.nextPage));
    assert.ok(next, '多页时有下一页');
    next.props.onClick();
    const paged = h.render();
    assert.equal(h.calls.at(-1).page, 2, '先站到第 2 页');
    return paged;
}
// 重置按钮可能由面板直接渲染，也可能在 memo 动作壳里：两种都认，只要它是真按钮且文案是
// 既有 log.list.reset。面板树里只有 memo 元素本身（不展开），所以要显式渲染它。
function resetButtons(h, tree) {
    const isReset = (node) => typeof node.props?.onClick === 'function' && text(node).includes(LIST.reset);
    return [
        ...findAll(tree, isReset),
        ...h.childElements(tree).flatMap((element) => findAll(h.renderChild(element), isReset)),
    ];
}

test('admin filter row: two controls per mobile row, model full width, every md 8 / lg 12 row filled', () => {
    const h = createHarness({ role: 'admin', rows: rows(3), users: [{ id: 8, username: 'bob' }] });
    const tree = h.render();

    const grid = filterGrid(tree);
    assert.ok(grid, '五个筛选控件铺在同一块 2 / 8 / 12 栅格里');
    assert.ok(hasToken(grid, 'min-w-0'), '栅格自己不撑破容器');

    const controls = filterControls(tree);
    assert.deepEqual(
        Object.entries(controls).filter(([, node]) => node).map(([name]) => name).sort(),
        ['date', 'model', 'status', 'type', 'user'],
        '管理员：类型 / 用户 / 状态 / 日期 / 模型五个控件都在',
    );

    const cells = childrenOf(grid);
    assert.equal(cells.length, 5, '栅格里只有 5 个筛选控件，没有空白占位块');
    for (const [index, cell] of cells.entries()) {
        assert.ok(hasToken(cell, 'min-w-0'), `第 ${index + 1} 个栅格子项必须 min-w-0`);
        const owners = Object.values(controls).filter((control) => findAll(cell, (node) => node === control).length > 0);
        assert.equal(owners.length, 1, `第 ${index + 1} 个栅格单元恰好装一个控件（不许留空白占位）`);
    }

    const spans = cells.map(cellSpans);
    const modelIndex = cells.findIndex((cell) => findAll(cell, (node) => node === controls.model).length > 0);
    assert.ok(modelIndex !== -1, '模型搜索控件在栅格里');
    spans.forEach((span, index) => {
        assert.equal(span.mobile, index === modelIndex ? 2 : 1,
            index === modelIndex ? '390px：模型搜索跨满两列' : '390px：其余控件各占半行');
    });
    assertFilledRows(spans.map((span) => span.mobile), 2, '390px 手机');
    assertFilledRows(spans.map((span) => span.md), 8, 'md 768px');
    assertFilledRows(spans.map((span) => span.lg), 12, 'lg 1440px');

    const card = find(tree, (node) => hasTokens(node, FILTER_CARD));
    assert.ok(card, '筛选卡是暖纸卡片：rounded-2xl + border-border/60 + bg-card/85 + p-3');
    assert.doesNotMatch(classOf(card), /(?:^|\s)shadow(?:-|$)/, '筛选卡不叠阴影');
    assert.equal(findAll(card, (node) => node === grid).length, 1, '栅格在筛选卡里');
    assert.equal(findAll(card, (node) => node.type === 'Dialog').length, 0, '手机不再有「更多筛选」弹层');
    assert.equal(findAll(card, (node) => node.props?.['aria-haspopup'] === 'dialog').length, 0, '没有打开筛选弹层的入口');
});

test('ordinary user filter row: exact 2x2 mobile grid, every md 8 / lg 12 row filled, no user control', () => {
    const h = createHarness({ role: 'user', rows: rows(3) });
    const tree = h.render();

    const grid = filterGrid(tree);
    assert.ok(grid, '普通用户同样在同一块 2 / 8 / 12 栅格里');
    const controls = filterControls(tree);
    assert.deepEqual(
        Object.entries(controls).filter(([, node]) => node).map(([name]) => name).sort(),
        ['date', 'model', 'status', 'type'],
        '普通用户只有 4 个控件',
    );
    assert.equal(controls.user, undefined, '用户筛选只对管理员渲染');
    assert.equal(findAll(tree, (node) => node.props?.ariaLabel === TASKS.userFilter).length, 0);
    assert.equal(findAll(tree, (node) => node.type === 'SearchableSelect').length, 0, '普通用户页面没有用户下拉');

    const cells = childrenOf(grid);
    assert.equal(cells.length, 4, '栅格里 4 个控件，没有空白占位块');
    const spans = cells.map(cellSpans);
    assert.deepEqual(spans.map((span) => span.mobile), [1, 1, 1, 1], '390px：4 个控件铺成精确 2×2');
    assertFilledRows(spans.map((span) => span.mobile), 2, '390px 手机');
    assertFilledRows(spans.map((span) => span.md), 8, 'md 768px');
    assertFilledRows(spans.map((span) => span.lg), 12, 'lg 1440px');
});

test('every control keeps a readable name and the date field a visible empty-state label', () => {
    const h = createHarness({ role: 'admin', rows: rows(3), users: [{ id: 8, username: 'bob' }] });
    const tree = h.render();
    const controls = filterControls(tree);
    const grid = filterGrid(tree);

    for (const [name, label, emptyLabel] of [
        ['type', TASKS.typeFilter, TASKS.typeAll],
        ['status', TASKS.statusFilter, TASKS.statusAll],
    ]) {
        const trigger = triggerOf(controls[name]);
        assert.equal(trigger?.props?.['aria-label'], label, `${name} 触发器有无障碍名`);
        assert.equal(valueOfSelect(controls[name])?.props?.placeholder, emptyLabel,
            `${name} 空值时有可见占位文案，不是灰白空格`);
        assert.ok(optionValues(controls[name]).includes(''), `${name} 有「全部」可回到未筛选`);
        assertTriggerSizing(trigger, name);
        assert.ok(tokensOf(trigger).includes('h-9'), `${name} 桌面 36px 高`);
    }

    assert.equal(controls.user?.props?.ariaLabel, TASKS.userFilter, '用户下拉有无障碍名');
    assert.equal(controls.user?.props?.placeholder, TASKS.userAll, '用户下拉空值时有可见占位');
    assertTriggerSizing(controls.user, 'user');

    assert.equal(controls.model?.props?.placeholder, TASKS.modelFilter, '模型筛选有占位文案');
    assert.equal(controls.model?.props?.['aria-label'], TASKS.modelFilter);
    assertNativeInput(controls.model, 'model');

    // fix 的核心：iOS Safari 空值只画一块灰白空白，占位符属性不生效；必须另给默认可见的标签。
    assert.equal(controls.date?.props?.type, 'date', '保留原生 type=date（系统日历/键盘不变）');
    assert.equal(controls.date?.props?.['aria-label'], TASKS.dateFilter, '日期控件有无障碍名');
    assert.equal(controls.date?.props?.placeholder, undefined, '不靠原生 placeholder 兜底');
    assertNativeInput(controls.date, 'date');
    const dateCell = cellOf(grid, controls.date);
    assert.ok(dateCell, '日期控件在栅格单元里');
    assert.ok(text(dateCell).includes(TASKS.dateFilter), '空值时有可见标签文字（默认未聚焦态）');
    // 聚焦时才隐身的标签（group-focus-within:hidden 之类）无法在无 DOM 环境模拟，
    // 这里只要求「默认态可见」：带 : 变体的类不参与可见性判定。
    const visibleLabel = findAll(dateCell, (node) => node.type === 'span' && text(node) === TASKS.dateFilter)
        .find((node) => !isHiddenByDefault(node));
    assert.ok(visibleLabel, '默认态标签是可见文本（sr-only / hidden / opacity-0 排除，聚焦变体不算）');

    // 共享触发器底座保留手机 44px 触控底线；两个新文件都不许用 data-compact 退出。
    assert.match(read('src/components/ui/select.tsx'), /max-sm:min-h-11/, 'SelectTrigger 底座 44px');
    assert.match(read('src/components/ui/searchable-select.tsx'), /max-sm:min-h-11/, 'SearchableSelect 触发器 44px');
    for (const file of ['MediaTaskPanel.tsx', 'MediaTaskMobileFilter.tsx']) {
        assert.doesNotMatch(read(`src/components/modules/log/${file}`), /data-compact/, `${file} 不许退出 44px 底线`);
    }
});

test('empty state is a natural-size warm card: no dashed border, no stretched h-full card', () => {
    const h = createHarness({ role: 'user', rows: [] });
    let tree = h.render();
    const scroller = find(tree, (node) => hasToken(node, 'overflow-y-auto'));
    assert.ok(scroller, '空态也在滚动容器里');

    let empty = emptyCard(tree);
    assert.ok(empty && text(empty).includes(TASKS.empty), '空态是自然尺寸的暖卡：rounded-2xl + border-border/50 + bg-card/50 + px-6 py-14');
    assert.ok(hasToken(empty, 'border'), '空态有细边框');
    assert.equal(findAll(empty, (node) => tokensOf(node).some((token) => token.includes('dashed'))).length, 0,
        '空态不再用 border-dashed 虚线框');
    for (const stretch of ['h-full', 'flex-1', 'min-h-full']) {
        assert.equal(hasToken(empty, stretch), false, `空态不许用 ${stretch} 拉满高度`);
    }
    assert.ok(text(empty).includes(TASKS.emptyHint), '空态保留既有说明文案');
    assert.equal(findAll(scroller, (node) => node === empty).length, 1, '空态占滚动流的位置，不另起容器');

    // 筛过之后仍用同一张自然尺寸卡片，只换措辞。
    choose(filterControls(tree).status, QUEUED_STATUS_SET);
    tree = h.render();
    empty = emptyCard(tree);
    assert.ok(empty && text(empty).includes(TASKS.emptyFiltered), '筛过无结果时显示「没有匹配的任务」');
    assert.equal(findAll(empty, (node) => tokensOf(node).some((token) => token.includes('dashed'))).length, 0);
});

test('one scroller owns mobile scrolling with the exact safe-area padding; pagination lives inside it', () => {
    const h = createHarness({ role: 'user', rows: rows(21) });
    const tree = h.render();

    assert.ok(hasTokens(tree, ['flex', 'h-full', 'min-h-0', 'flex-col']), '根节点是有界的纵向 flex 列');
    const scrollers = findAll(tree, (node) => hasToken(node, 'overflow-y-auto'));
    assert.equal(scrollers.length, 1, '整页只有一个纵向滚动容器');
    const scroller = scrollers[0];
    for (const token of SCROLLER_TOKENS) assert.ok(hasToken(scroller, token), `滚动容器保留 ${token}`);
    assert.ok(hasToken(scroller, SAFE_AREA_PADDING),
        '手机底部安全留白必须精确为 dock 高度 + 安全区 + 1.25rem（不再和壳层重复叠）');

    const next = find(tree, (node) => node.type === 'Button' && text(node).includes(TASKS.nextPage));
    assert.ok(next, '两页时出现「下一页」');
    assert.equal(findAll(tree, (node) => node.type === 'Button' && text(node).includes(TASKS.nextPage)).length, 1);
    assert.equal(findAll(scroller, (node) => node === next).length, 1, '分页在滚动流里，滚到底就能点到');
});

test('each control keeps its selected value and clears back to empty; date uses the local day', () => {
    const h = createHarness({ role: 'admin', rows: rows(3), users: [{ id: 8, username: 'bob' }] });
    const day = '2024-03-05';
    let tree = h.render();

    choose(filterControls(tree).type, 'image');
    tree = h.settle();
    assert.equal(h.calls.at(-1).kind, 'image', '选中类型进查询');
    assert.equal(filterControls(tree).type.props.value, 'image', '下拉显示选中值');
    choose(filterControls(tree).type, '');
    tree = h.settle();
    assert.equal(h.calls.at(-1).kind, '');
    assert.equal(filterControls(tree).type.props.value, SELECT_ALL_SENTINEL, '清空回到「全部」哨兵值');

    choose(filterControls(tree).status, QUEUED_STATUS_SET);
    tree = h.settle();
    assert.equal(h.calls.at(-1).status, QUEUED_STATUS_SET, '状态按桶发逗号集合');
    assert.equal(filterControls(tree).status.props.value, QUEUED_STATUS_SET, '下拉显示选中桶');
    choose(filterControls(tree).status, '');
    tree = h.settle();
    assert.equal(h.calls.at(-1).status, '', '清空状态不再过滤');
    assert.equal(filterControls(tree).status.props.value, SELECT_ALL_SENTINEL);

    choose(filterControls(tree).model, 'veo');
    tree = h.settle();
    assert.equal(h.calls.at(-1).model, 'veo');
    assert.equal(filterControls(tree).model.props.value, 'veo', '输入框保留选中值');
    choose(filterControls(tree).model, '');
    tree = h.settle();
    assert.equal(h.calls.at(-1).model, '', '清空模型不再过滤');

    choose(filterControls(tree).date, day);
    tree = h.settle();
    assert.equal(h.calls.at(-1).startTime, localSeconds(day, '00:00:00'), '本地当天 00:00:00 起');
    assert.equal(h.calls.at(-1).endTime, localSeconds(day, '23:59:59'), '本地当天 23:59:59 止');
    assert.equal(filterControls(tree).date.props.value, day, '原生日期控件显示选中日期');
    assert.equal(text(cellOf(filterGrid(tree), filterControls(tree).date)).includes(TASKS.dateFilter), false,
        '选中日期后空值标签让位给原生日期文本');
    choose(filterControls(tree).date, '');
    tree = h.settle();
    assert.equal(h.calls.at(-1).startTime, 0, '清空日期不再限制起始时间');
    assert.equal(h.calls.at(-1).endTime, 0);
    assert.ok(text(cellOf(filterGrid(tree), filterControls(tree).date)).includes(TASKS.dateFilter), '清空后标签回来');

    choose(filterControls(tree).user, '8');
    tree = h.settle();
    assert.equal(h.calls.at(-1).userId, 8, '管理员收窄到指定用户');
    assert.equal(filterControls(tree).user.props.value, '8');
    choose(filterControls(tree).user, '');
    tree = h.settle();
    assert.equal(h.calls.at(-1).userId, 0, '清空用户回到按权限默认');
    assert.equal(filterControls(tree).user.props.value, '');
});

test('admin reset: all five filters survive paging, then the memo-child reset clears page, query and controls', () => {
    const h = createHarness({ role: 'admin', rows: rows(41), users: [{ id: 8, username: 'bob' }] });
    const day = '2024-03-05';
    const steps = [
        ['kind', (tree) => choose(filterControls(tree).type, 'image'), (last) => last.kind === 'image'],
        ['status', (tree) => choose(filterControls(tree).status, QUEUED_STATUS_SET), (last) => last.status === QUEUED_STATUS_SET],
        ['model', (tree) => choose(filterControls(tree).model, 'veo'), (last) => last.model === 'veo'],
        ['date', (tree) => choose(filterControls(tree).date, day), (last) => last.startTime === localSeconds(day, '00:00:00')],
        ['user', (tree) => choose(filterControls(tree).user, '8'), (last) => last.userId === 8],
    ];

    // 每个筛选都从第 2 页开始设置：设置动作必须把页码收回第 1 页，且前面的筛选不被冲掉。
    const applied = [];
    for (const [name, apply, matched] of steps) {
        const tree = goToPage2(h);
        apply(tree);
        h.settle();
        const last = h.calls.at(-1);
        assert.equal(last.page, 1, `${name}: 设置筛选后回到第 1 页`);
        assert.ok(matched(last), `${name}: 选中值进了查询`);
        applied.push([name, matched]);
        for (const [earlier, stillMatched] of applied) {
            assert.ok(stillMatched(last), `${earlier}: 设置 ${name} 之后仍保留`);
        }
    }

    // 五个筛选同时生效。
    const active = h.calls.at(-1);
    assert.deepEqual(
        {
            kind: active.kind, status: active.status, model: active.model,
            startTime: active.startTime, endTime: active.endTime, userId: active.userId,
        },
        {
            kind: 'image', status: QUEUED_STATUS_SET, model: 'veo',
            startTime: localSeconds(day, '00:00:00'), endTime: localSeconds(day, '23:59:59'), userId: 8,
        },
        '逐项设置后五个筛选全部保留',
    );

    // 筛选生效时翻到第 2 页，再点 memo 子组件里真正的重置按钮。
    const paged = goToPage2(h);
    assert.equal(h.calls.at(-1).page, 2, '重置前停在第 2 页');
    const [actionsElement] = h.childElements(paged);
    assert.equal(actionsElement?.props?.canReset, true, '有筛选时动作壳收到 canReset');
    assert.equal(findAll(paged, (node) => typeof node.props?.onClick === 'function' && text(node).includes(LIST.reset)).length, 0,
        '重置按钮不在面板本身——面板树里只有 memo 子元素');
    const resets = resetButtons(h, paged);
    assert.equal(resets.length, 1, '有筛选时出现唯一的重置按钮');
    assert.ok(text(resets[0]).includes(LIST.reset), '重置文案走既有 log.list.reset');

    resets[0].props.onClick();
    const tree = h.settle();
    const last = h.calls.at(-1);
    assert.equal(last.page, 1, '重置后从第 2 页收回第 1 页');
    assert.equal(last.kind, '', '重置清类型');
    assert.equal(last.status, '', '重置清状态');
    assert.equal(last.model, '', '重置清模型');
    assert.equal(last.startTime, 0, '重置清日期起始');
    assert.equal(last.endTime, 0, '重置清日期结束');
    assert.equal(last.userId, 0, '重置清用户维度');

    const controls = filterControls(tree);
    assert.equal(controls.type.props.value, SELECT_ALL_SENTINEL, '类型下拉清回「全部」');
    assert.equal(controls.status.props.value, SELECT_ALL_SENTINEL, '状态下拉清回「全部」');
    assert.equal(controls.model.props.value, '', '模型输入清空');
    assert.equal(controls.date.props.value, '', '日期输入清空');
    assert.equal(controls.user.props.value, '', '用户下拉清回全部');
    assert.ok(text(cellOf(filterGrid(tree), controls.date)).includes(TASKS.dateFilter), '日期空值标签回来');
    assert.equal(resetButtons(h, tree).length, 0, '清空后重置再次隐藏');
});

test('a single active filter is enough for reset and the emptyFiltered wording (kind, date, admin user)', () => {
    const day = '2024-03-05';
    const cases = [
        ['kind', (tree) => choose(filterControls(tree).type, 'image')],
        ['date', (tree) => choose(filterControls(tree).date, day)],
        ['admin user', (tree) => choose(filterControls(tree).user, '8')],
    ];
    for (const [name, apply] of cases) {
        const h = createHarness({ role: 'admin', rows: [], users: [{ id: 8, username: 'bob' }] });
        let tree = h.render();
        assert.ok(text(emptyCard(tree)).includes(TASKS.empty), `${name}: 无筛选时空态是「暂无任务」`);
        assert.equal(resetButtons(h, tree).length, 0, `${name}: 无筛选不显示重置`);

        apply(tree);
        tree = h.settle();
        assert.ok(text(emptyCard(tree)).includes(TASKS.emptyFiltered), `${name}: 单个筛选就显示「没有匹配的任务」`);
        assert.equal(h.childElements(tree)[0]?.props?.canReset, true, `${name}: 动作壳收到 canReset`);
        const resets = resetButtons(h, tree);
        assert.equal(resets.length, 1, `${name}: 单个筛选就足以出现重置`);

        resets[0].props.onClick();
        tree = h.settle();
        assert.ok(text(emptyCard(tree)).includes(TASKS.empty), `${name}: 重置后回到「暂无任务」`);
        assert.equal(resetButtons(h, tree).length, 0, `${name}: 重置后隐藏`);
        assert.equal(h.calls.at(-1).page, 1, `${name}: 重置留在第 1 页`);
    }
});

test('info rail keeps the total on the left and refresh/updating on the right', () => {
    const h = createHarness({ role: 'user', rows: rows(3) });
    let tree = h.render();
    const totalLabel = TASKS.total.replace('{count}', '3');
    const rail = find(tree, (node) => hasToken(node, 'justify-between') && text(node).includes(totalLabel));
    assert.ok(rail, '计数/状态在左、动作在右的 info rail 存在');

    const cells = childrenOf(rail);
    const totalIndex = cells.findIndex((cell) => text(cell).includes(totalLabel));
    const [actionsElement] = h.childElements(rail);
    assert.ok(actionsElement, '刷新/重置动作壳挂在 rail 上');
    assert.ok(totalIndex !== -1 && cells.indexOf(actionsElement) > totalIndex, '总数在左，动作在右');
    assert.equal(actionsElement.props.refreshLabel, TASKS.refresh, '刷新文案取既有 mediaTasks.refresh');

    let actions = h.renderChild(actionsElement);
    const refresh = find(actions, (node) => node.props?.['aria-label'] === TASKS.refresh);
    assert.ok(refresh, '刷新按钮有无障碍名（图标按钮不是空白控件）');
    assert.equal(refresh.props.disabled, false);
    for (const button of findAll(actions, (node) => node.type === 'Button')) {
        const name = button.props?.['aria-label'] ?? button.props?.title ?? text(button);
        assert.ok(String(name ?? '').trim().length > 0, '动作按钮都有可读名，不留空白图标');
    }

    // 更新中：状态文案 + 刷新禁用（避免叠请求）。
    h.server.isFetching = true;
    tree = h.render();
    assert.ok(text(tree).includes(TASKS.updating), '更新中状态可见');
    actions = h.renderChild(h.childElements(tree)[0]);
    assert.equal(find(actions, (node) => node.props?.['aria-label'] === TASKS.refresh).props.disabled, true,
        '更新中禁用刷新');

    // 不在请求中：点刷新真的触发 refetch。
    h.server.isFetching = false;
    tree = h.render();
    actions = h.renderChild(h.childElements(tree)[0]);
    const before = h.state.refetch;
    find(actions, (node) => node.props?.['aria-label'] === TASKS.refresh).props.onClick();
    assert.equal(h.state.refetch, before + 1, '点刷新触发 refetch');

    // 加载中：状态文案为「加载中…」，并保留可读的加载骨架。
    h.server.isLoading = true;
    tree = h.render();
    assert.ok(text(tree).includes(TASKS.loading), '加载中状态可见');
    assert.ok(find(tree, (node) => node.props?.['aria-label'] === TASKS.loading), '加载骨架有无障碍名');
});

test('MediaTaskMobileFilter keeps its memo export and stays a dialog-free action shell', () => {
    const source = read('src/components/modules/log/MediaTaskMobileFilter.tsx');
    // 只锁 memo 形态（既有「按函数型 JSX 节点数卡片」的浅层口径依赖它不等于函数）。
    // 不宣称它跳过轮询重渲染：父级每次渲染传的回调都是新引用，memo 实际挡不住。
    assert.match(source, /export const MediaTaskMobileFilter = memo\(/, '保留 memo 导出（兼容既有节点计数口径）');
    assert.doesNotMatch(source, /@\/components\/ui\/dialog/, '不再依赖弹层模块');
    assert.doesNotMatch(source, /<Dialog\b/, '不再渲染「更多筛选」弹层');
    assert.doesNotMatch(source, /aria-haspopup/, '没有打开筛选弹层的入口');
    assert.match(source, /log\.list/, '重置文案继续走既有 log.list 命名空间');
    const panel = read('src/components/modules/log/MediaTaskPanel.tsx');
    assert.match(panel, /useTranslations\('log\.mediaTasks'\)/, '面板只用既有 mediaTasks 命名空间');
    assert.doesNotMatch(panel, /useTranslations\('log\.list'\)/, '面板不另开第二个命名空间');
});

test('both Track14 files stay UTF-8 without BOM and LF-only', () => {
    for (const file of ['MediaTaskPanel.tsx', 'MediaTaskMobileFilter.tsx']) {
        const source = read(`src/components/modules/log/${file}`);
        assert.ok(!source.startsWith('\uFEFF'), `${file}: 不能带 BOM`);
        assert.doesNotMatch(source, /\r/, `${file}: 只留 LF 换行（不写 CRLF）`);
    }
});

test('no new locale keys: panel keys live in log.mediaTasks, action-shell keys in log.list', () => {
    const files = [
        { file: 'MediaTaskPanel.tsx', namespace: ['log', 'mediaTasks'], min: 10 },
        { file: 'MediaTaskMobileFilter.tsx', namespace: ['log', 'list'], min: 1 },
    ];
    for (const { file, namespace, min } of files) {
        const keys = new Set([...read(`src/components/modules/log/${file}`)
            .matchAll(/\bt\(\s*['"]([A-Za-z0-9_.]+)['"]/g)].map((match) => match[1]));
        assert.ok(keys.size >= min, `${file}: 至少扫到 ${min} 个静态 key（实际 ${keys.size}）`);
        for (const locale of LOCALES) {
            const dict = namespace.reduce((node, part) => node?.[part], locale.data);
            for (const key of keys) {
                assert.ok(Object.hasOwn(dict, key), `${locale.name}: ${namespace.join('.')}.${key} 缺失（不许新增词表键）`);
            }
        }
    }
});
