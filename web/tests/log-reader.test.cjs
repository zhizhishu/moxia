const assert = require('node:assert/strict');
const { test } = require('node:test');
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const { load } = require('./load-typescript.cjs');
const { testIntl } = require('./read-split-source.cjs');
const dir = 'src/components/modules/log/item/';
const { readTranscript } = load(dir + 'transcript.ts');
const project = (body, side = 'request') => readTranscript(JSON.stringify(body), side);
const question = { role: 'user', content: 'original question' };
const call = { id: 'call-1', type: 'function', function: { name: 'read', arguments: '{"id":9007199254740993}' } };
const result = { type: 'tool_result', tool_use_id: 'call-1', content: 'tool content, not a question' };

test('latest input ignores tool continuations, keeps original role, position, definitions and ordered history', () => {
    const assistant = { role: 'assistant', content: null, tool_calls: [call] };
    const tool = { role: 'tool', tool_call_id: 'call-1', content: 'tool #1' };
    const view = project({
        system: [{ type: 'text', text: 'top-level context' }],
        messages: [{ role: 'system', content: 'a' }, question, assistant, tool, { role: 'developer', content: 'b' },
            { role: 'user', content: [result, { type: 'text', text: 'follow up' }, { type: 'image_url', image_url: { url: 'image-ref' } }] },
            { role: 'assistant', content: [{ type: 'tool_use', id: 'call-1', name: 'read', input: { key: 1 } }] },
            { role: 'user', content: [result] }, { role: 'user', tool_call_id: 'x', content: 'explicit tool id' },
            { role: 'function', name: 'read', content: 'legacy' }],
        tools: [{ type: 'function', function: { name: 'read', parameters: { type: 'object' } } }],
    });
    assert.deepEqual(view.context.map(x => [x.role, x.index]), [['system', undefined], ['system', 1], ['developer', 5]]);
    assert.deepEqual(view.history.map(x => [x.role, x.index]), [['user', 2], ['assistant', 3], ['tool', 4]]);
    assert.equal(view.history[1].parts[0].payload.function.arguments, call.function.arguments);
    assert.equal(view.history[2].parts[0].kind, 'result');
    assert.deepEqual([view.latest.role, view.latest.index], ['user', 6]);
    assert.deepEqual(view.latest.parts.map(p => p.kind), ['text', 'media']);
    assert.equal(view.latest.parts[0].text, 'follow up');
    assert.equal(view.latest.parts[1].payload.image_url.url, 'image-ref');
    assert.deepEqual(view.current.map(x => [x.role, x.index, x.parts[0].kind]), [
        ['user', 6, 'result'], ['assistant', 7, 'call'], ['user', 8, 'result'], ['user', 9, 'result'], ['function', 10, 'result'],
    ]);
    assert.equal(view.definitions[0].payload.function.name, 'read');
});

test('no user input is invented for tool-only requests, media-only input is retained', () => {
    const view = project({ messages: [{ role: 'user', content: [result] }] });
    assert.equal(view.latest, undefined);
    assert.deepEqual(view.current[0].parts[0].payload, result);
    const media = [{ type: 'input_audio', input_audio: { format: 'wav', data: 'audio-ref' } }, { type: 'file', file: { file_id: 'f' } }];
    const saved = project({ messages: [question, { role: 'user', content: media }, { role: 'tool', content: 'end' }] });
    assert.deepEqual(saved.latest.parts.map(p => p.payload), media);
    assert.equal(saved.history[0].parts[0].text, question.content);
    const input = project({ input: [question, { type: 'function_call_output', call_id: '42', output: 'done' }] });
    assert.equal(input.latest.index, 1);
    assert.equal(input.current[0].parts[0].kind, 'result');
});

test('responses: text, calls, refusals, reasoning and media remain separate, including multi-choice order', () => {
    const first = { role: 'assistant', content: 'answer', reasoning_content: 'reason', tool_calls: [call], images: [{ type: 'image_url', image_url: { url: 'ref' } }] };
    const view = project({ choices: [{ message: first }, { message: { role: 'assistant', refusal: 'refusal' } }] }, 'response');
    assert.deepEqual(view.current.map(x => x.parts.map(p => p.kind)), [['text', 'media', 'thinking', 'call'], ['refusal']]);
    const output = project({ output: [{ type: 'message', role: 'assistant', content: [{ type: 'output_text', text: 'answer' }] },
        { type: 'function_call', name: 'read', call_id: '42', arguments: '{}' }] }, 'response');
    assert.equal(output.current[0].parts[0].text, 'answer');
    assert.equal(output.current[1].parts[0].payload.call_id, '42');
    const content = project({ type: 'message', role: 'assistant', content: [{ type: 'text', text: 'hello' }, { type: 'tool_use', name: 'read', id: 'x', input: {} }] }, 'response');
    assert.deepEqual(content.current[0].parts.map(p => p.kind), ['text', 'call']);
    const gemini = project({ candidates: [{ content: { role: 'model', parts: [{ text: 'answer' }, { functionCall: { name: 'read' } }] } }] }, 'response');
    assert.equal(gemini.current[0].role, 'model');
    assert.deepEqual(gemini.current[0].parts.map(p => p.kind), ['text', 'call']);
});

