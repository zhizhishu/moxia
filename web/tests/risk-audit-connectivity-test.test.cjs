'use strict';

// Run from web/: node --test tests/risk-audit-connectivity-test.test.cjs
//
// Track 12：风控审查页两条方法各自的「一次性连通性测试」回归。
//
//   A. 词条（纯 JSON，不跑组件）
//      - riskAudit.connectivity 的九个叶子键三语齐全、值逐条锁定、占位符一致；
//      - 全字典叶子键与占位符三语完全一致；文件卫生（无 BOM / LF / 单个结尾换行 /
//        与 JSON.stringify(2 空格)+LF 逐字节一致）——手改词条最容易把格式弄跑；
//      - decision.note / openai.desc / openai.footer 把两个方法的上游端点说清楚
//        （决策 = /v1/decisions，OpenAI = /v1/moderations），且不互相串台；
//      - 原有运维事实（采样 24 KB / 2 秒 / sha256 缓存 1 小时 / 失败放行 / 方法顺序 /
//        费用精确为 0）一条不少；旧的示例按钮词条按历史键继续保留。
//
//   B. 源码契约（读源码，不发请求）
//      - 请求归 hook 发：risk-methods.tsx 不许自己 import useModelTest、也不许写死端点；
//      - 390px 折行契约：结果行与卡片动作容器都带 min-w-0 / max-w-full / 断行类。
//
//   C. 行为（真实 useRiskAuditPage + 真实 renderRiskMethods，useModelTest 全替身）
//      - 一次渲染里有且只有两个 useModelTest 实例，两条方法互不影响；
//      - 点决策卡的「测试连通」→ endpoint=openai_decisions，点 OpenAI 卡 →
//        endpoint=openai_moderations；两者都带 stream:false、test_upstream_endpoint:true、
//        audit_log:true、与渠道测试同一个 timeout；模型走多选字段 models:[去空白后的模型名]
//        （本轮契约要求数组形，单模型也写成一元数组；单独带 model 算偏离契约）
//      - 未选齐渠道/模型（或 OpenAI 方法关着）→ 按钮 disabled、title 说明原因，
//        硬点也不发请求；
//      - 一条在飞不把另一条按灰；换掉渠道/模型后旧结果立刻不显示，A→B→A 也接不回旧绿灯；
//      - 换选中时旧请求还在飞：同一方法保持 disabled/在测（不许并发再打一条），旧结果与
//        提示一律丢弃（含“方法被关掉”的情形），另一条方法不受影响；
//      - 失败原因脱敏后才显示，空原因退回 connectivity.unknownError。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const raw = Object.fromEntries(LOCALES.map((name) => [
    name,
    fs.readFileSync(path.join(__dirname, '../public/locale', `${name}.json`), 'utf8'),
]));
const parsed = Object.fromEntries(LOCALES.map((name) => [name, JSON.parse(raw[name])]));
const at = (dictionary, key) => key.split('.').reduce((value, part) => value?.[part], dictionary);
const noop = () => {};

function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' && !Array.isArray(value) ? leafKeys(value, dotted) : [dotted];
    }).sort();
}
const placeholders = (value) => [...new Set([...String(value).matchAll(/\{([A-Za-z][\w]*)\s*[,}]/g)].map((match) => match[1]))].sort();
const hasToken = (className, token) => String(className).split(/\s+/).includes(token);
const readSource = (file) => fs.readFileSync(path.join(__dirname, '..', 'src', 'components', 'modules', 'risk-audit', file), 'utf8');

// 九个键是跨语言的契约：源码那边就是按这些名字取的（risk-methods / use-risk-audit-page）。
// 值逐条锁定，改文案必须两处一起改——和 channel-plan-locale.test.cjs 的 NEW_KEYS 同一套做法。
const CONNECTIVITY_KEYS = {
    test: ['测试连通', '測試連通', 'Test connection'],
    testing: ['测试中…', '測試中…', 'Testing…'],
    selectRequired: ['先选好渠道和模型', '先選好渠道和模型', 'Select a channel and model first'],
    openaiDisabled: [
        '先开启 OpenAI 审查，再选好渠道和模型',
        '先開啟 OpenAI 審查，再選好渠道和模型',
        'Turn on OpenAI moderation and select a channel and model first',
    ],
    success: ['连接成功', '連線成功', 'Connection successful'],
    failed: ['连接失败', '連線失敗', 'Connection failed'],
    unknownError: ['测试没有返回可用的结果', '測試沒有回傳可用的結果', 'The test returned no usable result'],
    actualPath: ['实际路径：{path}', '實際路徑：{path}', 'Actual path: {path}'],
    elapsed: ['{seconds} 秒', '{seconds} 秒', '{seconds}s'],
};
const BUTTON_WORD = { zh_hans: /测试连通/, zh_hant: /測試連通/, en: /Test connection/ };

// ── A. 词条 ─────────────────────────────────────────────────────────────────

