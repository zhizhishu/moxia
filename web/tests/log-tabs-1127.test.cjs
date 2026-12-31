const { readSplitSource } = require('./read-split-source.cjs');
// fix-ui1127a 日志页三标签的前端测试（含 r1 小修）：media-task 端点真实模块行为 + 实时标签/任务面板接线。
// Track 18：实时标签＝唯一原生纵滚容器 + plain flex shell + 动态 scrollMargin 虚拟列表。
// 渲染断言跑的是真实组件（只把 React 的 hook 边界与传输层换成可控实现），不是源码字符串。
// Run from web/: node --test tests/log-tabs-1127.test.cjs
const test = require('node:test');
const assert = require('node:assert/strict');
const readFileSync = readSplitSource;
const path = require('node:path');
const { setImmediate } = require('node:timers/promises');
const { QueryClient, QueryObserver, ...realReactQuery } = require('@tanstack/react-query');
const { load } = require('./load-typescript.cjs');

const LOG_DIR = path.join(__dirname, '..', 'src', 'components', 'modules', 'log');

function harness() {
    const auth = { user: { id: 1, username: 'alice' } };
    const requests = [];
    const endpoint = load('src/api/endpoints/media-task.ts', {
        '@tanstack/react-query': { ...realReactQuery, useQuery: (options) => options },
        '../client': {
            apiClient: {
                async get(url) {
                    const owner = auth.user ? auth.user.id : 'anonymous';
                    requests.push({ url, owner });
                    return { items: [{ kind: 'video', task_id: `${owner}-t`, status: 'success' }], total: 1, page: 1, page_size: 20 };
                },
            },
        },
        './user': { useAuthStore: (selector) => selector({ user: auth.user }) },
    });
    return {
        auth,
        requests,
        client: new QueryClient({ defaultOptions: { queries: { gcTime: Infinity, staleTime: 30 * 1000 } } }),
        options: (options = {}) => endpoint.useMediaTaskList({ page: 1, pageSize: 20, ...options }),
    };
}

test('media-task list: cache is scoped per user, switching accounts never reuses rows', async (t) => {
    const h = harness();
    const observer = new QueryObserver(h.client, h.options());
    const unsubscribe = observer.subscribe(() => {});
    t.after(() => { unsubscribe(); h.client.clear(); });

    await setImmediate();
    assert.equal(observer.getCurrentResult().data.items[0].task_id, '1-t', 'A sees A rows');
    assert.equal(h.requests.length, 1);

    h.auth.user = { id: 2, username: 'bob' };
    observer.setOptions(h.options());
    const during = observer.getCurrentResult();
    assert.equal(during.data, undefined, 'B must not be shown A rows while loading');
    assert.equal(during.isPlaceholderData, false);

    await setImmediate();
    assert.equal(observer.getCurrentResult().data.items[0].task_id, '2-t', 'B sees B rows');
    assert.equal(h.requests.length, 2, 'B list is fetched, not read out of A cache');
});

test('media-task list: no identity means no request', () => {
    const h = harness();
    h.auth.user = null;
    const options = h.options();
    assert.equal(options.enabled, false, 'unauthenticated list never hits the endpoint');
});

test('media-task list: kind/status/model/time filters land in the query string and the cache key', () => {
    const h = harness();
    const plain = h.options();
    const filtered = h.options({ kind: 'image', status: 'completed', model: 'mj', startTime: 10, endTime: 20 });
    assert.notDeepEqual(plain.queryKey, filtered.queryKey, 'filters change the cache key');
    assert.equal(filtered.queryKey[5], 'image');
    assert.equal(filtered.queryKey[6], 'completed');
    assert.equal(filtered.queryKey[7], 'mj');
    assert.equal(filtered.queryKey[8], 10);
    assert.equal(filtered.queryKey[9], 20);
});

test('media-task list: queryFn forwards every filter to the backend', async () => {
    const h = harness();
    const options = h.options({ kind: 'video', status: 'in_progress,processing', model: 'veo', startTime: 100, endTime: 200 });
    await options.queryFn();
    const url = h.requests[0].url;
    assert.match(url, /status=in_progress/);
    assert.match(url, /model=veo/);
    assert.match(url, /start_time=100/);
    assert.match(url, /end_time=200/);
    assert.match(url, /type=video/);
});

