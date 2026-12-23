// Run from web/: node --test tests/log-live-caller-and-expand.test.cjs
// (also picked up by `npm test` -> node --test tests/*.test.cjs)
//
// Track 21「实时」标签：身份段（用户名 / Key 名）的展示与筛选选项、行内布局与展开测量。
// 断言跑的是真组件/真函数（只把 React hook 边界与传输层换成可控实现），不是正则猜实现。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.resolve(__dirname, '..');
const LOG_DIR = 'src/components/modules/log';
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

const jsx = (type, props) => ({ type, props: props ?? {} });
const jsxRuntime = { jsx, jsxs: jsx, jsxDEV: jsx, Fragment: 'Fragment' };
const classNameOf = (node) => String(node?.props?.className ?? '');
const hasToken = (className, token) =>
    new RegExp(`(^|\\s)${token.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(\\s|$)`).test(className);

function childElements(node) {
    const children = node?.props?.children;
    if (children === undefined || children === null || typeof children === 'boolean') return [];
    return (Array.isArray(children) ? children.flat(Infinity) : [children]).filter((child) => child !== null && child !== undefined && typeof child !== 'boolean');
}
function findAll(node, predicate) {
    const hits = [];
    const visit = (current) => {
        if (Array.isArray(current)) { current.forEach(visit); return; }
        if (!current || typeof current !== 'object') return;
        if (predicate(current)) hits.push(current);
        childElements(current).forEach(visit);
    };
    visit(node);
    return hits;
}
function collectText(node) {
    const out = [];
    const visit = (current) => {
        if (typeof current === 'string' || typeof current === 'number') { out.push(String(current)); return; }
        if (Array.isArray(current)) { current.forEach(visit); return; }
        if (current && typeof current === 'object') childElements(current).forEach(visit);
    };
    visit(node);
    return out;
}
// 翻译器把「命名空间 + 键 + 插值」原样拼出来：断言锁死用的是哪个已有键、传了什么值。
const translator = (namespace) => (key, values) => (values === undefined
    ? `${namespace}.${key}`
    : `${namespace}.${key}(${Object.entries(values).map(([name, value]) => `${name}=${value}`).join(',')})`);

const rowOptions = (isAdmin, onToggle) => ({
    abortingIDs: new Set(), rescuingIDs: new Set(), isAdmin, onToggle,
    t: translator('log.live'), tLog: translator('log'),
    abortRunning: async () => {}, rescueRunning: async () => {},
});
const runningState = (overrides = {}) => ({
    id: 42, status: 'running', started_at: '2024-01-01T00:00:00.000Z',
    model: 'claude-sonnet-4-5-20250929-variant-0', endpoint: 'chat_completions',
    round: 1, sending: true, rescuable: false,
    ...overrides,
});
function renderRow(state, { isAdmin = true, onToggle } = {}) {
    const mod = load(`${LOG_DIR}/live-state-row.tsx`, {
        react: {},
        'react/jsx-runtime': jsxRuntime,
        'next-intl': { useTranslations: () => translator('log.live') },
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/components/ui/badge': { Badge: 'Badge' },
        '@/components/ui/button': { Button: 'Button' },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
    });
    return mod.renderLiveStateRow(state, rowOptions(isAdmin, onToggle));
}
// 身份行（用户名 / Key 名的两个槽所在的那一行）：text-[11px] 且 gap-1——行内唯一的组合。
const identityRowOf = (tree) => findAll(tree, (node) => hasToken(classNameOf(node), 'text-[11px]') && hasToken(classNameOf(node), 'gap-1'))[0];

