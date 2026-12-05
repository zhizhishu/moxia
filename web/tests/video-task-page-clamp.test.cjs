// Run from web/: node --test tests/video-task-page-clamp.test.cjs
//
// 文件名沿用旧名（video-task-page-clamp），守的对象已迁到真实
// MediaTaskPanel.tsx + api/endpoints/media-task.ts。
//
// 筛选「排队中」（后端 status=not_start,submitted,queued）有 21 条 → 进第 2 页 →
// 一条跑完，桶里只剩 20：totalPages 变回 1，导航整块消失，而 page 还停在 2，本页
// 返回空列表。页面上只剩「没有匹配的任务」，实际上一页还有 20 条；空列表还会让
// media-task.ts 的 refetchInterval（按 items 里有没有在途状态算 5 秒）停掉，
// 于是一直空着、不再自愈。
// 这条测试钉住「拿到非占位响应后把页码收回最后一页」，同时钉住拿占位数据收页的反面。
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const React = require('react');
const { load } = require('./load-typescript.cjs');

const PAGE_SIZE = 20;
// 组件里「排队中」桶 → 后端原始状态集合（逗号分隔，后端按 IN 过滤）。
const QUEUED_STATUS_SET = 'not_start,submitted,queued';

// 文案取真实词表（只读 public/locale），断言的是用户真正看到的字；缺键当场炸。
const LABELS = JSON.parse(
    readFileSync(path.join(__dirname, '..', 'public', 'locale', 'zh_hans.json'), 'utf8'),
).log.mediaTasks;
function translate(key, values) {
    const template = LABELS[key];
    if (template === undefined) throw new Error(`缺少翻译 log.mediaTasks.${key}`);
    if (!values) return template;
    return template.replace(/\{(\w+)\}/g, (match, name) => (name in values ? String(values[name]) : match));
}

// 三种原始状态都算「排队中」桶：只有按逗号集合过滤的假服务端才会把它们都留下，
// 写成单值相等（status === 'queued'）会直接返回 0 条——这正是要防的坑。
const QUEUED_RAW_STATUSES = ['not_start', 'submitted', 'queued'];

const queuedTask = (index) => ({
    user_id: 1,
    kind: 'video',
    task_id: `queued-${index}`,
    model: 'video-model',
    status: QUEUED_RAW_STATUSES[(index - 1) % QUEUED_RAW_STATUSES.length],
    progress: '',
    fail_reason: '',
    result_url: '',
    submit_time: 100,
    start_time: 0,
    finish_time: 0,
    created_at: 100,
});
const queuedTasks = (count) => Array.from({ length: count }, (_, i) => queuedTask(i + 1));