test('media-task endpoint: user_id forwards for admin narrowing and keys the cache', async () => {
    const h = harness();
    const options = h.options({ userId: 8 });
    await options.queryFn();
    assert.match(h.requests[0].url, /user_id=8/);
    const keyed = h.options({ userId: 8 });
    const unkeyed = h.options({ userId: 0 });
    assert.notDeepEqual(keyed.queryKey, unkeyed.queryKey, 'user filter is part of the cache key');
});

test('media-task polling: non-terminal rows keep a 5s refetch, terminal rows stop it', () => {
    const h = harness();
    const options = h.options();
    assert.equal(typeof options.refetchInterval, 'function');
    const live = options.refetchInterval({ state: { data: { items: [{ status: 'processing' }] } } });
    const done = options.refetchInterval({ state: { data: { items: [{ status: 'success' }] } } });
    const imgDone = options.refetchInterval({ state: { data: { items: [{ status: 'completed' }] } } });
    const unknown = options.refetchInterval({ state: { data: { items: [{ status: 'unknown' }] } } });
    assert.equal(live, 5000, 'processing is actively running');
    assert.equal(done, false, 'success is terminal');
    assert.equal(imgDone, false, 'completed is terminal');
    assert.equal(unknown, false, 'unknown (midjourney/history) must not poll forever');
    const queued = options.refetchInterval({ state: { data: { items: [{ status: 'queued' }] } } });
    assert.equal(queued, 5000, 'queued still polls');
});

test('media-task terminal vocabulary covers both image and video statuses', () => {
    const mod = load('src/api/endpoints/media-task.ts', {
        '@tanstack/react-query': { useQuery: () => ({}) },
        '../client': { apiClient: { get: async () => ({}) } },
        './user': { useAuthStore: (selector) => selector({ user: { id: 1 } }) },
    });
    for (const terminal of ['success', 'failure', 'completed', 'failed']) {
        assert.equal(mod.isMediaTaskTerminal(terminal), true, `${terminal} is terminal`);
    }
    for (const live of ['processing', 'in_progress', 'queued', 'submitted', 'not_start', 'unknown', '']) {
        assert.equal(mod.isMediaTaskTerminal(live), false, `${live || '(empty)'} is not terminal`);
    }
    for (const polling of ['processing', 'in_progress', 'queued', 'submitted', 'not_start']) {
        assert.equal(mod.isMediaTaskPollingStatus(polling), true, `${polling} should poll`);
    }
    for (const idle of ['success', 'failure', 'completed', 'failed', 'unknown', '']) {
        assert.equal(mod.isMediaTaskPollingStatus(idle), false, `${idle || '(empty)'} should not poll`);
    }
});

// ---------------------------------------------------------------------------
// 真实组件渲染 harness：不装 DOM、不跑构建、不开浏览器，只把 React 的 hook 边界与传输层
// 换成可控实现，于是断言的是「组件真的渲染了什么 / 传了什么 props」。
// ---------------------------------------------------------------------------
const jsx = (type, props) => ({ type, props: props ?? {} });
const jsxRuntime = { jsx, jsxs: jsx, jsxDEV: jsx, Fragment: 'Fragment' };
const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
const classNameOf = (node) => String(node?.props?.className ?? '');
const hasToken = (className, token) => new RegExp(`(^|\\s)${token.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(\\s|$)`).test(className);
const VISIBLE_ROWS = 3;

