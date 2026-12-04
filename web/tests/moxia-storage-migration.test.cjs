// Run from web/: node --test tests/moxia-storage-migration.test.cjs
// 浏览器存储改名：octopus-settings / octopus.log.* / octopus.audit.* → moxia.*
//   - 清单是精确白名单（没有前缀扫描、没有 auth-storage）
//   - 目标优先；坏 JSON / 读失败 / 配额失败 / 删不掉 都不丢旧值
//   - persist 适配器：旧值能读到、坏目标不复活旧值、写成功才清旧键
//   - SSR（没有 window）不崩
/* eslint-disable @typescript-eslint/no-require-imports -- CommonJS test harness, same as the other tests/*.test.cjs */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const m = load('src/lib/storage-migration.ts');

function fakeStorage(initial = {}, hooks = {}) {
    const map = new Map(Object.entries(initial));
    return {
        map,
        getItem(key) {
            if (hooks.getThrows?.(key)) throw new Error('get failed');
            return map.has(key) ? map.get(key) : null;
        },
        setItem(key, value) {
            if (hooks.setThrows?.(key, value)) throw new Error('QuotaExceededError');
            map.set(key, value);
        },
        removeItem(key) {
            if (hooks.removeThrows?.(key)) throw new Error('remove failed');
            map.delete(key);
        },
    };
}

const SETTINGS = JSON.stringify({ state: { locale: 'zh_hant' }, version: 0 });
const OTHER_SETTINGS = JSON.stringify({ state: { locale: 'en' }, version: 0 });

test('inventory: exact known keys only, no prefix delete, no auth-storage', () => {
    assert.equal(m.SETTING_STORAGE_NAME, 'moxia-settings');
    assert.equal(m.LEGACY_SETTING_STORAGE_NAME, 'octopus-settings');
    assert.deepEqual(
        m.STORAGE_KEY_PAIRS.map((pair) => [pair.area, pair.legacy, pair.current]),
        [
            ['local', 'octopus-settings', 'moxia-settings'],
            ['local', 'octopus.log.autoRefresh', 'moxia.log.autoRefresh'],
            ['local', 'octopus.log.liveActivityCollapsed', 'moxia.log.liveActivityCollapsed'],
            ['session', 'octopus.audit.openJob', 'moxia.audit.openJob'],
            ['session', 'octopus.audit.openResult', 'moxia.audit.openResult'],
        ],
    );
    const serialized = JSON.stringify(m.STORAGE_KEY_PAIRS);
    assert.ok(!serialized.includes('auth-storage'), 'auth store must stay unbranded and untouched');
    // 清单里的旧键只有两种形状：octopus-settings 或 octopus.<scope>.<name>，没有通配/前缀项。
    for (const pair of m.STORAGE_KEY_PAIRS) {
        assert.ok(pair.legacy === 'octopus-settings' || /^octopus\.[a-zA-Z]+\.[a-zA-Z]+$/.test(pair.legacy), pair.legacy);
        assert.ok(pair.current.startsWith('moxia'), pair.current);
    }
});

test('destination wins: an existing destination value is never overwritten and the legacy key is kept', () => {
    const local = fakeStorage({ 'moxia-settings': OTHER_SETTINGS, 'octopus-settings': SETTINGS });
    const results = m.migrateKnownStorage({ local });
    const settings = results.find((r) => r.current === 'moxia-settings');
    assert.equal(settings.outcome, 'destination-set');
    assert.equal(local.map.get('moxia-settings'), OTHER_SETTINGS, 'destination value untouched');
    assert.equal(local.map.get('octopus-settings'), SETTINGS, 'legacy kept (nothing was copied)');
});

test('copy then remove: only a successful copy with identical readback deletes the legacy key', () => {
    const local = fakeStorage({ 'octopus-settings': SETTINGS });
    const first = m.migrateKnownStorage({ local });
    assert.equal(first.find((r) => r.current === 'moxia-settings').outcome, 'migrated');
    assert.equal(local.map.get('moxia-settings'), SETTINGS);
    assert.ok(!local.map.has('octopus-settings'), 'legacy removed after verified copy');

    // 幂等：再跑一次什么都不变，也不会重新生成旧键。
    const second = m.migrateKnownStorage({ local });
    assert.equal(second.find((r) => r.current === 'moxia-settings').outcome, 'destination-set');
    assert.equal(local.map.get('moxia-settings'), SETTINGS);
});

