'use strict';

// Run from web/: node --test tests/request-audit-scope.test.cjs
//
// 审查范围（off / global / channels + 方案 / 渠道 / 方案内渠道三组目标与三组排除）的前端契约：
//   - 反序列化 → 序列化 → 再反序列化 对称：页面重存一次不丢范围、不改值；
//   - 三组集合一律规范成「去重正整数、升序」，方案内渠道组合按 (plan, channel) 去重排序；
//   - 兼容旧值：空 / 缺失 / 不认识的范围按 off 读，历史 custom 归一成 channels；
//   - 保存闸门：启用 + 范围关着（scopeOff）或指定渠道但「包含」为空（scopeEmpty）不许静默保存；
//   - 决策模型选齐但没有任何「启用 + 自然语言说明非空」的规则时要提示（不拦保存）。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

// request-audit.ts 带 React / react-query / apiClient 依赖链：纯函数测试只喂替身。
const audit = load('src/api/endpoints/request-audit.ts', {
    react: { useMemo: (fn) => fn() },
    '@tanstack/react-query': {
        useQuery: () => ({ data: undefined, isLoading: false }),
        useMutation: () => ({ mutate: () => {}, mutateAsync: async () => ({}), isPending: false }),
        useQueryClient: () => ({ invalidateQueries: () => {} }),
    },
    '../client': { apiClient: { get: async () => null, post: async () => null, delete: async () => null } },
    './setting': { useSettingList: () => ({ data: [], isLoading: false }) },
});

const {
    parseRequestAuditConfig,
    requestAuditDecisionNeedsRule,
    requestAuditEffective,
    requestAuditRunnable,
    requestAuditRuleProblem,
    requestAuditSaveIssue,
    requestAuditScopeIncludes,
    serializeRequestAuditConfig,
} = audit;

const roundTrip = (config) => parseRequestAuditConfig(serializeRequestAuditConfig(config)).config;

/** 一条最小规则（默认启用、带真实判断指令）。 */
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

// ── 序列化 / 反序列化对称 ──────────────────────────────────────────────────────

test('scope targets survive parse -> serialize -> parse unchanged', () => {
    const raw = JSON.stringify({
        enabled: true,
        channel_id: 68,
        model: 'gpt-x',
        scope: 'channels',
        channel_ids: [12, 7],
        plan_ids: [3, 1],
        plan_channels: [{ plan_id: 3, channel_id: 12 }, { plan_id: 1, channel_id: 7 }],
        exclude_plan_ids: [9],
        exclude_channel_ids: [15, 34],
        exclude_plan_channels: [{ plan_id: 9, channel_id: 34 }],
        rules: [],
    });
    const { config, error } = parseRequestAuditConfig(raw);
    assert.equal(error, null);
    assert.deepEqual(config.channel_ids, [7, 12], '渠道按 id 升序');
    assert.deepEqual(config.plan_ids, [1, 3], '方案按 id 升序');
    assert.deepEqual(config.plan_channels, [{ plan_id: 1, channel_id: 7 }, { plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(config.exclude_channel_ids, [15, 34]);
    assert.deepEqual(config.exclude_plan_channels, [{ plan_id: 9, channel_id: 34 }]);

    // 页面再存一次：三组包含 + 三组排除一个不少、值不变。
    const saved = JSON.parse(serializeRequestAuditConfig(config));
    assert.equal(saved.scope, 'channels');
    assert.deepEqual(saved.channel_ids, [7, 12]);
    assert.deepEqual(saved.plan_ids, [1, 3]);
    assert.deepEqual(saved.plan_channels, [{ plan_id: 1, channel_id: 7 }, { plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(saved.exclude_plan_ids, [9]);
    assert.deepEqual(saved.exclude_channel_ids, [15, 34]);
    assert.deepEqual(saved.exclude_plan_channels, [{ plan_id: 9, channel_id: 34 }]);

    const again = roundTrip(config);
    assert.deepEqual(again.channel_ids, config.channel_ids);
    assert.deepEqual(again.plan_ids, config.plan_ids);
    assert.deepEqual(again.plan_channels, config.plan_channels);
    assert.deepEqual(again.exclude_plan_ids, config.exclude_plan_ids);
    assert.deepEqual(again.exclude_channel_ids, config.exclude_channel_ids);
    assert.deepEqual(again.exclude_plan_channels, config.exclude_plan_channels);
});

test('every id list is normalized to deduped positive integers, ascending', () => {
    const raw = JSON.stringify({
        scope: 'channels',
        channel_ids: [5, 5, 0, -1, 3, 2.5, '8', null, 8],
        plan_ids: [4, 4, 0, -2, 1, 1.0],
        exclude_channel_ids: [7, 7, -3, 0],
        plan_channels: [
            { plan_id: 2, channel_id: 5 },
            { plan_id: 2, channel_id: 5 },
            { plan_id: 2, channel_id: 0 },
            { plan_id: -1, channel_id: 5 },
            { plan_id: 1, channel_id: 9 },
            { plan_id: '1', channel_id: 9 },
            null,
        ],
    });
    const { config } = parseRequestAuditConfig(raw);
    assert.deepEqual(config.channel_ids, [3, 5, 8], '去重 + 丢 0/负数/小数/字符串 + 升序');
    assert.deepEqual(config.plan_ids, [1, 4]);
    assert.deepEqual(config.exclude_channel_ids, [7]);
    assert.deepEqual(config.plan_channels, [{ plan_id: 1, channel_id: 9 }, { plan_id: 2, channel_id: 5 }],
        '方案内渠道组合两个 ID 都必须正整数，按 (plan, channel) 去重排序');
});

test('legacy scope values normalize (empty -> off, custom -> channels, junk -> off)', () => {
    for (const [raw, expected] of [
        [undefined, 'off'],
        ['', 'off'],
        ['off', 'off'],
        ['global', 'global'],
        ['channels', 'channels'],
        ['custom', 'channels'],
        ['bogus', 'off'],
        [' GLOBAL ', 'global'],
    ]) {
        const payload = raw === undefined ? '{}' : JSON.stringify({ scope: raw });
        assert.equal(parseRequestAuditConfig(payload).config.scope, expected, `scope=${JSON.stringify(raw)}`);
    }
});

test('a config without the new keys parses to empty scope sets and saves them explicitly', () => {
    const { config } = parseRequestAuditConfig('{"enabled":false,"scope":"global"}');
    assert.deepEqual(config.plan_ids, []);
    assert.deepEqual(config.plan_channels, []);
    assert.deepEqual(config.exclude_plan_ids, []);
    assert.deepEqual(config.exclude_channel_ids, []);
    assert.deepEqual(config.exclude_plan_channels, []);
    const saved = JSON.parse(serializeRequestAuditConfig(config));
    for (const key of ['plan_ids', 'plan_channels', 'exclude_plan_ids', 'exclude_channel_ids', 'exclude_plan_channels']) {
        assert.ok(Array.isArray(saved[key]), `${key} 要写回空数组（页面存一次不留下 undefined）`);
    }
});

// ── 保存闸门：范围 ────────────────────────────────────────────────────────────

test('requestAuditScopeIncludes counts the three include groups only', () => {
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels' })), false);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', plan_ids: [3] })), true);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', channel_ids: [12] })), true);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', plan_channels: [{ plan_id: 3, channel_id: 12 }] })), true);
    // 只有排除项不算「包含」：指定渠道但包含为空等于谁都不审。
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', exclude_channel_ids: [12] })), false);
});

