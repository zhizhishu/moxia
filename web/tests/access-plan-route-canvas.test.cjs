// Run from web/: node --test tests/access-plan-route-canvas.test.cjs
// (picked up by `npm test` -> node --test tests/*.test.cjs)
//
// 方案路由无限画布 · 顶栏收纳 / 手机列表 / 空态（Track 17 第 2 工兵）回归。
// 全部断言跑真实生产函数与真实组件函数（TS 由共享 loader 转译，JSX 走轻量 stub，
// 参考 tests/searchable-select.test.cjs），不构建、不起浏览器、不联网：
//   (1) 分拨口径：一行目标都没有的规则离开主图，停用目标仍是真线路
//   (2) buildRouteFlow：主图只画有线路的行，空家族带 / 孤立请求节点 / 只剩方案的伪图都不许出现
//   (3) 筛选：渠道 / 模型 / 文本只收窄已绑定的行，ranks 保真，筛掉的行绝不冒充待配
//   (4) 待配入口：命中搜索 / 模型的排前并标 matched，渠道筛选一条都不藏
//   (5) 手机主列表只吃 bound，编辑按钮把真实 requestModel 交回给既有弹窗
//   (6) 待配入口零条 → 整块 null；点模型 → 先关闭收纳再打开既有弹窗
//   (7) 空态区分「真没规则 / 全是待配 / 筛选筛空」，且映射独立时指引与映射同时可见
//   (8) 顶栏唯一保存按钮沿用 invalid||saveBusy，不重复渲染方案名与方案级线路数
//   (9) 本轮改动文件的行数 / UTF-8 无 BOM / LF / 8pt 间距护栏
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync, readdirSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const MOD = 'src/components/modules/access-plan';
const SELF = 'tests/access-plan-route-canvas.test.cjs';
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');
const physical = (source) => source.replace(/\n$/, '').split('\n').length;
const tree = (dir) => readdirSync(path.join(ROOT, dir), { withFileTypes: true })
    .flatMap((ent) => (ent.isDirectory() ? tree(`${dir}/${ent.name}`) : [`${dir}/${ent.name}`]));

const aliases = load('src/lib/model-aliases.ts');
const core = load(`${MOD}/helpers.ts`, { '@/lib/model-aliases': aliases });
const flow = load(`${MOD}/build-route-flow.ts`, { '@/lib/model-aliases': aliases });
const projection = load(`${MOD}/route-canvas-projection.ts`);
const planText = load(`${MOD}/text.ts`);

const CHANNELS = [{ id: 9, name: 'Alpha', enabled: true }, { id: 77, name: 'Bravo', enabled: true }, { id: 5, name: 'Yankee', enabled: false }];
const names = new Map(CHANNELS.map((channel) => [channel.id, channel.name]));
const planOf = (over = {}) => ({
    id: 3, slug: 'vip', display_name: 'VIP', enabled: true, is_default: false,
    default_multiplier: 1, billing_rules: [], route_targets: [], member_channel_ids: [], ...over,
});
const targetOf = (over = {}) => ({
    id: 1, request_model: 'gpt-5.2', channel_id: 9, upstream_model: 'gpt-5.2',
    priority: 1, weight: 1, enabled: true, mode: 3, ...over,
});
const rulesOf = (...models) => models.map((request_model, index) => ({ request_model, mode: index % 2 ? 1 : 3 }));
const labels = (group) => [group.data.label, group.data.modelCount, group.data.targetCount];