function childElements(node) {
    const children = node?.props?.children;
    if (children === undefined || children === null || typeof children === 'boolean') return [];
    return (Array.isArray(children) ? children.flat(Infinity) : [children]).filter((child) => child !== null && child !== undefined && typeof child !== 'boolean');
}
function findAll(node, predicate, includeDialog = false) {
    const hits = [];
    const visit = (current) => {
        if (Array.isArray(current)) { current.forEach(visit); return; }
        if (!current || typeof current !== 'object') return;
        if (predicate(current)) hits.push(current);
        // 抽屉是 portal：默认能找到 Dialog 节点本身，但不进它的子树（里面的滚动/控件不算页面上的）。
        if (current.type === 'Dialog' && !includeDialog) return;
        childElements(current).forEach(visit);
    };
    visit(node);
    return hits;
}
function countText(node, expected) {
    let total = 0;
    const visit = (current) => {
        if (typeof current === 'string' || typeof current === 'number') { if (String(current) === String(expected)) total += 1; return; }
        if (Array.isArray(current)) { current.forEach(visit); return; }
        if (current && typeof current === 'object') childElements(current).forEach(visit);
    };
    visit(node);
    return total;
}
// 把函数组件元素就地展开（实时面板），这样「滚动主人」「筛选控件」这类断言看的是完整真实树。
function expandTree(node, resolve) {
    if (Array.isArray(node)) return node.flatMap((child) => expandTree(child, resolve));
    if (!node || typeof node !== 'object') return node;
    const replacement = resolve(node);
    if (replacement !== undefined) return expandTree(replacement, resolve);
    return { type: node.type, props: { ...node.props, children: expandTree(node.props?.children, resolve) } };
}
function makeHooks(overrides = []) {
    const slots = [];
    let cursor = 0;
    return {
        begin() { cursor = 0; },
        react: {
            useState(initial) {
                const index = cursor++;
                if (!slots[index]) {
                    const injected = overrides[index];
                    slots[index] = { value: injected === undefined ? (typeof initial === 'function' ? initial() : initial) : injected };
                }
                const slot = slots[index];
                return [slot.value, (next) => { slot.value = typeof next === 'function' ? next(slot.value) : next; }];
            },
            useRef(initial) { const index = cursor++; if (!slots[index]) slots[index] = { current: initial }; return slots[index]; },
            useMemo(factory) { const index = cursor++; slots[index] = { value: factory() }; return slots[index].value; },
            useCallback(fn) { cursor += 1; return fn; },
            useEffect() { cursor += 1; }, useLayoutEffect() { cursor += 1; },
        },
    };
}
// 翻译器把「命名空间 + 键 + 插值」原样拼出来：断言能锁死用的是哪个键、传了什么值。
function makeTranslator(calls) {
    return (namespace) => (key, values) => {
        calls.push({ path: `${namespace}.${key}`, values });
        if (values === undefined) return `${namespace}.${key}`;
        return `${namespace}.${key}(${Object.keys(values).map((name) => `${name}=${values[name]}`).join(',')})`;
    };
}
// 在途行样本：模型名/渠道名都是真实形状的长字符串（带日期后缀），验证不横溢也不被改写。
function runningStates(count, extra = {}) {
    return Array.from({ length: count }, (_unused, index) => ({
        id: 1000 + index, status: 'running', started_at: new Date(1_700_000_000_000 + index * 1000).toISOString(),
        model: `claude-sonnet-4-5-20250929-variant-${index}`, endpoint: index % 2 === 0 ? 'chat_completions' : 'responses',
        round: 1, sending: true, target_channel: 'claude-max', rescuable: false, ...extra,
    }));
}

function loadLiveTab(options = {}) {
    const hooks = makeHooks(options.state ?? []);
    const marker = options.panel ?? ((props) => ({ type: 'LiveActivityPanelStub', props }));
    const mod = load('src/components/modules/log/LiveTab.tsx', {
        react: hooks.react,
        'react/jsx-runtime': jsxRuntime,
        'next-intl': { useTranslations: makeTranslator([]) },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/api/endpoints/log': { useRequestStateStream: () => ({ states: options.states ?? [], isConnected: options.connected ?? true }) },
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role: options.isAdmin ? 'admin' : 'user' } }) },
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/badge': widgets('Badge'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogHeader DialogTitle'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        './LiveActivityPanel': { LiveActivityPanel: marker },
    });
    hooks.begin();
    return { mod, marker, tree: mod.LiveTab(), render: () => { hooks.begin(); return mod.LiveTab(); } };
}

