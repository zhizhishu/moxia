// Run from web/: node --test tests/moxia-sw-cache.test.cjs
// Service Worker 缓存面（纯 moxia-*）：
//   - 只清理自己的缓存；别的应用的缓存、其它 SW 注册都不动
//   - 品牌改名前的旧缓存已经不归本 worker 管：既不读、也不删
//   - 字体缓存跨版本保留；CLEAR_CACHE 只清应用/静态缓存，客户端仍收到 CACHE_CLEARED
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
        assert.ok(!swLib.isCurrentCacheName(name));
    }
    assert.ok(swLib.isFontCacheName('moxia-font'));
    assert.ok(!swLib.isFontCacheName('moxia-static-v1'));
    assert.ok(!swLib.isFontCacheName('octopus-font'), '旧字体缓存不再特殊对待');
});

test('old brand cache management is gone: no old cache names or helpers are exported', () => {
    for (const key of ['LEGACY_CACHE_PREFIX', 'LEGACY_FONT_CACHE_NAME', 'RETAINED_LEGACY_CACHE_NAMES', 'isLegacyOwnedCacheName', 'isRetainedCacheName', 'isMoxiaCacheName']) {
        assert.equal(key in swLib, false, `${key} is removed`);
    }
    // 源码层面也不能再出现旧品牌名 / 过渡缓存的概念。
    assert.doesNotMatch(SW_SOURCE, /octopus/i);
    assert.doesNotMatch(SW_SOURCE, /LEGACY/);
});

