// Run from web/: node --test tests/channel-plan-form.test.cjs
//
// 表单侧「绑定方案」多选（src/components/modules/channel/form/AccessPlansField.tsx）
// 与新建载荷（createPayload.ts）的方案字段口径。
//
// 覆盖：
//   1 多选真渲染：空清单、未绑定、已选计数、勾/取消勾写回归一化后的升序去重数组
//   2 清单里没出现的已绑定 ID 不许被静默清掉（方案被隐藏 / 清单还在路上）
//   3 新建载荷：空就一个键都不发（存量逐键断言不变），有就发排序去重的 access_plan_ids
//   4 草稿导入（粘贴导入）永远不绑方案；草稿合并保留已选方案
//   5 Form.tsx 摆放：桌面「限流策略 + 绑定方案」成组贴着限流卡，手机端独立可见
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const jsxRuntime = {
    jsx: (type, props) => ({ type, props }),
    jsxs: (type, props) => ({ type, props }),
    Fragment: 'Fragment',
};
const read = (rel) => fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
const tWithValues = (ns) => (key, values) => (values && Object.keys(values).length
    ? `${key}(${JSON.stringify(values)})`
    : key);

const apiTypes = load('src/api/endpoints/channel/hooks/types.ts');
const planUtils = load('src/components/modules/channel/channel-plan-utils.ts', {
    '@/api/endpoints/channel/hooks/types': apiTypes,
});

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

/** 渲染 AccessPlansField，返回元素树与写回记录。 */
function renderField({ plans, formData, loading = false }) {
    const writes = [];
    const { useAccessPlansField } = load('src/components/modules/channel/form/AccessPlansField.tsx', {
        'react/jsx-runtime': jsxRuntime,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: plans, isLoading: loading }) },
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        '@/api/endpoints/channel/hooks/types': apiTypes,
    });
    const { accessPlansField } = useAccessPlansField({
        formData,
        onFormDataChange: (next) => writes.push(next),
        t: tWithValues('channel.form'),
        idPrefix: 'new-channel',
        channelId: undefined,
    });
    const options = collect(accessPlansField, (node) => node.type === 'button')
        .map((node) => ({ label: text(node), title: node.props.title, pressed: node.props['aria-pressed'], node }));
    return { tree: accessPlansField, body: text(accessPlansField), options, writes };
}

// 方案清单故意让「显示序」与「ID 升序」不一致（3 排在最前、1 排在最后）：
// 存储回去的 ID 按数值升序，不跟着显示序走。
const catalog = [
    { id: 3, slug: 'team', display_name: 'Team', sort: 0, enabled: true, member_channel_ids: [] },
    { id: 1, slug: 'pro', display_name: 'Pro', sort: 2, enabled: true, member_channel_ids: [7] },
    { id: 2, slug: 'vip', display_name: '', sort: 1, enabled: false, member_channel_ids: [] },
];
const baseForm = (extra = {}) => ({ name: 'ch', type: 0, priority: 5, access_plan_ids: [], ...extra });

test('多选真渲染：方案清单为空时只说暂无可选方案，不画任何选项', () => {
    const view = renderField({ plans: [], formData: baseForm() });
    assert.match(view.body, /accessPlansEmpty/);
    assert.doesNotMatch(view.body, /accessPlansUnbound|accessPlansCount/);
    assert.deepEqual(view.options, []);
    assert.match(view.body, /accessPlans/, '标题始终在');
});

test('多选真渲染：清单还在加载时只说标题，不闪「暂无可选方案」', () => {
    const view = renderField({ plans: [], formData: baseForm(), loading: true });
    assert.equal(view.body, 'accessPlans');
    assert.deepEqual(view.options, []);
});

