// Run from web/: node --test tests/moxia-sw-cache.test.cjs
// Service Worker 改名（octopus-* → moxia-*）：
//   - 只清理自己的缓存；别的应用的缓存、其它 SW 注册都不动
//   - 过渡期保留旧 static/app 缓存，并继续从中读旧哈希分块（还没刷新的标签页）
//   - 字体从旧缓存复制到新缓存；复制失败保留旧缓存，CLEAR_CACHE 不动字体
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

test('cache ownership: only our exact cache names are ours; similar-looking unrelated caches are not', () => {
    assert.equal(swLib.MOXIA_CACHE_PREFIX, 'moxia-');
    assert.equal(swLib.LEGACY_CACHE_PREFIX, 'octopus-');
    assert.equal(swLib.MOXIA_FONT_CACHE_NAME, 'moxia-font');
    assert.equal(swLib.LEGACY_FONT_CACHE_NAME, 'octopus-font');
    for (const name of ['moxia-static-v1', 'moxia-app-v1', 'moxia-static-v0', 'moxia-font', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font']) {
        assert.ok(swLib.isOwnedCacheName(name), `${name} is ours`);
    }
    // 同前缀但名字不对的缓存可能属于同源另一个应用：既不算我们的，也不在保留名单里。
    for (const name of ['workbox-precache-v2', 'some-other-app-v1', 'next-image-optimizer', 'moxia-other', 'octopus-other', 'moxia-static', 'moxia-static-vX', 'moxia-pages-v1', 'octopus-assets-v1']) {
        assert.ok(!swLib.isOwnedCacheName(name), `${name} is not ours`);
        assert.ok(!swLib.isRetainedCacheName(name));
    }
    assert.ok(swLib.isFontCacheName('moxia-font') && swLib.isFontCacheName('octopus-font'));
    assert.ok(!swLib.isFontCacheName('moxia-static-v1'));
});

test('activation deletes only owned caches that are neither current nor explicitly retained', () => {
    const names = ['moxia-static-v1', 'moxia-app-v1', 'moxia-font', 'moxia-static-v0', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font', 'octopus-static-v0', 'workbox-precache-xyz', 'another-app-cache', 'moxia-other', 'octopus-other'];
    assert.deepEqual(swLib.cachesToDeleteOnActivate(names), ['moxia-static-v0', 'octopus-static-v0']);
    // 保留名单是显式的：升级版本号不会顺手删掉旧 static/app 缓存。
    assert.deepEqual([...swLib.RETAINED_LEGACY_CACHE_NAMES], ['octopus-static-v1', 'octopus-app-v1', 'octopus-font']);
});

test('explicit cache clear drops owned app/static caches and keeps both font caches', () => {
    const names = ['moxia-static-v1', 'moxia-app-v1', 'moxia-font', 'octopus-static-v1', 'octopus-app-v1', 'octopus-font', 'unrelated-cache', 'moxia-other', 'octopus-other'];
    assert.deepEqual(swLib.cachesToDeleteOnClear(names), ['moxia-static-v1', 'moxia-app-v1', 'octopus-static-v1', 'octopus-app-v1']);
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

function makeCaches(initial = {}, { failOpenFor } = {}) {
    const stores = new Map();
    for (const [name, entries] of Object.entries(initial)) stores.set(name, makeCache(entries));
    return {
        stores,
        async has(name) { return stores.has(name); },
        async open(name) {
            if (failOpenFor === name) throw new Error('cache open failed');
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

test('activate: unrelated caches survive, owned stale ones go, legacy static/app/font are retained', async () => {
    const cachesImpl = makeCaches({
        'moxia-static-v1': {},
        'moxia-app-v1': {},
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

test('font rename: legacy font entries are copied into the new cache and the legacy cache is never cleared', async () => {
    const cachesImpl = makeCaches({
        'moxia-static-v1': {},
        'moxia-app-v1': {},
        'octopus-font': {
            'https://app.example/fonts/a.woff2': { body: 'font-a' },
            'https://app.example/fonts/b.woff2': { body: 'font-b' },
        },
    });
    const context = loadWorker(cachesImpl);
    await activate(context);
    const owned = cachesImpl.stores.get('moxia-font');
    assert.ok(owned, 'new font cache created');
    assert.equal(owned.map.get('https://app.example/fonts/a.woff2').body, 'font-a');
    assert.equal(owned.map.get('https://app.example/fonts/b.woff2').body, 'font-b');
    const legacy = cachesImpl.stores.get('octopus-font');
    assert.ok(legacy, 'legacy font cache preserved');
    assert.equal(legacy.map.size, 2, 'legacy font entries are not cleared');
});

test('font rename failure: activation still completes and the legacy font cache stays the usable copy', async () => {
    const cachesImpl = makeCaches({
        'moxia-static-v1': {},
        'moxia-app-v1': {},
        'octopus-font': { 'https://app.example/fonts/a.woff2': { body: 'font-a' } },
        'workbox-precache-abc': {},
    }, { failOpenFor: 'moxia-font' });
    const context = loadWorker(cachesImpl);
    await assert.doesNotReject(() => activate(context));
    const legacy = cachesImpl.stores.get('octopus-font');
    assert.ok(legacy, 'legacy font cache preserved on failure');
    assert.equal(legacy.map.get('https://app.example/fonts/a.woff2').body, 'font-a');
    assert.ok(cachesImpl.stores.has('workbox-precache-abc'), 'unrelated cache untouched');
});

test('stale tab: a hashed chunk missing from the new static cache is served from the retained legacy cache', async () => {
    let networkCalls = 0;
    const cachesImpl = makeCaches({
        'octopus-static-v1': { 'https://app.example/_next/static/chunks/old.js': { body: 'old-chunk' } },
    });
    const context = loadWorker(cachesImpl, {
        fetchImpl: async () => { networkCalls += 1; return { body: 'network-chunk', ok: true, status: 200, clone() { return this; } }; },
    });
    const response = await respond(context, { url: 'https://app.example/_next/static/chunks/old.js', method: 'GET', mode: 'cors' });
    assert.equal(response.body, 'old-chunk', 'old hashed chunk still readable after the rename');
    assert.equal(networkCalls, 0, 'no network fetch needed for a chunk the stale tab still holds');
});

test('stale tab: fonts also fall back to the legacy font cache before the network', async () => {
    let networkCalls = 0;
    const cachesImpl = makeCaches({
        'octopus-font': { 'https://app.example/fonts/a.woff2': { body: 'font-a' } },
    });
    const context = loadWorker(cachesImpl, {
        fetchImpl: async () => { networkCalls += 1; return { body: 'network-font', ok: true, status: 200, clone() { return this; } }; },
    });
    const response = await respond(context, { url: 'https://app.example/fonts/a.woff2', method: 'GET', mode: 'no-cors' });
    assert.equal(response.body, 'font-a');
    assert.equal(networkCalls, 0);
});

test('CLEAR_CACHE message: only our own caches are deleted, fonts and unrelated caches are kept', async () => {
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
    assert.deepEqual([...cachesImpl.stores.keys()].sort(), ['moxia-font', 'moxia-other', 'octopus-font', 'octopus-other', 'other-app-v1', 'workbox-precache-abc'].sort());
    assert.equal(clients[0].posted.length, 1);
    assert.deepEqual(Object.keys(clients[0].posted[0]), ['type']);
    assert.equal(clients[0].posted[0].type, 'CACHE_CLEARED');
});