// ── 轻量 JSX stub：真实组件函数 + 桩掉的 UI 组件 ─────────────────────────────
const jsx = (type, props) => ({ type, props });
const ICONS = new Proxy({}, { get: (_target, key) => (typeof key === 'string' ? `icon:${key}` : undefined) });
const MOCKS = {
    'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
    'lucide-react': ICONS,
    '@/components/ui/button': { Button: (props) => jsx('Button', props) },
    '@/components/ui/badge': { Badge: (props) => jsx('Badge', props) },
    '@/components/ui/popover': {
        Popover: ({ children, ...props }) => jsx('Popover', { ...props, children }),
        PopoverTrigger: ({ children, ...props }) => jsx('PopoverTrigger', { ...props, children }),
        PopoverContent: ({ children, ...props }) => jsx('PopoverContent', { ...props, children }),
    },
    '@/components/ui/searchable-select': { SearchableSelect: (props) => jsx('SearchableSelect', props) },
    '@/lib/utils': { cn: (...classes) => classes.filter(Boolean).join(' ') },
    '@/lib/model-aliases': aliases,
};
const component = (file, name) => load(`${MOD}/components/${file}`, MOCKS)[name];
// 把函数组件展开成元素树（React 在真实渲染里做的事），这样 Button / Popover 子组件也能被找到。
function expand(node) {
    if (Array.isArray(node)) return node.map(expand);
    if (!node || typeof node !== 'object') return node;
    if (typeof node.type === 'function') return expand(node.type(node.props ?? {}));
    return { ...node, props: { ...node.props, children: expand(node.props?.children) } };
}
const mount = (fn, props) => expand(fn(props));
function findAll(node, predicate, found = []) {
    if (Array.isArray(node)) node.forEach((child) => findAll(child, predicate, found));
    else if (node && typeof node === 'object') {
        if (predicate(node)) found.push(node);
        findAll(node.props?.children, predicate, found);
    }
    return found;
}
function textOf(node, out = []) {
    if (Array.isArray(node)) node.forEach((child) => textOf(child, out));
    else if (node && typeof node === 'object') textOf(node.props?.children, out);
    else if (node !== null && node !== undefined) out.push(String(node));
    return out;
}
const buttonWith = (rendered, label) => findAll(rendered, (node) => node.type === 'Button' && textOf(node).includes(label))[0];

// ── (1) 分拨口径 ────────────────────────────────────────────────────────────
test('split: pending rules leave the graph, a disabled target is still a real line', () => {
    const rows = core.groupedRouteTargets([
        targetOf({ id: 1, request_model: 'claude-opus-4-8', channel_id: 9, priority: 1 }),
        targetOf({ id: 2, request_model: 'claude-opus-4-8', channel_id: 77, priority: 2, enabled: false }),
    ], rulesOf('claude-sonnet-4-5', 'gemini-3-pro'));
    const { boundRows, unboundRows } = projection.splitRouteRows(rows);
    assert.deepEqual(boundRows.map((row) => [row.requestModel, row.targets.map((t) => [t.id, t.enabled])]), [['claude-opus-4-8', [[1, true], [2, false]]]], 'a disabled target keeps its rule inside the graph');
    assert.deepEqual(unboundRows.map((row) => [row.requestModel, row.targets.length]), [['claude-sonnet-4-5', 0], ['gemini-3-pro', 0]]);
    assert.equal(rows.length, 3, 'groupedRouteTargets keeps returning the complete rows');
    assert.equal(projection.splitRouteRows([]).boundRows.length, 0);
});

// ── (2) buildRouteFlow ──────────────────────────────────────────────────────
test('flow: rates are shown once and links distinguish actual primaries, reserves and offline targets', () => {
    const plan = planOf({ default_multiplier: 2, billing_rules: [{ model_name: 'gpt-5.2', multiplier: 1.5, enabled: true }] });
    const input = [targetOf({ id: 1, priority: 2 }), targetOf({ id: 2, channel_id: 77, priority: 1 }), targetOf({ id: 3, enabled: false })];
    const before = JSON.stringify(input);
    const graph = flow.buildRouteFlow(plan, core.groupedRouteTargets(input, rulesOf('gpt-5.2')), names, () => {});
    assert.equal(JSON.stringify(input), before);
    assert.equal(graph.nodes.find(n => n.type === 'request').data.sharedMultiplier, 3);
    const targets = graph.nodes.filter(n => n.type === 'target');
    const styles = new Map(targets.map(n => [n.data.role, graph.edges.find(e => e.target === n.id).style]));
    assert.deepEqual(targets.map(n => n.data.multiplier), [3, 3, 3]);
    assert.ok(targets.every(n => n.data.showMultiplier === false));
    assert.equal(styles.get('primary').strokeDasharray, undefined);
    assert.ok(styles.get('backup').strokeDasharray);
    assert.notEqual(styles.get('disabled').strokeDasharray, styles.get('backup').strokeDasharray);
});

