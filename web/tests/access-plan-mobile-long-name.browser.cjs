'use strict';
// Real-browser regression for the 390px mobile route list long channel names.
// Bero/Linux only; run inside a fresh container started with --network none:
//   node tests/access-plan-mobile-long-name.browser.cjs [/site | /abs/web/out]
//
// Required mounts/environment (no repo dependency, package config or install):
//   - compiled static export web/out (index.html + _next/static) mounted at /site
//     (read-only is fine), or pass its absolute path as the only argument;
//   - external Playwright package reachable via NODE_PATH and browsers via
//     PLAYWRIGHT_BROWSERS_PATH (e.g. mcr.microsoft.com/playwright:latest image).
// No network, credentials, storageState, downloads, screenshots or implicit skips:
// missing Linux/out/Playwright/browser or any failed assertion exits non-zero.
delete process.env.DEBUG; delete process.env.PWDEBUG;
process.on('unhandledRejection', () => { console.log('FAIL L3 asynchronous-handler'); process.exitCode = 1; });

const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');

const LONG_ENABLED = 'ChannelLongName'.repeat(8);
const LONG_DISABLED = 'DisabledChannelLongName'.repeat(5);
const REQUEST_MODEL = 'qa-mobile-long-name';
const UPSTREAM_A = 'upstream-' + 'longmodel'.repeat(10);
const UPSTREAM_B = 'upstream-' + 'disabledmodel'.repeat(8);

function coded(code) {
    const error = new Error('fixed');
    error.code = code;
    return error;
}
function need(ok, code) {
    if (!ok) throw coded(code || 'assertion');
}
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function until(fn, code) {
    const deadline = Date.now() + 10000;
    do {
        if (await fn()) return;
        await pause(75);
    } while (Date.now() < deadline);
    throw coded(code || 'condition');
}

const user = {
    id: 11, username: 'FixtureOwner', role: 'admin', status: 'active',
    balance: 0, monthly_limit: 0, monthly_used: 0, monthly_expire_at: 0, monthly_reset_at: 0,
    access_plan_ids: [3], default_access_plan_id: 3,
};
const metrics = {
    input_token: 0, output_token: 0, input_cost: 0, output_cost: 0,
    wait_time: 0, request_success: 0, request_failed: 0,
};

function fixture() {
    const channels = [
        {
            id: 41, name: LONG_ENABLED, enabled: true, type: 0, keys: [], base_urls: [],
            model: UPSTREAM_A, custom_model: '', selected_models: [UPSTREAM_A], discovered_models: [UPSTREAM_A],
            model_mapping: {}, model_mapping_alias_only: [], access_plan_ids: [3], stats: metrics,
        },
        {
            id: 42, name: LONG_DISABLED, enabled: false, type: 0, keys: [], base_urls: [],
            model: UPSTREAM_B, custom_model: '', selected_models: [UPSTREAM_B], discovered_models: [UPSTREAM_B],
            model_mapping: {}, model_mapping_alias_only: [], access_plan_ids: [3], stats: metrics,
        },
    ];
    const plan = {
        id: 3, enabled: true, is_default: true, slug: 'fixture-mobile-long-name',
        display_name: 'QA-Plan-MobileLongName', billing_profile_id: 1, default_multiplier: 1,
        member_channel_ids: [41, 42], billing_rules: [],
        route_targets: [
            {
                id: 1041, access_plan_id: 3, channel_id: 41, request_model: REQUEST_MODEL,
                upstream_model: UPSTREAM_A, enabled: true, mode: 3, priority: 1, priority_overridden: true,
                weight: 1, billing_model_source: 'request_model', fallback_mode: 'return_group',
            },
            {
                id: 1042, access_plan_id: 3, channel_id: 42, request_model: REQUEST_MODEL,
                upstream_model: UPSTREAM_B, enabled: true, mode: 3, priority: 2, priority_overridden: true,
                weight: 1, billing_model_source: 'request_model', fallback_mode: 'return_group',
            },
        ],
    };
    const models = [UPSTREAM_A, UPSTREAM_B].map((name) => ({ name, input: 0, output: 0, cache_read: 0, cache_write: 0 }));
    const channelModels = [
        { name: UPSTREAM_A, enabled: true, channel_id: 41, channel_name: LONG_ENABLED, channel_type: 0 },
        { name: UPSTREAM_B, enabled: true, channel_id: 42, channel_name: LONG_DISABLED, channel_type: 0 },
    ];
    return {
        plan,
        read: new Map(Object.entries({
            'user/status': user,
            'user/me': user,
            'channel/list': channels,
            'access-plan/list': [plan],
            'model/list': models,
            'model/channel': channelModels,
            'setting/list': [],
            'stats/total': metrics,
            'stats/today': metrics,
            'update/version': 'fixture',
            'user/list': [user],
            'apikey/list': [],
            'apikey/models': [],
        })),
        hits: new Set(),
        external: 0,
        bad: 0,
        pageErrors: 0,
        wsAttempts: 0,
        wsEvents: 0,
    };
}