test('malformed JSON and unknown state shape stay on the legacy key (never copied, never deleted)', () => {
    for (const bad of ['{not json', '{"locale":"en"}', '{"state":[]}', '{"state":null}', '{"state":null,"version":0}', 'null', '[]']) {
        const local = fakeStorage({ 'octopus-settings': bad });
        const results = m.migrateKnownStorage({ local });
        assert.equal(results.find((r) => r.current === 'moxia-settings').outcome, 'invalid-legacy', bad);
        assert.ok(!local.map.has('moxia-settings'), `${bad}: nothing copied`);
        assert.equal(local.map.get('octopus-settings'), bad, `${bad}: legacy preserved`);
    }
});

test('a throwing destination read aborts the copy instead of overwriting or deleting', () => {
    const local = fakeStorage({ 'moxia-settings': OTHER_SETTINGS, 'octopus-settings': SETTINGS }, {
        getThrows: (key) => key === 'moxia-settings',
    });
    const results = m.migrateKnownStorage({ local });
    assert.equal(results.find((r) => r.current === 'moxia-settings').outcome, 'unavailable');
    assert.equal(local.map.get('moxia-settings'), OTHER_SETTINGS);
    assert.equal(local.map.get('octopus-settings'), SETTINGS, 'legacy is never removed on an unknown destination state');
});

test('quota / read-only storage keeps the legacy value and reports copy-failed', () => {
    const local = fakeStorage({ 'octopus-settings': SETTINGS }, { setThrows: () => true });
    const results = m.migrateKnownStorage({ local });
    assert.equal(results.find((r) => r.current === 'moxia-settings').outcome, 'copy-failed');
    assert.ok(!local.map.has('moxia-settings'));
    assert.equal(local.map.get('octopus-settings'), SETTINGS);
});

test('a failing legacy removal still counts as migrated (destination already verified)', () => {
    const local = fakeStorage({ 'octopus-settings': SETTINGS }, { removeThrows: () => true });
    const results = m.migrateKnownStorage({ local });
    assert.equal(results.find((r) => r.current === 'moxia-settings').outcome, 'migrated');
    assert.equal(local.map.get('moxia-settings'), SETTINGS);
    assert.equal(local.map.get('octopus-settings'), SETTINGS, 'leftover legacy is harmless: destination wins next time');
});

test('scalar keys only move values the old code could have written', () => {
    const cases = [
        ['octopus.log.autoRefresh', 'live', 'moxia.log.autoRefresh'],
        ['octopus.log.autoRefresh', '30s', 'moxia.log.autoRefresh'],
        ['octopus.log.liveActivityCollapsed', '1', 'moxia.log.liveActivityCollapsed'],
        ['octopus.audit.openJob', '42', 'moxia.audit.openJob'],
        ['octopus.audit.openResult', '7', 'moxia.audit.openResult'],
    ];
    for (const [legacy, value, current] of cases) {
        const area = legacy.startsWith('octopus.audit.') ? 'session' : 'local';
        const stores = area === 'local' ? { local: fakeStorage({ [legacy]: value }) } : { session: fakeStorage({ [legacy]: value }) };
        const storage = area === 'local' ? stores.local : stores.session;
        const results = m.migrateKnownStorage(stores);
        assert.equal(results.find((r) => r.current === current).outcome, 'migrated', `${legacy}=${value}`);
        assert.equal(storage.map.get(current), value);
        assert.ok(!storage.map.has(legacy));
    }
    for (const [legacy, bad] of [
        ['octopus.log.autoRefresh', '7s'],
        ['octopus.log.liveActivityCollapsed', 'yes'],
        ['octopus.audit.openJob', 'abc'],
        ['octopus.audit.openResult', '0'],
    ]) {
        const area = legacy.startsWith('octopus.audit.') ? 'session' : 'local';
        const storage = fakeStorage({ [legacy]: bad });
        const results = m.migrateKnownStorage(area === 'local' ? { local: storage } : { session: storage });
        assert.equal(results.find((r) => r.legacy === legacy).outcome, 'invalid-legacy', `${legacy}=${bad}`);
        assert.equal(storage.map.get(legacy), bad, 'unrecognized values are left exactly where they are');
    }
});

