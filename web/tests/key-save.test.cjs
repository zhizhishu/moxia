const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

// Key 弹窗（新建 / 编辑）保存时的整行 body：后端 model.APIKey 整行 Save，
// 所以「发什么」直接等于「库里存什么」，这里按管理员 / 普通用户 × 新建 / 编辑
// 逐个核：常用字段照发、退役的审查字段绝不出现。
const { keySaveBody } = load('src/components/modules/key/lib/key-save.ts');

const draft = (over) => ({
    name: '  笔记本 ',
    userID: 7,
    enabled: true,
    expireAt: 1_800_000_000,
    maxCost: 12.5,
    modelMode: 'only',
    models: ['claude-sonnet-4.5', 'gpt-5.1-codex'],
    families: ['openai-compatible', 'anthropic'],
    planIDs: [3, 4],
    defaultPlanID: 4,
    ...over,
});

// 升级前缓存在页面里的旧 Key：还带着两个已退役的审查字段。
const legacyKey = {
    id: 11,
    name: 'old',
    api_key: 'fixture-key-not-a-secret',
    user_id: 7,
    enabled: true,
    expire_at: 1_800_000_000,
    max_cost: 12.5,
    request_audit: true,
    request_audit_threshold: 0.8,
};

const AUDIT_KEYS = ['request_audit', 'request_audit_threshold'];

function assertNoAuditFields(body) {
    for (const key of AUDIT_KEYS) {
        assert.equal(Object.hasOwn(body, key), false, `${key} 已退役，不该出现在保存 body 里`);
    }
}

test('管理员新建：常用字段照发，退役的审查字段不出现', () => {
    const body = keySaveBody({ ...draft({}), existing: null, isAdmin: true });
    assert.equal(body.name, '笔记本', '首尾空格去掉');
    assert.equal(body.user_id, 7, '管理员能定归属');
    assert.equal(body.enabled, true);
    assert.equal(body.expire_at, 1_800_000_000);
    assert.equal(body.max_cost, 12.5);
    assert.equal(body.supported_models, 'claude-sonnet-4.5,gpt-5.1-codex');
    assert.deepEqual(body.endpoint_families, ['openai-compatible', 'anthropic']);
    assert.deepEqual(body.access_plan_ids, [3, 4]);
    assert.equal(body.default_access_plan_id, 4);
    assertNoAuditFields(body);
});

test('管理员编辑：旧对象带着审查字段，也不按原值回传', () => {
    const body = keySaveBody({
        ...draft({ enabled: false, maxCost: 0, modelMode: 'all', models: [] }),
        existing: legacyKey,
        isAdmin: true,
    });
    assert.equal(body.enabled, false, '值一律从草稿取，不从旧对象取');
    assert.equal(body.max_cost, 0, '0 = 不限');
    assert.equal(body.supported_models, '', '不限模型 = 空串');
    assert.equal(body.name, '笔记本');
    assertNoAuditFields(body);
    assert.equal(Object.hasOwn(body, 'api_key'), false, 'key 本身不随保存回传');
});

test('普通用户新建：不发归属和方案绑定，其余照发', () => {
    const body = keySaveBody({ ...draft({}), existing: null, isAdmin: false });
    assert.equal(body.user_id, undefined, '普通用户传了后端也不认，干脆不发');
    assert.equal(Object.hasOwn(body, 'access_plan_ids'), false);
    assert.equal(Object.hasOwn(body, 'default_access_plan_id'), false);
    assert.equal(body.name, '笔记本');
    assert.equal(body.expire_at, 1_800_000_000);
    assert.equal(body.max_cost, 12.5);
    assert.equal(body.supported_models, 'claude-sonnet-4.5,gpt-5.1-codex');
    assert.deepEqual(body.endpoint_families, ['openai-compatible', 'anthropic']);
    assertNoAuditFields(body);
});