test('flow: only bound rows are drawn, no empty band, no plan-only pseudo graph', () => {
    const plan = planOf();
    const rows = core.groupedRouteTargets([
        targetOf({ id: 1, request_model: 'claude-sonnet-4-5', upstream_model: 'claude-sonnet-4-5' }),
        targetOf({ id: 2, request_model: 'gpt-5.2', channel_id: 77 }),
    ], rulesOf('claude-opus-4-8', 'claude-haiku-4-5', 'gemini-3-pro'));
    const built = flow.buildRouteFlow(plan, rows, names, () => {});
    const bands = built.nodes.filter((node) => node.type === 'familyBand');
    assert.deepEqual(bands.map(labels), [['Claude', 1, 1], ['OpenAI', 1, 1]], 'same-family rows share one band, the all-pending families get none');
    assert.deepEqual(built.nodes.filter((node) => node.type === 'request').map((node) => node.data.requestModel), ['claude-sonnet-4-5', 'gpt-5.2']);
    assert.deepEqual(built.edges.filter((edge) => edge.source === 'plan').map((edge) => edge.target), ['req:claude-sonnet-4-5', 'req:gpt-5.2'], 'no orphan request node');
    for (const band of bands) assert.ok(band.data.modelCount > 0 && band.data.targetCount > 0, 'a band never renders empty');

    const pendingOnly = core.groupedRouteTargets([], rulesOf('claude-opus-4-8', 'claude-haiku-4-5'));
    assert.deepEqual(flow.buildRouteFlow(plan, pendingOnly, names, () => {}), { nodes: [], edges: [] }, 'nothing to draw and nothing to map: an empty graph, not a lone plan node');

    const mappings = [{ channelId: 9, channelName: 'Alpha', fromModel: 'claude-opus-4-8', toModel: 'claude-opus-4-8-long', channelEnabled: true }];
    const mappingOnly = flow.buildRouteFlow(plan, pendingOnly, names, () => {}, mappings);
    assert.ok(mappingOnly.nodes.some((node) => node.type === 'plan'), 'the mapping band keeps the plan node company');
    assert.equal(mappingOnly.nodes.filter((node) => node.type === 'familyBand').length, 0, 'pending rules never grow a family band');
    assert.equal(mappingOnly.nodes.filter((node) => node.type === 'mapFrom' || node.type === 'mapTo').length, 2, 'the independent mapping rows stay visible');
    assert.deepEqual(mappingOnly.nodes.find((node) => node.type === 'channelMapBand').data.count, 1);
});

// ── (3) 筛选只收窄已绑定的行 ─────────────────────────────────────────────────
test('filters: channel / model / text narrow bound rows only and keep the frozen ranks', () => {
    const rows = core.groupedRouteTargets([
        targetOf({ id: 1, request_model: 'claude-opus-4-8', channel_id: 9, priority: 1 }),
        targetOf({ id: 2, request_model: 'claude-opus-4-8', channel_id: 77, priority: 2 }),
        targetOf({ id: 3, request_model: 'gpt-5.2', channel_id: 9, priority: 1 }),
    ], rulesOf('claude-sonnet-4-5'));
    const { boundRows, unboundRows } = projection.splitRouteRows(rows);
    const filters = (patch) => ({ ...projection.EMPTY_ROUTE_FILTERS, ...patch });

    const byChannel = projection.filterBoundRows(boundRows, filters({ viewMode: 'channel', channelId: '77' }), names);
    assert.deepEqual(byChannel.map((row) => [row.requestModel, row.targets.map((t) => t.channel_id)]), [['claude-opus-4-8', [77]]]);
    assert.deepEqual(projection.splitRouteRows(byChannel).unboundRows, [], 'a row filtered out by channel must never turn up as pending');
    assert.equal(unboundRows.length, 1, 'filtering does not touch the pending pile');

    const byModel = projection.filterBoundRows(boundRows, filters({ viewMode: 'mapping', model: 'gpt-5.2' }), names);
    assert.deepEqual(byModel.map((row) => row.requestModel), ['gpt-5.2']);
    const byName = projection.filterBoundRows(boundRows, filters({ query: 'bravo' }), names);
    assert.deepEqual(byName.map((row) => [row.requestModel, row.targets.map((t) => t.id)]), [['claude-opus-4-8', [2]]]);
    const byRequest = projection.filterBoundRows(boundRows, filters({ query: 'CLAUDE' }), names);
    assert.deepEqual(byRequest.map((row) => row.targets.map((t) => t.id)), [[1, 2]], 'a request-model hit keeps every target of that rule');
    const ranked = projection.filterBoundRows([{ ...boundRows[0], ranks: [2, 1] }], filters({ query: 'bravo' }), names);
    assert.deepEqual(ranked[0].targets.map((t) => t.id), [2], 'only the surviving target is kept');
    assert.deepEqual(ranked[0].ranks, [1], 'the frozen rank follows the surviving target, not its new index');
    const unfrozen = projection.filterBoundRows(boundRows, filters({ query: 'bravo' }), names);
    assert.deepEqual(unfrozen[0].ranks, [2], 'without a frozen order the original position is carried down');
    const rankedFlow = flow.buildRouteFlow(planOf(), ranked, names, () => {});
    assert.deepEqual(rankedFlow.nodes.filter((node) => node.type === 'target').map((node) => node.data.orderIndex), [1], 'the canvas reads the carried-down rank');
    const unfrozenFlow = flow.buildRouteFlow(planOf(), unfrozen, names, () => {});
    assert.deepEqual(unfrozenFlow.nodes.filter((node) => node.type === 'target').map((node) => node.data.orderIndex), [2], 'a filtered row is never renumbered');
    assert.deepEqual(boundRows[0].targets.map((t) => t.id), [1, 2], 'the inputs are never mutated');
    assert.equal(boundRows[0].ranks, undefined, 'and the untouched row keeps its shape');
    assert.deepEqual(projection.filterChannelMappings([
        { channelId: 9, channelName: 'Alpha', fromModel: 'claude-opus-4-8', toModel: 'up-a', channelEnabled: true },
        { channelId: 77, channelName: 'Bravo', fromModel: 'gpt-5.2', toModel: 'up-b', channelEnabled: true },
    ], filters({ query: 'up-b' })).map((m) => m.channelId), [77], 'the mapping band uses the same narrowing');
});

