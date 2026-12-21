// Offline only: real store/persist and client; all storage, replies, and credentials are fixtures.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

function memoryStorage() {
    const map = new Map();
    return {
        getItem: (key) => map.get(key) ?? null,
        setItem: (key, value) => map.set(key, String(value)),
        removeItem: (key) => map.delete(key),
    };
}
function browser(t, base) {
    const previous = [global.window, global.fetch, process.env.NEXT_PUBLIC_API_BASE_URL];
    global.window = { localStorage: memoryStorage(), sessionStorage: memoryStorage() };
    global.fetch = async () => { throw new Error('unexpected fixture request'); };
    if (base === undefined) delete process.env.NEXT_PUBLIC_API_BASE_URL;
    else process.env.NEXT_PUBLIC_API_BASE_URL = base;
    t.after(() => {
        if (previous[0] === undefined) delete global.window; else global.window = previous[0];
        if (previous[1] === undefined) delete global.fetch; else global.fetch = previous[1];
        if (previous[2] === undefined) delete process.env.NEXT_PUBLIC_API_BASE_URL;
        else process.env.NEXT_PUBLIC_API_BASE_URL = previous[2];
    });
    return global.window;
}
function app() {
    const client = load('src/api/client.ts');
    const { useAuthStore: store } = load('src/api/endpoints/user/auth-store.ts', {
        '../../client': client,
        '@/lib/safe-storage': load('src/lib/safe-storage.ts'),
        '@/lib/logger': { logger: { warn() {}, error() {} } },
    });
    return { store, client };
}
const future = () => new Date(Date.now() + 3_600_000).toISOString();
const user = (id) => ({ id, username: 'fixture-' + id, role: 'user', status: 'active' });
const response = (data, status = 200) => new Response(JSON.stringify({ data }), {
    status, headers: { 'Content-Type': 'application/json' },
});
const disk = (win) => JSON.parse(win.localStorage.getItem('auth-storage')).state;

test('account login discards the returned token and asks the server to end only a web session', async (t) => {
    const win = browser(t);
    const { store } = app();
    const calls = [];
    global.fetch = async (...args) => { calls.push(args); return response(null, 401); };
    store.getState().setAuth('fixture.account.token', future(), user(7));
    assert.equal(store.getState().token, null);
    assert.equal(disk(win).token, null);
    assert.ok(!win.localStorage.getItem('auth-storage').includes('fixture.account.token'));
    const oldScope = store.getState().sessionId;
    store.getState().logout();
    store.getState().logout();
    assert.equal(calls.length, 1);
    const [[url, options]] = calls;
    assert.equal(url, './api/v1/user/logout');
    assert.deepEqual(options, { method: 'POST', credentials: 'same-origin' });
    assert.notEqual(store.getState().sessionId, oldScope);
    assert.equal(disk(win).user, null);
});

test('upgrades erase legacy plaintext before any user action; valid hints use cookie status', async (t) => {
    const win = browser(t);
    win.localStorage.setItem('auth-storage', JSON.stringify({
        version: 0, state: { sessionId: 's_old', token: 'eyJ.fixture.only', expireAt: future(), user: user(4) },
    }));
    const { store } = app();
    assert.equal(store.getState().token, null);
    assert.equal(disk(win).token, null);
    assert.ok(!win.localStorage.getItem('auth-storage').includes('eyJ.fixture.only'));
    const requests = [];
    global.fetch = async (url, init) => { requests.push([url, init]); return response(user(4)); };
    await store.getState().checkAuth();
    assert.equal(requests.length, 1);
    assert.equal(requests[0][0], './api/v1/user/status');
    assert.equal(requests[0][1].headers.has('Authorization'), false);
    assert.equal(store.getState().sessionId, 's_old');
    assert.equal(store.getState().isAuthenticated, true);
    assert.equal(store.getState().user.id, 4);
});

test('API preview survives same-tab reload only, never revives an old persistent key', async (t) => {
    const win = browser(t);
    win.localStorage.setItem('auth-storage', JSON.stringify({
        version: 0, state: { isAPIKeyAuth: true, token: 'legacy-fixture-key', sessionId: 's_old' },
    }));
    const { store } = app();
    assert.equal(store.getState().token, null);
    assert.equal(disk(win).token, null);
    let calls = 0;
    global.fetch = async () => { calls++; return response(null); };
    await store.getState().checkAuth();
    assert.equal(calls, 0, 'a fresh anonymous visitor does not probe the API');
    store.getState().setAPIKeyAuth('tab-fixture-key');
    assert.equal(store.getState().token, 'tab-fixture-key');
    assert.equal(disk(win).token, null);
    assert.equal(disk(win).isAPIKeyAuth, false);
    assert.ok(!win.localStorage.getItem('auth-storage').includes('tab-fixture-key'));
    const again = app().store;
    assert.equal(again.getState().token, 'tab-fixture-key');
    assert.equal(again.getState().sessionId, store.getState().sessionId);
    global.fetch = async (url, init) => {
        calls++;
        assert.equal(url, './api/v1/apikey/login');
        assert.equal(init.headers.get('Authorization'), 'Bearer tab-fixture-key');
        return response(null);
    };
    await again.getState().checkAuth();
    assert.equal(again.getState().isAuthenticated, true);
    const originalTab = win.sessionStorage;
    win.sessionStorage = memoryStorage();
    assert.equal(app().store.getState().token, null);
    win.sessionStorage = originalTab;
    again.getState().logout();
    assert.equal(originalTab.getItem('moxia-apikey-preview'), null);
    assert.equal(calls, 1, 'preview logout does not end an account cookie');
});

