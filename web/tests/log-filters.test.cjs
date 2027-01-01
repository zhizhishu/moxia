// Run from web/: node --test tests/log-filters.test.cjs
//
// C1/C3 契约：日志页「端点 / 厂商 / 模型」筛选的文案与数据模型。
//
// 1) 新增键三语逐字锁定（协议族模式、全部/白名单提示、端点分组与标签、搜索与模型提示）；
// 2) 新增键占位符三语对称，只允许约定里的 {model} / {count}；
// 3) 整棵键树三语完全对称（不只新增部分）；
// 4) endpointFilters 走真模块而不是字符串匹配：value/group/labelKey 三键、18 个原始端点值
//    一个不丢、group 只能落在 endpointGroups 的四个分组里、labelKey 逐字是
//    list.filters.endpointLabels.<value>（空值哨兵不属于四组，可以没有 group）；
// 5) 语言包按最小增改维护（2-space 多行 pretty-print，不压缩、不重排），但排版/挪行时不许吞键：
//    按未转义引号扫出的键 token 数必须等于解析后的属性总数（JSON.parse 会静默吞掉重复键）；
// 6) 日志模块整棵子树禁用原生 <select>（统一走可搜索选择器）；
// 7) D-UI-08：四枚快捷胶囊的权限、切换、互斥与分页重置。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const LOG_DIR = path.join(ROOT, 'src', 'components', 'modules', 'log');
const { findAll, text } = require('./hlwy-harness.cjs');

const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');
const readAbs = (file) => fs.readFileSync(file, 'utf8');
const at = (node, dotted) => dotted.split('.').reduce((current, part) => current?.[part], node);
const placeholders = (text) => [...String(text).matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();

const MESSAGES = Object.fromEntries(LOCALES.map((name) => [name, JSON.parse(read(`public/locale/${name}.json`))]));

// 重构前的 18 个端点族前缀：后端按「族前缀或 <前缀>_<变体>」匹配，改一个字就等于改协议。
const ENDPOINT_VALUES = [
    'chat', 'responses', 'messages', 'gemini',
    'embeddings', 'images', 'audio', 'videos',
    'completions', 'edits', 'moderations', 'rerank', 'systemone',
    'model_test_chat', 'model_test_responses', 'model_test_anthropic_messages',
    'model_test_gemini', 'model_test_embeddings',
];
const ENDPOINT_GROUPS = ['core', 'media', 'extended', 'internal'];

// 新增标量键：三语逐字（顺序 = zh_hans / zh_hant / en）。
const NEW_KEYS = {
    'log.list.filters.source': ['来源', '來源', 'Source'],
    'log.list.filters.allSources': ['全部来源', '全部來源', 'All sources'],
    'log.list.filters.sourceMcp': ['MCP IMAGE', 'MCP IMAGE', 'MCP IMAGE'],
    'keys.drawer.familyModeAll': ['全部协议（含未来新增）', '全部協議（含未來新增）', 'All protocols (incl. future)'],
    'keys.drawer.familyModeAllowlist': ['仅限所选协议', '僅限所選協議', 'Selected protocols only'],
    'keys.drawer.familyModeAllHint': [
        '不限制协议族；后续平台新增的已登记协议将自动生效。',
        '不限制協議族；後續平台新增的已登記協議將自動生效。',
        'Unrestricted; newly registered protocol families apply automatically.',
    ],
    'keys.drawer.familyModeAllowlistHint': [
        '仅放行下方勾选的协议族；未来新增协议默认拒绝。',
        '僅放行下方勾選的協議族；未來新增協議預設拒絕。',
        'Only selected protocol families are allowed; future families stay blocked.',
    ],
    'keys.drawer.familyUnknownWarn': [
        '检测到未识别的历史协议配置，保存前请核对或切换为「全部协议」。',
        '偵測到未識別的歷史協議設定，儲存前請核對或切換為「全部協議」。',
        'Unrecognized legacy protocol config detected. Verify before saving or switch to All protocols.',
    ],
    'keys.table.allProtocolsTip': [
        '不限制协议族（自动覆盖未来新增协议）',
        '不限制協議族（自動覆蓋未來新增協議）',
        'Unrestricted (automatically includes future protocol families)',
    ],
    'keys.table.legacyScopeTip': [
        '历史显式白名单（不含后续新增协议），可在编辑中切为「全部协议」',
        '歷史顯式白名單（不含後續新增協議），可在編輯中切為「全部協議」',
        'Legacy explicit allowlist (excludes newer families). Edit to switch to All protocols.',
    ],
    'keys.table.unknownProtocols': ['配置需检查', '設定需檢查', 'Check config'],
    'log.list.filters.searchEndpoint': ['搜索端点…', '搜尋端點…', 'Search endpoints…'],
    'log.list.filters.searchProvider': ['搜索厂商…', '搜尋廠商…', 'Search providers…'],
    'log.list.filters.searchModel': ['搜索模型…', '搜尋模型…', 'Search models…'],
    'log.list.filters.noMatchingModels': ['没有匹配的模型', '沒有匹配的模型', 'No matching models'],
    'log.list.filters.useCustomModel': [
        '按输入模型筛选：{model}',
        '按輸入模型篩選：{model}',
        'Filter by typed model: {model}',
    ],
    'log.list.filters.moreModelsHint': [
        '当前显示前 {count} 个热门模型，继续输入可搜索更多',
        '當前顯示前 {count} 個熱門模型，繼續輸入可搜尋更多',
        'Showing the first {count} popular models; keep typing to search more',
    ],
    'log.list.filters.modelsLoading': ['正在加载模型…', '正在載入模型…', 'Loading models…'],
    'log.list.filters.modelsMemorySource': ['仅包含近期内存日志', '僅包含近期記憶體日誌', 'Recent in-memory logs only'],
    'log.list.filters.modelsLiveRecent': ['实时新出现', '即時新出現', 'Newly seen live'],
    'log.list.filters.modelsErrorHint': [
        '模型列表加载失败，可直接输入模型名筛选',
        '模型列表載入失敗，可直接輸入模型名稱篩選',
        'Model list failed to load; type a model name to filter',
    ],
};

// 只有这两个新增键带占位符，名字写死：插错变量立即红。
const NEW_KEY_PLACEHOLDERS = {
    'log.list.filters.useCustomModel': ['model'],
    'log.list.filters.moreModelsHint': ['count'],
};

function walk(dir, out = []) {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, entry.name);
        if (entry.isDirectory()) walk(full, out);
        else out.push(full);
    }
    return out;
}

