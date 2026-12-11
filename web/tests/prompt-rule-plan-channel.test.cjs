/* eslint-disable @typescript-eslint/no-require-imports */
// Run from web/: node --test tests/prompt-rule-plan-channel.test.cjs
// 提示词规则的「方案 × 渠道」范围（语义 A）回归：
//   - src/api/endpoints/prompt-rule.ts 的新三组字段归一（老行 null / 缺省 → []）；
//   - rule-scope.ts 的规则 ↔ 共享范围选择器映射（老规则原样往返）、放行判定、校验与层级；
//   - rule-model.ts 的草稿 / payload 是否把 plan_channels 与 exclude_plan_channels 一起带上。
// 全部离线执行，不发请求。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const api = load('src/api/endpoints/prompt-rule.ts', {
    '@/lib/logger': { logger: { error() {}, log() {} } },
});
const m = load('src/components/modules/prompt/rule-model.ts');
const scope = load('src/components/modules/prompt/rule-scope.ts');

// 归一后的规则行（前端 PromptRule 的形状）；缺省字段就是新加的四列。
function rule(overrides = {}, id = 1) {
    return {
        id,
        name: `规则 ${id}`,
        enabled: true,
        text: '示例提示词',
        position: 'before',
        plan_mode: 'all',
        plan_ids: [],
        include_no_plan: false,
        channel_mode: 'all',
        channel_ids: [],
        plan_channels: [],
        exclude_plan_ids: [],
        exclude_channel_ids: [],
        exclude_plan_channels: [],
        model_mode: 'all',
        models: [],
        audience: 'all',
        sort: 0,
        ...overrides,
    };
}

// 只取九个范围字段，往返对比时用它。
function scopeFields(r) {
    return {
        plan_mode: r.plan_mode,
        plan_ids: r.plan_ids,
        include_no_plan: r.include_no_plan,
        channel_mode: r.channel_mode,
        channel_ids: r.channel_ids,
        plan_channels: r.plan_channels,
        exclude_plan_ids: r.exclude_plan_ids,
        exclude_channel_ids: r.exclude_channel_ids,
        exclude_plan_channels: r.exclude_plan_channels,
    };
}

function picker(overrides = {}) {
    return {
        scope: 'channels',
        plan_ids: [],
        channel_ids: [],
        plan_channels: [],
        exclude_plan_ids: [],
        exclude_channel_ids: [],
        exclude_plan_channels: [],
        ...overrides,
    };
}

const pair = (planId, channelId) => ({ plan_id: planId, channel_id: channelId });
const planNames = new Map([[3, 'VIP'], [4, 'SVIP']]);
const channelNames = new Map([[10, 'A'], [11, 'B'], [12, 'C']]);

// ── 归一：老行 / 脏值 ──

test('接口归一：老行没有新列时四个列表一律 []，脏值丢掉、去重、升序', () => {
    const legacy = api.normalizePromptRule({
        id: 1, name: '老规则', enabled: true, text: 'x', position: 'before',
        plan_mode: 'selected', plan_ids: [7], include_no_plan: true,
        channel_mode: 'exclude', channel_ids: [10], model_mode: 'all', models: null, audience: 'all', sort: 2,
    });
    assert.deepEqual(legacy.plan_ids, [7], '老列照旧');
    assert.deepEqual(legacy.channel_ids, [10]);
    assert.deepEqual(legacy.plan_channels, []);
    assert.deepEqual(legacy.exclude_plan_ids, []);
    assert.deepEqual(legacy.exclude_channel_ids, []);
    assert.deepEqual(legacy.exclude_plan_channels, []);

    const dirty = api.normalizePromptRule({
        id: 2, name: '脏行', enabled: true, text: '', plan_mode: null, plan_ids: null,
        channel_mode: null, channel_ids: null, model_mode: null, models: null, audience: null,
        plan_channels: [pair(3, 10), pair(3, 10), pair(0, 10), pair(2, 11)],
        exclude_plan_ids: [3, 0, -1, 3, 2],
        exclude_plan_channels: [pair(2, 0), pair(2, 11)],
    });
    assert.deepEqual(dirty.plan_channels, [pair(2, 11), pair(3, 10)]);
    assert.deepEqual(dirty.exclude_plan_ids, [2, 3]);
    assert.deepEqual(dirty.exclude_channel_ids, []);
    assert.deepEqual(dirty.exclude_plan_channels, [pair(2, 11)]);
});

