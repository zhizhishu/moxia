// Run from web/: node --test tests/api-key-audit-body.test.cjs
// H2 替代测试（next-1129b 第 4 件，SWE-2 高危 H2 的同类回归）。
//
// 背景：风控审查页改一次 Key 的审查开关/阈值，走的是 POST /api/v1/apikey/update（整行体），
// 后端整行 Save。apiKeyAuditBody 缺任何一个持久字段，那个字段就会被写回零值——H2 当时
// 就是这么把 per-key RPM 静默清掉的（用户 2026-11-29 已把 key 级 RPM 整层撤掉）。
// 「改开关不得改动 key 的其它配置字段」因此是这道接线的硬约束：
//   1. 开关/阈值之外的每个配置字段都原样进 body；
//   2. 方案绑定、明文密钥、使用情况这些不该由这条路径改的字段一个都不进 body；
//   3. APIKey 接口里新加任何持久字段，没进 body 也没被显式列入「不进 body」清单 → 测试红。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

function loadRequestAuditModule() {
    return load('src/api/endpoints/request-audit.ts', {
        react: { useMemo: (fn) => fn() },
        '@tanstack/react-query': { useQuery: () => ({ data: undefined }) },
        '../client': { apiClient: {} },
        './setting': { useSettingList: () => ({ data: [] }) },
        './apikey': {},
    });
}

// 这条更新路径**必须**原样带上的字段（后端整行 Save，缺一个就被清零）。
const PERSISTED_FIELDS = [
    'id', 'name', 'user_id', 'enabled', 'expire_at', 'max_cost',
    'supported_models', 'endpoint_families', 'request_audit', 'request_audit_threshold',
];

// 明确**不能**进这条 body 的字段，每个都写清楚为什么。
const NOT_IN_BODY = new Map([
    ['api_key', '明文密钥由服务端生成/持有，console 更新体永远不回传'],
    ['user_name', '服务端派生展示字段（gorm:"-"，库里没有）'],
    ['access_plans', '服务端派生展示字段（gorm:"-"，库里没有）'],
    ['access_plan_ids', '方案绑定：后端只在请求带了方案时才动它，改审查开关不该顺手重写方案'],
    ['default_access_plan_id', '同上（默认方案也是绑定关系，不归这条路径改）'],
    ['last_used_at', '使用情况：转发路径写，控制台保存不覆盖'],
    ['last_used_ip', '使用情况：同上'],
    ['endpoint_scopes', '老字段名别名，Go 侧 model.APIKey 不读它（grep internal/ 零命中），只做读回兼容'],
    ['allowed_endpoint_families', '同上（兼容别名）'],
    ['endpoint_family_scopes', '同上（兼容别名）'],
]);

/** 造一把「每个字段都配过」的 Key：任何一个字段被漏掉都会在断言里露出来。 */
function fullKey() {
    return {
        id: 7,
        user_id: 3,
        user_name: 'alice',
        name: 'k-e2e',
        api_key: 'sk-octopus-secret-value',
        enabled: true,
        expire_at: 1800000000,
        max_cost: 12.5,
        request_audit: false,
        request_audit_threshold: 0.6,
        supported_models: 'gpt-a,gpt-b',
        endpoint_families: ['openai-compatible', 'video'],
        access_plan_ids: [4, 5],
        default_access_plan_id: 5,
        access_plans: [{ id: 5, slug: 'svip', display_name: 'SVIP', enabled: true, is_default: true }],
        last_used_at: 1790000000,
        last_used_ip: '203.0.113.9',
    };
}

test('audit body keeps every other key setting untouched (H2 regression)', () => {
    const { apiKeyAuditBody } = loadRequestAuditModule();
    const key = fullKey();
    const body = apiKeyAuditBody(key, { request_audit: true });

    assert.equal(body.id, key.id);
    assert.equal(body.request_audit, true, 'the patch is applied');
    assert.equal(body.request_audit_threshold, key.request_audit_threshold, 'the other audit field is not touched');
    assert.equal(body.name, key.name);
    assert.equal(body.user_id, key.user_id);
    assert.equal(body.enabled, key.enabled);
    assert.equal(body.expire_at, key.expire_at);
    assert.equal(body.max_cost, key.max_cost);
    assert.equal(body.supported_models, key.supported_models);
    assert.deepEqual(body.endpoint_families, key.endpoint_families);
});