for (const [base, mode] of [[undefined, 'same-origin'], ['/panel', 'same-origin'], ['http://api.invalid', 'include'],
    ['https://api.invalid', 'include'], ['//api.invalid', 'include']]) {
    test('JSON, blobs and logout use ' + mode + ' for ' + String(base), async (t) => {
        browser(t, base);
        const { store, client } = app();
        const calls = [];
        global.fetch = async (_url, init) => { calls.push(init); return response(null); };
        store.getState().setAuth('web-fixture-only', future(), user(3));
        await client.apiClient.get('/fixture');
        await client.apiClient.getBlob('/fixture-image');
        store.getState().setAPIKeyAuth('preview-fixture');
        await client.apiClient.get('/fixture');
        await client.logoutServerSession();
        assert.deepEqual(calls.map((req) => req.credentials), Array(4).fill(mode));
        assert.deepEqual(calls.map((req) => req.headers?.get('Authorization') ?? null),
            [null, null, 'Bearer preview-fixture', null]);
        delete global.fetch;
        await client.logoutServerSession();
    });
}

test('a failed older check cannot log out a newer successful check in the same session', async (t) => {
    browser(t);
    const { store } = app();
    store.getState().setAuth(null, future(), user(3));
    const scope = store.getState().sessionId;
    let release;
    let calls = 0;
    global.fetch = async () => ++calls === 1 ? new Promise(resolve => { release = resolve; }) : response(user(3));
    const older = store.getState().checkAuth();
    await store.getState().checkAuth();
    release(response(null, 401));
    await older;
    assert.equal(calls, 2);
    assert.equal(store.getState().sessionId, scope);
    assert.equal(store.getState().isAuthenticated, true);
});

test('new login waits for an outstanding logout cookie response', async (t) => {
    browser(t);
    const { client } = app();
    const calls = [];
    let finish;
    global.fetch = async (url) => {
        calls.push(url);
        return url.endsWith('/logout') ? new Promise(resolve => { finish = resolve; }) : response(null);
    };
    const exiting = client.logoutServerSession();
    const entering = client.apiClient.post('/api/v1/user/login', {});
    assert.deepEqual(calls, ['./api/v1/user/logout']);
    finish(response(null));
    await Promise.all([exiting, entering]);
    assert.deepEqual(calls, ['./api/v1/user/logout', './api/v1/user/login']);
});

test('raw uploads, probes and exports keep cookie transport and guard anonymous access', async (t) => {
    browser(t, 'https://api.invalid');
    const { store, client } = app();
    const mocks = {
        '../client': client, '../../../client': client, './user': { useAuthStore: store },
        '@tanstack/react-query': { useQueryClient: () => ({}), useMutation: (v) => v },
        '@/lib/logger': { logger: {} }, '@/lib/log-export': {}, '@/components/common/Toast': {},
        '../../log-severity': {}, './keys': {}, './severity': {}, './creative-control': {}, './creative-progress': {},
    };
    const endpoint = (p) => load('src/api/endpoints/' + p + '.ts', mocks);
    const csv = endpoint('channel/hooks/import-csv').useImportChannelCSV();
    const probe = endpoint('channel/hooks/probes').useRunChannelProbe();
    const logs = endpoint('log/hooks/records').useExportLogs();
    const settings = endpoint('setting');
    const dbExport = settings.useExportDB(), dbImport = settings.useImportDB();
    const creative = endpoint('model-audit/hooks/creative');
    const blob = new Blob(['offline']);
    const requests = [];
    const stop = new Error('stop at fake transport');
    global.fetch = async (url, init) => { requests.push({ url, init }); throw stop; };
    const guarded = [() => csv.mutationFn({ file: blob }), () => probe.mutationFn({ id: 1 }),
        () => logs.mutationFn({}), () => dbExport.mutationFn(), () => dbImport.mutationFn(blob)];
    for (const call of guarded) await assert.rejects(call, /Not authenticated/);
    assert.equal(requests.length, 0);
    store.getState().setAuth(null, future(), user(6));
    for (const call of [...guarded, () => creative.uploadCreativePNG(1, blob)]) {
        await assert.rejects(call, err => err === stop);
        assert.equal(requests.at(-1).init.credentials, 'include');
        assert.equal(requests.at(-1).init.headers.has('Authorization'), false);
    }
    assert.equal(requests.length, 6);
    assert.equal(requests[1].init.headers.get('Content-Type'), 'application/json');
    assert.equal(requests[5].init.headers.get('Content-Type'), 'image/png');
    assert.equal(requests[0].init.headers.has('Content-Type'), false, 'browser supplies the multipart boundary');
});

test('a delayed UI logout cannot end a newer web session', (t) => {
    browser(t);
    const { store } = app();
    const ui = load('src/api/endpoints/user/auth.ts', {
        react: { useEffect() {} }, '@tanstack/react-query': {}, '../../client': {},
        './auth-store': { useAuthStore: Object.assign(() => store.getState(), { getState: store.getState }) },
        '@/lib/logger': { logger: {} },
    });
    const requests = [];
    global.fetch = async (url) => { requests.push(url); return response(null); };
    store.getState().setAuth(null, future(), user(1));
    const stale = ui.useAuth().logout;
    store.getState().setAuth(null, future(), user(2));
    stale();
    assert.equal(store.getState().user.id, 2);
    assert.equal(requests.length, 0);
    ui.useAuth().logout();
    assert.deepEqual(requests, ['./api/v1/user/logout']);
});
