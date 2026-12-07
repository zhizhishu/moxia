// Run from web/: node --test tests/plan-multiplier-pricing.test.cjs
//
// 方案倍率 × 模型单独倍率 的计费口径（Track B / C）回归：
//   1) effectiveMultiplier = 方案默认倍率 × 模型单独倍率；只认「启用 + 模型名 trim 后逐字相等」的规则，
//      没有规则 / 规则停用 / 没配默认倍率 → 模型倍率回落 1（不是 0、不是 NaN）。
//   2) isValidMultiplier：正数、最多 4 位小数；0 / 负数 / NaN / ±Infinity / 5 位小数全不合法。
//   3) formatMultiplier：收掉浮点噪声与零尾巴，但不许把 4 位小数或 1e-8 的最小积收成 0。
//   4) sharedBillingPlanNames：同一 billing_profile_id 的其他方案（不含自己、不含 0/空/负数），回显 planTitle。
//   5) computePlanModelPricing：只有 priced=true 才乘倍率；未定价（priced=false / 老后端没这个字段）原价照抄、
//      倍率一律 1，界面上不许出现「划线 3.00 → 生效 0.00」这种假折扣；命中规则前模型名先走 cleanOneMillionModelName。
//   6) 三语词条：Track B / C 的 33 条文案逐字锁定（zh_hans / zh_hant / en），占位符对称、整棵键树对称、
//      canonical 2-space 多行排版不被重排（CRLF / LF 都算保留原换行约定）。
//   7) 源码守卫：AccessPlan 带 billing_profile_id?: number、倍率口径只有 access-plan/helpers 一份、
//      无原生 <select>、方案预览只读、新增 UI 文件 ≤150 行（Item <500 行）、快捷弹层原样回传规则、
//      画布卡片的倍率过 formatMultiplier（不露 1.7999999999999998 这类噪声）。
//
// 倍率口径只有一份实现：所有倍率/价格断言都走 access-plan/helpers.ts 的真函数，别名走真 model-aliases.ts。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync, readdirSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const LOCALES = ['en', 'zh_hans', 'zh_hant'];
// FROZEN_VALUES 的三列顺序。
const VALUE_ORDER = ['zh_hans', 'zh_hant', 'en'];
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');

const aliases = load('src/lib/model-aliases.ts');
const helpers = load('src/components/modules/access-plan/helpers.ts', {
    '@/lib/model-aliases': aliases,
});
const planText = load('src/components/modules/access-plan/text.ts');

const {
    computePlanModelPricing,
    effectiveMultiplier,
    formatMultiplier,
    isValidMultiplier,
    sharedBillingPlanNames,
} = helpers;

// ── 夹具 ──────────────────────────────────────────────────────────────────────

const planOf = (over = {}) => ({
    id: 1,
    slug: 'vip',
    display_name: 'VIP',
    enabled: true,
    is_default: false,
    default_multiplier: 1,
    billing_rules: [],
    route_targets: [],
    ...over,
});

const ruleOf = (model_name, multiplier, over = {}) => ({ model_name, multiplier, ...over });

// 有价模型：五个价格都取二进制能整除的数（1 / 2 / 0.5 / 0.25 / 1.5），乘 3 后可以逐字比。
const pricedModel = (over = {}) => ({
    name: 'glm-5',
    input: 1,
    output: 2,
    cache_read: 0.5,
    cache_write: 0.25,
    per_call: 1.5,
    priced: true,
    source: 'manual',
    ...over,
});

// 默认 2 × 单独 1.5 = 3
const triplePlan = () => planOf({ default_multiplier: 2, billing_rules: [ruleOf('glm-5', 1.5)] });

// 倍率说明放 result.metadata 还是摊在 result 上由实现决定（现在 Item.tsx 读扁平字段）：两种都认，值必须一样。
const withMeta = (result) => ({ ...result, ...(result.metadata ?? {}) });

// ── 1. helpers 导出面 ─────────────────────────────────────────────────────────

test('access-plan/helpers 导出 Track B/C 的五个纯函数', () => {
    const surface = { effectiveMultiplier, isValidMultiplier, formatMultiplier, sharedBillingPlanNames, computePlanModelPricing };
    for (const [name, fn] of Object.entries(surface)) {
        assert.equal(typeof fn, 'function', `access-plan/helpers 缺少 ${name}`);
    }
});