test('nothing outside the list is read or deleted (no prefix sweep, auth-storage untouched)', () => {
    const local = fakeStorage({
        'octopus-settings': SETTINGS,
        'octopus.log.autoRefresh': 'live',
        'octopus.somethingElse': 'keep-me',
        'octopus.log.unknownKey': 'keep-me-too',
        'auth-storage': '{"token":"raw-key"}',
        'moxia.audit.legacyOther': 'keep-me-three',
    });
    const session = fakeStorage({ 'octopus.audit.openJob': '5', 'octopus.audit.extra': 'keep' });
    m.migrateKnownStorage({ local, session });
    assert.equal(local.map.get('octopus.somethingElse'), 'keep-me');
    assert.equal(local.map.get('octopus.log.unknownKey'), 'keep-me-too');
    assert.equal(local.map.get('auth-storage'), '{"token":"raw-key"}', 'auth store value preserved verbatim');
    assert.equal(local.map.get('moxia.audit.legacyOther'), 'keep-me-three');
    assert.equal(session.map.get('octopus.audit.extra'), 'keep');
});

test('SSR: no window → no throw, no results, defaults stay', () => {
    assert.equal(typeof global.window, 'undefined');
    assert.deepEqual(m.bootstrapStorageMigration(), []);
    assert.ok(m.migrateKnownStorage().every((r) => r.outcome === 'unavailable'));
    assert.equal(m.readMigratedValue('local', 'moxia.log.autoRefresh', 'octopus.log.autoRefresh'), null);
    assert.equal(m.writeMigratedValue('local', 'moxia.log.autoRefresh', 'octopus.log.autoRefresh', 'live'), false);
    assert.doesNotThrow(() => m.removeMigratedValue('session', 'moxia.audit.openJob', 'octopus.audit.openJob'));
    const storage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings');
    assert.equal(storage.getItem('moxia-settings'), null);
    assert.doesNotThrow(() => storage.setItem('moxia-settings', { state: { locale: 'en' } }));
    assert.doesNotThrow(() => storage.removeItem('moxia-settings'));
});

test('read/write helpers: destination first, legacy fallback migrates, destination read failure does not disguise legacy as current', () => {
    const local = fakeStorage({ 'octopus.log.autoRefresh': '30s' });
    assert.equal(m.readMigratedValue('local', 'moxia.log.autoRefresh', 'octopus.log.autoRefresh', local), '30s');
    assert.equal(local.map.get('moxia.log.autoRefresh'), '30s');
    assert.ok(!local.map.has('octopus.log.autoRefresh'));

    assert.equal(m.readMigratedValue('local', 'moxia.log.autoRefresh', 'octopus.log.autoRefresh', local), '30s');
    assert.equal(m.writeMigratedValue('local', 'moxia.log.autoRefresh', 'octopus.log.autoRefresh', 'off', local), true);
    assert.equal(local.map.get('moxia.log.autoRefresh'), 'off');

    const broken = fakeStorage({ 'moxia.log.autoRefresh': 'live', 'octopus.log.autoRefresh': 'off' }, {
        getThrows: (key) => key === 'moxia.log.autoRefresh',
    });
    assert.equal(m.readMigratedValue('local', 'moxia.log.autoRefresh', 'octopus.log.autoRefresh', broken), null);
    assert.equal(broken.map.get('octopus.log.autoRefresh'), 'off');
});

test('persist adapter: legacy value is hydrated (order independent) and cleared only after a successful write', () => {
    const local = fakeStorage({ 'octopus-settings': SETTINGS });
    const storage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings', local);
    const value = storage.getItem('moxia-settings');
    assert.deepEqual(value.state, { locale: 'zh_hant' });
    assert.equal(local.map.get('moxia-settings'), SETTINGS);
    assert.ok(!local.map.has('octopus-settings'), 'legacy removed after the verified copy');

    storage.setItem('moxia-settings', { state: { locale: 'en' } });
    assert.deepEqual(JSON.parse(local.map.get('moxia-settings')).state, { locale: 'en' });

    // 写旧键名也落到新键上（persist 只会传 options.name，这里只是防御）。
    storage.setItem('octopus-settings', { state: { locale: 'zh_hans' } });
    assert.deepEqual(JSON.parse(local.map.get('moxia-settings')).state, { locale: 'zh_hans' });
    assert.ok(!local.map.has('octopus-settings'));

    storage.removeItem('moxia-settings');
    assert.ok(!local.map.has('moxia-settings'));
    assert.ok(!local.map.has('octopus-settings'));
});