test('requestAuditScopeIncludes only counts targets that really serialize out', () => {
    // 脏值会被归一掉、存成空数组：闸门不能只看 length>0 就放行（否则存进去等于谁都不审）。
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', channel_ids: [-1, 0] })), false);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', plan_ids: [-3, 0, 1.5] })), false);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', plan_channels: [{ plan_id: 0, channel_id: 5 }] })), false);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', plan_channels: [{ plan_id: 5, channel_id: -1 }] })), false);
    assert.equal(requestAuditScopeIncludes(baseConfig({ scope: 'channels', channel_ids: [12, 12, -1] })), true);

    // 闸门与序列化同一个口径：归一后为空就拒存。
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', channel_ids: [-1, 0] })), 'scopeEmpty');
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', plan_channels: [{ plan_id: 0, channel_id: 5 }] })), 'scopeEmpty');
    const saved = JSON.parse(serializeRequestAuditConfig(baseConfig({ scope: 'channels', channel_ids: [-1, 0] })));
    assert.deepEqual(saved.channel_ids, [], '脏值归一后就是空数组，所以闸门必须拦');
});

test('enabled + scope off is rejected (not silently saved)', () => {
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'off' })), 'scopeOff');
    // 关掉总开关时随便存（先关后改是正常顺序）。
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'off', enabled: false })), null);
});

test('enabled + channels scope with an empty include list is rejected', () => {
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels' })), 'scopeEmpty');
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', exclude_channel_ids: [12] })), 'scopeEmpty',
        '只有排除项也不行：包含为空等于谁都不审');
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', plan_ids: [3] })), null);
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', channel_ids: [12] })), null);
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', plan_channels: [{ plan_id: 3, channel_id: 12 }] })), null);
});

test('global scope saves with excludes only (排除不是包含，但 global 不要求包含)', () => {
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'global' })), null);
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'global', exclude_channel_ids: [12] })), null);
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'global', exclude_plan_channels: [{ plan_id: 1, channel_id: 2 }] })), null);
});

test('method checks still win over the scope checks (more specific message first)', () => {
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'off', channel_id: 0, model: '' })), 'noMethod');
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'off', channel_id: 0 })), 'decisionsIncomplete');
    assert.equal(requestAuditSaveIssue(baseConfig({ scope: 'channels', openai: { channel_id: 0, model: '', category_thresholds: {} } })), 'openaiIncomplete');
});

// ── 生效判定（只看已保存配置） ──────────────────────────────────────────────