// ── 2. effectiveMultiplier：默认倍率 × 单独倍率 ───────────────────────────────

test('生效倍率 = 方案默认倍率 × 模型单独倍率（两档都算，不是取其中一个）', () => {
    const hit = effectiveMultiplier(planOf({ default_multiplier: 2, billing_rules: [ruleOf('glm-5', 1.5)] }), 'glm-5');
    assert.equal(hit.multiplier, 3, '默认 2 × 单独 1.5 必须是 3');
    assert.equal(hit.defaultMultiplier, 2);
    assert.equal(hit.modelMultiplier, 1.5);
    assert.equal(hit.hasRule, true);
    assert.equal(hit.source, planText.accessPlanText('billing.modelRuleSource'), '命中规则时来源文案是「单独倍率」那一档');
});

test('没命中规则 / 规则停用 / 没配默认倍率 → 模型倍率回落 1，来源文案分得清', () => {
    const noRule = effectiveMultiplier(planOf({ default_multiplier: 1.5, billing_rules: [ruleOf('gpt-4', 3)] }), 'glm-5');
    assert.equal(noRule.multiplier, 1.5);
    assert.equal(noRule.modelMultiplier, 1);
    assert.equal(noRule.hasRule, false);
    assert.equal(noRule.source, planText.accessPlanText('billing.defaultSource'));

    const disabled = effectiveMultiplier(planOf({ default_multiplier: 2, billing_rules: [ruleOf('glm-5', 1.5, { enabled: false })] }), 'glm-5');
    assert.equal(disabled.hasRule, false, '停用的规则不参与计费');
    assert.equal(disabled.multiplier, 2);

    // 老数据/新建方案可能没有 default_multiplier：按 1 算，绝不能乘成 0。
    const bare = effectiveMultiplier(planOf({ default_multiplier: undefined }), 'glm-5');
    assert.deepEqual(
        { multiplier: bare.multiplier, defaultMultiplier: bare.defaultMultiplier, modelMultiplier: bare.modelMultiplier, hasRule: bare.hasRule },
        { multiplier: 1, defaultMultiplier: 1, modelMultiplier: 1, hasRule: false },
    );

    assert.notEqual(
        planText.accessPlanText('billing.modelRuleSource'),
        planText.accessPlanText('billing.defaultSource'),
        '两档来源文案必须能区分，否则界面上看不出倍率是从哪来的',
    );
});

test('只认启用、且模型名 trim 后逐字相等的规则', () => {
    const spaced = effectiveMultiplier(planOf({ default_multiplier: 1, billing_rules: [ruleOf('  glm-5  ', 2)] }), 'glm-5');
    assert.equal(spaced.hasRule, true, '规则名两边的空格要 trim 掉再比');
    assert.equal(spaced.multiplier, 2);

    const legacy = effectiveMultiplier(planOf({ billing_rules: [{ model_name: 'glm-5', multiplier: 4 }] }), 'glm-5');
    assert.equal(legacy.hasRule, true, 'enabled 缺省 = 启用（老数据没有这个字段）');

    // 同名的停用规则排在前面：必须继续往后找启用那条，而不是把默认倍率当结果。
    const firstDisabled = effectiveMultiplier(planOf({
        default_multiplier: 1,
        billing_rules: [ruleOf('glm-5', 9, { enabled: false }), ruleOf('glm-5', 3)],
    }), 'glm-5');
    assert.equal(firstDisabled.hasRule, true);
    assert.equal(firstDisabled.modelMultiplier, 3);

    // 逐字相等：大小写不同不算命中（清洗只清 [1m] 和首尾空格，不折大小写）。
    assert.equal(effectiveMultiplier(planOf({ billing_rules: [ruleOf('GLM-5', 5)] }), 'glm-5').hasRule, false);
});

// ── 3. isValidMultiplier：正数、最多 4 位小数 ────────────────────────────────

