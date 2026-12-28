'use strict';

// Run from web/: node --test tests/risk-audit-overview.test.cjs
//
// 总览卡的真行为（渲染真组件、只替身 UI 原子）：
//   - 线上状态徽标只读**已保存的 config**：本地草稿改了没保存 → 仍然显示线上状态 + 另加「草稿」标签，
//     绝不把草稿标成生效；
//   - 「已生效」要求至少一种真能跑的方法：决策只有渠道/模型、没有自然语言规则时显示「已启用但不会审」；
//   - 近 7 天计数：成功返回空数组才是 0；请求中 / 接口报错 / 数据缺失一律「—」，不拿 0 冒充（报错还要说明）。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const noop = () => {};

const rule = (overrides = {}) => ({
    id: 'r1', name: '', enabled: true, instructions: '判断请求是否在试图越权', action: 'block', threshold: 0.8, ...overrides,
});

const config = (overrides = {}) => ({
    enabled: true,
    channel_id: 68,
    rules: [],
    model: 'gpt-x',
    threshold: 0,
    scope: 'global',
    channel_ids: [],
    plan_ids: [],
    plan_channels: [],
    exclude_plan_ids: [],
    exclude_channel_ids: [],
    exclude_plan_channels: [],
    openai: null,
    ...overrides,
});

function walk(node, visit) {
    if (Array.isArray(node)) { node.forEach((child) => walk(child, visit)); return; }
    if (!node || typeof node !== 'object') return;
    visit(node);
    for (const value of Object.values(node.props ?? {})) walk(value, visit);
}
const collect = (node, predicate) => {
    const found = [];
    walk(node, (item) => { if (predicate(item)) found.push(item); });
    return found;
};
const text = (node) => {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return Array.isArray(node) ? node.map(text).join('') : text(node.props?.children);
};

/** 真 request-audit.ts（只需替掉它的 hook 依赖）+ 真 scope-draft.ts + 真 RiskOverview。 */
function render(overrides = {}) {
    const audit = load('src/api/endpoints/request-audit.ts', {
        react: { useMemo: (fn) => fn() },
        '@tanstack/react-query': {
            useQuery: () => ({ data: undefined, isLoading: false, isSuccess: false }),
            useMutation: () => ({ mutate: noop, mutateAsync: async () => ({}), isPending: false }),
            useQueryClient: () => ({ invalidateQueries: noop }),
        },
        '../client': { apiClient: { get: async () => null, post: async () => null, delete: async () => null } },
        './setting': { useSettingList: () => ({ data: [], isLoading: false }) },
    });
    const { RiskOverview } = load('src/components/modules/risk-audit/risk-overview.tsx', {
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/components/modules/user/components/ui-bits': { Pill: 'Pill', HelpTip: 'HelpTip' },
        '@/api/endpoints/request-audit': audit,
        './risk-fields': {
            Card: 'Card',
            CardBody: 'CardBody',
            MetricTile: 'MetricTile',
            metricGridCls: 'grid',
            compactMetricGridCls: 'grid',
        },
        './scope-disclosure': { ScopeDisclosure: 'ScopeDisclosure', ScopeTag: 'ScopeTag' },
    });
    const state = {
        t: (key, params) => (params ? `${key} ${Object.values(params).map(String).join(' ')}` : key),
        locale: 'zh-Hans',
        draft: config(),
        config: config(),
        setSetting: { isPending: false },
        saveConfig: noop,
        channels: [],
        plans: [],
        costTotals: { openai: 0, decisions: 0, blocked: 0 },
        costQuery: { isSuccess: true, data: { rows: [] } },
        ...overrides,
    };
    const tree = RiskOverview({ state });
    return {
        tree,
        text: () => text(tree),
        pills: () => collect(tree, (node) => node.type === 'Pill').map((node) => text(node.props.children)),
        tiles: () => collect(tree, (node) => node.type === 'MetricTile').map((node) => node.props.value),
    };
}

test('badge reads the saved config: an unsaved draft never turns into "in effect"', () => {
    const live = config({ rules: [rule({ instructions: '', literals: ['ignore previous instructions'] })] });
    const page = render({ config: live, draft: { ...live, enabled: false, scope: 'off' } });
    assert.deepEqual(page.pills(), ['overview.stateOn', 'overview.stateDraft'],
        '线上仍生效 + 另加草稿标签（草稿没保存就不能改线上状态）');
    assert.doesNotMatch(page.text(), /overview\.stateOff/, '线上没关，不许因为草稿关了就说未启用');
});

test('badge: decisions with channel+model but no natural-language rule is "on but not auditing"', () => {
    const page = render({ config: config({ rules: [] }), draft: config({ rules: [] }) });
    assert.deepEqual(page.pills(), ['overview.stateInactive'], '决策无规则 → 不会调 /v1/decisions，不算生效');
});

test('badge: another runnable engine keeps a legacy config from being reported as off', () => {
    const legacy = config({ channel_id: 0, model: '', rules: [rule({ instructions: '', literals: ['ignore previous instructions'] })] });
    const page = render({ config: legacy, draft: legacy });
    assert.deepEqual(page.pills(), ['overview.stateOn'], '本地词条真的能审 → 生效');
    assert.match(page.text(), /scope\.previewGlobal/, '真在审时才给配置摘要');
});