test('unknown, partial, empty or numerically lossy bodies fall back as a whole, not a projected subset', () => {
    for (const text of ['', 'not JSON', 'null', '[]', '{"messages":', '{"messages":[{"role":"user","content":"x"}]}\n...[truncated: 99 bytes total]',
        '{"messages":[{"role":"user","content":"x"}],"tools":[{"name":"f","id":9007199254740993}]}']) {
        assert.equal(readTranscript(text, 'request'), null);
    }
    for (const item of [{ messages: [] }, { messages: [question, { role: 'other', content: 'unknown' }] },
        { messages: [question, { role: 'user', content: [{ type: 'unknown' }] }] }, { messages: [question], truncated: true },
        { messages: [{ role: 'assistant', content: null }] }, { messages: [question], tools: [null] }]) assert.equal(project(item), null);
    for (const item of [{ choices: [] }, { choices: [{ delta: { content: 'partial' } }] }, { role: 'user', content: 'not a reply' },
        { output_text: 'partial', status: 'incomplete' }, { output_text: 'partial', error: { message: 'error' } }]) assert.equal(project(item, 'response'), null);
});

test('server markup: input is literal text, no hidden history, schema or tool payload mounted up front', () => {
    const copies = [];
    const { ConversationView } = load(dir + 'ConversationView.tsx', { 'next-intl': testIntl,
        '@/components/common/CopyButton': { CopyIconButton: ({ text }) => { copies.push(text); return null; } },
    });
    const view = project({ system: 'instructions-private', messages: [question, { role: 'user', content: '<img src=x onerror="bad">' },
        { role: 'user', content: [result] }], tools: [{ name: 'read', description: 'schema-private' }] });
    const html = renderToStaticMarkup(React.createElement(ConversationView, { view, imageText: () => null }));
    assert.match(html, /最新用户输入/);
    assert.deepEqual(copies, ['<img src=x onerror="bad">']);
    assert.match(html, /&lt;img src=x/);
    assert.doesNotMatch(html, /<img|original question|instructions-private|schema-private|tool content, not a question/);
    assert.ok(html.indexOf('最新用户输入') < html.indexOf('工具回填'));
    for (const label of ['历史对话', '系统与开发者', '工具定义', 'tool_result', 'call-1']) assert.ok(html.includes(label), label);
});

function all(tree, predicate) {
    if (Array.isArray(tree)) return tree.flatMap(x => all(x, predicate));
    if (!tree?.props) return [];
    return [...(predicate(tree) ? [tree] : []), ...all(tree.props.children, predicate)];
}
function reader(content, side = 'request', incomplete = false) {
    const slots = [true]; // The opening animation frame has elapsed.
    let cursor = 0;
    const { DeferredJsonContent, savedPreview } = load(dir + 'DeferredJsonContent.tsx', {
        react: { ...React, useMemo: f => f(), useEffect() {}, useState(initial) {
            const i = cursor++;
            if (!(i in slots)) slots[i] = initial;
            return [slots[i], value => { slots[i] = value; }];
        } },
        'next-intl': testIntl, 'next-themes': { useTheme: () => ({}) },
        '@/components/ui/morphing-dialog': { useMorphingDialog: () => ({ isOpen: true }) },
        '@/components/common/CopyButton': { CopyIconButton: 'copy' },
        '@uiw/react-json-view': {}, '@uiw/react-json-view/githubDark': {}, '@uiw/react-json-view/githubLight': {},
    });
    function render() {
        cursor = 0;
        const body = DeferredJsonContent.type({ content, side, incomplete, fallbackText: 'no content' });
        if (typeof body.type !== 'function') return body;
        const tree = body.type(body.props);
        const raw = all(tree, n => n.type.name === 'StoredText')[0];
        return [tree, raw && raw.type(raw.props)];
    }
    return {
        render, savedPreview,
        click(label) {
            const button = all(render(), n => n.type === 'button' && n.props.children === label)[0];
            assert.ok(button, `missing ${label}`);
            button.props.onClick();
            return render();
        },
    };
}
const rawText = tree => all(tree, n => n.type === 'pre')[0]?.props.children;
const copyText = tree => all(tree, n => n.type === 'copy')[0]?.props.text;
const viewOf = tree => all(tree, n => n.type.name === 'ConversationView')[0]?.props.view;

