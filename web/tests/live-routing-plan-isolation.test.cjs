// Run from web/: node --test tests/live-routing-plan-isolation.test.cjs
//
// A2 回归：VIP 与 SVIP 并发时，同一条渠道的「优先级 N」必须带上「这个数字属于哪一档」的
// 归属标签，顶栏也必须同时点出并发着的另一档。
//
// 现场：同一批渠道（#96 ds-runcomputer / #89 mistral / #41 workbuddy）同时是 VIP 与 SVIP
// 的候选，但两档的数字不同（VIP: 96=3 > 89=2 > 41=1；SVIP: 89=3 > 96=2 > 41=1）。baseline
// 的 accMap 只按 channel_id 去重、聚焦 trace 先建条目（所以数字本来就不会被后到的方案覆盖），
// 真正缺的是归属：VIP 的 3 和 SVIP 的 2 并排在同一列渠道卡上，读者无从分辨谁是谁，顶栏方案名
// 也在两档之间来回跳。本用例钉的就是这次新增的归属标签（priorityPlan / planNames / peerPlans
// 与 caller / request row 的 planName），不断言任何 baseline 已有的取值规则。
//
// 纯函数单测，不跑浏览器：load-typescript 直接加载 stage-data.ts（它的运行时依赖只有
// flight-geometry 与 decision-copy，后者只 import type）。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const stage = load('src/components/modules/live-routing/stage-data.ts');
const t = (key) => key;
const NOW = Date.parse('2026-05-01T00:00:00Z');

const candidateOf = (channelId, channelName, priority) => ({
    channel_id: channelId,
    channel_name: channelName,
    channel_type: 1,
    upstream_model: 'deepseek-v4.1-flash',
    priority,
    available_keys: 2,
});
const traceOf = (over = {}) => ({
    id: 1,
    done: false,
    model: 'deepseek-v4.1-flash',
    access_plan_name: 'VIP',
    api_key_id: 7,
    user_id: 1,
    user_name: 'alice',
    candidates: [],
    tries: [],
    ...over,
});

// 任务书拓扑：VIP 96(3) > 89(2) > 41(1)，SVIP 89(3) > 96(2) > 41(1)，两条并发活跃 trace。
const vipTrace = traceOf({
    id: 1,
    access_plan_name: 'VIP',
    candidates: [
        candidateOf(96, 'ds-runcomputer', 3),
        candidateOf(89, 'mistral', 2),
        candidateOf(41, 'workbuddy', 1),
    ],
});
const svipTrace = traceOf({
    id: 2,
    access_plan_name: 'SVIP',
    api_key_id: 8,
    user_id: 2,
    user_name: 'bob',
    candidates: [
        candidateOf(89, 'mistral', 3),
        candidateOf(96, 'ds-runcomputer', 2),
        candidateOf(41, 'workbuddy', 1),
    ],
});

const byChannel = (accounts) => new Map(accounts.map((account) => [account.channelId, account]));

test('focus=VIP: shared channels keep the VIP numbers and are labelled VIP', () => {
    const result = stage.buildStageFromTraces(vipTrace, [vipTrace, svipTrace], false, NOW, t);
    const accounts = byChannel(result.accounts);

    assert.equal(accounts.get(96).priority, 3, 'ds-runcomputer keeps the focused VIP number');
    assert.equal(accounts.get(96).priorityPlan, 'VIP');
    assert.equal(accounts.get(89).priority, 2, 'mistral must not be overwritten by the SVIP 3');
    assert.equal(accounts.get(89).priorityPlan, 'VIP');
    assert.equal(accounts.get(41).priority, 1);
    assert.equal(accounts.get(41).priorityPlan, 'VIP');

    assert.deepEqual(accounts.get(96).planNames, ['VIP', 'SVIP'], 'both plans use this channel');
    assert.deepEqual(accounts.get(89).planNames, ['VIP', 'SVIP'], 'names follow appearance order');
    assert.deepEqual(accounts.get(41).planNames, ['VIP', 'SVIP']);
    assert.deepEqual(result.peerPlans, ['SVIP'], 'the header keeps the focused plan and marks the peer');
});

