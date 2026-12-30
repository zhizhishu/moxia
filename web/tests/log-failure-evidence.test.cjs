/* eslint-disable @typescript-eslint/no-require-imports -- CommonJS test harness */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { createElement } = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const { load } = require('./load-typescript.cjs');

function render(calls, extras = {}) {
    const copies = [];
    const { DebugInfoPanel } = load('src/components/modules/log/DebugInfoPanel.tsx', {
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        '@/components/common/CopyButton': {
            CopyIconButton: ({ text }) => {
                copies.push(text);
                return createElement('button', {}, 'Copy');
            },
        },
    });
    const info = { timing: { total_ms: 25 }, calls, ...extras };
    const html = renderToStaticMarkup(createElement(DebugInfoPanel, { info, defaultOpen: true }));
    return { html, copies };
}

test('failure evidence: raw text renders inert and copy receives the exact document', () => {
    const body = ' \r\n{ "d": 1e+3, "d": 2, "note": "<script>untrusted()</script>&" }\n\t';
    const { html, copies } = render([{ status: 502, error_body: body, error_body_state: 'complete' }]);
    assert.match(html, /上游失败原文/);
    assert.match(html, />完整</);
    assert.match(html, /<pre[^>]*>[\s\S]*1e\+3[\s\S]*&lt;script&gt;untrusted\(\)&lt;\/script&gt;&amp;/);
    assert.doesNotMatch(html, /<script>|未记录正文/);
    assert.deepEqual(copies, [body]);
});

test('failure evidence: only a completed empty read is an empty document', () => {
    const { html, copies } = render([
        { status: 401, error_body_state: 'complete' },
        { status: 429, error_body_state: 'not_read' },
        { status: 500, error_body_state: 'read_error' },
        { status: 502, error_body_state: 'unsupported_encoding' },
        { status: 503, error_body_state: 'non_text' },
        { status: 502, error_body_state: 'row_limit' },
        { status: 503, error_body_state: 'future_state' },
        { status: 302 },
    ], { truncated: true, dropped_calls: 2 });
    assert.equal(html.match(/正文为空/g)?.length, 1);
    for (const label of ['未读取正文', '读取正文失败', '不支持此响应编码', '不是可展示的文本', '本条日志的正文总量上限，未保留正文', '未知采集状态：future_state', '未记录正文和读取状态', '2 次转发未记录']) {
        assert.ok(html.includes(label), label);
    }
    assert.doesNotMatch(html, /<pre|内容较多|太长/);
    assert.deepEqual(copies, []);
});

test('failure evidence: partial and legacy documents never masquerade as complete', () => {
    const { html, copies } = render([
        { status: 504, error_body_state: 'incomplete', error_body: '  prefix\n' },
        { status: 503, error_body_state: 'size_limit', error_body: '{"code":' },
        { status: 503, error_body_state: 'row_limit', error_body: '末尾' },
        { status: 403, error_body: '  \n' },
    ], { truncated: true });
    for (const label of ['读取未完成', '单份正文大小上限', '本条日志的正文总量上限', '未记录完整性']) {
        assert.ok(html.includes(label), label);
    }
    assert.equal(html.match(/仅保留片段/g)?.length, 3);
    assert.doesNotMatch(html, />完整<|正文为空/);
    assert.deepEqual(copies, ['  prefix\n', '{"code":', '末尾', '  \n']);
});

test('failure evidence: no invented HTTP body for success or transport errors', () => {
    const error = 'transport\n  <b>failed</b> ';
    const { html, copies } = render([{ status: 200 }, { status: 204 }, { error }]);
    assert.doesNotMatch(html, /上游失败原文|正文为空|未记录正文|<b>failed/);
    assert.match(html, /传输错误/);
    assert.deepEqual(copies, [error]);
});
