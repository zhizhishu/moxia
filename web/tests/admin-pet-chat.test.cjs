'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
function setup() {
    const calls = [];
    const apiClient = { get: (...args) => calls.push(args), post: (...args) => calls.push(args), delete: (...args) => calls.push(args) };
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
    await petAPI.evidence({ ...ctx, selection: {} }, signal);
    assert.deepEqual(calls.at(-1)[1], ctx);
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

test('preferences have a scoped CRUD contract; no raw preference text goes to chat', () => {
    const { calls, petAPI, memoryScope } = setup();
    const signal = new AbortController().signal;
    assert.equal(memoryScope('audit_record'), 'audit');
    assert.equal(memoryScope('logs'), 'logs');
    assert.equal(memoryScope('none'), undefined);
    petAPI.memories('audit', signal);
    petAPI.saveMemory('audit', '  先列依据  ');
    petAPI.saveMemory('audit', '先说结论', 7);
    petAPI.forgetMemory(7);
    assert.deepEqual(calls, [
        ['/api/v1/assistant/memories', { scope: 'audit' }, { signal }],
        ['/api/v1/assistant/memories', { scope: 'audit', text: '先列依据' }],
        ['/api/v1/assistant/memories', { scope: 'audit', text: '先说结论', id: 7 }],
        ['/api/v1/assistant/memories/7'],
    ]);
    const target = { channel_id: 3, model: 'example' };
    petAPI.chat(target, { scope: 'audit_record', record_id: 88 }, [], signal, [7, 7, -1, 12, 4, 8]);
    assert.deepEqual(calls[4][1], { ...target, scope: 'audit_record', record_id: 88, messages: [], memory_ids: [7, 12, 4] });
    petAPI.chat(target, { scope: 'none' }, [], signal, [7]);
    assert.equal(Object.hasOwn(calls[5][1], 'memory_ids'), false);
});

test('preference validation rejects secrets, blank text and more than 240 Unicode characters before POST', () => {
    const { calls, petAPI, memoryIssue } = setup();
    assert.equal(memoryIssue('墨'.repeat(240)), '');
    for (const question of ['Token 是什么？', '密码是怎么验证的？', '请解释 Cookie 为什么失效', '优先解释 API Key 用途']) assert.equal(memoryIssue(question), '');
    for (const secret of ['密码是示例内容','Token 为 not-a-real-key','不要记住 Cookie: example']) assert.notEqual(memoryIssue(secret),'');
    assert.equal(memoryIssue('😀'.repeat(240)), '');
    for (const text of ['  ', '墨'.repeat(241), 'sk-example-only', 'Bearer example', 'API_KEY=demo', '密码：示例', 'token: placeholder']) {
        assert.throws(() => petAPI.saveMemory('audit', text));
    }
    assert.equal(calls.length, 0);
});

test('record suggestions are local and use fixed evidence labels, never the sample or arbitrary rule text', () => {
    const { calls, recordSuggestion } = setup();
    const ask = (...lines) => recordSuggestion({ lines, sample: 'untrusted' });
    assert.match(ask('结论：未审（unaudited，fail-open）'), /未审/);
    assert.match(ask('方法：reply_local（回复实时拦截）'), /回复/);
    assert.match(ask('结论：拦截（block）', '命中规则：无'), /没有记录命中规则/);
    assert.doesNotMatch(ask('方法：decisions（决策模型）', '命中规则：untrusted'), /untrusted/);
    assert.equal(calls.length, 0);
});
