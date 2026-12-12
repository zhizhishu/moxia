// Run from web/: node --test tests/app-shell-guards.test.cjs
//
// App shell / 登录 / 访客面板 / 命令面板的静态与行为契约（Fix Track 5）：
//  - bootstrap 预取按「身份 + 安全路由」分轮：角色纠正 activeItem 后允许重跑，
//    任何一轮结束都必须置完成，不能再把界面永久锁在 Logo。
//  - 标题切换只做 opacity，不再用 y 位移 + overflow-hidden 裁切。
//  - 主内容宽度 max-w-6xl / xl:max-w-7xl。
//  - 命令面板上下键 clamp 到 [0, items.length - 1]，空列表固定 0。
//  - 登录错误走 getApiErrorMessage，模式按钮手机 44px、桌面紧凑。
//  - 访客面板首次加载显示 loading，只有真错误才给原因 + 退出/重试，三个
//    头部按钮手机触控区 44px，图标尺寸不变。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const source = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');
const app = source('src/components/app.tsx');
const login = source('src/components/modules/login/index.tsx');
const dashboard = source('src/components/modules/apikey-dashboard/index.tsx');
const palette = source('src/components/modules/command/command-palette.tsx');

test('bootstrap prefetch is keyed per run, reruns after route corrections and always completes', () => {
    assert.doesNotMatch(app, /bootstrapStartedRef/, 'a one-shot boolean latch is the stuck-logo bug');
    assert.match(app, /bootstrapRunRef\.current === runKey/, 'running the same key twice is a no-op');
    assert.match(app, /const safeActiveItem = \(allowed as readonly string\[\]\)\.includes\(activeItem\) \? activeItem : 'home';/);
    assert.match(app, /const runKey = isAPIKeyAuth \? 'apikey' : `\$\{user\?\.role \?\? 'guest'\}:\$\{safeActiveItem\}`;/);

    // role guard still corrects forbidden persisted routes back to home.
    assert.match(app, /if \(!\(allowed as readonly string\[\]\)\.includes\(activeItem\)\) \{\s*setActiveItem\('home'\);\s*\}/);

    // completion is unconditional in finally; cleanup releases only its own run.
    assert.match(app, /finally \{\s*\/\/[^\n]*\n\s*setBootstrapComplete\(true\);\s*\}/);
    assert.match(app, /if \(bootstrapRunRef\.current === runKey\) bootstrapRunRef\.current = null;/);
    // API Key 访客预取键必须和 useAPIKeyDashboardStats 一样带 viewer scope。
    assert.match(app, /queryKey: \['apikey', 'dashboard', 'stats', viewerScope\]/);
    assert.match(app, /queryKey: \['stats', 'total', viewerScope\]/);
    assert.match(app, /queryKey: \['users', 'list', viewerScope\]/);
    // Key 页/风控预取也带上会话 id，和 useAPIKeyList 的追加规则一致。
    assert.match(app, /queryKey: \['apikeys', 'list', \{ scope: 'mine', userID: null \}\]\.concat\(viewerScope \? \[viewerScope\] : \[\]\)/);
    assert.match(app, /queryKey: \['apikeys', 'list'\]\.concat\(viewerScope \? \[viewerScope\] : \[\]\)/);
});