// ── (4) 待配入口的命中排序与渠道筛选无关 ─────────────────────────────────────
test('pending: query / model hits move to the front and every model stays reachable', () => {
    const rows = core.groupedRouteTargets([targetOf({ id: 1, request_model: 'gpt-5.2' })], rulesOf('claude-opus-4-8', 'gemini-3-pro'));
    const { unboundRows } = projection.splitRouteRows(rows);
    const filters = (patch) => ({ ...projection.EMPTY_ROUTE_FILTERS, ...patch });
    assert.equal(unboundRows.length, 2);

    const plain = projection.unboundEntries(unboundRows, projection.EMPTY_ROUTE_FILTERS);
    assert.deepEqual(plain.map((entry) => [entry.row.requestModel, entry.matched]), [['claude-opus-4-8', false], ['gemini-3-pro', false]]);
    const searched = projection.unboundEntries(unboundRows, filters({ query: 'GEMINI' }));
    assert.deepEqual(searched.map((entry) => [entry.row.requestModel, entry.matched]), [['gemini-3-pro', true], ['claude-opus-4-8', false]], 'the hit leads, the rest stay listed');
    assert.equal(projection.matchedUnboundCount(searched), 1);
    const byModel = projection.unboundEntries(unboundRows, filters({ viewMode: 'mapping', model: 'gemini-3-pro' }));
    assert.deepEqual([byModel[0].row.requestModel, byModel[0].matched], ['gemini-3-pro', true]);
    const modelAndQuery = (patch) => projection.unboundEntries(unboundRows, filters({ viewMode: 'mapping', ...patch }));
    assert.deepEqual(modelAndQuery({ model: 'gemini-3-pro', query: 'claude' }).map((entry) => entry.matched), [false, false], 'model filter + query must both match before anything is flagged');
    assert.deepEqual(modelAndQuery({ model: 'gemini-3-pro', query: 'GEMINI' }).map((entry) => [entry.row.requestModel, entry.matched]), [['gemini-3-pro', true], ['claude-opus-4-8', false]], 'both filters agreeing keeps the hit first');
    assert.deepEqual(projection.unboundEntries(unboundRows, filters({ viewMode: 'channel', channelId: '77', query: 'gemini' })), searched, 'a channel filter changes nothing about the pending list');
    assert.equal(projection.unboundEntries(unboundRows, filters({ viewMode: 'channel', channelId: '5' })).length, 2, 'an empty channel selection never hides a pending model');
});

