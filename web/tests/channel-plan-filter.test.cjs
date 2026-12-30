// Run from web/: node --test tests/channel-plan-filter.test.cjs
//
// 渠道页「方案筛选条」：纯函数口径 + 真跑出来的筛选行。
//   matchesChannelPlanFilter / countChannelsByPlanFilter  与卡片徽章同源（resolveChannelBoundPlans）；
//                                                         停用的档也算，已删 / 还没拉到的档视同 all
//   页面  方案计数以协议子集为基数、协议计数以选中方案子集为基数，列表与 RPM 取交集；
//         搜索选择器只占两个入口，窄屏与渠道列表一起滚动；选项点击、计数、选中态来自真实组件。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');
const physicalLines = (code) => code.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n').length;
const at = (dictionary, key) => key.split('.').reduce((value, part) => value?.[part], dictionary);
const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const PAGE = 'src/components/modules/channel/index.tsx';
const UTILS = 'src/components/modules/channel/channel-plan-utils.ts';

// 纯函数层吃真模块：channel-plan-utils 的归一化走相对导入，不需要任何别名替身。
const { matchesChannelPlanFilter, countChannelsByPlanFilter } = load(UTILS);

const plan = (id, extra = {}) => ({ id, slug: `s${id}`, display_name: `Plan ${id}`, sort: id, member_channel_ids: [], ...extra });
const ids = (rows) => rows.map((row) => row.id);

test('matchesChannelPlanFilter: 单档 / 多档 / 未绑定，判定与徽章同源', () => {
    const catalog = [plan(1), plan(2, { enabled: false }), plan(3)];
    const single = { id: 11, access_plan_ids: [1] };
    const multi = { id: 12, access_plan_ids: [1, 2] };
    const unbound = { id: 13, access_plan_ids: [] };

    for (const channel of [single, multi, unbound]) {
        assert.equal(matchesChannelPlanFilter(channel, 'all', catalog), true, 'all 谁都能过');
    }
    assert.equal(matchesChannelPlanFilter(single, 1, catalog), true);
    assert.equal(matchesChannelPlanFilter(single, 2, catalog), false);
    // 多档渠道在每一档的桶里都算命中
    assert.equal(matchesChannelPlanFilter(multi, 1, catalog), true);
    assert.equal(matchesChannelPlanFilter(multi, 2, catalog), true);
    assert.equal(matchesChannelPlanFilter(multi, 3, catalog), false);
    // 未绑定只命中 'unbound'
    assert.equal(matchesChannelPlanFilter(unbound, 'unbound', catalog), true);
    assert.equal(matchesChannelPlanFilter(single, 'unbound', catalog), false);
    assert.equal(matchesChannelPlanFilter(multi, 'unbound', catalog), false);
    assert.equal(matchesChannelPlanFilter(multi, 2, catalog), true, '停用的方案照样能筛');
    // 归一化照旧：重复 / 脏 ID 不影响命中
    assert.equal(matchesChannelPlanFilter({ id: 14, access_plan_ids: [2, 2, 0, -1] }, 2, catalog), true);
});

test('matchesChannelPlanFilter: 只有 access_plan_ids 整块缺失才回退成员反查', () => {
    const catalog = [plan(1, { member_channel_ids: [7] }), plan(2, { member_channel_ids: [7, 8] }), plan(3)];
    assert.equal(matchesChannelPlanFilter({ id: 7 }, 1, catalog), true);
    assert.equal(matchesChannelPlanFilter({ id: 7 }, 2, catalog), true);
    assert.equal(matchesChannelPlanFilter({ id: 7 }, 3, catalog), false);
    assert.equal(matchesChannelPlanFilter({ id: 7 }, 'unbound', catalog), false);
    // 明确给了 [] / null 就是最终答案，不再猜
    assert.equal(matchesChannelPlanFilter({ id: 7, access_plan_ids: [] }, 1, catalog), false);
    assert.equal(matchesChannelPlanFilter({ id: 7, access_plan_ids: null }, 1, catalog), false);
    assert.equal(matchesChannelPlanFilter({ id: 7, access_plan_ids: [] }, 'unbound', catalog), true);
    assert.equal(matchesChannelPlanFilter({ id: 9 }, 'unbound', catalog), true, '谁都没勾它');
});