test('live row: 身份段是两个独立槽（各自 truncate 与完整 title），两边都在才有 ·，只有一个就独占', () => {
    const longUser = 'a'.repeat(200);
    const both = renderRow(runningState({ user_id: 7, api_key_id: 8, user_name: longUser, api_key_name: 'prod-key' }));
    const summary = findAll(both, (node) => node.type === 'summary')[0];
    const row = identityRowOf(both);
    assert.ok(hasToken(classNameOf(summary), 'grid-cols-[minmax(0,1fr)_auto]') && hasToken(classNameOf(summary), 'sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]'), '身份行在手机两栏与 sm 三栏的同一个 summary 里');
    assert.ok(hasToken(classNameOf(row), 'col-span-2') && hasToken(classNameOf(row), 'sm:col-span-3'), '身份行自己占满整行');
    assert.deepEqual(collectText(row), [longUser, '·', 'prod-key'], '两个槽 + 一个分隔符，谁也没被合并成一段');

    const slots = childElements(row).filter((child) => typeof child.props?.title === 'string');
    assert.deepEqual(slots.map((slot) => slot.props.title), [longUser, 'prod-key'], '每个槽带自己的完整 title');
    for (const slot of slots) {
        assert.ok(hasToken(classNameOf(slot), 'min-w-0') && hasToken(classNameOf(slot), 'truncate'), '每个槽各自可收缩 + truncate');
    }
    assert.ok(hasToken(classNameOf(slots[0]), 'max-w-[65%]'), '两者都在时为长用户名压上宽度上限，Key 一定留得出位置');
    assert.ok(!hasToken(classNameOf(slots[1]), 'max-w-[65%]'), 'Key 那侧不再二次压窄');

    const onlyKey = identityRowOf(renderRow(runningState({ api_key_id: 8, api_key_name: 'prod-key' })));
    assert.deepEqual(collectText(onlyKey), ['prod-key'], '只有一个：不出分隔符');
    const onlyKeySlot = childElements(onlyKey)[0];
    assert.ok(!hasToken(classNameOf(onlyKeySlot), 'max-w-[65%]') && !hasToken(classNameOf(onlyKeySlot), 'shrink-0'), '独占时不封顶、不冻结收缩');

    // 超长 Key + 短用户名：短名不被反向挤没（并存时仍封顶），超长用户名也吃不到 Key 的位置。
    const longKey = 'k'.repeat(300);
    const longKeySlots = childElements(identityRowOf(renderRow(runningState({ user_id: 7, api_key_id: 8, user_name: 'bob', api_key_name: longKey }))))
        .filter((child) => typeof child.props?.title === 'string');
    assert.deepEqual(longKeySlots.map((slot) => slot.props.title), ['bob', longKey], '两个槽各自完整');
    assert.ok(hasToken(classNameOf(longKeySlots[0]), 'shrink-0'), '短用户名冻结收缩：超长 Key 不能把它挤没');
    assert.ok(hasToken(classNameOf(longKeySlots[0]), 'max-w-[65%]'), '并存时用户名仍封顶');
    assert.ok(hasToken(classNameOf(longKeySlots[1]), 'min-w-0') && hasToken(classNameOf(longKeySlots[1]), 'truncate'), 'Key 继续可收缩 truncate');
    assert.ok(!hasToken(classNameOf(longKeySlots[1]), 'shrink-0'), 'Key 不冻结（两边都不收缩就溢出了）');

    const unnamed = identityRowOf(renderRow(runningState({ user_id: 7, api_key_id: 8 })));
    assert.deepEqual(collectText(unnamed), ['log.list.chips.user(name=#7)', '·', 'log.list.chips.key(name=#8)'], '无名分别回退已有翻译「用户 #N」/「Key #N」');
    assert.equal(identityRowOf(renderRow(runningState())), undefined, '两样都没有：整段不渲染（不出空占位）');
});

test('live row: 详情给完整用户/Key（break-words），并与 summary 同一横向内距', () => {
    const longUser = 'alice-with-a-very-long-display-name-for-390px-check';
    const both = renderRow(runningState({ user_id: 7, api_key_id: 8, user_name: longUser, api_key_name: 'prod-key-also-long' }));
    const details = findAll(both, (node) => node.type === 'details')[0];
    const cells = findAll(details, (node) => node.type === 'p' && hasToken(classNameOf(node), 'break-words'));
    assert.deepEqual(cells.map((cell) => collectText(cell).join('')), [longUser, 'prod-key-also-long'], '详情是完整值（用户在前、Key 在后）');
    for (const cell of cells) {
        assert.ok(!hasToken(classNameOf(cell), 'truncate'), '详情格子不截断');
        assert.equal(cell.props.title, collectText(cell).join(''), '详情 title 也是完整值');
    }
    const unnamedCells = findAll(renderRow(runningState({ user_id: 7 })), (node) => node.type === 'p' && hasToken(classNameOf(node), 'break-words'));
    assert.deepEqual(unnamedCells.map((cell) => collectText(cell).join('')), ['#7'], '详情回退裸 #ID（格子标题已说明是谁）');
    // summary 与 .details-content 用同一横向内距，正文不左右错位。
    const content = findAll(details, (node) => hasToken(classNameOf(node), 'details-content'))[0];
    assert.ok(hasToken(classNameOf(findAll(both, (node) => node.type === 'summary')[0]), 'px-2') && hasToken(classNameOf(content), 'px-2'), 'summary 与 .details-content 都是 px-2');
});