const relPath = (file) => path.relative(ROOT, file).split(path.sep).join('/');
const sourceFiles = (files) => files.filter((file) => /\.tsx?$/.test(file));

function flattenPaths(node, prefix = '', out = []) {
    for (const [key, value] of Object.entries(node)) {
        const full = prefix ? `${prefix}.${key}` : key;
        if (value && typeof value === 'object' && !Array.isArray(value)) flattenPaths(value, full, out);
        else out.push(full);
    }
    return out;
}

const jsx = (type, props) => ({ type, props });
const reactStub = {
    useState: (value) => [typeof value === 'function' ? value() : value, () => {}],
    useEffect: () => {},
    useMemo: (factory) => factory(),
    useCallback: (fn) => fn,
    useRef: (value) => ({ current: value }),
};

function loadLogModule(rel) {
    return load(rel, {
        react: reactStub,
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        '@/api/endpoints/log': { getRelayLogSeverity: () => 'success' },
    });
}

test('新增的协议族/端点/搜索文案三种语言逐字一致', () => {
    for (const [dotted, expected] of Object.entries(NEW_KEYS)) {
        LOCALES.forEach((name, index) => {
            const actual = at(MESSAGES[name], dotted);
            assert.equal(actual, expected[index], `${name}: ${dotted}`);
        });
    }
});

test('新增文案的占位符三语对称，且只允许约定里那几个', () => {
    for (const [dotted, expected] of Object.entries(NEW_KEY_PLACEHOLDERS)) {
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(at(MESSAGES[name], dotted)), [...expected].sort(), `${name}: ${dotted} 占位符不对`);
        }
    }
    // 其余的键一个占位符都不许有：多出来的 {x} 会在界面上直接露出花括号。
    for (const dotted of Object.keys(NEW_KEYS)) {
        if (Object.hasOwn(NEW_KEY_PLACEHOLDERS, dotted)) continue;
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(at(MESSAGES[name], dotted)), [], `${name}: ${dotted} 不该有占位符`);
        }
    }
});