test('matchesChannelPlanFilter: 已删 / 还没拉到的方案 ID 视同 all', () => {
    const catalog = [plan(1), plan(2)];
    const unbound = { id: 3, access_plan_ids: [] };
    const bound = { id: 4, access_plan_ids: [1] };
    // 99 不在清单里 = 这一档被删了：不能再拿它把整页筛空
    assert.equal(matchesChannelPlanFilter(unbound, 99, catalog), true);
    assert.equal(matchesChannelPlanFilter(bound, 99, catalog), true);
    // 清单没到 / 是空的时候，任何数字筛选值都只能退化成 all
    assert.equal(matchesChannelPlanFilter(unbound, 5, undefined), true);
    assert.equal(matchesChannelPlanFilter(bound, 5, null), true);
    assert.equal(matchesChannelPlanFilter(bound, 5, []), true);
    // 但 'unbound' 在清单没到时仍然按「解算出空」算
    assert.equal(matchesChannelPlanFilter(bound, 'unbound', []), true);
});

test('countChannelsByPlanFilter: 单遍计数（多绑定进多桶、停用档也算、0 档留条目）', () => {
    const catalog = [plan(1), plan(2, { enabled: false }), plan(3), plan(4)];
    const channels = [
        { id: 1, access_plan_ids: [1] },
        { id: 2, access_plan_ids: [1, 2] },
        { id: 3, access_plan_ids: [] },
        { id: 4, access_plan_ids: [2] },
    ];
    const counts = countChannelsByPlanFilter(channels, catalog);
    assert.ok(counts.byPlan instanceof Map, 'byPlan 是 Map，页面按方案 ID 直接取');
    assert.equal(counts.all, 4);
    assert.equal(counts.unbound, 1);
    assert.deepEqual(ids(catalog).map((id) => counts.byPlan.get(id)), [2, 2, 0, 0]);
    // 桶里只装绑定关系：ch2 绑两档进两个桶，ch3 没绑一个桶都不进 → 桶和 4。
    const bucketSum = [...counts.byPlan.values()].reduce((sum, value) => sum + value, 0);
    assert.equal(bucketSum, 4);
    // 把未绑定的 1 条加回来，才比渠道数多出「ch2 被重复算的那一份」：4 + 1 = 5 > all。
    assert.equal(bucketSum + counts.unbound, 5);
    assert.equal(counts.byPlan.get(2), 2, '停用方案（enabled:false）照样计数');
    assert.equal(counts.byPlan.get(4), 0, '没渠道绑的档位也留一条 0');
});

test('countChannelsByPlanFilter: 空入参 / 缺失清单给零值，且与 matchesChannelPlanFilter 逐档同源', () => {
    const empty = countChannelsByPlanFilter([], [plan(1)]);
    assert.deepEqual([empty.all, empty.unbound, empty.byPlan.get(1)], [0, 0, 0]);
    const missing = countChannelsByPlanFilter(null, undefined);
    assert.deepEqual([missing.all, missing.unbound, missing.byPlan.size], [0, 0, 0]);
    const noPlans = countChannelsByPlanFilter([{ id: 1, access_plan_ids: [1] }, { id: 2 }], undefined);
    assert.deepEqual([noPlans.all, noPlans.unbound], [2, 2], '方案清单没到：所有渠道都解算成没绑');

    const catalog = [plan(1), plan(2), plan(3), plan(4)];
    const channels = [
        { id: 1, access_plan_ids: [1] },
        { id: 2, access_plan_ids: [1, 2] },
        { id: 3, access_plan_ids: [] },
        { id: 4, access_plan_ids: [2, 3] },
        { id: 5 },
    ];
    const counts = countChannelsByPlanFilter(channels, catalog);
    const tally = (filter) => channels.filter((channel) => matchesChannelPlanFilter(channel, filter, catalog)).length;
    assert.equal(counts.all, tally('all'));
    assert.equal(counts.unbound, tally('unbound'));
    for (const id of ids(catalog)) {
        assert.equal(counts.byPlan.get(id), tally(id), `方案 ${id} 的计数必须等于同一个判定的命中数`);
    }
    assert.equal(matchesChannelPlanFilter({ id: 5 }, 1, [{ ...plan(1), member_channel_ids: [5] }]), true, '反查兜底同源');
});

