// Run from web/: node --test tests/model-audit-refresh.test.cjs
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { setImmediate } = require('node:timers/promises');
const { load } = require('./load-typescript.cjs');

// QueryObserver must use its browser timers, not its server-rendering branch.
global.window = {};
const { QueryClient, QueryObserver, MutationObserver, focusManager } = require('@tanstack/react-query');
const React = require('react');

const snapshot = (results = []) => ({ last_run_unix: 100, target_count: results.length, ran_count: results.length, results, disclaimer: 'fixture' });
const clean = { channel_id: 7, channel_name: 'test channel', model: 'test-model', trigger: 'schedule', verdict: 'none', score: 0 };
const suspicious = { ...clean, verdict: 'high', score: 90, trigger: 'echo_mismatch' };
const log = Object.freeze({ id: 42, time: 100, channel: 7, actual_model_name: 'test-model', request_model_name: 'requested-model', attempts: [], input_tokens: 0, output_tokens: 0, cost: 0, use_time: 1 });

function endpoint(client, apiClient) {
    return load('src/api/endpoints/model-audit.ts', {
        '@tanstack/react-query': { useQuery: (options) => options, useMutation: (options) => options, useQueryClient: () => client },
        '../client': { apiClient },
        '@/lib/logger': { logger: { error() {} } },
    });
}

// Execute the actual component functions and preserve hook memo identities between renders.
// DOM/widgets are deliberately stubbed; browser layout and interaction remain a browser test.
function hooks() {
    const slots = [];
    let cursor = 0;
    return {
        begin() { cursor = 0; },
        react: {
            ...React,
            useMemo(fn, deps) {
                const i = cursor++;
                if (!slots[i] || deps.some((value, j) => !Object.is(value, slots[i].deps[j]))) slots[i] = { deps, value: fn() };
                return slots[i].value;
            },
            useState(initial) { return [typeof initial === 'function' ? initial() : initial, () => {}]; },
            // 稳定引用：组件里拿它存 AbortController，每次渲染换新对象会丢状态。
            useRef(initial) {
                const i = cursor++;
                if (!slots[i]) slots[i] = { current: initial };
                return slots[i];
            },
            // 与 React 一致：deps 不变就返回同一个函数引用（LogCard 比较器按引用比回调）。
            useCallback(fn, deps) {
                const i = cursor++;
                if (!slots[i] || !deps || deps.some((value, j) => !Object.is(value, slots[i].deps[j]))) slots[i] = { deps: deps ?? [], value: fn };
                return slots[i].value;
            },
            useEffect() {},
            useDeferredValue(value) { return value; },
        },
    };
}
const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
function findElement(node, predicate) {
    if (Array.isArray(node)) return node.map((child) => findElement(child, predicate)).find(Boolean);
    if (!node || typeof node !== 'object') return undefined;
    return predicate(node) ? node : findElement(node.props?.children, predicate);
}
function text(node) {
    if (Array.isArray(node)) return node.map(text).join('');
    if (!node || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return text(node.props?.children);
}
let lastItemModule;
function logComponentsItem() { logComponents(); return lastItemModule; }
// 冻结闩/缓冲/恢复的真模块。AutoRefreshControl.tsx 与 index.tsx 都 import 它，
// 所以这个 mock 少了就会掉到真实别名解析，整份日志卡测试报
// `Cannot find module '@/lib/log-live-buffer'`（requireStack=AutoRefreshControl.tsx）。
// 测到的必须是线上那一套判定，所以直接加载真文件，不伪造返回。
const liveBufferModule = load('src/lib/log-live-buffer.ts');
assert.equal(typeof liveBufferModule.pendingUnreadLabel, 'function', 'real helper is loaded, not a stub');
assert.equal(typeof liveBufferModule.freezeLiveBuffer, 'function', 'freeze latch comes from the real module');
function logComponents() {
    let queryResult = { data: undefined, isError: false };
    const pageHooks = hooks();
    const cardHooks = hooks();
    const common = {
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role: 'admin' } }), useUserList: () => ({ data: [] }) },
        '@/components/ui/badge': widgets('Badge'),
        '@/components/ui/popover': widgets('Popover PopoverContent PopoverTrigger'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        // 导出走流式落盘（lib/log-export），这里只要形状对得上即可，
        // 真逻辑由 tests/log-export.test.cjs 单独锁。
        '@/lib/log-export': { saveStreamToFile: async () => 0, formatBytes: () => '0 B' },
        // 日志页自动刷新的纯逻辑（无依赖），直接用真模块；行为由 tests/log-auto-refresh.test.cjs 锁。
        '@/lib/log-auto-refresh': load('src/lib/log-auto-refresh.ts'),
        // Page-owned detail snapshot/live buffer is now shared by Log and
        // AutoRefreshControl. The pure implementation must run, not a fake.
        '@/lib/log-live-buffer': liveBufferModule,
    };
    const item = load('src/components/modules/log/Item.tsx', {
        ...common,
        react: cardHooks.react,
        'motion/react': { motion: {}, AnimatePresence: 'AnimatePresence' },
        '@uiw/react-json-view': {},
        '@uiw/react-json-view/githubDark': {},
        '@uiw/react-json-view/githubLight': {},
        'next-themes': {},
        zustand: { create: (init) => { const state = init(() => {}); return (select) => select(state); } },
        '@/api/endpoints/log': { getRelayLogSeverity: () => 'success' },
        './humanize': load('src/components/modules/log/humanize.ts'),
        '@/lib/model-icons': { getModelIcon: () => ({ Avatar: 'Avatar', color: 'grey' }) },
        '@/lib/model-aliases': { marketModelName: (name) => name },
        '@/components/common/CopyButton': widgets('CopyIconButton'),
        // 图片占位符卡片有自己的测试（log-image.test.cjs）；这里只要形状对得上。
        './LogImagePlaceholder': { LogImagePlaceholderText: 'LogImagePlaceholderText', renderLogImageJsonString: () => undefined },
        '@/components/common/SafeText': widgets('ErrorSafeText MonoSafeText SafeText'),
        '@/components/ui/morphing-dialog': widgets('MorphingDialog MorphingDialogTrigger MorphingDialogContainer MorphingDialogContent MorphingDialogClose MorphingDialogTitle MorphingDialogDescription'),
    });
    lastItemModule = item;
    const { Log } = load('src/components/modules/log/index.tsx', {
        ...common,
        react: pageHooks.react,
        './Item': item,
        '@/api/endpoints/log': {
            useLogs: () => ({ logs: [log] }),
            useLogSeverityCounts: () => ({ data: { total: 1 } }),
            useLogModelFacets: () => ({ items: [], total: 0, hasMore: false, source: 'db', queryMatched: true, providerKeyword: undefined, scopeSignature: '', isFetching: false, isError: false, isPlaceholderData: false }),
            matchProviderKeyword: () => undefined,
            modelFacetSearchKeywords: () => '',
            useExportLogs: () => ({}),
            useRequestStateStream: () => ({ states: [] }),
        },
        '@/components/ui/select': {
            ...widgets('Select SelectContent SelectItem SelectTrigger SelectValue'),
            SELECT_ALL_SENTINEL: '__all__',
            toSelectValue: (value) => value || '__all__',
            fromSelectValue: (value) => (value === '__all__' ? '' : value),
        },
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [] }) },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/api/endpoints/model': { useModelList: () => ({ data: [] }) },
        '@/api/endpoints/intervention': {},
        '@/api/endpoints/setting': { useSettingList: () => ({}), useSetSetting: () => ({}), SettingKey: {} },
        '@/components/common/VirtualizedGrid': widgets('VirtualizedGrid'),
        '@/components/common/PageWrapper': widgets('PageWrapper'),
        '@/components/ui/calendar': widgets('Calendar'),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/switch': widgets('Switch'),
        // 图片/视频任务位于日志页的任务标签：此测试只渲染请求日志，
        // 因而合并任务面板仅需可解析的子依赖。
        '@/api/endpoints/media-task': { useMediaTaskList: () => ({ data: { items: [], total: 0, page: 1, page_size: 20 }, isLoading: false, isFetching: false, isError: false, refetch: () => {} }) },
        '@/components/ui/progress': widgets('Progress'),
        '@/components/common/CopyButton': widgets('CopyIconButton'),
        '@/components/common/Toast': { toast: {} },
        '@/components/animate-ui/components/animate/tooltip': widgets('TooltipProvider'),
    });
    let previousProps;
    let auditSlot;
    let renders = 0;
    return {
        render(result) {
            queryResult = result;
            pageHooks.begin();
            const grid = findElement(Log(), (node) => node.type === 'VirtualizedGrid');
            assert.ok(grid, 'actual Log must pass cards through its grid');
            const props = grid.props.renderItem(log).props;
            if (!previousProps || !item.LogCard.compare(previousProps, props)) {
                cardHooks.begin();
                const card = item.LogCard.type(props);
                auditSlot = findElement(card, (node) => Object.hasOwn(node.props ?? {}, 'auditSlot')).props.auditSlot;
                renders++;
            }
            previousProps = props;
            return { label: text(auditSlot), renders, props };
        },
        // 直接渲染单个 LogCard 并取「模型检测」槽位：回归本行审计字段（手动/历史自动来源）。
        renderAudit(logRow) {
            cardHooks.begin();
            const card = item.LogCard.type({ log: logRow });
            const header = findElement(card, (node) => Object.hasOwn(node.props ?? {}, 'auditSlot'));
            assert.ok(header, 'card variant header must expose the audit slot');
            return header.props.auditSlot;
        },
    };
}