test('倍率校验：正数且最多 4 位小数（0 / 负数 / NaN / ±Infinity / 5 位小数都不合法）', () => {
    for (const value of [1, 0.0001, 0.5, 1.5, 1.2345, 2.5, 100]) {
        assert.equal(isValidMultiplier(value), true, `${value} 应该是合法倍率`);
    }
    for (const value of [0, -0.0001, -1, -3.5, NaN, Infinity, -Infinity, 1.23456, 0.00005, 1 / 3, 1.0000001]) {
        assert.equal(isValidMultiplier(value), false, `${value} 不该被当成合法倍率（0 会乘出免费价，超过 4 位小数存进库会漂）`);
    }
    // 公式是 Number.isFinite(v) && v > 0 && 4 位小数：非数字不进。
    for (const value of [undefined, null]) {
        assert.equal(isValidMultiplier(value), false, `${String(value)} 不是数字，不合法`);
    }
});

// ── 4. formatMultiplier：收掉小数尾巴 ────────────────────────────────────────

test('倍率显示收干净尾巴：不留 1.2100000000000002 / 3.0000，也不把最小积收成 0', () => {
    assert.equal(formatMultiplier(1), '1');
    assert.equal(formatMultiplier(3), '3');
    assert.equal(formatMultiplier(1.5), '1.5');
    assert.equal(formatMultiplier(2.5), '2.5');
    assert.equal(formatMultiplier(2.25), '2.25');
    assert.equal(formatMultiplier(0.0001), '0.0001');
    // isValidMultiplier 允许的 4 位小数必须原样留住，一个数字都不许被舍掉。
    assert.equal(formatMultiplier(1.2345), '1.2345');
    // 两个 4 位小数相乘的最小积（0.0001 × 0.0001 = 1e-8）不能被收成 0：那界面就读成「免费」了。
    assert.notEqual(formatMultiplier(0.0001 * 0.0001), '0');
    // 浮点噪声要收掉，读数是裸数字。
    assert.equal(formatMultiplier(1.1 * 1.1), '1.21', '1.2100000000000002 要收成 1.21');
    assert.equal(formatMultiplier(0.1 + 0.2), '0.3');
    assert.equal(formatMultiplier(1.05 * 1.05), '1.1025', '1.1025000000000001 要收成 1.1025');
    // 尾巴收干净：不许出现 '3.0' / '1.50' 这种带零的读数。
    for (const value of [1, 3, 1.5, 2.5, 1.25]) {
        assert.doesNotMatch(formatMultiplier(value), /\.\d*0$/, `${value} 的读法还带零尾巴`);
    }
});

test('1.2 × 1.5 的生效倍率格式化后是 1.8（1.7999999999999998 不许上界面）', () => {
    const hit = effectiveMultiplier(planOf({ default_multiplier: 1.2, billing_rules: [ruleOf('glm-5', 1.5)] }), 'glm-5');
    assert.equal(hit.defaultMultiplier, 1.2, '默认倍率原样带出');
    assert.equal(hit.modelMultiplier, 1.5, '模型倍率原样带出');
    // 只锁格式化结果：1.2 * 1.5 在 double 里不是精确 1.8，helper 内部保留完整精度是对的；
    // 界面/画布必须读成 1.8（所以 flow-cards 要过 formatMultiplier，见后面源码守卫）。
    assert.equal(formatMultiplier(hit.multiplier), '1.8');
});

// ── 5. sharedBillingPlanNames：同一个计费身份的其他方案 ──────────────────────

const profilePlans = () => [
    { id: 1, slug: 'alpha', display_name: 'Alpha', billing_profile_id: 7 },
    { id: 2, slug: 'beta', display_name: '', billing_profile_id: 7 },
    { id: 3, slug: 'gamma', display_name: 'Gamma', billing_profile_id: 8 },
    { id: 4, slug: 'delta', display_name: 'Delta' },
    { id: 5, slug: 'epsilon', display_name: 'Epsilon', billing_profile_id: 0 },
];