test('多选真渲染：没绑任何档说「未绑定」，绑了就报已选个数', () => {
    assert.match(renderField({ plans: catalog, formData: baseForm() }).body, /accessPlansUnbound/);
    const bound = renderField({ plans: catalog, formData: baseForm({ access_plan_ids: [3, 1] }) });
    assert.match(bound.body, /accessPlansCount\(\{"count":2\}\)/, '计数按归一化后的档数');
    assert.doesNotMatch(bound.body, /accessPlansUnbound/);
});

test('多选真渲染：选项按方案展示序排（sort 再 id），文案用显示名否则 slug', () => {
    const view = renderField({ plans: catalog, formData: baseForm() });
    // 显示序：3(sort 0) → 2(sort 1) → 1(sort 2)；存储序是另一回事（下面几条专测）
    assert.deepEqual(view.options.map((option) => option.label), ['Team', 'vip', 'Pro']);
    assert.deepEqual(view.options.map((option) => option.title), ['Team', 'vip', 'Pro']);
    assert.deepEqual(view.options.map((option) => option.pressed), [false, false, false]);
});

test('多选真渲染：勾选写回按 ID 数值升序（不跟显示序），别的字段原样带走', () => {
    const first = renderField({ plans: catalog, formData: baseForm() });
    const team = first.options.find((option) => option.label === 'Team');
    assert.equal(team.pressed, false);
    team.node.props.onClick();
    assert.equal(first.writes.length, 1);
    assert.deepEqual(first.writes[0].access_plan_ids, [3], '只勾了 3 号');
    assert.equal(first.writes[0].name, 'ch');
    assert.equal(first.writes[0].priority, 5);

    // 再勾「排最后、ID 最小」的 1 号：存的必须是 [1, 3]，不能是显示序（3 先出现）
    const second = renderField({ plans: catalog, formData: baseForm({ access_plan_ids: [3] }) });
    const pro = second.options.find((option) => option.label === 'Pro');
    pro.node.props.onClick();
    assert.deepEqual(second.writes.at(-1).access_plan_ids, [1, 3]);
});

test('多选真渲染：取消勾选只摘掉那一档', () => {
    const view = renderField({ plans: catalog, formData: baseForm({ access_plan_ids: [1, 2] }) });
    assert.deepEqual(view.options.map((option) => option.pressed), [false, true, true], '2、1 已勾');
    const vip = view.options.find((option) => option.label === 'vip');
    vip.node.props.onClick();
    assert.deepEqual(view.writes.at(-1).access_plan_ids, [1]);
});

test('多选真渲染：清单里没出现的已绑定 ID 原样留住，且仍按 ID 升序合并', () => {
    // 1 号方案被隐藏（或清单还在路上）：它必须留住，且不许被排到新勾的 3 号后面
    const hidden = catalog.filter((plan) => plan.id !== 1);
    const view = renderField({ plans: hidden, formData: baseForm({ access_plan_ids: [1] }) });
    const team = view.options.find((option) => option.label === 'Team');
    team.node.props.onClick();
    assert.deepEqual(view.writes.at(-1).access_plan_ids, [1, 3]);
});

// ---------------------------------------------------------------------------
// 新建载荷
// ---------------------------------------------------------------------------

const mocks = {
    '@/api/endpoints/channel': apiTypes,
    '@/api/endpoints/channel/hooks/types': apiTypes,
    '@/lib/model-aliases': load('src/lib/model-aliases.ts'),
    '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
};
const payloads = load('src/components/modules/channel/createPayload.ts', {
    ...mocks,
    './channel-plan-utils': planUtils,
});
const FROZEN_KEYS = [
    'anthropic_context_1m', 'auto_sync', 'base_urls', 'channel_proxy', 'cloak', 'custom_header',
    'custom_model', 'disable_circuit_breaker', 'discovered_models', 'enabled', 'key_select_strategy',
    'keys', 'match_regex', 'max_concurrent', 'model', 'model_mapping', 'name', 'openai_chat_path',
    'openai_embeddings_path', 'openai_images_path', 'openai_models_path', 'param_override', 'priority',
    'probe_daily_cap', 'probe_enabled', 'probe_max_failures', 'probe_model', 'proxy', 'queue_size',
    'queue_timeout_ms', 'race_delay_ms', 'race_key_concurrency', 'race_mode', 'rpm_limit',
    'selected_models', 'thinking_to_content', 'tpm_limit', 'type',
];