// ---- 页面运行时：真模块加载渠道页，替身只挡在外的依赖上 ----
const jsx = (type, props) => ({ type, props });
const JSX_RUNTIME = { jsx, jsxs: jsx, Fragment: 'Fragment' };
const { SearchableSelect: PICKER } = load('src/components/ui/searchable-select.tsx', {
    react: { useMemo: f => f(), useEffect() {}, useState: v => [v, () => {}], useRef: () => ({ current: null }), useId: () => 'picker' },
    'react/jsx-runtime': JSX_RUNTIME, '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
    '@/components/ui/popover': { Popover: 'Popover', PopoverContent: 'PopoverContent', PopoverTrigger: 'PopoverTrigger' },
});
const FAMILIES = [
    { id: 'anthropic', shortLabel: 'Anthropic' },
    { id: 'openai_chat', shortLabel: 'OpenAI Chat' },
    { id: 'openai_responses', shortLabel: 'OpenAI Responses' },
];

function collect(node, predicate, out = []) {
    if (Array.isArray(node)) {
        node.forEach((child) => collect(child, predicate, out));
        return out;
    }
    if (!node || typeof node !== 'object') return out;
    if (predicate(node)) out.push(node);
    collect(node.props?.children, predicate, out);
    return out;
}

const rowOf = (tree, label) => collect(tree, n => n.type === PICKER && n.props.ariaLabel === label)[0];
const rowPills = (tree, label, searchQuery = '') => {
    const picker = rowOf(tree, label);
    assert.ok(picker, label);
    const menu = PICKER({ ...picker.props, searchQuery });
    assert.equal(collect(menu, n => n.type === 'input' && n.props.role === 'combobox').length, 1);
    return collect(menu, n => n.props.role === 'option').map(({ props }) => ({ props: {
        ...props, label: props.children[0].props.children, active: props['aria-selected'],
        count: collect(props.children, n => n.type === 'span' && typeof n.props.children === 'number')[0]?.props.children,
    } }));
};
const gridIds = (tree) => {
    const grid = collect(tree, (node) => node.type === 'VirtualizedGrid')[0];
    return grid ? grid.props.items.map((item) => item.raw.id) : null;
};
const titleOf = (tree) => collect(tree, (node) => node.type === 'p')[0]?.props.children;
const buttonWithText = (tree, text) => collect(tree, n => n.type === 'button' && n.props['aria-label'] === text)[0];