test('同一 billing_profile_id 的其他方案按 planTitle 回显：排除自己、排除 0/空/负数', () => {
    const plans = profilePlans();
    assert.deepEqual(sharedBillingPlanNames(plans, plans[0]).sort(), ['beta'], '自己不算；display_name 为空回落到 slug');
    assert.deepEqual(sharedBillingPlanNames(plans, plans[1]).sort(), ['Alpha']);
    assert.deepEqual(sharedBillingPlanNames(plans, { id: 9, slug: 'fresh', billing_profile_id: 7 }).sort(), ['Alpha', 'beta']);

    // 0 = 「没连计费身份」的哨兵：不能把一堆 0 当成同一个身份共享。
    assert.deepEqual(sharedBillingPlanNames(plans, plans[4]), []);
    assert.deepEqual(sharedBillingPlanNames(plans, { id: 10, slug: 'x', billing_profile_id: -7 }), []);
    assert.deepEqual(sharedBillingPlanNames(plans, { id: 11, slug: 'y' }), []);
    assert.deepEqual(sharedBillingPlanNames(plans, { id: 12, slug: 'z', billing_profile_id: null }), []);
    assert.deepEqual(sharedBillingPlanNames([], plans[0]), []);
});

// ── 6. computePlanModelPricing：未定价模型不许出现假折扣 ─────────────────────

test('未定价模型：价格原样照抄、倍率一律 1，勾不出任何折扣', () => {
    const plan = triplePlan();
    for (const model of [pricedModel({ priced: false }), pricedModel({ priced: undefined })]) {
        const out = computePlanModelPricing(model, plan);
        assert.equal(out.priced, false, 'priced 必须是明确的 false（界面拿它决定要不要显示预览）');
        assert.deepEqual(
            { input: out.input, output: out.output, cache_read: out.cache_read, cache_write: out.cache_write, per_call: out.per_call },
            { input: 1, output: 2, cache_read: 0.5, cache_write: 0.25, per_call: 1.5 },
            '未定价的五个价格字段一个都不许乘',
        );

        const meta = withMeta(out);
        if ('defaultMultiplier' in meta) assert.equal(meta.defaultMultiplier, 1);
        if ('modelMultiplier' in meta) assert.equal(meta.modelMultiplier, 1);
        if ('finalMultiplier' in meta) assert.equal(meta.finalMultiplier, 1);
        if ('hasRule' in meta) assert.equal(meta.hasRule, false);
    }
});

// ── 7. computePlanModelPricing：有价模型 ─────────────────────────────────────

test('有价模型：五个价格都乘生效倍率（默认 2 × 单独 1.5 = 3）', () => {
    const out = computePlanModelPricing(pricedModel(), triplePlan());
    assert.equal(out.priced, true);
    assert.deepEqual(
        { input: out.input, output: out.output, cache_read: out.cache_read, cache_write: out.cache_write, per_call: out.per_call },
        { input: 3, output: 6, cache_read: 1.5, cache_write: 0.75, per_call: 4.5 },
        '入 / 出 / 读缓存 / 写缓存 / 按次 五个价格都要乘生效倍率',
    );
    assert.equal(out.name, 'glm-5', '模型名等其它字段原样带过去');
    assert.equal(out.source, 'manual');

    const meta = withMeta(out);
    assert.equal(meta.defaultMultiplier, 2);
    assert.equal(meta.modelMultiplier, 1.5);
    assert.equal(meta.finalMultiplier, 3);
    assert.equal(meta.hasRule, true);
});

test('没有 per_call 的有价模型按 0 乘（不是 NaN），没被乘的字段一路带过去', () => {
    const model = pricedModel({
        per_call: undefined,
        library: { input: 9, output: 9, cache_read: 9, cache_write: 9 },
        channels: [{ channel_id: 3 }],
    });
    const out = computePlanModelPricing(model, triplePlan());
    assert.equal(out.per_call, 0);
    assert.equal(out.input, 3);
    assert.deepEqual(out.library, model.library);
    assert.deepEqual(out.channels, [{ channel_id: 3 }]);
});

test('没选方案 / 没命中规则 / 规则停用 → 倍率 1 或只乘默认，价格不会被清零', () => {
    const model = pricedModel();

    const none = computePlanModelPricing(model, null);
    assert.equal(none.priced, true);
    assert.equal(none.input, 1);
    assert.equal(none.per_call, 1.5);
    const noneMeta = withMeta(none);
    assert.equal(noneMeta.defaultMultiplier, 1);
    assert.equal(noneMeta.modelMultiplier, 1);
    assert.equal(noneMeta.finalMultiplier, 1);
    assert.equal(noneMeta.hasRule, false);

    const noRule = computePlanModelPricing(model, planOf({ default_multiplier: 2, billing_rules: [ruleOf('other-model', 5)] }));
    assert.equal(noRule.input, 2, '默认倍率仍然生效');
    assert.equal(withMeta(noRule).finalMultiplier, 2);
    assert.equal(withMeta(noRule).modelMultiplier, 1);
    assert.equal(withMeta(noRule).hasRule, false);

    const disabled = computePlanModelPricing(model, planOf({ default_multiplier: 2, billing_rules: [ruleOf('glm-5', 5, { enabled: false })] }));
    assert.equal(disabled.input, 2, '停用的规则不参与计费');
    assert.equal(withMeta(disabled).hasRule, false);
});