test('viewer defaults to reading only when safe, switching keeps exact stored content and does not copy derived text', () => {
    const body = ' {"messages":[{"role":"user","content":"<tag>"}],"unknown": 12}  \n';
    const r = reader(body);
    assert.equal(viewOf(r.render()).latest.parts[0].text, '<tag>');
    assert.equal(copyText(r.render()), body);
    assert.equal(rawText(r.click('已保存原文')), body);
    assert.equal(rawText(r.render()), body, 'a rerender must not override manual raw mode');
    assert.ok(viewOf(r.click('对话')));
    const answer = '{"choices":[{"message":{"role":"assistant","content":"hello"}}]}';
    assert.equal(viewOf(reader(answer, 'response').render()).current[0].parts[0].text, 'hello');
    assert.equal(rawText(reader(answer, 'response', true).render()), answer);
    assert.equal(rawText(reader('unrecognized').render()), 'unrecognized');
    assert.equal(rawText(reader('').render()), 'no content');
    assert.equal(rawText(reader(body, null).render()), body, 'outbound body is not substituted for a request');
});

test('large body: surrogate-safe preview, tail, full text, copy and opt-in reading all use the right source', () => {
    const cutoff = 2048;
    const original = JSON.stringify({ messages: [question] });
    const full = original.padEnd(128 * 1024, ' ') + '\n';
    const r = reader(full);
    assert.equal(rawText(r.render()).length, cutoff);
    assert.equal(viewOf(r.render()), undefined, 'never parse even a syntactically valid preview');
    assert.equal(copyText(r.render()), full);
    assert.equal(viewOf(r.click('按需解析')).latest.parts[0].text, question.content);
    assert.equal(r.savedPreview('a'.repeat(cutoff - 1) + '😀', false), 'a'.repeat(cutoff - 1));
    assert.equal(r.savedPreview('😀' + 'a'.repeat(cutoff - 1), true), 'a'.repeat(cutoff - 1));
    const bad = full + 'invalid-tail';
    const invalid = reader(bad);
    assert.equal(viewOf(invalid.click('按需解析')), undefined);
    assert.equal(copyText(invalid.render()), bad);
    assert.equal(rawText(invalid.click(testIntl.useTranslations('log.card')('showTail'))), bad.slice(-cutoff));
    assert.equal(rawText(invalid.click(testIntl.useTranslations('log.card')('showAll'))), bad);
});

test('detail summary uses actual metrics, lazily expands metadata and keeps the decimal request number', () => {
    let open = false;
    const { DetailTiles } = load(dir + 'DetailTiles.tsx', {
        react: { ...React, useState: () => [open, value => { open = value; }] },
        'next-intl': testIntl, '@/components/ui/badge': { Badge: 'badge' },
        '@/components/common/SafeText': { MonoSafeText: 'mono', SafeText: 'safe' }, '@/lib/utils': { cn: () => '' },
    });
    const directID = '9223372036854775807';
    const props = { directID, sensitiveVisible: true, t: testIntl.useTranslations('log.card'),
        log: { id: 1, ftut: 0, use_time: 2000, input_tokens: 23, output_tokens: 9, cache_hit_tokens: 5, cache_hit_rate: 0.25, cost: 0.25 },
        p: { endpointLines: [], attempts: [], attemptCount: 1, upstreamPaths: [], requestAPIKeyName: 'synthetic name' } };
    const closed = DetailTiles(props);
    assert.deepEqual(all(closed, n => n.type === 'dd').map(n => n.props.children), ['2.00s', '--', '23', '9', '5 · 25.0%', '$0.250000']);
    assert.equal(all(closed, n => n.type.name === 'DetailFields').length, 0);
    all(closed, n => n.type === 'details')[0].props.onToggle({ currentTarget: { open: true } });
    const expanded = all(DetailTiles(props), n => n.type.name === 'DetailFields')[0];
    const fields = expanded.type(expanded.props);
    const values = all(fields, n => n.type === 'mono').map(n => n.props.value);
    assert.ok(values.includes(directID) && values.includes('synthetic name'));
    assert.equal(all(DetailTiles({ ...props, p: { ...props.p, isModelTest: true } }), n => n.type === 'dd').length, 2);
});