// ── (5) 手机主列表只吃 bound ────────────────────────────────────────────────
test('mobile list: bound rows only, quick edit and steppers call the real handlers', () => {
    const RouteMobileList = component('route-mobile-list.tsx', 'RouteMobileList');
    const rows = core.groupedRouteTargets([
        targetOf({ id: 1, request_model: 'claude-opus-4-8', channel_id: 9, priority: 1 }),
        targetOf({ id: 2, request_model: 'claude-opus-4-8', channel_id: 77, priority: 2, enabled: false }),
    ], rulesOf('claude-sonnet-4-5'));
    const picked = [];
    const bumped = [];
    const rendered = mount(RouteMobileList, {
        rows: projection.splitRouteRows(rows).boundRows,
        channelNameByID: names,
        onEditRequest: (model) => picked.push(model),
        onPriorityChange: (targetId, priority) => bumped.push([targetId, priority]),
    });
    const texts = textOf(rendered);
    assert.ok(texts.includes('claude-opus-4-8'), 'the bound model is listed');
    assert.ok(!texts.includes('claude-sonnet-4-5'), 'a pending model never shows up in the mobile main list');
    assert.ok(texts.includes('已停用'), 'a disabled target is still listed and says so');
    buttonWith(rendered, planText.accessPlanText('routes.quickEdit')).props.onClick();
    assert.deepEqual(picked, ['claude-opus-4-8'], 'the quick-edit button hands the real request model over');
    const down = findAll(rendered, (node) => node.type === 'Button' && node.props?.['aria-label'] === planText.accessPlanText('routes.moveDown'))[0];
    down.props.onClick();
    assert.deepEqual(bumped, [[1, 2]], 'the stepper forwards the real target id and next priority');
});

// ── (6) 待配入口：零条 null、点模型转既有弹窗 ────────────────────────────────
test('pending entry: zero rows renders nothing, a click closes and opens the real editor', () => {
    const RouteUnboundEntry = component('route-unbound-popover.tsx', 'RouteUnboundEntry');
    assert.equal(RouteUnboundEntry({ entries: [], open: false, onOpenChange() {}, onEditRequest() {} }), null, 'no amber dot, no placeholder when nothing is pending');
    const rows = core.groupedRouteTargets([], rulesOf('claude-opus-4-8', 'gemini-3-pro'));
    const entries = projection.unboundEntries(projection.splitRouteRows(rows).unboundRows, { ...projection.EMPTY_ROUTE_FILTERS, query: 'gemini' });
    const picked = [];
    const opens = [];
    const rendered = mount(RouteUnboundEntry, { entries, open: true, onOpenChange: (open) => opens.push(open), onEditRequest: (model) => picked.push(model) });
    const trigger = findAll(rendered, (node) => node.type === 'button' && node.props?.['aria-label'])[0];
    assert.equal(trigger.props['aria-label'], planText.accessPlanText('routes.unboundEntry', { count: 2 }));
    assert.equal(findAll(trigger, (node) => node.props?.className?.includes('bg-amber-500')).length >= 1, true, 'the single amber dot lives in the trigger');
    const modelButton = findAll(rendered, (node) => node.type === 'button' && textOf(node).includes('gemini-3-pro'))[0];
    assert.ok(modelButton, 'every pending model gets its own button');
    assert.match(modelButton.props.className, /max-sm:min-h-11/, 'phones get a 44px row');
    assert.ok(textOf(modelButton).includes(planText.accessPlanText('routes.addOrEditChannel')), 'the row states the action, not only the state');
    assert.ok(textOf(modelButton).includes(planText.accessPlanText('routes.unboundChannel')), 'and keeps the unbound state visible');
    assert.equal(findAll(modelButton, (node) => node.type === 'button').length, 1, 'one pending row is exactly one button');
    const content = findAll(rendered, (node) => node.type === 'PopoverContent')[0];
    assert.match(content.props.className, /max-h-\[min\(60vh,var\(--radix-popover-content-available-height\)\)\]/, 'the popover caps its own height');
    assert.match(content.props.className, /overflow-y-auto/, 'and scrolls the list instead of overflowing');
    assert.match(content.props.className, /overscroll-contain/, 'scrolling the list never scrolls the page behind it');
    modelButton.props.onClick();
    assert.deepEqual(opens, [false], 'the collection closes first');
    assert.deepEqual(picked, ['gemini-3-pro'], 'then the untouched request model goes to the existing dialog');
    assert.deepEqual(textOf(rendered).filter((value) => value === 'gemini-3-pro').length >= 1, true, 'the full model name is rendered, never abbreviated');

    // 长列表：15 条待配全部渲染，尾项不会因为限高滚动而丢失。
    const manyRows = core.groupedRouteTargets([], Array.from({ length: 15 }, (_, index) => ({ request_model: `pending-rule-${index}`, mode: 3 })));
    const manyEntries = projection.unboundEntries(projection.splitRouteRows(manyRows).unboundRows, projection.EMPTY_ROUTE_FILTERS);
    assert.equal(manyEntries.length, 15);
    const longTree = mount(RouteUnboundEntry, { entries: manyEntries, open: true, onOpenChange() {}, onEditRequest() {} });
    const modelRows = findAll(longTree, (node) => node.type === 'button' && /^pending-rule-\d+$/.test(String(node.props?.title ?? '')));
    assert.equal(modelRows.length, 15, 'every pending rule is rendered (no virtualisation, no dropped tail)');
    assert.ok(textOf(longTree).includes('pending-rule-14'), 'the long tail keeps its last model');
});