function mountChannelPage({ channels, plans, searchTerm = '', mobile = false }) {
    const slots = [];
    let cursor = 0;
    const state = { channels, plans, searchTerm, channelFilter: 'all' };
    const spy = { setChannelFilter: 0, rpm: [] };
    const react = {
        useState(initial) {
            const index = cursor++;
            if (!(index in slots)) slots[index] = initial;
            return [slots[index], (next) => { slots[index] = typeof next === 'function' ? next(slots[index]) : next; }];
        },
        useMemo(fn) { cursor += 1; return fn(); },
    };
    const { Channel } = load(PAGE, {
        '@/hooks/useIsMobile': { useIsMobile: () => mobile },
        react,
        'react/jsx-runtime': JSX_RUNTIME,
        'next-intl': { useTranslations: (namespace) => (key) => `${namespace}.${key}` },
        '@/api/endpoints/channel': {
            useChannelList: () => ({ data: state.channels }),
            useChannelRPMs: (channelIds) => { spy.rpm.push(channelIds); return { data: [] }; },
            channelRPMOf: () => 0,
        },
        '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: state.plans }) },
        './Card': { Card: 'Card' },
        '@/components/modules/toolbar': {
            useSearchStore: (selector) => selector({ getSearchTerm: (page) => (page === 'channel' ? state.searchTerm : '') }),
            useToolbarViewOptionsStore: (selector) => selector({
                getLayout: () => 'grid',
                getSortField: () => 'id',
                getSortOrder: () => 'asc',
                channelFilter: state.channelFilter,
                setChannelFilter: () => { spy.setChannelFilter += 1; },
            }),
        },
        '@/components/common/VirtualizedGrid': { VirtualizedGrid: 'VirtualizedGrid' },
        '@/components/ui/searchable-select': { SearchableSelect: PICKER },
        './channel-utils': {
            CHANNEL_ENDPOINT_FAMILIES: FAMILIES,
            filterChannel: (channel, term) => String(channel.name ?? '').toLowerCase().includes(term),
            getChannelEndpointFamily: (channel) => FAMILIES.find((family) => family.id === channel.family) ?? FAMILIES[0],
        },
    });
    const page = {
        spy,
        render() { cursor = 0; return Channel(); },
        activate(node) {
            assert.ok(node, '找不到要点的控件');
            assert.notEqual(node.props?.disabled, true, `「${node.props?.label ?? node.props?.children}」是禁用态，点不动`);
            node.props.onClick();
            return page.render();
        },
        planPills(tree) { return rowPills(tree, 'navbar.access-plan'); },
        protocolPills(tree) { return rowPills(tree, 'channel.list.endpointFilter'); },
        planPill(tree, label) { return page.planPills(tree).find((node) => node.props.label === label); },
        protocolPill(tree, label) { return page.protocolPills(tree).find((node) => node.props.label === label); },
        typeSearch(term) { state.searchTerm = term; return page.render(); },
        setChannelFilter(value) { state.channelFilter = value; return page.render(); },
        setChannels(next) { state.channels = next; return page.render(); },
        setPlans(next) { state.plans = next; return page.render(); },
    };
    return page;
}

// 6 个渠道：Pro=[1]、Pro+Team=[2]、未绑定=[3]、Team=[4]、Trial=[5,6]；Team 那档在方案清单里是停用的。
const CHANNELS = [
    { raw: { id: 1, name: 'relay-a', enabled: true, family: 'anthropic', access_plan_ids: [1] }, formatted: {} },
    { raw: { id: 2, name: 'relay-b', enabled: true, family: 'openai_chat', access_plan_ids: [1, 2] }, formatted: {} },
    { raw: { id: 3, name: 'relay-c', enabled: true, family: 'anthropic', access_plan_ids: [] }, formatted: {} },
    { raw: { id: 4, name: 'relay-d', enabled: true, family: 'openai_chat', access_plan_ids: [2] }, formatted: {} },
    { raw: { id: 5, name: 'relay-e', enabled: true, family: 'anthropic', access_plan_ids: [3] }, formatted: {} },
    { raw: { id: 6, name: 'relay-f', enabled: true, family: 'openai_chat', access_plan_ids: [3] }, formatted: {} },
];
const PLANS = [
    { id: 1, slug: 'pro', display_name: 'Pro', sort: 1, enabled: true, member_channel_ids: [] },
    { id: 2, slug: 'team', display_name: 'Team', sort: 2, enabled: false, member_channel_ids: [] },
    { id: 3, slug: 'trial', display_name: 'Trial', sort: 3, enabled: true, member_channel_ids: [] },
    { id: 4, slug: 'guest', display_name: 'Guest', sort: 4, enabled: true, member_channel_ids: [] },
];