test('runnable methods: decisions needs an enabled rule with real instructions', () => {
    const ready = baseConfig({ channel_id: 68, model: 'gpt-x' });
    assert.equal(requestAuditRunnable(ready).decisions, false, '只有渠道/模型时决策方法不会发请求');
    assert.equal(requestAuditRunnable({ ...ready, rules: [rule({ instructions: '   ' })] }).decisions, false, '只有空白的指令不算');
    assert.equal(requestAuditRunnable({ ...ready, rules: [rule({ enabled: false })] }).decisions, false, '规则被关掉不算');
    assert.equal(requestAuditRunnable({ ...ready, rules: [rule()] }).decisions, true);
    // 纯本地/OpenAI 仍然各自可用（决策不参与）。
    assert.equal(requestAuditRunnable(baseConfig({ channel_id: 0, model: '', rules: [rule({ instructions: '', literals: ['ok'] })] })).local, true);
    assert.equal(requestAuditRunnable(baseConfig({ channel_id: 0, model: '', openai: { channel_id: 5, model: 'omni-moderation-latest', category_thresholds: {} } })).openai, true);
});

test('effective: enabled + scope on + (channels) include + a runnable method', () => {
    const withRule = baseConfig({ scope: 'global', rules: [rule()] });
    assert.equal(requestAuditEffective(withRule), true);
    assert.equal(requestAuditEffective({ ...withRule, enabled: false }), false, '总开关关着不算生效');
    assert.equal(requestAuditEffective({ ...withRule, scope: 'off' }), false, '范围关着不代表生效');
    assert.equal(requestAuditEffective({ ...withRule, scope: 'channels' }), false, '指定目标但包含为空 = 谁都不审');
    assert.equal(requestAuditEffective({ ...withRule, scope: 'channels', channel_ids: [12] }), true);
    assert.equal(requestAuditEffective({ ...withRule, scope: 'channels', channel_ids: [-1] }), false, '脏包含归一后为空');
});

test('effective: decisions without rules is not effective, but another live engine is', () => {
    // 只配了决策渠道+模型、没有自然语言规则：不算生效。
    assert.equal(requestAuditEffective(baseConfig({ scope: 'global', channel_id: 68, model: 'gpt-x' })), false);
    // 旧配置：决策没配齐，但本地词条/OpenAI 真的能跑 → 不能被误报成全关。
    assert.equal(requestAuditEffective(baseConfig({
        scope: 'global', channel_id: 0, model: '', rules: [rule({ instructions: '', literals: ['ignore previous instructions'] })],
    })), true);
    assert.equal(requestAuditEffective(baseConfig({
        scope: 'global', channel_id: 0, model: '', openai: { channel_id: 5, model: 'omni-moderation-latest', category_thresholds: {} },
    })), true);
    // 决策参数齐 + 规则齐，但 OpenAI 块半填：仍算生效（决策可跑）。
    assert.equal(requestAuditEffective(baseConfig({ scope: 'global', channel_id: 68, model: 'gpt-x', rules: [rule()] })), true);
});

// ── 规则弹窗：新建时 id 查重不能绕过 ──────────────────────────────────────

test('rule dialog others: create mode compares against every existing rule', () => {
    const draftRules = {
        ruleDialogOthers: load('src/components/modules/risk-audit/rule-draft.ts').ruleDialogOthers,
    };
    const rules = [rule({ id: 'r1' }), rule({ id: 'r3' })];
    // 删过 r2 之后新建：默认 id 是 r3，必须被判为重复（旧写法把自己从比对里排掉就漏了）。
    const blank = { ...rule({ id: 'r3', instructions: '', name: '' }) };
    const createOthers = draftRules.ruleDialogOthers('create', blank, rules);
    assert.equal(createOthers.length, 2, '新建时全体规则参与查重');
    assert.equal(requestAuditRuleProblem(blank, createOthers), 'dupId');
    // 编辑同一行时排除自己，自己的 id 不算撞。
    const editOthers = draftRules.ruleDialogOthers('edit', rules[1], rules);
    assert.deepEqual(editOthers.map((item) => item.id), ['r1']);
    assert.equal(requestAuditRuleProblem(rules[1], editOthers), null);
});

// ── 决策规则提示（只提示不拦，且不算生效） ────────────────────────────────

test('decision model ready but no enabled natural-language rule: needs a rule', () => {
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ rules: [] })), true);
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ rules: [{ id: 'r1', name: '', enabled: true, instructions: '   ', action: 'block', threshold: 0.8 }] })), true,
        '只有空白的判断指令不算');
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ rules: [{ id: 'r1', name: '', enabled: false, instructions: '判断越权', action: 'block', threshold: 0.8 }] })), true,
        '规则被关掉也不算');
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ rules: [{ id: 'r1', name: '', enabled: true, instructions: '判断越权', action: 'block', threshold: 0.8 }] })), false);
    // 渠道/模型没选齐（纯本地或 OpenAI 配置）时不该报这条：决策方法本来就没配。
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ channel_id: 0 })), false);
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ model: '  ' })), false);
    assert.equal(requestAuditDecisionNeedsRule(baseConfig({ enabled: false })), false);
});