test('threshold patch keeps the audit switch, and switch patch keeps the threshold', () => {
    const { apiKeyAuditBody } = loadRequestAuditModule();
    const key = { ...fullKey(), request_audit: true, request_audit_threshold: 0.6 };

    const thresholdOnly = apiKeyAuditBody(key, { request_audit_threshold: 0.9 });
    assert.equal(thresholdOnly.request_audit_threshold, 0.9);
    assert.equal(thresholdOnly.request_audit, true, 'changing the threshold must not switch auditing off');

    const switchOnly = apiKeyAuditBody(key, { request_audit: false });
    assert.equal(switchOnly.request_audit, false);
    assert.equal(switchOnly.request_audit_threshold, 0.6, 'changing the switch must not reset the threshold');
});

test('audit body never rebinds plans nor echoes the secret or usage columns', () => {
    const { apiKeyAuditBody } = loadRequestAuditModule();
    const body = apiKeyAuditBody(fullKey(), { request_audit: true });
    for (const field of NOT_IN_BODY.keys()) {
        assert.equal(Object.hasOwn(body, field), false, `${field} must not ride in the audit body: ${NOT_IN_BODY.get(field)}`);
    }
});

test('missing optional fields fall back to the same explicit zero values the backend expects', () => {
    const { apiKeyAuditBody } = loadRequestAuditModule();
    const body = apiKeyAuditBody({ id: 1, name: 'bare', api_key: 'sk', enabled: false }, {});
    assert.equal(body.expire_at, 0);
    assert.equal(body.max_cost, 0);
    assert.equal(body.supported_models, '');
    assert.equal(body.endpoint_families, null);
    assert.equal(body.request_audit, false);
    assert.equal(body.request_audit_threshold, 0);
    assert.equal(body.user_id, undefined, 'a key without an owner sends no owner (server keeps its own)');
});

/** 从 apikey.ts 的 `export interface APIKey {` 里取顶层字段名（缩进正好 4 空格的声明）。 */
function declaredAPIKeyFields() {
    const source = readFileSync(path.join(__dirname, '..', 'src', 'api', 'endpoints', 'apikey.ts'), 'utf8');
    const start = source.indexOf('export interface APIKey {');
    assert.notEqual(start, -1, 'APIKey interface must exist');
    const body = source.slice(source.indexOf('{', start) + 1);
    const end = body.indexOf('\n}');
    assert.notEqual(end, -1, 'APIKey interface must close at column 0');
    const fields = [];
    for (const line of body.slice(0, end).split('\n')) {
        const match = /^ {4}([A-Za-z_][A-Za-z0-9_]*)\??:/.exec(line);
        if (match) fields.push(match[1]);
    }
    return fields;
}

test('every persistable APIKey field is either in the body or explicitly excluded', () => {
    const { apiKeyAuditBody } = loadRequestAuditModule();
    const body = apiKeyAuditBody(fullKey(), { request_audit: true });
    const inBody = new Set(Object.keys(body));

    // 反向也不能多余：body 只该有持久字段，不该夹带别名/派生字段。
    const declared = new Set(declaredAPIKeyFields());
    for (const field of inBody) {
        assert.ok(declared.has(field), `${field} is in the body but not a field of APIKey`);
    }

    const unexplained = declaredAPIKeyFields().filter((field) => !inBody.has(field) && !NOT_IN_BODY.has(field));
    assert.deepEqual(
        unexplained,
        [],
        'a new APIKey field must be added to apiKeyAuditBody (otherwise the whole-row save zeroes it) or listed in NOT_IN_BODY with a reason',
    );

    for (const field of PERSISTED_FIELDS) {
        assert.ok(inBody.has(field), `${field} must ride in the audit body`);
    }
});
