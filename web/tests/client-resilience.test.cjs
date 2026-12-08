const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const source = file => readFileSync(path.join(__dirname, '..', file), 'utf8');
function globals(values, run) {
    const saved = Object.fromEntries(Object.keys(values).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
    for (const [key, value] of Object.entries(values)) Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
    try { return run(); } finally {
        for (const [key, descriptor] of Object.entries(saved)) {
            if (descriptor) Object.defineProperty(globalThis, key, descriptor);
            else delete globalThis[key];
        }
    }
}
function storage() {
    const values = new Map();
    return { getItem: key => values.get(key) ?? null, setItem: (key, value) => values.set(key, value), removeItem: key => values.delete(key) };
}
const chunkError = () => Object.assign(new Error('Loading chunk 18 failed.'), { name: 'ChunkLoadError' });
function recovery(build = '15e3b09b') {
    return load('src/lib/client-recovery.ts', { '@/lib/info': { BUILD_ID: build }, './info': { BUILD_ID: build } });
}
function browser(store = storage()) {
    const listeners = [];
    let reloads = 0;
    const window = {
        sessionStorage: store,
        location: { origin: 'https://app.example', href: 'https://app.example/', reload: () => { reloads++; } },
        addEventListener: (...args) => listeners.push(args),
    };
    return { window, listeners, reloads: () => reloads };
}

test('chunk classification excludes ordinary code and HTTP failures', () => {
    const { isChunkLoadError } = recovery();
    for (const error of [chunkError(), new Error('Loading chunk 5 failed.'), new Error('Loading CSS chunk 6 failed.'),
        new TypeError('Failed to fetch dynamically imported module: https://app.example/_next/static/a.js'),
        new TypeError('Importing a module script failed.')]) assert.equal(isChunkLoadError(error), true);
    for (const error of [new TypeError('Cannot read properties of undefined'), new RangeError('Invalid time zone'),
        new Error('HTTP 401'), new Error('HTTP 403'), new Error('HTTP 500'), new TypeError('Failed to fetch'),
        ...[401, 403, 500].map(code => ({ code, message: 'Loading chunk 5 failed.' })), null, undefined, {}]) {
        assert.equal(isChunkLoadError(error), false);
    }
});

test('static resource capture only recognizes same-origin Next script/link failures', () => {
    const b = browser();
    globals({ window: b.window }, () => {
        const { isChunkLoadError } = recovery();
        const event = (tagName, url) => ({ type: 'error', target: { tagName, src: tagName === 'SCRIPT' ? url : undefined, href: tagName === 'LINK' ? url : undefined } });
        assert.equal(isChunkLoadError(event('SCRIPT', 'https://app.example/_next/static/a.js')), true);
        assert.equal(isChunkLoadError(event('LINK', 'https://app.example/_next/static/a.css')), true);
        for (const value of [event('IMG', 'https://app.example/_next/static/a.png'), event('SCRIPT', 'https://other.example/_next/static/a.js'),
            event('SCRIPT', 'https://app.example/other.js'), event('SCRIPT', 'https://app.example/other/_next/static/a.js')]) {
            assert.equal(isChunkLoadError(value), false);
        }
    });
});

test('single reload budget persists across module/build changes and expires at ten minutes', () => {
    const b = browser();
    const now = Date.now;
    let clock = 1700000000000;
    Date.now = () => clock;
    try {
        globals({ window: b.window, navigator: { onLine: true } }, () => {
            assert.equal(recovery().attemptChunkAutoReload(new TypeError('business failure')), false);
            assert.equal(recovery().attemptChunkAutoReload(chunkError()), true);
            assert.equal(b.reloads(), 1);
            const saved = JSON.parse(b.window.sessionStorage.getItem('moxia:chunk-recovery:v1'));
            assert.equal(saved.ts, clock);
            assert.equal(saved.count, 1);
            assert.equal(saved.buildId, '15e3b09b');
            assert.equal(typeof saved.reason, 'string');
            assert.equal(recovery('new-build').attemptChunkAutoReload(chunkError()), false);
            clock += 599999;
            assert.equal(recovery().attemptChunkAutoReload(chunkError()), false);
            clock += 1;
            assert.equal(recovery().attemptChunkAutoReload(chunkError()), true);
            assert.equal(b.reloads(), 2);
        });
    } finally { Date.now = now; }
});

test('offline, storage getter/read/write failure and failed readback prohibit reload', () => {
    const fail = () => { throw new Error('SecurityError'); };
    const cases = [
        { getItem: fail, setItem: fail },
        { getItem: () => null, setItem: fail },
        { getItem: () => null, setItem: () => {} },
    ];
    let reads = 0;
    const firstReadFails = storage();
    const read = firstReadFails.getItem;
    firstReadFails.getItem = key => { if (++reads === 1) throw new Error('read blocked'); return read(key); };
    cases.push(firstReadFails);
    for (const store of cases) {
        const b = browser(store);
        globals({ window: b.window, navigator: { onLine: true } }, () => {
            assert.equal(recovery().attemptChunkAutoReload(chunkError()), false);
            assert.equal(b.reloads(), 0);
        });
    }
    const b = browser();
    globals({ window: b.window, navigator: { onLine: false } }, () => {
        assert.equal(recovery().attemptChunkAutoReload(chunkError()), false);
        assert.equal(b.reloads(), 0);
        assert.equal(b.window.sessionStorage.getItem('moxia:chunk-recovery:v1'), null);
    });
    Object.defineProperty(b.window, 'sessionStorage', { get: fail });
    globals({ window: b.window, navigator: { onLine: true } }, () => assert.equal(recovery().attemptChunkAutoReload(chunkError()), false));
});

test('global recovery installs once and shares its budget across both event sources', () => {
    const b = browser();
    globals({ window: b.window, navigator: { onLine: true } }, () => {
        const mod = recovery();
        mod.installGlobalChunkRecovery(); mod.installGlobalChunkRecovery();
        assert.equal(b.listeners.length, 2);
        const error = b.listeners.find(([name]) => name === 'error');
        const rejection = b.listeners.find(([name]) => name === 'unhandledrejection');
        assert.equal(error[2], true);
        error[1]({ error: new TypeError('ordinary error') });
        error[1]({ error: { code: 500, message: 'Loading chunk 5 failed.' }, message: 'Loading chunk 5 failed.' });
        assert.equal(b.reloads(), 0);
        rejection[1]({ reason: chunkError() });
        error[1]({ error: chunkError() });
        assert.equal(b.reloads(), 1);
    });
});

test('diagnostics never echo URL/query, credentials or response bodies', () => {
    const error = new Error('https://app.example/private?token=secret123 cookie=session-secret Authorization: Bearer xyz response-body-secret');
    error.name = 'Error?token=name-secret';
    const text = recovery().buildSafeDiagnosticText({ error, routeId: 'home?token=route-secret' });
    assert.match(text, /15e3b09b/);
    assert.match(text, /\d{4}-\d{2}-\d{2}T/);
    assert.doesNotMatch(text, /https?:|\?|secret|Bearer|Authorization|cookie|token|response-body/i);
    const chunk = recovery().buildSafeDiagnosticText({ error: chunkError(), routeId: 'home' });
    assert.match(chunk, /home/);
    assert.match(chunk, /ChunkLoadError/);
    assert.doesNotMatch(recovery('https://bad.example/?token=build-secret').buildSafeDiagnosticText({ error }), /https?:|\?|secret|token/);
});

test('safe storage catches blocked getters and quota/removal failures without resurrecting stale data', () => {
    const { createSafeStorage } = load('src/lib/safe-storage.ts');
    const fail = () => { throw new Error('blocked'); };
    const blockedWindow = {};
    Object.defineProperty(blockedWindow, 'localStorage', { get: fail });
    globals({ window: blockedWindow }, () => {
        const safe = createSafeStorage();
        assert.equal(safe.getItem('auth'), null);
        safe.setItem('auth', 'fresh');
        assert.equal(safe.getItem('auth'), 'fresh');
        safe.removeItem('auth');
        assert.equal(safe.getItem('auth'), null);
    });
    const disk = storage(); disk.setItem('auth', 'old');
    globals({ window: { localStorage: disk } }, () => {
        const safe = createSafeStorage();
        assert.equal(safe.getItem('auth'), 'old');
        disk.setItem('auth', 'other-tab');
        assert.equal(safe.getItem('auth'), 'other-tab');
        disk.setItem = fail;
        safe.setItem('auth', 'fresh');
        assert.equal(safe.getItem('auth'), 'fresh');
        disk.removeItem = fail;
        safe.removeItem('auth');
        assert.equal(safe.getItem('auth'), null);
    });
    globals({ window: undefined }, () => {
        const safe = createSafeStorage(); safe.setItem('auth', 'server-secret');
        assert.equal(safe.getItem('auth'), null);
    });
});

test('locale normalization covers hydration merge, migration and setter', () => {
    let options, state;
    const mod = load('src/stores/setting.ts', {
        zustand: { create: () => initializer => { state = initializer(patch => { state = { ...state, ...patch }; }); return () => state; } },
        'zustand/middleware': { persist: (initializer, config) => { options = config; return initializer; }, createJSONStorage: factory => factory() },
        '@/lib/safe-storage': { createSafeStorage: storage },
    });
    for (const bad of [null, undefined, '', 'fr', '__proto__', {}, 3]) assert.equal(mod.normalizeLocale(bad), 'zh_hans');
    for (const good of ['zh_hans', 'zh_hant', 'en']) assert.equal(mod.normalizeLocale(good), good);
    assert.equal(options.merge({ locale: 'bad' }, state).locale, 'zh_hans');
    assert.equal(options.migrate({ locale: 'bad' }, 0).locale, 'zh_hans');
    assert.equal(options.merge({ locale: 'en' }, state).locale, 'en');
    state.setLocale('bad'); assert.equal(state.locale, 'zh_hans');
    state.setLocale('zh_hant'); assert.equal(state.locale, 'zh_hant');
});

function renderUsage(data) {
    const React = require('react');
    const wrap = ({ children }) => React.createElement('div', null, children);
    const ui = new Proxy({}, { get: () => wrap });
    const { Usage } = load('src/components/modules/usage.tsx', {
        'next-intl': { useTranslations: () => key => key }, 'lucide-react': ui, recharts: ui,
        '@/components/common/PageWrapper': ui, '@/components/ui/button': ui, '@/components/ui/input': ui,
        '@/components/ui/select': ui, '@/components/ui/table': ui,
        '@/api/endpoints/user': { useAuthStore: selector => selector({ user: { id: 1, role: 'user' } }), useUserList: () => ({ data: [] }) },
        '@/api/endpoints/usage-report': { useUsageReport: () => ({ data }), useUsageReportKeys: () => ({ data: [] }) },
        '@/components/modules/dashboard/model': load('src/components/modules/dashboard/model.ts'),
        '@/components/modules/dashboard/parts': { Segmented: wrap, CostBar: wrap, Panel: wrap, SLICE_COLORS: ['red'], OTHERS_COLOR: 'gray' },
    });
    return require('react-dom/server').renderToStaticMarkup(React.createElement(Usage));
}
test('usage tolerates absent summary and malformed rows without inventing zero bills', () => {
    for (const data of [{ rows: null, daily: [] }, { rows: {}, summary: null, daily: [] },
        { rows: [], daily: [], summary: { total_cost: 'wrong', request_success: NaN } },
        { rows: [null, { id: 'broken', name: 9, usage: null, models: [null] }], daily: [null], summary: { total_cost: 2 } }]) {
        const html = renderUsage(data);
        assert.match(html, /—/);
        assert.doesNotMatch(html, /\$0\.00|\$NaN|\$Infinity/);
    }
});

test('user limits tolerates malformed windows, invalid timezone and timestamp', () => {
    const React = require('react');
    const { renderToStaticMarkup } = require('react-dom/server');
    let data;
    const { CurrentUserLimits, UserLimitsPanel } = load('src/components/modules/user/components/user-limits.tsx', {
        'next-intl': { useLocale: () => 'en', useTranslations: () => (key, args) => `${key} ${Object.values(args ?? {}).join(' ')}` },
        'lucide-react': { Loader2: () => null }, '@/components/ui/switch': { Switch: () => null },
        '@/components/common/Toast': { toast: {} }, './ui-bits': { btnPrimary: '', label: '' },
        '../lib/balance-preview': { formatUSD: value => `$${value}` },
        '@/api/endpoints/user-limits': { useCurrentUserLimits: () => ({ data }), useUserLimits: () => ({ data }), useSaveUserLimits: () => ({ isPending: false }) },
        '@/api/endpoints/user': { useAuthStore: selector => selector({ user: { role: 'user' }, isAPIKeyAuth: false }) },
    });
    const window = { period: 'week', end_at: 1700000000, cost_used: 1, cost_reserved: 0, cost_limit: 2, accepted: 1 };
    const render = windows => {
        data = { policy: { enabled: true, timezone: 'Invalid/Timezone' }, windows };
        return renderToStaticMarkup(React.createElement(CurrentUserLimits));
    };
    assert.doesNotThrow(() => render(null));
    assert.doesNotThrow(() => render({}));
    assert.doesNotThrow(() => render([window]));
    assert.match(render([{ ...window, end_at: NaN }]), /—/);
    assert.doesNotThrow(() => render([null, {}]));
    assert.doesNotThrow(() => renderToStaticMarkup(React.createElement(UserLimitsPanel, { userID: 1 })));
});

test('lazy preloads deduplicate in-flight work and failed warmup permits a real retry', async () => {
    let calls = 0, reject, warned = 0;
    const oldWarn = console.warn;
    console.warn = () => { warned++; };
    try {
        const { lazyWithPreload } = load('src/route/lazy-with-preload.ts', { react: { lazy: loader => ({ renderLoader: loader }) } });
        const component = lazyWithPreload(() => {
            calls++;
            return calls === 1 ? new Promise((_, no) => { reject = no; }) : Promise.resolve({ default: () => null });
        });
        const first = component.preload();
        const second = component.preload();
        await Promise.resolve();
        assert.equal(calls, 1);
        reject(chunkError());
        await Promise.allSettled([first, second]);
        assert.ok(warned <= 1);
        const result = await component.renderLoader();
        assert.equal(typeof result.default, 'function');
        assert.equal(calls, 2);
    } finally { console.warn = oldWarn; }
});

test('boundary retries code errors locally but uses explicit manual reload for cached lazy rejection', () => {
    const b = browser();
    const core = recovery();
    const { ErrorBoundary } = load('src/components/common/ErrorBoundary.tsx', {
        '@/lib/client-recovery': core, '@/lib/sw': { clearOwnedAppCaches: async () => {} },
    });
    globals({ window: b.window }, () => {
        const boundary = new ErrorBoundary({ children: null, resetKey: 'home', routeId: 'home' });
        boundary.setState = patch => { boundary.state = { ...boundary.state, ...patch }; };
        boundary.state = { ...boundary.state, hasError: true, error: new TypeError('code bug') };
        boundary.handleRetry(); assert.equal(boundary.state.hasError, false); assert.equal(b.reloads(), 0);
        boundary.state = { ...boundary.state, hasError: true, error: chunkError() };
        boundary.handleRetry(); assert.equal(b.reloads(), 1);
        boundary.componentDidUpdate({ resetKey: 'usage' }); assert.equal(boundary.state.hasError, false);
    });
});

test('native startup guard reveals on failure/timeout and cleans up even after late boot', () => {
    const script = source('src/app/layout.tsx').match(/const BOOT_GUARD_SCRIPT = `([\s\S]*?)`;/)[1];
    assert.ok(script.split('\n').length <= 25);
    for (const early of [false, true]) {
        const listeners = new Map(); const button = {};
        let hidden = true, removed = false, cleared = false, timer;
        const panel = { removeAttribute: () => { hidden = false; }, setAttribute: () => { hidden = true; }, querySelector: () => button };
        const loader = { parentNode: { removeChild: () => { removed = true; } } };
        const window = { addEventListener: (name, fn) => listeners.set(name, fn), removeEventListener: name => listeners.delete(name) };
        const document = { getElementById: id => id === 'initial-loader' ? loader : panel, addEventListener() {}, removeEventListener() {} };
        const location = { origin: 'https://app.example', href: 'https://app.example/', reload() {} };
        require('node:vm').runInNewContext(script, { window, document, location, URL,
            setTimeout: fn => { timer = fn; return 1; }, clearTimeout: () => { cleared = true; } });
        if (early) listeners.get('error')({ target: { tagName: 'SCRIPT', src: '/_next/static/a.js' } });
        else timer();
        assert.equal(hidden, false); assert.equal(removed, true); assert.equal(typeof button.onclick, 'function');
        window.__MOXIA_BOOTED__ = true; listeners.get('moxia:booted')();
        assert.equal(hidden, true); assert.equal(cleared, true); assert.equal(listeners.size, 0);
    }
});

test('api error helper localizes known backend errors and keeps unknown raw text', () => {
    const { localizeKnownApiError, getApiErrorMessage } = load('src/api/error-message.ts');
    const known = [
        ['channel_ids is required', '渠道列表没有提交成功，请刷新重试'],
        ['record not found', '目标记录已不存在，请刷新页面'],
        ['invalid access plan member channels', '勾选的渠道里有已被删除的，请重新选择'],
        ['API key not found', '找不到这把 Key，可能已被删除'],
        ['request control unavailable: state changed or response already started', '无法执行控制操作：请求状态已变化或已开始返回内容，请刷新列表确认'],
        ['intervention not found', '这条救援已处理或已结束，请刷新列表'],
        ['import was committed but cache refresh failed', '数据已导入，但未能刷新缓存。请先重启服务并确认结果，不要直接重试'],
        ['Invalid parameter', '请求参数格式有误，请检查填写内容'],
        ['Invalid JSON format', '请求参数格式有误，请检查填写内容'],
    ];
    for (const [raw, message] of known) assert.equal(localizeKnownApiError(raw), message, raw);
    assert.equal(localizeKnownApiError('unexpected upstream failure'), 'unexpected upstream failure');
    assert.equal(localizeKnownApiError(''), '');
    assert.equal(getApiErrorMessage(new Error('record not found'), 'fallback'), '目标记录已不存在，请刷新页面');
    assert.equal(getApiErrorMessage({ message: 'API key not found' }, 'fallback'), '找不到这把 Key，可能已被删除');
    assert.equal(getApiErrorMessage('Invalid JSON format', 'fallback'), '请求参数格式有误，请检查填写内容');
    assert.equal(getApiErrorMessage(new Error(''), '兜底文案'), '兜底文案');
    assert.equal(getApiErrorMessage(null, '兜底文案'), '兜底文案');
    assert.equal(getApiErrorMessage({}, '兜底文案'), '兜底文案');
});

test('failed responses reject with an ApiRequestError instance carrying status and details', async () => {
    const { apiClient, ApiRequestError } = load('src/api/client.ts');
    const originalFetch = global.fetch;
    global.fetch = async () => ({
        ok: false,
        status: 409,
        statusText: 'Conflict',
        headers: { get: () => 'application/json' },
        json: async () => ({ message: 'request control unavailable', details: { request_id: 9 } }),
        text: async () => '',
    });
    try {
        await assert.rejects(apiClient.get('/protected'), (error) => {
            assert.ok(error instanceof ApiRequestError, 'callers can use instanceof instead of duck typing');
            assert.ok(error instanceof Error);
            assert.equal(error.name, 'ApiRequestError');
            assert.equal(error.code, 409);
            assert.equal(error.message, 'request control unavailable');
            assert.deepEqual(error.details, { request_id: 9 });
            return true;
        });
    } finally {
        global.fetch = originalFetch;
    }
});

test('a late 401 from the previous identity never logs out the new login', async () => {
    const { apiClient, ApiRequestError, setAuthStoreGetter } = load('src/api/client.ts');
    let token = 'token-a';
    let logouts = 0;
    setAuthStoreGetter(() => ({ token, logout: () => { logouts += 1; } }));

    const originalFetch = global.fetch;
    const originalWindow = global.window;
    let resolveFetch;
    global.window = {};
    global.fetch = () => new Promise((resolve) => { resolveFetch = resolve; });
    try {
        const pending = apiClient.get('/protected');
        assert.equal(typeof resolveFetch, 'function', 'fetch starts immediately with the captured identity');
        token = 'token-b';
        resolveFetch({
            ok: false,
            status: 401,
            statusText: 'Unauthorized',
            headers: { get: () => 'application/json' },
            json: async () => ({ message: 'Unauthorized' }),
            text: async () => '',
        });
        await assert.rejects(pending, (error) => error instanceof ApiRequestError);
        assert.equal(logouts, 0, 'the stale request must not log out the current identity');

        global.fetch = async () => ({
            ok: false,
            status: 401,
            statusText: 'Unauthorized',
            headers: { get: () => 'application/json' },
            json: async () => ({ message: 'Unauthorized' }),
            text: async () => '',
        });
        await assert.rejects(apiClient.get('/protected'));
        assert.equal(logouts, 1, 'a 401 for the current identity still logs out');
    } finally {
        global.fetch = originalFetch;
        if (originalWindow === undefined) delete global.window;
        else global.window = originalWindow;
    }
});

test('same API key after logout+relogin: stale 401 is ignored, current-session 401 still logs out', async () => {
    const {
        apiClient, ApiRequestError, setAuthStoreGetter, setViewerScopeGetter,
    } = load('src/api/client.ts');
    let token = 'sk-same-key';
    let viewer = 's_session_a';
    let logouts = 0;
    setAuthStoreGetter(() => ({ token, logout: () => { logouts += 1; } }));
    setViewerScopeGetter(() => viewer);

    const unauthorized = () => ({
        ok: false,
        status: 401,
        statusText: 'Unauthorized',
        headers: { get: () => 'application/json' },
        json: async () => ({ message: 'Unauthorized' }),
        text: async () => '',
    });

    const originalFetch = global.fetch;
    const originalWindow = global.window;
    let resolveFetch;
    global.window = {};
    global.fetch = () => new Promise((resolve) => { resolveFetch = resolve; });
    try {
        const pending = apiClient.get('/protected');
        // 登出后用同一把 Key 重新登录：token 相同，sessionId 已经换了。
        viewer = 's_session_b';
        resolveFetch(unauthorized());
        await assert.rejects(pending, (error) => error instanceof ApiRequestError);
        assert.equal(logouts, 0, 'token equal but session changed: the stale 401 must not log out');

        // 当前会话自己发出的请求收到 401：仍要正常登出。
        global.fetch = async () => unauthorized();
        await assert.rejects(apiClient.get('/protected'));
        assert.equal(logouts, 1, 'current token+session 401 still logs out');
    } finally {
        global.fetch = originalFetch;
        if (originalWindow === undefined) delete global.window;
        else global.window = originalWindow;
    }
});

test('crypto fallback and SSR media guard stay explicit without insecure random IDs', () => {
    const redteam = source('src/components/modules/prompt/RedTeamV2.tsx');
    assert.match(redteam, /typeof crypto !== ['"]undefined['"]/);
    assert.match(redteam, /typeof crypto\.randomUUID === ['"]function['"]/);
    assert.match(redteam, /crypto\.getRandomValues/);
    assert.match(redteam, /Uint8Array\(16\)/);
    assert.match(redteam, /padStart\(2, ['"]0['"]\)/);
    assert.doesNotMatch(redteam, /Math\.random/);
    assert.match(redteam, /安全随机/);
    const canvas = source('src/components/modules/access-plan/components/route-flow-canvas.tsx');
    assert.match(canvas, /typeof window === ['"]undefined['"]/);
    assert.ok(canvas.split('\n').length - Number(canvas.endsWith('\n')) <= 500);
});