const mime = {
    '.html': 'text/html', '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css',
    '.json': 'application/json', '.txt': 'text/plain', '.svg': 'image/svg+xml', '.png': 'image/png',
    '.webp': 'image/webp', '.ico': 'image/x-icon', '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg',
    '.woff2': 'font/woff2', '.woff': 'font/woff', '.ttf': 'font/ttf',
    '.webmanifest': 'application/manifest+json', '.wasm': 'application/wasm',
};

function staticServer(root, wire) {
    const server = http.createServer(async (req, res) => {
        const stop = (status) => { res.writeHead(status); res.end(); };
        try {
            if (req.method !== 'GET' && req.method !== 'HEAD') return stop(405);
            const self = 'http://127.0.0.1:' + req.socket.localPort;
            if (req.headers.host !== new URL(self).host) return stop(403);
            const url = new URL(req.url, self);
            const name = decodeURIComponent(url.pathname);
            if (url.origin !== self || name.startsWith('/api/') || name.includes('\\') || name.includes('\0')) return stop(403);
            const file = await fs.promises.realpath(path.resolve(root, '.' + (name === '/' ? '/index.html' : name)));
            if (!file.startsWith(root + path.sep) || !mime[path.extname(file)] || !(await fs.promises.stat(file)).isFile()) return stop(404);
            res.setHeader('Content-Type', mime[path.extname(file)]);
            res.setHeader('Cache-Control', 'no-store');
            res.setHeader('X-DNS-Prefetch-Control', 'off');
            res.setHeader('Content-Security-Policy', "default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src " + (wire.native ? "'self'" : self) + "; worker-src 'self' blob:; media-src 'none'; frame-src 'none'; object-src 'none'; form-action 'none'; base-uri 'self'");
            if (req.method === 'HEAD') return res.end();
            fs.createReadStream(file).on('error', () => res.destroy()).pipe(res);
        } catch {
            if (!res.headersSent) stop(404);
            else res.destroy();
        }
    });
    server.on('upgrade', (_req, socket) => { wire.upgrades++; socket.destroy(); });
    return server;
}

