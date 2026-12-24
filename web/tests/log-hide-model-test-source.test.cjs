const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const { logMatchesLiveFilters } = load('src/api/endpoints/log/hooks/filters.ts');
const { getLogVerdict, humanizeErrorCode } = load('src/components/modules/log/humanize.ts');

test('hideModelTest excludes request_source=model_test while keeping NULL, mcp and endpoint-prefix rules', () => {
    const base = { request_endpoint: 'chat' };
    const rows = {
        nullSource: { ...base },
        mcp: { ...base, request_source: 'mcp' },
        modelTestSource: { ...base, request_source: 'model_test' },
        legacyEndpoint: { ...base, request_endpoint: 'model_test' },
        legacyPrefixWithMcp: { ...base, request_endpoint: 'model_test_responses', request_source: 'mcp' },
    };
    for (const row of Object.values(rows)) {
        assert.equal(logMatchesLiveFilters(row, {}), true);
        assert.equal(logMatchesLiveFilters(row, { hideModelTest: false }), true);
    }
    assert.equal(logMatchesLiveFilters(rows.nullSource, { hideModelTest: true }), true);
    assert.equal(logMatchesLiveFilters(rows.mcp, { hideModelTest: true }), true);
    assert.equal(logMatchesLiveFilters(rows.modelTestSource, { hideModelTest: true }), false);
    assert.equal(logMatchesLiveFilters(rows.legacyEndpoint, { hideModelTest: true }), false);
    assert.equal(logMatchesLiveFilters(rows.legacyPrefixWithMcp, { hideModelTest: true }), false);

    // Existing request_source=mcp filtering semantics stay untouched.
    assert.equal(logMatchesLiveFilters(rows.nullSource, { requestSource: 'mcp' }), false);
    assert.equal(logMatchesLiveFilters(rows.mcp, { requestSource: 'mcp' }), true);
    assert.equal(logMatchesLiveFilters(rows.modelTestSource, { requestSource: 'mcp' }), false);
});

test('local channel gate 429 is not labeled as upstream rate limiting and new code has copy', () => {
    const gate = getLogVerdict({ request_endpoint: 'chat', error_status: 429, error_code: 'channel_rate_limited' }, 'error');
    assert.equal(gate.kind, 'config');
    assert.ok(!gate.text.includes('服务商已限流'), `gate verdict must not blame upstream: ${gate.text}`);
    assert.equal(humanizeErrorCode('channel_rate_limited'), '渠道全部繁忙，本次未转发');

    const firstToken = getLogVerdict({ request_endpoint: 'chat', error_status: 504, error_code: 'moxia_first_token_timeout' }, 'error');
    assert.equal(firstToken.kind, 'upstream');
    assert.ok(firstToken.text.includes('首字响应超时'));
    assert.equal(humanizeErrorCode('moxia_first_token_timeout'), '服务商首字响应超时');
});