test('saved snapshot polling updates unchanged log cards: empty, new, changed, failed, removed', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval', 'Date'], now: 1000 });
    focusManager.setFocused(true);
    const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity }, mutations: { gcTime: Infinity } } });
    let saved = snapshot();
    let failure = false;
    const requests = [];
    const api = endpoint(client, {
        async get(url) { requests.push(url); if (failure) throw new Error('snapshot unavailable'); return structuredClone(saved); },
        async post() { assert.fail('snapshot refresh must never run an upstream audit'); },
    });
    const observer = new QueryObserver(client, api.useScheduledAudit());
    const ui = logComponents();
    let displayed;
    const unsubscribe = observer.subscribe((result) => { displayed = ui.render(result); });
    t.after(() => { unsubscribe(); client.clear(); focusManager.setFocused(undefined); });
    await setImmediate();
    assert.equal(displayed.label, '');
    assert.equal(requests.length, 1);

    const tick = async () => { t.mock.timers.tick(5000); await setImmediate(); };
    // 快照本身不再给「本行没有审计字段」的日志贴主动徽标（不拿整个渠道的表现冒充这一条被检测过）。
    saved = snapshot([clean]);
    await tick();
    assert.equal(displayed.label, '', 'a clean snapshot must not paint a badge on a row without its own audit fields');
    assert.strictEqual(displayed.props.log, log, 'id/time and the whole log remain unchanged');
    const stableRenders = displayed.renders;
    await tick();
    assert.equal(displayed.renders, stableRenders, 'identical log props preserve the card render');

    // 快照内容变化（新增/高危/unknown/skipped/移除）都不改变本行徽标。
    for (const next of [
        snapshot([suspicious, clean]),
        snapshot([{ ...clean, verdict: 'unknown', error_count: 1 }, clean]),
        snapshot([{ ...clean, skipped: true }, clean]),
        snapshot([clean]),
        snapshot(),
    ]) {
        saved = next;
        await tick();
        assert.equal(displayed.label, '', 'snapshot state never paints a per-row detect badge');
    }

    const lastData = observer.getCurrentResult().data;
    failure = true;
    await tick();
    assert.equal(observer.getCurrentResult().isError, true);
    assert.strictEqual(observer.getCurrentResult().data, lastData, 'failure does not synthesize new data');
    assert.equal(displayed.label, '', 'failed refresh never paints a row badge');
    failure = false;
    await tick();
    assert.equal(displayed.label, '', 'recovered snapshot still paints no row badge');
    assert.ok(requests.every((url) => url === '/api/v1/model-audit/scheduled'));

    focusManager.setFocused(false);
    const beforeHidden = requests.length;
    await tick();
    assert.equal(requests.length, beforeHidden, 'hidden page does not poll');
    focusManager.setFocused(true);
    await tick();
    assert.equal(requests.length, beforeHidden + 1, 'visible page resumes polling');
    unsubscribe();
    // react-query 的通知走 setTimeout(0) 调度（notifyManager defaultScheduler），
    // 卸载前已排队的零时回调属于「卸载前排期的工作收尾」，不是卸载后的轮询。
    // 先放干这些回调再记基线——否则基线记数点对 fake-timer 对齐敏感，
    // 在不同 node/机器上同一回调落进卸载前后的 tick 不定，断言会脆（曾见 12/11）。
    t.mock.timers.tick(1);
    await setImmediate();
    const beforeUnmount = requests.length;
    await tick();
    assert.equal(requests.length, beforeUnmount, 'unmounted query does not poll');
});

test('row audit badge reads only its own fields; source separates manual and historical auto', () => {
    const ui = logComponents();
    const rowLog = (overrides = {}) => ({ ...log, ...overrides });

    // 本行无审计字段 -> 无徽标（快照不冒充本行，见上一测试）。
    assert.equal(text(ui.renderAudit(rowLog())), '', 'no own audit fields -> no badge');

    // 未知家族/证据不足仍是「证据不足」，不被升级成风险；来源标明手动。
    const unknown = text(ui.renderAudit(rowLog({ model_audit_verdict: 'unknown', model_audit_trigger: 'manual' })));
    assert.match(unknown, /auditInsufficient/);
    assert.match(unknown, /auditSourceManual/, 'manual source labelled');

    // 历史自动来源与手动不同，不冒充手动。
    const auto = text(ui.renderAudit(rowLog({ model_audit_verdict: 'high', model_audit_trigger: 'schedule' })));
    assert.match(auto, /auditSourceSchedule/);
    assert.doesNotMatch(auto, /auditSourceManual/);

    // 旧口径 echo_mismatch 也归历史自动；未知/空来源标「历史来源未记录」。
    assert.match(text(ui.renderAudit(rowLog({ model_audit_verdict: 'low', model_audit_trigger: 'echo_mismatch' }))), /auditSourceSchedule/);
    assert.match(text(ui.renderAudit(rowLog({ model_audit_verdict: 'none', model_audit_trigger: '' }))), /auditSourceUnknown/);
});

test('disabled admin query never fetches; initial failure cannot create clean evidence', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval', 'Date'], now: 1000 });
    const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity }, mutations: { gcTime: Infinity } } });
    let requests = 0;
    const api = endpoint(client, { async get() { requests++; throw new Error('unavailable'); } });
    const observer = new QueryObserver(client, api.useScheduledAudit(false));
    const unsubscribe = observer.subscribe(() => {});
    t.after(() => { unsubscribe(); client.clear(); });
    t.mock.timers.tick(30000);
    await setImmediate();
    assert.equal(requests, 0);
    observer.setOptions(api.useScheduledAudit(true));
    await setImmediate();
    const result = observer.getCurrentResult();
    assert.equal(result.isError, true);
    assert.equal(result.data, undefined);
    assert.equal(logComponents().render(result).label, '');
});

test('manual success invalidates related queries, failure does not, and neither fabricates a snapshot', async (t) => {
    const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity }, mutations: { gcTime: Infinity } } });
    const scheduledKey = ['model-audit', 'scheduled'];
    const anomaliesKey = ['model-audit', 'log-anomalies'];
    let fail = true;
    const requests = [];
    const api = endpoint(client, {
        async get(url) { requests.push(['GET', url]); return snapshot(); },
        async post(url) { requests.push(['POST', url]); if (fail) throw new Error('audit failed'); return { report: { verdict: 'none' } }; },
    });
    client.setQueryData(scheduledKey, snapshot());
    client.setQueryData(anomaliesKey, { findings: [] });
    client.setQueryData(['unrelated'], 'keep');
    const observer = new QueryObserver(client, api.useScheduledAudit());
    const unsubscribe = observer.subscribe(() => {});
    t.after(() => { unsubscribe(); client.clear(); });
    const mutation = new MutationObserver(client, api.useRunModelAudit());
    const input = { channel_id: 7, model: 'test-model' };
    await assert.rejects(mutation.mutate(input), /audit failed/);
    assert.equal(client.getQueryState(scheduledKey).isInvalidated, false);
    assert.equal(client.getQueryState(anomaliesKey).isInvalidated, false);
    assert.equal(requests.filter(([method]) => method === 'GET').length, 0);

    fail = false;
    await mutation.mutate(input);
    assert.equal(requests.filter(([method]) => method === 'GET').length, 1, 'active saved query refetches immediately');
    assert.equal(client.getQueryState(anomaliesKey).isInvalidated, true, 'inactive related query becomes stale');
    assert.equal(client.getQueryState(['unrelated']).isInvalidated, false);
    assert.deepEqual(client.getQueryData(scheduledKey).results, [], 'manual report is not a scheduled snapshot');
    assert.equal(requests.filter(([method]) => method === 'POST').length, 2, 'only explicit mutations run audits');
});