function loadLivePanel(options = {}) {
    const virtualCalls = [];
    const hooks = makeHooks(options.state ?? []);
    // @tanstack/react-virtual 的替身：只渲染可视窗口那几行，用来证明「只渲染可视行」而不是全量平铺。
    const useVirtualizer = (options_) => {
        const result = {
            options: options_,
            getTotalSize: () => options_.count * options_.estimateSize(),
            getVirtualItems: () => Array.from({ length: Math.min(options_.count, VISIBLE_ROWS) }, (_unused, index) => ({
                index, key: options_.getItemKey(index), start: options_.scrollMargin + index * options_.estimateSize(), size: options_.estimateSize(),
            })),
            measureElement: () => {},
        };
        virtualCalls.push(result);
        return result;
    };
    const mod = load('src/components/modules/log/LiveActivityPanel.tsx', {
        react: hooks.react,
        'react/jsx-runtime': jsxRuntime,
        'next-intl': { useTranslations: makeTranslator([]) },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/components/ui/badge': widgets('Badge'),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/common/Toast': { toast: { error() {}, success() {} } },
        '@/api/endpoints/intervention': {
            useInterventionList: () => ({ data: options.interventions ?? [], isSuccess: true }),
            useRetryIntervention: () => ({ isPending: false, variables: null, mutate() {} }),
            useAbortIntervention: () => ({ isPending: false, variables: null, mutate() {} }),
            useAbortRunningRequest: () => ({ mutateAsync: async () => {} }),
            useRescueRunningRequest: () => ({ mutateAsync: async () => {} }),
        },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/lib/log-auto-refresh': load('src/lib/log-auto-refresh.ts'),
        '@tanstack/react-virtual': { useVirtualizer },
    });
    return { mod, virtualCalls, render: (props) => { hooks.begin(); return mod.LiveActivityPanel(props); } };
}

test('log page: live uses a plain definite-height shell, tasks keeps PageWrapper, requests keeps its renderer', () => {
    const events = [];
    const switcherSeen = [];
    const page = { t: (key) => `log.${key}`, logPanel: 'live', setLogPanel: (next) => events.push(next) };
    const mod = load('src/components/modules/log/index.tsx', {
        react: { useState: (value) => [value, () => {}], useEffect() {}, useRef: (value) => ({ current: value }) },
        'react/jsx-runtime': jsxRuntime,
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/components/common/PageWrapper': widgets('PageWrapper'),
        './use-log-page-state': { useLogPageState: () => page },
        './use-log-page-controls': { useLogPageControls: () => ({}) },
        './log-request-page': { renderLogRequestPage: (_state, switcher) => { switcherSeen.push(switcher); return { type: 'LogRequestPageStub', props: {} }; } },
        './MediaTaskPanel': { MediaTaskPanel: 'MediaTaskPanel' },
        './LiveTab': { LiveTab: 'LiveTab' },
    });
    const liveTree = mod.Log();
    assert.equal(liveTree.type, 'div', '实时标签的根是普通 div（绕开 PageWrapper 的逐子 motion.div layout）');
    for (const token of ['flex', 'h-full', 'min-h-0', 'flex-col', 'overflow-hidden']) assert.ok(hasToken(classNameOf(liveTree), token), `实时外壳必须保留 ${token}`);
    const liveChildren = childElements(liveTree);
    assert.deepEqual([liveChildren.length, liveChildren[1].type], [2, 'LiveTab'], '外壳里只有切换器 + LiveTab');
    const switcher = liveChildren[0];
    const tabs = findAll(switcher, (node) => node.type === 'button');
    assert.deepEqual(
        [tabs.map((tab) => tab.props['aria-selected']), tabs.map((tab) => childElements(tab).filter((child) => typeof child === 'string'))],
        [[true, false, false], [['log.tabs.live'], ['log.tabs.requests'], ['log.tabs.tasks']]],
        '三个 tab 按 live/requests/tasks 排，实时选中'
    );
    tabs[1].props.onClick();
    assert.deepEqual(events, ['requests'], '点第二个 tab 真的切到请求日志');
    const pageSource = readFileSync(path.join(LOG_DIR, 'index.tsx'), 'utf8');
    assert.doesNotMatch(pageSource, /<VideoTaskPanel/);
    page.logPanel = 'tasks';
    const tasksTree = mod.Log();
    assert.equal(tasksTree.type, 'PageWrapper', '任务标签仍走 PageWrapper 基座（行为不变）');
    assert.ok(hasToken(classNameOf(tasksTree), '[&>*:last-child]:flex-1'), '任务标签仍靠末项 flex-1 定高');
    assert.equal(childElements(tasksTree)[1].type, 'MediaTaskPanel');

    page.logPanel = 'requests';
    assert.equal(mod.Log().type, 'LogRequestPageStub');
    assert.equal(switcherSeen.length, 1, '请求日志仍由 log-request-page 渲染');
    assert.deepEqual(
        findAll(switcherSeen[0], (node) => node.type === 'button').map((tab) => childElements(tab).filter((child) => typeof child === 'string')),
        [['log.tabs.live'], ['log.tabs.requests'], ['log.tabs.tasks']],
        '请求日志渲染器拿到的也是同一套三标签切换器（不跨 render 比元素引用）'
    );
});

