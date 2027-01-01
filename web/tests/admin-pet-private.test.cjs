'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const root = 'src/components/modules/admin-pet/';
const tick = () => new Promise(resolve => setImmediate(resolve));

// Render a single hook/component. Effects settle between explicit renders, not on a timer.
function runtime(t, apiClient) {
    const slots = [];
    const effects = [];
    let cursor = 0;
    const slot = () => slots[cursor++] ??= {};
    const changed = (s, deps) => !s.deps || deps.some((value, i) => !Object.is(value, s.deps[i]));
    function effect(fn, deps) {
        const s = slot();
        if (!changed(s, deps)) return;
        s.deps = deps;
        effects.push(() => { s.cleanup?.(); s.cleanup = fn(); });
    }
    const react = {
        useEffect: effect, useLayoutEffect: effect,
        useState(initial) {
            const s = slot();
            if (!('value' in s)) s.value = typeof initial === 'function' ? initial() : initial;
            return [s.value, next => { s.value = typeof next === 'function' ? next(s.value) : next; }];
        },
        useRef(initial) {
            const s = slot();
            if (!('current' in s)) s.current = initial;
            return s;
        },
        useCallback(fn, deps) {
            const s = slot();
            if (changed(s, deps)) { s.value = fn; s.deps = deps; }
            return s.value;
        },
    };
    const jsx = (type, props) => ({ type, props });
    const window = new EventTarget();
    const storage = new Map();
    const restore = [];
    for (const [name, value] of Object.entries({ window, localStorage: {
        getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value),
    } })) {
        const old = Object.getOwnPropertyDescriptor(globalThis, name);
        Object.defineProperty(globalThis, name, { configurable: true, value });
        restore.push(() => { if (old) Object.defineProperty(globalThis, name, old); else delete globalThis[name]; });
    }
    t.after(() => {
        try { slots.forEach(s => s.cleanup?.()); } finally { restore.forEach(fn => fn()); }
    });
    const mocks = {
        react, 'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'fragment' }, '@/api/client': { apiClient, getSharedQueryClient: () => null },
        '@/components/ui/button': { Button: 'button' }, '@/components/ui/input': { Input: 'input' },
        '@/components/ui/searchable-select': { SearchableSelect: 'choice' },
        'next-intl': { useTranslations: namespace => key => `${namespace}.${key}` },
    };
    return {
        window, storage, load: file => load(root + file, mocks),
        render(fn) { cursor = 0; const result = fn(); effects.splice(0).forEach(run => run()); return result; },
    };
}

test('selection is passive, revokes sample and preferences and cancels stale inference', async t => {
    const calls = [];
    const target = { channel_id: 1, model: 'demo' };
    let finish;
    const ui = runtime(t, {
        async get(path) { calls.push({ path }); return [target]; },
        async post(path, body, _, { signal }) {
            calls.push({ path, body, signal });
            if (path.endsWith('/chat')) return new Promise(resolve => { finish = resolve; });
            return { lines: ['方法：local'], sample: body.include_sample ? 'example' : undefined };
        },
    });
    const { usePetChat } = ui.load('use-pet-chat.ts');
    let open = false, route = 'risk-audit';
    const render = () => ui.render(() => usePetChat(2, route, open));
    const select = detail => ui.window.dispatchEvent(Object.assign(new Event('moxia:audit-selection'), { detail }));
    render();
    select(41);
    assert.deepEqual(render().context, { scope: 'audit_record', record_id: 41 });
    assert.equal(calls.length, 0);
    open = true;
    render().pickModel(JSON.stringify([1, 'demo']));
    render().pickContext({ scope: 'audit_record', record_id: 41, include_sample: true });
    render();
    await tick();
    const chat = render();
    assert.equal(chat.evidence.sample, 'example');
    chat.pickMemories([{ scope: 'audit', id: 7, text: '先列依据' }, { scope: 'logs', id: 8, text: '其他范围' }]);
    chat.setInput('核对');
    select(41);
    assert.equal(calls.some(call => call.path.endsWith('/chat')), false);
    const old = render().send();
    const request = calls.at(-1);
    assert.deepEqual(request.body.memory_ids, [7]);
    assert.equal(request.body.include_sample, true);
    assert.equal(render().context.include_sample, false);
    select(42);
    assert.equal(request.signal.aborted, true);
    finish({ reply: '旧回复' });
    await old;
    const next = render();
    assert.deepEqual(next.context, { scope: 'audit_record', record_id: 42 });
    assert.equal(next.stopped, false);
    assert.equal(next.progress, undefined);
    assert.deepEqual(next.messages, []);
    assert.deepEqual(next.memories, []);
    assert.equal(next.input, '');
    assert.equal(next.evidence, undefined);
    next.dismiss();
    assert.equal(render().recordID, undefined);
    assert.deepEqual(render().context, { scope: 'audit' });
    select(42);
    assert.equal(render().recordID, 42);
    select(null);
    assert.deepEqual(render().context, { scope: 'audit' });
    route = 'log';
    render();
    select(43);
    assert.deepEqual(render().context, { scope: 'logs' });
    assert.equal(calls.filter(call => call.path.endsWith('/chat')).length, 1);
});

