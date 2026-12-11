'use strict';

// Run from web/: node --test tests/policy-scope-matrix.test.cjs
//
// 共享策略范围（common/policy-scope/scope-logic.ts）的纯逻辑契约：
//   - policyScopeAllows 逐条照抄后端 requestaudit.AuditsTarget：off 不审、排除先扣（global 也不例外）、
//     global 全审、channels 取三组包含的并集；plan 0 = 没有方案，永远不命中方案列表；
//   - 一键增删幂等、只碰自己那一组、永不静默清另一组；矩阵的整块 / 芯片点击每种模式只写一组；
//   - normalizePolicyScope：未知模式 → off（custom 归 channels），非法 ID / 半截 pair 直接丢掉；
//   - 残留引用（方案/渠道被删）包含与排除两侧一起找、一起清；
//   - 摘要用与 risk-audit 完全相同的相对 key（scope.preview*），真实名称进得去。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

// 纯函数、零运行时依赖：不需要任何 mock 就能 load（import 只有同目录相对路径）。
const scope = load('src/components/common/policy-scope/scope-logic.ts');

const PLANS = [
    { id: 3, display_name: 'VIP', member_channel_ids: [12, 34] },
    { id: 7, display_name: 'SVIP', member_channel_ids: [12, 34] },
];
const CHANNELS = [
    { id: 12, name: 'A', enabled: true },
    { id: 34, name: 'B', enabled: false },
];
const LOOKUPS = { plans: PLANS, channels: CHANNELS };

/** 翻译替身：回 key；带参数时把参数值拼回去（摘要/移除按钮就靠这个验占位符）。 */
const t = (key, params) => (params ? `${key} ${Object.values(params).map(String).join(' ')}` : key);

const policy = (overrides = {}) => ({
    scope: 'channels',
    plan_ids: [],
    channel_ids: [],
    plan_channels: [],
    exclude_plan_ids: [],
    exclude_channel_ids: [],
    exclude_plan_channels: [],
    ...overrides,
});

// ── policyScopeAllows：后端 AuditsTarget 的镜像 ──────────────────────────────

test('allows: one plan+channel pair on while the other plan on the same channel is off', () => {
    const value = policy({ plan_ids: [3] });
    assert.equal(scope.policyScopeAllows(value, 3, 12), true, 'VIP 的 A 渠道要处理');
    assert.equal(scope.policyScopeAllows(value, 7, 12), false, '同一渠道在 SVIP 下不处理（方案没选）');
    assert.equal(scope.policyScopeAllows(value, 3, 34), true, '整方案包含覆盖它名下的所有渠道');
});

test('allows: a brand-new custom plan id works by id alone (no hardcoded plan names)', () => {
    const value = policy({ plan_ids: [41] });
    assert.equal(scope.policyScopeAllows(value, 41, 12), true);
    assert.equal(scope.policyScopeAllows(value, 41, 34), true);
    assert.equal(scope.policyScopeAllows(value, 3, 12), false, '没选的旧方案一样不处理');
});

test('allows: whole channel and per-plan pair includes are two more union sources', () => {
    assert.equal(scope.policyScopeAllows(policy({ channel_ids: [12] }), 7, 12), true, '整渠道包含');
    assert.equal(scope.policyScopeAllows(policy({ plan_channels: [{ plan_id: 7, channel_id: 12 }] }), 7, 12), true);
    assert.equal(scope.policyScopeAllows(policy({ plan_channels: [{ plan_id: 7, channel_id: 12 }] }), 3, 12), false,
        '方案内渠道只认这一对，不扩散到别的方案');
});

