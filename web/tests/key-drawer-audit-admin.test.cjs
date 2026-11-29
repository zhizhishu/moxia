// Run from web/: node --test tests/key-drawer-audit-admin.test.cjs
//
// next-1129b：Key 弹窗里的风控审查按角色分离。
//   - 普通用户的 Key 弹窗完全不出现审查信息（开关/阈值/状态/链接都没有）；
//   - 管理员只看到一行只读状态 + 跳风控审查页的链接，开关阈值只在审查页改；
//   - 所以弹窗保存的整行体（keySaveBody）永远不改 request_audit / request_audit_threshold，
//     而审查页的整行体（apiKeyAuditBody）永远不改弹窗那些字段——两条路径互不越界。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const src = (rel) => readFileSync(path.resolve(__dirname, '..', rel), 'utf8');

// key-save.ts 只有 type-only import（编译期擦掉），不需要任何 mock。
const keySave = load('src/components/modules/key/lib/key-save.ts');

// 审查页那条接线（apiKeyAuditBody）的 mock 与 tests/api-key-audit-body.test.cjs 一致。
function loadRequestAuditModule() {
    return load('src/api/endpoints/request-audit.ts', {
        react: { useMemo: (fn) => fn() },
        '@tanstack/react-query': { useQuery: () => ({ data: undefined }) },
        '../client': { apiClient: {} },
        './setting': { useSettingList: () => ({ data: [] }) },
        './apikey': {},
    });
}

/** 一把配满的 Key：管理员视角（后端对普通用户会投影掉审查两个字段）。 */
function fullKey(over) {
    return {
        id: 7,
        user_id: 3,
        user_name: 'alice',
        name: 'k-e2e',
        api_key: 'sk-octopus-secret-value',
        enabled: true,
        expire_at: 1800000000,
        max_cost: 12.5,
        request_audit: true,
        request_audit_threshold: 0.6,
        supported_models: 'gpt-a,gpt-b',
        endpoint_families: ['openai-compatible', 'video'],
        access_plan_ids: [4, 5],
        default_access_plan_id: 5,
        access_plans: [{ id: 5, slug: 'svip', display_name: 'SVIP', enabled: true, is_default: true }],
        last_used_at: 1790000000,
        last_used_ip: '203.0.113.9',
        ...over,
    };
}

/** 弹窗草稿：名称、开关、上限、模型、协议、方案（= 弹窗里真能改的东西）。 */
function draft(over) {
    return {
        existing: fullKey(),
        isAdmin: true,
        name: '  k-e2e  ',
        userID: 3,
        enabled: true,
        expireAt: 1800000000,
        maxCost: 12.5,
        modelMode: 'only',
        models: ['gpt-a', 'gpt-b'],
        families: ['openai-compatible', 'video'],
        planIDs: [4, 5],
        defaultPlanID: 5,
        ...over,
    };
}

test('Key 弹窗保存不改审查字段：管理员按原值回传，普通用户根本不带', () => {
    // 管理员：弹窗里没有审查控件，保存时按已加载的原值回传（后端整行 Save 才不会清零）。
    const adminBody = keySave.keySaveBody(draft());
    assert.equal(adminBody.request_audit, true, '管理员保存照原值回传，不改也不能被清零');
    assert.equal(adminBody.request_audit_threshold, 0.6);

    // 关着的 Key 也一样：原值是什么就回传什么，弹窗不产生审查值。
    const adminOff = keySave.keySaveBody(draft({ existing: fullKey({ request_audit: false, request_audit_threshold: 0 }) }));
    assert.equal(adminOff.request_audit, false);
    assert.equal(adminOff.request_audit_threshold, 0);

    // 普通用户：后端投影后的 Key 里没有这两个字段，保存时一个都不发（后端也会忽略）。
    const userKey = fullKey();
    delete userKey.request_audit;
    delete userKey.request_audit_threshold;
    const userBody = keySave.keySaveBody(draft({ existing: userKey, isAdmin: false }));
    assert.equal(Object.hasOwn(userBody, 'request_audit'), false);
    assert.equal(Object.hasOwn(userBody, 'request_audit_threshold'), false);

    // 新建 Key（没有原值）：不带审查字段，交给后端默认（不审查）。
    const createBody = keySave.keySaveBody(draft({ existing: null }));
    assert.equal(Object.hasOwn(createBody, 'request_audit'), false);
    assert.equal(Object.hasOwn(createBody, 'request_audit_threshold'), false);
});

