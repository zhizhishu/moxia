'use strict';

// Run from web/: node --test tests/request-audit-config.test.cjs
//
// 保留策略（text_retention_days / row_retention_days）是唯一一类「前端不渲染输入框、
// 但必须原样带回」的设置字段：页面保存时若把它丢了，管理员写在 request_audit JSON
// 里的保留策略就被一次 UI 保存静默抹掉（后端 Config 已按天清理，默认 30/180 天）。
//
// 这里直接跑生产 parse / serialize，不重写实现：
//   - 正整数原样保留（含超过后端 MaxRetentionDays 的离谱值：后端也只存原始填写值）；
//   - 缺省 / 0 / 负数 / 小数 / 字符串 / null / 布尔一律当缺省，不编值、不写回；
//   - 页面重存一次（parse -> serialize -> parse）不丢设置。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

// request-audit.ts 有 React / react-query / apiClient 依赖链，纯函数测试只喂替身。
const audit = load('src/api/endpoints/request-audit.ts', {
    react: { useMemo: (fn) => fn() },
    '@tanstack/react-query': {
        useQuery: () => ({ data: undefined, isLoading: false }),
        useMutation: () => ({ mutate: () => {}, mutateAsync: async () => ({}), isPending: false }),
        useQueryClient: () => ({ invalidateQueries: () => {} }),
    },
    '../client': { apiClient: { get: async () => null, post: async () => null, delete: async () => null } },
    './setting': { useSettingList: () => ({ data: [], isLoading: false }) },
});

const {
    DEFAULT_ROW_RETENTION_DAYS,
    DEFAULT_TEXT_RETENTION_DAYS,
    effectiveRetentionDays,
    parseRequestAuditConfig,
    serializeRequestAuditConfig,
} = audit;

/** 一份只有保留策略不同的最小配置 JSON。 */
function rawWith(retention) {
    return JSON.stringify({ enabled: false, rules: [], ...retention });
}

test('positive integer retention survives parse -> serialize -> parse', () => {
    const { config, error } = parseRequestAuditConfig(rawWith({ text_retention_days: 45, row_retention_days: 365 }));
    assert.equal(error, null);
    assert.equal(config.text_retention_days, 45);
    assert.equal(config.row_retention_days, 365);

    const saved = JSON.parse(serializeRequestAuditConfig(config));
    assert.equal(saved.text_retention_days, 45);
    assert.equal(saved.row_retention_days, 365);

    // 页面再打开再保存一次：值还在（这就是「UI 保存不擦设置」的回归点）。
    const again = parseRequestAuditConfig(JSON.stringify(saved)).config;
    assert.equal(again.text_retention_days, 45);
    assert.equal(again.row_retention_days, 365);
});

test('retention above the backend cap is preserved verbatim (no frontend clamping)', () => {
    // 后端 requestaudit.MaxRetentionDays = 106751，只在使用时 clamp，解析保留原值。
    const { config } = parseRequestAuditConfig('{"text_retention_days":200000,"row_retention_days":106752}');
    assert.equal(config.text_retention_days, 200000);
    assert.equal(config.row_retention_days, 106752);
    const saved = JSON.parse(serializeRequestAuditConfig(config));
    assert.equal(saved.text_retention_days, 200000);
    assert.equal(saved.row_retention_days, 106752);
});

test('missing retention stays missing: serialization does not invent fields', () => {
    const { config, error } = parseRequestAuditConfig('{"enabled":false,"rules":[]}');
    assert.equal(error, null);
    assert.equal(config.text_retention_days, undefined);
    assert.equal(config.row_retention_days, undefined);

    const saved = JSON.parse(serializeRequestAuditConfig(config));
    assert.ok(!('text_retention_days' in saved), '缺省不该被写成显式值');
    assert.ok(!('row_retention_days' in saved), '缺省不该被写成显式值');
});

test('non-positive / non-integer / non-number retention is dropped, never invented', () => {
    for (const value of [0, -1, -30, 2.5, '30', null, true, [], {}]) {
        const { config } = parseRequestAuditConfig(rawWith({ text_retention_days: value, row_retention_days: value }));
        assert.equal(config.text_retention_days, undefined, `text_retention_days=${JSON.stringify(value)}`);
        assert.equal(config.row_retention_days, undefined, `row_retention_days=${JSON.stringify(value)}`);
        const saved = JSON.parse(serializeRequestAuditConfig(config));
        assert.ok(!('text_retention_days' in saved), `序列化不该写 ${JSON.stringify(value)}`);
        assert.ok(!('row_retention_days' in saved), `序列化不该写 ${JSON.stringify(value)}`);
    }
});

test('serialize refuses invalid retention supplied by a caller', () => {
    const { config } = parseRequestAuditConfig('{"enabled":false,"rules":[]}');
    const saved = JSON.parse(serializeRequestAuditConfig({ ...config, text_retention_days: 0, row_retention_days: -5 }));
    assert.ok(!('text_retention_days' in saved));
    assert.ok(!('row_retention_days' in saved));
});

test('effective retention days mirror the backend defaults 30 / 180', () => {
    assert.equal(DEFAULT_TEXT_RETENTION_DAYS, 30);
    assert.equal(DEFAULT_ROW_RETENTION_DAYS, 180);

    assert.deepEqual(effectiveRetentionDays({}), { text: 30, row: 180 });
    assert.deepEqual(effectiveRetentionDays({ text_retention_days: 7 }), { text: 7, row: 180 });
    assert.deepEqual(effectiveRetentionDays({ row_retention_days: 90 }), { text: 30, row: 90 });
    assert.deepEqual(effectiveRetentionDays({ text_retention_days: 7, row_retention_days: 90 }), { text: 7, row: 90 });
    // 非法值按缺省读，和 parse 口径一致。
    assert.deepEqual(effectiveRetentionDays({ text_retention_days: 0, row_retention_days: 1.5 }), { text: 30, row: 180 });
});

test('broken JSON still returns a drawable blank config with an error', () => {
    const { config, error } = parseRequestAuditConfig('{oops');
    assert.ok(error, '坏 JSON 要带 error 给页面提示');
    assert.equal(config.enabled, false);
    assert.deepEqual(config.rules, []);
    assert.equal(config.text_retention_days, undefined);
});