test('object, page and sample changes keep only unsent text, not an authorization or edit', async t => {
    const calls = [];
    const ui = runtime(t, {
        async get() { return [{ channel_id: 1, model: 'example', protocol: 'openai-chat' }]; },
        async post(path, body) { calls.push({ path, body }); return { lines: [], sample: 'private fixture' }; },
    });
    const { usePetChat } = ui.load('use-pet-chat.ts');
    let route = 'risk-audit';
    const render = () => ui.render(() => usePetChat(2, route, true));
    const select = detail => ui.window.dispatchEvent(Object.assign(new Event('moxia:audit-selection'), { detail }));
    const text = '对比一下这两笔请求，\n  不要修改配置。';
    render().setInput(text);
    render().pickModel(JSON.stringify([1, 'example']));
    await tick();
    assert.equal(render().input, text);
    render().pickContext({ scope: 'audit_record', record_id: 9, include_sample: true });
    render(); await tick();
    render().pickMemories([{ scope: 'audit', id: 8, text: 'old context' }]);
    render().setDraft({ kind: 'rule', rule_id: 'example', before: 'old', after: 'new' });
    select(10);
    const next = render();
    assert.equal(next.input, text);
    assert.equal(next.draft, undefined);
    assert.equal(next.evidence, undefined);
    assert.deepEqual(next.context, { scope: 'audit_record', record_id: 10 });
    assert.deepEqual(next.memories, []);
    route = 'log'; render();
    assert.equal(render().input, text);
    assert.equal(render().context.scope, 'logs');
    assert.equal(calls.some(call => call.path.endsWith('/chat')), false);
    render().newChat(true);
    assert.equal(render().input, '');
    assert.equal(render().temporary, true);
});

test('a manual stop and a failed stream are distinct; neither commits a partial turn or retries', async t => {
    const calls = [];
    const ui = runtime(t, {
        async get() { return [{ channel_id: 1, model: 'demo', protocol: 'openai-chat' }]; },
        async post(path, body, _, { signal, readSuccess }) {
            const source = new ReadableStream({ start(controller) { calls.push({ body, signal, controller }); } });
            return readSuccess(new Response(source, { headers: { 'Content-Type': 'application/x-ndjson' } }));
        },
    });
    const { usePetChat } = ui.load('use-pet-chat.ts');
    const render = () => ui.render(() => usePetChat(2, 'home', true));
    const emit = event => calls.at(-1).controller.enqueue(new TextEncoder().encode(JSON.stringify(event) + '\n'));
    render().pickModel(JSON.stringify([1, 'demo']));
    await tick();
    const question = '查一下当前页';
    render().setInput(question);
    const first = render().send();
    emit({ type: 'read', label: '已读取当前页摘要' });
    emit({ type: 'delta', text: '片段' });
    await tick();
    assert.deepEqual(render().progress, { text: '片段', reads: ['已读取当前页摘要'] });
    render().stop();
    await first;
    assert.equal(calls.length, 1);
    assert.equal(calls[0].signal.aborted, true);
    assert.equal(render().stopped, true);
    assert.equal(render().failure, '');
    assert.equal(render().input, question);
    assert.equal(render().progress, undefined);
    assert.deepEqual(render().messages, []);

    const second = render().send();
    emit({ type: 'delta', text: '不完整' });
    emit({ type: 'error', message: 'private failure detail' });
    await second;
    const failed = render();
    assert.equal(calls.length, 2);
    assert.deepEqual(calls[1].body.messages, [{ role: 'user', content: question }]);
    assert.equal(failed.stopped, false);
    assert.equal(failed.failure, 'adminPet.stream.interrupted');
    assert.equal(failed.pending, '');
    assert.equal(failed.input, question);
    assert.equal(failed.progress, undefined);
    assert.equal(failed.draft, undefined);
    assert.deepEqual(failed.messages, []);
});