// ── (7) 空态三分 ───────────────────────────────────────────────────────────
test('empty state: no rule / all pending / mixed filtered are told apart, mapping guidance stays honest', () => {
    const RouteCanvasEmpty = component('route-canvas-empty.tsx', 'RouteCanvasEmpty');
    const calls = [];
    const nothing = mount(RouteCanvasEmpty, { ruleCount: 0, pendingCount: 0, matchedCount: 0, mappingsVisible: false, onOpenPending: () => calls.push('pending'), onOpenJson: () => calls.push('json') });
    assert.equal(textOf(nothing)[0], planText.accessPlanText('routes.canvasEmpty'), 'a truly empty plan says exactly that');
    buttonWith(nothing, planText.accessPlanText('routes.batchButtonHint')).props.onClick();
    assert.deepEqual(calls, ['json'], 'the JSON entry is the only way in when there is no rule at all');

    // 真·全待配（ruleCount === pendingCount）：整方案确实只有待配，才允许这么说。
    const allPending = mount(RouteCanvasEmpty, { ruleCount: 2, pendingCount: 2, matchedCount: 1, mappingsVisible: true, onOpenPending: () => calls.push('pending') });
    const allPendingTexts = textOf(allPending);
    assert.ok(allPendingTexts.includes(planText.accessPlanText('routes.pendingOnlyHint')), 'a plan with no bound line at all says so');
    assert.ok(!allPendingTexts.includes(planText.accessPlanText('routes.filterEmpty')), 'and never claims a filter removed something');
    assert.ok(allPendingTexts.includes(planText.accessPlanText('routes.mappingsOnlyHint')), 'guides to add a line next to the independent mapping band');
    buttonWith(allPending, planText.accessPlanText('routes.pendingMatchedAction', { count: 1 })).props.onClick();
    assert.deepEqual(calls, ['json', 'pending'], 'the empty state opens the very same controlled collection');

    // 混合方案被筛空、但筛选命中待配：说清「没有已绑定线路命中」，CTA 打开同一列表。
    const mixedHit = mount(RouteCanvasEmpty, { ruleCount: 3, pendingCount: 2, matchedCount: 2, mappingsVisible: true, onOpenPending: () => calls.push('pending') });
    const mixedHitTexts = textOf(mixedHit);
    assert.ok(mixedHitTexts.includes(planText.accessPlanText('routes.filteredNoBoundHit')), 'mixed + only pending matched is not 「the whole plan is unbound」');
    assert.ok(!mixedHitTexts.includes(planText.accessPlanText('routes.pendingOnlyHint')));
    assert.ok(!mixedHitTexts.includes(planText.accessPlanText('routes.mappingsOnlyHint')), 'a mixed plan never claims you must add a line before a topology can exist');
    buttonWith(mixedHit, planText.accessPlanText('routes.pendingMatchedAction', { count: 2 })).props.onClick();
    assert.deepEqual(calls, ['json', 'pending', 'pending']);

    // 混合方案被筛空、且没有待配命中：只说筛选无结果，入口留在顶栏，不在这里喊补渠道。
    const mixedQuiet = mount(RouteCanvasEmpty, { ruleCount: 3, pendingCount: 1, matchedCount: 0, mappingsVisible: true, onOpenPending: () => calls.push('pending') });
    assert.deepEqual(textOf(mixedQuiet), [planText.accessPlanText('routes.filterEmpty')], 'a mixed plan filtered empty is just an empty filter result');
    assert.equal(findAll(mixedQuiet, (node) => node.type === 'Button').length, 0, 'no fake add-a-channel call to action');

    const filtered = mount(RouteCanvasEmpty, { ruleCount: 3, pendingCount: 0, matchedCount: 0, mappingsVisible: false, onOpenPending: () => calls.push('pending') });
    assert.deepEqual(textOf(filtered), [planText.accessPlanText('routes.filterEmpty')], 'a filter that matches nothing is not an empty plan');
    assert.equal(findAll(filtered, (node) => node.type === 'Button').length, 0, 'and it offers nothing to open');
});