test('A: riskAudit.connectivity 九个叶子键三语齐全，值逐条锁定', () => {
    for (const [key, expected] of Object.entries(CONNECTIVITY_KEYS)) {
        for (const [index, name] of LOCALES.entries()) {
            const value = at(parsed[name], `riskAudit.connectivity.${key}`);
            assert.equal(typeof value, 'string', `${name}: riskAudit.connectivity.${key} 必须是字符串`);
            assert.equal(value, expected[index], `${name}: riskAudit.connectivity.${key}`);
            assert.ok(value.trim(), `${name}: riskAudit.connectivity.${key} 不能是空白`);
        }
    }
    // 只多不少：这一层恰好是契约里的九个键；多一个键也要三语一起加、并在测试里写明。
    for (const name of LOCALES) {
        assert.deepEqual(
            Object.keys(at(parsed[name], 'riskAudit.connectivity')).sort(),
            Object.keys(CONNECTIVITY_KEYS).sort(),
            `${name}: connectivity 键集必须正好是这九个`,
        );
    }
});

test('A: connectivity 占位符三语一致（{path} 只在实际路径、{seconds} 只在耗时）', () => {
    for (const key of Object.keys(CONNECTIVITY_KEYS)) {
        const expected = placeholders(CONNECTIVITY_KEYS[key][0]);
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(at(parsed[name], `riskAudit.connectivity.${key}`)), expected,
                `${name}: connectivity.${key} 占位符`);
        }
    }
    assert.deepEqual(placeholders(at(parsed.zh_hans, 'riskAudit.connectivity.actualPath')), ['path']);
    assert.deepEqual(placeholders(at(parsed.zh_hans, 'riskAudit.connectivity.elapsed')), ['seconds']);
});

test('A: 全字典叶子键与占位符三语完全一致', () => {
    const expected = leafKeys(parsed.zh_hans);
    for (const name of LOCALES.slice(1)) {
        assert.deepEqual(leafKeys(parsed[name]), expected, `${name} 键集与 zh_hans 不一致`);
    }
    for (const key of expected) {
        const base = placeholders(at(parsed.zh_hans, key));
        for (const name of LOCALES.slice(1)) {
            assert.deepEqual(placeholders(at(parsed[name], key)), base, `${name}: ${key} 占位符不一致`);
        }
    }
});

