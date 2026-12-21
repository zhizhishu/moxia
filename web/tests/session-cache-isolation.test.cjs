// Run from web/: node --test tests/session-cache-isolation.test.cjs
//
// 会话/缓存隔离契约（Fix Track 5）：
//  1. 每次认证切换（setAuth / setAPIKeyAuth / logout）先同步取消在途请求并清空
//     全部用户缓存，再发布新的 opaque sessionId；常规 checkAuth 不改身份。
//  2. 迟到的 checkAuth 响应（成功或失败）属于旧会话，不能覆盖/登出新登录的用户。
//  3. 手动 setState 改 token 也必须清缓存；持久化 rehydration 保留同一个 sessionId，
//     旧数据没有 sessionId 时补一个新的。
//  4. 日志键与 API Key 访客面板键都带 viewer scope；既有 log 调用点不传参也自动分域。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

function storage() {
    const values = new Map();
    return {
        getItem: (key) => values.get(key) ?? null,
        setItem: (key, value) => values.set(key, value),
        removeItem: (key) => values.delete(key),
    };
}

function createZustandMock() {
    function makeHook(initializer) {
        let state;
        const listeners = new Set();
        const set = (partial, replace) => {
            const previous = state;
            const next = typeof partial === 'function' ? partial(state) : partial;
            state = replace ? next : Object.assign({}, state, next);
            [...listeners].forEach((listener) => listener(state, previous));
        };
        const get = () => state;
        const hook = (selector) => (typeof selector === 'function' ? selector(state) : state);
        hook.getState = get;
        hook.setState = (partial, replace) => set(partial, replace);
        hook.subscribe = (listener) => {
            listeners.add(listener);
            return () => listeners.delete(listener);
        };
        state = initializer(set, get);
        return hook;
    }

    return {
        create: (...args) => (args.length === 0 ? (initializer) => makeHook(initializer) : makeHook(args[0])),
    };
}

function deferred() {
    let resolve;
    let reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
}

function loadAuthStore() {
    const resets = [];
    let options;
    let getImpl = async () => null;
    const mod = load('src/api/endpoints/user/auth-store.ts', {
        zustand: createZustandMock(),
        'zustand/middleware': {
            persist: (initializer, config) => { options = config; return initializer; },
            createJSONStorage: (factory) => factory(),
        },
        '@/lib/safe-storage': { createSafeStorage: storage },
        '../../client': {
            apiClient: { get: (...args) => getImpl(...args) },
            setAuthStoreGetter: () => {},
            logoutServerSession: () => Promise.resolve(),
            setViewerScopeGetter: () => {},
            getSharedQueryClient: () => ({}),
            resetUserCaches: () => { resets.push('reset'); },
        },
        '@/lib/logger': { logger: { error() {}, warn() {} } },
        './types': {},
    });
    return {
        mod,
        store: mod.useAuthStore,
        resets,
        options: () => options,
        setGet: (next) => { getImpl = next; },
    };
}

const future = () => new Date(Date.now() + 3600_000).toISOString();
const user = (id, role = 'user') => ({ id, username: `u${id}`, role, status: 'active' });

test('every auth transition clears caches before publishing a fresh opaque session id', () => {
    const h = loadAuthStore();
    const store = h.store;
    const initial = store.getState().sessionId;
    assert.equal(typeof initial, 'string');
    assert.ok(initial.length >= 8);

    const published = [];
    const unsubscribe = store.subscribe((state) => published.push({ sessionId: state.sessionId, resets: h.resets.length }));

    store.getState().setAuth('token-a', future(), user(1));
    store.getState().setAPIKeyAuth('sk-guest');
    store.getState().logout();
    unsubscribe();

    const sessions = [initial, ...published.map((entry) => entry.sessionId)];
    assert.equal(new Set(sessions).size, sessions.length, 'each transition rotates the session identity');
    for (const entry of published) {
        assert.ok(entry.resets > 0, 'cache reset must run before the new identity is observable');
        assert.equal(typeof entry.sessionId, 'string');
        assert.ok(entry.sessionId.length >= 8);
    }
    assert.equal(store.getState().token, null);
    assert.equal(store.getState().sessionId, sessions.at(-1));
    assert.equal(h.mod.getViewerScope(), store.getState().sessionId, 'non-hook helper reads the current session id');

    // sessionId 是不透明的，不对应任何 token / key 原文。
    for (const token of ['token-a', 'sk-guest']) {
        assert.ok(sessions.every((sessionId) => !sessionId.includes(token)), `identity must not embed ${token}`);
    }
});

