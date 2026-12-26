// Run from web/: node --test tests/channel-plan-edit-diff.test.cjs
//
// 渠道详情弹窗（CardContent.tsx）的方案绑定三段口径：
//   初始值   打开编辑就要带上 access_plan_ids（否则一保存就把绑定当 0 清掉）
//   刷新     视图页期间渠道快照变了（探测开关会改它；列表每 30 秒轮询），点「编辑」要带最新绑定
//   增量提交 只有真改了才发；显式 [] 是「解绑全部」，必须发得出去
//
// 这里真跑 CardContent：手写 hooks + jsx 替身，拿到它交给 ChannelForm 的 formData，
// 再调 onSubmit 读 useUpdateChannel 收到的载荷。断言的是行为，不是源码文本。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const jsxRuntime = {
    jsx: (type, props) => ({ type, props }),
    jsxs: (type, props) => ({ type, props }),
    Fragment: 'Fragment',
};
const tWithValues = (ns) => (key, values) => (values && Object.keys(values).length
    ? `${key}(${JSON.stringify(values)})`
    : key);

/** 手写 hooks：状态跨 render 保留，effect 只在依赖变化时跑（和 React 一致）。 */
function reactHarness() {
    const slots = [];
    const queuedEffects = [];
    let cursor = 0;
    const react = {
        useState(initial) {
            const i = cursor++;
            if (i >= slots.length) slots[i] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[i];
            return [slot.value, (next) => { slot.value = typeof next === 'function' ? next(slot.value) : next; }];
        },
        useRef(initial) {
            const i = cursor++;
            if (i >= slots.length) slots[i] = { current: initial };
            return slots[i];
        },
        useMemo(fn, deps) {
            const i = cursor++;
            const d = deps ?? [];
            if (!slots[i] || d.some((value, j) => !Object.is(value, slots[i].deps[j]))) slots[i] = { deps: d, value: fn() };
            return slots[i].value;
        },
        useCallback(fn) { return fn; },
        useEffect(fn, deps) {
            const i = cursor++;
            const d = deps ?? [];
            if (!slots[i] || d.some((value, j) => !Object.is(value, slots[i].deps[j]))) {
                slots[i] = { deps: d };
                queuedEffects.push(fn);
            }
        },
    };
    return {
        react,
        render(Component, props) {
            cursor = 0;
            queuedEffects.length = 0;
            Component(props);
            for (const effect of queuedEffects.splice(0)) effect();
            cursor = 0;
            queuedEffects.length = 0;
            const tree = Component(props);
            for (const effect of queuedEffects.splice(0)) effect();
            return tree;
        },
    };
}

function walk(node, visit) {
    if (Array.isArray(node)) return node.forEach((child) => walk(child, visit));
    if (!node || typeof node !== 'object') return;
    visit(node);
    walk(node.props?.children, visit);
}

function collect(tree, predicate) {
    const found = [];
    walk(tree, (node) => { if (predicate(node)) found.push(node); });
    return found;
}

function text(node) {
    if (node === null || node === undefined || typeof node === 'boolean') return '';
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(text).join('');
    return text(node.props?.children);
}

const apiTypes = load('src/api/endpoints/channel/hooks/types.ts');
const modelAliases = load('src/lib/model-aliases.ts');
const channelUtils = load('src/components/modules/channel/channel-utils.ts', {
    '@/api/endpoints/channel': apiTypes,
    '@/lib/model-aliases': modelAliases,
});
const planUtils = load('src/components/modules/channel/channel-plan-utils.ts', {
    '@/api/endpoints/channel/hooks/types': apiTypes,
});
const formHelpers = load('src/components/modules/channel/form/helpers.ts', {
    '@/api/endpoints/channel': apiTypes,
    '@/api/endpoints/channel/hooks/types': apiTypes,
});

