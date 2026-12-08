// Run from web/: node --test tests/channel-plan-unit.test.cjs
//
// 渠道 × 方案绑定的纯函数层（src/components/modules/channel/channel-plan-utils.ts）。
// 这一层零 React、零副作用，用 load-typescript 直接跑真模块，不打任何替身逻辑。
//
// 口径（与本文件的断言一一对应）：
//   normalizePlanIds        只留正整数、去重、升序；null/undefined → []
//   samePlanIds             归一化后逐位相等（顺序、重复、null 都不算差异）
//   sortAccessPlansForDisplay  副本排序：sort ?? 0 升序，再按 id 升序
//   resolveChannelBoundPlans   渠道自己的 access_plan_ids 是主口径；
//                              只有「字段整块缺失」才退回按方案成员反查；
//                              [] 与 null 都是最终答案，不猜；返回值按展示序排列。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const apiTypes = load('src/api/endpoints/channel/hooks/types.ts');
const plans = load('src/components/modules/channel/channel-plan-utils.ts', {
    '@/api/endpoints/channel/hooks/types': apiTypes,
});

const { normalizePlanIds, samePlanIds, sortAccessPlansForDisplay, resolveChannelBoundPlans } = plans;
const plan = (id, extra = {}) => ({ id, slug: `s${id}`, display_name: `Plan ${id}`, sort: id, member_channel_ids: [], ...extra });
const ids = (rows) => rows.map((row) => row.id);

test('normalizePlanIds: positive ints only, deduped, ascending; null/undefined are "unbound"', () => {
    assert.deepEqual(normalizePlanIds([3, 1, 1, 2]), [1, 2, 3]);
    // 0 / 负数 / 小数 / 字符串一律丢掉（后端 ID 只有正整数，脏值不配变成绑定）
    assert.deepEqual(normalizePlanIds([0, -3, 2.5, 4, '7']), [4]);
    assert.deepEqual(normalizePlanIds([10, 2]), [2, 10], '按数值升序，不是字典序');
    assert.deepEqual(normalizePlanIds([]), []);
    assert.deepEqual(normalizePlanIds(null), []);
    assert.deepEqual(normalizePlanIds(undefined), []);
});

test('normalizePlanIds: never mutates the caller array and always returns a fresh one', () => {
    const input = [3, 1, 3];
    const out = normalizePlanIds(input);
    assert.deepEqual(input, [3, 1, 3]);
    assert.notEqual(out, input);
    const empty = normalizePlanIds(input.slice(0, 1));
    assert.notEqual(empty, input.slice(0, 1));
});

test('samePlanIds: order, duplicates and null/undefined collapse to the same set', () => {
    assert.equal(samePlanIds([2, 1], [1, 2]), true, '勾选顺序不是改动');
    assert.equal(samePlanIds([1, 1, 2], [2, 1]), true, '重复不是改动');
    assert.equal(samePlanIds([], undefined), true, '没绑 ≡ 字段缺失');
    assert.equal(samePlanIds(null, []), true);
    assert.equal(samePlanIds(undefined, null), true);
    assert.equal(samePlanIds([0], []), true, '脏值归一后也是没绑');
    assert.equal(samePlanIds([1], [1, 2]), false);
    assert.equal(samePlanIds([1, 2], [2, 3]), false);
    assert.equal(samePlanIds([1], []), false, '从没绑到绑了必须算改动');
});

test('sortAccessPlansForDisplay: sort ?? 0 then id, copy only, missing sort treated as 0', () => {
    const rows = [
        { id: 9, sort: 2 },
        { id: 4, sort: undefined },
        { id: 7, sort: 2 },
        { id: 2, sort: null },
        { id: 1, sort: 1 },
    ];
    const out = sortAccessPlansForDisplay(rows);
    assert.deepEqual(ids(out), [2, 4, 1, 7, 9], 'sort 0（含缺省）最前，同 sort 再按 id 升序');
    assert.notEqual(out, rows);
    assert.deepEqual(ids(rows), [9, 4, 7, 2, 1], '入参顺序不许被就地改掉');
    assert.deepEqual(sortAccessPlansForDisplay(null), []);
    assert.deepEqual(sortAccessPlansForDisplay(undefined), []);
});

