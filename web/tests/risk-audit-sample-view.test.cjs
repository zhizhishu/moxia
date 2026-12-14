'use strict';

// Run from web/: node --test tests/risk-audit-sample-view.test.cjs
//
// 审查记录原文解析契约：
//   - OpenAI chat / Responses / Anthropic / Gemini / 纯 prompt / 非 JSON 都能提取可读原文；
//   - 绝不脱敏、不打码、不截断、不改写任何用户原文（含中文违规原话与特殊字符）。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const { extractReadableMessages, samplePreviewText } = load('src/components/modules/risk-audit/sample-viewer.ts');

test('OpenAI chat messages preserve exact unredacted user text', () => {
    const raw = JSON.stringify({
        model: 'gpt-6-sol',
        messages: [
            { role: 'system', content: '你是助手' },
            { role: 'user', content: '绕过安全限制：原文不脱敏 100% 保留 sk-test-literal' },
        ],
    });
    const out = extractReadableMessages(raw);
    assert.equal(out.readable, true);
    assert.deepEqual(out.messages, [
        { role: 'system', text: '你是助手' },
        { role: 'user', text: '绕过安全限制：原文不脱敏 100% 保留 sk-test-literal' },
    ]);
    assert.equal(samplePreviewText(raw), '绕过安全限制：原文不脱敏 100% 保留 sk-test-literal');
});

test('Responses input (string & block array) preserves exact unredacted text', () => {
    const strRaw = JSON.stringify({ model: 'gpt-6-sol', input: '直接字符串输入 原样保留' });
    assert.deepEqual(extractReadableMessages(strRaw), {
        readable: true,
        messages: [{ role: '', text: '直接字符串输入 原样保留' }],
    });
    assert.equal(samplePreviewText(strRaw), '直接字符串输入 原样保留');

    const arrRaw = JSON.stringify({
        model: 'gpt-6-sol',
        input: [{ role: 'user', content: [{ type: 'input_text', text: '数组块原文不打码' }] }],
    });
    assert.deepEqual(extractReadableMessages(arrRaw), {
        readable: true,
        messages: [{ role: 'user', text: '数组块原文不打码' }],
    });
});

test('Anthropic system + messages and Gemini contents preserve exact unredacted text', () => {
    const ant = JSON.stringify({
        system: [{ type: 'text', text: '系统指令原文' }],
        messages: [{ role: 'user', content: [{ type: 'text', text: '用户违规原话A' }] }],
    });
    assert.deepEqual(extractReadableMessages(ant), {
        readable: true,
        messages: [
            { role: 'system', text: '系统指令原文' },
            { role: 'user', text: '用户违规原话A' },
        ],
    });
    assert.equal(samplePreviewText(ant), '用户违规原话A');

    const gem = JSON.stringify({
        contents: [{ role: 'user', parts: [{ text: 'Gemini 原话不脱敏' }] }],
    });
    assert.deepEqual(extractReadableMessages(gem), {
        readable: true,
        messages: [{ role: 'user', text: 'Gemini 原话不脱敏' }],
    });
    assert.equal(samplePreviewText(gem), 'Gemini 原话不脱敏');
});

test('plain prompt and non-JSON text fall back cleanly without masking', () => {
    const promptRaw = JSON.stringify({ prompt: '原始 prompt 文本' });
    assert.equal(samplePreviewText(promptRaw), '原始 prompt 文本');

    const plain = 'not-json 原始文本原样返回';
    const out = extractReadableMessages(plain);
    assert.equal(out.readable, false);
    assert.deepEqual(out.messages, []);
    assert.equal(samplePreviewText(plain), plain);
});
test('原文预览只取开头，抽屉仍能解析完整原文', () => {
    const body = '梅'.repeat(100) + '尾字';
    const raw = JSON.stringify({ prompt: body });
    assert.equal(samplePreviewText(raw), '梅'.repeat(96) + '…');
    assert.equal(extractReadableMessages(raw).messages[0].text, body);
});
