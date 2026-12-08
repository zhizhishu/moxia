// Run from web/: node --test tests/model-price-payload.test.cjs
// The price edit dialog must round-trip per_call; dropping it from the update
// body used to reset per-call (video) billing to 0 on every price edit.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const { toPriceEditValues, buildModelUpdatePayload, parsePriceInput, firstInvalidPriceField, PRICE_FIELDS } = load('src/components/modules/model/price-edit.ts');

test('editing token prices keeps the existing per_call', () => {
    const model = { name: 'video-x', input: 1, output: 2, cache_read: 0.5, cache_write: 0.7, per_call: 0.25 };
    const values = { ...toPriceEditValues(model), input: '3' };
    assert.deepEqual(buildModelUpdatePayload(model.name, values), {
        name: 'video-x', input: 3, output: 2, cache_read: 0.5, cache_write: 0.7, per_call: 0.25,
    });
});

test('per_call is always sent, can be edited and cleared', () => {
    const model = { name: 'm', input: 0, output: 0, cache_read: 0, cache_write: 0 };
    const values = toPriceEditValues(model);
    assert.equal(values.per_call, '0');
    assert.equal(buildModelUpdatePayload('m', values).per_call, 0);
    assert.equal(buildModelUpdatePayload('m', { ...values, per_call: '1.5' }).per_call, 1.5);
    assert.equal(buildModelUpdatePayload('m', { ...values, per_call: '' }).per_call, 0);
});

// Track 6 A: the four token prices and the per-request price share one guard.
// <input min> alone never blocked -1 / NaN / Infinity from being submitted.
test('all five price fields reject negative, NaN and Infinity', () => {
    assert.deepEqual([...PRICE_FIELDS], ['input', 'output', 'cache_read', 'cache_write', 'per_call']);
    for (const bad of ['-1', '-0.0001', 'NaN', 'Infinity', '-Infinity', 'abc', '1e999']) {
        assert.equal(parsePriceInput(bad), null, `${bad} must not parse`);
    }
    assert.equal(parsePriceInput(''), 0, 'empty still means 0');
    assert.equal(parsePriceInput(' 2.5 '), 2.5);
    const values = { input: '1', output: '2', cache_read: '0', cache_write: '0', per_call: '0' };
    assert.equal(firstInvalidPriceField(values), null);
    for (const field of PRICE_FIELDS) {
        for (const bad of ['-1', 'NaN', 'Infinity']) {
            assert.equal(firstInvalidPriceField({ ...values, [field]: bad }), field, `${field}=${bad}`);
        }
    }
});

test('the payload builder refuses invalid values instead of coercing them', () => {
    const values = { input: '1', output: '2', cache_read: '0', cache_write: '0', per_call: '' };
    // 空白仍是 0（不计费），不是“非法”。
    assert.equal(buildModelUpdatePayload('m', values).per_call, 0);
    for (const field of PRICE_FIELDS) {
        for (const bad of ['-1', 'NaN', 'Infinity', '-Infinity', '1e999', 'abc']) {
            assert.throws(() => buildModelUpdatePayload('m', { ...values, [field]: bad }), /invalid price value/,
                `${field}=${bad} 必须报错，不能被 ??0 拾起来静默写掉`);
        }
    }
});