test('命中规则前模型名先按生产口径清洗（[1m] 别名、首尾空格）', () => {
    const plan = planOf({ default_multiplier: 1, billing_rules: [ruleOf('glm-5', 4)] });
    assert.equal(withMeta(computePlanModelPricing(pricedModel({ name: 'glm-5[1m]' }), plan)).hasRule, true, 'glm-5[1m] 清洗后是 glm-5');
    assert.equal(computePlanModelPricing(pricedModel({ name: 'glm-5[1m]' }), plan).input, 4);
    assert.equal(computePlanModelPricing(pricedModel({ name: ' glm-5 ' }), plan).input, 4, '模型名两边的空格同样要清掉');

    const opus = computePlanModelPricing(pricedModel({ name: 'opus[1m]' }), planOf({ billing_rules: [ruleOf('claude-opus-4-8', 3)] }));
    assert.equal(withMeta(opus).hasRule, true, 'opus[1m] 的规范名是 claude-opus-4-8');
    assert.equal(opus.input, 3);
});

// ── 8. 三语词条：Track B / C 逐字冻结 ───────────────────────────────────────
// 三列顺序 = VALUE_ORDER（zh_hans / zh_hant / en）。这些是用户拍板的界面原话：逐字比对，
// 标点（比如 en 的句尾 .）、全角/半角、空格改动都会红 —— 要改文案就一起改这张表。
const FROZEN_VALUES = {
    // Track C：模型页「按方案预览价格」
    'model.pricing.planLabel': ['按方案预览价格', '按方案預覽價格', 'Preview by plan'],
    'model.pricing.basePrice': ['原价', '原價', 'Base'],
    'model.pricing.multiplierBadge': ['{multiplier}×', '{multiplier}×', '{multiplier}×'],
    'model.pricing.planHint': [
        '只读预览：实际扣费 = 基础价 × 方案默认倍率 × 模型单独倍率（未定价模型不计费）',
        '唯讀預覽：實際扣費 = 基礎價 × 方案預設倍率 × 模型單獨倍率（未定價模型不計費）',
        'Read-only preview: effective cost = base × plan default × model rule (unpriced stays free)',
    ],
    'model.pricing.formulaTip': [
        '默认 {default}× × 模型 {model}× = {final}×',
        '預設 {default}× × 模型 {model}× = {final}×',
        'Default {default}× × Model {model}× = {final}×',
    ],
    // Track B：Key 页只列自己名下的，别的用户的去用户页
    'keys.page.otherUsersHint': ['管理其他用户的 Key 请前往「用户」板块', '管理其他用戶的 Key 請前往「用戶」板塊', 'Manage other users’ keys in the Users section'],
    'keys.page.goUsers': ['前往用户管理', '前往用戶管理', 'Go to Users'],
    'keys.page.leadAdminMine': [
        '仅管理你自己名下的普通 API Key；其他用户的 Key 请在「用户」板块查看与增删。',
        '僅管理你自己名下的普通 API Key；其他用戶的 Key 請在「用戶」板塊查看與增刪。',
        'Manage your own standard API keys here; manage other users’ keys in Users.',
    ],
    // Track B：新建 Key 抽屉的「建好了，抄下来」
    'keys.drawer.createdTitle': ['API Key 已创建', 'API Key 已建立', 'API Key created'],
    'keys.drawer.createdHint': [
        '请复制保存下方密钥与接入地址，关闭后仍可在列表查看。',
        '請複製保存下方金鑰與接入位址，關閉後仍可在列表查看。',
        'Copy the key and base URL below; you can also view it in the list later.',
    ],
    'keys.drawer.createdBaseUrl': ['接入地址', '接入位址', 'Base URL'],
    'keys.drawer.createdKey': ['密钥', '金鑰', 'API Key'],
    'keys.drawer.createdCopyBoth': ['复制地址和密钥', '複製位址與金鑰', 'Copy URL & Key'],
    'keys.drawer.createdDone': ['完成', '完成', 'Done'],
    'keys.drawer.ownerLocked': ['已锁定归属用户', '已鎖定歸屬用戶', 'Owner locked to this user'],
    // Track B：用户抽屉里的 Key 分区
    'user.drawer.tabKeys': ['API Key', 'API Key', 'API Keys'],
    'user.keys.title': ['{name} 的 API Key', '{name} 的 API Key', '{name}’s API Keys'],
    'user.keys.count': ['共 {n} 把', '共 {n} 把', '{n} keys'],
    'user.keys.add': ['新建 Key', '新建 Key', 'New Key'],
    'user.keys.empty': ['该用户还没有普通 API Key', '該用戶還沒有普通 API Key', 'This user has no standard API keys yet'],
    'user.keys.edit': ['编辑', '編輯', 'Edit'],
    'user.keys.copy': ['复制', '複製', 'Copy'],
    'user.keys.copied': ['已复制 {name}', '已複製 {name}', 'Copied {name}'],
    'user.keys.enable': ['启用', '啟用', 'Enable'],
    'user.keys.disable': ['停用', '停用', 'Disable'],
    'user.keys.delete': ['删除', '刪除', 'Delete'],
    'user.keys.deleteTitle': ['删除 API Key', '刪除 API Key', 'Delete API Key'],
    'user.keys.deleteDesc': [
        '确定删除「{name}」吗？删除后该密钥将立即失效。',
        '確定刪除「{name}」嗎？刪除後該金鑰將立即失效。',
        'Delete "{name}"? This key will stop working immediately.',
    ],
    'user.keys.deleted': ['已删除 {name}', '已刪除 {name}', 'Deleted {name}'],
    'user.keys.toggled': ['已更新状态', '已更新狀態', 'Status updated'],
    'user.keys.failed': ['操作失败', '操作失敗', 'Action failed'],
    'user.keys.viewLogs': ['看日志', '看日誌', 'Logs'],
    'user.keys.manageKeys': ['管理他的 Key', '管理他的 Key', 'Manage Keys'],
};

