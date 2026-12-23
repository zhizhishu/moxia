// Run from web/: node --test tests/moxia-settings-contract.test.cjs
// 设置面（设置页 + API 契约）的 Moxia 迁移：
//   - 哨兵值 __MOXIA_SECRET_KEPT__ 新、__OCTOPUS_SECRET_KEPT__ 旧，两边都认；真实 Key 原样
//   - upstream_error_body_mode 支持 unified 及三个旧档，空串 / 未知值回到 unified
//   - 三种语言都有 upstream error 文案
/* eslint-disable @typescript-eslint/no-require-imports -- CommonJS test harness, same as the other tests/*.test.cjs */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const settingApi = load('src/api/endpoints/setting.ts', {
    react: { useEffect: () => {} },
    '@tanstack/react-query': {},
    '../client': { apiClient: {}, API_BASE_URL: '.' },
    '@/lib/logger': { logger: {} },
    '@/components/common/Toast': { toast: {} },
    './user': { useAuthStore: {} },
});

test('secret sentinel: new value is authoritative, the old one is still recognised, real keys are not', () => {
    assert.equal(settingApi.SECRET_MASK, '__MOXIA_SECRET_KEPT__');
    assert.equal(settingApi.LEGACY_SECRET_MASK, '__OCTOPUS_SECRET_KEPT__');
    assert.equal(settingApi.isSecretKept('__MOXIA_SECRET_KEPT__'), true);
    assert.equal(settingApi.isSecretKept('__OCTOPUS_SECRET_KEPT__'), true, 'stale payload from an old server still means "kept"');
    assert.equal(settingApi.isSecretKept('  __OCTOPUS_SECRET_KEPT__  '), true);
    for (const value of ['', null, undefined, 'sk-moxia-real-key', '__MOXIA_SECRET_KEPT']) {
        assert.equal(settingApi.isSecretKept(value), false, `${String(value)} is a real value, not a sentinel`);
    }
});

test('upstream error body mode: unified and all three legacy values round-trip, anything else falls back to unified', () => {
    const mode = load('src/lib/upstream-error-mode.ts');
    const modes = ['unified', 'redacted_upstream', 'custom_message', 'moxia_standard'];
    assert.deepEqual([...mode.UPSTREAM_ERROR_BODY_MODES], modes);
    assert.equal(mode.DEFAULT_UPSTREAM_ERROR_BODY_MODE, 'unified');
    // 读侧：白名单内原样（两侧空白忽略），白名单外落到默认档。
    for (const value of modes) {
        assert.equal(mode.normalizeUpstreamErrorBodyMode(value), value);
        assert.equal(mode.normalizeUpstreamErrorBodyMode(` ${value} `), value);
    }
    for (const junk of ['', null, undefined, 'standard', 'MOXIA_STANDARD']) {
        assert.equal(mode.normalizeUpstreamErrorBodyMode(junk), 'unified', String(junk));
    }
});

// ---- system settings sync (defaults / normalisation) ---------------------------

function loadSystemSettings() {
    return load('src/components/modules/setting/system/settings.ts', {
        '@/api/endpoints/setting': { SettingKey: settingApi.SettingKey },
        '@/lib/upstream-error-mode': load('src/lib/upstream-error-mode.ts'),
        react: { useRef: (value) => ({ current: value }), useEffect: (fn) => fn() },
    });
}

const { useSystemState } = load('src/components/modules/setting/system/useSystemState.ts', {
    react: { useRef: value => ({ current: value }), useState: value => [value, () => {}] },
    './useNetworkSettings': { useNetworkSettings: () => ({}) },
});

function makeState() {
    const calls = { upstreamMode: [], smtpFromName: [] };
    const base = {
        ...useSystemState(),
        setUpstreamErrorBodyMode: (value) => calls.upstreamMode.push(value),
        initialEmailSMTPFromName: { current: 'Moxia' },
        setEmailSMTPFromName: (value) => calls.smtpFromName.push(value),
    };
    const state = new Proxy(base, {
        get(target, key) {
            if (key in target) return target[key];
            if (typeof key !== 'string') return undefined;
            if (key.startsWith('initial')) return { current: undefined };
            return () => {};
        },
    });
    return { state, calls };
}

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

