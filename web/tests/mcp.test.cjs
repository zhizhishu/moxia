/* eslint-disable @typescript-eslint/no-require-imports */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, squash, findElement } = require('./hlwy-harness.cjs');

const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');

/** 把 MCP 页面按一份可控的 auth/stats 状态渲染出来（只 mock 掉网络与 UI 原语）。 */
function loadMcp({ modelNames = [], defaultModel = "", user = null, isAPIKeyAuth = true, stats = { data: undefined, isLoading: false, isError: false } } = {}) {
    const runtime = createRuntime();
    const statsArgs = [];
    const navigation = {};
    const jsx = (type, props) => ({ type, props });
    const module = load('src/components/modules/mcp/index.tsx', {
        react: { ...runtime.react, useSyncExternalStore: () => 'https://panel.example.com' },
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_target, name) => String(name) }),
        'next-intl': {
            useTranslations: () => (key) => key,
            useLocale: () => 'en',
            useNow: () => new Date(1800000000000),
            useFormatter: () => ({ relativeTime: () => 'recently' }),
        },
        '../log/Item': { LogCard: 'LogCard' },
        '../navbar/nav-store': { useNavStore: { getState: () => ({ setActiveItem: id => { navigation.page = id; } }) } },
        '../log/log-preset': { useLogPresetStore: { getState: () => ({ setPreset: p => { navigation.preset = p; } }) } },
        '@/api/endpoints/log-severity': load('src/api/endpoints/log-severity.ts'),
        '@/components/common/PageWrapper': ({ children }) => ({ type: 'PageWrapper', props: { children } }),
        '@/components/common/Toast': { toast: { success() {}, error() {}, warning() {}, info() {} } },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/components/ui/select': { Select: 'Select', SelectContent: 'SelectContent', SelectItem: 'SelectItem', SelectTrigger: 'SelectTrigger', SelectValue: 'SelectValue' },
        '@/api/error-message': load('src/api/error-message.ts'),
        '@/api/client': { API_BASE_URL: '.' },
        '@/api/endpoints/user': { useAuthStore: (selector) => selector({ user, isAPIKeyAuth, token: 'sk-test' }) },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [], isLoading: false }) },
        '@/api/endpoints/model': { useModelList: () => ({ data: modelNames.map(name => ({name})) }) },
        '@/api/endpoints/setting': {
            useSettingList: () => ({ data: [{key:'mcp_default_model',value:defaultModel}] }),
            useSetSetting: () => ({ mutate() {}, isPending: false }),
            SettingKey: {MCPDefaultModel:'mcp_default_model'},
        },
        '@/api/endpoints/mcp': {
            useMCPStats: (userId, days) => { statsArgs.push([userId, days]); return stats; },
            MCP_RANGES: [1, 7, 30],
        },
    });
    return { runtime, module, statsArgs, navigation };
}

test('MCP navigation is available to admin and normal users', () => {
    const config = load('src/route/config.tsx', {
        react: { lazy: () => ({}) },
        'lucide-react': new Proxy({}, { get: (_target, name) => ({ displayName: String(name) }) }),
        './lazy-with-preload': { lazyWithPreload: (factory) => ({ preload: factory }) },
    });
    for (const role of ['admin', 'user']) {
        assert.ok(config.routesForRole(role).some((route) => route.id === 'mcp'));
    }
});

test('MCP usage query is identity-scoped, ranged, and uses the real endpoint', async () => {
    let options;
    const calls = [];
    const keepPreviousData = previous => previous;
    const hooks = load('src/api/endpoints/mcp.ts', {
        '@tanstack/react-query': { keepPreviousData, useQuery: (value) => { options = value; return value; } },
        '../client': { apiClient: { get: async (url) => { calls.push(url); return { totals: {}, top_keys: [] }; } } },
    });
    hooks.useMCPStats(12, undefined, 'scope');
    assert.equal(options.placeholderData, keepPreviousData);
    assert.deepEqual(options.queryKey, ['mcp', 'stats', 12, 7, 'scope']);
    assert.equal(options.enabled, true);
    await options.queryFn();
    hooks.useMCPStats(12, 30, 'scope');
    assert.deepEqual(options.queryKey, ['mcp', 'stats', 12, 30, 'scope']);
    await options.queryFn();
    assert.deepEqual(calls, ['/api/v1/mcp/stats?days=7', '/api/v1/mcp/stats?days=30']);
    assert.deepEqual([...hooks.MCP_RANGES], [1, 7, 30]);
    hooks.useMCPStats(undefined);
    assert.equal(options.enabled, false);
});