test('run input strips the local AbortSignal from the body and forwards it as request options', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity }, mutations: { gcTime: Infinity } } });
    let captured;
    const api = endpoint(client, {
        async get() { return {}; },
        async post(url, data, params, options) { captured = { url, data, params, options }; return { report: { verdict: 'none' } }; },
    });
    const controller = new AbortController();
    await api.useRunModelAudit().mutationFn({ channel_id: 7, model: 'test-model', probes: ['liveness'], log_id: 42, signal: controller.signal });
    assert.equal(captured.url, '/api/v1/model-audit/run');
    assert.equal('signal' in captured.data, false, 'signal is not part of the network body');
    assert.equal(captured.data.log_id, 42, 'real payload fields survive');
    assert.equal(captured.options.signal, controller.signal, 'signal forwarded as request options');
});

test('apiClient forwards an optional AbortSignal to fetch without changing defaults', async () => {
    const { apiClient } = load('src/api/client.ts', { './types': { HttpStatus: { UNAUTHORIZED: 401 } } });
    const calls = [];
    const originalFetch = global.fetch;
    global.fetch = async (url, init) => {
        calls.push({ url, init });
        return { ok: true, headers: { get: () => 'application/json' }, json: async () => ({ data: { ok: true } }), text: async () => '' };
    };
    try {
        const controller = new AbortController();
        await apiClient.post('/x', { a: 1 }, undefined, { signal: controller.signal });
        assert.equal(calls.length, 1);
        assert.equal(calls[0].init.signal, controller.signal, 'signal reaches fetch');
        assert.equal(calls[0].init.method, 'POST');
        assert.equal(calls[0].init.body, JSON.stringify({ a: 1 }));

        // 不传 signal 时保持默认：signal 为 undefined，不改变任何现有请求行为。
        await apiClient.get('/y');
        assert.equal(calls[1].init.signal, undefined, 'no signal by default');
    } finally {
        global.fetch = originalFetch;
    }
});

// 组件级模拟：直接调用真实 ModelAudit 组件函数，用可重渲染的 hooks 观察状态转换。
// 不新增框架/DOM：只在现有 element-tree 基础上驱动按钮/选项。

// 检测页现在是队列式：先把模型加入队列，再点「开始检测队列」才会真正发请求。
// 旧流程是单选模型直接「开始检查」——入队这一步是新增的、也是防重复计费的关键，
// 所以测试必须走真实路径，不能绕过它直接调发送。
function enqueueAndStart(tree, page) {
    // 1) 若模型还没进队列，先点「加入队列」。点击只改 React 状态，必须重新 render
    //    才能看到队列渲染出来 —— 假 hooks 不重建树，和真实 React 的时序不同。
    //    2026-10-20 起：前端队列已并入后端真队列，不再有"加入队列"这一步。
    //    现在点一次「后台检测」= 一次 enqueue POST，所以这里只找那一个按钮。
    const startBtn = findElement(tree, (n) => (n.type === 'Button' || n.type === 'button') && text(n).includes('开始检测'));
    if (!startBtn) throw new Error('start button not found');
    startBtn.props.onClick();
    return tree;
}

function auditPage() {
    const memo = [];
    const refs = [];
    const states = [];
    const effects = [];
    let m = 0, r = 0, s = 0, e = 0;
    const hooksState = {
        begin() { m = 0; r = 0; s = 0; e = 0; },
        react: {
            ...React,
            useMemo(fn, deps) {
                const i = m++;
                const d = deps ?? [];
                if (!memo[i] || !deps || d.some((v, j) => !Object.is(v, memo[i].deps[j]))) memo[i] = { deps: d, value: fn() };
                return memo[i].value;
            },
            useState(initial) {
                const i = s++;
                if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial;
                const set = (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; };
                return [states[i], set];
            },
            useRef(initial) { const i = r++; if (!refs[i]) refs[i] = { current: initial }; return refs[i]; },
            useCallback(fn) { return fn; },
            useEffect(fn) { effects[e++] = fn; },
        },
    };
    const calls = [];
    const enqueued = [];
    const queueView = { onOpenReport: undefined };
    // hlwy 相关替身：默认「开关关着、没有目录、没有计划」，测试可按需覆盖。
    const hlwy = {
        settings: [],
        baselines: [],
        plan: { data: undefined, error: undefined, isLoading: false },
    };
    let channelData = [];
    let mutateImpl = () => new Promise(() => {});
    const mutation = { mutateAsync(vars) { calls.push(vars); return mutateImpl(vars); } };
    const toast = { warning() {}, info() {}, success() {}, error(...a) { toast.errors.push(a); }, errors: [] };
    const { ModelAudit } = load('src/components/modules/model-audit/index.tsx', {
        react: hooksState.react,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/channel': { ChannelType: { Chat: 0, Anthropic: 2 }, useChannelList: () => ({ data: channelData, isLoading: false }) },
        '@/api/endpoints/model-audit': {
            // 主动检测只剩三项；退役项已从入口移除，页面也不再 import 那两个旧常量。
            AUDIT_PROBE_IDS: ['liveness', 'token_delta', 'fingerprint'],
            useLogAnomalies: () => ({ data: undefined }),
            useRunModelAudit: () => mutation,
            // 后台队列入口。这些测试关心的是"点一下会不会多打上游"，
            // 所以给一个可观测的替身：调用被记进 enqueued 数组，不真的发请求。
            useEnqueueAudit: () => ({
                isPending: false,
                mutateAsync: (vars) => { enqueued.push(vars); return Promise.resolve({ job_id: 1 }); },
            }),
            useAuditPlan: () => ({
                data: {
                    protocol: 'openai-chat',
                    model: 'grok-4.7',
                    // 连通 1 次 + 用量差分 2 次 + 指纹 3 次：快速 3 次、全面 6 次。
                    probes: [
                        { id: 'liveness', requests: 1, applicable: true },
                        { id: 'token_delta', requests: 2, applicable: true },
                        { id: 'fingerprint', requests: 3, applicable: true },
                    ],
                    quick: { ids: ['liveness', 'token_delta'], requests: 3 },
                    full: { ids: ['liveness', 'token_delta', 'fingerprint'], requests: 6 },
                },
            }),
            // 多选模型时每个模型一份计划；这里每个模型都给同一份（够页面挂载与估数）。
            useAuditPlans: (channelId, models) => models.map(() => ({
                data: {
                    protocol: 'openai-chat',
                    model: 'grok-4.7',
                    probes: [
                        { id: 'liveness', requests: 1, applicable: true },
                        { id: 'token_delta', requests: 2, applicable: true },
                        { id: 'fingerprint', requests: 3, applicable: true },
                    ],
                    quick: { ids: ['liveness', 'token_delta'], requests: 3 },
                    full: { ids: ['liveness', 'token_delta', 'fingerprint'], requests: 6 },
                },
            })),
            useAuditBudget: () => ({ data: undefined }),
            useAuditJobs: () => ({ data: [] }),
            useCreativeRounds: () => ({ data: [] }),
            useScheduledAudit: () => ({ data: undefined }),
            // hlwy 基准对照的入口。这个文件测的是"页面会不会多打上游"，
            // 所以每个 hook 都给一个不发请求的替身：计划给 null（等于还没读到），
            // 目录给空，提交入口记下调用但不真的入队。
            useHlwyBaselines: () => ({ data: { baselines: hlwy.baselines }, isLoading: false }),
            useDriftPlan: () => ({ data: undefined, error: null, isFetching: false }),
            useEnqueueDriftCheck: () => ({ isPending: false, mutateAsync: async () => { throw Error('unexpected drift enqueue'); } }),
            useHlwyPlan: () => hlwy.plan,
            useEnqueueHlwyCompare: () => ({
                isPending: false,
                mutateAsync: (vars) => { enqueued.push(vars); return Promise.resolve({ job_id: 2 }); },
            }),
            useRecompareHlwy: () => ({ isPending: false, mutate: () => {} }),
            useSaveHlwyBaselineFromResult: () => ({ isPending: false, mutate: () => {} }),
        },
        '@/components/common/PageWrapper': widgets('PageWrapper'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/ui/switch': widgets('Switch'),
        // 检测页顶部的「被动检测」开关卡读设置项；存根只为让页面能挂载，
        // 开关行为本身由 setting-save.test.cjs 覆盖。
        '@/api/endpoints/setting': {
            useSettingList: () => ({ data: hlwy.settings }),
            useSetSetting: () => ({ mutate: () => {}, isPending: false }),
            SettingKey: {
                LogPassiveProbeEnabled: 'log_passive_probe_enabled',
                ModelAuditFingerprintRandomPrompts: 'model_audit_fingerprint_random_prompts',
            },
        },
        '@/components/common/Toast': { toast },
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
        // 要点行/渠道来源卡用真实模块：替身恒空会绕过页面真正的渲染路径
        //（旧报告里退役 kind 必须真的被过滤、指纹要点必须真的显示出来）。
        '@/lib/audit-highlights': load('src/lib/audit-highlights.ts'),
        // 提交开关的读数工具：真逻辑由 audit-budget.test.cjs 覆盖，这里只要页面能挂载。
        '@/lib/audit-budget': {
            settingBool: (value, fallback) => (value === 'true' ? true : value === 'false' ? false : fallback),
        },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (channel) => channel.selected_models ?? [] },
        '@/lib/channel-test': { sanitizeChannelTestError: (value) => value },
        // 队列页自身的渲染在这里不测（有独立的 model-audit-queue.test.cjs）。
        // 但它现在是报告的唯一来源：用户在队列里点开某条结果，报告才回到本页，
        // 所以给一个能触发回调的存根，测试才能走完整的"回看"路径。
        // 指纹卡自身的展示由 fingerprint-summary.test.cjs 覆盖读数；这里只要页面能挂载。
        './FingerprintCard': { FingerprintCard: () => null },
        // 渠道来源卡自身的渲染由 audit-highlights.test.cjs 覆盖源码契约。
        './ProvenanceCard': { ProvenanceCard: () => null },
        // hlwy 对照的选择区与对照报告卡：各自有独立测试文件（hlwy-mode / hlwy-card），
        // 这里只需要页面能挂载。
        './DriftModePanel': widgets('DriftModePanel'),
        './DriftReportCard': widgets('DriftReportCard'),
        './HlwyModePanel': { HlwyModePanel: () => null },
        './BaselineComparisonCard': { BaselineComparisonCard: () => null },
        // 后台检测面板（第三期）自身读设置项、自己保存：渲染与键名由
        // tests/audit-budget.test.cjs 锁，这里只要页面能挂载（照 ProvenanceCard 的补法）。
        './BackgroundAuditPanel': { BackgroundAuditPanel: () => null },
        // 「任务」页（进行中卡片 + 记录）自己的渲染由 model-audit-queue.test.cjs 覆盖；
        // 它现在是报告的唯一来源：用户在记录里点开某条结果，报告才回到「检测」页，
        // 所以给一个能触发回调的存根，测试才能走完整的「回看」路径。
        './TasksView': {
            TasksView: ({ onOpenReport } = {}) => {
                queueView.onOpenReport = onOpenReport;
                return null;
            },
        },
        './PelicanTest': { PelicanTest: () => null },
        './MultiPicker': { MultiPicker: () => null },
    });
    return {
        calls,
        enqueued,
        queueView,
        toast,
        setChannels(next) { channelData = next; },
        setMutate(fn) { mutateImpl = fn; },
        setHlwy(next) { Object.assign(hlwy, next); },
        render() { hooksState.begin(); return ModelAudit(); },
        mount() {
            const cleanups = [];
            for (const fn of effects) { const c = fn(); if (typeof c === 'function') cleanups.push(c); }
            return () => cleanups.forEach((c) => c());
        },
    };
}