// ── 映射：老规则原样往返 ──

test('规则 ↔ 选择器往返：老写法（含老 exclude）一个字段都不改，层级也不挪位', () => {
    for (const planMode of ['all', 'selected']) {
        for (const includeNoPlan of [false, true]) {
            for (const channelMode of ['all', 'include', 'exclude']) {
                const source = rule({
                    plan_mode: planMode,
                    plan_ids: planMode === 'selected' ? [7] : [],
                    include_no_plan: includeNoPlan,
                    channel_mode: channelMode,
                    channel_ids: channelMode === 'all' ? [] : [10],
                });
                const view = scope.promptRuleToPickerScope(source);
                const back = scope.applyPickerScope(source, view, source.include_no_plan);
                const expectedScope = planMode === 'all' && channelMode !== 'include' ? 'global' : 'channels';
                assert.equal(view.scope, expectedScope);
                assert.deepEqual(back, scopeFields(source), `${planMode}/${includeNoPlan}/${channelMode} 往返必须逐字段相同`);
                if (channelMode === 'exclude') {
                    assert.deepEqual(view.exclude_channel_ids, [10], '老排除折进选择器的排除列表');
                    assert.equal(back.channel_mode, 'exclude', '老写法本身原样保留');
                    assert.deepEqual(back.exclude_channel_ids, [], '不往新列里重复写一遍');
                }
            }
        }
    }
});

test('示例一：只让 VIP 里的 A 生效（方案内渠道优先于整方案）', () => {
    const applied = scope.applyPickerScope(rule(), picker({ plan_channels: [pair(3, 10)] }), false);
    assert.deepEqual(applied, {
        plan_mode: 'selected', plan_ids: [], include_no_plan: false,
        channel_mode: 'all', channel_ids: [], plan_channels: [pair(3, 10)],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [],
    });
    assert.equal(scope.promptRuleScopeAllows(applied, 3, 10), true);
    assert.equal(scope.promptRuleScopeAllows(applied, 4, 10), false, '别的方案同一个渠道不生效');
    assert.equal(scope.promptRuleScopeAllows(applied, 3, 11), false, '同方案别的渠道不生效');
    assert.equal(scope.promptRuleScopeAllows(applied, 0, 10), false, '没选方案的 Key 不在范围内');
});

test('示例二：所有方案除了 VIP 里的 A（只有排除项）', () => {
    const applied = scope.applyPickerScope(rule(), picker({ scope: 'global', exclude_plan_channels: [pair(3, 10)] }), false);
    assert.deepEqual(applied, {
        plan_mode: 'all', plan_ids: [], include_no_plan: false,
        channel_mode: 'all', channel_ids: [], plan_channels: [],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [pair(3, 10)],
    });
    assert.equal(scope.promptRuleScopeAllows(applied, 3, 10), false);
    assert.equal(scope.promptRuleScopeAllows(applied, 4, 10), true);
    assert.equal(scope.promptRuleScopeAllows(applied, 0, 10), true, '没选方案的 Key 照旧生效');
});

