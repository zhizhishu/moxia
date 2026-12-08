// Run from web/: node --test tests/channel-plan-badges.test.cjs
//
// 渠道卡片上的方案徽章（src/components/modules/channel/ChannelPlanBadges.tsx）。
// 组件是纯函数组件（只吃 props + useTranslations），所以这里用 jsx 替身真跑它一次，
// 断言的是渲染结果，不是源码文本。
//
// 口径：
//   方案清单没拉到（plansLoaded=false）→ 什么都不画，免得闪一下「未绑定」
//   拉到了但一条没绑            → 灰药丸「未绑定方案」
//   超过 maxVisible(默认 3)     → 前 N 档 + 「+剩余数」，+N 的 title 列出全部方案名
//
// 卡片的摆放位置（列表档贴渠道名、网格档排主模型之后）由 Card.tsx 的结构守卫覆盖，
// 两条用例名分别标明「运行时渲染」与「源码结构」，不混为一谈。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const jsxRuntime = {
    jsx: (type, props) => ({ type, props }),
    jsxs: (type, props) => ({ type, props }),
    Fragment: 'Fragment',
};
const read = (rel) => fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
const tWithValues = (ns) => (key, values) => (values && Object.keys(values).length
    ? `${key}(${JSON.stringify(values)})`
    : key);

const { ChannelPlanBadges } = load('src/components/modules/channel/ChannelPlanBadges.tsx', {
    'react/jsx-runtime': jsxRuntime,
    'next-intl': { useTranslations: (ns) => tWithValues(ns) },
    '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
});

function walk(node, visit) {
    if (Array.isArray(node)) return node.forEach((child) => walk(child, visit));
    if (!node || typeof node !== 'object') return;
    visit(node);
    walk(node.props?.children, visit);
}

function collect(tree, predicate) {
    const found = [];
    walk(tree, (node) => { if (predicate(node)) found.push(node); });
    return found;
}

function text(node) {
    if (node === null || node === undefined || typeof node === 'boolean') return '';
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(text).join('');
    return text(node.props?.children);
}

/** 渲染后所有「药丸」：带 title 的 span 就是方案标签或 +N。 */
const pills = (tree) => collect(tree, (node) => node.type === 'span' && typeof node.props?.title === 'string')
    .map((node) => ({ text: text(node), title: node.props.title }));
const bound = (...labels) => labels.map((label, index) => ({ id: index + 1, label, enabled: true }));

test('运行时渲染：方案清单还没拉到就什么都不画（不闪「未绑定」）', () => {
    assert.equal(ChannelPlanBadges({ plans: [], plansLoaded: false }), null);
});

test('运行时渲染：清单已到、一条没绑才给「未绑定方案」', () => {
    const tree = ChannelPlanBadges({ plans: [], plansLoaded: true });
    assert.equal(text(tree), 'unboundPlan');
    assert.deepEqual(pills(tree), [], '空态不带任何方案药丸');
});

test('运行时渲染：绑了 1~3 档全给药丸，顺序按传入（已由纯函数排好序）', () => {
    const plans = bound('Pro', 'Team', 'VIP');
    const tree = ChannelPlanBadges({ plans, plansLoaded: true });
    assert.deepEqual(pills(tree).map((pill) => pill.text), ['Pro', 'Team', 'VIP']);
    assert.deepEqual(pills(tree).map((pill) => pill.title), ['Pro', 'Team', 'VIP'], '每颗药丸 title 就是自己的标签');
    assert.doesNotMatch(text(tree), /unboundPlan/, '有绑定时不出现未绑定文案');
    assert.equal(collect(tree, (node) => node.type === 'span' && /^\+/.test(text(node))).length, 0);
});

test('运行时渲染：超过 3 档折成 +N，title 列出全部方案名', () => {
    const plans = bound('Pro', 'Team', 'VIP', 'Trial', 'Guest');
    const tree = ChannelPlanBadges({ plans, plansLoaded: true });
    const rendered = pills(tree);
    assert.deepEqual(rendered.map((pill) => pill.text), ['Pro', 'Team', 'VIP', '+2']);
    const overflow = rendered.at(-1);
    for (const label of ['Pro', 'Team', 'VIP', 'Trial', 'Guest']) {
        assert.ok(overflow.title.includes(label), `+N 的 title 必须带全 ${label}`);
    }
});