test('live tab + panel: exactly one native scroll owner, one filter definition for both layouts', () => {
    const panel = loadLivePanel();
    const tab = loadLiveTab({ states: runningStates(2), isAdmin: true });
    const tree = expandTree(tab.tree, (node) => (node.type === tab.marker ? panel.render(node.props) : undefined));

    const scrollers = findAll(tree, (node) => /\boverflow-y-(auto|scroll)\b/.test(classNameOf(node)));
    assert.equal(scrollers.length, 1, `整页只能有一个原生纵滚容器，实际 ${scrollers.length}`);
    assert.equal(findAll(tree, (node) => node.props?.['data-live-scroll'] === true).length, 1);
    assert.ok(hasToken(classNameOf(scrollers[0]), 'flex-1'), '滚动视口靠 flex-1 拿宿主给的确定高度');
    // 面板是真实渲染出来的（不是 stub 误绿）：仰点 + 两行在途行都要在。
    assert.equal(findAll(tree, (node) => node.props?.['aria-label'] === 'log.live.activeActivity').length, 1, '真实面板已渲染');
    assert.equal(findAll(tree, (node) => node.type === 'details').length, 2, '两条在途行真的渲染出来');

    // 四个筛选控件只定义一次：桌面栅格与手机弹层各摆一份，属性/值完全一致。
    const sheet = findAll(tree, (node) => node.type === 'Dialog')[0];
    const inSheet = findAll(sheet, (node) => node.type === 'SearchableSelect', true);
    const onPage = findAll(tree, (node) => node.type === 'SearchableSelect');
    assert.equal(onPage.length, 4, '管理员四个筛选控件齐全');
    assert.deepEqual(inSheet.map((node) => [node.props.ariaLabel, node.props.value]), onPage.map((node) => [node.props.ariaLabel, node.props.value]), '两种布局摆的是同一套控件（属性/值一致）');
    const grid = findAll(tree, (node) => hasToken(classNameOf(node), 'md:grid-cols-4') && hasToken(classNameOf(node), 'grid'));
    assert.equal(grid.length, 1, 'md 4 栏 / lg 12 栏的筛选栅格只有一处');
    assert.ok(hasToken(classNameOf(grid[0]), 'lg:grid-cols-12') && hasToken(classNameOf(grid[0]), 'min-w-0'), '栅格保留 lg 12 栅 + min-w-0');
    assert.equal(findAll(grid[0], (node) => node.props?.['data-live-count'] === true).length, 0, '计数不在栅格里（是同一行的兄弟）');
    assert.equal(findAll(tree, (node) => node.props?.['data-live-count'] === true).length, 2, '手机与 md 各一处计数');
    const content = findAll(sheet, (node) => node.type === 'DialogContent', true)[0];
    assert.ok(hasToken(classNameOf(content), 'max-md:rounded-2xl') && hasToken(classNameOf(content), 'max-md:w-[calc(100vw-2rem)]'), '手机弹层按 D-UI-05 居中弹窗');
    assert.ok(!['max-md:bottom-0', 'max-md:rounded-t-2xl', 'max-md:translate-y-0'].some((token) => hasToken(classNameOf(content), token)), '手机弹层不再贴底上拉');
});