const grokChannel = [{ raw: { id: 7, name: 'c', enabled: true, type: 2, selected_models: ['grok-4.7'] } }];

// 挂载/改选项发 0 次；点一次=1 次 POST；pending 期间重复点也不再加。
test('active audit page: mount and option changes never call upstream; one click = one enqueue', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    let tree = page.render();
    const cleanup = page.mount();
    assert.equal(page.calls.length, 0, 'mount issues no audit call');
    assert.equal(page.enqueued.length, 0, 'mount issues no enqueue call');

    // 改变渠道/计划/探针勾选：均只改本地状态，不发请求、不入队。
    findElement(tree, (n) => n.type === 'SearchableSelect' && typeof n.props?.onValueChange === 'function').props.onValueChange('7');
    findElement(tree, (n) => n.type === 'button' && text(n).includes('快速')).props.onClick();
    tree = page.render();
    // 自定义默认收起；展开后再勾选项。
    findElement(tree, (n) => n.type === 'button' && text(n).includes('自定义')).props.onClick();
    tree = page.render();
    findElement(tree, (n) => n.type === 'input' && n.props?.type === 'checkbox').props.onChange({ target: { checked: true } });
    assert.equal(page.calls.length, 0, 'option changes never call upstream');
    assert.equal(page.enqueued.length, 0, 'option changes never enqueue');

    // 点一次「后台检测」= 一次入队提交，而不是一次同步 /run。
    //
    // 这条守的是花钱边界：检测每个探针都是真实计费请求，点一次只能产生一次提交。
    // 以前守的是"一次 POST /run"，现在守"一次 POST /enqueue"，被保护的东西没变。
    tree = page.render();
    enqueueAndStart(tree, page);
    assert.equal(page.enqueued.length, 1, 'one click = one enqueue');
    assert.equal(page.calls.length, 0, 'the sync /run path is no longer used by the page');
    assert.equal(page.enqueued[0].channel_id, 7);
    // 全面档的完整探针表（不是子集）：三项都是主动检测里还活着的。
    assert.deepEqual(page.enqueued[0].probes, ['liveness', 'token_delta', 'fingerprint']);
    assert.ok(Array.isArray(page.enqueued[0].models) && page.enqueued[0].models.length === 1, 'submits exactly the selected model');

    cleanup();
});

test('filtering out the selected audit channel requires an explicit new target', () => {
    const page = auditPage();
    page.setChannels([...grokChannel, { raw: { id: 8, name: 'off', enabled: false, type: 2, selected_models: ['other'] } }]);
    const filter = (tree, label) => findElement(tree, n => n.type === 'button' && text(n).includes(label)).props.onClick();
    const picker = tree => findElement(tree, n => n.type === 'SearchableSelect' && n.props.placeholder === '选择渠道');
    filter(page.render(), '未启用');
    const hidden = page.render();
    page.mount();
    assert.equal(picker(hidden).props.value, '');
    assert.equal(findElement(hidden, n => n.type === 'Button' && text(n).includes('开始检测')).props.disabled, true);
    enqueueAndStart(hidden, page);
    assert.equal(page.enqueued.length, 0);
    filter(hidden, '全部');
    assert.equal(picker(page.render()).props.value, '');
    picker(page.render()).props.onValueChange('8');
    enqueueAndStart(page.render(), page);
    assert.equal(page.enqueued[0].channel_id, 8);
});

// signature 探针退役后，Claude 与非 Claude 不再有任何探针差异：
// 一次入队就带同一套三项，不会再因为家族被拆单或多花一次签名请求。
test('Claude and non-Claude models submit the same three probes', () => {
    for (const model of ['claude-opus-4-8', 'grok-4.7', 'claudex-fake']) {
        const page = auditPage();
        page.setChannels([{ raw: { id: 1, name: 'c', enabled: true, type: 2, selected_models: [model] } }]);
        let tree = page.render();
        findElement(tree, (n) => n.type === 'button' && text(n).includes('全面')).props.onClick();
        tree = page.render();
        enqueueAndStart(tree, page);
        assert.deepEqual(page.enqueued[0]?.probes, ['liveness', 'token_delta', 'fingerprint'], model);
    }
});
// 取消：现在取消的是后端任务，不是浏览器里那个 HTTP 连接。
//
// 为什么必须这样：检测的每一次探针都是真实计费请求。以前 abort 掉 fetch 只断开
// 当前这一个连接，后台队列该跑还是跑、该花钱还是花钱。要让"取消"名副其实，
// 只能打后端的 cancel 接口。所以这条测试断言的对象从 AbortSignal 换成了入队 + 取消目标。
test('cancel is delegated to the backend job, not to a browser abort', async () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const tree = page.render();
    const cleanup = page.mount();

    enqueueAndStart(tree, page);
    assert.equal(page.enqueued.length, 1, 'submitting is one enqueue');
    assert.equal(page.calls.length, 0, 'no synchronous /run is issued any more');

    // 检测页本身不再持有"正在跑"的状态，因此也不再显示一个假的取消按钮；
    // 取消统一在队列页对具体任务操作（那条链路由 model-audit-queue.test.cjs 覆盖）。
    const localCancel = findElement(page.render(), (n) => n.type === 'Button' && text(n).includes('cancelCheck'));
    assert.equal(localCancel, undefined, 'the page no longer fakes a cancel it cannot honour');

    cleanup();
});