test('并集与交集：整方案 + 整渠道同时点名是交集，方案内渠道永远算并集', () => {
    const both = scope.applyPickerScope(rule(), picker({ plan_ids: [3], channel_ids: [10] }), false);
    assert.equal(both.plan_mode, 'selected');
    assert.equal(both.channel_mode, 'include');
    assert.equal(scope.promptRuleScopeAllows(both, 3, 10), true);
    assert.equal(scope.promptRuleScopeAllows(both, 4, 10), false, '整方案与整渠道同时点名 → 交集');
    assert.equal(scope.promptRuleScopeAllows(both, 3, 11), false);

    const plansAndPairs = scope.applyPickerScope(rule(), picker({ plan_ids: [3], plan_channels: [pair(4, 12)] }), false);
    assert.equal(plansAndPairs.plan_mode, 'selected');
    assert.equal(plansAndPairs.channel_mode, 'all');
    assert.equal(scope.promptRuleScopeAllows(plansAndPairs, 3, 11), true, 'VIP 整个方案都生效');
    assert.equal(scope.promptRuleScopeAllows(plansAndPairs, 4, 12), true, 'SVIP → C 也生效');
    assert.equal(scope.promptRuleScopeAllows(plansAndPairs, 4, 11), false);

    const channelsAndPairs = scope.applyPickerScope(rule(), picker({ channel_ids: [10], plan_channels: [pair(4, 12)] }), false);
    assert.equal(channelsAndPairs.plan_mode, 'all', '整渠道已经覆盖全部方案，方案侧不写 selected');
    assert.equal(channelsAndPairs.channel_mode, 'include');
    assert.equal(scope.promptRuleScopeAllows(channelsAndPairs, 0, 10), true, '整渠道对没选方案的 Key 也生效（并集）');
    assert.equal(scope.promptRuleScopeAllows(channelsAndPairs, 4, 12), true);
    assert.equal(scope.promptRuleScopeAllows(channelsAndPairs, 4, 11), false, '既不在整渠道也不在方案内渠道里');
});

test('排除优先：整方案 / 整渠道 / 方案内渠道都盖过包含，连方案内渠道包含也盖', () => {
    const excluded = {
        ...rule(),
        plan_channels: [pair(7, 10), pair(8, 12)],
        exclude_plan_ids: [7],
        exclude_channel_ids: [11],
        exclude_plan_channels: [pair(8, 12)],
    };
    assert.equal(scope.promptRuleScopeAllows(excluded, 7, 10), false, '整方案排除盖过方案内渠道包含');
    assert.equal(scope.promptRuleScopeAllows(excluded, 8, 12), false, '方案内渠道排除盖过方案内渠道包含');
    assert.equal(scope.promptRuleScopeAllows(excluded, 9, 11), false, '整渠道排除');
    assert.equal(scope.promptRuleScopeAllows(excluded, 9, 12), true, '没被排除的照常生效');
    assert.equal(scope.promptRuleScopeAllows(excluded, 8, 10), true);
});

// ── 校验 / 层级 / 草稿 / payload ──

test('校验：方案范围可以只靠方案内渠道撑住，老提示语与老条件逐字不变', () => {
    const empty = rule({ name: '空范围', plan_mode: 'selected', plan_ids: [], include_no_plan: false });
    assert.match(m.promptRuleSaveProblem(empty), /方案范围还没选/);
    const pairsOnly = rule({ name: '方案内渠道', plan_mode: 'selected', plan_ids: [], include_no_plan: false, plan_channels: [pair(3, 10)] });
    assert.equal(m.promptRuleSaveProblem(pairsOnly), null, 'plan_channels 非空时 selected + 空 plan_ids 允许保存');
    assert.match(
        m.promptRuleSaveProblem(rule({ name: '渠道空', channel_mode: 'include', channel_ids: [] })),
        /「只在这些」还没勾渠道/,
    );
    assert.match(
        m.promptRuleSaveProblem(rule({ name: '渠道空', channel_mode: 'exclude', channel_ids: [] })),
        /「除了这些」还没勾渠道/,
    );
});