test('MCP settings hooks stay in admin-only components', () => {
    const source = read('src/components/modules/mcp/index.tsx');
    const [admin, rest] = source.split('/** 选当前账号自己的 Key');
    const user = rest.split('export function MCP()')[1];
    assert.match(admin, /function AdminSettings\(\)[\s\S]*useSettingList\(\)[\s\S]*useModelList\(\)/);
    assert.doesNotMatch(rest, /useSettingList\(|useModelList\(|useSetSetting\(|<Switch/);
    assert.match(user, /isAdmin && <AdminSettings \/>/);
    assert.doesNotMatch(source + read('src/api/endpoints/setting.ts'), /AdminAdvanced|MCPGenerateEnabled|MCPEditEnabled|mcp_tool_(generate|edit)_enabled/);
    assert.match(source, /window.location.origin/);
    assert.match(user, /stats\.isLoading/);
    assert.match(user, /stats\.isError/);
    assert.match(user, /statsUnavailableApiKey/);
    // 任何没有 user.id 的会话（API Key 登录、认证未完成）都必须解释为什么没有统计，
    // 不能留一张空白卡；不再只在 isAPIKeyAuth 时提示。
    assert.match(user, /const statsUnavailable = !user\?\.id/);
    assert.match(user, /statsUnavailable \? <p className="text-sm text-muted-foreground">\{t\('statsUnavailableApiKey'\)\}<\/p>/);
    assert.doesNotMatch(source, /demo-key|oct\.example\.com/);
});

test('MCP copied URL follows the API base URL instead of assuming same-origin', () => {
    const { mcpEndpointBase, mcpServerUrl } = load('src/components/modules/mcp/endpoint-url.ts', {});
    // 默认 `.`（同源）：用当前页面 origin。
    assert.equal(mcpEndpointBase('https://panel.example.com', '.'), 'https://panel.example.com');
    assert.equal(mcpServerUrl('https://panel.example.com', '.'), 'https://panel.example.com/mcp');
    assert.equal(mcpServerUrl('https://panel.example.com', ''), 'https://panel.example.com/mcp');
    assert.equal(mcpServerUrl('https://panel.example.com', './'), 'https://panel.example.com/mcp');
    // 反代前缀必须原样保留；单独的 `/` 只是根。
    assert.equal(mcpServerUrl('https://panel.example.com', '/gateway/'), 'https://panel.example.com/gateway/mcp');
    assert.equal(mcpServerUrl('https://panel.example.com', 'gateway'), 'https://panel.example.com/gateway/mcp');
    assert.equal(mcpServerUrl('https://panel.example.com', './api'), 'https://panel.example.com/api/mcp');
    assert.equal(mcpServerUrl('https://panel.example.com', '/'), 'https://panel.example.com/mcp');
    // 前后端分域：复制后端地址，不能把面板域名拼进去。
    assert.equal(mcpEndpointBase('https://panel.example.com', 'https://api.example.com'), 'https://api.example.com');
    assert.equal(mcpServerUrl('https://panel.example.com', 'https://api.example.com/v1'), 'https://api.example.com/v1/mcp');
    // 服务端渲染阶段没有 origin：算不出来就返回空串，复制按钮保持禁用。
    assert.equal(mcpServerUrl('', '.'), '');
    assert.equal(mcpServerUrl('', 'https://api.example.com'), 'https://api.example.com/mcp');
});

function fixture(extra = {}) {
    const totals = { calls: 4, images: 3, cost: 2, failed: 1 };
    const row = { ...totals, last_client: 'moxia-mcp/1.0 SampleClient', last_used_at: 1799999900 };
    return { data: {
        totals, prev_totals: { calls: 2, images: 1, cost: 1, failed: 0 },
        bucket: 'day', starts: [1799395200, 1799481600], series: [1, 3], failed_series: [0, 1],
        top_keys: [{ ...row, api_key_id: 5, name: 'Office' }],
        top_users: [{ ...row, user_id: 7, name: 'Sam', last_api_key_id: 5, last_api_key_name: 'Office',
            tools: ['generate_image', 'edit_image', 'list_image_models'].map(tool => ({ ...totals, tool })) }],
        top_channels: [{ ...totals, channel_id: 3, name: 'Private Lane' }],
        failures: [], recent: [], ...extra,
    } };
}

test('user-first, per-tool disclosure, failure segments and exact-window log jump', () => {
    const h = loadMcp({ user: { id: 1, role: 'admin' }, isAPIKeyAuth: false, stats: fixture() });
    const render = () => h.runtime.render(h.module.MCP);
    const tree = render();
    const body = squash(tree);
    assert.ok(body.indexOf('tabs.byUser') < body.indexOf('tabs.byChannel'));
    assert.match(body, /Sam.*recently.*Office · SampleClient/);
    assert.doesNotMatch(body, /moxia-mcp\/1\.0|Private Lane|failures/);
    assert.match(body, /vsPrevious.*\+2/);
    const failed = findElement(tree, n => n.props?.className?.includes('bg-destructive'));
    assert.ok(Math.abs(parseFloat(failed.props.style.height) - 100 / 3) < 0.001);
    findElement(tree, n => n.type === 'button' && squash(n).includes('Sam')).props.onClick();
    const expanded = render();
    assert.match(squash(findElement(expanded, n => n.props?.inert === false && squash(n).includes('list_image_models'))),
        /generate_image.*edit_image.*list_image_models/);
    findElement(tree, n => n.type === 'button' && squash(n) === 'viewUserLogs').props.onClick();
    assert.equal(h.navigation.page, 'log');
    assert.equal(h.navigation.preset.requestSource, 'mcp');
    assert.equal(h.navigation.preset.userId, 7);
    assert.equal(h.navigation.preset.startTime, 1799395200);
    assert.equal(h.navigation.preset.endTime, 1799395200 + 2 * 86400 - 1);
    findElement(tree, n => n.type === 'button' && squash(n) === 'tabs.byChannel').props.onClick();
    assert.match(squash(render()), /Private Lane/);
});

test('personal usage hides admin columns and opens the shared detail, errors grouped only when present', () => {
    const log = { id: 10, time: 1799999900, request_endpoint: 'mcp_list_image_models', user_name: 'Private User',
        channel: 8, channel_name: 'Private Lane', use_time: 5, cost: 0, error_code: 'bad_request' };
    const stats = fixture({ recent: [log], failures: [
        { tool: 'generate_image', error: 'Limit reached', count: 3, last_at: log.time, sample_log_id: 8 },
    ] });
    const h = loadMcp({ user: { id: 7, role: 'user' }, isAPIKeyAuth: false, stats });
    const tree = h.runtime.render(h.module.MCP);
    const body = squash(tree);
    assert.doesNotMatch(body, /tabs\.by|Private User|Private Lane|viewUserLogs|globalEnabled/);
    assert.match(body, /failures.*Limit reached.*×3/);
    findElement(tree, n => n.type === 'button' && n.props['aria-haspopup'] === 'dialog').props.onClick();
    const detail = findElement(h.runtime.render(h.module.MCP), n => n.type === 'LogCard');
    assert.equal(detail.props.detailOnly, true);
    assert.equal(detail.props.log, log);
    findElement(tree, n => n.type === 'button' && squash(n) === 'viewAll').props.onClick();
    assert.equal(h.navigation.preset.requestSource, 'mcp');
    assert.equal(h.navigation.preset.userId, undefined);
});

test('MCP headers stay compact, preserve masked JSON and use the full cost denominator', () => {
    const source = read('src/components/modules/mcp/index.tsx');
    const rows = read('src/components/modules/mcp/mcp-breakdown.tsx');
    assert.match(rows, /const BREAKDOWN_TABS = \['byUser', 'byChannel'\] as const/);
    assert.match(rows, /sharePercent\(cost, totalCost\)/);
    assert.match(rows, /totalCost=\{data\.totals\.cost\}/);
    assert.match(rows, /group-hover:opacity-100 focus-visible:opacity-100/);
    assert.match(source, /<pre className="min-w-0 max-w-full overflow-x-auto overscroll-x-contain/);
    assert.match(source, /pr-2">\{config\(/);
    assert.doesNotMatch(source, /data-compact/);
    assert.match(source, /role="tab" aria-selected=\{days === range\}[\s\S]*?min-h-11/);
});

test('MCP share uses the site-wide total, keeps zero at zero and caps at 100', () => {
    const { sharePercent } = load('src/components/modules/mcp/breakdown-share.ts', {});
    assert.equal(sharePercent(10, 100), 10);
    assert.equal(sharePercent(50, 100), 50);
    assert.equal(sharePercent(150, 100), 100, 'dirty data never draws past the bar');
    assert.equal(sharePercent(-5, 100), 0);
    assert.equal(sharePercent(0, 100), 0, 'zero cost stays 0%, not a fake minimum');
    assert.equal(sharePercent(10, 0), 0, 'no denominator, no percent');
    assert.equal(sharePercent(Number.NaN, 100), 0);
});

test('MCP explains the usage gap for any session without a user id', () => {
    const apiKey = loadMcp({ user: null, isAPIKeyAuth: true });
    const apiKeyBody = squash(apiKey.runtime.render(apiKey.module.MCP, {}));
    assert.match(apiKeyBody, /statsUnavailableApiKey/);
    assert.deepEqual(apiKey.statsArgs[0], [undefined, 7], 'identity-scoped stats stay disabled without an id');

    const noUser = loadMcp({ user: null, isAPIKeyAuth: false });
    assert.match(squash(noUser.runtime.render(noUser.module.MCP, {})), /statsUnavailableApiKey/);

    const userStats = fixture();
    const normal = loadMcp({ user: { id: 5, role: 'user' }, isAPIKeyAuth: false, stats: userStats });
    const normalBody = squash(normal.runtime.render(normal.module.MCP, {}));
    assert.equal(normalBody.includes('statsUnavailableApiKey'), false);
    assert.deepEqual(normal.statsArgs[0], [5, 7]);
});

test('MCP global enable failure surfaces the real API error', () => {
    const source = read('src/components/modules/mcp/index.tsx');
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message'/);
    assert.match(source, /import \{ API_BASE_URL \} from '@\/api\/client'/);
    assert.match(source, /const url = mcpServerUrl\(origin, API_BASE_URL\)/);
    const adminSwitch = source.slice(source.indexOf('function AdminSettings'), source.indexOf('/** 选当前账号'));
    assert.match(adminSwitch, /onError: \(error\) => toast\.error\(t\('settingsError'\), \{ description: getApiErrorMessage\(error\) \}\)/);
});

test('MCP config auto-fills the caller key but only shows it masked', () => {
    const source = read('src/components/modules/mcp/index.tsx');
    const user = source.split('export function MCP()')[1];
    assert.match(source, /const PLACEHOLDER_KEY = 'sk-moxia-xxxxxxxx'/);
    // 配置里的服务名跟着品牌走；贴进客户端的是 mcpServers.moxia。
    assert.match(source, /mcpServers: \{ moxia: \{ url, headers/);
    // API Key 登录直接用当前 token；网页账号登录才挂 KeyPicker（不对 API Key 会话调用列表接口）。
    assert.match(user, /\(isAPIKeyAuth \? token : picked\) \|\| PLACEHOLDER_KEY/);
    assert.match(user, /!isAPIKeyAuth && user && <KeyPicker/);
    assert.match(source, /function KeyPicker[\s\S]*useAPIKeyList\(\)[\s\S]*key\.enabled/);
    // 复制的是完整 Key，页面展示的是掩码。
    assert.match(user, /config\(apiKey\)/);
    assert.match(user, /maskKey\(apiKey\)/);
});

test('MCP locale keys are complete in all three languages', () => {
    const locales = ['zh_hans', 'zh_hant', 'en'].map((name) => JSON.parse(read(`public/locale/${name}.json`)));
    const keys = Object.keys(locales[0].mcp).sort();
    for (const locale of locales) {
        assert.equal(locale.navbar.mcp, 'MCP');
        assert.deepEqual(Object.keys(locale.mcp).sort(), keys);
        assert.ok(Object.values(locale.mcp).filter((value) => typeof value === 'string').every((value) => value.length > 0));
    }
    const source = ['index', 'mcp-recent', 'mcp-overview', 'mcp-breakdown']
        .map(file => read('src/components/modules/mcp/' + file + '.tsx')).join('\n');
    for (const match of source.matchAll(/\bt\('([a-zA-Z0-9]+)'\)/g)) {
        assert.ok(keys.includes(match[1]), `missing MCP translation: ${match[1]}`);
    }
    for (const old of ['advanced', 'advancedHint', 'generateName', 'generateDescription', 'editName', 'editDescription', 'usageDelay']) {
        assert.equal(keys.includes(old), false);
    }
    for (const key of ['calls', 'images', 'cost', 'failed', 'usage', 'ownUsage', 'copyUrl', 'copyConfig', 'statsUnavailableApiKey']) {
        assert.ok(keys.includes(key), `missing dynamic MCP translation: ${key}`);
    }
    // Track8 新增的页签文案：按渠道 / 按用户。
    for (const locale of locales) {
        assert.ok(locale.mcp.tabs?.byChannel, 'missing mcp.tabs.byChannel');
        assert.ok(locale.mcp.tabs?.byUser, 'missing mcp.tabs.byUser');
    }
});

test('MCP admin picker prioritizes image candidates while retaining a custom default', () => {
    const h = loadMcp({user:{id:1,role:'admin'}, defaultModel:'z-private', modelNames:['chat','gpt-image-2','gemini-nano-banana-3','gpt-image-2.6-flare']});
    const tree=h.runtime.render(h.module.MCP, {});
    const pick=findElement(tree, node => node.type === 'Select' && node.props.value === 'z-private');
    assert.ok(pick);
    const options=squash(findElement(pick, node => node.type === 'SelectContent'));
    for (const name of ['chat','z-private','gpt-image-2','gemini-nano-banana-3','gpt-image-2.6-flare']) assert.ok(options.includes(name));
    assert.ok(options.indexOf('gemini-nano-banana-3') < options.indexOf('gpt-image-2.6-flare'));
    assert.ok(options.indexOf('gpt-image-2.6-flare') < options.indexOf('chat'));
});