test('persist adapter: malformed destination is authoritative — legacy is not resurrected', () => {
    const local = fakeStorage({ 'moxia-settings': '{broken', 'octopus-settings': SETTINGS });
    const storage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings', local);
    assert.equal(storage.getItem('moxia-settings'), null, 'bad destination falls back to defaults, not to legacy');
    assert.equal(local.map.get('octopus-settings'), SETTINGS, 'legacy left untouched');

    // 目标缺 state 形状同样算「已设置但无效」。
    local.map.set('moxia-settings', '{"version":0}');
    assert.equal(storage.getItem('moxia-settings'), null);
    for (const bad of ['{"state":null}', '{"state":[]}', '{"state":null,"version":0}']) {
        local.map.set('moxia-settings', bad);
        assert.equal(storage.getItem('moxia-settings'), null, `current ${bad} must not resurrect legacy`);
        assert.equal(local.map.get('octopus-settings'), SETTINGS, `current ${bad}: legacy untouched`);
    }
});

test('persist adapter: an invalid legacy shape is neither migrated nor used as a fallback', () => {
    for (const badLegacy of ['{"state":null}', '{"state":[]}', '{"state":null,"version":0}', '{"locale":"en"}', '{broken']) {
        const local = fakeStorage({ 'octopus-settings': badLegacy });
        const storage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings', local);
        assert.equal(storage.getItem('moxia-settings'), null, `${badLegacy}: defaults, not invalid data`);
        assert.equal(local.map.get('octopus-settings'), badLegacy, `${badLegacy}: legacy kept as-is`);
        assert.ok(!local.map.has('moxia-settings'), `${badLegacy}: nothing copied`);
    }
});

test('one shared settings-shape validator: genuine state object passes, null/array/missing state fail', () => {
    assert.equal(m.isValidPersistedState('{"state":{"locale":"en"}}'), true);
    assert.equal(m.isValidPersistedState('{"state":{"locale":"en"},"version":0}'), true);
    for (const bad of ['{"state":null}', '{"state":[]}', '{"state":"en"}', '{"state":0}', '{"version":0}', '{}', 'null', '[]', 'oops']) {
        assert.equal(m.isValidPersistedState(bad), false, bad);
        assert.equal(m.parsePersistedSettingsValue(bad), null, bad);
    }
    assert.deepEqual(m.parsePersistedSettingsValue('{"state":{"locale":"en"}}').state, { locale: 'en' });
});

test('persist adapter: destination wins when both exist; read failure and quota failure never delete legacy', () => {
    const both = fakeStorage({ 'moxia-settings': OTHER_SETTINGS, 'octopus-settings': SETTINGS });
    const storage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings', both);
    assert.deepEqual(storage.getItem('moxia-settings').state, { locale: 'en' });
    assert.equal(both.map.get('octopus-settings'), SETTINGS);

    const throwing = fakeStorage({ 'octopus-settings': SETTINGS }, { getThrows: (key) => key === 'moxia-settings' });
    const throwingStorage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings', throwing);
    assert.equal(throwingStorage.getItem('moxia-settings'), null);
    assert.equal(throwing.map.get('octopus-settings'), SETTINGS);

    const quota = fakeStorage({ 'octopus-settings': SETTINGS }, { setThrows: () => true });
    const quotaStorage = m.createLegacyAwarePersistStorage('moxia-settings', 'octopus-settings', quota);
    assert.doesNotThrow(() => quotaStorage.setItem('moxia-settings', { state: { locale: 'en' } }));
    assert.equal(quota.map.get('octopus-settings'), SETTINGS, 'failed write keeps the legacy value');
    assert.ok(!quota.map.has('moxia-settings'));
});

test('bootstrap runs once per page and is a no-op on SSR', () => {
    const local = fakeStorage({ 'octopus-settings': SETTINGS, 'octopus.log.autoRefresh': 'live' });
    global.window = { localStorage: local, sessionStorage: fakeStorage() };
    try {
        const first = m.bootstrapStorageMigration();
        assert.ok(first.length > 0, 'browser bootstrap migrates the known keys');
        assert.equal(local.map.get('moxia-settings'), SETTINGS);
        const second = m.bootstrapStorageMigration();
        assert.deepEqual(second, [], 'second call is a no-op (idempotent)');
    } finally {
        delete global.window;
    }
});