const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));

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
function findElement(node, predicate) {
    return findAll(node, predicate)[0];
}
function text(node) {
    if (Array.isArray(node)) return node.map(text).join('');
    if (!node || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return text(node.props?.children);
}
function flatten(node, out = []) {
    if (Array.isArray(node)) {
        for (const child of node) flatten(child, out);
        return out;
    }
    if (!node || typeof node === 'boolean') return out;
    out.push(node);
    return out;
}
const countCards = (tree) => findAll(tree, (node) => typeof node.type === 'function').length;
const nextButton = (tree) => findElement(tree, (node) => node.type === 'Button' && text(node).includes(translate('nextPage')));
const selects = (tree) => findAll(tree, (node) => node.type === 'select');
// 页面上第一个 select 是「类型」筛选，状态筛选只能按 aria-label 定位，别盲取第一个。
const selectByLabel = (tree, label) => findElement(selects(tree), (node) => node.props?.['aria-label'] === label);
const optionsOf = (select) => flatten(select.props?.children).filter((node) => node?.type === 'option');

// 直接调用真实的 MediaTaskPanel（无 DOM）：只需能用的 useState/useEffect +
// 真 media-task.ts + 一个假服务端，就能观察「页码会不会自己收回来」。
function panelHarness() {
    const auth = { user: { id: 1, username: 'alice', role: 'user' } };
    const server = { rows: [], placeholder: false };
    const calls = [];
    const queries = [];
    const states = [];
    const effects = new Map();
    let slot = 0;
    let response = null;

    const useAuthStoreStub = (selector) => selector({ user: auth.user });

    // 假服务端：只认 URL 上的参数。status 是逗号集合（后端 IN 过滤），必须拆开逐值比对。
    const respond = (url) => {
        const parsed = new URL(url, 'http://media-task.test');
        const page = Number(parsed.searchParams.get('page'));
        const pageSize = Number(parsed.searchParams.get('page_size'));
        const status = parsed.searchParams.get('status') ?? '';
        const kind = parsed.searchParams.get('type') ?? '';
        calls.push({ page, pageSize, status, kind });
        const wanted = status.split(',').map((value) => value.trim()).filter(Boolean);
        const rows = server.rows.filter(
            (row) => (wanted.length === 0 || wanted.includes(row.status)) && (!kind || row.kind === kind),
        );
        const start = (page - 1) * pageSize;
        return { items: rows.slice(start, start + pageSize), total: rows.length, page, page_size: pageSize };
    };
    const apiGet = (url) => {
        response = respond(url);
        return response;
    };

    // 真 media-task.ts 的 queryFn 在第一个 await 之前就同步拼好 URL 并调 apiClient.get，
    // 所以假服务器能在本次渲染里同步给出结果，测试不必等微任务。
    const useQueryStub = (options) => {
        queries.push({ key: options.queryKey, enabled: options.enabled });
        response = null;
        void options.queryFn();
        return {
            data: response,
            isPlaceholderData: server.placeholder,
            isLoading: false,
            isFetching: false,
            isError: false,
            refetch: () => {},
        };
    };

    const hooks = {
        ...React,
        useState(initial) {
            const index = slot++;
            if (!(index in states)) states[index] = typeof initial === 'function' ? initial() : initial;
            const set = (value) => { states[index] = typeof value === 'function' ? value(states[index]) : value; };
            return [states[index], set];
        },
        useEffect(fn, deps) {
            const index = slot++;
            const previous = effects.get(index);
            const unchanged = previous && deps && previous.deps.length === deps.length
                && deps.every((value, i) => Object.is(value, previous.deps[i]));
            if (!unchanged) effects.set(index, { deps: deps ?? [], fn, dirty: true });
        },
        useCallback(fn) { return fn; },
        useRef(initial) { const index = slot++; return states[index] ??= { current: initial }; },
    };

    // 真端点模块：真 queryKey/queryFn/refetchInterval，只把 useQuery 换成能同步喂数据的桩。
    const endpoint = load('src/api/endpoints/media-task.ts', {
        '@tanstack/react-query': { useQuery: useQueryStub },
        '../client': { apiClient: { get: apiGet } },
        './user': { useAuthStore: useAuthStoreStub },
    });

    const { MediaTaskPanel } = load('src/components/modules/log/MediaTaskPanel.tsx', {
        react: hooks,
        'next-intl': {
            useTranslations(namespace) {
                if (namespace !== 'log.mediaTasks') throw new Error(`未预期的命名空间 ${namespace}`);
                return translate;
            },
        },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/badge': widgets('Badge'),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogHeader DialogTitle'),
        '@/components/ui/progress': widgets('Progress'),
        '@/components/common/CopyButton': widgets('CopyIconButton'),
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        '@/api/endpoints/media-task': endpoint,
        '@/api/endpoints/user': { useAuthStore: useAuthStoreStub, useUserList: () => ({ data: [] }) },
    });

    return {
        auth,
        server,
        calls,
        queries,
        render() { slot = 0; return MediaTaskPanel(); },
        // 真实 React 在渲染之后跑 effect；这里显式跑，好观察「不修 / 修了」的差别。
        flushEffects() {
            let ran = 0;
            for (const entry of effects.values()) {
                if (!entry.dirty) continue;
                entry.dirty = false;
                entry.fn();
                ran++;
            }
            return ran;
        },
    };
}