test('live row: 中止 × 在 details 之外；详情里的「转自动救援」合法且仅管理员', () => {
    const admin = renderRow(runningState({ user_id: 7, rescuable: true }));
    const details = findAll(admin, (node) => node.type === 'details')[0];
    const rescue = findAll(details, (node) => node.type === 'Button');
    assert.equal(rescue.length, 1, '详情里恰好一个合法控件（转自动救援）');
    assert.ok(collectText(rescue[0]).includes('转自动救援'), '那个控件就是转自动救援');
    assert.equal(findAll(details, (node) => node.type === 'Button' && node.props['aria-label'] === 'log.live.stop').length, 0, '中止 × 不在 details / summary 里');
    const abort = findAll(admin, (node) => node.type === 'Button' && node.props['aria-label'] === 'log.live.stop')[0];
    for (const token of ['size-11', 'sm:size-8', 'self-start', 'shrink-0']) {
        assert.ok(hasToken(classNameOf(abort), token), `中止按钮必须保留 ${token}`);
    }
    const rowRoot = findAll(admin, (node) => node.type === 'div' && hasToken(classNameOf(node), 'items-start gap-2') && childElements(node).length === 2)[0];
    assert.deepEqual(childElements(rowRoot).map((child) => child.type), ['details', 'Button'], '卡片两段：details + 中止按钮共享边界');

    const user = renderRow(runningState({ user_id: 7, rescuable: true }), { isAdmin: false });
    assert.equal(findAll(user, (node) => node.type === 'Button').length, 0, '无权限用户既没有救援也没有中止');
    const userRoot = findAll(user, (node) => node.type === 'div' && hasToken(classNameOf(node), 'items-start gap-2'))[0];
    assert.deepEqual(childElements(userRoot).map((child) => child.type), ['details'], '无权限时卡片里只有 details');
});

test('live row: 主行与中止按钮同高同顶（手机 44 / 桌面 32），summary 不加纵向内距', () => {
    const admin = renderRow(runningState({ user_id: 7, user_name: 'alice' }));
    const summary = findAll(admin, (node) => node.type === 'summary')[0];
    const summaryClass = classNameOf(summary);
    assert.ok(!/(^|\s)p[yt]-/.test(summaryClass), 'summary 不加纵向内距：主行从卡片顶部起算，不靠位移魔数去对齐');
    const mainLine = findAll(summary, (node) => hasToken(classNameOf(node), 'h-11') && hasToken(classNameOf(node), 'sm:h-8'));
    assert.equal(mainLine.length, 2, '模型行与时间格都是 44 / 32 高');
    const abort = findAll(admin, (node) => node.type === 'Button' && node.props['aria-label'] === 'log.live.stop')[0];
    assert.ok(hasToken(classNameOf(abort), 'size-11') && hasToken(classNameOf(abort), 'sm:size-8'), '中止按钮目标与主行同高');
    // 精准测真实 stop 按钮本身（不做全文件单词 ban）：无绝对定位/位移/缩放，靠 flex 同顶对齐。
    assert.ok(!/absolute|translate-|scale-/.test(classNameOf(abort)) && hasToken(classNameOf(abort), 'self-start'), 'stop 用 self-start 同顶对齐，不漂浮');
});

