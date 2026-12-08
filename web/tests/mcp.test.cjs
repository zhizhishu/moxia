/* eslint-disable @typescript-eslint/no-require-imports */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, squash } = require('./hlwy-harness.cjs');

const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');

/** 把 MCP 页面按一份可控的 auth/stats 状态渲染出来（只 mock 掉网络与 UI 原语）。 */
function loadMcp({ user = null, isAPIKeyAuth = true, stats = { data: undefined, isLoading: false, isError: false } } = {}) {
    const runtime = createRuntime();
    const statsArgs = [];
    const jsx = (type, props) => ({ type, props });
    const module = load('src/components/modules/mcp/index.tsx', {
        react: { ...runtime.react, useSyncExternalStore: () => 'https://panel.example.com' },
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_target, name) => String(name) }),
        'next-intl': { useTranslations: () => (key) => key },
        '@/components/common/PageWrapper': ({ children }) => ({ type: 'PageWrapper', props: { children } }),
        '@/components/common/Toast': { toast: { success() {}, error() {}, warning() {}, info() {} } },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/components/ui/select': { Select: 'Select', SelectContent: 'SelectContent', SelectItem: 'SelectItem', SelectTrigger: 'SelectTrigger', SelectValue: 'SelectValue' },
        '@/components/ui/table': { Table: 'Table', TableBody: 'TableBody', TableCell: 'TableCell', TableHead: 'TableHead', TableHeader: 'TableHeader', TableRow: 'TableRow' },
        '@/api/error-message': load('src/api/error-message.ts'),
        '@/api/client': { API_BASE_URL: '.' },
        '@/api/endpoints/user': { useAuthStore: (selector) => selector({ user, isAPIKeyAuth, token: 'sk-test' }) },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [], isLoading: false }) },
        '@/api/endpoints/model': { useModelList: () => ({ data: [] }) },
        '@/api/endpoints/setting': {
            useSettingList: () => ({ data: [] }),
            useSetSetting: () => ({ mutate() {}, isPending: false }),
            SettingKey: {},
        },
        '@/api/endpoints/mcp': {
            useMCPStats: (userId, days) => { statsArgs.push([userId, days]); return stats; },
            MCP_RANGES: [1, 7, 30],
        },
    });
    return { runtime, module, statsArgs };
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
    const hooks = load('src/api/endpoints/mcp.ts', {
        '@tanstack/react-query': { useQuery: (value) => { options = value; return value; } },
        '../client': { apiClient: { get: async (url) => { calls.push(url); return { totals: {}, top_keys: [] }; } } },
    });
    hooks.useMCPStats(12);
    assert.deepEqual(options.queryKey, ['mcp', 'stats', 12, 7]);
    assert.equal(options.enabled, true);
    await options.queryFn();
    hooks.useMCPStats(12, 30);
    assert.deepEqual(options.queryKey, ['mcp', 'stats', 12, 30]);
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
    assert.match(admin, /function AdminSwitch\(\)[\s\S]*useSettingList\(\)/);
    assert.match(admin, /function AdminAdvanced\(\)[\s\S]*useModelList\(\)/);
    assert.doesNotMatch(rest, /useSettingList\(|useModelList\(|useSetSetting\(|<Switch/);
    assert.match(user, /isAdmin && <AdminSwitch \/>/);
    assert.match(user, /isAdmin && <AdminAdvanced \/>/);
    assert.match(user, /isAdmin && stats\.data && <Breakdown/);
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

test('MCP usage breakdown is tabbed; phones get wide cards, desktop keeps six columns', () => {
    const source = read('src/components/modules/mcp/index.tsx');
    // 两份六栏表不再并排：按渠道 / 按用户各一个页签，一次只渲染一份。
    assert.match(source, /const BREAKDOWN_TABS = \['byChannel', 'byUser'\] as const/);
    assert.match(source, /t\('tabs\.byChannel'\)/);
    assert.match(source, /t\('tabs\.byUser'\)/);
    assert.doesNotMatch(source, /xl:grid-cols-2/);
    // 手机卡片顺序：名称 → 次数/费用 → 图片/失败/占比；桌面表仍在。
    assert.match(source, /<ul className="space-y-2 md:hidden">/);
    assert.match(source, /<div className="hidden md:block">/);
    assert.match(source, /<p className="truncate text-sm font-medium">\{row\.name/);
    assert.ok(source.indexOf("{t('calls')} {row.calls}") < source.indexOf("{t('images')} {row.images}"), 'calls/cost come before images/failed/share');
    // 窄屏不撑破页面：卡片与表格容器都能收缩；配置代码内部横滚，不裁最后那个引号。
    assert.match(source, /const card = 'min-w-0 rounded-3xl/);
    assert.match(source, /<pre className="min-w-0 max-w-full overflow-x-auto overscroll-x-contain/);
    assert.match(source, /pr-2">\{config\(/);
    // 占比分母是全站总费用，不是 Top20 行之和；零费用不能靠最小 2% 假装非零。
    assert.match(source, /totalCost: number/);
    assert.match(source, /totalCost=\{stats\.data\.totals\.cost\}/);
    assert.match(source, /sharePercent\(cost, totalCost\)/);
    assert.doesNotMatch(source, /rows\.reduce\(/);
    assert.doesNotMatch(source, /Math\.max\(2,/);
    // 手机主开关/页签不小于 44px：范围页签不再带 data-compact。
    assert.doesNotMatch(source, /data-compact/);
    assert.match(source, /role="tab" aria-selected=\{days === range\}[\s\S]*?className=\{`min-h-11/);
    assert.match(source, /min-h-11 rounded-lg px-3 text-sm font-medium transition-colors md:min-h-8/);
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

    const userStats = { data: { totals: { calls: 3, images: 1, cost: 0, failed: 0 }, top_keys: [], top_channels: [], top_users: [] }, isLoading: false, isError: false };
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
    const adminSwitch = source.slice(source.indexOf('function AdminSwitch'), source.indexOf('/** 高级设置'));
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
    const source = read('src/components/modules/mcp/index.tsx');
    for (const match of source.matchAll(/\bt\('([a-zA-Z0-9]+)'\)/g)) {
        assert.ok(keys.includes(match[1]), `missing MCP translation: ${match[1]}`);
    }
    for (const key of ['globalOnHint', 'globalOffHint', 'keyFilledHint', 'keyMissingHint', 'usage', 'ownUsage', 'copyUrl', 'copyConfig', 'generateDescription', 'editDescription', 'statsUnavailableApiKey']) {
        assert.ok(keys.includes(key), `missing dynamic MCP translation: ${key}`);
    }
    // Track8 新增的页签文案：按渠道 / 按用户。
    for (const locale of locales) {
        assert.ok(locale.mcp.tabs?.byChannel, 'missing mcp.tabs.byChannel');
        assert.ok(locale.mcp.tabs?.byUser, 'missing mcp.tabs.byUser');
    }
});