// 卸载：关掉页面不该中断后台检测。
//
// 这正好是旧行为反过来的一条。以前卸载会 abort 请求，看起来"干净"，实际是把
// 用户已经付过钱的检测半路掐死。现在活儿已经在后端队列里，关页面只是关掉观察窗口。
test('unmounting the page leaves the background job alone', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const tree = page.render();
    const cleanup = page.mount();

    enqueueAndStart(tree, page);
    assert.equal(page.enqueued.length, 1, 'the job was submitted');

    cleanup(); // 模拟离开页面
    assert.equal(page.calls.length, 0, 'no request was aborted because none was in flight');
    assert.equal(page.enqueued.length, 1, 'the submission is not withdrawn by leaving');
});


// 这个测试框架刻意不展开函数组件（只做元素树比对），所以队列存根不会自己执行。
// 想验证"从队列点开历史报告"这条路径，就得手动把它跑一次，拿它注册的回调。
function mountQueueStub(tree, page) {
    const node = findElement(tree, (n) => typeof n.type === 'function' && n.type.name === 'TasksView');
    assert.ok(node, 'tasks stub is present in the tree');
    node.type(node.props);
    assert.equal(typeof page.queueView.onOpenReport, 'function', 'queue page exposes the report callback');
}

const minimalReport = () => ({
    channel_id: 7,
    channel_name: 'c',
    upstream_model: 'grok-4.7',
    endpoint: '/v1/messages',
    duration_ms: 12,
    report: {
        requested_model: 'grok-4.7',
        score: 0,
        verdict: 'none',
        findings: [],
        // 证据不足的样例要挑还活着的探针：退役项在读取时就被过滤掉，行会没。
        results: [{ probe_id: 'token_delta', ok: true, data: { insufficient_evidence: true, reason: 'no_calibrated_profile' } }],
        errors: [],
        disclaimer: 'x',
    },
});
// 证据不足要显示 reason，且 headline 不得谎称「未见需要复核项」。
//
// 报告现在从队列结果回看进来（openStoredReport 解析后端存的 JSON），
// 所以这条测试走真实入口：切到队列、模拟点开某条已完成结果。
test('insufficient-evidence rows show their reason and headline no longer claims a clean result', async () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    let tree = page.render();
    const cleanup = page.mount();

    // 切到「检测记录」，让队列页渲染出来并拿到 onOpenReport 回调。
    findElement(tree, (n) => n.type === 'button' && /^\s*任务/.test(text(n))).props.onClick();
    tree = page.render();
    mountQueueStub(tree, page);

    const view = minimalReport().report;
    page.queueView.onOpenReport({
        id: 1, job_id: 1, log_id: 0, channel_id: 7, channel_name: 'c',
        model: 'grok-4.7', upstream_model: '', status: 'done',
        verdict: 'none', score: 0, finding_n: 0,
        report: JSON.stringify(view), error_msg: '', duration_ms: 12,
        created_at: new Date().toISOString(),
    });
    tree = page.render();
    // 点开报告后要切回详情视图才会渲染它（mode 决定渲染哪一侧）。
    findElement(tree, (n) => n.type === 'button' && /^\s*检测\s*$/.test(text(n))).props.onClick();
    tree = page.render();

    const body = text(tree);
    assert.ok(body.includes('statusInsufficient'), 'row shows insufficient status');
    // 原因码翻成人话：已知的 no_calibrated_profile 不再把裸码甩给用户；
    // 认不出的码仍按裸码露出（走默认回落，见下一个测试）。
    assert.ok(body.includes('没有可比的标定样本'), 'reason shown in human words');
    assert.equal(body.includes('no_calibrated_profile'), false, 'known reason code is not dumped raw');
    assert.ok(body.includes('headlineInsufficientTitle'), 'headline reports insufficient evidence');
    assert.equal(body.includes('未见需要复核的项'), false, 'headline must not claim a clean result');
    cleanup();
});

// 下一轮开始即清空旧报告；否则用户会把上一轮的报告当成这一轮的导出。
test('starting a new run clears the previous report so it cannot be exported as the new one', async () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    let tree = page.render();
    const cleanup = page.mount();

    // 先从队列回看一份历史报告：此时详情面板是「有报告」状态。
    findElement(tree, (n) => n.type === 'button' && /^\s*任务/.test(text(n))).props.onClick();
    tree = page.render();
    mountQueueStub(tree, page);
    page.queueView.onOpenReport({
        id: 1, job_id: 1, log_id: 0, channel_id: 7, channel_name: 'c',
        model: 'grok-4.7', upstream_model: '', status: 'done',
        verdict: 'none', score: 0, finding_n: 0,
        report: JSON.stringify(minimalReport().report), error_msg: '', duration_ms: 12,
        created_at: new Date().toISOString(),
    });
    tree = page.render();
    // openStoredReport 会切到报告页（single），队列组件已卸载。
    findElement(tree, (n) => n.type === 'button' && /^\s*检测\s*$/.test(text(n))).props.onClick();
    tree = page.render();
    assert.ok(findElement(tree, (n) => text(n).includes('导出 JSON')), 'export visible while a report is open');

    // 回到「发起检测」并提交新一轮：旧报告必须立刻消失。
    findElement(tree, (n) => n.type === 'button' && /^\s*检测\s*$/.test(text(n))).props.onClick();
    tree = page.render();
    enqueueAndStart(tree, page);
    // 提交是异步的：清报告发生在 await 之后，必须让微任务跑完再看。
    await new Promise((r) => setTimeout(r, 0));
    tree = page.render();
    assert.equal(text(tree).includes('本次报告'), false, 'old report is cleared as soon as a new run starts');
    assert.equal(findElement(tree, (n) => text(n).includes('导出 JSON')), undefined, 'no stale export button after starting a new run');
});

test('LogCard comparator: unchanged polled log is skipped; open, navigation and audit changes redraw', () => {
    const { LogCard, logCardPropsEqual } = logComponentsItem();
    assert.strictEqual(LogCard.compare, logCardPropsEqual, 'LogCard must keep its explicit comparator');
    const onOpen = () => {};
    const onNav = () => {};
    const base = { log, detailOpen: false, onDetailOpenChange: onOpen, onNavigate: onNav, canNavigatePrev: false, canNavigateNext: false };
    assert.equal(logCardPropsEqual(base, { ...base, log: { ...log } }), true, 'a fresh but identical polled log object must not redraw');
    for (const [label, next] of [
        ['detailOpen', { ...base, detailOpen: true }],
        ['onDetailOpenChange', { ...base, onDetailOpenChange: () => {} }],
        ['onNavigate', { ...base, onNavigate: () => {} }],
        ['canNavigatePrev', { ...base, canNavigatePrev: true }],
        ['canNavigateNext', { ...base, canNavigateNext: true }],
        ['model_audit_verdict', { ...base, log: { ...log, model_audit_verdict: 'high' } }],
        ['model_audit_trigger', { ...base, log: { ...log, model_audit_trigger: 'echo_mismatch' } }],
        ['model_audit_score', { ...base, log: { ...log, model_audit_score: 90 } }],
        ['model_audit_finding_n', { ...base, log: { ...log, model_audit_finding_n: 2 } }],
        ['passive_summary', { ...base, log: { ...log, passive_summary: '{}' } }],
        ['log.id', { ...base, log: { ...log, id: 43 } }],
        ['log.time', { ...base, log: { ...log, time: 101 } }],
    ]) {
        assert.equal(logCardPropsEqual(base, next), false, `${label} change must redraw`);
    }
});