test('focus=SVIP: the same channels flip to the SVIP attribution', () => {
    const result = stage.buildStageFromTraces(svipTrace, [vipTrace, svipTrace], false, NOW, t);
    const accounts = byChannel(result.accounts);

    assert.equal(accounts.get(89).priority, 3, 'mistral is SVIP top tier');
    assert.equal(accounts.get(89).priorityPlan, 'SVIP');
    assert.equal(accounts.get(96).priority, 2, 'ds-runcomputer must not keep the VIP 3');
    assert.equal(accounts.get(96).priorityPlan, 'SVIP');
    assert.equal(accounts.get(41).priority, 1);
    assert.deepEqual(result.peerPlans, ['VIP'], 'the VIP trace is the concurrent peer now');
    assert.ok(result.callers.some((caller) => caller.planName === 'SVIP'), 'callers carry the plan they run in');
});

test('a channel only used by the non-focused plan keeps its own number and plan label', () => {
    const svipOnly = traceOf({
        id: 2,
        access_plan_name: 'SVIP',
        api_key_id: 8,
        candidates: [candidateOf(96, 'ds-runcomputer', 2), candidateOf(41, 'workbuddy', 1)],
    });
    const vipOnly = traceOf({
        id: 1,
        access_plan_name: 'VIP',
        candidates: [candidateOf(89, 'mistral', 2), candidateOf(41, 'workbuddy', 1)],
    });
    const accounts = byChannel(stage.buildStageFromTraces(vipOnly, [vipOnly, svipOnly], false, NOW, t).accounts);

    assert.equal(accounts.get(96).priorityPlan, 'SVIP', 'the priority belongs to the only plan that lists it');
    assert.equal(accounts.get(96).priority, 2);
    assert.deepEqual(accounts.get(96).planNames, ['SVIP']);
    assert.equal(accounts.get(89).priority, 2);
    assert.equal(accounts.get(89).priorityPlan, 'VIP');
    assert.deepEqual(accounts.get(41).planNames, ['VIP', 'SVIP'], 'the shared channel keeps both names');
});

test('single plan and no plan behave exactly like before (no new fields)', () => {
    const single = stage.buildStageFromTraces(vipTrace, [vipTrace], false, NOW, t);
    assert.equal(single.accounts.length, 3);
    for (const account of single.accounts) {
        assert.equal(account.priorityPlan, undefined, 'no per-plan label without a concurrent plan');
        assert.equal(account.planNames, undefined, 'no membership label without a concurrent plan');
    }
    assert.deepEqual(single.peerPlans, [], 'no peer plan badge');

    const plain = traceOf({ access_plan_name: undefined, candidates: [candidateOf(96, 'ds-runcomputer', 3)] });
    const withoutPlan = stage.buildStageFromTraces(plain, [plain], false, NOW, t);
    assert.equal(withoutPlan.accounts[0].priority, 3);
    assert.equal(withoutPlan.accounts[0].priorityPlan, undefined);
    assert.equal(withoutPlan.callers[0].planName, undefined, 'a trace without a plan renders no badge');
    assert.deepEqual(withoutPlan.peerPlans, []);
});

test('blank plan names are treated as no plan at all', () => {
    const blank = traceOf({ id: 3, access_plan_name: '   ', api_key_id: 9, candidates: [candidateOf(96, 'ds-runcomputer', 3)] });
    const result = stage.buildStageFromTraces(blank, [blank, vipTrace, svipTrace], false, NOW, t);
    assert.equal(result.callers[0].planName, undefined, 'a whitespace-only name is not a badge');
    assert.deepEqual(result.callers.map((caller) => caller.planName), [undefined, 'VIP', 'SVIP']);
    assert.deepEqual(result.peerPlans, ['VIP', 'SVIP'], 'only the real plans reach the header');

    const accounts = byChannel(result.accounts);
    assert.equal(accounts.get(96).priority, 3, 'the plan-less trace still owns the number it set');
    assert.equal(accounts.get(96).priorityPlan, undefined, 'no plan name to attribute it to');
    assert.deepEqual(accounts.get(96).planNames, ['VIP', 'SVIP'], 'the shared channel still lists both plans');
    assert.equal(accounts.get(89).priorityPlan, 'VIP', 'channels from a real plan keep their label');
});

test('callers and request rows carry VIP / SVIP', () => {
    const result = stage.buildStageFromTraces(vipTrace, [vipTrace, svipTrace], false, NOW, t);
    const plans = result.callers.map((caller) => caller.planName);
    assert.deepEqual(plans, ['VIP', 'SVIP'], 'each caller card names its own plan');

    const rows = stage.buildRequestRows([vipTrace, svipTrace], false, t);
    assert.deepEqual(rows.map((row) => row.planName), ['VIP', 'SVIP']);

    const plainRows = stage.buildRequestRows([traceOf({ access_plan_name: '' })], false, t);
    assert.equal(plainRows[0].planName, undefined, 'no plan → no badge in the history row');
});
