'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const model = load('src/components/modules/model-audit/drift-model.ts');

function run() {
    const row = { question_id: 'a1', category: 'arithmetic', repeat: 1, passed: false,
        invalid: true, failed: false, truncated: true, reason: 'length', excerpt: '…' };
    return { schema: 'moxia-drift-report-v1', suite_id: 'drift-fixed12-v1', suite_sha256: 'a'.repeat(64),
        repeats: 1, want_logprobs: true, execution: 'canceled', planned_calls: 12, started_calls: 2,
        summary: { passed: 1, total: 2, invalid: 1, failed: 0, truncated: 1, pass_rate: .5,
            ci95_low: .09, ci95_high: .91, categories: [{ category: 'arithmetic', passed: 1, total: 2 }],
            logprobs_status: 'not_returned', logprobs_captured_items: 0 },
        items: [row, { ...row, question_id: 'a2', passed: true, invalid: false, truncated: false }] };
}

test('stored reports preserve invalid attempts, planned vs started counts, and absence of entropy', () => {
    const r = model.readDriftReport(run());
    assert.equal(r.planned, 12);
    assert.equal(r.started, 2);
    assert.equal(r.total, 2);
    assert.equal(r.items.length, 2);
    assert.equal(r.items[0].truncated, true);
    assert.equal(r.passRate, .5);
    assert.equal(r.log.entropy, null);
    assert.equal(r.log.top1, null);
});

test('malformed or wrong-schema reports never silently render a reduced denominator', () => {
    const r = run();
    assert.equal(model.readDriftReport({ ...r, schema: 'other' }), null);
    assert.equal(model.readDriftReport({ ...r, items: r.items.slice(1) }), null);
    assert.equal(model.readDriftReport({ ...r, summary: { ...r.summary, passed: 3 } }), null);
    assert.equal(model.readDriftReport({ ...r, summary: { ...r.summary, ci95_low: NaN } }), null);
});

test('availability is independent of a real numeric zero', () => {
    for (const status of ['not_returned', 'unsupported_protocol', 'unsupported_upstream', 'invalid']) {
        const m = model.driftLogprobs(true, { status, captured: 1, mean_coarse_entropy: 0 });
        assert.equal(m.entropy, null);
        assert.equal(m.status, status);
    }
    const valid = { status: 'captured', captured: 1, mean_coarse_entropy: 0, mean_top1_prob: 1 };
    assert.equal(model.driftLogprobs(true, valid).entropy, 0);
    assert.equal(model.driftLogprobs(false, valid).entropy, null);
    assert.equal(model.driftLogprobs(true, { ...valid, captured: 0 }).entropy, null);
});

test('baseline IDs reject self, non-integers, coercion and precision loss', () => {
    for (const other of ['0', '14', '', '-2', '1.5', '1e2', '0xff', '9007199254740993']) {
        assert.equal(model.baselineIdFor(14, other), null);
    }
    assert.equal(model.baselineIdFor(null, '33'), null);
    assert.equal(model.baselineIdFor(14, ' 33 '), 33);
});

function hooks() {
    const calls = [];
    const invalidations = [];
    const f = load('src/api/endpoints/model-audit/hooks/drift.ts', {
        '@tanstack/react-query': { useQuery: x => x, useMutation: x => x,
            useQueryClient: () => ({ invalidateQueries: x => invalidations.push(x) }) },
        '../client': { apiClient: { get: (...args) => calls.push(['get', ...args]),
            post: (...args) => calls.push(['post', ...args]) } },
    });
    return { f, calls, invalidations };
}

test('planning is keyed to model, channel, repeats and requested logprobs', async () => {
    const { f, calls } = hooks();
    const input = { channelId: 9, model: '  pilot ', repeats: 2, wantLogprobs: false };
    const quote = f.useDriftPlan(input);
    for (const change of [{ channelId: 10 }, { model: 'other' }, { repeats: 1 }, { wantLogprobs: true }]) {
        assert.notDeepEqual(f.useDriftPlan({ ...input, ...change }).queryKey, quote.queryKey);
    }
    assert.equal(f.useDriftPlan({ ...input, model: '  ' }).enabled, false);
    assert.equal(f.useDriftPlan({ ...input, enabled: false }).enabled, false);
    await quote.queryFn({});
    assert.deepEqual(calls[0].slice(0, 3), ['get', '/api/v1/model-audit/drift-plan', {
        channel_id: 9, model: 'pilot', repeats: 2, want_logprobs: false,
    }]);
});

test('manual enqueue refreshes jobs; offline compare never enqueues or invalidates', async () => {
    const { f, calls, invalidations } = hooks();
    const enqueue = f.useEnqueueDriftCheck();
    const compare = f.useDriftCompare();
    assert.deepEqual(calls, []);
    const run = { channel_id: 9, kind: 'drift_check', models: ['pilot'],
        drift: { repeats: 2, want_logprobs: true, suite_id: 'drift-fixed12-v1' } };
    await enqueue.mutationFn(run);
    assert.deepEqual(calls.pop(), ['post', '/api/v1/model-audit/enqueue', run]);
    assert.equal(enqueue.retry, false);
    enqueue.onSuccess();
    assert.deepEqual(invalidations, [{ queryKey: ['model-audit', 'jobs'] }]);
    const ids = { result_id: 20, baseline_result_id: 10 };
    await compare.mutationFn(ids);
    assert.deepEqual(calls, [['post', '/api/v1/model-audit/drift-compare', ids]]);
    assert.equal(compare.onSuccess, undefined);
});