test('live tab interactions: drawer opens, badge 4→3→0, filter values follow', () => {
    const tab = loadLiveTab({ states: runningStates(3), isAdmin: true });
    const dialogs = (tree) => findAll(tree, (node) => node.type === 'Dialog', true);
    const selects = (tree) => findAll(tree, (node) => node.type === 'SearchableSelect');
    const badge = (tree) => findAll(tree, (node) => node.props?.['data-live-filter-count'] === true).map((node) => childElements(node));
    assert.equal(dialogs(tab.tree)[0].props.open, false, '抽屉默认关着');
    findAll(tab.tree, (node) => node.type === 'button' && node.props['aria-expanded'] !== undefined)[0].props.onClick();
    assert.equal(dialogs(tab.render())[0].props.open, true, '点筛选入口真的开抽屉');
    assert.deepEqual(selects(tab.tree).map((node) => node.props.ariaLabel), ['log.liveTab.filterUserKey', 'log.liveTab.filterChannel', 'log.liveTab.filterModel', 'log.liveTab.filterEndpoint'], '管理员四个控件');
    assert.deepEqual(selects(loadLiveTab({ isAdmin: false }).tree).map((node) => node.props.ariaLabel), ['log.liveTab.filterChannel', 'log.liveTab.filterModel', 'log.liveTab.filterEndpoint'], '用户/Key 仅限管理员（普通用户三个）');
    ['u:7', 'claude-max', 'claude-sonnet-4-5-20250929-variant-0', 'chat'].forEach((value, index) => selects(tab.tree)[index].props.onValueChange(value));
    const filtered = tab.render();
    assert.deepEqual(badge(filtered), [[4]], '四个维度生效 → 角标 4');
    assert.deepEqual(selects(filtered).map((node) => node.props.value), ['u:7', 'claude-max', 'claude-sonnet-4-5-20250929-variant-0', 'chat'], '筛选行跟着更新');
    childElements(findAll(filtered, (node) => node.props?.['data-live-chips'] === true)[0])[1].props.onClear();
    assert.deepEqual(badge(tab.render()), [[3]], '关掉一个 chip → 4→3');
    findAll(tab.render(), (node) => node.type === 'Button' && node.props['aria-label'] === 'log.list.reset')[0].props.onClick();
    const cleared = tab.render();
    assert.equal(badge(cleared).length, 0, '清空后 → 0');
    assert.equal(findAll(cleared, (node) => node.props?.['data-live-chips'] === true).length, 0, 'chips 全消失');
    assert.deepEqual(selects(cleared).map((node) => node.props.value), ['', '', '', ''], '筛选值真的清空');
    const offline = loadLiveTab({ states: runningStates(2), isAdmin: true, connected: false });
    assert.deepEqual([findAll(offline.tree, (node) => node.type === offline.marker)[0].props.requestStates.length, countText(offline.tree, 'log.live.reconnecting')], [2, 2], '断连不清空在途行，只顶栏提醒');
});