test('底栏跟随可视区域上移时只补高度差，复位或离开渠道页后解除', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: PLANS, mobile: true });
    const view = new EventTarget();
    view.visualViewport = new EventTarget();
    let measure;
    view.requestAnimationFrame = fn => { measure = fn; return 1; };
    view.cancelAnimationFrame = () => { measure = null; };
    let bottom = 667;
    const values = new Map();
    const detach = page.render().props.ref({
        ownerDocument: {
            defaultView: view,
            querySelector: key => key === '[data-mobile-dock]' && { clientTop: 1, getBoundingClientRect: () => ({ bottom, height: 57 }) },
        },
        style: { setProperty: (key, value) => values.set(key, value), removeProperty: key => values.delete(key) },
        getBoundingClientRect: () => ({ bottom: 667 }),
    });
    for (const [host, event, edge, extra] of [[view, 'resize', 667, '1px'], [view.visualViewport, 'resize', 578, '90px'], [view.visualViewport, 'resize', 504, '164px'], [view.visualViewport, 'scroll', 670, '0px']]) {
        bottom = edge;
        host.dispatchEvent(new Event(event));
        measure(); measure = null;
        assert.equal(values.get('--channel-dock-lift'), extra);
    }
    detach();
    view.visualViewport.dispatchEvent(new Event('resize'));
    assert.equal(measure, null);
    assert.equal(values.size, 0);
});

test('手机方案与协议筛选共享列表的滚动容器，桌面保留原位置', () => {
    for (const mobile of [false, true]) {
        const page = mountChannelPage({ channels: CHANNELS, plans: PLANS, mobile });
        const tree = page.render();
        const grid = collect(tree, node => node.type === 'VirtualizedGrid')[0];
        assert.equal(Boolean(grid.props.header), mobile);
        const filters = mobile ? grid.props.header : tree;
        assert.ok(rowOf(filters, 'navbar.access-plan'));
        assert.ok(rowOf(filters, 'channel.list.endpointFilter'));
        if (mobile) assert.equal(collect(tree, n => n.type === PICKER).length, 0, '不能多留一份固定筛选');
    }
});

test('页面运行时：只有两个可搜索入口，方案在前，搜索支持 ID 和协议族名', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: [...PLANS].reverse() });
    const tree = page.render();
    const card = collect(tree, n => n.props['data-channel-filters'])[0];
    assert.match(card.props.className, /flex .*min-w-0.*rounded-2xl/);
    assert.equal(collect(card, n => n.type === 'button').length, 0, '默认不摊开任何选项');
    const picks = collect(card, n => n.type === PICKER);
    assert.deepEqual(picks.map(n => n.props.ariaLabel), ['navbar.access-plan', 'channel.list.endpointFilter']);
    for (const picker of picks) assert.match(picker.props.className, /min-h-11 w-full/);
    for (const row of collect(card, n => n.type === 'div')) {
        assert.match(row.props.className, /min-w-0/);
        assert.doesNotMatch(row.props.className, /overflow-y-auto|max-h-/, '筛选不得抢手机主滚动');
    }
    assert.deepEqual(rowPills(tree, 'navbar.access-plan', '#2').map(n => n.props.label), ['Team']);
    assert.deepEqual(rowPills(tree, 'channel.list.endpointFilter', 'openai_chat').map(n => n.props.label), ['OpenAI Chat']);
    // 全部 → 每档（含 0 的 Guest / 停用的 Team，按 sort 升序）→ 未绑定
    const planButtons = page.planPills(tree);
    assert.deepEqual(planButtons.map((node) => node.props.label), [
        'channel.list.all', 'Pro', 'Team', 'Trial', 'Guest', 'channel.card.unboundPlan',
    ]);
    assert.deepEqual(planButtons.map((node) => node.props.count), [6, 2, 2, 2, 0, 1]);
    const protocolButtons = page.protocolPills(tree);
    assert.deepEqual(protocolButtons.map((node) => node.props.label), ['channel.list.all', 'Anthropic', 'OpenAI Chat']);
    assert.deepEqual(protocolButtons.map((node) => node.props.count), [6, 3, 3]);
    assert.deepEqual(page.spy.rpm.at(-1), [1, 2, 3, 4, 5, 6], 'RPM 只拉当前列表里的渠道');
    const many = page.setPlans([...PLANS, ...Array.from({ length: 80 }, (_, i) => plan(100 + i))]);
    assert.equal(collect(many, n => n.type === PICKER).length, 2);
    assert.equal(collect(many, n => n.type === 'button').length, 0);
    assert.deepEqual(rowPills(many, 'navbar.access-plan', '#179').map(n => n.props.label), ['Plan 179']);
});