// 输出不完整可能在后端补算/回写之后才出现：比较器必须按取值比，否则中性徽标永远不出现。
test('LogCard comparator: output-incomplete appearing (or vanishing) still redraws the row', () => {
    const { logCardPropsEqual } = logComponentsItem();
    const base = { log, detailOpen: false, onDetailOpenChange: () => {}, onNavigate: () => {}, canNavigatePrev: false, canNavigateNext: false };
    assert.equal(logCardPropsEqual(base, { ...base, log: { ...log, output_incomplete: true } }), false, 'top-level boolean appearing must redraw');

    const attempts = [{ status: 'success', channel_name: 'c', model_name: 'm', attempt_num: 1, duration: 1 }];
    const withoutReason = { ...base, log: { ...log, attempts } };
    const withReason = { ...base, log: { ...log, attempts: [{ ...attempts[0], output_incomplete_reason: 'upstream_missing_terminal' }] } };
    assert.equal(logCardPropsEqual(withoutReason, withReason), false, 'fallback marker appearing must redraw');
    assert.equal(logCardPropsEqual(withReason, withoutReason), false, 'and so must it disappearing');
    assert.equal(logCardPropsEqual(withReason, { ...withReason, log: { ...withReason.log } }), true, 'an unchanged row is still skipped');
});

// 三档方案都只从三项里选：默认/切渠道/快速都不会带上退役探针。
test('every preset submits only the three live probes', () => {
    for (const step of ['default', 'channel', 'quick', 'full']) {
        const page = auditPage();
        page.setChannels(grokChannel);
        let tree = page.render();
        const cleanup = page.mount();
        if (step === 'channel') {
            findElement(tree, (n) => n.type === 'SearchableSelect' && typeof n.props?.onValueChange === 'function').props.onValueChange('7');
        }
        if (step === 'quick') {
            findElement(tree, (n) => n.type === 'button' && text(n).includes('快速')).props.onClick();
        }
        if (step === 'full') {
            findElement(tree, (n) => n.type === 'button' && text(n).includes('全面')).props.onClick();
        }
        tree = page.render();
        enqueueAndStart(tree, page);
        const probes = page.enqueued[0]?.probes ?? [];
        assert.ok(probes.includes('liveness'), `${step}: probes are submitted`);
        for (const retired of [
            'identity', 'system_prompt', 'glitch', 'signature',
            'context_canary', 'echo_rewrite', 'tokenizer_id', 'tokenizer_baseline',
        ]) {
            assert.equal(probes.includes(retired), false, `${step}: ${retired} 已退役，不该出现在入队请求里`);
        }
        cleanup();
    }
});

// hlwy 是独立模式：只勾数字习惯时，主动检测一单都不发（也不补连通）。
test('数字习惯 alone enqueues only the comparison job, with no probes field', async () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    page.setHlwy({
        settings: [{ key: 'model_audit_hlwy_enabled', value: 'true' }],
        baselines: [{
            id: 'hlwy:auto@1', label: '内置参照', source_kind: 'builtin_hlwy',
            declared_model: 'grok-4.7', valid_count: 100, payload_sha256: 'x',
        }],
        plan: {
            data: {
                kind: 'hlwy_compare', enabled: true, samples: 100, max_calls: 100,
                timeout_seconds: 60, sample_timeout_seconds: 30, protocol_id: 'hlwy-number355-v1',
                baseline: { id: 'hlwy:auto@1', label: '内置参照', source_kind: 'builtin_hlwy', valid_count: 100, payload_sha256: 'x' },
                conditions_note: '',
            },
            error: undefined,
            isLoading: false,
        },
    });
    let tree = page.render();
    const cleanup = page.mount();
    findElement(tree, (n) => n.type === 'button' && text(n).includes('自定义')).props.onClick();
    tree = page.render();
    // 自定义里默认还勾着「取数指纹」和「一短一长两条对比」：要测「只勾数字习惯」，
    // 得先按行名把这两项取消（不按渲染顺序取第 N 个勾选框，那样一改布局就脆）。
    const uncheckRow = (labelText) => {
        const row = findElement(tree, (n) => n.type === 'label' && text(n).includes(labelText));
        assert.ok(row, `找不到「${labelText}」这一行`);
        const box = findElement(row, (n) => n.type === 'input' && n.props?.type === 'checkbox');
        assert.ok(box, `「${labelText}」行里没有勾选框`);
        box.props.onChange({ target: { checked: false } });
        tree = page.render();
    };
    uncheckRow('取数指纹');
    uncheckRow('一短一长两条对比');
    findElement(tree, (n) => n.type === 'input' && n.props?.['aria-label'] === '数字习惯').props.onChange({ target: { checked: true } });
    tree = page.render();
    enqueueAndStart(tree, page);
    await setImmediate();
    // 这个 harness 把主动检测和 hlwy 两类入队都记在同一个 enqueued 数组里：
    // 只勾数字习惯时必须只有一单，而且是不带 probes 的 hlwy_compare。
    assert.equal(page.enqueued.length, 1, 'one click = one comparison job, no probe job piggybacks');
    const payload = page.enqueued[0];
    assert.equal(payload.kind, 'hlwy_compare');
    assert.equal('probes' in payload, false, 'a comparison is not a probe run');
    assert.deepEqual(Object.keys(payload).sort(), ['channel_id', 'hlwy', 'kind', 'models']);
    cleanup();
});

// 旧报告里的分词器两项已退役：不出行、不计数、没有「分词器」卡，页面结论保持后端原样。
test('retired tokenizer probes in an old report stay hidden and are never counted', async () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    let tree = page.render();
    const cleanup = page.mount();
    findElement(tree, (n) => n.type === 'button' && /^\s*任务/.test(text(n))).props.onClick();
    tree = page.render();
    mountQueueStub(tree, page);
    const data = {
        kind: 'exact', top_class: 'qwen3.5', top_series: 'Qwen3.5 and later', top_lab: 'Alibaba Qwen',
        claim_status: 'inconsistent', usable: true, complete: true, requests: 12, confidence: 0.99,
    };
    const view = {
        requested_model: 'gpt-5.5', score: 0, verdict: 'none', errors: [{ probe: 'tokenizer_id', error: '旧的失败' }], disclaimer: 'x',
        findings: [
            { probe: 'tokenizer_id', severity: 'low', score: 0, title: '上游分词器与声明型号不符（仅供参考）：测得 Qwen3.5', evidence: data },
            { probe: 'echo_rewrite', severity: 'low', score: 0, title: '回复被改写' },
        ],
        results: [
            { probe_id: 'liveness', ok: true, data: {} },
            { probe_id: 'echo_rewrite', ok: true, data: {} },
            { probe_id: 'tokenizer_id', ok: true, data },
            { probe_id: 'tokenizer_baseline', ok: true, data: { recordable: true, counts: { a: 1 } } },
        ],
        // 要点行混入三种退役 kind：退役的隐藏，指纹那条照旧显示。
        highlights: [
            { kind: 'tokenizer', text: '分词器要点（退役）', tone: 'info' },
            { kind: 'system_prompt', text: '系统提示要点（退役）', tone: 'info' },
            { kind: 'signature', text: '签名要点（退役）', tone: 'info' },
            { kind: 'fingerprint', text: '指纹要点仍在', tone: 'ok', percent: 82 },
        ],
    };
    page.queueView.onOpenReport({
        id: 3, job_id: 1, log_id: 0, channel_id: 7, channel_name: 'c', model: 'gpt-5.5', upstream_model: '',
        status: 'done', verdict: 'none', score: 0, finding_n: 1, report: JSON.stringify(view), error_msg: '',
        duration_ms: 12, created_at: new Date().toISOString(),
    });
    tree = page.render();
    findElement(tree, (n) => n.type === 'button' && /^\s*检测\s*$/.test(text(n))).props.onClick();
    tree = page.render();
    const body = text(tree);
    // 退役项的行与状态文字都不再出现（旧逻辑会显示「与声明不符 · 仅供参考」）。
    assert.equal(body.includes('与声明不符'), false, 'the retired tokenizer row is gone');
    assert.equal(body.includes('tokenizer_id'), false, 'no retired probe id leaks into the page');
    assert.equal(body.includes('保存为可信基线'), false, 'the recording card is gone with the probe');
    // 要点行：退役 kind 隐藏，指纹那条照旧显示，百分比只透传后端的值。
    assert.equal(body.includes('分词器要点（退役）'), false);
    assert.equal(body.includes('系统提示要点（退役）'), false);
    assert.equal(body.includes('签名要点（退役）'), false);
    assert.ok(body.includes('指纹要点仍在'), 'fingerprint highlight still renders');
    assert.ok(body.includes('82%'), 'percent comes from the backend, unchanged');
    // 「已完成检查」只数过滤后的结果：只剩 liveness 一条。
    assert.ok(body.includes('已完成检查1'), 'the retired results are not counted');
    // 结论不重算：后端给的是 none，页面照旧说「未见需要复核的项」。
    assert.equal(body.includes('项需要复核'), false, 'headline must not count retired findings as review items');
    assert.ok(body.includes('未见需要复核的项'));
    cleanup();
});