test('routine checkAuth keeps the session identity stable', async () => {
    const h = loadAuthStore();
    const store = h.store;
    store.getState().setAuth('token-a', future(), user(1));
    const before = store.getState().sessionId;
    const resetsBefore = h.resets.length;

    h.setGet(async () => user(1));
    await store.getState().checkAuth();

    assert.equal(store.getState().sessionId, before, 'status checks must not rotate the viewer scope');
    assert.equal(store.getState().user.id, 1);
    assert.equal(store.getState().isAuthenticated, true);
    assert.equal(h.resets.length, resetsBefore, 'a successful status check must not clear caches');
});

test('late checkAuth success cannot replace a later login', async () => {
    const h = loadAuthStore();
    const store = h.store;
    const pending = deferred();
    h.setGet(() => pending.promise);

    store.getState().setAuth('token-a', future(), user(1));
    const sessionA = store.getState().sessionId;
    const checking = store.getState().checkAuth();

    store.getState().setAuth('token-b', future(), user(2, 'admin'));
    const sessionB = store.getState().sessionId;
    pending.resolve(user(1));
    await checking;

    assert.notEqual(sessionA, sessionB);
    assert.equal(store.getState().token, null);
    assert.equal(store.getState().user.id, 2);
    assert.equal(store.getState().sessionId, sessionB);
});

test('late checkAuth failure cannot log out a later login', async () => {
    const h = loadAuthStore();
    const store = h.store;
    const pending = deferred();
    h.setGet(() => pending.promise);

    store.getState().setAuth('token-a', future(), user(1));
    const checking = store.getState().checkAuth();
    store.getState().setAuth('token-b', future(), user(2));
    const sessionB = store.getState().sessionId;
    pending.reject(new Error('stale 401'));
    await checking;

    assert.equal(store.getState().token, null);
    assert.equal(store.getState().isAuthenticated, true);
    assert.equal(store.getState().user.id, 2);
    assert.equal(store.getState().sessionId, sessionB);
});

test('a late check-in success from the previous session cannot overwrite the new user', () => {
    const state = { sessionId: 's_checkin_a', user: { id: 1 } };
    const invalidations = [];
    const authStore = Object.assign(
        (selector) => (typeof selector === 'function' ? selector(state) : state),
        { getState: () => state, setState: (patch) => Object.assign(state, patch) },
    );
    const { useCheckIn } = load('src/api/endpoints/user/auth.ts', {
        react: { useEffect: (effect) => effect(), useRef: (initial) => ({ current: initial }) },
        '@tanstack/react-query': {
            useMutation: (options) => options,
            useQuery: (options) => options,
            useQueryClient: () => ({ invalidateQueries: (arg) => invalidations.push(arg) }),
        },
        '../../client': { apiClient: {} },
        '@/lib/logger': { logger: { error() {} } },
        './auth-store': { useAuthStore: authStore },
        './types': {},
    });

    const checkin = useCheckIn();
    const stale = checkin.onMutate();
    state.sessionId = 's_checkin_b';
    state.user = { id: 2 };
    const fresh = checkin.onMutate();
    checkin.onSuccess({ user: { id: 1 } }, undefined, stale);
    assert.equal(state.user.id, 2, 'the stale response must not replace the later login user');
    assert.equal(invalidations.length, 0, 'and it must not refresh caches for the wrong session');

    checkin.onSuccess({ user: { id: 3 } }, undefined, fresh);
    assert.equal(state.user.id, 3, 'the current session still applies its own check-in result');
    assert.equal(invalidations.length, 1);
});

