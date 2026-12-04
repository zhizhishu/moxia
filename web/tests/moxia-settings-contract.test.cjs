// Run from web/: node --test tests/moxia-settings-contract.test.cjs
// 设置面（设置页 + API 契约）的 Moxia 迁移：
//   - 哨兵值 __MOXIA_SECRET_KEPT__ 新、__OCTOPUS_SECRET_KEPT__ 旧，两边都认；真实 Key 原样
//   - legacy_octopus_key_compat 默认开，缺行按开、显式 false 才关
//   - upstream_error_body_mode 旧 octopus_standard 读写都归一成 moxia_standard
//   - 兼容卡片只放在「转发与容错」，标签角标跟着 +1；三种语言都有文案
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
    for (const value of ['', null, undefined, 'sk-moxia-real-key', 'sk-octopus-real-key', '__MOXIA_SECRET_KEPT']) {
        assert.equal(settingApi.isSecretKept(value), false, `${String(value)} is a real value, not a sentinel`);
    }
});

test('setting key: legacy key compat is the agreed contract name', () => {
    assert.equal(settingApi.SettingKey.LegacyOctopusKeyCompat, 'legacy_octopus_key_compat');
});

test('upstream error body mode: octopus_standard normalises to moxia_standard on read and write, unknown falls back', () => {
    const mode = load('src/lib/upstream-error-mode.ts');
    assert.deepEqual([...mode.UPSTREAM_ERROR_BODY_MODES], ['redacted_upstream', 'custom_message', 'moxia_standard']);
    // 纯归一函数（对应后端 NormalizeUpstreamErrorBodyMode）：只换旧写法，其它原样。
    assert.equal(mode.normalizeLegacyUpstreamErrorBodyMode('octopus_standard'), 'moxia_standard');
    assert.equal(mode.normalizeLegacyUpstreamErrorBodyMode(' octopus_standard '), 'moxia_standard');
    assert.equal(mode.normalizeLegacyUpstreamErrorBodyMode('moxia_standard'), 'moxia_standard');
    assert.equal(mode.normalizeLegacyUpstreamErrorBodyMode('something_else'), 'something_else');
    assert.equal(mode.normalizeLegacyUpstreamErrorBodyMode(''), '');
    // 读侧（对应后端 upstreamErrorBodyMode switch）：白名单外落到默认档。
    assert.equal(mode.normalizeUpstreamErrorBodyMode('moxia_standard'), 'moxia_standard');
    assert.equal(mode.normalizeUpstreamErrorBodyMode('octopus_standard'), 'moxia_standard');
    assert.equal(mode.normalizeUpstreamErrorBodyMode(' octopus_standard '), 'moxia_standard');
    assert.equal(mode.normalizeUpstreamErrorBodyMode('custom_message'), 'custom_message');
    assert.equal(mode.normalizeUpstreamErrorBodyMode('redacted_upstream'), 'redacted_upstream');
    for (const junk of ['', null, undefined, 'octopus-standard', 'standard', 'MOXIA_STANDARD']) {
        assert.equal(mode.normalizeUpstreamErrorBodyMode(junk), 'redacted_upstream', String(junk));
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

function makeState() {
    const calls = { compat: [], upstreamMode: [], smtpFromName: [] };
    const base = {
        initialLegacyOctopusKeyCompat: { current: true },
        setLegacyOctopusKeyCompat: (value) => calls.compat.push(value),
        initialUpstreamErrorBodyMode: { current: 'redacted_upstream' },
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

test('legacy key compat: missing row keeps the default on, explicit false turns it off', async () => {
    const { useSystemSettingsSync } = loadSystemSettings();
    for (const [settings, expected] of [
        [[], []],
        [[{ key: 'legacy_octopus_key_compat', value: 'true' }], [true]],
        [[{ key: 'legacy_octopus_key_compat', value: 'false' }], [false]],
        // 其它值按「不是明确的 false 就是开」处理，和页面上 switch 缺省一致。
        [[{ key: 'legacy_octopus_key_compat', value: '' }], [true]],
    ]) {
        const { state, calls } = makeState();
        useSystemSettingsSync(settings, state);
        await flush();
        assert.deepEqual(calls.compat, expected, JSON.stringify(settings));
        if (expected.length > 0) assert.equal(state.initialLegacyOctopusKeyCompat.current, expected[0]);
    }
});

test('upstream error mode row: the legacy value is normalised before it reaches the select', async () => {
    const { useSystemSettingsSync } = loadSystemSettings();
    // text() 只在「归一后的值和当前显示值不同」时才写回，所以默认档本身不会再触发一次 set。
    for (const [stored, expected] of [
        ['octopus_standard', ['moxia_standard']],
        ['moxia_standard', ['moxia_standard']],
        ['custom_message', ['custom_message']],
        ['', []],
    ]) {
        const { state, calls } = makeState();
        useSystemSettingsSync([{ key: 'upstream_error_body_mode', value: stored }], state);
        await flush();
        assert.deepEqual(calls.upstreamMode, expected, JSON.stringify(stored));
    }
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

// ---- compat card + placement --------------------------------------------------

const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
const lucide = new Proxy({}, { get: (_, key) => key });

function walk(node, visit) {
    if (Array.isArray(node)) return node.forEach((child) => walk(child, visit));
    if (!node || typeof node !== 'object') return;
    visit(node);
    walk(node.props?.children, visit);
}

test('compat card: dedicated switch, default on, writing true/false through the shared save path', () => {
    const { renderCompatSection } = load('src/components/modules/setting/system/CompatSection.tsx', {
        'lucide-react': lucide,
        '@/components/ui/switch': widgets('Switch'),
        './SectionPrimitives': widgets('SystemCard'),
    });
    const toggles = [];
    const { compatCard } = renderCompatSection({
        t: (key) => key,
        className: '',
        legacyOctopusKeyCompat: true,
        handleLegacyOctopusKeyCompatChange: (value) => toggles.push(value),
    });
    assert.equal(compatCard.props.title, 'legacyKeyCompat.title');
    const switches = [];
    walk(compatCard, (node) => { if (node.type === 'Switch') switches.push(node); });
    assert.equal(switches.length, 1, 'exactly one switch on the compat card');
    assert.equal(switches[0].props.checked, true);
    assert.equal(switches[0].props['aria-label'], 'legacyKeyCompat.enabled');
    switches[0].props.onCheckedChange(false);
    assert.deepEqual(toggles, [false]);
});

test('compat card is wired into the existing system surface and the relay tab badge follows', () => {
    const system = readFileSync(path.join(__dirname, '..', 'src/components/modules/setting/System.tsx'), 'utf8');
    const page = readFileSync(path.join(__dirname, '..', 'src/components/modules/setting/index.tsx'), 'utf8');
    const tabs = load('src/components/modules/setting/tabs.ts');
    assert.match(system, /renderCompatSection/);
    assert.match(system, /case 'compat': return compatCard;/);
    assert.match(page, /<SettingSystem key="compat" section="compat" \/>/);
    assert.equal(tabs.SETTING_TAB_CARD_COUNTS.relay, 7);
    assert.equal(tabs.SETTING_TAB_CARD_COUNTS.system, 3, 'compat lands in relay, not the system tab');
});

test('locales: compat card and legacy-key badge exist in all three languages', () => {
    for (const lang of ['zh_hans', 'zh_hant', 'en']) {
        const data = JSON.parse(readFileSync(path.join(__dirname, '..', 'public', 'locale', `${lang}.json`), 'utf8'));
        const compat = data.setting.legacyKeyCompat;
        assert.ok(compat?.title && compat?.hint && compat?.enabled && compat?.disabledNote, `${lang}: setting.legacyKeyCompat`);
        assert.ok(data.keys.table.legacyKeyBadge && data.keys.table.legacyKeyBadgeTip, `${lang}: keys.table legacy badge`);
        assert.ok(data.setting.upstreamError.standard, `${lang}: upstreamError.standard`);
    }
    const en = JSON.parse(readFileSync(path.join(__dirname, '..', 'public', 'locale', 'en.json'), 'utf8'));
    assert.equal(en.setting.upstreamError.standard, 'Moxia standard');
    assert.match(en.setting.legacyKeyCompat.hint, /sk-octopus-/);
});