const FROZEN_KEYS = Object.keys(FROZEN_VALUES);
const dictionaries = Object.fromEntries(LOCALES.map((name) => [name, JSON.parse(read(`public/locale/${name}.json`))]));
const at = (node, dotted) => dotted.split('.').reduce((current, part) => current?.[part], node);
const placeholders = (value) => [...String(value).matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();

test('Track B/C 的文案逐字锁定（zh_hans / zh_hant / en，标点漂移一律红）', () => {
    assert.ok(FROZEN_KEYS.length >= 33, `冻结表少了条目（现在 ${FROZEN_KEYS.length} 条）`);
    for (const [dotted, expected] of Object.entries(FROZEN_VALUES)) {
        assert.equal(expected.length, VALUE_ORDER.length, `${dotted} 的三语条目数不对`);
        VALUE_ORDER.forEach((name, index) => {
            const actual = at(dictionaries[name], dotted);
            assert.equal(typeof actual, 'string', `${name}: 缺少 ${dotted}`);
            assert.equal(actual, expected[index], `${name}: ${dotted} 和用户定的原话不一致（逐字，含标点）`);
        });
    }
});

test('Track B/C 的占位符三种语言对称（值可以各写各的，占位符必须一样）', () => {
    for (const dotted of FROZEN_KEYS) {
        const expected = placeholders(at(dictionaries[LOCALES[0]], dotted));
        for (const name of LOCALES.slice(1)) {
            assert.deepEqual(placeholders(at(dictionaries[name], dotted)), expected, `${name}: ${dotted} 的占位符和 ${LOCALES[0]} 不一致`);
        }
    }
});

function flattenPaths(node, prefix = '', out = []) {
    if (!node || typeof node !== 'object') {
        out.push(prefix);
        return out;
    }
    for (const [key, value] of Object.entries(node)) flattenPaths(value, prefix ? `${prefix}.${key}` : key, out);
    return out;
}

test('整棵键树三种语言完全对称（逐条路径比对）', () => {
    const baseline = flattenPaths(dictionaries[LOCALES[0]]).sort();
    assert.ok(baseline.length > 1000, `键树太小，像是读错了文件（${baseline.length} 个叶子）`);
    for (const name of LOCALES.slice(1)) {
        const paths = flattenPaths(dictionaries[name]).sort();
        assert.deepEqual(baseline.filter((dotted) => !paths.includes(dotted)), [], `${name} 比 ${LOCALES[0]} 少了这些键`);
        assert.deepEqual(paths.filter((dotted) => !baseline.includes(dotted)), [], `${name} 比 ${LOCALES[0]} 多了这些键`);
    }
});

test('语言包还是 canonical 2-space 多行（原换行约定 CRLF/LF 都保留）', () => {
    for (const name of LOCALES) {
        const raw = read(`public/locale/${name}.json`);
        // 换行符本身不是契约：Windows 检出是 CRLF，是否仍按 2-space 多行 pretty-print 才是。
        const lf = raw.replace(/\r\n?/g, '\n').trim();
        assert.equal(lf, JSON.stringify(JSON.parse(raw), null, 2), `${name}.json 被压成一行或改了缩进/内容：按最小增改维护，不要重排`);
    }
});

// ── 9. 源码守卫 ──────────────────────────────────────────────────────────────

const MODEL_DIR = path.join(ROOT, 'src/components/modules/model');
const ACCESS_PLAN_DIR = path.join(ROOT, 'src/components/modules/access-plan');

function sourceFiles(dir, out = []) {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, entry.name);
        if (entry.isDirectory()) sourceFiles(full, out);
        else if (/\.(ts|tsx)$/.test(entry.name)) out.push(full);
    }
    return out;
}