test('switching preferences, data or models does not replay earlier turns or selections', async t => {
    const requests = [];
    const ui = runtime(t, {
        async get() { return [{ channel_id: 1, model: 'a' }, { channel_id: 1, model: 'b' }]; },
        async post(path, body) {
            if (!path.endsWith('/chat')) return { lines: [] };
            requests.push(body);
            return { reply: '回答' };
        },
    });
    const { usePetChat } = ui.load('use-pet-chat.ts');
    const render = () => ui.render(() => usePetChat(2, 'log', true));
    const preference = { scope: 'logs', id: 8, text: '只列错误' };
    render().pickModel(JSON.stringify([1, 'a']));
    render();
    await tick();
    render().pickMemories([preference]);
    render().setInput('旧问题');
    await render().send();
    assert.equal(render().messages.length, 2);
    render().pickMemories([]);
    assert.equal(render().messages.length, 2);
    assert.ok(render().messages.every(m => m.detached));
    render().setInput('新问题');
    await render().send();
    assert.deepEqual(requests[1].messages, [{ role: 'user', content: '新问题' }]);
    assert.equal(Object.hasOwn(requests[1], 'memory_ids'), false);
    render().pickMemories([preference]);
    render().pickModel(JSON.stringify([1, 'b']));
    assert.deepEqual(render().memories, []);
    render().pickMemories([preference]);
    render().pickContext({ scope: 'none' });
    assert.deepEqual(render().memories, []);
    assert.deepEqual(render().messages, []);
});

test('plain conversation survives route changes, pins persist only per target, temporary chat ignores tools and pins', async t => {
    const sent = [];
    const target = { channel_id: 4, model: 'example' };
    const ui = runtime(t, {
        async get() { return [target]; },
        async post(path, body) { sent.push({ path, body }); return { reply: '下一句' }; },
    });
    const { usePetChat } = ui.load('use-pet-chat.ts');
    let page = 'home';
    const render = () => ui.render(() => usePetChat(26, page, true));
    const key = JSON.stringify([4, 'example']);
    render().pickModel(key);
    await tick();
    render().setInput('普通聊天');
    await render().send();
    page = 'risk-audit'; render();
    assert.equal(render().messages.length, 2);
    const mem = { id: 3, scope: 'personal', text: '私人偏好', updated_at: '2026-12-29T16:00:00Z' };
    assert.ok(render().pin([mem]));
    assert.equal(JSON.stringify([...ui.storage.values()]).includes(mem.text), false);
    render().newChat();render().setInput('新话题');await render().send();
    assert.deepEqual(sent.at(-1).body.memory_ids,[3]);
    assert.deepEqual(sent.at(-1).body.memory_versions,{3:mem.updated_at});
    assert.equal(sent.at(-1).body.messages.length,1);
    render().newChat(true);render();render().setInput('临时对话');await render().send();
    assert.equal(sent.at(-1).body.scope,'none');
    for(const key of ['on_demand','selection','memory_ids','memory_versions','earlier'])assert.ok(!(key in sent.at(-1).body));
    render().newChat();render();render().setInput('渠道 #41 的 translate 是什么');await render().send();
    assert.deepEqual(sent.at(-1).body.selection,{channel_id:41});
    assert.equal(sent.at(-1).body.channel_id,4);
    assert.equal(sent.at(-1).body.messages.length,1);
    assert.equal(sent.some(x=>x.path.endsWith('/context')),false);
});

test('draft application requires isolated password and a fresh revision; chat never sees either approval', async t => {
    const posts = [];
    const ui=runtime(t, {async post(path,body){posts.push({path,body});
        if(posts.length===1)throw Object.assign(new Error('conflict'),{code:409});
        return {revision:'next',change_id:18,rule_id:'found'};
    },getSharedQueryClient(){return null}});
    let events=0;ui.window.addEventListener('moxia:audit-saved',()=>events++);
    // Use the same dependency injection as the handler-facing API.
    const draft={kind:'rule',rule_id:'found',revision:'first',after:'new',before:'old',scope:'local'};
    const {commitDraft}=ui.load('rule-change.tsx');
    await assert.rejects(commitDraft(draft,''));assert.equal(posts.length,0);
    await assert.rejects(commitDraft(draft,'test-only'),{code:409});assert.equal(events,0);
    const result=await commitDraft({...draft,revision:'fresh'},'test-only');
    assert.deepEqual(result.undo,{...draft,revision:'next',after:'old',before:'new'});
    assert.equal(events,1);assert.equal(posts.length,2);
    assert.deepEqual(posts[1],{path:'/api/v1/assistant/rule/apply',body:{revision:'fresh',rule_id:'found',instructions:'new',password:'test-only',confirm:true}});
    assert.ok(!JSON.stringify(result).includes('test-only'));assert.equal(ui.storage.size,0);
});