test('层级：方案内渠道算渠道层，排除项不改层级，老规则层级照旧', () => {
    assert.equal(m.promptRuleTier(rule({ plan_channels: [pair(3, 10)] })), m.PROMPT_RULE_TIER.channel);
    assert.equal(m.promptRuleTier(rule({ exclude_plan_ids: [3], exclude_channel_ids: [10], exclude_plan_channels: [pair(3, 10)] })), m.PROMPT_RULE_TIER.global);
    assert.equal(m.promptRuleTier(rule({ channel_mode: 'exclude', channel_ids: [10] })), m.PROMPT_RULE_TIER.channel);
    assert.equal(m.promptRuleTier(rule({ plan_mode: 'selected', plan_ids: [3] })), m.PROMPT_RULE_TIER.plan);
    assert.equal(m.promptRuleTier(rule({ model_mode: 'selected', models: ['claude-*'] })), m.PROMPT_RULE_TIER.model);
    assert.equal(m.PROMPT_RULE_TIER.channel, 3, '渠道层必须仍是最具体的一层');
});

test('草稿与 payload：plan_channels / 三组排除一起进草稿、脏判定与请求体', () => {
    const blank = m.blankPromptRuleDraft();
    assert.deepEqual(blank.plan_channels, []);
    assert.deepEqual(blank.exclude_plan_ids, []);
    assert.deepEqual(blank.exclude_channel_ids, []);
    assert.deepEqual(blank.exclude_plan_channels, []);

    const saved = m.promptRuleFromSaved(rule({ plan_channels: [pair(3, 10)], exclude_plan_channels: [pair(4, 12)] }));
    assert.deepEqual(saved.plan_channels, [pair(3, 10)]);
    assert.deepEqual(saved.exclude_plan_channels, [pair(4, 12)]);
    assert.equal(m.promptRuleValuesEqual(saved, { ...saved, plan_channels: [pair(4, 12)] }), false, '方案内渠道改了就是脏草稿');
    assert.equal(m.promptRuleValuesEqual(saved, { ...saved, exclude_channel_ids: [11] }), false);

    const payload = m.promptRuleDraftPayload({ ...saved, id: undefined, sort: 0, ...scope.applyPickerScope(rule(), picker({ plan_channels: [pair(3, 10)] }), false) });
    assert.equal(payload.plan_mode, 'selected');
    assert.deepEqual(payload.plan_ids, []);
    assert.equal(payload.include_no_plan, false);
    assert.deepEqual(payload.plan_channels, [pair(3, 10)]);
    assert.deepEqual(payload.exclude_plan_channels, []);
    assert.deepEqual(payload.exclude_plan_ids, []);
    assert.deepEqual(payload.exclude_channel_ids, []);
});

test('没选方案的 Key：只有在自定义范围里写进 selected，切成全部就不留残留', () => {
    const selected = rule({ plan_mode: 'selected', plan_ids: [7] });
    const on = scope.promptRuleWithIncludeNoPlan(selected, true);
    assert.equal(on.plan_mode, 'selected');
    assert.equal(on.include_no_plan, true);
    assert.deepEqual(on.plan_ids, [7]);
    const off = scope.promptRuleWithIncludeNoPlan({ ...selected, ...on }, false);
    assert.equal(off.include_no_plan, false);

    const pairsOnly = scope.promptRuleWithIncludeNoPlan(rule({ plan_mode: 'selected', plan_channels: [pair(3, 10)] }), true);
    assert.equal(pairsOnly.plan_mode, 'selected', '只有方案内渠道时 include_no_plan 也要有地方落');
    assert.equal(pairsOnly.include_no_plan, true);

    assert.deepEqual(scope.promptRuleWithIncludeNoPlan(rule(), true), scopeFields(rule()), '全部范围本来就含没选方案的 Key');
});