test('live panel fullPage: empty renders the in-flight-0 empty state, 80 flat, 81 virtual on the same viewport', () => {
    const panel = loadLivePanel();
    const scrollElement = { children: [], offsetTop: 0, firstElementChild: null };
    const base = { isAdmin: false, enabled: true, requestStateConnected: true, historyLogIDs: new Set(), fullPage: true, scrollElement };

    // 空态：LiveTab 传进来的兜底空态必须渲染出来（fullPage 不再返回 null）。
    const emptyTab = loadLiveTab({ states: [], isAdmin: false });
    const emptyTree = expandTree(emptyTab.tree, (node) => (node.type === emptyTab.marker ? panel.render(node.props) : undefined));
    const empty = findAll(emptyTree, (node) => node.props?.['data-live-empty'] === true);
    assert.deepEqual(
        [empty.length, countText(empty[0], 'log.liveTab.inFlight(count=0)'), countText(empty[0], 'log.live.reconnecting')],
        [1, 1, 0],
        '空态真的渲染（用「在途 0 条」已有键），连接状态不在空态里重复报'
    );

    const flatTree = panel.render({ ...base, requestStates: runningStates(80) });
    assert.deepEqual(
        [findAll(flatTree, (node) => node.type === 'details').length, findAll(flatTree, (node) => node.props?.['data-live-virtual'] === true).length, panel.virtualCalls.length],
        [80, 0, 0],
        '80 条全部平铺、不挂虚拟列表'
    );

    // >80：挂虚拟子组件，用的是宿主同一个 viewport（不是自己新建一个滚动容器）。
    // 函数组件在断言前展开（虚拟行是 LiveVirtualRows 渲染出来的，不展开就只看得到外壳）。
    const expandAll = (node) => (typeof node.type === 'function' ? node.type(node.props) : undefined);
    const states = runningStates(81);
    const virtualTree = expandTree(panel.render({ ...base, requestStates: states }), expandAll);
    assert.equal(findAll(virtualTree, (node) => node.props?.['data-live-virtual'] === true).length, 1, '81 条挂上虚拟子组件');
    assert.equal(panel.virtualCalls.length, 1);
    const [rowVirtualizer] = panel.virtualCalls;
    assert.deepEqual([rowVirtualizer.options.count, rowVirtualizer.options.overscan, rowVirtualizer.options.estimateSize()], [81, 6, 56], 'count / overscan / 行高估值');
    assert.strictEqual(rowVirtualizer.options.getScrollElement(), scrollElement, '虚拟化用宿主传下来的同一个 viewport');
    assert.deepEqual([rowVirtualizer.options.getItemKey(0), rowVirtualizer.options.getItemKey(80)], [1000, 1080], 'key 用行 id（不是下标）');
    const wrappers = findAll(virtualTree, (node) => node.props?.['data-index'] !== undefined);
    assert.equal(wrappers.length, VISIBLE_ROWS, '只渲染可视行，不是 81 行全量');
    wrappers.forEach((wrapper, index) => {
        assert.strictEqual(wrapper.props.ref, rowVirtualizer.measureElement, '每行都挂 measureElement（展开 details 会变高）');
        assert.match(String(wrapper.props.style.transform), new RegExp(`translateY\\(${index * 56}px\\)`), '行位置 = start - 动态 offset');
    });

    const pendingPanel = loadLivePanel();
    const pendingTree = pendingPanel.render({ ...base, scrollElement: null, requestStates: runningStates(81) });
    assert.deepEqual([findAll(pendingTree, (node) => node.type === 'details').length, findAll(pendingTree, (node) => node.props?.['data-live-virtual'] === true).length], [81, 0], 'ref 未就绪时 81 行原生平铺');
    assert.equal(pendingPanel.virtualCalls.length, 0);
    const offsetPanel = loadLivePanel({ state: { 7: 137 } }); // scrollMargin 是第 8 个 hook（4×useState + effect + 2×ref）
    const offsetTree = expandTree(offsetPanel.render({ ...base, requestStates: runningStates(81) }), expandAll);
    assert.equal(offsetPanel.virtualCalls[0].options.scrollMargin, 137, '测出来的偏移真的传给了虚拟器');
    assert.match(String(findAll(offsetTree, (node) => node.props?.['data-index'] === 1)[0].props.style.transform), /translateY\(56px\)/, '行位置 = start(137+56) - margin(137) = 56');

    const trimmed = runningStates(91).slice(10);
    const afterDelete = loadLivePanel();
    const deleteTree = expandTree(afterDelete.render({ ...base, requestStates: trimmed }), expandAll);
    const reordered = [...trimmed].reverse();
    const afterReorder = loadLivePanel();
    const reorderTree = expandTree(afterReorder.render({ ...base, requestStates: reordered }), expandAll);
    assert.deepEqual([afterDelete.virtualCalls.length, afterReorder.virtualCalls.length, findAll(deleteTree, (node) => node.props?.['data-live-virtual'] === true).length, findAll(reorderTree, (node) => node.props?.['data-live-virtual'] === true).length], [1, 1, 1, 1], '两次重建都真的挂上了虚拟列表');
    assert.deepEqual([afterDelete.virtualCalls[0].options.getItemKey(0), afterReorder.virtualCalls[0].options.getItemKey(0)], [trimmed[0].id, reordered[0].id], '删除/重排后 key 仍等于该行自己的 id');
    assert.equal(findAll(panel.render({ ...base, requestStates: [] }), (node) => node.type === 'details').length, 0, '没兜底时空态一行也不渲染（嵌入形态才是返回 null）');
});