test('页面运行时：方案计数以协议子集为基数、协议计数以选中方案子集为基数，列表/RPM 取交集', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    const tree0 = page.render();
    // 选协议 = Anthropic：方案计数改按这 3 条算，协议计数不跟着自己缩水
    const tree1 = page.activate(page.protocolPill(tree0, 'Anthropic'));
    assert.deepEqual(page.planPills(tree1).map((node) => node.props.count), [3, 1, 0, 1, 0, 1]);
    assert.deepEqual(page.protocolPills(tree1).map((node) => node.props.count), [6, 3, 3]);
    assert.deepEqual(gridIds(tree1), [1, 3, 5]);

    // 再选方案 = Pro：协议计数改按这一档的渠道算，方案计数仍是协议子集（3）的
    const tree2 = page.activate(page.planPill(tree1, 'Pro'));
    assert.deepEqual(page.protocolPills(tree2).map((node) => node.props.count), [2, 1, 1]);
    assert.deepEqual(page.planPills(tree2).map((node) => node.props.count), [3, 1, 0, 1, 0, 1]);
    assert.deepEqual(gridIds(tree2), [1], '列表是两行筛选的交集');
    assert.deepEqual(page.spy.rpm.at(-1), [1], 'RPM 也只拉交集');
    assert.equal(page.planPill(tree2, 'Pro').props.active, true);
    assert.equal(page.protocolPill(tree2, 'Anthropic').props.active, true);

    // 协议退回全部：交集就是 Pro 那一档
    const tree3 = page.activate(page.protocolPill(tree2, 'channel.list.all'));
    assert.deepEqual(gridIds(tree3), [1, 2]);
    assert.deepEqual(page.spy.rpm.at(-1), [1, 2]);
    assert.deepEqual(page.planPills(tree3).map((node) => node.props.count), [6, 2, 2, 2, 0, 1]);
});

test('页面运行时：搜索 + 启停是共同底集，双向计数与列表/RPM 都在它上面切', () => {
    // 只在本用例里把 relay-a 停用：原夹具原文不动，用局部副本造一个停用渠道情景
    const channels = CHANNELS.map((item) => ({ ...item, raw: { ...item.raw, enabled: item.raw.id !== 1 } }));
    const page = mountChannelPage({ channels, plans: PLANS });

    // 启停 = 停用：底集只剩 relay-a（Pro / Anthropic）
    let tree = page.setChannelFilter('disabled');
    assert.deepEqual(gridIds(tree), [1]);
    assert.deepEqual(page.planPills(tree).map((node) => node.props.count), [1, 1, 0, 0, 0]);
    assert.deepEqual(page.protocolPills(tree).map((node) => node.props.count), [1, 1]);
    assert.deepEqual(page.spy.rpm.at(-1), [1]);

    // 启停 = 启用 + 搜索 relay-f：底集只剩 relay-f（Trial / OpenAI Chat），两行计数都跟着底集走
    tree = page.setChannelFilter('enabled');
    tree = page.typeSearch('relay-f');
    assert.deepEqual(gridIds(tree), [6]);
    assert.deepEqual(page.planPills(tree).map((node) => node.props.count), [1, 0, 0, 1, 0]);
    assert.deepEqual(page.protocolPills(tree).map((node) => [node.props.label, node.props.count]), [
        ['channel.list.all', 1], ['OpenAI Chat', 1],
    ]);
    assert.deepEqual(page.spy.rpm.at(-1), [6], 'RPM 也只拉这个底集');
});

