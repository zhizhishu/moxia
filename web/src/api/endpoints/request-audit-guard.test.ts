import { test } from 'node:test';
import assert from 'node:assert/strict';
// @ts-expect-error -- node --test 原生类型剥离要求显式 .ts 扩展名，tsconfig 未开 allowImportingTsExtensions
import { DEFAULT_BLOCK_MESSAGE, DEFAULT_BLOCK_RESPONSE_MODE, MAX_BLOCK_MESSAGE_LENGTH, blockMessageTooLong, effectiveBlockMessage, effectiveBlockResponseMode, normalizeBlockMessage, normalizeBlockResponseMode, parseRequestAuditGuardFields, withRequestAuditGuardFields } from './request-audit-guard.ts';

test('an empty config writes no guard keys: the backend defaults stay in charge', () => {
    const fields = parseRequestAuditGuardFields({ enabled: false, rules: [] });
    assert.deepEqual(fields, {}, '没配就没有这两个键，也没有 passthrough');
    assert.equal(effectiveBlockResponseMode(fields), 'friendly_refusal');
    assert.equal(effectiveBlockMessage(fields), DEFAULT_BLOCK_MESSAGE);

    const core = { enabled: false, rules: [] };
    assert.deepEqual(withRequestAuditGuardFields(core, fields), core, '缺省不该被写成显式值');
    assert.ok(!('block_response_mode' in withRequestAuditGuardFields(core, fields)));
});

test('mode names are trimmed and case-insensitive, and written in canonical form', () => {
    assert.equal(normalizeBlockResponseMode(' HTTP_400 '), 'http_400');
    assert.equal(normalizeBlockResponseMode('friendly_refusal'), 'friendly_refusal');

    const fields = parseRequestAuditGuardFields({ enabled: true, block_response_mode: ' HTTP_400 ' });
    assert.equal(fields.block_response_mode, 'http_400');
    assert.deepEqual(withRequestAuditGuardFields({ enabled: true }, fields), {
        enabled: true, block_response_mode: 'http_400',
    }, '归一后的值才写进设置');
});

test('message is trimmed before it is written; whitespace-only means default', () => {
    assert.equal(normalizeBlockMessage('  该内容不可用  '), '该内容不可用');
    assert.equal(normalizeBlockMessage('   '), undefined);

    const custom = parseRequestAuditGuardFields({ block_message: '  该内容不可用 ' });
    assert.equal(custom.block_message, '该内容不可用');
    assert.deepEqual(withRequestAuditGuardFields({}, custom), { block_message: '该内容不可用' });

    const blank = parseRequestAuditGuardFields({ block_message: ' \t ' });
    assert.deepEqual(withRequestAuditGuardFields({}, blank), {}, '纯空白不写，交给后端默认文案');
});

test('an invalid mode is dropped, never guessed', () => {
    assert.equal(normalizeBlockResponseMode('http_500'), undefined);
    assert.equal(normalizeBlockResponseMode(400), undefined);
    assert.equal(normalizeBlockResponseMode(''), undefined);

    const fields = parseRequestAuditGuardFields({ block_response_mode: 'HTTP_500' });
    assert.deepEqual(fields, {}, '非法值不进 passthrough，也不写成 400/200');
    assert.equal(effectiveBlockResponseMode(fields), DEFAULT_BLOCK_RESPONSE_MODE);
    assert.deepEqual(withRequestAuditGuardFields({}, fields), {});
});

test('unknown top-level keys survive parse -> write round-trip untouched', () => {
    const futureGuard = { enabled: true, threshold: 0.6, categories: ['sexual'] };
    const record = {
        enabled: true,
        channel_id: 12,
        rules: [{ id: 'r1' }],
        future_guard: futureGuard,
        some_future_key: 7,
    };
    const fields = parseRequestAuditGuardFields(record);
    assert.deepEqual(fields.passthrough, { future_guard: futureGuard, some_future_key: 7 });
    assert.ok(!('enabled' in (fields.passthrough ?? {})), '已知键不进 passthrough');

    const written = withRequestAuditGuardFields({ enabled: true, channel_id: 12, rules: [] }, fields);
    assert.deepEqual(written.future_guard, futureGuard);
    assert.equal(written.some_future_key, 7);
    assert.equal(written.channel_id, 12, '已知键照旧由 core 写');
});

test('reply_guard is parsed and serialized as a first-class guard field', () => {
    const fields = parseRequestAuditGuardFields({
        enabled: true,
        reply_guard: {
            enabled: true,
            message: '  已刹停  ',
            standalone: true,
            check_reasoning: true,
            rules: [{ id: ' rg1 ', name: ' 底模防漏 ', enabled: true, keywords: [' DeepSeek ', 'DeepSeek', ''], regexes: [], skip_models: [' prefix-* ', '', 'prefix-*'] }],
        },
    });
    assert.equal(fields.passthrough, undefined, 'reply_guard 是已知键，不进 passthrough');
    assert.equal(fields.reply_guard?.enabled, true);
    assert.equal(fields.reply_guard?.standalone, true);
    assert.equal(fields.reply_guard?.rules.length, 1);

    const written = withRequestAuditGuardFields({ enabled: true }, fields);
    assert.deepEqual(written.reply_guard, {
        enabled: true,
        message: '已刹停',
        standalone: true,
        check_reasoning: true,
        rules: [{ id: 'rg1', name: '底模防漏', enabled: true, keywords: ['DeepSeek'], skip_models: ['prefix-*'] }],
    });
});

test('core wins over passthrough, and known keys are filtered out of it again', () => {
    const written = withRequestAuditGuardFields(
        { enabled: true, scope: 'global' },
        { passthrough: { enabled: false, scope: 'off', future_guard: { enabled: true } } },
    );
    assert.equal(written.enabled, true, 'core 永远盖过 passthrough');
    assert.equal(written.scope, 'global');
    assert.deepEqual(written.future_guard, { enabled: true });
});

test('the 500-rune limit counts code points, and long messages are rejected not truncated', () => {
    assert.equal(MAX_BLOCK_MESSAGE_LENGTH, 500);
    assert.equal(blockMessageTooLong('a'.repeat(500)), false);
    assert.equal(blockMessageTooLong('a'.repeat(501)), true);
    // 码点口径与 Go 的 utf8.RuneCountInString 一致：一个 emoji / 一个汉字都算 1。
    assert.equal(blockMessageTooLong('违'.repeat(500)), false);
    assert.equal(normalizeBlockMessage('违'.repeat(600)), '违'.repeat(600), '超长不截断，交给后端拒收');
});