test('运行时渲染：maxVisible 可调，0 就只留 +N 汇总', () => {
    const plans = bound('A', 'B', 'C', 'D');
    assert.deepEqual(pills(ChannelPlanBadges({ plans, plansLoaded: true, maxVisible: 1 })).map((pill) => pill.text), ['A', '+3']);
    const none = pills(ChannelPlanBadges({ plans, plansLoaded: true, maxVisible: 0 }));
    assert.deepEqual(none.map((pill) => pill.text), ['+4']);
    assert.ok(none[0].title.includes('D'));
    // 负数/小数当 0 处理，不越界成 slice(0, -1) 那种怪结果
    assert.deepEqual(pills(ChannelPlanBadges({ plans, plansLoaded: true, maxVisible: -2 })).map((pill) => pill.text), ['+4']);
});

test('运行时渲染：恰好 maxVisible 档时不出现 +N', () => {
    const plans = bound('A', 'B', 'C');
    const rendered = pills(ChannelPlanBadges({ plans, plansLoaded: true, maxVisible: 3 }));
    assert.deepEqual(rendered.map((pill) => pill.text), ['A', 'B', 'C']);
});

test('运行时渲染：药丸组自身可收缩换行（max-w-full / flex-wrap / min-w-0，无 shrink-0），药丸自己才 shrink-0', () => {
    const tree = ChannelPlanBadges({ plans: bound('Pro', 'Team', 'VIP', 'Trial', 'Guest'), plansLoaded: true });
    assert.equal(tree.type, 'span', '药丸组的根节点');
    const group = String(tree.props.className ?? '').split(/\s+/).filter(Boolean);
    for (const token of ['max-w-full', 'flex-wrap', 'min-w-0']) {
        assert.ok(group.includes(token), `药丸组缺 ${token}（窄屏会被裁掉而不是换行）`);
    }
    assert.ok(!group.includes('shrink-0'), '组容器不许 shrink-0：那会把整组泊成不可收缩的一行');
    const pillClasses = collect(tree, (node) => node.type === 'span' && typeof node.props?.title === 'string')
        .map((node) => String(node.props.className ?? '').split(/\s+/).filter(Boolean));
    assert.equal(pillClasses.length, 4, '3 颗方案药丸 + 1 颗 +N');
    for (const tokens of pillClasses) {
        assert.ok(tokens.includes('shrink-0'), '药丸自身必须 shrink-0，才能把空间让给省略号');
        assert.ok(!tokens.includes('flex-wrap'), '药丸自身不换行');
    }
});

test('源码结构：列表档徽章贴在渠道名同一行，网格档排在主模型之后', () => {
    const card = read('src/components/modules/channel/Card.tsx');
    // 列表档：title row 里 h3 渠道名与 {!isGridLayout && <ChannelPlanBadges …/>} 同一个 flex 容器
    const titleOpen = card.indexOf("cn('flex min-w-0 items-center gap-2'");
    const nameAt = card.indexOf('<h3', titleOpen);
    const listBadgeAt = card.indexOf('{!isGridLayout && <ChannelPlanBadges');
    assert.ok(titleOpen > 0, 'title row 必须存在');
    assert.ok(nameAt > titleOpen, '渠道名在 title row 里');
    assert.ok(listBadgeAt > nameAt, '列表档方案徽章紧跟渠道名');
    assert.ok(!card.slice(nameAt, listBadgeAt).includes('</div>'), '徽章与渠道名必须在同一个容器内（中间不许闭合 div）');
    // 网格档：primaryModel 之后、实时 RPM 之前，同一行 metadata 里
    const primaryAt = card.indexOf('{primaryModel && <span');
    const gridBadgeAt = card.indexOf('{isGridLayout && <ChannelPlanBadges');
    const rpmAt = card.indexOf('channel.rpm_limit > 0 || currentRpm > 0');
    assert.ok(primaryAt > 0 && gridBadgeAt > primaryAt, '网格档徽章排在 primaryModel 之后');
    assert.ok(rpmAt > gridBadgeAt, '网格档徽章排在实时 RPM 之前');
    assert.ok(!card.slice(primaryAt, gridBadgeAt).includes('</div>'), '主模型与徽章同一行 metadata');
    assert.doesNotMatch(card, /<ChannelPlanBadges[^>]*maxVisible=/, '默认 3 档，不在调用处另设');
    // 徽章数据源：渠道自己的 access_plan_ids 解算，plansLoaded 由方案清单是否真拉到决定
    assert.match(card, /const boundPlans = useMemo\(\(\) => resolveChannelBoundPlans\(channel, accessPlans\),/);
    assert.match(card, /const plansLoaded = Array\.isArray\(accessPlans\) && accessPlans\.length > 0;/);
});