test('页面运行时：0 档禁用（当前选中项与「全部」除外）', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    const tree0 = page.render();
    assert.equal(page.planPill(tree0, 'Guest').props.disabled, true, '0 档一开始就是禁用');
    assert.equal(page.planPill(tree0, 'Pro').props.disabled, false);

    const tree1 = page.activate(page.protocolPill(tree0, 'Anthropic'));
    assert.equal(page.planPill(tree1, 'Team').props.disabled, true, '协议子集里掉到 0 也禁用');
    assert.equal(page.planPill(tree1, 'Trial').props.disabled, false);
    assert.notEqual(page.planPill(tree1, 'channel.list.all').props.disabled, true, '「全部」永远可退');

    // 选中的档位自己掉到 0（搜索收窄）也不许锁死：active 的那颗必须还能点
    const page2 = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    let tree = page2.activate(page2.planPill(page2.render(), 'Team'));
    tree = page2.typeSearch('relay-a');
    const active = page2.planPill(tree, 'Team');
    assert.equal(active.props.active, true);
    assert.equal(active.props.count, 0);
    assert.equal(active.props.disabled, false, '选中的 0 档不禁用');
    assert.equal(gridIds(tree), null, '这个组合没结果');
    assert.ok(buttonWithText(tree, 'keys.toolbar.reset'), '有筛选就给出路');
});

test('页面运行时：方案被删或清单还没到时，UI 落回「全部」且列表不空', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    let tree = page.activate(page.planPill(page.render(), 'Team'));
    assert.deepEqual(gridIds(tree), [2, 4]);

    // 这一档被删了：清单里没有 id=2
    tree = page.setPlans(PLANS.filter((item) => item.id !== 2));
    assert.equal(page.planPill(tree, 'channel.list.all').props.active, true, '幽灵档位不许让「全部」失去高亮');
    assert.equal(page.planPills(tree).some((node) => node.props.label === 'Team'), false);
    assert.deepEqual(gridIds(tree), [1, 2, 3, 4, 5, 6], '视同 all，不把列表刷空');

    // 清单还没拉到（undefined）：整行不占位，列表照旧
    tree = page.setPlans(undefined);
    assert.equal(rowOf(tree, 'navbar.access-plan'), undefined);
    assert.deepEqual(gridIds(tree), [1, 2, 3, 4, 5, 6]);
});

test('页面运行时：无结果时一键清掉方案+协议，搜索与启停原样保留', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    let tree = page.activate(page.planPill(page.render(), 'Pro'));
    tree = page.activate(page.protocolPill(tree, 'OpenAI Chat'));
    assert.deepEqual(gridIds(tree), [2]);
    assert.ok(buttonWithText(tree, 'keys.toolbar.reset'), '有结果时也能在上栏重置');
    const other = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    const unbound = other.activate(other.planPill(other.render(), 'channel.card.unboundPlan'));
    assert.deepEqual(gridIds(unbound), [3]);
    assert.equal(rowOf(unbound, 'navbar.access-plan').props.value, 'unbound');
    assert.deepEqual(gridIds(other.activate(buttonWithText(unbound, 'keys.toolbar.reset'))), [1, 2, 3, 4, 5, 6]);

    // 用户接着改搜索词，命中一个跟这两行筛选都无关的渠道
    tree = page.typeSearch('relay-c');
    assert.equal(gridIds(tree), null, '没结果就换空态，不是空网格');
    assert.equal(titleOf(tree), 'channel.list.noMatchTitle');
    const reset = buttonWithText(tree, 'keys.toolbar.reset');
    assert.ok(reset, '方案/协议已筛时给一键重置');

    tree = page.activate(reset);
    assert.deepEqual(gridIds(tree), [3], '重置只清方案与协议，搜索还在');
    assert.equal(page.planPill(tree, 'channel.list.all').props.active, true);
    assert.equal(page.protocolPill(tree, 'channel.list.all').props.active, true);
    assert.equal(page.spy.setChannelFilter, 0, '启停筛选不动');

    // 只剩搜索没结果时不给重置按钮（搜索框在工具栏上）
    tree = page.typeSearch('zzz-nothing');
    assert.equal(gridIds(tree), null);
    assert.equal(buttonWithText(tree, 'keys.toolbar.reset'), undefined);
});

