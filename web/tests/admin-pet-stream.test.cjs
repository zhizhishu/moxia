'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const dir = 'src/components/modules/admin-pet/';
const { consumeChat } = load(dir + 'chat-stream.ts');
const frame = data => JSON.stringify(data) + '\n';
const bytes = text => new TextEncoder().encode(text);
const stream = body => new Response(body, { headers: { 'Content-Type': 'application/x-ndjson; charset=utf-8' } });
const done = { type: 'done', result: { reply: '墨匣', reads: ['inspect_page'], input_tokens: 10, output_tokens: 2 } };

test('agent read and UTF-8 text are visible before a single authoritative terminal result', async () => {
    const progress = [];
    let sender;
    const response = stream(new ReadableStream({ start(controller) { sender = controller; } }));
    const task = consumeChat(response, new AbortController().signal, value => progress.push(value));
    const prefix = frame({ type: 'read', label: '已读取当前页摘要' }) + frame({ type: 'delta', text: '墨' });
    for (const byte of bytes(prefix)) sender.enqueue(Uint8Array.of(byte));
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(progress.map(p => p.text), ['', '墨']);
    assert.deepEqual(progress[0].reads, ['已读取当前页摘要']);
    sender.enqueue(bytes(frame({ type: 'delta', text: '匣' }) + frame(done)));
    sender.close();
    assert.deepEqual(await task, done.result);
    assert.equal(progress.at(-1).text, '墨匣');
});

test('invalid, cancelled and unfinished streams never become successful turns or edits', async () => {
    const prefix = frame({ type: 'delta', text: '未完成' });
    for (const body of [prefix, prefix + frame({ type: 'error', message: 'failure' }), '{',
        frame({ type: 'reasoning', text: 'not visible' }), frame({ type: 'done', result: { draft: {} } }),
        frame(done) + frame(done), frame(done) + prefix, Uint8Array.of(0xff)]) {
        const seen = [];
        await assert.rejects(consumeChat(stream(body), new AbortController().signal, item => seen.push(item)));
        assert.ok(seen.every(p => p.text === '未完成'));
    }
    const ac = new AbortController();
    let cancelled = 0;
    const pending = stream(new ReadableStream({ cancel() { cancelled++; } }));
    const task = consumeChat(pending, ac.signal, () => assert.fail('late progress'));
    ac.abort();
    await assert.rejects(task);
    assert.equal(cancelled, 1);
});

test('select transport before dispatch: compatible JSON or stream; never a paid retry', async () => {
    const requests = [];
    const apiClient = { async post(path, body, _, options) {
        requests.push(body);
        return options.readSuccess ? options.readSuccess(stream(frame({ type: 'error' }))) : done.result;
    } };
    const { petAPI } = load(dir + 'assistant.ts', { '@/api/client': { apiClient } });
    const invoke = protocol => petAPI.chat({ channel_id: 1, model: 'demo', protocol }, { scope: 'none' },
        [{ role: 'user', content: 'test' }], new AbortController().signal, [], {}, () => {});
    assert.deepEqual(await invoke('anthropic-messages'), done.result);
    await assert.rejects(invoke('openai-chat'));
    assert.deepEqual(requests.map(x => x.stream), [undefined, true]);
});