const metrics = () => ({ formatted: { value: '0', unit: '' } });
const stats = () => ({
    request_count: metrics(), total_token: metrics(), total_cost: metrics(),
    request_success: metrics(), request_failed: metrics(),
    input_token: metrics(), output_token: metrics(), input_cost: metrics(),
    output_cost: metrics(), wait_time: metrics(),
});

function channelFixture(extra = {}) {
    return {
        id: 7,
        name: 'Upstream',
        type: 0,
        enabled: true,
        priority: 0,
        max_concurrent: 0,
        rpm_limit: 0,
        tpm_limit: 0,
        queue_size: 0,
        queue_timeout_ms: 0,
        key_select_strategy: 0,
        disable_circuit_breaker: false,
        race_mode: false,
        race_key_concurrency: 2,
        race_delay_ms: 0,
        base_urls: [{ url: 'https://example.com', delay: 0 }],
        keys: [{ id: 11, channel_id: 7, enabled: true, channel_key: 'sk-fixture-diff-1234', status_code: 0, last_use_time_stamp: 0, total_cost: 0, remark: '' }],
        model: 'gpt-4o',
        custom_model: '',
        discovered_models: [],
        selected_models: ['gpt-4o'],
        anthropic_context_1m: false,
        thinking_to_content: false,
        capabilities: [],
        probe_enabled: false,
        probe_daily_cap: 0,
        probe_max_failures: 0,
        probe_model: '',
        proxy: false,
        custom_header: [],
        cloak: { mode: 'auto', profile_id: 0, shape: '' },
        channel_proxy: '',
        param_override: '',
        match_regex: '',
        openai_chat_path: '',
        openai_models_path: '',
        openai_embeddings_path: '',
        openai_images_path: '',
        model_mapping: {},
        access_plan_ids: [],
        stats: {},
        circuit_tripped: false,
        circuit_remaining_seconds: 0,
        circuit_open_keys: 0,
        ...extra,
    };
}

function makeHarness() {
    const hooks = reactHarness();
    const closed = [];
    const update = {
        writes: [],
        isPending: false,
        mutate(variables, callbacks) { this.writes.push({ variables, callbacks }); },
    };
    const remove = { isPending: false, mutate() {} };
    const { CardContent } = load('src/components/modules/channel/CardContent.tsx', {
        react: hooks.react,
        'react/jsx-runtime': jsxRuntime,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/api/endpoints/channel': {
            ...apiTypes,
            useUpdateChannel: () => update,
            useDeleteChannel: () => remove,
        },
        '@/api/endpoints/channel/hooks/types': apiTypes,
        '@/components/ui/morphing-dialog': {
            MorphingDialogTitle: 'MorphingDialogTitle',
            MorphingDialogDescription: 'MorphingDialogDescription',
            MorphingDialogClose: 'MorphingDialogClose',
            useMorphingDialog: () => ({ setIsOpen: (open) => closed.push(open) }),
        },
        '@/components/animate-ui/primitives/animate/tabs': { Tabs: 'Tabs', TabsContents: 'TabsContents', TabsContent: 'TabsContent' },
        '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
        'next-intl': { useTranslations: (ns) => tWithValues(ns) },
        '@/hooks/useIsMobile': { useIsMobile: () => false },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/badge': { Badge: 'Badge' },
        '@/components/common/SafeText': { MonoSafeText: 'MonoSafeText', SafeText: 'SafeText' },
        './Form': {
            ChannelForm: 'ChannelForm',
            normalizeBaseUrlForChannelType: formHelpers.normalizeBaseUrlForChannelType,
        },
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' '), formatMoney: () => ({ formatted: { value: '0', unit: '' } }) },
        './audit/ModelAuditList': { ModelAuditList: 'ModelAuditList' },
        './CircuitList': { CircuitList: 'CircuitList' },
        './ChannelProbeToggle': { ChannelProbeToggle: 'ChannelProbeToggle' },
        './ProbeHistoryList': { ProbeHistoryList: 'ProbeHistoryList' },
        './channel-utils': channelUtils,
        './channel-plan-utils': planUtils,
        '@/lib/model-aliases': modelAliases,
        '@/lib/logger': { logger: { log() {}, error() {} } },
    });
    const render = (channel) => hooks.render(CardContent, { channel, stats: stats() });
    const formOf = (tree) => {
        const form = collect(tree, (node) => node.type === 'ChannelForm')[0];
        assert.ok(form, 'CardContent 必须渲染 ChannelForm');
        return form;
    };
    const editButton = (tree) => {
        const button = collect(tree, (node) => node.type === 'Button' && text(node) === 'actions.edit')[0];
        assert.ok(button, '视图页必须有一个「编辑」按钮');
        return button;
    };
    const submit = (tree) => {
        formOf(tree).props.onSubmit({ preventDefault() {} });
        return update.writes.at(-1)?.variables;
    };
    return { render, formOf, editButton, submit, update, closed };
}