async function setup(ctx, origin, state) {
    const native = typeof ctx.routeWebSocket === 'function';
    const seen = new WeakSet();
    const watch = (page) => {
        if (seen.has(page)) return;
        seen.add(page);
        page.on('websocket', () => { state.wsEvents++; });
        page.on('pageerror', () => { state.pageErrors++; });
    };
    ctx.on('page', watch);
    if (native) {
        await ctx.routeWebSocket('**/*', (ws) => { state.external++; ws.close(); });
    } else {
        await ctx.exposeBinding('__l3WsBlocked', () => { state.wsAttempts++; });
        await ctx.addInitScript(() => {
            let attempts = 0;
            function BlockedWebSocket() {
                attempts++;
                void globalThis.__l3WsBlocked().catch(() => {});
                throw new DOMException('Offline fixture', 'SecurityError');
            }
            for (const [name, value] of Object.entries({ CONNECTING: 0, OPEN: 1, CLOSING: 2, CLOSED: 3 })) {
                Object.defineProperty(BlockedWebSocket, name, { value });
            }
            Object.defineProperty(globalThis, 'WebSocket', { value: BlockedWebSocket, writable: false, configurable: false });
            Object.defineProperty(globalThis, '__l3WsAttempts', { get: () => attempts, configurable: false });
        });
    }
    await ctx.route('**/*', async (route) => {
        const req = route.request();
        const u = new URL(req.url());
        if (u.origin !== origin) { state.external++; return route.abort(); }
        const json = (status, data) => route.fulfill({
            status, contentType: 'application/json', body: JSON.stringify({ code: status, data }),
        });
        if (!u.pathname.startsWith('/api/')) {
            if (req.method() === 'GET' || req.method() === 'HEAD') return route.continue();
            state.bad++;
            return route.abort();
        }
        const key = u.pathname.replace(/^\/api\/v1\//, '');
        if (req.method() === 'GET' && state.read.has(key)) {
            state.hits.add(key);
            return json(200, state.read.get(key));
        }
        state.bad++;
        return json(404, null);
    });
    await ctx.addInitScript(({ origin: pageOrigin, user: pageUser }) => {
        if (location.origin !== pageOrigin) return;
        localStorage.setItem('auth-storage', JSON.stringify({
            state: {
                token: null, expireAt: '2099-01-01T00:00:00Z', isAPIKeyAuth: false,
                user: pageUser, sessionId: 'qa-l3-browser-only',
            },
            version: 0,
        }));
        localStorage.setItem('nav-storage', JSON.stringify({
            state: { activeItem: 'access-plan', prevItem: null, direction: 0 }, version: 0,
        }));
    }, { origin, user });
    return { watch, native };
}

async function settled(page) {
    await page.evaluate(async () => {
        if (document.fonts) await document.fonts.ready;
        await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    });
}

function geometryError(result) {
    const code = result && typeof result.code === 'string' && /^[a-z0-9.-]{1,80}$/.test(result.code)
        ? result.code : 'unavailable';
    const parts = ['geo', code];
    for (const key of ['n', 'i', 'j', 'w', 'h', 'cw', 'ch', 'ow', 'oh', 'lines']) {
        if (result && typeof result[key] === 'number' && Number.isFinite(result[key])) {
            parts.push(key + '=' + Math.round(result[key]));
        }
    }
    const error = new Error('geo');
    error.safe = parts.join(':');
    return error;
}

async function checkGeometry(page, article) {
    const result = await article.evaluate((root, input) => {
        const px = 1.15;
        const R = (e) => e.getBoundingClientRect();
        const ri = (n) => { const v = Math.round(n); return Number.isFinite(v) ? v : 0; };
        const inside = (x, b) => x.width > 0 && x.height > 0
            && x.left >= b.left - px && x.right <= b.right + px
            && x.top >= b.top - px && x.bottom <= b.bottom + px;
        const overlap = (a, b) => Math.min(a.right, b.right) - Math.max(a.left, b.left) > px
            && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > px;
        const visible = (e) => {
            const s = getComputedStyle(e);
            const r = R(e);
            return s.display !== 'none' && s.visibility !== 'hidden' && r.width > 0 && r.height > 0;
        };
        const fail = (code, extra = {}) => {
            const out = { ok: false, code };
            for (const [key, value] of Object.entries(extra)) {
                if (typeof value === 'number' && Number.isFinite(value)) out[key] = ri(value);
            }
            return out;
        };
        const over = (x, b) => ({
            w: x.width, h: x.height, cw: b.width, ch: b.height,
            ow: Math.max(0, b.left - x.left, x.right - b.right),
            oh: Math.max(0, b.top - x.top, x.bottom - b.bottom),
        });
        const rangeRects = (e) => {
            const range = document.createRange();
            range.selectNodeContents(e);
            return [...range.getClientRects()].filter((r) => r.width > 0 && r.height > 0);
        };

        const doc = document.documentElement;
        const ar = R(root);
        if (!(ar.width > 0 && ar.height > 0)) return fail('article.box', { w: ar.width, h: ar.height });
        if (ar.left < -1 || ar.right > innerWidth + 1) {
            return fail('article.viewport', { w: ar.width, h: ar.height, ow: Math.max(0, -ar.left, ar.right - innerWidth) });
        }
        if (doc.scrollWidth > doc.clientWidth + 1) {
            return fail('document.overflow', { w: doc.scrollWidth, cw: doc.clientWidth, ow: doc.scrollWidth - doc.clientWidth });
        }
        if (root.scrollWidth > root.clientWidth + 1) {
            return fail('article.overflow', { w: root.scrollWidth, cw: root.clientWidth, ow: root.scrollWidth - root.clientWidth });
        }
        const list = root.parentElement;
        if (!list) return fail('list.missing');
        if (list.scrollWidth > list.clientWidth + 1) {
            return fail('list.overflow', { w: list.scrollWidth, cw: list.clientWidth, ow: list.scrollWidth - list.clientWidth });
        }

        const allLabels = [...root.querySelectorAll('[title]')].filter((e) => visible(e) && !e.matches('button') && e.children.length === 0);
        for (let i = 0; i < allLabels.length; i++) {
            const e = allLabels[i];
            const r = R(e);
            const p = e.parentElement;
            if (!inside(r, ar)) return fail('label.article', { i, n: allLabels.length, ...over(r, ar) });
            if (!p) return fail('label.parent.missing', { i, n: allLabels.length });
            const pr = R(p);
            if (!inside(r, pr)) return fail('label.parent', { i, n: allLabels.length, ...over(r, pr) });
            const rects = rangeRects(e);
            if (!rects.length) return fail('label.range.empty', { i, n: allLabels.length });
            for (const q of rects) {
                if (!inside(q, r)) return fail('label.range', { i, n: allLabels.length, w: r.width, h: r.height, ow: Math.max(0, r.left - q.left, q.right - r.right) });
                if (!inside(q, ar)) return fail('label.range.article', { i, n: allLabels.length, w: q.width, h: q.height });
            }
        }

        const buttons = [...root.querySelectorAll('button')].filter(visible);
        if (buttons.length !== 5) return fail('buttons.count', { n: buttons.length });
        for (let i = 0; i < buttons.length; i++) {
            const b = buttons[i];
            const r = R(b);
            const p = b.parentElement;
            if (r.width < 43.5 || r.height < 43.5) return fail('button.size', { i, n: buttons.length, w: r.width, h: r.height });
            if (!p) return fail('button.parent.missing', { i, n: buttons.length });
            const pr = R(p);
            if (!inside(r, pr)) return fail('button.parent', { i, n: buttons.length, ...over(r, pr) });
            if (!inside(r, ar)) return fail('button.article', { i, n: buttons.length, ...over(r, ar) });
            if (b.scrollWidth > b.clientWidth + 1) {
                return fail('button.content.overflow', { i, n: buttons.length, w: b.scrollWidth, cw: b.clientWidth, ow: b.scrollWidth - b.clientWidth });
            }
            for (let j = i + 1; j < buttons.length; j++) {
                const c = R(buttons[j]);
                if (overlap(r, c)) {
                    return fail('button.overlap', {
                        i, j, n: buttons.length,
                        ow: Math.min(r.right, c.right) - Math.max(r.left, c.left),
                        oh: Math.min(r.bottom, c.bottom) - Math.max(r.top, c.top),
                    });
                }
            }
        }

        for (const name of input.names) {
            const matches = [...root.querySelectorAll('span[title]')].filter((e) => e.getAttribute('title') === name && e.textContent === name);
            if (matches.length !== 1) return fail('channel.count', { n: matches.length });
            const span = matches[0];
            if (!visible(span)) return fail('channel.visible');
            const sr = R(span);
            const cs = getComputedStyle(span);
            if (!inside(sr, ar)) return fail('channel.article', over(sr, ar));
            const nameRow = span.parentElement;
            if (!nameRow) return fail('channel.row.missing');
            const nr = R(nameRow);
            if (!inside(sr, nr)) return fail('channel.parent', over(sr, nr));
            if (nameRow.scrollWidth > nameRow.clientWidth + 1) {
                return fail('channel.parent.overflow', { w: nameRow.scrollWidth, cw: nameRow.clientWidth, ow: nameRow.scrollWidth - nameRow.clientWidth });
            }
            const content = nameRow.parentElement;
            if (!content) return fail('channel.content.missing');
            const cr = R(content);
            if (!inside(sr, cr)) return fail('channel.content', over(sr, cr));
            if (content.scrollWidth > content.clientWidth + 1) {
                return fail('channel.content.overflow', { w: content.scrollWidth, cw: content.clientWidth, ow: content.scrollWidth - content.clientWidth });
            }
            let row = content.parentElement;
            while (row && row !== root && !row.querySelector('button')) row = row.parentElement;
            if (!row || row === root) return fail('channel.target-row.missing');
            const rr = R(row);
            if (!inside(sr, rr)) return fail('channel.target-row', over(sr, rr));
            if (row.scrollWidth > row.clientWidth + 1) {
                return fail('channel.target-row.overflow', { w: row.scrollWidth, cw: row.clientWidth, ow: row.scrollWidth - row.clientWidth });
            }
            if (cs.textOverflow === 'ellipsis' || cs.whiteSpace === 'nowrap' || cs.whiteSpace === 'pre'
                || cs.overflowX === 'hidden' || cs.overflowY === 'hidden'
                || (cs.webkitLineClamp && cs.webkitLineClamp !== 'none')) return fail('channel.clipped');
            if (span.scrollWidth > span.clientWidth + 1 || span.scrollHeight > span.clientHeight + 2) {
                return fail('channel.self-overflow', {
                    w: span.scrollWidth, cw: span.clientWidth, ow: Math.max(0, span.scrollWidth - span.clientWidth),
                    h: span.scrollHeight, ch: span.clientHeight,
                });
            }
            const rects = rangeRects(span);
            if (!rects.length) return fail('channel.range.empty');
            for (const q of rects) {
                if (!inside(q, sr)) {
                    return fail('channel.range.box', {
                        w: sr.width, h: sr.height,
                        ow: Math.max(0, sr.left - q.left, q.right - sr.right),
                        oh: Math.max(0, sr.top - q.top, q.bottom - sr.bottom),
                    });
                }
                if (!inside(q, ar)) return fail('channel.range.article', { w: q.width, h: q.height });
            }
            const lineTops = new Set(rects.map((q) => Math.round(q.top))).size;
            const lh = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.2;
            if (rects.length < 2 || lineTops < 2 || sr.height < lh * 1.5) {
                return fail('channel.multiline', { n: rects.length, lines: lineTops, w: sr.width, h: sr.height });
            }
            const rowButtons = [...row.querySelectorAll('button')].filter(visible);
            if (rowButtons.length !== 2) return fail('row.buttons.count', { n: rowButtons.length });
            for (let i = 0; i < rowButtons.length; i++) {
                const br = R(rowButtons[i]);
                if (!inside(br, rr)) return fail('row.button.bounds', { i, n: rowButtons.length, ...over(br, rr) });
                if (overlap(sr, br)) {
                    return fail('channel.button.overlap', {
                        i,
                        ow: Math.min(sr.right, br.right) - Math.max(sr.left, br.left),
                        oh: Math.min(sr.bottom, br.bottom) - Math.max(sr.top, br.top),
                    });
                }
            }
            const badges = [...row.querySelectorAll('[data-slot="badge"]')].filter((e) => e.textContent === '已停用');
            const expectDisabled = name === input.disabledName;
            if (badges.length !== (expectDisabled ? 1 : 0)) return fail('badge.count', { n: badges.length });
            if (expectDisabled) {
                const badge = badges[0];
                const br = R(badge);
                if (!visible(badge)) return fail('badge.visible');
                if (!inside(br, rr) || !inside(br, ar)) return fail('badge.bounds', over(br, rr));
                if (badge.scrollWidth > badge.clientWidth + 1) {
                    return fail('badge.overflow', { w: badge.scrollWidth, cw: badge.clientWidth, ow: badge.scrollWidth - badge.clientWidth });
                }
                if (overlap(sr, br)) {
                    return fail('badge.channel.overlap', {
                        ow: Math.min(sr.right, br.right) - Math.max(sr.left, br.left),
                        oh: Math.min(sr.bottom, br.bottom) - Math.max(sr.top, br.top),
                    });
                }
                for (const b of buttons) {
                    const r = R(b);
                    if (overlap(br, r)) {
                        return fail('badge.button.overlap', {
                            ow: Math.min(br.right, r.right) - Math.max(br.left, r.left),
                            oh: Math.min(br.bottom, r.bottom) - Math.max(br.top, r.top),
                        });
                    }
                }
                const badgeRects = rangeRects(badge);
                if (!badgeRects.length) return fail('badge.range.empty');
                for (const q of badgeRects) {
                    if (!inside(q, br)) return fail('badge.range', { w: br.width, h: br.height });
                }
            }
            for (const b of buttons) {
                const br = R(b);
                if (overlap(sr, br)) {
                    return fail('button.channel.overlap', {
                        ow: Math.min(sr.right, br.right) - Math.max(sr.left, br.left),
                        oh: Math.min(sr.bottom, br.bottom) - Math.max(sr.top, br.top),
                    });
                }
            }
        }
        return { ok: true };
    }, { names: [LONG_ENABLED, LONG_DISABLED], disabledName: LONG_DISABLED });
    if (!result || result.ok !== true) throw geometryError(result);
}

async function exercise(page, origin, state, guard) {
    const search = page.getByPlaceholder('搜模型或渠道…', { exact: true });
    const section = search.locator('xpath=ancestor::section[1]');
    const list = section.locator('[aria-label="模型路由"] article');
    const entry = await page.goto(origin, { waitUntil: 'domcontentloaded' });
    need(entry && entry.status() === 200 && new URL(entry.url()).origin === origin, 'entry');
    const policy = await entry.headerValue('content-security-policy');
    const connects = (policy || '').split(';').map((x) => x.trim()).filter((x) => /^connect-src(?:\s|$)/i.test(x));
    need(connects.length === 1 && connects[0] === 'connect-src ' + (guard.native ? "'self'" : origin), 'csp');
    if (!guard.native) {
        need(await page.evaluate(() => typeof globalThis.__l3WsBlocked === 'function'
            && globalThis.__l3WsAttempts === 0
            && !Object.getOwnPropertyDescriptor(globalThis, 'WebSocket').writable), 'ws-guard');
    }
    await until(() => state.hits.has('user/status'), 'status-read');
    await until(() => ['channel/list', 'access-plan/list', 'model/list', 'model/channel'].every((key) => state.hits.has(key)), 'plan-reads');
    await search.waitFor({ state: 'visible' });
    await until(async () => await list.count() === 1, 'article-count');
    const article = list.first();
    await article.getByTitle(LONG_ENABLED, { exact: true }).waitFor({ state: 'visible' });
    await article.getByTitle(LONG_DISABLED, { exact: true }).waitFor({ state: 'visible' });
    await settled(page);
    await checkGeometry(page, article);
    need(await article.getByRole('button', { name: '编辑', exact: true }).count() === 1, 'quick-edit-button');
    need(await article.getByRole('button', { name: '往前', exact: true }).count() === 2, 'move-up-buttons');
    need(await article.getByRole('button', { name: '往后', exact: true }).count() === 2, 'move-down-buttons');
    await settled(page);
    need(state.external === 0 && state.bad === 0 && state.pageErrors === 0
        && state.wsAttempts === 0 && state.wsEvents === 0, 'isolation');
    if (!guard.native) need(await page.evaluate(() => globalThis.__l3WsAttempts === 0), 'ws-attempts');
}

function diagnosticCounts(state) {
    return [
        'page-error-count', state.pageErrors,
        'external-count', state.external,
        'rejected-write-count', state.bad,
        'ws-attempt-count', state.wsAttempts,
        'ws-event-count', state.wsEvents,
    ];
}

async function main() {
    let phase = 'linux-required';
    let srv;
    try {
        need(process.platform === 'linux', 'linux-required');
        phase = 'network-namespace-loopback-only';
        const interfaces = await fs.promises.readdir('/sys/class/net');
        need(interfaces.length === 1 && interfaces[0] === 'lo', 'network-namespace');
        phase = 'arguments';
        const args = process.argv.slice(2);
        need(args.length <= 1, 'arguments');
        const chosen = args[0] || '/site';
        phase = 'compiled-web-out';
        let root;
        try {
            root = await fs.promises.realpath(chosen);
            need(root !== path.parse(root).root
                && fs.statSync(path.join(root, 'index.html')).isFile()
                && fs.statSync(path.join(root, '_next/static')).isDirectory(), 'compiled-web-out');
        } catch (error) {
            if (error && error.code === 'compiled-web-out') throw error;
            throw coded('compiled-web-out');
        }
        phase = 'existing-playwright';
        let playwright;
        try {
            playwright = require('playwright');
        } catch {
            throw coded('existing-playwright');
        }
        const { chromium, webkit } = playwright;
        phase = 'loopback-listen';
        const wire = { upgrades: 0, native: false };
        srv = staticServer(root, wire);
        await new Promise((resolve, reject) => {
            srv.once('error', reject);
            srv.listen(0, '127.0.0.1', resolve);
        });
        const origin = 'http://127.0.0.1:' + srv.address().port;
        let fail = 0;
        let total = 0;
        for (const [kind, engine] of Object.entries({ chromium, webkit })) {
            total++;
            const id = 'L3 ' + kind + ' 390x844';
            const state = fixture();
            const upgradeStart = wire.upgrades;
            let browser;
            let ctx;
            let page;
            let problems = 0;
            let enginePhase = 'browser-launch';
            try {
                browser = await engine.launch({ headless: true });
                enginePhase = 'context';
                ctx = await browser.newContext({
                    viewport: { width: 390, height: 844 },
                    locale: 'zh-CN',
                    hasTouch: true,
                    isMobile: true,
                    serviceWorkers: 'block',
                    reducedMotion: 'reduce',
                    acceptDownloads: false,
                });
                ctx.setDefaultTimeout(10000);
                ctx.setDefaultNavigationTimeout(22000);
                enginePhase = 'request-isolation';
                wire.native = false;
                const guard = await setup(ctx, origin, state);
                wire.native = guard.native;
                enginePhase = 'page-create';
                page = await ctx.newPage();
                guard.watch(page);
                enginePhase = 'mobile-long-name';
                await exercise(page, origin, state, guard);
            } catch (error) {
                problems++;
                const safe = error && typeof error.safe === 'string' && /^[a-z0-9.:=_-]{1,240}$/i.test(error.safe)
                    ? error.safe
                    : (error && typeof error.code === 'string' && /^[a-z0-9.-]{1,80}$/.test(error.code) ? error.code : 'unavailable');
                console.log('FAIL', id, enginePhase, safe, ...diagnosticCounts(state));
            } finally {
                if (ctx) {
                    try { await ctx.close(); } catch { problems++; console.log('FAIL', id, 'context-close'); }
                }
                if (browser) {
                    try { await browser.close(); } catch { problems++; console.log('FAIL', id, 'browser-close'); }
                }
            }
            if (state.external || state.bad || state.wsAttempts || state.wsEvents || state.pageErrors || wire.upgrades !== upgradeStart) {
                problems++;
                console.log('FAIL', id, 'isolation-final-counts', ...diagnosticCounts(state), 'upgrade-count', wire.upgrades - upgradeStart);
            }
            if (problems) fail++;
            else console.log('PASS', id, 'mobile-long-name-layout');
        }
        phase = 'matrix-complete';
        need(total === 2, 'matrix-complete');
        console.log('L3 MATRIX', (total - fail) + '/' + total, 'configured UI only; no live routing, physical-device or visual approval');
        if (fail) process.exitCode = 1;
    } catch (error) {
        const safe = error && typeof error.code === 'string' && /^[a-z0-9.-]{1,80}$/.test(error.code)
            ? error.code
            : (error && typeof error.safe === 'string' && /^[a-z0-9.:=_-]{1,240}$/i.test(error.safe) ? error.safe : 'unavailable');
        console.log('FAIL', 'L3', 'setup', phase, safe);
        process.exitCode = 1;
    } finally {
        if (srv && srv.listening) await new Promise((resolve) => { srv.close(resolve); srv.closeIdleConnections?.(); });
    }
}

main().catch(() => { console.log('FAIL L3 teardown'); process.exitCode = 1; });
