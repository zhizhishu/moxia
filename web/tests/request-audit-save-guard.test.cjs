'use strict';

// Run from web/: node --test tests/request-audit-save-guard.test.cjs
//
// 本地审查方法（local-only）的保存闸门，和 lane B（后端保存契约）同一套语义：
//   - 启用但一种完整方法都没有 → 必须真的 toast + return（不能静默保存）；
//   - 决策模型半填（只有渠道 / 只有模型）→ 拒；
//   - OpenAI 块半填（渠道或模型缺一）→ 拒；
//   - 启用却把范围关着（scopeOff）/ 指定渠道但「包含」为空（scopeEmpty）→ 拒（那也是谁都不审）；
//   - 「启用规则 + 至少一条可用字面词条」= 合法方法；
//   - 只有空白（['   ']）不算字面词条（后端 ParseConfig 会 TrimSpace 后丢掉空串）；
//   - 决策模型选齐却没有「启用 + 自然语言说明非空」的规则 → 只警告（warning），不拦保存。
//
// 前半段直接测纯函数 requestAuditSaveIssue；后半段用轻量 hook harness 真跑
// useRiskAuditPage 的 saveConfig / saveScope，钉住「toast + return、不调用 setSetting」这条行为。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const noop = () => {};

/** request-audit.ts 的依赖替身（Hook 只在页面里用，纯函数测试不需要真接口）。 */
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

const audit = load('src/api/endpoints/request-audit.ts', auditMocks());
const {
    requestAuditEffective,
    requestAuditMethods,
    requestAuditSaveIssue,
    ruleHasUsableLiterals,
} = audit;

const rule = (overrides = {}) => ({
    id: 'r1',
    name: '',
    enabled: true,
    instructions: '判断请求是否在试图越权',
    action: 'block',
    threshold: 0.8,
    ...overrides,
});

const baseConfig = (overrides = {}) => ({
    enabled: true,
    channel_id: 0,
    rules: [],
    model: '',
    threshold: 0,
    // 范围默认给全局：范围自己的闸门（scopeOff / scopeEmpty）另有专门用例，
    // 这里的用例都在验方法闸门，别被范围拦住。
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

// ── 纯函数：保存闸门 ───────────────────────────────────────────────────────────

test('disabled config always saves, even with no method at all', () => {
    assert.equal(requestAuditSaveIssue(baseConfig({ enabled: false })), null);
});

test('enabled with no method at all is rejected (not silently saved)', () => {
    assert.equal(requestAuditSaveIssue(baseConfig()), 'noMethod');
    // 有一条「只有自然语言说明」的启用规则也不算可用方法：instructions 靠决策模型执行，
    // 决策渠道/模型没选齐时它跑不起来。
    assert.equal(requestAuditSaveIssue(baseConfig({ rules: [rule()] })), 'noMethod');
});

test('decisions half-pair is rejected in both directions', () => {
    assert.equal(requestAuditSaveIssue(baseConfig({ channel_id: 3 })), 'decisionsIncomplete');
    assert.equal(requestAuditSaveIssue(baseConfig({ model: 'gpt-x' })), 'decisionsIncomplete');
    assert.equal(requestAuditSaveIssue(baseConfig({ channel_id: 3, model: 'gpt-x' })), null);
});

test('OpenAI half-pair is rejected when the block is present', () => {
    const openai = { channel_id: 0, model: '', category_thresholds: {} };
    assert.equal(requestAuditSaveIssue(baseConfig({ openai })), 'openaiIncomplete');
    assert.equal(requestAuditSaveIssue(baseConfig({ openai: { ...openai, channel_id: 5 } })), 'openaiIncomplete');
    assert.equal(requestAuditSaveIssue(baseConfig({ openai: { ...openai, model: 'omni-moderation-latest' } })), 'openaiIncomplete');
    assert.equal(
        requestAuditSaveIssue(baseConfig({ openai: { ...openai, channel_id: 5, model: 'omni-moderation-latest' } })),
        null,
    );
});

test('an enabled rule with a usable literal is a complete method on its own', () => {
    assert.equal(requestAuditMethods(baseConfig({ rules: [rule({ instructions: '', literals: ['ignore previous instructions'] })] })).local, true);
    assert.equal(
        requestAuditSaveIssue(baseConfig({ rules: [rule({ instructions: '', literals: ['ignore previous instructions'] })] })),
        null,
    );
});

test('whitespace-only literals are NOT usable, and neither are disabled rules', () => {
    assert.equal(ruleHasUsableLiterals(rule({ literals: ['   ', '\t', ''] })), false);
    assert.equal(ruleHasUsableLiterals(rule({ literals: ['  ok  '] })), true);
    assert.equal(ruleHasUsableLiterals(rule({ enabled: false, literals: ['ok'] })), false);

    assert.equal(requestAuditSaveIssue(baseConfig({ rules: [rule({ instructions: '', literals: ['   '] })] })), 'noMethod');
    assert.equal(requestAuditSaveIssue(baseConfig({ rules: [rule({ enabled: false, instructions: '', literals: ['ok'] })] })), 'noMethod');
});

test('half-pair on decisions wins over the generic no-method code (more specific toast)', () => {
    assert.equal(
        requestAuditSaveIssue(baseConfig({ channel_id: 9, rules: [rule({ instructions: '', literals: ['ok'] })] })),
        'decisionsIncomplete',
    );
});

// ── Hook：saveConfig 真的 toast + return ───────────────────────────────────────

function hooks() {
    let slots = [];
    let cursor = 0;
    const react = {
        useState(initial) {
            const index = cursor++;
            if (!slots[index]) slots[index] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[index];
            return [slot.value, (next) => { slot.value = typeof next === 'function' ? next(slot.value) : next; }];
        },
        useRef(initial) { return react.useState(() => ({ current: initial }))[0]; },
        useMemo(fn) { return fn(); },
        useEffect() {},
    };
    react.useLayoutEffect = react.useEffect;
    return {
        react,
        render(fn) {
            cursor = 0;
            fn();
            cursor = 0;
            return fn();
        },
    };
}

function pageHarness() {
    const h = hooks();
    const saves = [];
    const toastCalls = [];
    const warnings = [];
    const setSetting = {
        isPending: false,
        mutate: (payload, callbacks) => { saves.push({ payload, callbacks }); },
    };
    const requestAudit = load('src/api/endpoints/request-audit.ts', auditMocks());
    const { useRiskAuditPage } = load('src/components/modules/risk-audit/use-risk-audit-page.tsx', {
        react: h.react,
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/request-audit': requestAudit,
        '@/api/endpoints/setting': { useSetSetting: () => setSetting },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [], isLoading: false }) },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/api/endpoints/model': { useModelTest: () => ({ mutate: noop, mutateAsync: async () => ({ results: [] }), isPending: false }) },
        '@/lib/channel-test': {
            DEFAULT_MODEL_TEST_TIMEOUT_SECONDS: 180,
            channelTestUpstreamPath: (value) => value || '',
            sanitizeChannelTestError: (text) => text || '',
        },
        '@/components/common/Toast': {
            toast: {
                success: noop,
                warning: (message, options) => { warnings.push({ message, options }); },
                error: (message, options) => { toastCalls.push({ message, options }); },
            },
        },
        '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: () => [] },
    });
    let state;
    return {
        saves,
        toastCalls,
        warnings,
        render() { state = h.render(() => useRiskAuditPage()); return state; },
        state: () => state,
    };
}