test('A: 文件卫生：UTF-8 无 BOM、LF、单个结尾换行、2 空格缩进不重排', () => {
    for (const name of LOCALES) {
        const source = raw[name];
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${name}: 不许有 BOM`);
        assert.ok(source.endsWith('\n'), `${name}: 结尾要有换行`);
        assert.ok(!source.endsWith('\n\n'), `${name}: 只留一个结尾换行`);
        assert.ok(!source.includes('\r'), `${name}: 只许 LF，不许 CR`);
        assert.doesNotMatch(source, /[\t ]+\r?$/m, `${name}: 不许有行尾空白`);
        assert.ok(source.split('\n').length > 100, `${name}: 不要压成一行 JSON`);
        assert.equal(source, `${JSON.stringify(parsed[name], null, 2)}\n`,
            `${name}: 必须与 JSON.parse→stringify(2 空格)+LF 逐字节一致（只换词条，不重排格式）`);
    }
});

test('A: 决策卡 note 说清 /v1/decisions + 本卡测试按钮，不说成审查端点', () => {
    for (const name of LOCALES) {
        const note = at(parsed[name], 'riskAudit.decision.note');
        assert.match(note, /\/v1\/decisions/, `${name}: decision.note 要写决策方法走 /v1/decisions`);
        assert.match(note, /gpt-6-luna/, `${name}: decision.note 要给一个决策模型例子`);
        assert.match(note, BUTTON_WORD[name], `${name}: decision.note 要指到本卡的测试按钮`);
        assert.doesNotMatch(note, /\/v1\/moderations/, `${name}: decision.note 不能把审查端点写成决策端点`);
    }
});

test('A: OpenAI 卡 desc/footer 说清 /v1/moderations，且明确不是 /v1/responses 或 chat', () => {
    for (const name of LOCALES) {
        // 两段各管一事，不要求每句都重复同一组信息：
        //   desc   = 端点 + 模型例子（omni-moderation-latest）+ 指到本卡按钮；
        //   footer = 端点 + “不是 chat/responses” + 既有运维事实（顺序/429/费用 0，见下一个用例）。
        // footer 里再要求模型例子只会把一句短文案撑成重复话。
        for (const key of ['desc', 'footer']) {
            const copy = at(parsed[name], `riskAudit.openai.${key}`);
            assert.match(copy, /\/v1\/moderations/, `${name}: openai.${key} 要写 /v1/moderations`);
            assert.match(copy, /\/v1\/responses/, `${name}: openai.${key} 要点名它不是 /v1/responses`);
            assert.match(copy, /chat/i, `${name}: openai.${key} 要点名它不是 chat`);
            assert.doesNotMatch(copy, /\/v1\/decisions/, `${name}: openai.${key} 不能把决策端点写成审查端点`);
        }
        const desc = at(parsed[name], 'riskAudit.openai.desc');
        assert.match(desc, /omni-moderation-latest/, `${name}: openai.desc 要给一个审查模型例子（footer 不必重复）`);
        assert.match(desc, BUTTON_WORD[name], `${name}: openai.desc 要指到本卡的测试按钮`);
    }
});

test('A: 原有运维事实一条不少（24 KB / 2 秒 / sha256 缓存 1 小时 / 失败放行 / 顺序 / 费用 0 / 429）', () => {
    for (const name of LOCALES) {
        const note = at(parsed[name], 'riskAudit.decision.note');
        assert.match(note, /24 ?KB/, `${name}: note 仍要写取样 24 KB`);
        assert.match(note, /2 (秒|s\b)/, `${name}: note 仍要写 2 秒超时`);
        assert.match(note, /sha256/, `${name}: note 仍要写 sha256 指纹缓存`);
        assert.match(note, /1 (小时|小時|hour)/, `${name}: note 仍要写缓存 1 小时`);
        assert.match(note, /未审查|未審查|unaudited/, `${name}: note 仍要写失败按未审查放行`);

        const footer = at(parsed[name], 'riskAudit.openai.footer');
        assert.match(footer, /429/, `${name}: footer 仍要写超时/429 继续`);
        assert.match(footer, /本地规则|本地規則|local rules/, `${name}: footer 仍要写方法顺序（本地规则）`);
        assert.match(footer, /决策模型|決策模型|decision model/, `${name}: footer 仍要写方法顺序（决策模型）`);
        assert.match(footer, /0/, `${name}: footer 仍要写费用精确为 0`);
    }
});

test('A: 旧的示例按钮词条按历史键保留（回滚版本/缓存里的旧前端不断词）', () => {
    for (const key of ['sampleTest', 'sampleTestUnavailable']) {
        for (const name of LOCALES) {
            const value = at(parsed[name], `riskAudit.decision.${key}`);
            assert.equal(typeof value, 'string', `${name}: riskAudit.decision.${key} 必须保留`);
            assert.ok(value.trim(), `${name}: riskAudit.decision.${key} 不能是空白`);
        }
    }
});

test('A: 模型名例子只放进 note/desc/footer，既有禁词字段（systemone-audit-hints）不受影响', () => {
    const guarded = [
        'riskAudit.decision.channelTip',
        'riskAudit.openai.categoriesTip',
        'riskAudit.openai.categoriesHint',
        'riskAudit.noMethodRequired',
    ];
    for (const name of LOCALES) {
        for (const key of guarded) {
            assert.doesNotMatch(at(parsed[name], key), /gpt-6-luna|omni-moderation|https?:\/\//,
                `${name}: ${key} 是既有禁词字段，不许出现模型名/主机`);
        }
        // 「不是后端还没实现」「等接口」这类免责话也仍然不许出现（human-copy-audit 的红线）。
        assert.doesNotMatch(JSON.stringify(at(parsed[name], 'riskAudit')),
            /requestaudit|request_audit|not implemented|未实现|未實現|等接口|等介面/,
            `${name}: riskAudit 文案不许出现内部实现/免责措辞`);
    }
});

// ── B. 源码契约 ─────────────────────────────────────────────────────────────

test('B: 请求归 hook 发——TSX 不 import useModelTest、不写死端点', () => {
    const methods = readSource('risk-methods.tsx');
    assert.doesNotMatch(methods, /useModelTest/, 'risk-methods.tsx 不该自己发测试请求（动作在 hook 里）');
    assert.doesNotMatch(methods, /'(openai_decisions|openai_moderations)'/, '端点由 hook 决定，TSX 不写死');
    // 两个按钮都接到 hook 暴露的 run/disabled/title/testing（不是自己在组件里 setState 一套）。
    for (const method of ['decision', 'openai']) {
        assert.match(methods, new RegExp(`onClick=\\{connectivity\\.${method}\\.run\\}`), `${method}: 按钮要调 hook 的 run`);
        assert.match(methods, new RegExp(`disabled=\\{connectivity\\.${method}\\.disabled\\}`), `${method}: disabled 要来自 hook`);
        assert.match(methods, new RegExp(`title=\\{connectivity\\.${method}\\.disabledTitle \\|\\| undefined\\}`),
            `${method}: 点不动时要说明原因（title）`);
        assert.match(methods, new RegExp(`connectivity\\.${method}\\.testing \\? t\\('connectivity\\.testing'\\) : t\\('connectivity\\.test'\\)`),
            `${method}: 按钮文案要在测试/空闲之间切换`);
    }
});

test('B: 390px 折行契约：结果行与动作容器都能断行（路径是无空格长串）', () => {
    const methods = readSource('risk-methods.tsx');

    const success = methods.match(/<p className="([^"]+)">\s*<CircleCheck[^>]*\/>\s*<span className="([^"]+)">\{t\('connectivity\.success'\)\}/);
    assert.ok(success, '成功结果行要在（绿勾 + success + 实际路径 + 耗时）');
    for (const token of ['min-w-0', 'max-w-full', 'flex-wrap']) {
        assert.ok(hasToken(success[1], token), `成功结果行容器要有 ${token}`);
    }
    const pathSpan = methods.match(/className="([^"]+)"[^>]*>\{t\('connectivity\.actualPath'/);
    assert.ok(pathSpan, '实际路径那一格要在');
    assert.ok(hasToken(pathSpan[1], 'break-all'), '实际路径要 break-all（/v1/decisions/xxx 没有空格可断）');

    const failure = methods.match(/<p role="alert" className="([^"]+)">[\s\S]{0,800}?<\/p>/);
    assert.ok(failure, '失败结果行要在（role="alert"）');
    for (const token of ['min-w-0', 'max-w-full']) {
        assert.ok(hasToken(failure[1], token), `失败结果行容器要有 ${token}`);
    }
    assert.match(failure[0], /break-words/, '失败原因要 break-words（脱敏后的文本可能很长）');

    const note = methods.match(/className="([^"]*)"[^>]*>\{t\('decision\.note'\)\}/);
    assert.ok(note, '决策卡 note 要在');
    assert.ok(hasToken(note[1], 'break-words'), 'decision.note 要 break-words，390px 下才不会被长 URL 顶宽');

    const actionRows = [...methods.matchAll(/className="flex min-w-0 max-w-full flex-wrap items-center gap-2"/g)];
    assert.equal(actionRows.length, 2, '两张卡的「测试按钮 + 开关」容器都要 flex-wrap（长文案换行而不是撑宽卡片）');
});

// ── C. 行为：真实 hook + 真实组件，useModelTest 全替身 ───────────────────────

const ChannelType = { OpenAIChat: 0, OpenAIResponse: 1, Anthropic: 2, Gemini: 3, OpenAIEmbedding: 5, CustomOpenAIChat: 6, SystemOne: 7, OpenAIDecisions: 8, OpenAIModeration: 9 };
const channelTestHelpers = load('src/lib/channel-test.ts', { '@/api/endpoints/channel': { ChannelType } });
const CHANNELS = [
    { id: 12, name: 'decisions fixture', enabled: true, selected_models: ['gpt-6-luna'], probe_model: '' },
    { id: 15, name: 'second fixture', enabled: true, selected_models: ['gpt-6-luna', 'other-model'], probe_model: '' },
    { id: 34, name: 'moderation fixture', enabled: true, selected_models: ['omni-moderation-latest'], probe_model: '' },
];

/** 翻译替身：回的是 key（断言就说 key），带参数时把参数拼回去——{path}/{seconds} 才验得到。 */
const t = (key, params) => (params ? `${key} ${Object.values(params).map((value) => String(value)).join(' ')}` : key);

/** 轻量 hook 实现（与 channel-test-ui.test.cjs 同源）：
 *  useState / useRef / useMemo / useEffect / useLayoutEffect 都在，两个 effect 同用一套
 *  deps 语义（只有 deps 变了才重跑）——换渠道/模型后旧结果作废就靠这个 effect。 */
function hooks(onPassStart) {
    let slots = [];
    let cursor = 0;
    let effects = [];
    // useEffect / useLayoutEffect 用同一套 deps 调度：React 的规矩是「deps 变了才重跑」。
    // 源码的作废逻辑走 useCommitSyncEffect（浏览器里 = useLayoutEffect，Node/SSR 里 = useEffect），
    // 两个都必须真的调度，否则「旧结果作废」这一层整个测不到。
    const scheduleEffect = (fn, deps) => {
        const index = cursor++;
        if (!slots[index] || !deps || deps.some((value, i) => !Object.is(value, slots[index].deps[i]))) {
            slots[index] = { deps };
            effects.push(fn);
        }
    };
    const react = {
        useState(initial) {
            const index = cursor++;
            if (!slots[index]) slots[index] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[index];
            return [slot.value, (next) => { slot.value = typeof next === 'function' ? next(slot.value) : next; }];
        },
        useRef(initial) { return react.useState(() => ({ current: initial }))[0]; },
        useMemo(fn) { return fn(); },
        useEffect: scheduleEffect,
        useLayoutEffect: scheduleEffect,
    };
    return {
        react,
        render(fn) {
            cursor = 0; effects = []; onPassStart?.();
            let tree = fn();
            for (const effect of effects) effect();
            cursor = 0; effects = []; onPassStart?.();
            tree = fn();
            for (const effect of effects) effect();
            return tree;
        },
    };
}

/**
 * useModelTest 替身：像 TanStack 一样「每次渲染返新句柄、状态按调用位置累积」。
 * 两条方法各自一格：mutate 的调用记在那一次渲染的实例上，data/isPending 跨渲染留着。
 */
function modelTestBridge() {
    const passes = [];
    const states = [];
    const calls = [];
    const slotOf = (index) => states[index] ?? (states[index] = { data: undefined, isPending: false, isError: false, error: null, variables: undefined });
    return {
        calls,
        passes,
        useModelTest() {
            const index = passes.length;
            const slot = slotOf(index);
            passes.push({ index });
            return {
                mutate(request, callbacks) {
                    calls.push({ index, request, callbacks });
                    slot.isPending = true;
                    slot.variables = request;
                },
                mutateAsync(request, callbacks) {
                    calls.push({ index, request, callbacks });
                    slot.isPending = true;
                    slot.variables = request;
                    return Promise.resolve(slot.data);
                },
                reset() { slot.data = undefined; slot.isError = false; slot.isPending = false; },
                get data() { return slot.data; },
                get isPending() { return slot.isPending; },
                get isError() { return slot.isError; },
                get error() { return slot.error; },
                get variables() { return slot.variables; },
            };
        },
        startPass() { passes.length = 0; },
        settle(index, payload) {
            const slot = slotOf(index);
            slot.data = payload;
            slot.isPending = false;
            for (const call of calls.filter((item) => item.index === index)) call.callbacks?.onSuccess?.(payload);
        },
        fail(index, error) {
            const slot = slotOf(index);
            slot.isError = true;
            slot.error = error;
            slot.isPending = false;
            for (const call of calls.filter((item) => item.index === index)) call.callbacks?.onError?.(error);
        },
    };
}

// request-audit.ts 的依赖替身（同 request-audit-save-guard.test.cjs：纯函数用真货，四个 hook 用替身）。
function auditMocks() {
    return {
        react: { useMemo: (fn) => fn() },
        '@tanstack/react-query': {
            useQuery: () => ({ data: undefined, isLoading: false }),
            useMutation: () => ({ mutate: noop, mutateAsync: async () => ({}), isPending: false }),
            useQueryClient: () => ({ invalidateQueries: noop }),
        },
        '../client': { apiClient: { get: async () => null, post: async () => null, delete: async () => null } },
        './setting': { useSettingList: () => ({ data: [], isLoading: false }) },
    };
}

function walk(node, visit) {
    if (Array.isArray(node)) { node.forEach((child) => walk(child, visit)); return; }
    if (!node || typeof node !== 'object') return;
    visit(node);
    for (const value of Object.values(node.props ?? {})) walk(value, visit);
}
function collect(node, predicate) {
    const found = [];
    walk(node, (item) => { if (predicate(item)) found.push(item); });
    return found;
}
function text(node) {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return Array.isArray(node) ? node.map(text).join('') : text(node.props?.children);
}
// 只展开 Card（纯函数、无 hook）：行内结果挂在 Card 的 children 里，不展开就看不到。
function expandCards(node) {
    if (Array.isArray(node)) return node.map(expandCards);
    if (!node || typeof node !== 'object') return node;
    if (typeof node.type === 'function' && node.type.name === 'Card') return expandCards(node.type(node.props));
    return { ...node, props: { ...node.props, children: expandCards(node.props?.children) } };
}
const CONNECTIVITY_BUTTON = (node) => node.type === 'button' && /^connectivity\.(test|testing)$/.test(text(node));

function pageHarness(configOverrides = {}) {
    const rawConfig = JSON.stringify({
        enabled: true,
        scope: 'global',
        channel_id: 12,
        channel_ids: [],
        model: '  gpt-6-luna  ',
        threshold: 0,
        rules: [],
        openai: null,
        ...configOverrides,
    });
    const config = JSON.parse(rawConfig);
    const bridge = modelTestBridge();
    const hookHarness = hooks(() => bridge.startPass());
    const toasts = [];
    const saves = [];
    const requestAudit = {
        ...load('src/api/endpoints/request-audit.ts', auditMocks()),
        useRequestAuditSetting: () => ({ raw: rawConfig, config, error: null, isLoading: false }),
        useRequestAuditRecords: () => ({ data: { items: [], total: 0 }, isLoading: false }),
        useRequestAuditCost: () => ({ data: { rows: [] }, isLoading: false }),
        useReleaseRequestAuditPolicyBlock: () => ({ mutate: noop }),
    };
    const mocks = {
        react: hookHarness.react,
        'next-intl': { useTranslations: () => t },
        '@/api/endpoints/request-audit': requestAudit,
        '@/api/endpoints/model': { useModelTest: () => bridge.useModelTest() },
        '@/lib/channel-test': channelTestHelpers,
        '@/api/endpoints/setting': {
            useSetSetting: () => ({ isPending: false, mutate: (payload, callbacks) => saves.push({ payload, callbacks }) }),
        },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [], isLoading: false }) },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: CHANNELS.map((channel) => ({ raw: channel })) }) },
        '@/components/common/Toast': {
            toast: {
                success: (message, options) => toasts.push({ kind: 'success', message, options }),
                error: (message, options) => toasts.push({ kind: 'error', message, options }),
                warning: noop,
                info: noop,
            },
        },
        '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/components/modules/user/components/ui-bits': { HelpTip: 'HelpTip', Checkbox: 'Checkbox', btn: '' },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (channel) => channel.selected_models ?? [] },
        '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
        'lucide-react': new Proxy({}, { get: (_, name) => name }),
        './channel-multiselect': { ChannelMultiSelect: 'ChannelMultiSelect' },
    };
    const { useRiskAuditPage } = load('src/components/modules/risk-audit/use-risk-audit-page.tsx', mocks);
    const { renderRiskMethods } = load('src/components/modules/risk-audit/risk-methods.tsx', mocks);

    let state;
    let tree;
    const select = (placeholder) => collect(tree, (node) => node.type === 'SearchableSelect' && node.props?.placeholder === placeholder)[0];
    return {
        bridge,
        toasts,
        saves,
        config,
        state: () => state,
        tree: () => tree,
        pageText: () => text(expandCards(tree)),
        render() {
            state = hookHarness.render(() => useRiskAuditPage());
            tree = renderRiskMethods(state);
            return tree;
        },
        cardActions(titleKey) {
            const card = collect(tree, (node) => node.props?.title === titleKey)[0];
            assert.ok(card, `卡片 ${titleKey} 没渲染出来`);
            return card.props.actions;
        },
        decisionButton() { return this.button('decision.title'); },
        openaiButton() { return this.button('openai.title'); },
        /** 卡片动作区的「测试连通」按钮（断言找不到时报清楚是哪张卡，而不是后面 .props 报 undefined）。 */
        button(titleKey) {
            const node = collect(this.cardActions(titleKey), CONNECTIVITY_BUTTON)[0];
            assert.ok(node, `${titleKey} 的连通性测试按钮没找到`);
            return node;
        },
        /** 卡片头部的总开关（两个卡片各一颗，按卡片定位，不靠顺序）。 */
        cardSwitch(titleKey) {
            const node = collect(this.cardActions(titleKey), (item) => item.type === 'Switch')[0];
            assert.ok(node, `${titleKey} 的总开关没找到`);
            return node;
        },
        openaiSwitch() { return this.cardSwitch('openai.title'); },
        /** 按 placeholder 定位卡片里的下拉（'decision.pickChannel' / 'openai.pickModel' …）。 */
        picker(placeholder) {
            const node = select(placeholder);
            assert.ok(node, `下拉没找到：${placeholder}`);
            return node;
        },
        channelSelect() { return this.picker('decision.pickChannel'); },
        modelSelect() { return this.picker('decision.pickModel'); },
    };
}

const DECISIONS_ONLY = { openai: null };
const BOTH_METHODS = { openai: { channel_id: 34, model: ' omni-moderation-latest ', category_thresholds: {} } };

test('C: 一次渲染里正好两个 useModelTest 实例，两条方法各发各的端点', () => {
    const page = pageHarness(BOTH_METHODS);
    page.render();
    assert.equal(page.bridge.passes.length, 2, '两条方法各持一份 useModelTest（pending/结果互不影响）');

    const decision = page.decisionButton();
    const openai = page.openaiButton();
    assert.ok(decision && openai, '两张卡都要有「测试连通」按钮');
    assert.equal(text(decision), 'connectivity.test', '空闲态文案是 connectivity.test');
    assert.equal(decision.props.disabled, false, '渠道+模型选齐了就该能点');
    assert.equal(openai.props.disabled, false, 'OpenAI 方法开着且选齐，就该能点');

    decision.props.onClick();
    openai.props.onClick();
    assert.equal(page.bridge.calls.length, 2, '两次点击各发一条请求');

    const [first, second] = page.bridge.calls;
    assert.notEqual(first.index, second.index, '两条方法用的是不同的 useModelTest 实例');

    assert.equal(first.request.endpoint, 'openai_decisions', '决策卡必须走 /v1/decisions 那条端点');
    assert.equal(second.request.endpoint, 'openai_moderations', 'OpenAI 卡必须走 /v1/moderations 那条端点');

    for (const call of [first, second]) {
        assert.equal(call.request.test_upstream_endpoint, true, '必须是一次真实上游请求');
        assert.equal(call.request.stream, false, '审查/决策都是非流式：必须显式 stream:false');
        assert.equal(call.request.audit_log, true, '测试记录要进审查日志（audit_log:true）');
        assert.equal(call.request.timeout_seconds, channelTestHelpers.DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
            '超时用渠道测试同一个常量，不另设一套');
        assert.equal(call.request.timeout_seconds, 180);
        assert.equal(typeof call.request.channel_id, 'number', 'channel_id 必须是数字');
        // 本轮契约要求模型走多选字段 models（数组，和渠道测试同一套形状）：单模型也写成一元数组，
        // 不再带单数 model。这里钉的是「契约有没有被遵守」，不是「后端收不收单数」——
        // 两种字段接口都接受，所以发错了也不会报错，只会默默偏离契约，正是需要测试兜住的地方。
        assert.ok(Array.isArray(call.request.models) && call.request.models.length === 1,
            `契约要求 models 数组（即使只有一条），实际：${JSON.stringify(call.request.models)}`);
        assert.equal('model' in call.request, false, '契约要求 models 数组，不该再带单数字段 model');
        assert.deepEqual(call.request.models, [call.request.models[0].trim()], 'models 里的模型名要去空白');
    }
    assert.equal(first.request.channel_id, 12);
    assert.deepEqual(first.request.models, ['gpt-6-luna'], '配置里带空白的模型，发出去要去空白');
    assert.equal(second.request.channel_id, 34);
    assert.deepEqual(second.request.models, ['omni-moderation-latest']);
});

test('C: 一条在飞不把另一条按灰（按钮各自 locked/testing）', () => {
    const page = pageHarness(BOTH_METHODS);
    page.render();
    page.decisionButton().props.onClick();
    page.render();
    const decision = page.decisionButton();
    const openai = page.openaiButton();
    assert.equal(decision.props.disabled, true, '在测的那条要锁住，防重复提交');
    assert.equal(text(decision), 'connectivity.testing', '在测时按钮文案换成 connectivity.testing');
    assert.equal(openai.props.disabled, false, '另一条不受影响');
    assert.equal(text(openai), 'connectivity.test');
    assert.equal(page.bridge.calls.length, 1, '锁住的按钮再点也不该重复发');
    page.decisionButton().props.onClick();
    assert.equal(page.bridge.calls.length, 1);
});

test('C: 未选齐渠道/模型 → disabled + title 说明，硬点也不发请求', () => {
    const noModel = pageHarness({ ...DECISIONS_ONLY, model: '' });
    noModel.render();
    const decision = noModel.decisionButton();
    assert.equal(decision.props.disabled, true, '模型没选不能测');
    assert.equal(decision.props.title, 'connectivity.selectRequired', 'title 要说先选渠道和模型');
    decision.props.onClick();
    assert.equal(noModel.bridge.calls.length, 0, '没选齐时点也不许发请求');

    const noChannel = pageHarness({ ...DECISIONS_ONLY, channel_id: 0 });
    noChannel.render();
    assert.equal(noChannel.decisionButton().props.disabled, true, '渠道没选不能测');
    noChannel.decisionButton().props.onClick();
    assert.equal(noChannel.bridge.calls.length, 0);
});

test('C: OpenAI 方法关着 → disabled + title 要人先打开，硬点也不发请求', () => {
    const page = pageHarness(DECISIONS_ONLY);
    page.render();
    const openai = page.openaiButton();
    assert.equal(openai.props.disabled, true, 'OpenAI 方法关着时不能测');
    assert.equal(openai.props.title, 'connectivity.openaiDisabled', 'title 要说先开启 OpenAI 审查并选好渠道和模型');
    openai.props.onClick();
    assert.equal(page.bridge.calls.length, 0);

    // 开着但模型空：同一把闸门，换一句话（selectRequired）。
    const openaiNoModel = pageHarness({ openai: { channel_id: 34, model: '  ', category_thresholds: {} } });
    openaiNoModel.render();
    assert.equal(openaiNoModel.openaiButton().props.disabled, true);
    assert.equal(openaiNoModel.openaiButton().props.title, 'connectivity.selectRequired');
});

test('C: 成功后行内与 toast 都说成功、实际路径与耗时（路径取真实 upstream_path）', () => {
    const page = pageHarness(DECISIONS_ONLY);
    page.render();
    page.decisionButton().props.onClick();
    const call = page.bridge.calls[0];
    page.bridge.settle(call.index, {
        results: [{ success: true, model: 'gpt-6-luna', duration_ms: 1234, upstream_path: '/v1/decisions/CONNECTIVITYMARKER' }],
        summary: { total: 1, success: 1, failed: 0, duration_ms: 1234 },
    });
    page.render();
    const rendered = page.pageText();
    assert.match(rendered, /connectivity\.success/, '行内要有成功那一行');
    assert.match(rendered, /connectivity\.actualPath \/v1\/decisions\/CONNECTIVITYMARKER/,
        '实际路径要用真实 upstream_path（已脱敏成 pathname）');
    assert.match(rendered, /connectivity\.elapsed 1\.23/, '耗时按两位小数秒显示（1234ms → 1.23）');
    const last = page.toasts.at(-1);
    assert.equal(last.kind, 'success');
    assert.equal(last.message, 'connectivity.success');
    assert.match(last.options?.description ?? '', /connectivity\.actualPath/, 'toast 描述里也带实际路径');
});

test('C: 成功但没有 upstream_path → 退回这条方法的固定端点，不编路径', () => {
    const page = pageHarness(BOTH_METHODS);
    page.render();
    page.openaiButton().props.onClick();
    page.bridge.settle(page.bridge.calls[0].index, { results: [{ success: true, duration_ms: 320 }] });
    page.render();
    assert.match(page.pageText(), /connectivity\.actualPath \/v1\/moderations/, '拿不到真实路径时退回 /v1/moderations');
    assert.match(page.pageText(), /connectivity\.elapsed 0\.32/);
});

test('C: 失败原因脱敏后才显示；空原因退回 connectivity.unknownError', () => {
    const page = pageHarness(DECISIONS_ONLY);
    page.render();
    page.decisionButton().props.onClick();
    page.bridge.settle(page.bridge.calls[0].index, {
        results: [{ success: false, error: 'upstream 400 from https://secret.example/v1/decisions key=sk-abcdef' }],
    });
    page.render();
    const rendered = page.pageText();
    assert.match(rendered, /connectivity\.failed/, '失败那一行要有');
    assert.doesNotMatch(rendered, /secret\.example|sk-abcdef/, '失败原因里的主机/凭据必须脱敏');
    assert.equal(page.toasts.at(-1).kind, 'error');
    assert.equal(page.toasts.at(-1).message, 'connectivity.failed');

    const blank = pageHarness(DECISIONS_ONLY);
    blank.render();
    blank.decisionButton().props.onClick();
    blank.bridge.settle(blank.bridge.calls[0].index, { results: [{ success: false, error: '   ' }] });
    blank.render();
    assert.match(blank.pageText(), /connectivity\.unknownError/, '结果里没给原因时要说「没有可用的结果」，不能空着');

    const thrown = pageHarness(DECISIONS_ONLY);
    thrown.render();
    thrown.decisionButton().props.onClick();
    thrown.bridge.fail(thrown.bridge.calls[0].index, { message: '' });
    thrown.render();
    assert.match(thrown.pageText(), /connectivity\.unknownError/, '请求本身报错且没带 message 时也用同一句');
});

test('C: 换掉渠道/模型后旧结果立刻不显示，A→B→A 也接不回旧绿灯', () => {
    const page = pageHarness(DECISIONS_ONLY);
    page.render();
    page.decisionButton().props.onClick();
    page.bridge.settle(page.bridge.calls[0].index, {
        results: [{ success: true, duration_ms: 500, upstream_path: '/v1/decisions/CONNECTIVITYMARKER' }],
    });
    page.render();
    assert.match(page.pageText(), /CONNECTIVITYMARKER/, '先要有绿灯');

    // A → B：换渠道（顺带清空模型）
    page.channelSelect().props.onValueChange('15');
    page.render();
    assert.doesNotMatch(page.pageText(), /CONNECTIVITYMARKER/, '换了渠道就不能再显示上一轮的结果');
    assert.equal(page.decisionButton().props.disabled, true, '换渠道后模型也清了，按钮回到不可点');

    // B → A：选回同一个模型、再换回同一个渠道——旧绿灯也不能接回来
    page.modelSelect().props.onValueChange('gpt-6-luna');
    page.render();
    page.channelSelect().props.onValueChange('12');
    page.render();
    page.modelSelect().props.onValueChange('gpt-6-luna');
    page.render();
    assert.equal(page.state().connectivity.decision.result, null, 'A→B→A 之后不该还挂着上一轮结果');
    assert.doesNotMatch(page.pageText(), /CONNECTIVITYMARKER/, 'A→B→A 也不能把旧绿灯显示回来');
});

test('C: 换选中时旧请求还在飞——同一方法保持不可点/在测，另一条不受影响；回来的旧结果不采信', () => {
    const page = pageHarness(BOTH_METHODS);
    page.render();
    page.decisionButton().props.onClick();
    const stale = page.bridge.calls[0];
    page.render();
    assert.equal(text(page.decisionButton()), 'connectivity.testing', '刚点完就是在测');

    // 快照换了（渠道 + 模型），但旧请求还没回来：这条方法不能装成“可以点了”。
    page.channelSelect().props.onValueChange('15');
    page.render();
    page.modelSelect().props.onValueChange('gpt-6-luna');
    page.render();
    const decision = page.decisionButton();
    assert.equal(decision.props.disabled, true, '旧请求还在飞，换了选中也不许放开按钮（否则会并发再打一条）');
    assert.equal(text(decision), 'connectivity.testing', '请求没回来就还是在测');
    const openai = page.openaiButton();
    assert.equal(openai.props.disabled, false, '另一条方法不受影响（它没有在飞）');
    assert.equal(text(openai), 'connectivity.test');
    assert.equal(page.toasts.length, 0, '换选中本身不该冒提示');

    // 旧请求现在才回来：快照已经变了，结果与提示都作废。
    page.bridge.settle(stale.index, {
        results: [{ success: true, duration_ms: 900, upstream_path: '/v1/decisions/STALEMARKER' }],
    });
    page.render();
    assert.doesNotMatch(page.pageText(), /STALEMARKER/, '过期结果不许落到界面上');
    assert.equal(page.toasts.length, 0, '过期结果也不许弹 toast');
    assert.equal(page.decisionButton().props.disabled, false, '旧请求结束后（当前选中已选齐）按钮要恢复');
    assert.equal(text(page.decisionButton()), 'connectivity.test');
});

test('C: 方法关掉再打开（含选回同一渠道/模型）不采信关掉前的旧结果', () => {
    const page = pageHarness(BOTH_METHODS);
    page.render();
    page.openaiButton().props.onClick();
    const stale = page.bridge.calls[0];
    page.render();

    // 请求还没回来就把 OpenAI 方法关掉：按钮灰着、title 说明要先打开。
    page.openaiSwitch().props.onCheckedChange(false);
    page.render();
    assert.equal(page.openaiButton().props.disabled, true, '方法关着时按钮不可点');
    assert.equal(page.openaiButton().props.title, 'connectivity.openaiDisabled');

    // 旧请求现在才回来：作废，不写结果也不 toast。
    page.bridge.settle(stale.index, {
        results: [{ success: true, duration_ms: 100, upstream_path: '/v1/moderations/OFFMARKER' }],
    });
    page.render();
    assert.doesNotMatch(page.pageText(), /OFFMARKER/, '关掉期间不许显示旧结果');
    assert.equal(page.toasts.length, 0, '关掉是主动操作，不该给旧结果报喜');

    // 再打开并选回同一渠道/模型（快照又回到原样）：旧绿灯也不能被捡回来。
    page.openaiSwitch().props.onCheckedChange(true);
    page.render();
    page.picker('openai.pickChannel').props.onValueChange('34');
    page.render();
    page.picker('openai.pickModel').props.onValueChange('omni-moderation-latest');
    page.render();
    assert.equal(page.openaiButton().props.disabled, false, '选齐了就该能重新点');
    assert.doesNotMatch(page.pageText(), /OFFMARKER/, 'A→关→A 也不能把上一轮的旧绿灯捡回来');
    assert.equal(page.state().connectivity.openai.result, null, '重新选齐之后也不该挂着旧结果');
});