test('页面运行时：渠道一条都没有、但筛选还开着时，重置按钮照样给', () => {
    const page = mountChannelPage({ channels: CHANNELS, plans: PLANS });
    let tree = page.activate(page.protocolPill(page.render(), 'Anthropic'));
    tree = page.setChannels([]);
    assert.equal(titleOf(tree), 'channel.list.emptyTitle');
    const reset = buttonWithText(tree, 'keys.toolbar.reset');
    assert.ok(reset, '没渠道也要能退出已经开着的筛选，不能被渠道总数挡住');
    tree = page.activate(reset);
    assert.equal(page.protocolPill(tree, 'channel.list.all').props.active, true);
    assert.equal(buttonWithText(tree, 'keys.toolbar.reset'), undefined, '清干净了就不再给按钮');
});

/** 页面里 tXxx('key') 配上它自己的 useTranslations('ns') 拼成 ns.key：按源码现场提取，新缺词立刻红。 */
function pageLocaleKeys(source) {
    const namespaces = new Map([...source.matchAll(/const (t\w*) = useTranslations\('([\w.]+)'\)/g)]
        .map((match) => [match[1], match[2]]));
    const keys = new Set();
    for (const match of source.matchAll(/\b(t\w*)\('([\w.-]+)'\)/g)) {
        const namespace = namespaces.get(match[1]);
        if (namespace) keys.add(`${namespace}.${match[2]}`);
    }
    return [...keys].sort();
}

test('源码守卫：无硬编码档位名、页面词条三语齐全、文件卫生', () => {
    const pageSource = read(PAGE);
    // 档位名全部来自方案自己：VIP / SVIP / SSVIP 这类写死的档位名一个都不许有
    assert.doesNotMatch(pageSource, /\bVIP\b|\bSVIP\b|\bSSVIP\b|['"`](Pro|Team|Trial|Guest)['"`]/);
    // 没有新 API / 新表 / 弹窗 / 多选 / 全局状态
    assert.doesNotMatch(pageSource, /useMutation|apiClient|fetch\(|<Dialog|useQuery|Checkbox/);

    // 三语齐全：页面实际调用的每个词条都要在 zh_hans / zh_hant / en 里有非空文案
    const keys = pageLocaleKeys(pageSource);
    assert.ok(keys.length >= 6, `提不出页面的词条：${keys.join(', ')}`);
    for (const name of LOCALES) {
        const dictionary = JSON.parse(read(`public/locale/${name}.json`));
        for (const key of keys) {
            const value = at(dictionary, key);
            assert.equal(typeof value, 'string', `${name}: ${key} 必须是文案叶子`);
            assert.ok(value.trim(), `${name}: ${key} 不能是空白`);
        }
    }
    // 复用的现成词条：导航「方案」、卡片「未绑定方案」、公用「清除筛选」
    for (const key of ['navbar.access-plan', 'channel.card.unboundPlan', 'keys.toolbar.reset']) {
        assert.ok(keys.includes(key), `页面没用上现成词条 ${key}`);
    }

    // 文件卫生：UTF-8 无 BOM、只留 LF、无行尾空白、单个结尾换行、≤500 物理行
    for (const rel of [PAGE, UTILS, 'tests/channel-plan-filter.test.cjs']) {
        const source = read(rel);
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${rel}: 不许有 BOM`);
        assert.equal(source.includes('\r'), false, `${rel}: 只留 LF`);
        assert.doesNotMatch(source, /[\t ]+\n/, `${rel}: 不许有行尾空白`);
        assert.ok(source.endsWith('\n') && !source.endsWith('\n\n'), `${rel}: 单个结尾换行`);
        assert.ok(physicalLines(source) <= 500, `${rel}: ${physicalLines(source)} 行`);
    }
});