test('live panel !fullPage: empty returns null, collapsed hides the list but keeps the count, rescue stays admin-only', () => {
    const base = { isAdmin: true, enabled: true, requestStateConnected: true, historyLogIDs: new Set() };
    const openPanel = loadLivePanel();
    assert.equal(openPanel.render({ ...base, requestStates: [] }), null, '嵌入形态空数据必须返回 null（原契约）');
    const open = openPanel.render({ ...base, requestStates: runningStates(2) });
    const openHeader = findAll(open, (node) => node.type === 'button' && node.props['aria-expanded'] !== undefined)[0];
    assert.deepEqual(
        [findAll(open, (node) => hasToken(classNameOf(node), 'max-h-60')).length, findAll(open, (node) => node.type === 'details').length, openHeader.props['aria-expanded']],
        [1, 2, true],
        '嵌入形态自带 max-h 视口、两行都渲染、表头展开'
    );

    const collapsed = loadLivePanel({ state: [undefined, undefined, undefined, true] }).render({ ...base, requestStates: runningStates(2) });
    assert.equal(findAll(collapsed, (node) => node.type === 'details').length, 0, '收起时不渲染任何行');
    assert.equal(findAll(collapsed, (node) => hasToken(classNameOf(node), 'max-h-60')).length, 0, '收起时连滚动视口都不渲染');
    assert.equal(findAll(collapsed, (node) => node.type === 'button' && node.props['aria-expanded'] !== undefined)[0].props['aria-expanded'], false, 'aria-expanded 跟着折叠状态');
    assert.deepEqual([countText(collapsed, 'log.live.activeActivity'), countText(collapsed, 2)], [1, 1], '收起后表头标题与计数仍在');

    const intervention = {
        id: 'iv-1', log_id: 9001, request_model: 'claude-opus-4-1-20250805', endpoint: 'messages',
        attempts: [], last_error: '', created_at: '2024-01-01T00:00:00Z', waiting_for: '等待渠道恢复', rescue_round: 2,
    };
    const states = [{ ...runningStates(1)[0], id: 200, intervention_id: 'iv-1' }, { ...runningStates(1)[0], id: 201 }];
    const stopButtons = (tree) => findAll(tree, (node) => node.type === 'Button' && node.props['aria-label'] === 'log.live.stop').length;
    const userTree = loadLivePanel({ interventions: [intervention] }).render({ ...base, isAdmin: false, requestStates: states });
    assert.deepEqual([countText(userTree, 'log.live.rescue'), stopButtons(userTree)], [0, 0], '普通用户既看不到救援行也没有中止按钮');
    const adminTree = loadLivePanel({ interventions: [intervention] }).render({ ...base, requestStates: states });
    assert.deepEqual(
        [countText(adminTree, 'log.live.rescue'), countText(adminTree, 'log.live.running'), stopButtons(adminTree)],
        [1, 1, 2],
        '管理员看到救援行 + 未被接管的在途行，各有一个中止按钮'
    );
    // 中止按钮独立于 summary：每行 = [details, Button]，summary 里没有中止按钮。
    const rows = findAll(adminTree, (node) => node.type === 'div' && hasToken(classNameOf(node), 'items-start gap-2') && childElements(node).length === 2);
    assert.equal(rows.length, 2, '救援行与在途行都是「details + 中止按钮」的兄弟结构');
    for (const row of rows) {
        const [details, abortButton] = childElements(row);
        assert.deepEqual([details.type, abortButton.type, findAll(findAll(details, (node) => node.type === 'summary')[0], (node) => node.type === 'Button').length], ['details', 'Button', 0], 'summary 里没有中止按钮');
    }
});

test('media task panel: unified buckets, fail gating, copy size, user filter', () => {
    const panel = readFileSync(path.join(LOG_DIR, 'MediaTaskPanel.tsx'), 'utf8');
    const required = [
        'typeFilter', 'statusFilter', 'modelFilter', 'useMediaTaskList',
        'not_start: \'queued\'', 'completed: \'success\'', 'failure: \'failed\'', 'processing: \'in_progress\'',
        '\'not_start,submitted,queued\'', '\'in_progress,processing\'',
        'statusBucket(task.status) === \'failed\' || statusBucket(task.status) === \'unknown\'',
        'copyIconClassName="size-3"', 'userFilter', 'useUserList({ enabled: isAdmin })',
        'task_id', 'model', 'status', 'progress', 'fail_reason', 'result_url',
    ];
    for (const token of required) assert.ok(panel.includes(token), `MediaTaskPanel 必须保留 ${token}`);
});
