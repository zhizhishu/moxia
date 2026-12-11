// Run from web/: node --test tests/access-plan-cache-sync.test.cjs
//
// A1 回归：方案写接口成功后必须把**接口返回的最新方案**同步写回列表缓存，而不是只
// invalidate 等异步 refetch。现场的脏写路径是：保存返回后编辑器立刻把本地状态当成
// 「服务端已是最新」重置，而列表缓存还是旧优先级 → 下一帧按旧缓存重新同步 → 用户接着
// 点 +/- 就把旧优先级写脏进库。
//
// 覆盖：upsertAccessPlanInList 的纯函数契约（就地替换 / 保序 / 其他元素引用不变 /
// 返回新数组不改入参 / 空缓存 undefined / 未命中追加），以及 access-plan.ts 里 6 个
// 写接口都经同一个同步写收尾。
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const API = 'src/api/endpoints/access-plan.ts';

// 生产 TS 直接加载：三个运行时依赖全部用桩顶掉（模块 id 与源码里的写发一字不差）。
const api = load(API, {
    '@tanstack/react-query': {
        useMutation: () => ({ mutate: () => {} }),
        useQuery: () => ({ data: undefined }),
        useQueryClient: () => ({ setQueryData: () => {}, invalidateQueries: () => {} }),
    },
    '../client': { apiClient: { get: async () => [], post: async () => null, delete: async () => null } },
    '@/lib/logger': { logger: { log() {}, error() {}, warn() {}, debug() {} } },
});
const upsert = api.upsertAccessPlanInList;

const targetOf = (over = {}) => ({
    request_model: 'deepseek-v4.1-flash',
    channel_id: 96,
    upstream_model: 'deepseek-v4.1-flash',
    priority: 3,
    weight: 1,
    enabled: true,
    ...over,
});
const planOf = (over = {}) => ({
    id: 3,
    slug: 'vip',
    display_name: 'VIP',
    enabled: true,
    is_default: false,
    default_multiplier: 1,
    billing_rules: [],
    route_targets: [],
    member_channel_ids: [],
    ...over,
});

test('a saved plan replaces its cached copy in place and keeps every other element', () => {
    const vip = planOf({ id: 1, slug: 'vip', display_name: 'VIP' });
    const svip = planOf({ id: 2, slug: 'svip', display_name: 'SVIP' });
    const ssvip = planOf({ id: 3, slug: 'ssvip', display_name: 'SSVIP' });
    const list = [vip, svip, ssvip];

    const updated = planOf({ id: 2, slug: 'svip', display_name: 'SVIP', route_targets: [targetOf({ channel_id: 89, priority: 3 })] });
    const next = upsert(list, updated);

    assert.notEqual(next, list, 'the updater must return a new array (React Query compares by reference)');
    assert.deepEqual(next.map((plan) => plan.id), [1, 2, 3], 'the list order must not change');
    assert.equal(next[1], updated, 'the hit must be the server copy, not a merge');
    assert.equal(next[0], vip, 'other plans keep their identity');
    assert.equal(next[2], ssvip, 'other plans keep their identity');
    assert.equal(next[1].route_targets[0].priority, 3, 'the newest priorities are readable immediately');
});

test('the input array is never mutated', () => {
    const svip = planOf({ id: 2, slug: 'svip', display_name: 'SVIP' });
    const list = [svip];
    const updated = planOf({ id: 2, slug: 'svip', display_name: 'SVIP', route_targets: [targetOf()] });

    upsert(list, updated);

    assert.equal(list.length, 1, 'length unchanged');
    assert.equal(list[0], svip, 'the cached element is still the old object');
    assert.deepEqual(list[0].route_targets, [], 'the old plan still holds the old priorities');
});

test('an empty (undefined) cache stays undefined so no query data is fabricated', () => {
    assert.equal(upsert(undefined, planOf()), undefined, 'undefined in → undefined out');
    assert.equal(upsert(undefined, planOf({ id: 0 })), undefined);
});

test('an empty list and a miss both append the fresh plan at the end', () => {
    const only = planOf({ id: 9, slug: 'trial', display_name: 'Trial' });
    assert.deepEqual(upsert([], only), [only]);

    const vip = planOf({ id: 1, slug: 'vip', display_name: 'VIP' });
    const appended = upsert([vip], only);
    assert.equal(appended.length, 2);
    assert.equal(appended[0], vip, 'the existing plan is untouched');
    assert.equal(appended[1], only, 'the miss is appended, not prepended');
});

test('every plan writer synchronises the response into the list cache before invalidating', () => {
    const source = readFileSync(path.join(ROOT, API), 'utf8');
    assert.match(source, /export function upsertAccessPlanInList\(/, 'the pure helper must be exported for this contract');
    assert.match(source, /setQueryData<AccessPlanServer\[\]>\(ACCESS_PLAN_LIST_KEY, \(prev\) => upsertAccessPlanInList\(prev, data\)\)/,
        'the write must target the same list key the query reads');
    const syncCalls = source.match(/syncAccessPlanCache\(queryClient, data\)/g) ?? [];
    assert.equal(syncCalls.length, 6, 'update / prompt / route-prompt / billing / members / route-targets all sync');
    const helper = source.slice(source.indexOf('function syncAccessPlanCache'), source.indexOf('function normalizeAccessPlan'));
    const writeAt = helper.indexOf('setQueryData');
    const invalidateAt = helper.indexOf('invalidateAccessPlans(queryClient)');
    assert.ok(writeAt >= 0 && invalidateAt > writeAt, 'the synchronous write must happen before the async invalidation');
});