test('MediaTaskPanel: a shrinking filtered total pulls the page back instead of hiding pagination on an empty page', () => {
    const h = panelHarness();
    h.server.rows = queuedTasks(21);

    // 筛选控件先认清楚：第一个 select 是「类型」，状态筛选按 aria-label 拿。
    let tree = h.render();
    const typeSelect = selectByLabel(tree, translate('typeFilter'));
    const statusSelect = selectByLabel(tree, translate('statusFilter'));
    assert.ok(typeSelect, '类型筛选在');
    assert.ok(statusSelect, '状态筛选按 aria-label 定位得到');
    assert.equal(selects(tree)[0], typeSelect, '第一个 select 是类型筛选');
    assert.notEqual(selects(tree)[0], statusSelect, '状态筛选不是第一个 select，不能盲取');
    assert.deepEqual(optionsOf(typeSelect).map((node) => node.props.value), ['', 'image', 'video'], '类型筛选的选项是 kind，不是状态集合');

    // 筛到「排队中」：共 21 条，两页。
    const queuedOption = optionsOf(statusSelect).find((node) => text(node) === translate('statusQueued'));
    assert.ok(queuedOption, '「排队中」选项在');
    assert.equal(queuedOption.props.value, QUEUED_STATUS_SET, '状态筛选发的是逗号集合，不是单值');
    statusSelect.props.onChange({ target: { value: queuedOption.props.value } });
    tree = h.render();
    assert.equal(h.calls.at(-1).page, 1);
    assert.equal(h.calls.at(-1).status, QUEUED_STATUS_SET, '逗号集合原样到服务端');
    assert.equal(h.calls.at(-1).pageSize, PAGE_SIZE);
    assert.equal(h.queries.at(-1).key[2], 'user:1', '查询键带身份维度');
    assert.equal(h.queries.at(-1).enabled, true, '有身份才发请求');
    assert.equal(text(tree).includes(translate('pageOf', { page: 1, totalPages: 2 })), true, '共两页');
    assert.equal(text(tree).includes(translate('total', { count: 21 })), true, '共 21 条');
    assert.equal(countCards(tree), 20);

    // 进第 2 页：这里还剩 1 条。
    nextButton(tree).props.onClick();
    tree = h.render();
    assert.equal(h.calls.at(-1).page, 2);
    assert.equal(text(tree).includes(translate('pageOf', { page: 2, totalPages: 2 })), true);
    assert.equal(countCards(tree), 1);

    // 其中一条跑完（不再属于排队中）→ 桶里只剩 20 条，第 2 页不再存在。
    h.server.rows = queuedTasks(20);
    const broken = h.render();
    assert.equal(nextButton(broken), undefined, 'bug 现场：totalPages 变 1，导航整块消失');
    assert.equal(text(broken).includes(translate('emptyFiltered')), true, 'bug 现场：空页谎称没有匹配的任务');

    // 拿到非占位响应后收页。
    h.flushEffects();
    tree = h.render();
    assert.equal(h.calls.at(-1).page, 1, '页码收回最后一页');
    assert.equal(h.calls.at(-1).status, QUEUED_STATUS_SET, '筛选条件不被收页动作改掉');
    assert.equal(countCards(tree), 20, '20 条任务重新可见');
    assert.equal(text(tree).includes(translate('emptyFiltered')), false, '不再谎称没有任务');
    assert.equal(nextButton(tree), undefined, '只剩一页，导航不该再出现');

    // 收回之后不再来回跳（没有无限重渲染）。
    const settled = h.calls.length;
    h.render();
    h.flushEffects();
    const rerender = h.render();
    assert.equal(h.calls.length, settled + 2, '收页之后每个渲染只查一次，不再反复换页');
    assert.deepEqual(h.calls.slice(settled).map((call) => call.page), [1, 1], '页码稳定停在最后一页');
    assert.equal(countCards(rerender), 20);
});

test('MediaTaskPanel: placeholder data never resyncs the page — only a settled response may pull it back', () => {
    const h = panelHarness();
    h.server.rows = queuedTasks(21);

    let tree = h.render();
    nextButton(tree).props.onClick();
    tree = h.render();
    assert.equal(h.calls.at(-1).page, 2);
    assert.equal(h.calls.at(-1).status, '', '这一条不筛状态：走全量列表');

    // 占位数据（上一页/上次筛选的）带着更小的 total：不能据此收页，否则加载中会来回跳。
    //
    // 注意顺序：effect 在渲染「之后」跑，setPage 要等「下一次渲染」才发得出查询。所以
    // 只看 flush 前那次渲染的 h.calls.at(-1) 是空头支票——它永远是 flush 前的 page 2，
    // 就算 effect 错误地收了页也照样过。必须 flush 之后再渲染一次，让（错误的）收页
    // 真正落到请求上；循环两轮顺带钉住「不会一轮一轮往下掉」。
    h.server.rows = queuedTasks(20);
    h.server.placeholder = true;
    for (const round of [1, 2]) {
        const before = h.calls.length;
        h.render();
        assert.equal(h.flushEffects(), 1, `第 ${round} 轮：收页判定跑了一次（否则这轮什么也没验证）`);
        h.render();
        assert.deepEqual(h.calls.slice(before).map((call) => call.page), [2, 2], `第 ${round} 轮：placeholder total 不能搬动页码`);
    }
    assert.equal(h.calls.at(-1).page, 2, 'placeholder total must not move the page');
    assert.equal(h.calls.at(-1).status, '', '占位期间也不许偷偷换掉筛选条件');

    // 同一份数字，换成真实响应才允许收页。
    h.server.placeholder = false;
    h.render();
    h.flushEffects();
    const recovered = h.render();
    assert.deepEqual(h.calls.slice(-2).map((call) => call.page), [2, 1], '页码是从 2 被收回 1，不是本来就停在 1');
    assert.equal(h.calls.at(-1).page, 1, 'settled response pulls the page back');
    assert.equal(countCards(recovered), 20, '20 条任务重新可见');
});