test('新建载荷：初始表单一个方案都没绑，载荷里就一个 access_plan_ids 键都没有', () => {
    const form = payloads.createInitialChannelFormData(31);
    assert.deepEqual(form.access_plan_ids, []);
    const payload = payloads.buildCreateChannelPayload(form);
    assert.equal(Object.hasOwn(payload, 'access_plan_ids'), false);
    assert.deepEqual(Object.keys(payload).sort(), FROZEN_KEYS, '存量载荷逐键不变（capabilities 也不发）');
});

test('新建载荷：绑了方案就发排序去重的正整数 ID，键集只多这一个', () => {
    const form = payloads.createInitialChannelFormData();
    form.access_plan_ids = [3, 1, 1, 0, -2, 2.5];
    const payload = payloads.buildCreateChannelPayload(form);
    assert.deepEqual(payload.access_plan_ids, [1, 3]);
    assert.deepEqual(Object.keys(payload).sort(), [...FROZEN_KEYS, 'access_plan_ids'].sort());
});

test('草稿导入创建：粘贴导入永远不绑方案，草稿合并也不碰已选方案', () => {
    const draft = { id: 'd', type: 2, name: 'Imported', baseUrl: 'https://example.com', keys: ['sk-fixture-plan-1234'],
        selectedModels: [], discoveredModels: [], issues: [], sourceLines: [1], revision: 0, nameSource: 'explicit', probeKeyIndex: 0, protocolInferred: false };
    const created = payloads.buildCreatePayloadFromDraft(draft, 31);
    assert.equal(Object.hasOwn(created, 'access_plan_ids'), false, '草稿导入不替用户决定绑定');
    const prev = { ...payloads.createInitialChannelFormData(31), access_plan_ids: [2] };
    const merged = payloads.mergeDraftIntoFormData(prev, draft);
    assert.deepEqual(merged.access_plan_ids, [2], '合并草稿不能清掉已选方案');
});

// ---------------------------------------------------------------------------
// 摆放（源码结构，非渲染）
// ---------------------------------------------------------------------------