test('endpointGroups/endpointLabels 的键集合固定，18 个端点一个不多一个不少', () => {
    for (const name of LOCALES) {
        const filters = at(MESSAGES[name], 'log.list.filters');
        assert.deepEqual(Object.keys(filters.endpointGroups).sort(), [...ENDPOINT_GROUPS].sort(), `${name}: endpointGroups 键不对`);
        assert.deepEqual(Object.keys(filters.endpointLabels).sort(), [...ENDPOINT_VALUES].sort(), `${name}: endpointLabels 键不对`);
        for (const group of ENDPOINT_GROUPS) {
            assert.ok(String(filters.endpointGroups[group]).trim().length > 0, `${name}: endpointGroups.${group} 是空的`);
        }
        for (const value of ENDPOINT_VALUES) {
            assert.ok(String(filters.endpointLabels[value]).trim().length > 0, `${name}: endpointLabels.${value} 是空的`);
        }
    }
});

test('endpointFilters: value/group/labelKey 三键，18 个原始端点值原样保留', () => {
    const rel = 'src/components/modules/log/log-page-model.tsx';
    const { endpointFilters } = loadLogModule(rel);
    assert.ok(Array.isArray(endpointFilters), `${rel}: endpointFilters 必须是数组`);

    // 空值哨兵（「全部端点」）不属于任何协议族，可以没有 group；四组只收真实端点。
    const entries = endpointFilters.filter((entry) => entry && entry.value !== '');
    assert.deepEqual(
        entries.map((entry) => entry.value).sort(),
        [...ENDPOINT_VALUES].sort(),
        '端点的 value 必须与重构前的 18 个族前缀完全相同（不许多、不许少、不许改名）',
    );

    for (const entry of entries) {
        assert.deepEqual(Object.keys(entry).sort(), ['group', 'labelKey', 'value'], `端点 ${entry.value} 的字段不是 value/group/labelKey`);
        assert.equal(typeof entry.value, 'string', `端点 ${entry.value} 的 value 不是字符串`);
        assert.ok(ENDPOINT_GROUPS.includes(entry.group), `端点 ${entry.value} 的 group=${entry.group} 不在四组里`);
        // labelKey 走 log 命名空间的相对路径：t('list.filters.endpointLabels.<value>')。
        assert.equal(entry.labelKey, `list.filters.endpointLabels.${entry.value}`, `端点 ${entry.value} 的 labelKey 不是约定写法`);
    }

    for (const group of ENDPOINT_GROUPS) {
        assert.ok(entries.some((entry) => entry.group === group), `分组 ${group} 一个端点都没有`);
    }
    // 每个 labelKey 在三种语言里都落得到真文案。
    for (const name of LOCALES) {
        const labels = at(MESSAGES[name], 'log.list.filters.endpointLabels');
        for (const entry of entries) {
            assert.equal(typeof labels[entry.value], 'string', `${name}: ${entry.labelKey} 没有对应文案`);
            assert.ok(labels[entry.value].trim().length > 0, `${name}: ${entry.labelKey} 是空的`);
        }
    }
});

test('整棵键树三种语言完全对称（新增之后逐条路径比对）', () => {
    const baseline = flattenPaths(MESSAGES[LOCALES[0]]).sort();
    assert.ok(baseline.length > 1000, `键树太小，像是读错了文件（${baseline.length} 个叶子）`);
    for (const name of LOCALES.slice(1)) {
        const paths = flattenPaths(MESSAGES[name]).sort();
        const missing = baseline.filter((dotted) => !paths.includes(dotted));
        const extra = paths.filter((dotted) => !baseline.includes(dotted));
        assert.deepEqual(missing, [], `${name} 缺键：${missing.slice(0, 8).join(', ')}`);
        assert.deepEqual(extra, [], `${name} 多键：${extra.slice(0, 8).join(', ')}`);
    }
});