test('activation deletes only owned caches that are not the current version', () => {
    const names = ['moxia-static-v1', 'moxia-app-v1', 'moxia-font', 'moxia-static-v0', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font', 'octopus-static-v0', 'workbox-precache-xyz', 'another-app-cache', 'moxia-other', 'octopus-other'];
    assert.deepEqual(swLib.cachesToDeleteOnActivate(names), ['moxia-static-v0']);
    // 当前版本是显式名单：只有升到新版本号之后，上一份才进清理范围。
    assert.deepEqual([...swLib.CURRENT_CACHE_NAMES], ['moxia-static-v1', 'moxia-app-v1', 'moxia-font']);
});

test('explicit cache clear drops owned app/static caches and keeps the font cache', () => {
    const names = ['moxia-static-v1', 'moxia-app-v1', 'moxia-font', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font', 'unrelated-cache', 'moxia-other', 'octopus-other'];
    assert.deepEqual(swLib.cachesToDeleteOnClear(names), ['moxia-static-v1', 'moxia-app-v1']);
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

// ---- public/sw.js behavior in a stub worker scope ------------------------------

const keyOf = (request) => (typeof request === 'string' ? request : request.url);

function makeCache(entries = {}) {
    const map = new Map(Object.entries(entries));
    return {
        map,
        async match(request) { return map.get(keyOf(request)); },
        async put(request, response) { map.set(keyOf(request), response); },
        async keys() { return [...map.keys()].map((url) => ({ url })); },
        async addAll() {},
    };
}

function makeCaches(initial = {}) {
    const stores = new Map();
    for (const [name, entries] of Object.entries(initial)) stores.set(name, makeCache(entries));
    return {
        stores,
        async has(name) { return stores.has(name); },
        async open(name) {
            if (!stores.has(name)) stores.set(name, makeCache());
            return stores.get(name);
        },
        async keys() { return [...stores.keys()]; },
        async delete(name) { return stores.delete(name); },
    };
}

function loadWorker(cachesImpl, { clients = [], fetchImpl } = {}) {
    const listeners = {};
    const messages = [];
    const self = {
        addEventListener(type, fn) { listeners[type] = fn; },
        async skipWaiting() {},
        clients: {
            async claim() {},
            async matchAll() { return clients; },
        },
    };
    class Response {
        constructor(body, init = {}) {
            this.body = body;
            this.status = init.status ?? 200;
            this.ok = this.status >= 200 && this.status < 400;
        }
        clone() { return this; }
    }
    const context = {
        self,
        caches: cachesImpl,
        location: { origin: 'https://app.example' },
        fetch: fetchImpl ?? (async () => new Response('network', { status: 200 })),
        Response,
        URL,
        console,
        messages,
    };
    vm.runInNewContext(SW_SOURCE, context, { filename: 'sw.js' });
    context.listeners = listeners;
    return context;
}

async function run(listener, event = {}) {
    let pending;
    listener({ ...event, waitUntil(promise) { pending = promise; } });
    await pending;
}

async function activate(context) {
    await run(context.listeners.activate);
}

async function respond(context, request) {
    let response;
    context.listeners.fetch({ request, respondWith(promise) { response = promise; } });
    return response ? await response : undefined;
}

test('activate: unrelated and old-brand caches survive, owned stale ones go, current ones are kept', async () => {
    const cachesImpl = makeCaches({
        'moxia-static-v1': {},
        'moxia-app-v1': {},
        'moxia-font': {},
        'moxia-static-v0': {},
        'octopus-static-v1': { '/_next/static/chunks/old.js': { body: 'old-chunk' } },
        'octopus-app-v1': {},
        'octopus-font': {},
        'workbox-precache-abc': {},
        'other-app-v1': {},
        'moxia-other': {},
        'octopus-other': {},
    });
    const context = loadWorker(cachesImpl);
    await activate(context);
    assert.deepEqual([...cachesImpl.stores.keys()].sort(), [
        'moxia-app-v1', 'moxia-font', 'moxia-other', 'moxia-static-v1', 'octopus-app-v1', 'octopus-font', 'octopus-other', 'octopus-static-v1', 'other-app-v1', 'workbox-precache-abc',
    ].sort());
});

test('activate never copies or deletes caches of the old brand', async () => {
    const cachesImpl = makeCaches({
        'octopus-font': { 'https://app.example/fonts/a.woff2': { body: 'font-a' } },
        'octopus-static-v1': { 'https://app.example/_next/static/chunks/old.js': { body: 'old-chunk' } },
    });
    const context = loadWorker(cachesImpl);
    await assert.doesNotReject(() => activate(context));
    assert.deepEqual([...cachesImpl.stores.keys()].sort(), ['octopus-font', 'octopus-static-v1'], '不归本 worker 的缓存原样留着');
    assert.equal(cachesImpl.stores.get('octopus-font').map.get('https://app.example/fonts/a.woff2').body, 'font-a');
});

test('fonts: cache first from the moxia font cache, a miss goes to the network and is stored there', async () => {
    let networkCalls = 0;
    const cachesImpl = makeCaches({
        'moxia-font': { 'https://app.example/fonts/a.woff2': { body: 'font-a' } },
    });
    const context = loadWorker(cachesImpl, {
        fetchImpl: async () => { networkCalls += 1; return { body: 'network-font', ok: true, status: 200, clone() { return this; } }; },
    });
    const hit = await respond(context, { url: 'https://app.example/fonts/a.woff2', method: 'GET', mode: 'no-cors' });
    assert.equal(hit.body, 'font-a');
    assert.equal(networkCalls, 0, '已缓存的字体不走网络');

    const miss = await respond(context, { url: 'https://app.example/fonts/b.woff2', method: 'GET', mode: 'no-cors' });
    assert.equal(miss.body, 'network-font');
    assert.equal(networkCalls, 1);
    assert.equal(cachesImpl.stores.get('moxia-font').map.get('https://app.example/fonts/b.woff2').body, 'network-font');
});

test('hashed /_next/static chunks: cache first from the moxia static cache, a miss goes to the network', async () => {
    let networkCalls = 0;
    const cachesImpl = makeCaches({
        'moxia-static-v1': { 'https://app.example/_next/static/chunks/a.js': { body: 'chunk-a' } },
    });
    const context = loadWorker(cachesImpl, {
        fetchImpl: async () => { networkCalls += 1; return { body: 'network-chunk', ok: true, status: 200, clone() { return this; } }; },
    });
    const hit = await respond(context, { url: 'https://app.example/_next/static/chunks/a.js', method: 'GET', mode: 'cors' });
    assert.equal(hit.body, 'chunk-a');
    assert.equal(networkCalls, 0);
    const miss = await respond(context, { url: 'https://app.example/_next/static/chunks/b.js', method: 'GET', mode: 'cors' });
    assert.equal(miss.body, 'network-chunk');
    assert.equal(networkCalls, 1);
});

test('navigation: offline falls back to the cached document, otherwise a 503', async () => {
    const cachesImpl = makeCaches({ 'moxia-app-v1': { '/': { body: 'home' } } });
    const context = loadWorker(cachesImpl, { fetchImpl: async () => { throw new Error('offline'); } });
    const response = await respond(context, { url: 'https://app.example/logs', method: 'GET', mode: 'navigate' });
    assert.equal(response.body, 'home');

    const empty = loadWorker(makeCaches(), { fetchImpl: async () => { throw new Error('offline'); } });
    const offline = await respond(empty, { url: 'https://app.example/logs', method: 'GET', mode: 'navigate' });
    assert.equal(offline.status, 503);
});

test('CLEAR_CACHE message: only our own app/static caches are deleted, font and unrelated caches are kept', async () => {
    const clients = [{ posted: [], postMessage(message) { this.posted.push(message); } }];
    const cachesImpl = makeCaches({
        'moxia-static-v1': { 'https://app.example/x.js': { body: 'x' } },
        'moxia-app-v1': {},
        'moxia-font': { 'https://app.example/fonts/a.woff2': { body: 'font-a' } },
        'octopus-static-v1': {},
        'octopus-app-v1': {},
        'octopus-font': { 'https://app.example/fonts/b.woff2': { body: 'font-b' } },
        'workbox-precache-abc': {},
        'other-app-v1': {},
        'moxia-other': {},
        'octopus-other': {},
    });
    const context = loadWorker(cachesImpl, { clients });
    await run(context.listeners.message, { data: { type: 'CLEAR_CACHE' } });
    assert.deepEqual([...cachesImpl.stores.keys()].sort(), ['moxia-font', 'moxia-other', 'octopus-app-v1', 'octopus-font', 'octopus-other', 'octopus-static-v1', 'other-app-v1', 'workbox-precache-abc'].sort());
    assert.equal(clients[0].posted.length, 1);
    assert.deepEqual(Object.keys(clients[0].posted[0]), ['type']);
    assert.equal(clients[0].posted[0].type, 'CACHE_CLEARED');
});