const rel = (file) => path.relative(ROOT, file).split(path.sep).join('/');
const lineCount = (file) => readFileSync(file, 'utf8').replace(/\n+$/, '').split('\n').length;

// 本轮之前就存在的模型页文件。不在这张表里的 = 新文件，预算按 150 行算。
const PRE_EXISTING_MODEL_FILES = [
    'AutoSyncDialog.tsx', 'Create.tsx', 'index.tsx', 'Item.tsx', 'ItemOverlays.tsx',
    'PriceCatalog.tsx', 'PriceSyncDialog.tsx', 'price-edit.ts', 'price-sync-ui.tsx', 'price-sync.ts',
];

test('源码守卫：AccessPlan 带 billing_profile_id，倍率口径只有 access-plan/helpers 一份', () => {
    assert.match(
        read('src/api/endpoints/access-plan.ts'),
        /billing_profile_id\?: number/,
        'AccessPlan 必须带 billing_profile_id?: number（Track B 靠它找同一计费身份下的方案）',
    );

    const modelSource = sourceFiles(MODEL_DIR).map((file) => readFileSync(file, 'utf8')).join('\n');
    assert.ok(modelSource.includes('computePlanModelPricing'), '模型页要用 helpers 的 computePlanModelPricing，不自己乘倍率');
    assert.ok(modelSource.includes('formatMultiplier'), '倍率显示要过 formatMultiplier（收尾巴），不自己 toFixed');
});

test('源码守卫：模型页没有原生 <select>；新增文件 ≤150 行，Item.tsx <500 行', () => {
    for (const file of sourceFiles(MODEL_DIR)) {
        assert.doesNotMatch(readFileSync(file, 'utf8'), /<select\b/, `${rel(file)} 还在用原生 <select>`);
    }

    assert.ok(lineCount(path.join(MODEL_DIR, 'Item.tsx')) < 500, 'Item.tsx 已经够长了：新逻辑拆到独立文件');

    for (const file of sourceFiles(MODEL_DIR)) {
        if (PRE_EXISTING_MODEL_FILES.includes(path.basename(file))) continue;
        assert.ok(lineCount(file) <= 150, `${rel(file)} 是新文件，超过 150 行就拆`);
        // 方案价预览是只读的：预览组件不许拿写接口（改了价就是真扣钱）。
        assert.doesNotMatch(readFileSync(file, 'utf8'), /use(Update|Delete|Create|Restore)Model/, `${rel(file)}：方案预览必须只读`);
    }
});

const FLOW_CARDS = path.join(ACCESS_PLAN_DIR, 'components', 'flow-cards.tsx');

