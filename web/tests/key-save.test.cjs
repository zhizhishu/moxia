const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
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

test('管理员新建且真勾过方案：常用字段照发，退役的审查字段不出现', () => {
    const body = keySaveBody({ ...draft({}), existing: null, isAdmin: true, plansTouched: true });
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
    // 只改名 / 额度 / 开关：协议没动过，就不发这一格（库里原配置原样留着）。
    assert.equal(Object.hasOwn(body, 'endpoint_families'), false);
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
    assert.equal(Object.hasOwn(body, 'endpoint_families'), false, '没动过协议同样不发');
    assertNoAuditFields(body);
});

test('默认方案不在绑定列表里时退回第一个；没绑方案时不发方案字段', () => {
    const body = keySaveBody({
        ...draft({ planIDs: [3, 4], defaultPlanID: 9 }),
        existing: null,
        isAdmin: true,
        plansTouched: true,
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

test('管理员真动过方案 / 显式绑定的 Key / 新建真勾过方案：方案字段照发', () => {
    const touched = keySaveBody({ ...draft({ planIDs: [3], defaultPlanID: 3 }), existing: followsKey, isAdmin: true, plansTouched: true });
    assert.deepEqual(touched.access_plan_ids, [3], '动过方案就是管理员的显式意图');
    assert.equal(touched.default_access_plan_id, 3);

    const explicit = keySaveBody({ ...draft({}), existing: { ...legacyKey, access_plan_follows_user: false }, isAdmin: true });
    assert.deepEqual(explicit.access_plan_ids, [3, 4], '本来就是显式绑定的 Key 不会掉绑定');
    assert.equal(explicit.default_access_plan_id, 4);

    const created = keySaveBody({ ...draft({}), existing: null, isAdmin: true, plansTouched: true });
    assert.deepEqual(created.access_plan_ids, [3, 4], '新建真勾过方案就是显式绑定');
    assert.equal(created.default_access_plan_id, 4);
});

// ---- 新建默认继承主人主档（方案 1B） ----------------------------------------
// 后端 createAPIKey 只有看到 access_plan_ids / default_access_plan_id 才走 APIKeyAccessPlanSet。
// 弹窗里「打开就带上主人主档的方案」只是展示初值，不是管理员的选择：没真勾过方案就一个方案字段
// 都不发，新建出来的 Key 才真是「跟随主人主档」；否则一落地就被钉成显式绑定（本次要修的回归）。
test('管理员新建没碰过方案：access_plan_ids / default_access_plan_id 都不发（后端继承主人主档）', () => {
    for (const plansTouched of [undefined, false]) {
        const body = keySaveBody({ ...draft({}), existing: null, isAdmin: true, plansTouched });
        assert.equal(body.user_id, 7, '归属照发（锁定的归属也靠这个字段落库）');
        assert.equal(Object.hasOwn(body, 'access_plan_ids'), false, `plansTouched=${plansTouched} 不该发方案清单`);
        assert.equal(Object.hasOwn(body, 'default_access_plan_id'), false);
        assert.equal(body.name, '笔记本');
        assert.deepEqual(body.endpoint_families, ['openai-compatible', 'anthropic'], '其余字段照旧');
        assertNoAuditFields(body);
    }
});

test('管理员新建真勾过方案：只发他勾的那份（显式绑定）', () => {
    const body = keySaveBody({ ...draft({ planIDs: [5], defaultPlanID: 5 }), existing: null, isAdmin: true, plansTouched: true });
    assert.deepEqual(body.access_plan_ids, [5]);
    assert.equal(body.default_access_plan_id, 5);
});

test('编辑的老规矩没变：显式绑定 / 老数据照发，跟随主档的没动过就不发', () => {
    const legacy = keySaveBody({ ...draft({}), existing: legacyKey, isAdmin: true });
    assert.deepEqual(legacy.access_plan_ids, [3, 4], '老 Key 没有 follows 标记，编辑照旧发方案');
    assert.equal(legacy.default_access_plan_id, 4);

    const follows = keySaveBody({ ...draft({}), existing: followsKey, isAdmin: true });
    assert.equal(Object.hasOwn(follows, 'access_plan_ids'), false, '跟随主档 + 没动过 = 不发');

    const followsTouched = keySaveBody({ ...draft({ planIDs: [3], defaultPlanID: 3 }), existing: followsKey, isAdmin: true, plansTouched: true });
    assert.deepEqual(followsTouched.access_plan_ids, [3], '真勾过就变显式');
});

// 弹窗里换归属：编辑是归属迁移（旧行为：换成新主人的方案并显式写入），新建则只换人，
// 不算一次「显式方案选择」（顺手清掉给旧主人勾过的方案），否则新建出来的 Key 会被钉成显式绑定。
// 无条件置 true 只能来自真勾方案 / 改默认项那一处。
test('抽屉里换归属：编辑照旧迁移方案（显式），新建不钉显式（只清旧选择）', () => {
    const src = readFileSync(path.resolve(__dirname, '../src/components/modules/key/components/key-drawer.tsx'), 'utf8');
    const start = src.indexOf('const changeOwner');
    assert.notEqual(start, -1, 'key-drawer 里应有 changeOwner');
    const end = src.indexOf('\n    };', start);
    assert.ok(end > start, 'changeOwner 的结尾应能定位');
    const block = src.slice(start, end);
    assert.doesNotMatch(block, /setPlansTouched\(true\)/, '换归属不能无条件把继承钉成显式绑定');
    assert.match(block, /setPlansTouched\(!!apiKey\)/, '编辑（有 apiKey）= 归属迁移照旧显式；新建 = 回到继承');
    assert.match(block, /set\(\{ userID: id/, '归属仍然立刻写进草稿');
    assert.equal([...src.matchAll(/setPlansTouched\(true\)/g)].length, 1, '整个弹窗只有「真勾方案」那一处置 true');
});

test('普通用户：跟随与否都不发方案字段', () => {
    const body = keySaveBody({ ...draft({ planIDs: [3, 4] }), existing: followsKey, isAdmin: false, plansTouched: true });
    assert.equal(Object.hasOwn(body, 'access_plan_ids'), false);
    assert.equal(Object.hasOwn(body, 'default_access_plan_id'), false);
    assert.equal(body.user_id, undefined);
});

// ---- 协议：全部 vs 白名单（B2） -------------------------------------------
// 后端把 endpoint_families 当整格覆盖：空数组 / nil = 不限制（全部协议），非空 = 白名单。
// 所以「这次到底真动没动过协议」决定发不发这一格：没动过就整个不发，库里的原配置
// （包括认不出的写法）原样留着；真动过才按模式发 [] 或勾选的清单。
const FOUR = ['openai-compatible', 'anthropic', 'gemini', 'video'];
const unknownKey = { ...legacyKey, endpoint_families: ['mystery-proto'] };

test('新建：全协议发空数组（= 不限制），白名单发勾选的清单', () => {
    const all = keySaveBody({ ...draft({ families: [...FOUR], familyMode: 'all', familiesTouched: true }), existing: null, isAdmin: true });
    assert.deepEqual(all.endpoint_families, [], '全部协议 = 空数组，后端按不限制存');

    const subset = keySaveBody({ ...draft({ families: ['anthropic'], familyMode: 'allowlist', familiesTouched: true }), existing: null, isAdmin: true });
    assert.deepEqual(subset.endpoint_families, ['anthropic']);

    // 新建时没传 familiesTouched 也按「这次就是要这么建」算，不会把白名单漏成不限制。
    const untouchedCreate = keySaveBody({ ...draft({ families: ['gemini'], familyMode: 'allowlist' }), existing: null, isAdmin: true });
    assert.deepEqual(untouchedCreate.endpoint_families, ['gemini']);
});

test('白名单把四个都勾上也还是白名单：发四个，不是空数组', () => {
    const body = keySaveBody({ ...draft({ families: [...FOUR], familyMode: 'allowlist', familiesTouched: true }), existing: legacyKey, isAdmin: true });
    assert.deepEqual(body.endpoint_families, [...FOUR], '显式白名单四个 ≠ 不限制');
});

test('编辑没动过协议：endpoint_families 整格不发，库里原配置保留', () => {
    const body = keySaveBody({ ...draft({ name: '只改名', families: [...FOUR], familyMode: 'all' }), existing: legacyKey, isAdmin: true });
    assert.equal(body.name, '只改名');
    assert.equal(Object.hasOwn(body, 'endpoint_families'), false, '没动过协议就不发这一格');

    const unchanged = keySaveBody({ ...draft({ families: ['anthropic'], familyMode: 'allowlist', familiesTouched: false }), existing: legacyKey, isAdmin: true });
    assert.equal(Object.hasOwn(unchanged, 'endpoint_families'), false);
});

test('编辑认不出的配置：没动过就不发，真动了才改写', () => {
    const untouched = keySaveBody({ ...draft({ name: '旧 Key', families: [], familyMode: 'allowlist' }), existing: unknownKey, isAdmin: true });
    assert.equal(Object.hasOwn(untouched, 'endpoint_families'), false, '认不出的写法不能被空清单覆盖成不限制');

    const fixed = keySaveBody({ ...draft({ families: ['anthropic'], familyMode: 'allowlist', familiesTouched: true }), existing: unknownKey, isAdmin: true });
    assert.deepEqual(fixed.endpoint_families, ['anthropic'], '管理员重新选过就照选的发');
});

test('编辑真动过：全协议发空数组，白名单只发勾选的那些，空清单直接报错', () => {
    const all = keySaveBody({ ...draft({ families: [...FOUR], familyMode: 'all', familiesTouched: true }), existing: legacyKey, isAdmin: true });
    assert.deepEqual(all.endpoint_families, [], '改成不限制 = 空数组');

    const subset = keySaveBody({ ...draft({ families: ['openai-compatible', 'video'], familyMode: 'allowlist', familiesTouched: true }), existing: legacyKey, isAdmin: true });
    assert.deepEqual(subset.endpoint_families, ['openai-compatible', 'video']);

    // 白名单一个都没选：不能默默变成「不限制」，也不能静默不写——直接报错，让调用方先拦住。
    assert.throws(
        () => keySaveBody({ ...draft({ families: [], familyMode: 'allowlist', familiesTouched: true }), existing: legacyKey, isAdmin: true }),
        /allowlist needs at least one family/,
    );
});

test('老调用方不传 familyMode：新建照发清单，编辑没声明动过就一律不发', () => {
    const created = keySaveBody({ ...draft({ families: ['gemini'] }), existing: null, isAdmin: true });
    assert.deepEqual(created.endpoint_families, ['gemini'], '新建保持老行为');

    // 编辑不看 mode：只要没声明 familiesTouched，就不拿此刻看到的清单覆盖库里的配置。
    const edited = keySaveBody({ ...draft({ families: ['anthropic'] }), existing: legacyKey, isAdmin: true });
    assert.equal(Object.hasOwn(edited, 'endpoint_families'), false);

    const touched = keySaveBody({ ...draft({ families: ['anthropic'] }), existing: legacyKey, isAdmin: true, familiesTouched: true });
    assert.deepEqual(touched.endpoint_families, ['anthropic'], '显式声明动过才发');
});

test('显式白名单空清单：新建 / 动过的编辑直接报错，没动过的编辑仍不发，老调用方照旧', () => {
    const bad = { families: [], familyMode: 'allowlist', familiesTouched: true };
    assert.throws(() => keySaveBody({ ...draft(bad), existing: null, isAdmin: true }), /allowlist needs at least one family/, '新建时静默不发 → 后端会漏成不限制');
    assert.throws(() => keySaveBody({ ...draft(bad), existing: legacyKey, isAdmin: true }), /allowlist needs at least one family/, '动过的编辑同理');

    // 没动过的编辑仍然整格不发：库里认不出的旧配置不该因为一次改名被覆盖。
    const untouched = keySaveBody({ ...draft({ ...bad, familiesTouched: false }), existing: legacyKey, isAdmin: true });
    assert.equal(Object.hasOwn(untouched, 'endpoint_families'), false);

    // 没传 familyMode 的老调用方：保持老形状（原样发，空数组也照发），helper 不替它猜意图。
    const legacyCreate = keySaveBody({ ...draft({ families: [] }), existing: null, isAdmin: true });
    assert.deepEqual(legacyCreate.endpoint_families, []);
    const legacyTouched = keySaveBody({ ...draft({ families: [] }), existing: legacyKey, isAdmin: true, familiesTouched: true });
    assert.deepEqual(legacyTouched.endpoint_families, []);

    // 只有「全部协议」（且新建 / 真动过）才是合法的空数组。
    const explicitAll = keySaveBody({ ...draft({ families: [], familyMode: 'all', familiesTouched: true }), existing: null, isAdmin: true });
    assert.deepEqual(explicitAll.endpoint_families, []);
});