test('没选方案的 Key 开关：方案侧是「全部」时整个开关不动规则（不静默收窄有方案的 Key）', () => {
    // 老「所有方案 + 只在这些渠道」：点这个开关如果写 selected，会把有方案的 Key 全部剔出去。
    const planAllIncludeChannel = rule({ channel_mode: 'include', channel_ids: [10] });
    assert.deepEqual(scope.promptRuleWithIncludeNoPlan(planAllIncludeChannel, true), scopeFields(planAllIncludeChannel));
    assert.deepEqual(scope.promptRuleWithIncludeNoPlan(planAllIncludeChannel, false), scopeFields(planAllIncludeChannel));
    // 仍是全站范围：任何方案/任何渠道都命中，没选方案的 Key 也在内。
    const unchanged = scope.promptRuleWithIncludeNoPlan(planAllIncludeChannel, true);
    assert.equal(scope.promptRuleScopeAllows(unchanged, 5, 10), true);
    assert.equal(scope.promptRuleScopeAllows(unchanged, 0, 10), true);
});

test('全部 → 自定义：分段条只改 scope，规则要真的落到自定义范围（否则会被弹回全部）', () => {
    // 分段条只发 { ...当前选择器值, scope }（七个键不变），这里照实模拟。
    const toCustom = (value) => ({ ...scope.promptRuleToPickerScope(value), scope: 'channels' });
    // 空规则：全部 → 自定义 = 方案侧写成 selected，等用户勾包含项（空范围由保存校验拦住）。
    const blank = scope.applyPickerScope(rule(), toCustom(rule()), false);
    assert.equal(blank.plan_mode, 'selected');
    assert.deepEqual(blank.plan_ids, []);
    assert.equal(blank.include_no_plan, false);
    assert.equal(blank.channel_mode, 'all');
    assert.equal(scope.promptRuleToPickerScope(blank).scope, 'channels', '再派生不能再变回 global（分段条不能弹回「全部」）');
    assert.match(
        m.promptRuleSaveProblem({ ...m.promptRuleFromSaved(rule()), ...blank }),
        /方案范围还没选/,
        '空的自定义范围还是用老提示语拦住保存',
    );
    // 切过去之后，这个开关就有地方落了：只剩没选方案的 Key 也是配齐的范围。
    const keylessOnly = scope.promptRuleWithIncludeNoPlan(blank, true);
    assert.equal(keylessOnly.plan_mode, 'selected');
    assert.equal(keylessOnly.include_no_plan, true);
    assert.equal(scope.promptRuleToPickerScope(keylessOnly).scope, 'channels');
    assert.equal(m.promptRuleSaveProblem({ ...m.promptRuleFromSaved(rule()), ...keylessOnly }), null);
    // 切过去后加一个整渠道：方案侧回到 all（不然「方案范围还没选」会把规则卡死），仍然是自定义。
    const withChannel = scope.applyPickerScope({ ...rule(), ...blank }, { ...toCustom(rule()), channel_ids: [10] }, false);
    assert.equal(withChannel.plan_mode, 'all');
    assert.equal(withChannel.channel_mode, 'include');
    assert.equal(scope.promptRuleToPickerScope(withChannel).scope, 'channels');
    assert.equal(m.promptRuleSaveProblem({ ...m.promptRuleFromSaved(rule()), ...withChannel }), null);

    // 老「所有方案 + 除了这些」：切到自定义保留老排除写法与渠道，一个排除都不丢。
    const legacyExclude = rule({ channel_mode: 'exclude', channel_ids: [10] });
    const custom = scope.applyPickerScope(legacyExclude, toCustom(legacyExclude), false);
    assert.equal(custom.plan_mode, 'selected');
    assert.equal(custom.channel_mode, 'exclude', '老写法原样保留，层级不挪位');
    assert.deepEqual(custom.channel_ids, [10]);
    assert.deepEqual(custom.exclude_channel_ids, [], '不往新列里重复写一遍');
    const derivedCustom = scope.promptRuleToPickerScope(custom);
    assert.equal(derivedCustom.scope, 'channels');
    assert.deepEqual(derivedCustom.exclude_channel_ids, [10], '排除仍在选择器里');
    assert.equal(scope.promptRuleScopeAllows(custom, 5, 10), false, '排除照旧生效');

    // 自定义 → 全部：一律按全部重写（看不见的包含项不能留在全局规则里）。
    const selectedRule = rule({ plan_mode: 'selected', plan_ids: [7], channel_mode: 'include', channel_ids: [10] });
    const toAll = scope.applyPickerScope(
        selectedRule,
        { ...scope.promptRuleToPickerScope(selectedRule), scope: 'global' },
        false,
    );
    assert.deepEqual(toAll, {
        plan_mode: 'all', plan_ids: [], include_no_plan: false,
        channel_mode: 'all', channel_ids: [], plan_channels: [],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [],
    });
    assert.equal(scope.promptRuleToPickerScope(toAll).scope, 'global');
    // 方向不变时（next.scope === 规则自己派生的 scope）仍然逐字段原样返回。
    const untouched = rule({ plan_mode: 'selected', plan_ids: [7], channel_mode: 'include', channel_ids: [10] });
    assert.deepEqual(
        scope.applyPickerScope(untouched, scope.promptRuleToPickerScope(untouched), false),
        scopeFields(untouched),
    );
});