test('resolveChannelBoundPlans: access_plan_ids 是主口径，按展示序返回 id/label/enabled', () => {
    const catalog = [plan(3, { sort: 2 }), plan(1, { sort: 1 }), plan(2, { sort: 1 })];
    const bound = resolveChannelBoundPlans({ id: 7, access_plan_ids: [3, 1] }, catalog);
    assert.deepEqual(ids(bound), [1, 3], '只留真绑的，顺序按 sort 再 id（不是按 access_plan_ids 的顺序）');
    assert.deepEqual(bound[0], { id: 1, label: 'Plan 1', enabled: true });
});

test('resolveChannelBoundPlans: 空数组是最终答案，即使方案成员里有这个渠道也不回退', () => {
    const catalog = [
        plan(1, { member_channel_ids: [7] }),
        plan(2, { member_channel_ids: [7, 8] }),
    ];
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: [] }, catalog), []);
    // 对照：同样的方案清单，字段缺失时才走成员反查
    assert.deepEqual(ids(resolveChannelBoundPlans({ id: 7 }, catalog)), [1, 2]);
});

test('resolveChannelBoundPlans: 只有 undefined 才回退成员反查，null 不回退', () => {
    const catalog = [plan(1, { member_channel_ids: [7] }), plan(2, { member_channel_ids: [8] })];
    assert.deepEqual(ids(resolveChannelBoundPlans({ id: 7 }, catalog)), [1], '字段缺失 → 按 member_channel_ids 反查');
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: null }, catalog), [], 'null 就是没绑');
    assert.deepEqual(ids(resolveChannelBoundPlans({ id: 8 }, catalog)), [2]);
    assert.deepEqual(resolveChannelBoundPlans({ id: 9 }, catalog), [], '谁都没勾它');
});

test('resolveChannelBoundPlans: 反查忽略缺失/脏成员表，绑定不存在的方案 ID 直接丢掉', () => {
    const catalog = [plan(1, { member_channel_ids: null }), plan(2, { member_channel_ids: [0, 7] }), plan(3)];
    assert.deepEqual(ids(resolveChannelBoundPlans({ id: 7 }, catalog)), [2]);
    assert.deepEqual(ids(resolveChannelBoundPlans({ id: 7, access_plan_ids: [3, 99] }, catalog)), [3]);
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: [99] }, catalog), []);
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: [1, 1] }, [plan(1)]).length, 1, '重复 ID 不重复出徽章');
});

test('resolveChannelBoundPlans: 标签用 display_name 去空白，空则退回 slug', () => {
    const catalog = [
        plan(1, { display_name: '  Pro  ', slug: 'pro' }),
        plan(2, { display_name: '   ', slug: 'vip' }),
        plan(3, { display_name: null, slug: 'team' }),
        plan(4, { display_name: '', slug: '' }),
    ];
    const bound = resolveChannelBoundPlans({ id: 7, access_plan_ids: [1, 2, 3, 4] }, catalog);
    assert.deepEqual(bound.map((row) => row.label), ['Pro', 'vip', 'team', '']);
});

test('resolveChannelBoundPlans: enabled 缺省算启用，显式 false 原样透出', () => {
    const catalog = [plan(1, { enabled: false }), plan(2, { enabled: true }), plan(3)];
    const bound = resolveChannelBoundPlans({ id: 7, access_plan_ids: [1, 2, 3] }, catalog);
    assert.deepEqual(bound.map((row) => row.enabled), [false, true, true]);
});

test('resolveChannelBoundPlans: 方案清单没加载时解出空数组（由调用方用 plansLoaded 区分）', () => {
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: [1] }, []), []);
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: [1] }, null), []);
    assert.deepEqual(resolveChannelBoundPlans({ id: 7, access_plan_ids: [1] }, undefined), []);
});