test('源码结构：桌面父栅格给「分组」与「限流卡」同宽（手机 col-span-4、桌面各 6/12）', () => {
    const form = read('src/components/modules/channel/Form.tsx');
    assert.match(form, /import\s*\{\s*useAccessPlansField\s*\}\s*from '\.\/form\/AccessPlansField'/);
    assert.match(form, /const \{ accessPlansField, plans, plansLoaded \} = useAccessPlansField\(context\);/);
    assert.equal((form.match(/useAccessPlansField\(/g) ?? []).length, 1);
    assert.match(form, /useModelMappingCatalog\(context, plans, plansLoaded, models\)/);

    // 桌面档那个 4/8/12 父栅格：子项统一 col-span-4（手机整行）、lg:col-span-6（桌面半行）。
    // 分组和限流卡都是它的直接子项，于是两者同宽；列宽只由父级授予，子项不自带 colspan。
    const gridAt = form.indexOf('<div className={cn("grid grid-cols-4 md:grid-cols-8 lg:grid-cols-12 gap-4');
    assert.ok(gridAt > 0, '桌面档父栅格必须是 4 / 8 / 12 三档');
    const gridOpen = form.slice(gridAt, form.indexOf('}>', gridAt));
    for (const token of ['grid-cols-4', 'md:grid-cols-8', 'lg:grid-cols-12', '[&>*]:col-span-4', 'lg:[&>*]:col-span-6']) {
        assert.ok(gridOpen.includes(token), `父栅格缺 ${token}`);
    }
    assert.ok(!/\[&>\*\]:(?:[a-z0-9-]+:)*col-span-(?:8|12)/.test(gridOpen),
        '子项不许再被授予 8 / 12 轨（会把限流卡拉成整行、分组只剩半行）');

    const groupFieldAt = form.indexOf('{keyStrategyField}');
    const desktopBadgeAt = form.indexOf('{accessPlansField}', groupFieldAt);
    assert.ok(groupFieldAt > gridAt && desktopBadgeAt > groupFieldAt, '桌面档分组字段相邻');
    assert.ok(!form.slice(groupFieldAt, desktopBadgeAt).includes('</div>'), '策略与绑定方案在同一个分组容器里');
    const groupOpenAt = form.lastIndexOf('<div className="space-y-4">', groupFieldAt);
    assert.ok(groupOpenAt > gridAt, '分组容器本身就是父栅格的直接子项');
    assert.ok(!form.slice(gridAt, groupOpenAt).includes('{gateCard}'), '限流卡不许排在分组前面');
    // 分组必须先闭合，限流卡才是它的平级兄弟（中间只允许空白 + 一个 </div>）
    const desktopBadgeEnd = desktopBadgeAt + '{accessPlansField}'.length;
    const gateAt = form.indexOf('{gateCard}', desktopBadgeEnd);
    assert.ok(gateAt > desktopBadgeEnd, '整组排在限流卡前面');
    assert.match(form.slice(desktopBadgeEnd, gateAt), /^\s*<\/div>\s*$/, '限流卡必须是分组的平级节点，不是包在分组里');

    const mobileAt = form.indexOf('<form id={formId}');
    const mobileBadgeAt = form.indexOf('{accessPlansField}', mobileAt);
    const firstSectionAt = form.indexOf('<MobileSection', mobileAt);
    assert.ok(mobileAt > 0 && mobileBadgeAt > mobileAt, '手机档也渲染绑定方案');
    assert.ok(mobileBadgeAt < firstSectionAt, '手机档独立可见，不塞进折叠的 MobileSection 里');
});

test('Type 7/8/9 都能加入、取消和重绑 SVIP，未列出的原绑定不丢失', () => {
    const plans = [{ id: 9, slug: 'svip', display_name: 'SVIP', enabled: true, member_channel_ids: [2] }];
    for (const type of [7, 8, 9]) {
        let formData = baseForm({ type, access_plan_ids: [12] });
        for (const expected of [[9, 12], [12], [9, 12]]) {
            const view = renderField({ plans, formData });
            const svip = view.options.find(({ label }) => label === 'SVIP');
            assert.ok(svip && !svip.node.props.disabled);
            svip.node.props.onClick();
            formData = view.writes.at(-1);
            assert.deepEqual(formData.access_plan_ids, expected);
            assert.equal(formData.type, type);
        }
    }
});

test('新建决策渠道：仅有效的别名开关和完整绑定增加两个键，空数组不扩展载荷', () => {
    const form = { ...payloads.createInitialChannelFormData(), type: 8, model_mapping: { '决策/gpt-6-luna': 'gpt-6-luna' },
        selected_models: ['gpt-6-luna'], access_plan_ids: [9], model_mapping_alias_only: ['失效', '决策/gpt-6-luna'] };
    const body = payloads.buildCreateChannelPayload(form);
    assert.deepEqual(Object.keys(body).sort(), [...FROZEN_KEYS, 'access_plan_ids', 'model_mapping_alias_only'].sort());
    assert.deepEqual(body.model_mapping_alias_only, ['决策/gpt-6-luna']);
    assert.deepEqual(body.access_plan_ids, [9]);
    assert.deepEqual(body.selected_models, ['gpt-6-luna']);
    assert.deepEqual(Object.keys(payloads.buildCreateChannelPayload({ ...form, access_plan_ids: [], model_mapping_alias_only: [] })).sort(), FROZEN_KEYS);
});