/** 递归数属性：容器自己的键也算一个，和文本里的键 token 一一对应。 */
function countProperties(node) {
    let total = 0;
    for (const [key, value] of Object.entries(node)) {
        total += 1;
        if (value && typeof value === 'object' && !Array.isArray(value)) total += countProperties(value);
    }
    return total;
}

/**
 * 按未转义引号扫键 token：字符串之后第一个非空白字符是 ':' 才是键。
 * 值里的冒号、引号、转义都不会被错数（所以不能拿正则去模糊计数）。
 */
function countKeyTokens(raw) {
    let count = 0;
    let index = 0;
    while (index < raw.length) {
        if (raw[index] !== '"') {
            index += 1;
            continue;
        }
        let end = index + 1;
        while (end < raw.length) {
            if (raw[end] === '\\') {
                end += 2;
                continue;
            }
            if (raw[end] === '"') break;
            end += 1;
        }
        let next = end + 1;
        while (next < raw.length && /\s/.test(raw[next])) next += 1;
        if (raw[next] === ':') count += 1;
        index = end + 1;
    }
    return count;
}

test('语言包不许因为排版/挪行吞键：键 token 数必须等于解析后的属性总数', () => {
    for (const name of LOCALES) {
        const raw = read(`public/locale/${name}.json`);
        const tokens = countKeyTokens(raw);
        const properties = countProperties(JSON.parse(raw));
        assert.ok(properties > 1000, `${name}: 属性数 ${properties} 少得不像真语言包`);
        assert.equal(tokens, properties, `${name}: 文本 ${tokens} 个键 token、解析后 ${properties} 个属性——有键被重复定义吞掉了`);
    }
});

test('日志模块整棵子树没有原生 <select>，筛选统一走可搜索选择器', () => {
    const files = sourceFiles(walk(LOG_DIR));
    assert.ok(files.length > 10, `日志模块文件数异常（${files.length}）`);
    for (const file of files) {
        const source = readAbs(file);
        assert.doesNotMatch(source, /<select\b/, `${relPath(file)} 还在用原生 <select>`);
    }
});

// 真 Hook 的查询配置/请求适配：只替换 React/Query 边界，不复制生产查询函数。
function facetHarness() {
    const calls = [];
    const urls = [];
    let data;
    let user = { id: 7, role: 'admin' };
    const payload = { items: [{ value: 'claude-sonnet', count: 8 }], has_more: true, as_of: 123, source: 'persisted' };
    const previousData = (previous) => previous;
    const hooks = load('src/api/endpoints/log/hooks/model-facets.ts', {
        react: reactStub,
        '@tanstack/react-query': {
            keepPreviousData: previousData,
            useQuery(options) {
                calls.push(options);
                return { data, isPlaceholderData: false, isFetching: false, isError: false };
            },
        },
        '../client': { apiClient: { get: async (url) => { urls.push(url); return payload; } } },
        './user': { useAuthStore: (selector) => selector({ user }) },
    });
    return {
        hooks, calls, urls, payload, previousData,
        render: (params, enabled) => hooks.useLogModelFacets(params, enabled),
        setData: (next) => { data = next; },
        setUser: (next) => { user = next; },
    };
}