test('manual token changes clear caches and rotate the session identity exactly once', () => {
    const h = loadAuthStore();
    const store = h.store;
    store.getState().setAuth('token-a', future(), user(1));
    const session = store.getState().sessionId;
    const before = h.resets.length;

    store.setState({ token: 'token-manual' });

    assert.equal(h.resets.length, before + 1, 'direct token changes clear caches and must not loop');
    const rotated = store.getState().sessionId;
    assert.notEqual(rotated, session, 'token-only changes must rotate the viewer identity too');
    assert.equal(store((state) => state.sessionId), rotated, 'token-only selector hooks see the new scope');
    assert.equal(h.mod.getViewerScope(), rotated, 'non-hook key helpers see the new scope');
    assert.notEqual(['users', 'list', session].join('\u0000'), ['users', 'list', rotated].join('\u0000'), 'old cache keys are unreachable');
    assert.equal(store.getState().user.id, 1, 'a token-only edit leaves normal user data alone');

    // 非 token 的普通资料更新（如 checkIn 写 user）不换会话。
    store.setState({ user: user(2) });
    assert.equal(store.getState().sessionId, rotated, 'user-only updates keep the session stable');
    assert.equal(h.resets.length, before + 1, 'user-only updates do not clear caches');
});

test('rehydration keeps a persisted opaque session id and fills legacy state', () => {
    const h = loadAuthStore();
    const store = h.store;
    const current = store.getState();
    const options = h.options();

    assert.equal(options.partialize(current).sessionId, current.sessionId, 'sessionId is persisted');
    const resetsBeforeRehydrate = h.resets.length;
    options.onRehydrateStorage(current)();
    assert.ok(h.resets.length > resetsBeforeRehydrate, 'rehydration clears any cache before the restored identity is used');

    const restored = options.merge(
        { token: 'persisted-token', expireAt: future(), isAPIKeyAuth: false, user: user(2), sessionId: 's_persisted' },
        current,
    );
    assert.equal(restored.token, null);
    assert.equal(restored.user.id, 2);
    assert.equal(restored.sessionId, 's_persisted', 'rehydration keeps the same viewer scope');

    const legacy = options.merge({ token: 'legacy-token', user: user(3) }, current);
    assert.match(legacy.sessionId, /^s_/, 'old persisted data gets a generated opaque identity');
    assert.notEqual(legacy.sessionId, current.sessionId);
    assert.ok(!legacy.sessionId.includes('legacy-token'), 'identity is not derived from the token');
});

test('reset helper cancels before clearing and catches transitions that precede registration', () => {
    const { setSharedQueryClient, resetUserCaches } = load('src/api/client.ts');
    const order = [];
    const client = {
        cancelQueries: () => { order.push('cancel'); },
        clear: () => { order.push('clear'); },
    };
    resetUserCaches();
    setSharedQueryClient(client);
    assert.deepEqual(order, ['cancel', 'clear'], 'a pre-registration reset is applied when the client arrives');
    resetUserCaches();
    assert.deepEqual(order, ['cancel', 'clear', 'cancel', 'clear'], 'cancel always precedes clear');
    setSharedQueryClient(null);
});

