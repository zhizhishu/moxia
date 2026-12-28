'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const { load } = require('./load-typescript.cjs');
const { PlatformExpense, cloudTotals, cloudAmount, platformTotal } = load('src/components/modules/risk-audit/platform-expense.tsx');

test('platform costs: never count a cache hit as a dispatch or infer legacy image batches', () => {
    const rows = [
        { method: 'openai', model: 'same', rounds: 2, dispatches: 3, legacy_rounds: 1, unknown_rounds: 1, cost: 0.125, input_tokens: 32 },
        { method: 'decisions', model: 'same', rounds: 1, dispatches: 1, cost: 0.5, input_tokens: 48, output_tokens: 2, estimated_rounds: 1 },
        { method: 'openai', model: 'same', cache_hits: 1 },
    ];
    const a = cloudTotals(rows, 'openai');
    assert.equal(a.dispatches, 3);
    assert.equal(a.rounds, 2);
    assert.equal(a.cache_hits, 1);
    assert.equal(a.input_tokens, 32);
    assert.equal(a.cost, 0.125);
    assert.equal(cloudTotals(rows, 'decisions').input_tokens, 48);
    assert.equal(platformTotal(rows, 'zh-Hans'), '平台费用 $0.6250 · 含估算 · 费用不全');
    const markup = renderToStaticMarkup(React.createElement(PlatformExpense, { rows, locale: 'zh-Hans' }));
    for (const field of ['通用审查', '意图决策', '≥ 3', '缓存命中', '旧记录仅有轮次', '按模型查看', '$0.1250', '$0.5000']) assert.ok(markup.includes(field), field);
    assert.equal(markup.split('>same<').length - 1, 2);
});

test('unknown and unpriced values do not masquerade as a confirmed zero', () => {
    const raw = cloudTotals([{ method: 'openai', rounds: 1, unknown_rounds: 1, missing_usage_calls: 1 }]);
    assert.equal(cloudAmount(raw, 'zh-Hans'), '费用不全');
    assert.equal(cloudAmount({ ...raw, unknown_rounds: 0, unpriced_rounds: 1 }, 'en'), 'No price');
    assert.equal(cloudAmount(cloudTotals([]), 'zh-Hant'), '$0');
});