test('allows: exclusions beat global, whole-plan and whole-channel includes', () => {
    const global = policy({ scope: 'global', channel_ids: [12], exclude_channel_ids: [12] });
    assert.equal(scope.policyScopeAllows(global, 3, 12), false, '排除盖过全站');
    assert.equal(scope.policyScopeAllows(global, 3, 34), true, '别的渠道照旧全站处理');
    assert.equal(scope.policyScopeAllows(policy({ scope: 'global', exclude_plan_ids: [3] }), 3, 12), false,
        '整方案排除盖过全站');
    assert.equal(scope.policyScopeAllows(policy({ plan_ids: [3], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 3, 12), false,
        '方案内排除盖过整方案包含');
    assert.equal(scope.policyScopeAllows(policy({ plan_ids: [3], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 3, 34), true);
    assert.equal(scope.policyScopeAllows(policy({ channel_ids: [12], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 3, 12), false,
        '方案内排除也盖过整渠道包含');
    assert.equal(scope.policyScopeAllows(policy({ channel_ids: [12], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 7, 12), true);
});

test('allows: off never allows, unknown mode reads as off', () => {
    assert.equal(scope.policyScopeAllows(policy({ scope: 'off', channel_ids: [12] }), 3, 12), false);
    assert.equal(scope.policyScopeAllows(policy({ scope: 'bogus', channel_ids: [12] }), 3, 12), false);
});

test('allows: plan 0 is "no plan" — it never matches a plan list', () => {
    assert.equal(scope.policyScopeAllows(policy({ plan_ids: [3] }), 0, 12), false);
    assert.equal(scope.policyScopeAllows(policy({ channel_ids: [12] }), 0, 12), true, '渠道键不看方案');
    assert.equal(scope.policyScopeAllows(policy({ plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 0, 12), false);
    assert.equal(scope.policyScopeAllows(policy({ scope: 'global' }), 0, 12), true);
    assert.equal(scope.policyScopeAllows(policy({ scope: 'global', exclude_channel_ids: [12] }), 0, 12), false);
});

// ── normalizePolicyScope ─────────────────────────────────────────────────────

test('normalize: unknown mode is off, custom is channels, null arrays become empty', () => {
    assert.deepEqual(scope.normalizePolicyScope(null), {
        scope: 'off', plan_ids: [], channel_ids: [], plan_channels: [],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [],
    });
    assert.equal(scope.normalizePolicyScope({ scope: 'nonsense' }).scope, 'off');
    assert.equal(scope.normalizePolicyScope({ scope: ' CUSTOM ' }).scope, 'channels');
    assert.equal(scope.normalizePolicyScope({ scope: 'GLOBAL' }).scope, 'global');
    assert.deepEqual(scope.normalizePolicyScope({ scope: 'channels', plan_ids: null, channel_ids: undefined }).plan_ids, []);
});

test('normalize: ids are deduped, positive integers, ascending; bad values are dropped', () => {
    const value = scope.normalizePolicyScope({ plan_ids: [12, 12, 3, 0, -3, 7.5, '9', null, true] });
    assert.deepEqual(value.plan_ids, [3, 12], '重复去掉、非正整数与非 number 全丢');
});

test('normalize: pairs must be double-positive, deduped, sorted plan then channel', () => {
    const value = scope.normalizePolicyScope({
        plan_channels: [
            { plan_id: 7, channel_id: 12 }, { plan_id: 3, channel_id: 34 }, { plan_id: 3, channel_id: 12 },
            { plan_id: 3, channel_id: 12 }, { plan_id: 0, channel_id: 12 }, { plan_id: 3, channel_id: 0 },
            { plan_id: 3 }, null, 'x',
        ],
    });
    assert.deepEqual(value.plan_channels, [
        { plan_id: 3, channel_id: 12 }, { plan_id: 3, channel_id: 34 }, { plan_id: 7, channel_id: 12 },
    ]);
});

test('emptyPolicyScope: explicit mode, everything else empty', () => {
    assert.deepEqual(scope.emptyPolicyScope('global'), {
        scope: 'global', plan_ids: [], channel_ids: [], plan_channels: [],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [],
    });
    assert.equal(scope.emptyPolicyScope().scope, 'off');
});

// ── 一键增删：幂等、只碰自己那一组 ───────────────────────────────────────────

test('toggles: each one is idempotent and touches exactly one group', () => {
    const start = policy({ plan_ids: [7], channel_ids: [34], plan_channels: [{ plan_id: 7, channel_id: 12 }], exclude_plan_ids: [5] });
    const included = scope.togglePlanInclude(start, 3);
    assert.deepEqual(included.plan_ids, [3, 7]);
    assert.deepEqual(included.channel_ids, [34], '不动整渠道');
    assert.deepEqual(included.plan_channels, [{ plan_id: 7, channel_id: 12 }], '不动方案内渠道');
    assert.deepEqual(included.exclude_plan_ids, [5], '不动排除组');
    assert.deepEqual(scope.togglePlanInclude(included, 3), start, '再点一次回到原样');

    const excluded = scope.togglePlanExclude(start, 3);
    assert.deepEqual(excluded.exclude_plan_ids, [3, 5]);
    assert.deepEqual(excluded.plan_ids, [7], '排除改动不清包含');

    const channelIn = scope.toggleChannelInclude(start, 12);
    assert.deepEqual(channelIn.channel_ids, [12, 34]);
    assert.deepEqual(scope.toggleChannelExclude(start, 12).exclude_channel_ids, [12]);

    const pairIn = scope.togglePlanChannelInclude(start, 3, 12);
    assert.deepEqual(pairIn.plan_channels, [{ plan_id: 3, channel_id: 12 }, { plan_id: 7, channel_id: 12 }]);
    assert.deepEqual(scope.togglePlanChannelInclude(pairIn, 3, 12).plan_channels, start.plan_channels);
    const pairOut = scope.togglePlanChannelExclude(start, 3, 12);
    assert.deepEqual(pairOut.exclude_plan_channels, [{ plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(pairOut.plan_channels, start.plan_channels, '排除 pair 不清包含 pair');
});

test('toggles: invalid ids change nothing (no zero ids ever enter the draft)', () => {
    const start = policy({ plan_ids: [3] });
    assert.equal(scope.togglePlanInclude(start, 0), start);
    assert.equal(scope.togglePlanExclude(start, -1), start);
    assert.equal(scope.toggleChannelInclude(start, 1.5), start);
    assert.equal(scope.togglePlanChannelInclude(start, 0, 12), start);
    assert.equal(scope.togglePlanChannelExclude(start, 3, 0), start);
});

// ── 矩阵：整块 / 芯片点击每种模式只写一组 ────────────────────────────────────

test('matrix plan click: global toggles the plan exclusion, channels toggles the plan include', () => {
    const global = scope.toggleMatrixPlan(policy({ scope: 'global' }), 3);
    assert.deepEqual(global.exclude_plan_ids, [3]);
    assert.deepEqual(global.plan_ids, [], '全站模式不写包含标记');
    assert.deepEqual(scope.toggleMatrixPlan(global, 3).exclude_plan_ids, []);

    const channels = scope.toggleMatrixPlan(policy(), 3);
    assert.deepEqual(channels.plan_ids, [3]);
    assert.deepEqual(channels.exclude_plan_ids, [], '自定义范围不写排除标记');
});

test('matrix channel click: excluded when global/whole-plan included, included otherwise', () => {
    const global = scope.toggleMatrixChannel(policy({ scope: 'global' }), 3, 12);
    assert.deepEqual(global.exclude_plan_channels, [{ plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(global.plan_channels, [], '全站模式只切方案内排除');

    const wholePlan = scope.toggleMatrixChannel(policy({ plan_ids: [3] }), 3, 12);
    assert.deepEqual(wholePlan.exclude_plan_channels, [{ plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(wholePlan.plan_ids, [3], '不动整方案包含');

    const partial = scope.toggleMatrixChannel(policy({ plan_ids: [7] }), 3, 12);
    assert.deepEqual(partial.plan_channels, [{ plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(partial.exclude_plan_channels, [], '未整选的方案只切方案内包含');
});

test('planTileState: status order is exclusion → global → whole plan → not selected', () => {
    assert.equal(scope.planTileState(policy({ scope: 'global' }), PLANS[0]).status, 'globalOn');
    assert.equal(scope.planTileState(policy({ scope: 'global', exclude_plan_ids: [3] }), PLANS[0]).status, 'planExcluded');
    assert.equal(scope.planTileState(policy({ plan_ids: [3] }), PLANS[0]).status, 'wholePlanOn');
    assert.equal(scope.planTileState(policy({ channel_ids: [12] }), PLANS[0]).status, 'notSelected');

    const excluded = scope.planTileState(policy({ scope: 'global', exclude_plan_ids: [3] }), PLANS[0]);
    assert.equal(excluded.excluded, true);
    assert.equal(excluded.effectiveChannels, 0, '整方案被排除时一个渠道都不会处理');
});

test('planTileState: effective channel count follows the include rules for this plan', () => {
    const whole = scope.planTileState(policy({ plan_ids: [3] }), PLANS[0]);
    assert.equal(whole.candidates, 2, '候选 = 成员渠道');
    assert.equal(whole.effectiveChannels, 2);

    const channelOnly = scope.planTileState(policy({ channel_ids: [34] }), PLANS[0]);
    assert.equal(channelOnly.candidates, 2);
    assert.equal(channelOnly.effectiveChannels, 1, '只有整渠道包含的那个算数');

    const pairOut = scope.planTileState(policy({ plan_ids: [3], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] }), PLANS[0]);
    assert.equal(pairOut.effectiveChannels, 1, '方案内排除扣掉一个');
});

test('planTileState: a caller-specific allows evaluator decides the effective count', () => {
    // 提示词规则这类模块可以给不同的包含语义（例如只有显式勾的 pair 才算），矩阵仍要说实话。
    const onlyPairs = (value, planID, channelID) => (value.plan_channels ?? [])
        .some((pair) => pair.plan_id === planID && pair.channel_id === channelID);
    const tile = scope.planTileState(policy({ plan_ids: [3], plan_channels: [{ plan_id: 3, channel_id: 34 }] }), PLANS[0], onlyPairs);
    assert.equal(tile.status, 'wholePlanOn', '状态仍按共享范围真值报');
    assert.equal(tile.effectiveChannels, 1, '数量按调用方的判定器算');
});

test('channelChipState: tags follow / whole channel / per-plan / none and exclusions win', () => {
    const tag = (value, planID = 3, channelID = 12) => scope.channelChipState(value, planID, channelID).tag;
    assert.equal(tag(policy({ scope: 'global' })), 'follow');
    assert.equal(tag(policy({ plan_ids: [3] })), 'follow');
    assert.equal(tag(policy({ channel_ids: [12] })), 'wholeChannel');
    assert.equal(tag(policy({ plan_channels: [{ plan_id: 3, channel_id: 12 }] })), 'perPlan');
    assert.equal(tag(policy()), 'notIncluded');
    assert.equal(tag(policy({ plan_ids: [3], exclude_plan_ids: [3] })), 'planExcluded');
    assert.equal(tag(policy({ channel_ids: [12], exclude_channel_ids: [12] })), 'channelExcluded');
    assert.equal(tag(policy({ plan_channels: [{ plan_id: 3, channel_id: 12 }], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] })),
        'perPlanExcluded');
    assert.equal(tag(policy({ channel_ids: [12], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] })), 'perPlanExcluded',
        '方案内排除优先于整渠道包含');
});

test('channelChipState: effective / blocked / pressed match what the matrix shows', () => {
    const followed = scope.channelChipState(policy({ plan_ids: [3] }), 3, 12);
    assert.deepEqual(
        { effective: followed.effective, blocked: followed.blocked, pressed: followed.pressed },
        { effective: true, blocked: false, pressed: false },
    );
    const pairExcluded = scope.channelChipState(policy({ plan_ids: [3], exclude_plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 3, 12);
    assert.deepEqual(
        { effective: pairExcluded.effective, blocked: pairExcluded.blocked, pressed: pairExcluded.pressed },
        { effective: false, blocked: true, pressed: true },
        '整方案包含时 aria-pressed 压在 pair 排除上',
    );
    const included = scope.channelChipState(policy({ plan_channels: [{ plan_id: 3, channel_id: 12 }] }), 3, 12);
    assert.deepEqual(
        { effective: included.effective, blocked: included.blocked, pressed: included.pressed },
        { effective: true, blocked: false, pressed: true },
    );
});

// ── 摘要：同一套 key、真实名称进得去 ─────────────────────────────────────────

test('summary: off / global / empty / channels use the risk-audit key paths verbatim', () => {
    assert.equal(scope.policyScopeSummaryText(t, policy({ scope: 'off' }), LOOKUPS), 'scope.previewOff');
    assert.equal(scope.policyScopeSummaryText(t, policy({ scope: 'global' }), LOOKUPS), 'scope.previewGlobal scope.noExcludes');
    assert.equal(scope.policyScopeSummaryText(t, policy({ scope: 'channels' }), LOOKUPS), 'scope.previewEmpty');
    assert.equal(
        scope.policyScopeSummaryText(t, policy({ scope: 'global', exclude_plan_ids: [3], exclude_channel_ids: [34] }), LOOKUPS),
        'scope.previewGlobal scope.planTitle·#3 VIP, scope.channelTitle·#34 B',
    );
});

test('summary: channels lists every include and every concrete exception by real name', () => {
    const value = policy({
        plan_ids: [3],
        channel_ids: [12],
        plan_channels: [{ plan_id: 3, channel_id: 34 }],
        exclude_channel_ids: [12],
    });
    assert.equal(
        scope.policyScopeSummaryText(t, value, LOOKUPS),
        'scope.previewChannels scope.planTitle·#3 VIP, scope.channelTitle·#12 A, '
        + 'scope.planTitle·#3 VIP → scope.channelTitle·#34 B scope.channelTitle·#12 A',
    );
});

test('summary: unknown names fall back to the bare id (never invents a name)', () => {
    assert.equal(
        scope.policyScopeSummaryText(t, policy({ channel_ids: [99] }), LOOKUPS),
        'scope.previewChannels scope.channelTitle·#99 scope.noExcludes',
    );
});

// ── 残留引用：两侧一起找、一起清 ─────────────────────────────────────────────

test('orphans: stale plans/channels/pairs are found on the include and exclude sides', () => {
    const value = policy({
        plan_ids: [3, 99],
        channel_ids: [12, 97],
        plan_channels: [{ plan_id: 3, channel_id: 12 }, { plan_id: 3, channel_id: 99 }],
        exclude_plan_ids: [98],
        exclude_channel_ids: [12],
        exclude_plan_channels: [{ plan_id: 99, channel_id: 12 }],
    });
    const orphans = scope.findPolicyScopeOrphans(value, LOOKUPS);
    assert.deepEqual(orphans.plan_ids, [98, 99], '两侧合并、去重、升序');
    assert.deepEqual(orphans.channel_ids, [97]);
    assert.deepEqual(orphans.plan_channels, [{ plan_id: 3, channel_id: 99 }, { plan_id: 99, channel_id: 12 }]);
    assert.equal(orphans.count, 5);
});

test('orphans: nothing is stale while the lookups are not both loaded', () => {
    const value = policy({ plan_ids: [3, 99] });
    assert.equal(scope.findPolicyScopeOrphans(value, {}).count, 0, '缺方案表不判断');
    assert.equal(scope.findPolicyScopeOrphans(value, { plans: PLANS }).count, 0, '缺渠道表不判断');
    assert.equal(scope.findPolicyScopeOrphans(policy(), LOOKUPS).count, 0);
});

test('orphans: clear removes only the stale entries and keeps the mode', () => {
    const value = policy({
        scope: 'global',
        plan_ids: [3, 99],
        channel_ids: [12],
        plan_channels: [{ plan_id: 3, channel_id: 12 }, { plan_id: 99, channel_id: 12 }],
        exclude_plan_ids: [3, 98],
        exclude_plan_channels: [{ plan_id: 3, channel_id: 97 }],
    });
    const cleared = scope.clearPolicyScopeOrphans(value, LOOKUPS);
    assert.equal(cleared.scope, 'global', '模式不动');
    assert.deepEqual(cleared.plan_ids, [3]);
    assert.deepEqual(cleared.channel_ids, [12]);
    assert.deepEqual(cleared.plan_channels, [{ plan_id: 3, channel_id: 12 }]);
    assert.deepEqual(cleared.exclude_plan_ids, [3]);
    assert.deepEqual(cleared.exclude_plan_channels, [], '渠道 97 已删 → 这条 pair 也要清');
    assert.equal(scope.clearPolicyScopeOrphans(policy(), LOOKUPS).plan_ids.length, 0);
});
