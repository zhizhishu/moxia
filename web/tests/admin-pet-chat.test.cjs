'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
function setup() {
    const calls = [];
    const apiClient = { get: (...args) => calls.push(args), post: (...args) => calls.push(args) };
    return { calls, ...load('src/components/modules/admin-pet/assistant.ts', { '@/api/client': { apiClient } }) };
}

test('assistant: inference is explicit and uses only selected channel, model, site scope and chat turns', async () => {
    const { calls, petAPI, defaultScope } = setup();
    assert.equal(defaultScope('risk-audit'), 'audit');
    assert.equal(defaultScope('audit'), 'detection');
    assert.equal(defaultScope('setting'), 'none');
    const signal = new AbortController().signal;
    const ctx = { scope: 'audit_record', record_id: 11 };
    await petAPI.targets(signal);
    await petAPI.evidence(ctx, signal);
    assert.deepEqual(calls.map(c => c[0]), ['/api/v1/assistant/targets', '/api/v1/assistant/context']);
    const messages = [{ role: 'user', content: '请核实' }];
    await petAPI.chat({ channel_id: 8, model: 'example', channel_name: 'not-sent', url: 'not-sent' }, ctx, messages, signal);
    assert.equal(calls.length, 3);
    assert.equal(calls[2][0], '/api/v1/assistant/chat');
    assert.deepEqual(JSON.parse(JSON.stringify(calls[2][1])), { ...ctx, channel_id: 8, model: 'example', messages });
    assert.equal(calls[2][3].signal, signal);
});

test('follow-ups contain whole recent pairs, at most nine messages; never clip output into untrusted evidence', () => {
    const { conversation, targetKey } = setup();
    const items = Array.from({ length: 20 }, (_, i) => ({ role: i % 2 ? 'assistant' : 'user', content: String(i) }));
    const bounded = conversation(items, ' next ');
    assert.equal(bounded.length, 9);
    assert.equal(bounded[0].content, '12');
    assert.equal(bounded.at(-1).content, 'next');
    items.at(-1).content = 'X'.repeat(4001);
    assert.equal(conversation(items, 'fresh').length, 1);
    assert.notEqual(targetKey({ channel_id: 1, model: 'x' }), targetKey({ channel_id: 2, model: 'x' }));
});