// 旧报告里 results 可能混着 null（历史脏数据）：页面必须照旧渲染，不能白屏。
// 根因：readFingerprint 的 `.find((item) => item.probe_id …)` 碰 null 直接抛，
// 所以指纹卡只能读清洗后的视图（stripRetiredProbes 先丢掉 null/脏元素）。
// 注：这个 harness 不展开函数组件，所以“卡片渲染”只能查元素树里有没有它。
test('a stored report whose results contain null still renders the fingerprint card', async () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    let tree = page.render();
    const cleanup = page.mount();
    findElement(tree, (n) => n.type === 'button' && /^\s*任务/.test(text(n))).props.onClick();
    tree = page.render();
    mountQueueStub(tree, page);
    const dirtyResults = [
        null,
        {
            probe_id: 'fingerprint', ok: true,
            // 后端真实取值：scorable / partial / unscorable / not_model / unknown。
            data: {
                fingerprint_decision: 'scorable',
                fingerprint_prediction_name: 'grok-4.7',
                fingerprint_probability: 0.91,
                fingerprint_candidates: [],
            },
        },
    ];
    const view = {
        requested_model: 'grok-4.7', score: 0, verdict: 'none', errors: [], findings: [], disclaimer: 'x',
        results: dirtyResults,
    };
    page.queueView.onOpenReport({
        id: 4, job_id: 1, log_id: 0, channel_id: 7, channel_name: 'c', model: 'grok-4.7', upstream_model: '',
        status: 'done', verdict: 'none', score: 0, finding_n: 0, report: JSON.stringify(view), error_msg: '',
        duration_ms: 12, created_at: new Date().toISOString(),
    });
    tree = page.render(); // 修前这里就抛（白屏）
    findElement(tree, (n) => n.type === 'button' && /^\s*检测\s*$/.test(text(n))).props.onClick();
    tree = page.render();
    const body = text(tree);
    // 指纹卡真的在树里（harness 不展开子组件，所以查元素），且拿的是清洗后的 declared。
    const card = findElement(tree, (n) => typeof n.type === 'function' && n.type.name === 'FingerprintCard');
    assert.ok(card, 'the fingerprint card is in the tree');
    assert.equal(card.props.declared, 'grok-4.7');
    // 报告面板真的渲染出来了：指纹那一行在、null 元素不计入结果数、结论照旧。
    assert.ok(body.includes('模型指纹'), 'the fingerprint row is still listed');
    assert.ok(body.includes('已完成检查1'), 'the null element is not counted as a result');
    assert.ok(body.includes('未见需要复核的项'));
    // 指纹卡的数据源：未清洗的 results 会让 readFingerprint 抛；清洗后能读出结论。
    const { readFingerprint } = load('src/components/modules/model-audit/fingerprint.ts');
    const v6 = load('src/components/modules/model-audit/v6.ts');
    assert.throws(() => readFingerprint({ results: dirtyResults }), '未经清洗的 results 就是白屏路径');
    assert.equal(readFingerprint(v6.stripRetiredProbes({ ...view })).decision, 'scorable');
    cleanup();
});

/* ------------------------------------------------------------------ *
 * 切片 3：用量差分的命名、原因文案、旧差分样本的中性口径
 * ------------------------------------------------------------------ */

// 报告页只从队列回看进入（openStoredReport 解析后端存的 JSON），所以这三条也走真入口。
function openReport(page, view) {
    let tree = page.render();
    findElement(tree, (n) => n.type === 'button' && /^\s*任务/.test(text(n))).props.onClick();
    tree = page.render();
    mountQueueStub(tree, page);
    page.queueView.onOpenReport({
        id: 11, job_id: 1, log_id: 0, channel_id: 7, channel_name: 'c',
        model: 'grok-4.7', upstream_model: '', status: 'done',
        verdict: 'none', score: 0, finding_n: 0,
        report: JSON.stringify(view), error_msg: '', duration_ms: 12,
        created_at: new Date().toISOString(),
    });
    tree = page.render();
    findElement(tree, (n) => n.type === 'button' && /^\s*检测\s*$/.test(text(n))).props.onClick();
    return page.render();
}

const auditReport = (over = {}) => ({
    verdict: 'none', score: 0, findings: [], errors: [], disclaimer: 'x',
    requested_model: 'grok-4.7',
    ...over,
});

test('用量差分：页面行与短名表用同一个名字', () => {
    assert.equal(load('src/components/modules/model-audit/v6.ts').probeShortLabel('token_delta'), '用量差分');
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        family: 'xai',
        results: [{ probe_id: 'token_delta', ok: true, data: { method: 'differential', calibrated: true, usable: true, delta: 80, expected_delta: 80 } }],
    })));
    assert.ok(body.includes('用量差分'), 'the row uses the shared short name');
    assert.equal(body.includes('用量虚报'), false, 'the old over-reporting name is gone');
    cleanup();
});

test('原因码：认识的翻人话，认不出的原样露出', () => {
    const v6 = load('src/components/modules/model-audit/v6.ts');
    assert.equal(v6.probeReasonLabel('uncalibrated_family'), '模型家族未标定，这项不参与判定');
    assert.equal(v6.probeReasonLabel('no_calibrated_profile'), '没有可比的标定样本');
    assert.equal(v6.probeReasonLabel('brand_new_code'), 'brand_new_code', '未知码原样露出（fallback）');
    assert.equal(v6.probeReasonLabel(undefined), '');
    // 常见证据键/值：认识的翻中文，认不出的原样。
    assert.equal(v6.evidenceKeyLabel('expected_delta'), '标定用量差');
    assert.equal(v6.evidenceKeyLabel('brand_new_key'), 'brand_new_key');
    assert.equal(v6.evidenceValueText('calibrated', true), '是');
    assert.equal(v6.evidenceValueText('reason', 'uncalibrated_family'), '模型家族未标定，这项不参与判定');
    assert.equal(v6.evidenceValueText('delta', 80), '80');

    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        verdict: 'unknown',
        family: 'xai',
        results: [{
            probe_id: 'token_delta', ok: true,
            data: { method: 'differential', calibrated: false, usable: false, not_applicable_reason: 'brand_new_code' },
        }],
    })));
    assert.ok(body.includes('brand_new_code'), 'unknown reason code is shown as-is');
    cleanup();
});

// 旧报告里的差分样本没有 calibrated 键，也没留下 not_applicable 提示：能证明什么
// 全看报告里存下来的家族。非 OpenAI / 没记录 —— 中性，不显绿、不计失败数。
test('旧差分样本在非 OpenAI 家族上显中性，裸 ok=false 不算失败数', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        family: 'xai',
        results: [
            { probe_id: 'token_delta', ok: true, data: { method: 'differential', usable: true, delta: 80, expected_delta: 80 } },
            // 没 error、没 finding 的 ok=false：没拿到结果，不是执行失败。
            { probe_id: 'liveness', ok: false },
        ],
    })));
    assert.equal(body.includes('未见异常'), false, 'neither row may claim a clean pass');
    assert.equal(body.includes('证据不足，部分检查未完成'), false, 'a bare ok=false is not counted as a failure');
    assert.ok(body.includes('statusInsufficient'), 'both rows are neutral insufficient');
    assert.ok(body.includes('模型家族未标定，这项不参与判定'), 'legacy differential says why it is not scored');
    assert.ok(body.includes('headlineInsufficientTitle'), 'headline no longer claims a clean result');
    cleanup();
});

// 家族明确是 OpenAI 的旧差分样本：确实是已标定口径，照旧能显绿。
test('家族明确是 OpenAI 的旧差分样本照旧显绿（已知已标定）', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        requested_model: 'gpt-5.5',
        family: 'openai',
        results: [
            { probe_id: 'token_delta', ok: true, data: { method: 'differential', usable: true, delta: 80, expected_delta: 80 } },
            { probe_id: 'liveness', ok: true, data: {} },
        ],
    })));
    assert.ok(body.includes('未见异常'), 'known calibrated family keeps the pass state');
    assert.ok(body.includes('未见需要复核的项'), 'no insufficient rows -> clean headline stays');
    cleanup();
});