// ── 人话：老输出逐字不变，新范围如实说 ──

test('标签与一句话：没有新字段的规则输出逐字不变', () => {
    assert.deepEqual(m.promptRuleScopeTags(rule(), new Map(), new Map()).map((tag) => [tag.kind, tag.label]), [
        ['plan', '所有方案'],
        ['channel', '所有渠道'],
        ['model', '所有模型'],
        ['audience', '所有用户'],
    ]);
    assert.equal(
        m.promptRuleOneLineSummary(rule(), new Map(), new Map()),
        '所有用户的请求，不管调用哪个方案，不管走哪个渠道，都在系统提示词的前面加这段。',
    );
});

test('标签与摘要：方案内渠道写「VIP → A」，排除项写「除 …」', () => {
    const withPair = m.promptRuleScopeTags(
        rule({ plan_channels: [pair(3, 10)], exclude_channel_ids: [11] }),
        planNames,
        channelNames,
    );
    assert.deepEqual(withPair.map((tag) => [tag.kind, tag.label]), [
        ['plan', '所有方案'],
        ['channel', '所有渠道'],
        ['pair', 'VIP → A'],
        ['exclude', '除 B 渠道'],
        ['model', '所有模型'],
        ['audience', '所有用户'],
    ]);

    assert.match(
        scope.promptRuleScopeSummary(rule(), planNames, channelNames),
        /^所有请求 · 排除 无$/,
    );
    assert.match(
        scope.promptRuleScopeSummary(rule({ plan_channels: [pair(3, 10)] }), planNames, channelNames),
        /^只有 VIP → A · 排除 无$/,
    );
    assert.match(
        scope.promptRuleScopeSummary(rule({ exclude_plan_channels: [pair(3, 10)] }), planNames, channelNames),
        /^所有请求 · 排除 VIP → A 组合$/,
    );
    // 整方案 + 整渠道同时点名 = 交集，摘要要如实说「其中的渠道」。
    assert.match(
        scope.promptRuleScopeSummary(
            rule({ plan_mode: 'selected', plan_ids: [3], channel_mode: 'include', channel_ids: [10], plan_channels: [pair(4, 11)] }),
            planNames,
            channelNames,
        ),
        /^方案 VIP · 其中的渠道 A · 另含 SVIP → B · 排除 无$/,
    );
    // 老「除了这些」在选择器口径下就是排除，摘要不能说成「排除 无」。
    assert.match(
        scope.promptRuleScopeSummary(rule({ channel_mode: 'exclude', channel_ids: [10] }), planNames, channelNames),
        /^所有请求 · 排除 A 渠道$/,
    );
});