test('live tab: 下拉选项可读名＋(#id)、去重、同名不同 ID 分得开、检索词带两维名字与 ID', () => {
    const { liveUserKeyOptions } = load(`${LOG_DIR}/LiveTab.tsx`, {
        react: { useState: (value) => [value, () => {}], useMemo: (factory) => factory(), useCallback: (fn) => fn, useRef: (value) => ({ current: value }), useEffect() {}, useLayoutEffect() {} },
        'react/jsx-runtime': jsxRuntime,
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        'next-intl': { useTranslations: () => translator('log.liveTab') },
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/api/endpoints/log': { useRequestStateStream: () => ({ states: [], isConnected: true }) },
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role: 'admin' } }) },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/badge': { Badge: 'Badge' },
        '@/components/ui/dialog': { Dialog: 'Dialog', DialogContent: 'DialogContent', DialogHeader: 'DialogHeader', DialogTitle: 'DialogTitle' },
        '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
        './LiveActivityPanel': { LiveActivityPanel: 'LiveActivityPanel' },
    });
    const tLog = translator('log');
    const states = [
        runningState({ id: 1, user_id: 7, api_key_id: 42, user_name: 'alice', api_key_name: 'prod-key' }),
        runningState({ id: 2, user_id: 7, api_key_id: 42 }), // 命名之前的旧无名请求不能盖掉名字
        runningState({ id: 3, user_id: 9, user_name: 'alice' }), // 同名不同 ID
        runningState({ id: 4, api_key_id: 8 }),
    ];
    assert.deepEqual(liveUserKeyOptions(states, false, tLog), [], '普通用户没有用户/Key 下拉（权限范围不变）');

    const options = liveUserKeyOptions(states, true, tLog);
    assert.deepEqual(options.map((option) => option.value), ['u:7', 'u:9', 'k:8', 'k:42'], '值是 id（u:/k: 前缀），按数字序去重');
    const byValue = Object.fromEntries(options.map((option) => [option.value, option]));

    assert.equal(byValue['u:7'].label, 'log.list.chips.user(name=alice (#7))', '标签 = 名字 + (#id)');
    assert.equal(byValue['u:9'].label, 'log.list.chips.user(name=alice (#9))');
    assert.notEqual(byValue['u:7'].label, byValue['u:9'].label, '同名不同 ID 必须分得开');
    assert.equal(byValue['k:8'].label, 'log.list.chips.key(name=#8)', '无名 Key 回退 #ID');
    assert.equal(byValue['u:9'].keywords, 'alice 9', '自己的名字 + ID');
    assert.equal(byValue['k:8'].keywords, '8', '只有 id 时搜 id');
    assert.equal(byValue['u:7'].keywords, 'alice prod-key 7', '用户名 + 关联 Key 名 + ID 全进检索词');
    assert.equal(byValue['k:42'].label, 'log.list.chips.key(name=prod-key (#42))');
    assert.equal(byValue['k:42'].keywords, 'prod-key alice 42', 'Key 名 + 关联用户名 + ID 全进检索词');
    const matches = (option, query) => `${option.label} ${option.keywords ?? ''}`.toLowerCase().includes(query);
    assert.ok(matches(byValue['u:7'], 'prod-key') && matches(byValue['k:42'], 'alice'), '可按关联名互搜');
});