// 当前口径不能被收紧成“永远不绿”：已标定的 finding 与真错误照旧各归其位。
test('已标定的当前结论与真错误都保留原样', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        verdict: 'medium',
        score: 25,
        requested_model: 'gpt-5.5',
        family: 'openai',
        findings: [{ probe: 'token_delta', severity: 'medium', score: 25, title: '输入 token 差分低于标定值，重复内容疑似未被计入' }],
        errors: [{ probe: 'fingerprint', error: '上游超时' }],
        results: [
            { probe_id: 'token_delta', ok: true, data: { method: 'differential', calibrated: true, usable: true, delta: 40, expected_delta: 80 } },
            { probe_id: 'fingerprint', ok: false, error: '上游超时' },
        ],
    })));
    assert.ok(body.includes('待复核'), 'a current calibrated finding still shows as review');
    assert.ok(body.includes('执行未完成'), 'true errors still count as unfinished');
    assert.ok(body.includes('发现 1 项需要复核'), 'stored findings still drive the headline count');
    cleanup();
});

/* ------------------------------------------------------------------ *
 * 历史报告：存下来的 headline、空数据、家族元数据（检测页视图的夹具）
 * ------------------------------------------------------------------ */

// 存下来的 headline 原样保留；但底下有证据不足的行时，要另起一句中性说明。
test('stored headline is preserved verbatim and a separate neutral caveat flags insufficient rows', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        verdict: 'none',
        plain: { headline: '上游结论：看起来没问题', meaning: '这是后端存下来的原话' },
        results: [{ probe_id: 'token_delta', ok: true, data: { insufficient_evidence: true, reason: 'no_calibrated_profile' } }],
    })));
    // 原话一字不改。
    assert.ok(body.includes('上游结论：看起来没问题'), 'the stored headline is shown unchanged');
    assert.ok(body.includes('这是后端存下来的原话'), 'the stored meaning is shown unchanged');
    // 另外给一句中性提示（翻译替身把 i18n key 原样返回）。
    assert.ok(body.includes('headlineInsufficientSub'), 'a separate neutral caveat is rendered');
    assert.equal(body.includes('未见需要复核的项'), false, 'no clean headline is substituted under the stored one');
    cleanup();
});

// 空数据 + 没有存下来的结论：说「明细不可用」，不能说成「未见需要复核的项」。
test('a report with no details and no stored conclusion says the details are unavailable', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, {
        requested_model: 'grok-4.7',
        results: [], findings: [], errors: [], disclaimer: 'x',
    }));
    assert.ok(body.includes('明细不可用'), 'empty data without a stored conclusion is called out');
    assert.equal(body.includes('未见需要复核的项'), false, 'empty data must never read as a clean result');
    assert.equal(body.includes('headlineInsufficientTitle'), false, 'and it is not dressed up as insufficient evidence either');
    cleanup();
});

// 空对象不是报告：打开它只能得到一句假的「未见需要复核的项」，所以直接拒。
test('an empty stored object is refused instead of opening as a clean report', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    let tree = page.render();
    const cleanup = page.mount();
    findElement(tree, (n) => n.type === 'button' && /^\s*任务/.test(text(n))).props.onClick();
    tree = page.render();
    mountQueueStub(tree, page);
    page.queueView.onOpenReport({
        id: 12, job_id: 1, log_id: 0, channel_id: 7, channel_name: 'c',
        model: 'grok-4.7', upstream_model: '', status: 'done',
        verdict: 'none', score: 0, finding_n: 0,
        report: '{}', error_msg: '', duration_ms: 12,
        created_at: new Date().toISOString(),
    });
    tree = page.render();
    assert.equal(page.toast.errors.length, 1, 'the empty object is refused with an error');
    assert.match(String(page.toast.errors[0].join(' ')), /可识别/, 'the error says the report is unrecognisable');
    const body = text(tree);
    assert.equal(body.includes('本次报告'), false, 'no report panel is opened');
    assert.equal(body.includes('未见需要复核的项'), false, 'no clean headline is invented');
    cleanup();
});

// 检测页视图的家族元数据夹具：requested_families 只在缺失时回退；
// 空/多/类型不对/与 family 矛盾时，calibrated=true 也不能显绿。
test('page: broken or contradictory family metadata blocks calibrated=true', () => {
    const differential = {
        probe_id: 'token_delta', ok: true,
        data: { method: 'differential', calibrated: true, usable: true, delta: 80, expected_delta: 80 },
    };
    for (const meta of [
        { requested_families: [], family: undefined },
        { requested_families: ['openai', 'qwen'], family: undefined },
        { requested_families: ['openai', 7], family: undefined },
        { requested_families: undefined, family: 'xai' },
        { requested_families: ['openai'], family: 'xai' },
    ]) {
        const page = auditPage();
        page.setChannels(grokChannel);
        const cleanup = page.mount();
        const body = text(openReport(page, auditReport({ ...meta, results: [differential] })));
        assert.equal(body.includes('未见异常'), false, JSON.stringify(meta));
        assert.ok(body.includes('statusInsufficient'), JSON.stringify(meta));
        assert.ok(body.includes('模型家族未标定，这项不参与判定'), JSON.stringify(meta));
        cleanup();
    }
    // 唯一且已标定的家族：照旧显绿（正例不能被一起收紧）。
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({ requested_families: ['openai'], results: [differential] })));
    assert.ok(body.includes('未见异常'), 'a single calibrated family still passes');
    cleanup();
});

/* ------------------------------------------------------------------ *
 * 切片 4：存下来的 headline 只认非空字符串；不适用原因只认非空字符串
 * ------------------------------------------------------------------ */

// 存下来的 headline 是空白串（null / 空串 / 纯空白）：它不是结论，不能占着标题位
// 把该说的「明细不可用」挤掉——以前 `plain.headline ?` 只判真假，空白串照样当真。
test('page: a blank stored headline is not a conclusion', () => {
    for (const blank of [null, '', '   ', '\n\t ']) {
        const page = auditPage();
        page.setChannels(grokChannel);
        const cleanup = page.mount();
        const body = text(openReport(page, {
            requested_model: 'grok-4.7',
            // 没证据、也没存下来的结论：只能落到中性的「明细不可用」。
            results: [], findings: [], errors: [], disclaimer: 'x',
            plain: { headline: blank, meaning: blank },
        }));
        assert.ok(
            body.includes('明细不可用'),
            `blank headline falls back to the neutral missing-details copy: ${JSON.stringify(blank)}`
        );
        assert.equal(
            body.includes('未见需要复核的项'),
            false,
            `a blank headline must never read as a clean result: ${JSON.stringify(blank)}`
        );
        cleanup();
    }
});

// 有效的原话（哪怕前后带空白）照旧一字不改；底下有证据不足的行时，中性提示也照旧单独一句。
test('page: a nonblank stored headline keeps its wording and the separate caveat', () => {
    const page = auditPage();
    page.setChannels(grokChannel);
    const cleanup = page.mount();
    const body = text(openReport(page, auditReport({
        verdict: 'none',
        plain: { headline: '  上游结论：看起来没问题  ', meaning: '这是后端存下来的原话' },
        results: [{ probe_id: 'token_delta', ok: true, data: { insufficient_evidence: true, reason: 'no_calibrated_profile' } }],
    })));
    assert.ok(body.includes('上游结论：看起来没问题'), 'the stored wording is shown, not rewritten');
    assert.ok(body.includes('这是后端存下来的原话'), 'the stored meaning is shown');
    assert.ok(body.includes('headlineInsufficientSub'), 'the neutral caveat still rides along with a valid stored headline');
    assert.equal(body.includes('未见需要复核的项'), false, 'no clean headline is substituted under the stored one');
    cleanup();
});

// 检测页的行：data 里带着 null / 空串 / 纯空白的 not_applicable_reason 是脏值，
// 不能把一条真出了正分风险项的观测显示成「不适用」（与日志明细同一口径）。
test('page: a blank not_applicable_reason never hides a scored finding', () => {
    for (const blank of [null, '', '   ']) {
        const page = auditPage();
        page.setChannels(grokChannel);
        const cleanup = page.mount();
        const body = text(openReport(page, auditReport({
            verdict: 'medium',
            score: 25,
            findings: [{ probe: 'liveness', severity: 'medium', score: 25, title: '上游回显与请求不符' }],
            results: [{ probe_id: 'liveness', ok: true, data: { not_applicable_reason: blank } }],
        })));
        assert.ok(body.includes('待复核'), `a scored finding still shows as review: ${JSON.stringify(blank)}`);
        assert.equal(
            body.includes('statusNotApplicable'),
            false,
            `a blank reason must not turn it into not-applicable: ${JSON.stringify(blank)}`
        );
        assert.ok(body.includes('发现 1 项需要复核'), 'the headline still counts the finding');
        cleanup();
    }
});