// ── (8) 顶栏唯一保存入口 ───────────────────────────────────────────────────
test('toolbar: one save button behind invalid||saveBusy, no plan title, no duplicated counter', () => {
    const RouteCanvasToolbar = component('route-canvas-toolbar.tsx', 'RouteCanvasToolbar');
    const base = {
        filters: projection.EMPTY_ROUTE_FILTERS,
        channelOptions: [{ value: '', label: '全部渠道' }],
        modelOptions: [{ value: '', label: '全部模型' }],
        pending: { entries: [], open: false, onOpenChange() {}, onEditRequest() {} },
        save: { disabled: true, busy: false, onSave() {} },
        staleTargetCount: 2,
    };
    const patches = [];
    const saves = [];
    const saveLabel = planText.accessPlanText('actions.save');
    const rendered = mount(RouteCanvasToolbar, {
        ...base,
        onFiltersChange: (patch) => patches.push(patch),
        onOpenJson: () => saves.push('json'),
        save: { disabled: true, busy: false, onSave: (...args) => saves.push(args.length) },
    });
    // 禁用的保存按钮只断言禁用，绝不去调它的 handler 冒充可点击。
    const disabledSave = buttonWith(rendered, saveLabel);
    assert.equal(disabledSave.props.disabled, true, 'invalid || saveBusy lands on the single save button');
    assert.equal(findAll(rendered, (node) => node.type === 'Button' && textOf(node).includes(saveLabel)).length, 1, 'exactly one save button in the bar');
    assert.deepEqual(saves, [], 'a disabled save button is never clicked');
    assert.ok(buttonWith(rendered, 'JSON'), 'the JSON entry sits in the same bar');
    const texts = textOf(rendered);
    assert.ok(texts.includes(planText.accessPlanText('routes.hiddenStale', { count: 2 })), 'the stale count is announced once here');
    assert.ok(!texts.includes(planText.accessPlanText('routes.targetCount', { count: 2 })), 'the plan-level line count is not repeated in the canvas bar');
    assert.ok(texts.includes(planText.accessPlanText('routes.canvasTitle')));
    assert.equal(findAll(rendered, (node) => node.type === 'icon:Loader2').length, 0, 'no spinner while idle');

    const busy = mount(RouteCanvasToolbar, { ...base, onFiltersChange() {}, save: { disabled: true, busy: true, onSave() {} } });
    assert.equal(buttonWith(busy, saveLabel).props.disabled, true, 'saving keeps it disabled');
    assert.equal(findAll(busy, (node) => node.type === 'icon:Loader2').length, 1, 'and shows the spinner');
    assert.equal(findAll(busy, (node) => node.type === 'icon:Save').length, 0);

    // 只有 enabled 才真点：并且确认保存回调收到零个参数（MouseEvent 绝不会变成 save 的 onSuccess）。
    const enabled = mount(RouteCanvasToolbar, { ...base, onFiltersChange() {}, save: { disabled: false, busy: false, onSave: (...args) => saves.push(args.length) } });
    const enabledSave = buttonWith(enabled, saveLabel);
    assert.equal(enabledSave.props.disabled, false, 'a valid draft can be saved');
    enabledSave.props.onClick({ type: 'click', preventDefault() {}, stopPropagation() {} });
    assert.deepEqual(saves, [0], 'the click wrapper hands save() zero arguments');

    findAll(rendered, (node) => node.type === 'button' && textOf(node).includes(planText.accessPlanText('routes.viewByChannel')))[0].props.onClick();
    findAll(rendered, (node) => node.type === 'input')[0].props.onChange({ target: { value: 'claude' } });
    assert.deepEqual(patches, [{ viewMode: 'channel' }, { query: 'claude' }], 'view mode and search only patch the display filters');
});

