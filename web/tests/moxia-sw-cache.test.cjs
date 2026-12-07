// Run from web/: node --test tests/moxia-sw-cache.test.cjs
// Service Worker 退役面（纯 moxia-*）：sw.js 是长期 tombstone（不 precache / 不装 fetch，
// 激活即清自己的缓存并注销）；只碰自己的缓存（字体、别的应用、其它 SW 注册都不动）；
// 清缓存 / claim / 注销三步互不拖累；设置页强刷直走 CacheStorage，不碰 localStorage。
/* eslint-disable @typescript-eslint/no-require-imports -- CommonJS test harness, same as the other tests/*.test.cjs */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { load } = require('./load-typescript.cjs');

const swLib = load('src/lib/sw.ts');
const SW_SOURCE = readFileSync(path.join(__dirname, '..', 'public', 'sw.js'), 'utf8');

// ---- lib/sw.ts helpers ---------------------------------------------------------

test('cache ownership: only our exact moxia cache names are ours; similar-looking unrelated caches are not', () => {
    assert.equal(swLib.MOXIA_CACHE_PREFIX, 'moxia-');
    assert.equal(swLib.MOXIA_STATIC_CACHE_NAME, 'moxia-static-v1');
    assert.equal(swLib.MOXIA_APP_CACHE_NAME, 'moxia-app-v1');
    assert.equal(swLib.MOXIA_FONT_CACHE_NAME, 'moxia-font');
    for (const name of ['moxia-static-v1', 'moxia-app-v1', 'moxia-static-v0', 'moxia-font']) {
        assert.ok(swLib.isOwnedCacheName(name), `${name} is ours`);
    }
    // 同前缀但名字不对的缓存可能属于同源另一个应用；旧品牌缓存也已经不归本 worker 管。
    for (const name of ['workbox-precache-v2', 'some-other-app-v1', 'next-image-optimizer', 'moxia-other', 'moxia-static', 'moxia-static-vX', 'moxia-pages-v1', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font', 'octopus-other', 'octopus-assets-v1']) {
        assert.ok(!swLib.isOwnedCacheName(name), `${name} is not ours`);
    }
    assert.ok(swLib.isFontCacheName('moxia-font'));
    assert.ok(!swLib.isFontCacheName('moxia-static-v1'));
    assert.ok(!swLib.isFontCacheName('octopus-font'), '旧字体缓存不再特殊对待');
});

test('removed generations stay removed: no old-brand helpers, no activation-era version list', () => {
    for (const key of ['LEGACY_CACHE_PREFIX', 'LEGACY_FONT_CACHE_NAME', 'RETAINED_LEGACY_CACHE_NAMES', 'isLegacyOwnedCacheName', 'isRetainedCacheName', 'isMoxiaCacheName', 'CURRENT_CACHE_NAMES', 'isCurrentCacheName', 'cachesToDeleteOnActivate']) {
        assert.equal(key in swLib, false, `${key} is removed`);
    }
    assert.doesNotMatch(SW_SOURCE, /octopus|LEGACY|CURRENT_CACHE_NAMES|isCurrentCacheName|cachesToDeleteOnActivate/i);
});

test('explicit cache clear drops owned app/static caches and keeps the font cache', () => {
    const names = ['moxia-static-v0', 'moxia-static-v1', 'moxia-app-v1', 'moxia-font', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font', 'unrelated-cache', 'moxia-other', 'octopus-other'];
    assert.deepEqual(swLib.cachesToDeleteOnClear(names), ['moxia-static-v0', 'moxia-static-v1', 'moxia-app-v1']);
});

test('unregister narrows to the exact /sw.js + / registration, not every same-origin registration', () => {
    assert.equal(swLib.ownedServiceWorkerScriptUrl('https://app.example'), 'https://app.example/sw.js');
    assert.equal(swLib.ownedServiceWorkerScopeUrl('https://app.example'), 'https://app.example/');
    const ours = { scope: 'https://app.example/', active: { scriptURL: 'https://app.example/sw.js' } };
    assert.equal(swLib.isOwnedServiceWorkerRegistration(ours, 'https://app.example'), true);
    // 同源别的应用：不同脚本、不同 scope 都不算我们。
    assert.equal(swLib.isOwnedServiceWorkerRegistration({ scope: 'https://app.example/other/', active: { scriptURL: 'https://app.example/other/sw.js' } }, 'https://app.example'), false);
    assert.equal(swLib.isOwnedServiceWorkerRegistration({ scope: 'https://app.example/', active: { scriptURL: 'https://app.example/other/sw.js' } }, 'https://app.example'), false, 'same-origin /other/sw.js is not ours');
    assert.equal(swLib.isOwnedServiceWorkerRegistration({ scope: 'https://app.example/sub/', active: { scriptURL: 'https://app.example/sw.js' } }, 'https://app.example'), false, 'wrong scope');
    assert.equal(swLib.isOwnedServiceWorkerRegistration({ scope: 'https://app.example/', active: { scriptURL: 'https://cdn.example/sw.js' } }, 'https://app.example'), false);
    assert.equal(swLib.isOwnedServiceWorkerRegistration({ scope: 'https://app.example/' }, 'https://app.example'), false, 'no worker at all');
    const registrations = [
        { scope: 'https://app.example/', active: { scriptURL: 'https://app.example/sw.js' } },
        { scope: 'https://app.example/other/', active: { scriptURL: 'https://app.example/other/sw.js' } },
        { scope: 'https://app.example/', waiting: { scriptURL: 'https://app.example/other/sw.js' } },
    ];
    const owned = swLib.ownedServiceWorkerRegistrations(registrations, 'https://app.example');
    assert.deepEqual(owned.map((r) => r.active?.scriptURL ?? r.waiting?.scriptURL), ['https://app.example/sw.js']);
});

// ---- lib/sw.ts: 主线程直清（不依赖活的 SW） ------------------------------------

const INFO_SOURCE = readFileSync(path.join(__dirname, '..', 'src', 'components', 'modules', 'setting', 'Info.tsx'), 'utf8');

async function withGlobalCaches(value, fn, { getter = false } = {}) {
    const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'caches');
    Object.defineProperty(globalThis, 'caches', getter ? { configurable: true, get() { throw new Error('denied'); } } : { configurable: true, writable: true, value });
    try {
        await fn();
    } finally {
        if (descriptor) Object.defineProperty(globalThis, 'caches', descriptor);
        else delete globalThis.caches;
    }
}

function fakeCacheStorage({ names = [], onDelete } = {}) {
    const deleted = [];
    return {
        deleted,
        async keys() { return names; },
        async delete(name) {
            deleted.push(name);
            if (onDelete) return onDelete(name);
            return true;
        },
    };
}

test('clearOwnedAppCaches: absent CacheStorage, throwing getter and throwing keys() never reject', async () => {
    await withGlobalCaches(undefined, () => assert.doesNotReject(() => swLib.clearOwnedAppCaches()));
    await withGlobalCaches(undefined, () => assert.doesNotReject(() => swLib.clearOwnedAppCaches()), { getter: true });
    const denied = { async keys() { throw new Error('denied'); } };
    await withGlobalCaches(denied, () => assert.doesNotReject(() => swLib.clearOwnedAppCaches()));
});

test('clearOwnedAppCaches: every owned version goes, font/foreign stay, one failing delete does not stop the rest', async () => {
    const storage = fakeCacheStorage({ names: ['moxia-static-v1', 'moxia-app-v1', 'moxia-static-v0', 'moxia-font', 'moxia-other', 'octopus-static-v1'], onDelete: (name) => {
        if (name === 'moxia-app-v1') throw new Error('delete failed');
        return true;
    } });
    await withGlobalCaches(storage, () => swLib.clearOwnedAppCaches());
    assert.deepEqual(storage.deleted.sort(), ['moxia-app-v1', 'moxia-static-v0', 'moxia-static-v1']);
});

test('settings cache clear is direct CacheStorage: no controller postMessage, no localStorage', () => {
    assert.match(INFO_SOURCE, /await clearOwnedAppCaches\(\)/);
    assert.doesNotMatch(INFO_SOURCE, /postMessage\(/);
    assert.doesNotMatch(INFO_SOURCE, /localStorage/);
    assert.doesNotMatch(INFO_SOURCE, /caches\.keys\(\)/);
});

// ---- public/sw.js tombstone in a stub worker scope -----------------------------

function makeCaches(initial = {}) {
    const stores = new Map();
    for (const [name, entries] of Object.entries(initial)) stores.set(name, { map: new Map(Object.entries(entries)) });
    return {
        stores,
        opened: [],
        deleted: [],
        async open(name) {
            this.opened.push(name);
            if (!stores.has(name)) stores.set(name, { map: new Map() });
            return stores.get(name);
        },
        async keys() { return [...stores.keys()]; },
        async delete(name) {
            this.deleted.push(name);
            return stores.delete(name);
        },
    };
}

function loadWorker(cachesImpl, { clients = [], registration } = {}) {
    const listeners = {};
    const calls = { skipWaiting: 0, claim: 0, unregister: 0 };
    const self = {
        addEventListener(type, fn) { listeners[type] = fn; },
        async skipWaiting() { calls.skipWaiting += 1; },
        clients: {
            async claim() { calls.claim += 1; },
            async matchAll() { return clients; },
        },
        registration: registration ?? { async unregister() { calls.unregister += 1; } },
    };
    const context = { self, caches: cachesImpl, calls, console };
    vm.runInNewContext(SW_SOURCE, context, { filename: 'sw.js' });
    context.listeners = listeners;
    return context;
}

async function run(listener, event = {}) {
    let pending;
    let waited = 0;
    listener({ ...event, waitUntil(promise) { waited += 1; pending = promise; } });
    assert.equal(waited, 1, 'handler must use event.waitUntil exactly once');
    await pending;
}

test('the shipped worker is a tombstone: install/activate/message only, no precache, no fetch', async () => {
    const context = loadWorker(makeCaches());
    assert.deepEqual(Object.keys(context.listeners).sort(), ['activate', 'install', 'message']);
    assert.doesNotMatch(SW_SOURCE, /addEventListener\('fetch'/);
    assert.doesNotMatch(SW_SOURCE, /addAll|PRECACHE_URLS|cacheFirst|networkFirst|staleWhileRevalidate/);
    assert.match(SW_SOURCE, /\/\^moxia-\(\?:static\|app\)-v\\d\+\$\//);
    assert.match(SW_SOURCE, /'moxia-font'/);
    // install：waitUntil(skipWaiting)，一个缓存都不开。
    await run(context.listeners.install);
    assert.equal(context.calls.skipWaiting, 1);
    assert.deepEqual(context.caches.opened, [], '不再 precache');
});

test('activate: every own app/static cache goes, font/foreign stay, claim + unregister run', async () => {
    const cachesImpl = makeCaches({
        'moxia-static-v1': {},
        'moxia-app-v1': {},
        'moxia-static-v0': {},
        'moxia-font': {},
        'moxia-other': {},
        'octopus-static-v1': { 'https://app.example/_next/static/chunks/old.js': { body: 'old-chunk' } },
        'octopus-font': { 'https://app.example/fonts/a.woff2': { body: 'font-a' } },
        'other-app-v1': {},
        'workbox-precache-abc': {},
    });
    const context = loadWorker(cachesImpl);
    await run(context.listeners.activate);
    assert.deepEqual([...cachesImpl.stores.keys()].sort(), ['moxia-font', 'moxia-other', 'octopus-font', 'octopus-static-v1', 'other-app-v1', 'workbox-precache-abc'].sort());
    assert.equal(cachesImpl.stores.get('octopus-font').map.get('https://app.example/fonts/a.woff2').body, 'font-a', '不归本 worker 的缓存连内容都不动');
    assert.equal(context.calls.claim, 1);
    assert.equal(context.calls.unregister, 1);
});

test('activate: cache-step failures are isolated (keys() throws, one delete throws)', async () => {
    const noKeys = loadWorker(makeCaches());
    noKeys.caches.keys = async () => { throw new Error('cache storage unavailable'); };
    await assert.doesNotReject(() => run(noKeys.listeners.activate));
    assert.equal(noKeys.calls.claim, 1, '清缓存失败也要 claim');
    assert.equal(noKeys.calls.unregister, 1, '清缓存失败也要注销');

    const cachesImpl = makeCaches({ 'moxia-static-v1': {}, 'moxia-app-v1': {} });
    cachesImpl.delete = async (name) => {
        cachesImpl.deleted.push(name);
        if (name === 'moxia-static-v1') throw new Error('delete failed');
        return cachesImpl.stores.delete(name);
    };
    const context = loadWorker(cachesImpl);
    await assert.doesNotReject(() => run(context.listeners.activate));
    assert.deepEqual([...cachesImpl.deleted].sort(), ['moxia-app-v1', 'moxia-static-v1']);
    assert.equal(cachesImpl.stores.has('moxia-app-v1'), false, '另一份缓存照样删掉');
    assert.equal(context.calls.claim, 1);
    assert.equal(context.calls.unregister, 1);
});

test('activate: failing claim does not stop unregister; failing unregister does not reject', async () => {
    const failingClaim = loadWorker(makeCaches());
    failingClaim.self.clients.claim = async () => { throw new Error('claim failed'); };
    await assert.doesNotReject(() => run(failingClaim.listeners.activate));
    assert.equal(failingClaim.calls.unregister, 1);

    const failingUnregister = loadWorker(makeCaches(), { registration: { async unregister() { throw new Error('unregister failed'); } } });
    await assert.doesNotReject(() => run(failingUnregister.listeners.activate));
    assert.equal(failingUnregister.calls.claim, 1);
});

test('CLEAR_CACHE: only own app/static caches are attempted, a failed delete keeps its cache, CACHE_CLEARED always sent', async () => {
    const clients = [{ posted: [], postMessage(message) { this.posted.push(message); } }];
    const cachesImpl = makeCaches({
        'moxia-static-v1': {},
        'moxia-app-v1': {},
        'moxia-font': {},
        'moxia-other': {},
        'octopus-static-v1': {},
        'other-app-v1': {},
    });
    cachesImpl.delete = async (name) => {
        cachesImpl.deleted.push(name);
        if (name === 'moxia-app-v1') throw new Error('delete failed');
        return cachesImpl.stores.delete(name);
    };
    const context = loadWorker(cachesImpl, { clients });
    await run(context.listeners.message, { data: { type: 'CLEAR_CACHE' } });
    // 只尝试自己的两份；moxia-app-v1 在删除前就抛错，所以它必须还在，moxia-static-v1 已删。
    assert.deepEqual([...cachesImpl.deleted].sort(), ['moxia-app-v1', 'moxia-static-v1']);
    assert.deepEqual([...cachesImpl.stores.keys()].sort(), ['moxia-app-v1', 'moxia-font', 'moxia-other', 'octopus-static-v1', 'other-app-v1'].sort());
    // vm 里 postMessage 的对象是另一个 realm 的，按消息类型比较，不比较原型。
    assert.deepEqual(clients[0].posted.map((message) => message.type), ['CACHE_CLEARED'], '删失败也照样回 CACHE_CLEARED');

    // SKIP_WAITING 同样走 waitUntil（run 里已断言）。
    const skip = loadWorker(makeCaches());
    await run(skip.listeners.message, { data: { type: 'SKIP_WAITING' } });
    assert.equal(skip.calls.skipWaiting, 1);
});

// ---- sw-register: 只 update 自己的注册，不再注册 ---------------------------------

const SW_REGISTER_SOURCE = readFileSync(path.join(__dirname, '..', 'src', 'components', 'sw-register.tsx'), 'utf8');

async function withBrowserGlobals({ origin = 'https://app.example', navigator: navigatorStub = {} } = {}, fn) {
    const savedWindow = Object.getOwnPropertyDescriptor(globalThis, 'window');
    const savedNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
    const savedEnv = process.env.NODE_ENV;
    const define = (key, value) => Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
    define('window', { location: { origin } });
    define('navigator', navigatorStub);
    process.env.NODE_ENV = 'production';
    try {
        await fn();
    } finally {
        if (savedWindow) Object.defineProperty(globalThis, 'window', savedWindow);
        else delete globalThis.window;
        if (savedNavigator) Object.defineProperty(globalThis, 'navigator', savedNavigator);
        else delete globalThis.navigator;
        if (savedEnv === undefined) delete process.env.NODE_ENV;
        else process.env.NODE_ENV = savedEnv;
    }
}

function renderSwRegister() {
    const effects = [];
    const component = load('src/components/sw-register.tsx', {
        react: { useEffect(fn) { effects.push(fn); } },
        '@/lib/sw': swLib,
    });
    const element = component.ServiceWorkerRegister();
    effects.forEach((fn) => fn());
    return element;
}

const tick = () => new Promise((resolve) => setTimeout(resolve, 0));

test('sw-register: never registers; updates only our exact same-origin /sw.js registration', async () => {
    const calls = [];
    const container = {
        async getRegistrations() {
            calls.push('getRegistrations');
            return [
                { scope: 'https://app.example/', active: { scriptURL: 'https://app.example/sw.js' }, async update() { calls.push('owned-update'); } },
                { scope: 'https://app.example/other/', active: { scriptURL: 'https://app.example/other/sw.js' }, async update() { calls.push('foreign-update'); } },
                { scope: 'https://app.example/', active: { scriptURL: 'https://cdn.example/sw.js' }, async update() { calls.push('cross-origin-update'); } },
            ];
        },
        register() { calls.push('register'); },
    };
    let element;
    await withBrowserGlobals({ navigator: { serviceWorker: container } }, async () => {
        element = renderSwRegister();
        await tick();
    });
    assert.equal(element, null);
    assert.deepEqual(calls, ['getRegistrations', 'owned-update'], '只 update 自己那份，且从不 register');
    assert.doesNotMatch(SW_REGISTER_SOURCE, /\.register\(|addEventListener\('controllerchange'|\.reload\(/);
});

test('sw-register: async rejections and synchronous throws never escape the effect', async () => {
    const owned = (update) => ({ scope: 'https://app.example/', active: { scriptURL: 'https://app.example/sw.js' }, update });
    const cases = {
        'getRegistrations rejects': { async getRegistrations() { throw new Error('denied'); } },
        'update rejects': { async getRegistrations() { return [owned(() => Promise.reject(new Error('nope')))]; } },
        'update throws synchronously': { async getRegistrations() { return [owned(() => { throw new Error('nope'); })]; } },
        'getRegistrations throws synchronously': { getRegistrations() { throw new Error('nope'); } },
        'navigator.serviceWorker getter throws': { get serviceWorker() { throw new Error('blocked'); } },
    };
    for (const [label, serviceWorker] of Object.entries(cases)) {
        const navigatorStub = label === 'navigator.serviceWorker getter throws' ? serviceWorker : { serviceWorker };
        await withBrowserGlobals({ navigator: navigatorStub }, async () => {
            assert.doesNotThrow(() => renderSwRegister(), label);
            await tick();
        });
    }
});