const plans = (form) => form.props.formData.access_plan_ids;

test('初始值：打开编辑就带 channel.access_plan_ids（不是等用户勾）', () => {
    const h = makeHarness();
    const tree = h.render(channelFixture({ access_plan_ids: [2, 1] }));
    assert.deepEqual([...plans(h.formOf(tree))].sort((a, b) => a - b), [1, 2]);
});

test('初始值：老响应没有这个字段时按「没绑」起步，但绝不是 undefined', () => {
    const h = makeHarness();
    const channel = channelFixture();
    delete channel.access_plan_ids;
    const tree = h.render(channel);
    assert.deepEqual(plans(h.formOf(tree)), []);
});

test('增量提交：绑定没改就一个键都不发（含 access_plan_ids），其余字段原样不动', () => {
    const h = makeHarness();
    const tree = h.render(channelFixture({ access_plan_ids: [1, 2] }));
    assert.deepEqual(h.submit(tree), { id: 7, expected_revision: 0 }, '未改动的保存只发 id 和 CAS 版本');
});

test('增量提交：老渠道（字段缺失）不改绑定也不能顺手解绑', () => {
    const h = makeHarness();
    const channel = channelFixture();
    delete channel.access_plan_ids;
    const tree = h.render(channel);
    const payload = h.submit(tree);
    assert.equal(Object.hasOwn(payload, 'access_plan_ids'), false);
    assert.deepEqual(payload, { id: 7, expected_revision: 0 });
});

test('增量提交：勾选顺序不同不算改动（samePlanIds 归一化）', () => {
    const h = makeHarness();
    const tree = h.render(channelFixture({ access_plan_ids: [1, 2] }));
    h.formOf(tree).props.onFormDataChange({ ...h.formOf(tree).props.formData, access_plan_ids: [2, 1] });
    const payload = h.submit(h.render(channelFixture({ access_plan_ids: [1, 2] })));
    assert.equal(Object.hasOwn(payload, 'access_plan_ids'), false);
});

test('增量提交：新加一档发排序去重的完整集合', () => {
    const h = makeHarness();
    const first = h.render(channelFixture({ access_plan_ids: [2] }));
    h.formOf(first).props.onFormDataChange({ ...h.formOf(first).props.formData, access_plan_ids: [3, 2] });
    const payload = h.submit(h.render(channelFixture({ access_plan_ids: [2] })));
    assert.deepEqual(payload.access_plan_ids, [2, 3]);
    assert.deepEqual(Object.keys(payload).sort(), ['access_plan_ids', 'expected_revision', 'id']);
});

test('增量提交：全部解绑要显式发 []（后端才清得掉）', () => {
    const h = makeHarness();
    const first = h.render(channelFixture({ access_plan_ids: [2, 3] }));
    h.formOf(first).props.onFormDataChange({ ...h.formOf(first).props.formData, access_plan_ids: [] });
    const payload = h.submit(h.render(channelFixture({ access_plan_ids: [2, 3] })));
    assert.equal(Object.hasOwn(payload, 'access_plan_ids'), true);
    assert.deepEqual(payload.access_plan_ids, []);
});