test('wiring: the editor hands its own save gate to the single canvas bar', () => {
    const editor = read(`${MOD}/components/route-targets-editor.tsx`);
    assert.match(editor, /onSave=\{\(\) => save\(\)\}/, 'save() is wrapped so a MouseEvent never becomes the success callback');
    assert.match(editor, /saveDisabled=\{invalid \|\| saveBusy\}/, 'the gate is invalid || saveBusy');
    assert.match(editor, /saveBusy=\{saveBusy\}/);
    assert.match(editor, /staleTargetCount=\{staleTargetCount\}/);
    assert.doesNotMatch(editor, /routes\.targetCount|routes\.canvasTitle/, 'the duplicated middle bar is gone');
    const toolbar = read(`${MOD}/components/route-canvas-toolbar.tsx`);
    assert.doesNotMatch(toolbar, /planTitle\(|routes\.targetCount/, 'the canvas bar never repeats the plan title or the plan counter');
    const index = read(`${MOD}/index.tsx`);
    const indexLines = index.split('\n');
    const counterAt = indexLines.findIndex((line) => line.includes("t('routes.targetCount'"));
    assert.ok(counterAt > 0, 'the plan bar keeps the one and only counter');
    assert.equal(indexLines.filter((line) => line.includes("t('routes.targetCount'")).length, 1, 'exactly one counter in the whole module index');
    assert.doesNotMatch(indexLines[counterAt - 1], /\bhidden\b/, 'the single counter stays visible on phones');
    assert.match(indexLines[counterAt - 1], /text-\[10px\]/, 'and keeps a compact phone size instead of pushing the picker out');
    const canvas = read(`${MOD}/components/route-flow-canvas.tsx`);
    assert.match(canvas, /const showList = isNarrow && mobilePane === 'list' && filteredRows\.length > 0/, 'the phone pane only opens for already-bound rows');
    const mobileAt = canvas.indexOf('<RouteMobileList');
    assert.ok(mobileAt > 0, 'the canvas renders the mobile list');
    const mobileProps = canvas.slice(mobileAt, canvas.indexOf('/>', mobileAt));
    assert.match(mobileProps, /rows=\{filteredRows\}/, 'the mobile list only ever receives the filtered bound rows');
    assert.doesNotMatch(mobileProps, /rows=\{rows\}/, 'passing the complete rows again would smuggle pending models onto phones');
});

// ── (9) 改动文件的行数 / 编码 / 间距护栏 ─────────────────────────────────────
const CHANGED = [
    'index.tsx', 'text.ts', 'flow-types.ts', 'build-route-flow.ts', 'route-canvas-projection.ts',
    'components/route-flow-canvas.tsx', 'components/route-targets-editor.tsx', 'components/flow-cards.tsx',
    'components/route-canvas-toolbar.tsx', 'components/route-canvas-empty.tsx',
    'components/route-unbound-popover.tsx', 'components/route-mobile-list.tsx',
].map((file) => `${MOD}/${file}`);

test('static: every changed access-plan file is LF, BOM-free, within budget and on the 8pt scale', () => {
    assert.equal(CHANGED.length, 12);
    for (const rel of CHANGED) {
        const source = read(rel);
        assert.ok(!source.startsWith('\uFEFF'), `${rel} starts with a BOM`);
        assert.ok(!source.includes('\r'), `${rel} must be LF-only`);
        assert.doesNotMatch(source, /[ \t]+$/m, `${rel} has trailing whitespace`);
        const cap = rel.endsWith('route-flow-canvas.tsx') ? 380 : 500;
        assert.ok(physical(source) <= cap, `${rel} is over ${cap} lines (${physical(source)})`);
        assert.doesNotMatch(source, /(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)|z-\[\d+\]|custom-shadow|border-card-border/, `${rel} slips a non-8pt or ghost utility`);
        assert.doesNotMatch(source, /<select\b/, `${rel} uses a native <select>`);
    }
    for (const rel of ['tests/access-plan-canvas-sync.test.cjs', SELF]) {
        const source = read(rel);
        assert.ok(!source.startsWith('\uFEFF'), `${rel} starts with a BOM`);
        assert.ok(!source.includes('\r'), `${rel} must be LF-only`);
        assert.ok(physical(source) <= 500, `${rel} is over 500 lines`);
    }
    const moduleFiles = tree(MOD).filter((file) => /\.tsx?$/.test(file));
    assert.ok(moduleFiles.length >= CHANGED.length, 'the module tree is readable');
});

test('static: the canvas keeps its viewport machinery and the removed copy keys stay unused', () => {
    const canvas = read(`${MOD}/components/route-flow-canvas.tsx`);
    for (const marker of ['decideCanvasViewport(', 'fitSoon', 'showAll', 'focusReadable', 'typeof window === \'undefined\'', 'data-testid="minimap-toggle"', 'RouteMobileList', 'RouteCanvasToolbar', 'RouteCanvasEmpty']) {
        assert.ok(canvas.includes(marker), `canvas dropped ${marker}`);
    }
    assert.doesNotMatch(canvas, /routes\.setupTitle|routes\.groupRouteHint|routes\.canvasHint|routes\.jsonPlaceholder/, 'old copy keys stay unused');
    assert.match(read(`${MOD}/components/flow-cards.tsx`), /routes\.mappingDisabled/, 'a disabled target says so in the graph too');
});