test('upstream error mode row: starts unified, retains explicit modes, and normalizes unknown rows to unified', async () => {
    const { useSystemSettingsSync } = loadSystemSettings();
    // text() 只在「归一后的值和当前显示值不同」时才写回，所以默认档本身不会再触发一次 set。
    for (const [stored, expectedMode, writes] of [
        [undefined, 'unified', []],
        ['unified', 'unified', []],
        ['redacted_upstream', 'redacted_upstream', ['redacted_upstream']],
        ['custom_message', 'custom_message', ['custom_message']],
        ['moxia_standard', 'moxia_standard', ['moxia_standard']],
        ['', 'unified', []],
        ['unknown', 'unified', []],
    ]) {
        const { state, calls } = makeState();
        assert.equal(state.upstreamErrorBodyMode, 'unified');
        assert.equal(state.initialUpstreamErrorBodyMode.current, 'unified');
        useSystemSettingsSync(stored === undefined ? [] : [{ key: 'upstream_error_body_mode', value: stored }], state);
        await flush();
        assert.deepEqual(calls.upstreamMode, writes, JSON.stringify(stored));
        assert.equal(state.initialUpstreamErrorBodyMode.current, expectedMode);
    }
    // 旧档已载入后再收到未知值，必须真正更新选择器，不是忽略该行。
    const { state, calls } = makeState();
    for (const value of ['redacted_upstream', 'unknown']) {
        useSystemSettingsSync([{ key: 'upstream_error_body_mode', value }], state);
        await flush();
    }
    assert.deepEqual(calls.upstreamMode, ['redacted_upstream', 'unified']);
    assert.equal(state.initialUpstreamErrorBodyMode.current, 'unified');
});

test('SMTP sender name default is Moxia, not the old brand', async () => {
    const { useSystemSettingsSync } = loadSystemSettings();
    // 模拟升级前页面的旧默认值：空行会被归一到 Moxia（后端 seed 也是 Moxia）。
    const { state, calls } = makeState();
    state.initialEmailSMTPFromName = { current: 'Octopus' };
    useSystemSettingsSync([{ key: 'email_smtp_from_name', value: '' }], state);
    await flush();
    assert.deepEqual(calls.smtpFromName, ['Moxia']);
    assert.equal(state.initialEmailSMTPFromName.current, 'Moxia');

    // 已经是 Moxia 时不重复写，避免无意义的联邦写回。
    const second = makeState();
    useSystemSettingsSync([{ key: 'email_smtp_from_name', value: '' }], second.state);
    await flush();
    assert.deepEqual(second.calls.smtpFromName, []);
});

test('locales: upstream error wording exists in all three languages, retired compat copy is gone', () => {
    for (const lang of ['zh_hans', 'zh_hant', 'en']) {
        const data = JSON.parse(readFileSync(path.join(__dirname, '..', 'public', 'locale', `${lang}.json`), 'utf8'));
        assert.ok(data.setting.upstreamError.title && data.setting.upstreamError.bodyMode, `${lang}: setting.upstreamError`);
        assert.ok(data.setting.upstreamError.standard, `${lang}: upstreamError.standard`);
        // 已退休的兼容文案不能留成孤儿键。
        assert.equal(data.setting.legacyKeyCompat, undefined, `${lang}: retired compat card copy`);
        assert.equal(data.keys.table.legacyKeyBadge, undefined, `${lang}: retired legacy badge`);
        assert.equal(data.keys.table.legacyKeyBadgeTip, undefined, `${lang}: retired legacy badge tip`);
    }
    const en = JSON.parse(readFileSync(path.join(__dirname, '..', 'public', 'locale', 'en.json'), 'utf8'));
    assert.equal(en.setting.upstreamError.standard, 'Moxia standard');
});