test('刷新：视图页期间渠道快照换了绑定，点「编辑」要带最新值', () => {
    const h = makeHarness();
    h.render(channelFixture({ access_plan_ids: [1] }));
    // 列表每 30 秒轮询 / 详情重新拉取：channel prop 换成新对象，state 不会自己重跑初始值
    const refreshed = h.render(channelFixture({ access_plan_ids: [4, 3] }));
    h.editButton(refreshed).props.onClick();
    const editing = h.render(channelFixture({ access_plan_ids: [4, 3] }));
    assert.deepEqual([...plans(h.formOf(editing))].sort((a, b) => a - b), [3, 4]);
    assert.deepEqual(h.submit(editing), { id: 7, expected_revision: 0 }, '刷新后原样保存也不该被当成改动');
});

test('#93 先加入 SVIP；仅改开关、改名、清空映射不重写绑定和底模', () => {
    const key = '决策/gpt-6-luna';
    const base = channelFixture({ id: 93, type: 8, model: 'gpt-6-luna', selected_models: ['gpt-6-luna'],
        access_plan_ids: [4], model_mapping: { [key]: 'gpt-6-luna' } });
    const edit = (channel, patch) => {
        const h = makeHarness();
        const initial = h.render(channel);
        h.editButton(initial).props.onClick();
        const { formData, onFormDataChange } = h.formOf(h.render(channel)).props;
        assert.deepEqual(formData.model_mapping_alias_only, channel.model_mapping_alias_only ?? []);
        onFormDataChange({ ...formData, ...patch });
        return h.submit(h.render(channel));
    };
    assert.deepEqual(edit(base, { access_plan_ids: [9, 4] }), { id: 93, expected_revision: 0, access_plan_ids: [4, 9] });
    const bound = { ...base, access_plan_ids: [4, 9] };
    assert.deepEqual(edit(bound, { model_mapping_alias_only: [key] }), { id: 93, expected_revision: 0, model_mapping_alias_only: [key] });
    const checked = { ...bound, model_mapping_alias_only: [key] };
    assert.deepEqual(edit(checked, { model_mapping_alias_only: [] }), { id: 93, expected_revision: 0, model_mapping_alias_only: [] });
    const changed = { model_mapping: { approval: 'gpt-6-luna' }, model_mapping_alias_only: ['approval'] };
    assert.deepEqual(edit(checked, changed), { id: 93, expected_revision: 0, ...changed });
    assert.deepEqual(edit(checked, { model_mapping: {} }), { id: 93, expected_revision: 0, model_mapping: {}, model_mapping_alias_only: [] });
});

test('映射顺序无关；轮询不会引起旧值回写，取消后再次打开按最新快照回填', () => {
    const h = makeHarness();
    const old = channelFixture({ model_mapping: { a: 'x', b: 'y' }, model_mapping_alias_only: ['a', 'b'] });
    const next = channelFixture({ model_mapping: { b: 'z' }, model_mapping_alias_only: ['b'] });
    h.editButton(h.render(old)).props.onClick();
    const { onFormDataChange } = h.formOf(h.render(old)).props;
    onFormDataChange((prev) => ({ ...prev, model_mapping: { b: 'y', a: 'x' }, model_mapping_alias_only: ['b', 'a'] }));
    assert.deepEqual(h.submit(h.render(old)), { id: 7, expected_revision: 0 });
    assert.deepEqual(h.submit(h.render(next)), { id: 7, expected_revision: 0 });
    h.formOf(h.render(next)).props.onCancel();
    h.editButton(h.render(next)).props.onClick();
    const reopened = h.render(next);
    assert.deepEqual(h.formOf(reopened).props.formData.model_mapping, { b: 'z' });
    assert.deepEqual(h.formOf(reopened).props.formData.model_mapping_alias_only, ['b']);
    assert.deepEqual(h.submit(reopened), { id: 7, expected_revision: 0 });
});