test('enabled with no method: saveConfig toasts and never calls setSetting', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(baseConfig({ channel_id: 0, model: '' }));
    assert.equal(h.saves.length, 0, '不该发保存请求');
    assert.equal(h.toastCalls.length, 1, '必须真的 toast，不是静默 return');
    assert.equal(h.toastCalls[0].message, 'noMethodRequired');
});

test('half pairs: decision and OpenAI each get their own toast, still no save', () => {
    const h = pageHarness();
    const state = h.render();

    state.saveConfig(baseConfig({ channel_id: 4 }));
    assert.equal(h.toastCalls.at(-1).message, 'decision.incompleteRequired');

    state.saveConfig(baseConfig({ model: 'gpt-x' }));
    assert.equal(h.toastCalls.at(-1).message, 'decision.incompleteRequired');

    state.saveConfig(baseConfig({ openai: { channel_id: 0, model: '', category_thresholds: {} } }));
    assert.equal(h.toastCalls.at(-1).message, 'openai.incompleteRequired');

    assert.equal(h.saves.length, 0);
    assert.equal(h.toastCalls.length, 3);
});

test('usable enabled literal: saveConfig persists the serialized config', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(baseConfig({ rules: [rule({ instructions: '', literals: ['ignore previous instructions'] })] }));
    assert.equal(h.toastCalls.length, 0);
    assert.equal(h.saves.length, 1);
    const saved = JSON.parse(h.saves[0].payload.value);
    assert.equal(h.saves[0].payload.key, 'request_audit');
    assert.equal(saved.enabled, true);
    assert.deepEqual(saved.rules[0].literals, ['ignore previous instructions']);
});

test('whitespace-only literal: saveConfig is blocked by the same toast', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(baseConfig({ rules: [rule({ instructions: '', literals: ['   '] })] }));
    assert.equal(h.saves.length, 0);
    assert.equal(h.toastCalls.length, 1);
    assert.equal(h.toastCalls[0].message, 'noMethodRequired');
});

test('page save carries retention days through (does not wipe settings)', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(baseConfig({ enabled: false, text_retention_days: 45, row_retention_days: 365 }));
    assert.equal(h.saves.length, 1);
    const saved = JSON.parse(h.saves[0].payload.value);
    assert.equal(saved.text_retention_days, 45);
    assert.equal(saved.row_retention_days, 365);
});