test('普通用户编辑：旧对象带审查字段也不回传，归属和方案都不发', () => {
    const body = keySaveBody({
        ...draft({ name: 'old', modelMode: 'all', models: [], planIDs: [], defaultPlanID: undefined }),
        existing: legacyKey,
        isAdmin: false,
    });
    assert.equal(body.supported_models, '');
    assert.equal(body.user_id, undefined);
    assert.equal(Object.hasOwn(body, 'access_plan_ids'), false);
    assertNoAuditFields(body);
});

test('默认方案不在绑定列表里时退回第一个；没绑方案时不发方案字段', () => {
    const body = keySaveBody({
        ...draft({ planIDs: [3, 4], defaultPlanID: 9 }),
        existing: null,
        isAdmin: true,
    });
    assert.deepEqual(body.access_plan_ids, [3, 4]);
    assert.equal(body.default_access_plan_id, 3, '默认项失效时退回列表第一个');
    const none = keySaveBody({ ...draft({ planIDs: [], defaultPlanID: undefined }), existing: null, isAdmin: true });
    assert.equal(Object.hasOwn(none, 'access_plan_ids'), false);
    assert.equal(Object.hasOwn(none, 'default_access_plan_id'), false);
    assertNoAuditFields(none);
});

// ---- 回归：跟随主人主档的 Key 不能被一次改名改成显式绑定 -------------------
// 后端 APIKeyUpdate 看到 access_plan_ids / default_access_plan_id 就会再走
// APIKeyAccessPlanSet，把那把 Key 从「跟随主人主档」改成显式绑定
// （access_plan_follows_user 置 false）。所以弹窗里没动过方案的改名必须不发这两个字段。
const followsKey = { ...legacyKey, access_plan_follows_user: true };

test('管理员只改名：跟随主档的 Key 一个方案字段都不带', () => {
    const body = keySaveBody({ ...draft({ name: '改过名的 Key' }), existing: followsKey, isAdmin: true, plansTouched: false });
    assert.equal(body.name, '改过名的 Key', '新名字要发出去');
    assert.equal(body.user_id, 7, '归属照旧发（没换人）');
    assert.equal(Object.hasOwn(body, 'access_plan_ids'), false, '没动过方案就不能把绑定发成显式');
    assert.equal(Object.hasOwn(body, 'default_access_plan_id'), false);
    assertNoAuditFields(body);

    // 弹窗的初值就是 false：不传 plansTouched 也按「没动过」处理。
    const implicit = keySaveBody({ ...draft({ name: '改过名的 Key' }), existing: followsKey, isAdmin: true });
    assert.equal(Object.hasOwn(implicit, 'access_plan_ids'), false);
    assert.equal(Object.hasOwn(implicit, 'default_access_plan_id'), false);
});

test('管理员真动过方案 / 显式绑定的 Key / 新建：方案字段照发', () => {
    const touched = keySaveBody({ ...draft({ planIDs: [3], defaultPlanID: 3 }), existing: followsKey, isAdmin: true, plansTouched: true });
    assert.deepEqual(touched.access_plan_ids, [3], '动过方案就是管理员的显式意图');
    assert.equal(touched.default_access_plan_id, 3);

    const explicit = keySaveBody({ ...draft({}), existing: { ...legacyKey, access_plan_follows_user: false }, isAdmin: true });
    assert.deepEqual(explicit.access_plan_ids, [3, 4], '本来就是显式绑定的 Key 不会掉绑定');
    assert.equal(explicit.default_access_plan_id, 4);

    const created = keySaveBody({ ...draft({}), existing: null, isAdmin: true });
    assert.deepEqual(created.access_plan_ids, [3, 4], '新建不受影响');
    assert.equal(created.default_access_plan_id, 4);
});

test('普通用户：跟随与否都不发方案字段', () => {
    const body = keySaveBody({ ...draft({ planIDs: [3, 4] }), existing: followsKey, isAdmin: false, plansTouched: true });
    assert.equal(Object.hasOwn(body, 'access_plan_ids'), false);
    assert.equal(Object.hasOwn(body, 'default_access_plan_id'), false);
    assert.equal(body.user_id, undefined);
});