test('model facets: lazy gate, debounce/stale constants and complete request scope without model', async () => {
    const h = facetHarness();
    const params = {
        startTime: 100, endTime: 200, userID: 11, apiKeyID: 22, requestSource: 'mcp', endpoint: 'chat', provider: 'openai',
        severity: 'warn', retried: true, hideModelTest: true, upstreamModelMismatch: false,
        search: 'request text', q: 'gpt', limit: 50, model: 'must-not-be-sent',
    };
    for (const enabled of [undefined, false, 'true', true]) {
        h.render(params, enabled);
        assert.equal(h.calls.at(-1).enabled, enabled === true);
    }
    assert.deepEqual(h.urls, [], 'render/configuration does not eagerly fetch');
    const options = h.calls.at(-1);
    assert.equal(h.hooks.LOG_MODEL_FACETS_DEBOUNCE_MS, 220);
    assert.equal(options.staleTime, 15_000);
    assert.equal(options.placeholderData, h.previousData);
    const snapshot = await options.queryFn();
    assert.deepEqual(snapshot.payload, h.payload);
    const url = new URL(h.urls.at(-1), 'http://facets.test');
    assert.equal(url.pathname, '/api/v1/log/model-facets');
    assert.deepEqual(Object.fromEntries(url.searchParams), {
        start_time: '100', end_time: '200', user_id: '11', api_key_id: '22', request_source: 'mcp', endpoint: 'chat', provider: 'openai',
        severity: 'warn', search: 'request text', retried: '1', hide_model_test: '1',
        upstream_model_mismatch: '0', q: 'gpt', limit: '50',
    });
    assert.ok(!options.queryKey.includes(params.model), 'selected model never narrows candidate cache');
    const baseline = options.queryKey;
    for (const [key, value] of Object.entries({
        startTime: 101, endTime: 201, userID: 12, apiKeyID: 23, requestSource: undefined, endpoint: 'responses', provider: 'anthropic',
        severity: 'error', retried: false, hideModelTest: false, upstreamModelMismatch: true,
        search: 'different', q: 'different', limit: 25,
    })) {
        h.render({ ...params, [key]: value }, true);
        assert.notDeepEqual(h.calls.at(-1).queryKey, baseline, `${key} must isolate the cache`);
    }
    h.setUser({ id: 8, role: 'admin' });
    h.render(params, true);
    assert.notDeepEqual(h.calls.at(-1).queryKey, baseline, 'authenticated identity isolates the cache');
    h.setUser({ id: 7, role: 'user' });
    h.render(params, true);
    assert.notDeepEqual(h.calls.at(-1).queryKey, baseline, 'role isolates the cache');
});

test('model facets: same-scope typing retains names, scope changes drop previous payload and metadata', async () => {
    const h = facetHarness();
    const params = { provider: 'anthropic', startTime: 100, endTime: 200, q: 'claude' };
    h.render(params, true);
    h.setData(await h.calls.at(-1).queryFn());
    const current = h.render(params, true);
    assert.equal(current.queryMatched, true);
    assert.equal(current.items[0].count, 8);
    const typing = h.render({ ...params, q: 'sonnet' }, true);
    assert.equal(typing.scopeMatched, true);
    assert.equal(typing.queryMatched, false);
    assert.equal(typing.items[0].value, 'claude-sonnet');
    assert.equal(typing.hasMore, false);
    assert.equal(typing.source, undefined);
    const switched = h.render({ ...params, provider: 'openai' }, true);
    assert.equal(switched.scopeMatched, false);
    assert.deepEqual(switched.items, []);
    assert.equal(switched.hasMore, false);
    assert.equal(switched.asOf, 0);
});

test('MCP source scopes list/count cache keys and live rows without guessing from the endpoint', async () => {
    const base = 'src/api/endpoints/log/hooks/';
    const { logMatchesLiveFilters } = load(base + 'filters.ts');
    const rest = { request_endpoint: 'images_edits' };
    const onlyMcp = { requestSource: 'mcp' };
    assert.equal(logMatchesLiveFilters(rest, {}), true);
    assert.equal(logMatchesLiveFilters(rest, onlyMcp), false);
    assert.equal(logMatchesLiveFilters({ ...rest, request_source: 'mcp' }, onlyMcp), true);

    const calls = [];
    let query;
    const mocks = {
        react: reactStub,
        '@tanstack/react-query': {
            useQueryClient: () => ({}),
            useInfiniteQuery: o => { query = o; return {}; },
            useQuery: o => { query = o; return {}; },
        },
        '@/lib/logger': {}, '@/lib/log-export': {}, '@/lib/log-auto-refresh': {}, '@/lib/log-live-buffer': {},
        './user': { useAuthStore: selector => selector({ sessionId: 'viewer', user: { role: 'user' } }) },
        '../../../client': { getViewerScope: () => 'viewer' },
        '../client': { apiClient: { get: async url => { calls.push(new URL(url, 'http://logs.test')); return [rest]; } } },
    };
    const { useLogs } = load(base + 'use-logs.ts', mocks);
    const { useLogSeverityCounts } = load(base + 'records.ts', mocks);
    for (const hook of [useLogs, useLogSeverityCounts]) {
        hook({});
        const unfiltered = query.queryKey;
        await query.queryFn({ pageParam: 1 });
        assert.equal(calls.at(-1).searchParams.has('request_source'), false);
        hook(onlyMcp);
        assert.notDeepEqual(query.queryKey, unfiltered);
        const rows = await query.queryFn({ pageParam: 1 });
        assert.equal(calls.at(-1).searchParams.get('request_source'), 'mcp');
        if (hook === useLogs) {
            assert.equal(rows[0].request_source, 'mcp');
            assert.equal(rest.request_source, undefined, 'projected row not mutated');
            assert.equal(query.placeholderData([rest], { queryKey: unfiltered }), undefined);
        }
    }
});