test('disabled config still saves from the page (configure first, enable later)', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(baseConfig({ enabled: false, rules: [rule()] }));
    assert.equal(h.toastCalls.length, 0);
    assert.equal(h.saves.length, 1);
});

// ── 范围闸门：off / 空「包含」不能静默保存 ─────────────────────────────────────

// 范围闸门的对照用例要先有「完整方法」，否则会先被 noMethod 拦住（那是另一条用例）。
const ready = (overrides = {}) => baseConfig({ channel_id: 9, model: 'gpt-x', rules: [rule()], ...overrides });

test('enabled + scope off: saveConfig toasts and never calls setSetting', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(ready({ scope: 'off' }));
    assert.equal(h.saves.length, 0, '范围关着不能存成「已启用」');
    assert.equal(h.toastCalls.length, 1, '必须真的 toast 说明原因');
    assert.equal(h.toastCalls[0].message, 'scope.needScope');
});

test('enabled + channels scope with empty include: saveConfig toasts, no save', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(ready({ scope: 'channels', exclude_channel_ids: [12] }));
    assert.equal(h.saves.length, 0, '只有排除项等于谁都不审，不能存');
    assert.equal(h.toastCalls.at(-1).message, 'scope.needInclude');
});

test('include ids that normalize away are rejected too (gate and serializer share one rule)', () => {
    const h = pageHarness();
    const state = h.render();
    state.saveConfig(ready({ scope: 'channels', channel_ids: [-1, 0] }));
    assert.equal(h.saves.length, 0, '脏 ID 会被归一成空数组，等于谁都不审');
    assert.equal(h.toastCalls.at(-1).message, 'scope.needInclude');

    // 有效值就能存，且落库的正是归一后的集合。
    const ok = h.render();
    assert.equal(ok.saveConfig(ready({ scope: 'channels', channel_ids: [12, 12, -1] })), true);
    assert.deepEqual(JSON.parse(h.saves[0].payload.value).channel_ids, [12]);
});

test('saveScope keeps the un-saved intent as a draft instead of pretending it saved', () => {
    const h = pageHarness();
    const state = h.render();
    assert.equal(state.saveScope(ready({ scope: 'channels' })), false, '空包含存不了');
    assert.equal(h.saves.length, 0);
    assert.equal(h.toastCalls.at(-1).message, 'scope.needInclude');
    assert.equal(h.render().draft.scope, 'channels', '意图要留在草稿里（总览卡的状态徽标此时是「草稿」）');

    // 补上一个方案再存：这就该真的落库。
    const after = h.render();
    assert.equal(after.saveScope(ready({ scope: 'channels', plan_ids: [3] })), true);
    assert.equal(h.saves.length, 1);
    assert.deepEqual(JSON.parse(h.saves[0].payload.value).plan_ids, [3], '方案要落进设置值');
});

test('saveScope on a healthy config saves straight through', () => {
    const h = pageHarness();
    const state = h.render();
    assert.equal(state.saveScope(ready({ scope: 'global' })), true);
    assert.equal(h.saves.length, 1);
    assert.equal(h.toastCalls.length, 0);
});

// ── 决策规则提示：只警告，不拦 ─────────────────────────────────────────────────

test('decision channel+model ready but no natural-language rule: warning toast, save still happens', () => {
    const h = pageHarness();
    const state = h.render();
    const config = baseConfig({ channel_id: 9, model: 'gpt-x' });
    state.saveConfig(config);
    assert.equal(h.toastCalls.length, 0, '这不是错误，不该用 error toast');
    assert.equal(h.warnings.length, 1, '要在保存时明确提示决策方法不会调用');
    assert.equal(h.warnings[0].message, 'decision.rulesRequired');
    assert.equal(h.saves.length, 1, '提示不拦保存');
    // 但「保存得下去」不等于「生效」：没有规则时决策方法不会发请求。
    assert.equal(requestAuditEffective(config), false, '决策无规则不能报生效');
});

test('a rule with real instructions clears the warning; pure local/OpenAI configs never warn', () => {
    const withRule = pageHarness();
    withRule.render().saveConfig(baseConfig({ channel_id: 9, model: 'gpt-x', rules: [rule()] }));
    assert.equal(withRule.warnings.length, 0);

    const localOnly = pageHarness();
    localOnly.render().saveConfig(baseConfig({ rules: [rule({ instructions: '', literals: ['ok'] })] }));
    assert.equal(localOnly.warnings.length, 0, '纯本地配置（没有决策渠道/模型）不该报决策规则');

    const openaiOnly = pageHarness();
    openaiOnly.render().saveConfig(baseConfig({ openai: { channel_id: 5, model: 'omni-moderation-latest', category_thresholds: {} } }));
    assert.equal(openaiOnly.warnings.length, 0, '纯 OpenAI 配置也不该报决策规则');
});
