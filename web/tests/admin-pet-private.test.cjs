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
        react, 'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'fragment' }, '@/api/client': { apiClient },
        '@/components/ui/button': { Button: 'button' }, '@/components/ui/input': { Input: 'input' },
        '@/components/ui/searchable-select': { SearchableSelect: 'choice' },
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
    select(42);
    assert.equal(request.signal.aborted, true);
    finish({ reply: '旧回复' });
    await old;
    const next = render();
    assert.deepEqual(next.context, { scope: 'audit_record', record_id: 42 });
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
    assert.equal(render().messages.length, 0);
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

function find(node, match) {
    if (Array.isArray(node)) {
        for (const child of node) { const value = find(child, match); if (value) return value; }
    } else if (node?.props) {
        if (match(node)) return node.props;
        return find(node.props.children, match);
    }
}

test('rule editing requires explicit selection, excerpt and fresh confirmation after a 409', async t => {
    const posts = [];
    let reads = 0, saved = 0;
    const ui = runtime(t, {
        async get(path) {
            assert.equal(path, '/api/v1/assistant/rules');
            reads++;
            return { revision: 'v' + reads, rules: [{ id: 'r', name: '测试', scope: 'audit', enabled: true,
                action: 'warn', threshold: 0.5, instructions: '原文' + reads, previous_instructions: '上次说明' }] };
        },
        async post(path, body) {
            posts.push({ path, body });
            if (posts.length === 1) throw Object.assign(new Error('conflict'), { code: 409 });
            return { revision: 'v3', change_id: 'change', rule_id: 'r' };
        },
    });
    ui.window.addEventListener('moxia:audit-saved', () => { saved++; });
    const { RuleChange } = ui.load('rule-change.tsx');
    const reply = '分析。建议说明。结论。';
    const render = () => ui.render(() => RuleChange({ reply }));
    const field = kind => find(render(), node => node.props.type === kind);
    const draft = () => find(render(), node => node.type === 'textarea' && !node.props.readOnly);
    const click = label => find(render(), node => node.type === 'button' && node.props.children === label).onClick();
    render();
    await tick();
    assert.equal(draft(), undefined);
    find(render(), node => node.type === 'choice').onValueChange('r');
    assert.equal(draft().value, '原文1');
    click('用上次说明替换草稿');
    assert.equal(draft().value, '上次说明');
    const source = find(render(), node => node.props.readOnly).ref;
    source.current = { value: reply, selectionStart: 0, selectionEnd: reply.length };
    click('用选中文字替换草稿');
    assert.equal(draft().value, '上次说明');
    source.current.selectionStart = 3;
    source.current.selectionEnd = 7;
    click('用选中文字替换草稿');
    assert.equal(draft().value, '建议说明');
    assert.equal(posts.length, 0);
    async function confirm() {
        field('checkbox').onChange({ target: { checked: true } });
        const ref = field('password').ref;
        ref.current = { value: 'example-only' };
        const pending = click('保存规则说明');
        assert.equal(ref.current.value, '');
        await pending;
    }
    await confirm();
    assert.equal(saved, 0);
    assert.equal(reads, 1);
    assert.equal(draft().value, '建议说明');
    assert.equal(field('password'), undefined);
    click('重新加载规则');
    render();
    await tick();
    assert.equal(draft().value, '建议说明');
    assert.ok(find(render(), node => node.props.children === '原文2'));
    assert.equal(field('checkbox').checked, false);
    await click('保存规则说明');
    assert.equal(posts.length, 1);
    await confirm();
    assert.deepEqual(posts[1], { path: '/api/v1/assistant/rule/apply', body: {
        revision: 'v2', rule_id: 'r', instructions: '建议说明', password: 'example-only', confirm: true,
    } });
    assert.equal(saved, 1);
    assert.equal(ui.storage.size, 0);
});