test('log cache keys carry the viewer identity in every builder', () => {
    let scope = 's_log_viewer_a';
    const keys = load('src/api/endpoints/log/hooks/keys.ts', {
        '../../../client': { getViewerScope: () => scope },
    });
    const before = keys.logsInfiniteQueryKey(20, 1);
    assert.equal(before.at(-1), 's_log_viewer_a');
    assert.equal(before[keys.LOGS_KEY_PAGE_INDEX], -1);

    scope = 's_log_viewer_b';
    const after = keys.logsInfiniteQueryKey(20, 1);
    assert.notDeepEqual(before, after, 'different viewers must not share the log cache entry');
    assert.equal(after.at(-1), 's_log_viewer_b');
    assert.notEqual(keys.logsFilterSignature(before), keys.logsFilterSignature(after));
    assert.equal(keys.logsFilterSignature(before), keys.logsFilterSignature(before.slice()));

    assert.equal(keys.logCountQueryKey(1).at(-1), 's_log_viewer_b', 'unmodified records.ts caller gets isolation by default');
    assert.equal(keys.logModelFacetsScopeQueryKey('admin', 7).at(-1), 's_log_viewer_b');
    assert.equal(
        keys.logsInfiniteQueryKey(20, 1, undefined, undefined, undefined, undefined, undefined, undefined, undefined, undefined, undefined, undefined, undefined, undefined, 's_explicit').at(-1),
        's_explicit',
        'use-logs can pass the reactive session id explicitly',
    );
});

test('use-logs subscribes to the session id and rebuilds its key when it changes', () => {
    const source = readFileSync(path.join(__dirname, '..', 'src/api/endpoints/log/hooks/use-logs.ts'), 'utf8');
    assert.match(source, /const viewerScope = useAuthStore\(\(state\) => state\.sessionId\);/);
    assert.match(source, /logsInfiniteQueryKey\([^)]*viewerScope\)/);
    assert.match(source, /userID, viewerScope\]/);
});

test('the API key guest dashboard key is viewer-scoped', () => {
    const auth = { isAuthenticated: true, isAPIKeyAuth: true, sessionId: 's_guest_a' };
    const { useAPIKeyDashboardStats, useAPIKeyStats, useAPIKeyList, useAPIKeyUsage, useAPIKeyModels } = load('src/api/endpoints/apikey.ts', {
        '@tanstack/react-query': {
            useQuery: (options) => options,
            useMutation: (options) => options,
            useQueryClient: () => ({}),
        },
        '../client': { apiClient: {} },
        '@/lib/logger': { logger: {} },
        './user': { useAuthStore: (selector) => (typeof selector === 'function' ? selector(auth) : auth) },
        './stats': { formatStatsAPIKeyUsage: (value) => value },
    });

    const dashboardA = useAPIKeyDashboardStats();
    assert.deepEqual(dashboardA.queryKey, ['apikey', 'dashboard', 'stats', 's_guest_a']);
    assert.equal(useAPIKeyStats().queryKey.at(-1), 's_guest_a');

    auth.sessionId = 's_guest_b';
    assert.equal(useAPIKeyDashboardStats().queryKey.at(-1), 's_guest_b', 'a new API key session re-keys the dashboard');

    const mine = useAPIKeyList({ scope: 'mine' });
    assert.deepEqual(mine.queryKey.slice(0, 3), ['apikeys', 'list', { scope: 'mine', userID: null }], 'legacy prefix kept');
    assert.equal(mine.queryKey.at(-1), 's_guest_b', 'list keys carry the viewer identity');
    assert.equal(useAPIKeyList().queryKey.at(-1), 's_guest_b');
    assert.equal(useAPIKeyUsage(3, '7d').queryKey.at(-1), 's_guest_b', 'usage keys carry the viewer identity');
    assert.equal(useAPIKeyModels(7).queryKey.at(-1), 's_guest_b', 'model keys carry the viewer identity');

    // 旧调用点拿不到 sessionId（例如 server/兼容替身）时仍返回原来的键形状。
    auth.sessionId = undefined;
    assert.deepEqual(useAPIKeyList().queryKey, ['apikeys', 'list']);
    assert.deepEqual(useAPIKeyList({ scope: 'mine' }).queryKey, ['apikeys', 'list', { scope: 'mine', userID: null }]);
});
