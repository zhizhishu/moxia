'use strict';
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');
const { canvasActivity, sameActivity, laneKey } = load('src/components/modules/access-plan/canvas-activity.ts', {
    '@/lib/model-aliases': load('src/lib/model-aliases.ts'),
});
const now = Date.parse('2026-12-28T05:00:00Z');
const at = delta => new Date(now + delta).toISOString();
const entry = { route_model: 'Chat-Pro', channel_id: 4, upstream_model: 'wire-east', started_at: at(-500), done: false, status: 'trying' };
const k = laneKey('chat-pro', 4, 'wire-east');
const trace = { id: 1, canvas_plan_id: 7, done: false, candidates: [{ channel_id: 9 }], tries: [entry] };

test('a lane needs a real try, exact plan, channel, wire and request model', () => {
    const observed = canvasActivity([trace], 7, now);
    assert.equal(observed.get(k).status, 'trying');
    assert.equal(observed.size, 1, 'candidates are not tries');
    for (const [model, key, wire] of [['other', 4, 'wire-east'], ['Chat-Pro', 3, 'wire-east'], ['Chat-Pro', 4, 'wire-west']]) {
        assert.ok(!observed.has(laneKey(model, key, wire)));
    }
    for (const override of [{ hydrated: true }, { canvas_plan_id: 8 }, { canvas_plan_id: undefined }, { done: true }, { tries: [] }]) {
        assert.equal(canvasActivity([{ ...trace, ...override }], 7, now).size, 0);
    }
    for (const extra of [{ status: 'skipped' }, { race_mode: true }, { started_at: 'bad' }, { route_model: '' }]) {
        assert.equal(canvasActivity([{ ...trace, tries: [{ ...entry, ...extra }] }], 7, now).size, 0);
    }
});

test('same tier never implies a hit; progress wins over previous results, and terminal receipts expire', () => {
    const prev = { ...trace, done: true, tries: [{ ...entry, done: true, status: 'success', finished_at: at(-2000) }] };
    const error = { ...prev, tries: [{ ...prev.tries[0], status: 'error', finished_at: at(-1000) }] };
    const active = canvasActivity([prev, trace, error], 7, now);
    assert.equal(active.get(k).status, 'trying');
    assert.equal(canvasActivity([error, prev], 7, now).get(k).status, 'error');
    assert.ok(sameActivity(active, canvasActivity([trace], 7, now)));
    assert.ok(!sameActivity(active, canvasActivity([prev], 7, now)));
    assert.equal(canvasActivity([prev], 7, now + 59000).size, 0);
});