test('route title transition is opacity-only and no longer clipped', () => {
    const header = app.slice(app.indexOf('<header'), app.indexOf('</header>'));
    assert.ok(header.length > 0);
    assert.doesNotMatch(header, /overflow-hidden/, 'title wrapper must not clip the entering title');
    assert.doesNotMatch(app, /y: 32 \* direction/);
    assert.doesNotMatch(app, /custom=\{direction\}/);
    const css = source('src/app/globals.css');
    assert.match(header, /key=\{activeRoute\} className="app-route-fade /);
    assert.match(css, /@keyframes app-route-fade\s*\{\s*from \{ opacity: 0; \}\s*\}/);
    assert.match(css, /animation: app-route-fade var\(--motion-enter-dur\) var\(--motion-enter-ease\)/);
    assert.match(css, /--motion-enter-dur: 220ms;/);
    assert.match(css, /@media \(prefers-reduced-motion: reduce\)\s*\{\s*\.app-route-fade \{ animation-duration: 140ms; \}/);
});

test('app shell main width widens on xl while keeping the 6xl desktop cap', () => {
    assert.match(app, /className=\{`mx-auto flex h-dvh w-full max-w-6xl min-w-0 flex-col overflow-hidden px-3 sm:px-4 md:px-6 xl:max-w-7xl /);
});

test('command palette arrow keys clamp inside the filtered list', () => {
    const mod = load('src/components/modules/command/command-palette.tsx', {
        react: require('react'),
        '@radix-ui/react-dialog': {
            Root: 'Root', Portal: 'Portal', Overlay: 'Overlay', Content: 'Content', Title: 'Title', Description: 'Description',
        },
        'lucide-react': { Compass: 'Compass', Search: 'Search' },
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/components/modules/navbar/nav-store': { useNavStore: (selector) => selector({ setActiveItem: () => {} }) },
        '@/route/config': { routesForRole: () => [] },
        '@/api/endpoints/user': { useAuthStore: (selector) => selector({ user: { role: 'admin' } }) },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/components/modules/toolbar': { useSearchStore: (selector) => selector({ setSearchTerm: () => {} }) },
        '@/components/ui/button': { buttonVariants: () => '' },
        './command-store': { useCommandStore: (selector) => selector({ open: false, setOpen: () => {}, toggle: () => {} }) },
    });

    assert.equal(mod.clampCommandHighlight(0, 0), 0, 'empty list pins highlight to 0');
    assert.equal(mod.clampCommandHighlight(3, 0), 0);
    assert.equal(mod.clampCommandHighlight(1, 3), 1);
    assert.equal(mod.clampCommandHighlight(9, 3), 2, 'down at the end clamps, never -1/off-by-one');
    assert.equal(mod.clampCommandHighlight(-4, 3), 0, 'up at the start clamps to 0');
    assert.equal(mod.clampCommandHighlight(Number.NaN, 3), 0);

    assert.match(palette, /ArrowDown[\s\S]*?clampCommandHighlight\(c \+ 1, filtered\.length\)/);
    assert.match(palette, /ArrowUp[\s\S]*?clampCommandHighlight\(c - 1, filtered\.length\)/);
});

test('login shows real localized API errors and keeps 44px mode buttons on mobile', () => {
    assert.match(login, /import \{ getApiErrorMessage \} from "@\/api\/error-message"/);
    assert.match(login, /setError\(getApiErrorMessage\(err, t\('error\.generic'\)\)\)/);
    assert.match(login, /toast\.error\(getApiErrorMessage\(err, t\('email\.sendFailed'\)\)\)/);
    const modes = login.match(/className="w-full min-w-0 min-h-11 sm:min-h-9 /g) || [];
    assert.equal(modes.length, 3, 'all three login mode buttons are 44px on mobile and compact from sm up');
    assert.doesNotMatch(login, /max-sm:min-h-0/, 'mode buttons must not opt out of the mobile hit area');
});

test('guest dashboard renders loading first and only a real error gets reason/logout/retry', () => {
    assert.match(dashboard, /const \{ data, error, isPending, isError, refetch \} = useAPIKeyDashboardStats\(\);/);
    const pendingAt = dashboard.indexOf('if (isPending)');
    const errorAt = dashboard.indexOf('if (isError || !data)');
    assert.ok(pendingAt !== -1 && errorAt > pendingAt, 'pending must be handled before the error branch');

    const errorBranch = dashboard.slice(errorAt, dashboard.indexOf('const { stats, info } = data;'));
    assert.match(errorBranch, /getApiErrorMessage\(error, t\('error'\)\)/, 'the actual error reason is shown, localized');
    assert.match(errorBranch, /onClick=\{\(\) => void refetch\(\)\}/, 'retry without a full reload');
    assert.match(errorBranch, /onClick=\{logout\}/, 'logout escape hatch');

    const header = dashboard.slice(dashboard.indexOf('<header'), dashboard.indexOf('</header>'));
    const targets = header.match(/max-sm:min-h-11 max-sm:min-w-11/g) || [];
    assert.equal(targets.length, 3, 'theme/language/logout keep 44px targets on mobile');
    assert.doesNotMatch(header, /max-sm:min-h-0/, 'header buttons no longer opt out of the 44px target');
    assert.equal((header.match(/className="size-4/g) || []).length >= 3, true, 'the three icons stay size-4');
});