test('画布卡片：方案卡与目标卡的倍率都过 formatMultiplier，绝不插裸数字', () => {
    const source = readFileSync(FLOW_CARDS, 'utf8');
    // 方案默认倍率与线路生效倍率都可能是两个 4 位小数相乘的结果（1.2 × 1.5 = 1.7999999999999998），
    // 裸插数字会在画布上直接露出浮点噪声。
    assert.ok(source.includes('formatMultiplier'), 'flow-cards 要 import helpers 的 formatMultiplier');
    assert.doesNotMatch(source, /\{data\.multiplier\}[x×]?/, '画布不能直接插 {data.multiplier}x / {data.multiplier}×');
    assert.ok(
        (source.match(/formatMultiplier\(data\.multiplier\)/g) || []).length >= 2,
        '方案卡和目标卡各要一次 formatMultiplier(data.multiplier)',
    );
});

const QUICK_POPOVER = path.join(ACCESS_PLAN_DIR, 'components', 'plan-multiplier-popover.tsx');

test('倍率快捷弹层：只改默认倍率、整表规则原样回传、无原生 select、≤150 行', () => {
    const source = readFileSync(QUICK_POPOVER, 'utf8');
    // 后端 /billing-rule/update 是整表替换：快捷改默认倍率时规则必须原样回传，
    // 否则「改一次默认倍率」会把所有模型单独倍率清空。
    assert.match(source, /rules:\s*plan\.billing_rules\b/, '快捷弹层必须原样回传 plan.billing_rules');
    assert.doesNotMatch(source, /rules:\s*\[\]/, '快捷弹层不能把模型规则清空重建');
    assert.doesNotMatch(source, /<select\b/, '方案/倍率不走原生 select');
    assert.ok(source.includes('min="0.0001"'), '倍率输入下限 0.0001（0 会乘出免费价）');
    assert.ok(source.includes('step="any"'), '倍率输入 step any，否则 1.0001 填不进去');
    assert.ok(source.includes('sharedBillingPlanNames'), '同一计费档案的方案要提示出来（保存会一起生效）');
    assert.ok(lineCount(QUICK_POPOVER) <= 150, `${rel(QUICK_POPOVER)} 是新文件，超过 150 行就拆`);
});

test('倍率输入框：接了 isValidMultiplier 守卫的界面必须 min="0.0001" step="any"，且不静默回落', () => {
    const guarded = sourceFiles(MODEL_DIR)
        .concat(sourceFiles(ACCESS_PLAN_DIR))
        .filter((file) => file.endsWith('.tsx'))
        .filter((file) => readFileSync(file, 'utf8').includes('isValidMultiplier'));

    assert.ok(guarded.length > 0, '没有任何界面用 isValidMultiplier 校验倍率：快捷编辑/计费编辑器必须校验');

    for (const file of guarded) {
        const source = readFileSync(file, 'utf8');
        assert.ok(source.includes('min="0.0001"'), `${rel(file)}：倍率输入下限要是 0.0001`);
        assert.ok(source.includes('step="any"'), `${rel(file)}：倍率输入 step 要 any`);
        assert.doesNotMatch(source, /\basNumber\(/, `${rel(file)}：倍率不能用 asNumber 静默回落（空值要判非法）`);
        assert.doesNotMatch(source, /<select\b/, `${rel(file)} 还在用原生 <select>`);
    }
});

test('快捷改倍率的文案真的在 access-plan/text.ts 里（不是裸键名）', () => {
    const paths = [
        'billing.defaultMultiplier', 'billing.quickTitle', 'billing.quickButton', 'billing.quickHint',
        'billing.formula', 'billing.sharedHint', 'billing.invalidMultiplier', 'billing.invalidModelName',
    ];
    for (const dotted of paths) {
        assert.notEqual(planText.accessPlanText(dotted), dotted, `accessPlanText('${dotted}') 没解析出文案，界面上会直接露键名`);
    }
    assert.match(planText.accessPlanText('billing.quickButton', { multiplier: '1.5' }), /1\.5/, '快捷按钮要能把倍率插进去');
    assert.match(planText.accessPlanText('billing.sharedHint', { names: 'A、B' }), /A、B/, '共享提示要能把方案名插进去');
});
