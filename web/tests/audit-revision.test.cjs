const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const dir = 'src/components/modules/risk-audit/';
const { createConfigSaveQueue } = load(dir + 'save-queue.ts');
const { createAuditVersion } = load(dir + 'use-audit-version.ts', { react: {} });

test('request-audit couples each queued edit to the previous server acknowledgment', () => {
    const state = createAuditVersion('v1', 'base-a');
    const queue = createConfigSaveQueue();
    const runs = [];
    const run = (n, done) => runs.push({ n, version: state.audit, done });
    for (let i = 0; i < 3; i++) queue.enqueue(v => v + 1, 0, run);
    assert.equal(runs.length, 1);
    state.accept({ revision: 'v2' });
    runs[0].done(true);
    assert.equal(runs[1].version, 'v2');
    runs[1].done(false, true);
    assert.equal(runs.length, 2, 'stale queued work must not be replayed');
    assert.equal(queue.latest(), 1);
    assert.equal(queue.busy(), false);
    assert.equal(state.base, 'base-a');
    state.sync('v9', 'base-b');
    assert.equal(state.audit, 'v9');
    assert.equal(state.base, 'base-b');
});