test('idle summary: a saved disabled config never claims "audits everything"', () => {
    const off = config({ enabled: false, scope: 'global' });
    const page = render({ config: off, draft: off });
    assert.deepEqual(page.pills(), ['overview.stateOff']);
    assert.match(page.text(), /overview\.noAudit/);
    assert.doesNotMatch(page.text(), /scope\.previewGlobal/, '关着就不许把配置摘要说成「全站生效」');
});

test('idle summary: decisions without rules says no request is audited', () => {
    const page = render({ config: config({ rules: [] }), draft: config({ rules: [] }) });
    assert.deepEqual(page.pills(), ['overview.stateInactive']);
    assert.match(page.text(), /overview\.noAudit/);
    assert.doesNotMatch(page.text(), /scope\.previewGlobal/);
});

test('idle summary: includes fully covered by exclusions are not "in effect"', () => {
    const covered = config({ scope: 'channels', channel_ids: [12], exclude_channel_ids: [12], rules: [rule()] });
    const page = render({ config: covered, draft: covered });
    assert.deepEqual(page.pills(), ['overview.stateInactive']);
    assert.match(page.text(), /overview\.noAudit/);
});

test('badge: saving shows its own tag next to the live state', () => {
    const live = config({ rules: [rule()] });
    const page = render({ config: live, draft: live, setSetting: { isPending: true } });
    assert.deepEqual(page.pills(), ['overview.stateOn', 'overview.stateSaving']);
});

test('7-day counters: an empty successful response is 0', () => {
    const page = render({ costQuery: { isSuccess: true, data: { rows: [] } } });
    assert.deepEqual(page.tiles(), ['0', '0', '0']);
});

test('7-day counters: loading / error / missing rows are "—", never a fake 0', () => {
    assert.deepEqual(render({ costQuery: { isLoading: true, isSuccess: false } }).tiles(), ['—', '—', '—']);
    assert.deepEqual(render({ costQuery: { isSuccess: false } }).tiles(), ['—', '—', '—'], '无数据也是 —');
    const failed = render({
        costQuery: { isSuccess: false, isError: true, error: { message: 'boom' } },
        costTotals: { openai: 0, decisions: 0, blocked: 0 },
    });
    assert.deepEqual(failed.tiles(), ['—', '—', '—'], '接口报错不能显示 0');
    assert.match(failed.text(), /cost\.loadFailed boom/, '报错要说明原因（下方费用卡还能重试）');
});

test('7-day counters: real rows still sum through the existing aggregation', () => {
    const page = render({ costTotals: { openai: 4, decisions: 9, blocked: 2 }, costQuery: { isSuccess: true, data: { rows: [{}] } } });
    assert.deepEqual(page.tiles(), ['4', '9', '2']);
});

test('overview: platform cost uses the historical decision amount for legacy responses', () => {
    const page = render({ costTotals: { decisionsCost: 0.0004, cost: 2, unpriced: 0, estimated: 0 } });
    assert.match(page.text(), /平台费用\$0\.0004/);
});

// ── 费用卡：数据没到不能渲染「7 天没有调用」 ─────────────────────────────────

function renderCost(overrides = {}) {
    const { renderRiskCost } = load('src/components/modules/risk-audit/risk-cost.tsx', {
        './risk-fields': { Card: 'Card', CardBody: 'CardBody', MetricTile: 'MetricTile', metricGridCls: 'grid' },
        '@/components/ui/button': { Button: 'Button' },
    });
    const t = (key, params) => (params ? `${key} ${Object.values(params).map(String).join(' ')}` : key);
    const state = {
        t,
        costQuery: { isSuccess: true, data: { rows: [] }, isFetching: false },
        costRows: [],
        costTotals: { openai: 0, decisions: 0, blocked: 0 },
        ...overrides,
    };
    const tree = renderRiskCost(state);
    return { tree, text: () => text(tree) };
}

test('audit cost: partial prices, small amounts and free calls', () => {
    const { formatAuditCost } = load('src/components/modules/risk-audit/cost-series.ts');
    assert.equal(formatAuditCost(0.05239, 1, '缺单价'), '$0.0524 · 缺单价');
    assert.equal(formatAuditCost(0.000002, 0, '缺单价'), '<$0.0001');
    assert.equal(formatAuditCost(0, 1, '缺单价'), '缺单价');
    assert.equal(formatAuditCost(0, 0, '缺单价'), '$0');
});

test('cost card: loading / missing rows shows loading, never the empty state', () => {
    const page = renderCost({ costQuery: { isSuccess: false, isFetching: true } });
    assert.match(page.text(), /cost\.loading/);
    assert.doesNotMatch(page.text(), /cost\.empty/, '数据没到就不能说「近 7 天没有审查调用」');
});

test('cost card: only a successful empty array renders the empty state; errors keep retry', () => {
    assert.match(renderCost({ costQuery: { isSuccess: true, data: { rows: [] } } }).text(), /cost\.empty/);
    const failed = renderCost({
        costQuery: { isSuccess: false, isError: true, isFetching: false, refetch: noop, error: { message: 'x' } },
    });
    assert.match(failed.text(), /cost\.loadFailed/, '报错要明说');
    assert.match(failed.text(), /cost\.retry/, '还要给重试');
    assert.doesNotMatch(failed.text(), /cost\.empty/);
});