test('live panel/tab: 没有 scoped 动画样式、面板实底、手机黏性顶栏实高 48', () => {
    const panel = read(`${LOG_DIR}/LiveActivityPanel.tsx`);
    assert.doesNotMatch(panel, /<style[\s>]|slideDown|@keyframes|animation:|color-mix|active:scale|hover:scale|backdrop-blur/, '整块 scoped 动画/混色样式已移除，且不换写法放回来');
    assert.match(panel, /rounded-2xl border border-border bg-secondary dark:bg-card'/, '面板是暖石实底托盘 + 实体边界（暗色才用 bg-card）');
    assert.equal((panel.match(/overflow-y-auto/g) || []).length, 1, '整页仍只有一个滚动主人（嵌入形态那一个）');

    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    assert.doesNotMatch(tab, /backdrop-blur|bg-background\/\d|bg-card\/\d|border-border\/\d/, '实时筛选栏/状态条不再半透明、不再模糊');
    assert.equal((tab.match(/data-live-scroll/g) || []).length, 1, 'Track 18 单主滚不变');
    const chrome = tab.match(/"([^"\n]*sticky top-0[^"\n]*)"/);
    assert.ok(chrome, '黏性顶栏仍是那一层');
    assert.ok(hasToken(chrome[1], 'bg-background'), '实底 bg-background');
    assert.match(chrome[1], /\[box-shadow:inset_0_-1px_0_0_var\(--border\)\]/, '1px inset 边线：桌面/手机同一道整宽边界，不占布局');
    assert.ok(!/(^|\s)border(-[\w/]+)?(\s|$)/.test(chrome[1]), '不再用占布局高度的 border-b');
    assert.deepEqual(chrome[1].split(/\s+/).filter((token) => /^p[yt]-/.test(token) && !token.startsWith('md:')), [], '手机档没有纵向内距：48 = h-12 那一行');
    assert.match(tab, /"flex h-12 min-w-0 max-w-full items-center gap-2 md:hidden"/, '手机那一行仍是固定 h-12');
});

test('live panel/rows: 暖石托盘与米纸在途行不带裸 bg-card / 亮色透明填充', () => {
    const panel = read(`${LOG_DIR}/LiveActivityPanel.tsx`);
    const trayClass = panel.match(/'([^'\n]*rounded-2xl border border-border bg-secondary dark:bg-card[^'\n]*)'/)?.[1];
    assert.ok(trayClass, '托盘根节点用的是暖石实底 + 实体边界');
    for (const token of ['flex', 'min-h-0', 'flex-col', 'rounded-2xl', 'border', 'border-border', 'bg-secondary', 'dark:bg-card']) {
        assert.ok(hasToken(trayClass, token), `托盘必须保留 ${token}`);
    }
    assert.ok(!hasToken(trayClass, 'bg-card'), '托盘只允许 dark:bg-card，亮色下用暖石 bg-secondary');
    assert.match(panel, /collapsed \? 'px-4 py-1' : 'gap-2 p-4'/, '展开 gap-2 + p-4，折叠收紧');

    // 亮色实底只许用主题实体色；半透明的高饱和色块会把米纸卡重新拉回高眩光。
    const BRIGHT_TRANSLUCENT_FILL = /(?:^|\s)(?:[a-z-]+:)*bg-(?:sky|amber|emerald|rose|red|orange|yellow|lime|green|teal|cyan|blue|indigo|violet|purple|fuchsia|pink)-\d{2,3}\/\d+(?:\s|$)/;
    const rowRootOf = (tree) => findAll(tree, (node) => node.type === 'div' && hasToken(classNameOf(node), 'items-start gap-2') && childElements(node).length === 2)[0];
    const cases = [
        ['普通在途', runningState({ user_id: 7, api_key_id: 8 }), 'border-l-primary', 'bg-sky-600'],
        ['自动救援', runningState({ user_id: 7, intervention_id: 'iv-1', round: 2 }), 'border-l-amber-500', 'bg-amber-500'],
    ];
    for (const [label, state, statusLine, badgeFill] of cases) {
        const tree = renderRow(state);
        const root = rowRootOf(tree);
        assert.ok(root, `${label}: 行根仍在`);
        const rootClass = classNameOf(root);
        for (const token of ['flex', 'min-w-0', 'max-w-full', 'items-start', 'gap-2', 'rounded-xl', 'border', 'border-border', 'border-l-[3px]', 'bg-background', 'dark:bg-muted', statusLine]) {
            assert.ok(hasToken(rootClass, token), `${label}: 行根必须保留 ${token}`);
        }
        assert.ok(!hasToken(rootClass, 'bg-card'), `${label}: 米纸行根不允许裸 bg-card（暗色用 dark:bg-muted）`);

        for (const className of findAll(tree, () => true).map(classNameOf).filter(Boolean)) {
            assert.ok(!hasToken(className, 'bg-card'), `${label}: 行内不出现裸 bg-card：${className}`);
            assert.ok(!BRIGHT_TRANSLUCENT_FILL.test(className), `${label}: 行内不用亮色透明填充：${className}`);
            assert.ok(!hasToken(className, 'animate-pulse'), `${label}: 状态不闪字/不加动效：${className}`);
        }

        const badgeClass = classNameOf(findAll(tree, (node) => node.type === 'Badge')[0]);
        assert.ok(hasToken(badgeClass, badgeFill) && !badgeClass.includes('/'), `${label}: 徽章是实底可读色（${badgeFill}）`);

        // 详情网格与尝试列表：暖石底（暗色米纸）、8pt 间距，数字列 tabular-nums。
        const detailGrid = findAll(tree, (node) => node.type === 'div' && hasToken(classNameOf(node), 'grid-cols-2') && hasToken(classNameOf(node), 'sm:grid-cols-4'))[0];
        assert.ok(detailGrid, `${label}: 详情网格仍在`);
        for (const token of ['bg-secondary', 'dark:bg-background', 'gap-2', 'p-2']) {
            assert.ok(hasToken(classNameOf(detailGrid), token), `${label}: 详情网格必须保留 ${token}`);
        }
        const attempts = findAll(tree, (node) => node.type === 'div' && hasToken(classNameOf(node), 'divide-y'))[0];
        assert.ok(attempts, `${label}: 尝试列表仍在`);
        for (const token of ['bg-secondary', 'dark:bg-background', 'divide-border']) {
            assert.ok(hasToken(classNameOf(attempts), token), `${label}: 尝试列表必须保留 ${token}`);
        }
        assert.ok(findAll(detailGrid, (node) => node.type === 'p' && hasToken(classNameOf(node), 'tabular-nums')).length >= 2, `${label}: 开始时间/耗时数字仍 tabular-nums（列对齐）`);
    }
});

test('live virtual rows: 真 details 的 onToggle 只重测本行 wrapper；平铺不传回调', () => {
    const measured = [];
    const useVirtualizer = (options) => ({
        options,
        getTotalSize: () => options.count * options.estimateSize(),
        getVirtualItems: () => Array.from({ length: Math.min(options.count, 3) }, (_unused, index) => ({
            index, key: options.getItemKey(index), start: options.scrollMargin + index * options.estimateSize(), size: options.estimateSize(),
        })),
        measureElement: (node) => { measured.push(node); },
    });
    const panelMod = load(`${LOG_DIR}/LiveActivityPanel.tsx`, {
        react: { useState: (value) => [typeof value === 'function' ? value() : value, () => {}], useRef: (value) => ({ current: value }), useMemo: (factory) => factory(), useCallback: (fn) => fn, useEffect() {}, useLayoutEffect() {} },
        'react/jsx-runtime': jsxRuntime,
        'next-intl': { useTranslations: () => translator('log.live') },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/components/ui/badge': { Badge: 'Badge' },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
        '@/components/common/Toast': { toast: { error() {}, success() {} } },
        '@/api/endpoints/intervention': {
            useInterventionList: () => ({ data: [], isSuccess: true }),
            useRetryIntervention: () => ({ isPending: false, variables: null, mutate() {} }),
            useAbortIntervention: () => ({ isPending: false, variables: null, mutate() {} }),
            useAbortRunningRequest: () => ({ mutateAsync: async () => {} }),
            useRescueRunningRequest: () => ({ mutateAsync: async () => {} }),
        },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/lib/log-auto-refresh': load('src/lib/log-auto-refresh.ts'),
        '@tanstack/react-virtual': { useVirtualizer },
    });
    const base = { isAdmin: true, enabled: true, requestStateConnected: true, historyLogIDs: new Set(), fullPage: true, scrollElement: {} };

    const tree = panelMod.LiveActivityPanel({ ...base, requestStates: Array.from({ length: 81 }, (_unused, index) => runningState({ id: 1000 + index })) });
    // 面板树里实时行先是 <LiveVirtualRows .../> 函数节点（jsx 替身不展开函数组件）：按它真实的 props 调一次，
    // 拿到真正渲染出来的虚拟行树（同 log-tabs-1127 的 expand 行为；不改生产代码）。
    const hosts = findAll(tree, (node) => node.props?.renderRow !== undefined && node.props?.states !== undefined);
    assert.equal(hosts.length, 1, '81 条在途只挂一个虚拟宿主');
    const virtualTree = hosts[0].type(hosts[0].props);
    const details = findAll(virtualTree, (node) => node.type === 'details');
    assert.equal(details.length, 3, '只渲染可视行');
    assert.equal(typeof details[0].props.onToggle, 'function', '回调绑在真正的原生 details 上');
    const wrappers = findAll(virtualTree, (node) => node.props?.['data-index'] !== undefined);
    assert.equal(wrappers.length, 3, '每个可视行一个已测量 wrapper');
    for (const wrapper of wrappers) {
        assert.equal(typeof wrapper.props.ref, 'function', 'measureElement 仍挂在 wrapper 上');
        assert.equal(wrapper.props.onToggleCapture, undefined, '不再用不确定支持的 onToggleCapture');
        assert.ok(hasToken(classNameOf(wrapper), 'pb-2'), '行距算进实测高度');
    }
    // toggle 事件：currentTarget 是真正的 details，closest('[data-index]') 命中它自己那一行的 wrapper。
    const wrapperElement = { dataset: { index: String(wrappers[1].props['data-index']) } };
    const detailsElement = { closest: (selector) => (selector === '[data-index]' ? wrapperElement : null) };
    details[1].props.onToggle({ currentTarget: detailsElement });
    assert.deepEqual(measured, [wrapperElement], '只重测这一行的 wrapper（不全表重测）');
    assert.equal(measured[0].dataset.index, String(wrappers[1].props['data-index']), '测到的就是被展开那一行自己的 wrapper');
    details[1].props.onToggle({ currentTarget: { closest: () => null } });
    assert.equal(measured.length, 1, '找不到 data-index 就不测（不拿 details 本体错测）');

    const flat = findAll(panelMod.LiveActivityPanel({ ...base, requestStates: [runningState({ id: 1 }), runningState({ id: 2 })] }), (node) => node.type === 'details');
    assert.deepEqual(flat.map((node) => node.props.onToggle), [undefined, undefined], '平铺不传回调（也没把 map 的 index 塞进来）');
});

test('live types: RequestState 只多两个名字字段，没有承载原始 Key 的字段', () => {
    const types = read('src/api/endpoints/log/hooks/types.ts');
    assert.match(types, /user_name\?: string;/);
    assert.match(types, /api_key_name\?: string;/);
    assert.doesNotMatch(types, /^\s*api_key\??:/m, 'RequestState 里没有原始 Key 字段');
});

// B08/C03：普通用户的在途行只描述公开状态——不给轮次、不给“第几轮重试”、不给渠道尝试、
// 不给救援轮数；这些字段服务端根本不发（字段白名单），UI 也随之不渲染。
test('live row: 普通用户不渲染轮次/重试/救援/尝试等调度格子', () => {
    const state = runningState({
        user_id: 7,
        round: 3,
        sending: true,
        target_channel: 'channel-secret',
        target_model: 'upstream-secret',
        rescue_rounds: 2,
        intervention_id: 'iv-secret',
        rescuable: true,
        request_id: '1234567890',
        attempts: [
            { round: 1, channel_name: 'channel-a', status: 'error', error_msg: 'boom' },
            { round: 2, channel_name: 'channel-b', status: 'trying' },
        ],
    });

    const userText = collectText(renderRow(state, { isAdmin: false })).join('|');
    for (const forbidden of [
        'channel-secret', 'upstream-secret', 'iv-secret', 'channel-a', 'channel-b',
        'boom', 'log.live.round', 'log.live.rescueRounds', 'log.live.retryRound',
        'log.live.roundLabel',
    ]) {
        assert.ok(!userText.includes(forbidden), `普通用户在途行泄漏了调度事实 ${forbidden}：${userText}`);
    }
    // 公开状态与公开 request id 仍在。
    assert.ok(userText.includes('log.live.running'), '普通用户仍看到「运行中」');
    assert.ok(userText.includes('1234567890'), '公开 request id 对普通用户可见');

    // 管理员照旧看全量调度细节（同一份状态对象）。sending=true 时副标题是目标渠道，
    // 轮次/救援轮数/尝试链各自有自己的格子。
    const adminText = collectText(renderRow(state, { isAdmin: true })).join('|');
    for (const expected of ['channel-secret', 'log.live.round(count=3)', 'log.live.rescueRounds(count=2)', 'channel-a', 'boom']) {
        assert.ok(adminText.includes(expected), `管理员行缺少 ${expected}：${adminText}`);
    }
    // 没在发送时管理员才看到「第 N 轮重试」；普通用户同一份状态仍看不到轮次。
    const notSending = runningState({ user_id: 7, round: 2, sending: false, target_channel: 'channel-secret' });
    assert.ok(collectText(renderRow(notSending, { isAdmin: true })).join('|').includes('log.live.retryRound(count=2)'), '管理员看得到第几轮重试');
    assert.ok(!collectText(renderRow(notSending, { isAdmin: false })).join('|').includes('log.live.retryRound'), '普通用户看不到重试轮次');
});

// 普通用户的救援中状态不显示琥珀色「自动救援」徽标（那是调度解释，不是公开状态）。
test('live row: 普通用户不会因为 round>1 被标成「自动救援」', () => {
    const state = runningState({ user_id: 7, round: 2 });
    const userBadge = findAll(renderRow(state, { isAdmin: false }), (node) => node.type === 'Badge')[0];
    assert.equal(collectText(userBadge).join(''), 'log.live.running', '普通用户只看到「运行中」');
    assert.ok(!classNameOf(userBadge).includes('amber'), '普通用户徽标不用救援色');
    const adminBadge = findAll(renderRow(state, { isAdmin: true }), (node) => node.type === 'Badge')[0];
    assert.equal(collectText(adminBadge).join(''), 'log.live.autoRescue', '管理员仍看到「自动救援」');
});