test('Key 弹窗保存的其它字段原样进 body，服务端派生字段一个不进', () => {
    const body = keySave.keySaveBody(draft());
    assert.equal(body.name, 'k-e2e', '名称去空格');
    assert.equal(body.enabled, true);
    assert.equal(body.expire_at, 1800000000);
    assert.equal(body.max_cost, 12.5);
    assert.equal(body.supported_models, 'gpt-a,gpt-b', '限定的模型按逗号串发');
    assert.deepEqual(body.endpoint_families, ['openai-compatible', 'video']);
    assert.equal(body.user_id, 3, '管理员能改归属');
    assert.deepEqual(body.access_plan_ids, [4, 5]);
    assert.equal(body.default_access_plan_id, 5);

    for (const field of ['api_key', 'user_name', 'access_plans', 'last_used_at', 'last_used_ip']) {
        assert.equal(Object.hasOwn(body, field), false, `${field} 不该由弹窗回传`);
    }

    // 普通用户改不了归属，也不带方案绑定（后端对普通用户本来也不认）。
    const userBody = keySave.keySaveBody(draft({ isAdmin: false }));
    assert.equal(userBody.user_id, undefined);
    assert.equal(Object.hasOwn(userBody, 'access_plan_ids'), false);
    assert.equal(Object.hasOwn(userBody, 'default_access_plan_id'), false);

    // 「全部模型」= 空串（后端语义）。
    assert.equal(keySave.keySaveBody(draft({ modelMode: 'all', models: [] })).supported_models, '');
});

test('风控审查页改开关不改 Key 的其它字段（与弹窗那条接线互补）', () => {
    const { apiKeyAuditBody } = loadRequestAuditModule();
    const key = fullKey();
    const auditBody = apiKeyAuditBody(key, { request_audit: false });

    // 审查页只动 request_audit / request_audit_threshold …
    assert.equal(auditBody.request_audit, false);
    assert.equal(auditBody.request_audit_threshold, key.request_audit_threshold, '改开关不动阈值');
    // … 弹窗管的字段原样带过去，一个都不能被这条路径改掉。
    const dialogFields = ['name', 'enabled', 'expire_at', 'max_cost', 'supported_models', 'user_id'];
    for (const field of dialogFields) {
        assert.deepEqual(auditBody[field], key[field], `审查页不能动 ${field}`);
    }
    assert.deepEqual(auditBody.endpoint_families, key.endpoint_families);

    // 反向：弹窗那条 body 只回传审查字段原值，改不了开关。
    const dialogBody = keySave.keySaveBody(draft());
    assert.equal(dialogBody.request_audit, key.request_audit);
    assert.equal(dialogBody.request_audit_threshold, key.request_audit_threshold);
});

test('Key 弹窗不再渲染审查开关/阈值，管理员只看一行只读状态 + 跳转（普通用户没有）', () => {
    const drawer = src('src/components/modules/key/components/key-drawer.tsx');
    // 弹窗草稿里已经没有审查字段，阈值输入框整块删掉。
    assert.equal(drawer.includes('draft.requestAudit'), false, '弹窗不再持有审查开关的草稿');
    assert.equal(drawer.includes('requestAuditThresholdPh'), false, '阈值输入框已从弹窗删掉');
    // 审查那一行只在「管理员 + 已有 Key」时渲染，值是只读的 apiKey.request_audit。
    assert.match(drawer, /\{isAdmin && apiKey && <AuditLine enabled=\{apiKey\.request_audit === true\} onOpen=\{onOpenRiskAudit\} \/>\}/);
    assert.equal(drawer.includes("t('requestAuditManage')"), true, '管理员那行要带跳风控审查页的链接');
    // 保存体统一走 lib/key-save.ts（审查字段不归弹窗）。
    assert.match(drawer, /keySaveBody\(\{/);
});

test('三份 locale 都带上新的只读文案，旧的开关/阈值文案已删', () => {
    for (const name of ['zh_hans', 'zh_hant', 'en']) {
        const locale = JSON.parse(src(`public/locale/${name}.json`));
        const drawer = locale.keys.drawer;
        for (const key of ['requestAuditLine', 'requestAuditOn', 'requestAuditOff', 'requestAuditManage']) {
            assert.equal(typeof drawer[key], 'string', `${name}: keys.drawer.${key}`);
            assert.ok(drawer[key].trim().length > 0, `${name}: keys.drawer.${key} 不能是空串`);
        }
        assert.ok(drawer.requestAuditLine.includes('{state}'), `${name}: 状态用 {state} 占位`);
        for (const gone of ['requestAudit', 'requestAuditHint', 'requestAuditThreshold', 'requestAuditThresholdHint', 'requestAuditThresholdPh']) {
            assert.equal(Object.hasOwn(drawer, gone), false, `${name}: 弹窗已无 ${gone}，键该删掉`);
        }
    }
});