test('model facets: provider keywords reuse taxonomy and never overwrite selected provider', async () => {
    const h = facetHarness();
    assert.equal(h.hooks.matchProviderKeyword(' ANTHROPIC '), 'anthropic');
    assert.equal(h.hooks.matchProviderKeyword('anthropic/'), null);
    assert.ok(h.hooks.modelFacetSearchKeywords('claude-sonnet').includes('anthropic'));
    for (const selected of [undefined, 'anthropic', 'openai']) {
        h.render({ provider: selected, q: 'anthropic' }, true);
        await h.calls.at(-1).queryFn();
        const url = new URL(h.urls.at(-1), 'http://facets.test');
        assert.equal(url.searchParams.get('provider'), selected ?? 'anthropic');
        assert.equal(url.searchParams.has('q'), false);
        assert.equal(h.calls.at(-1).queryKey.at(-1), 'anthropic', 'raw candidate keyword stays in the key');
    }
});

test('D-UI-08: four admin quick capsules toggle filters, reset pagination and respect viewer scope', () => {
    const { LogFilterBar } = load('src/components/modules/log/log-filter-bar.tsx', {
        react: reactStub,
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
        './log-history-id-picker': { LogHistoryIDPicker: 'LogHistoryIDPicker' },
        './log-page-model': loadLogModule('src/components/modules/log/log-page-model.tsx'),
    });
    const state = {
        t: (key) => at(MESSAGES.en.log, key), isAdmin: true, users: [], apiKeysForSelectedUser: [],
        retriedOnly: false, mismatchFilter: 'all',
        setRequestSource: (value) => { state.requestSource = value; },
        setRetriedOnly: (value) => { state.retriedOnly = value; },
        setMismatchFilter: (value) => { state.mismatchFilter = value; },
        setCurrentPage: (value) => { state.page = value; },
    };
    const buttons = (group) => findAll(LogFilterBar({ state, group }), (n) => n.type === 'button' && n.props['data-log-capsule']);
    const keys = (nodes) => nodes.map((n) => n.props['data-log-capsule']).sort();
    const admin = ['echo-match', 'echo-mismatch', 'mcp', 'retried'];
    assert.deepEqual(keys(buttons()), admin);
    assert.deepEqual(keys(buttons('advanced')), admin);
    assert.deepEqual(buttons('primary'), []);
    const button = (key) => buttons().find((n) => n.props['data-log-capsule'] === key);
    assert.equal(text(button('mcp')), 'MCP IMAGE');
    const toggle = (key, active) => {
        state.page = 9;
        assert.equal(button(key).props['aria-pressed'], !active);
        button(key).props.onClick();
        assert.equal(state.page, 1);
        assert.equal(button(key).props['aria-pressed'], active);
    };
    toggle('mcp', true);
    toggle('retried', true);
    toggle('echo-mismatch', true);
    assert.equal(state.mismatchFilter, 'mismatch');
    toggle('echo-match', true);
    assert.equal(state.mismatchFilter, 'match');
    assert.equal(button('echo-mismatch').props['aria-pressed'], false);
    toggle('echo-match', false);
    assert.equal(state.mismatchFilter, 'all');
    assert.equal(state.requestSource, 'mcp');
    assert.equal(state.retriedOnly, true);
    toggle('retried', false);
    state.isAdmin = false;
    assert.deepEqual(keys(buttons()), ['mcp']);
    toggle('mcp', false);
    assert.equal(state.requestSource, undefined);
});
