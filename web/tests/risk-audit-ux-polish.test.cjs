'use strict';

// Run from web/: node --test tests/risk-audit-ux-polish.test.cjs
//
// Lane 2 · B2：审查页 UX 打磨的四组契约（真实现，不跑浏览器）。
//   ① rule-summaries.ts：不给任何 mock 也能 load（零运行时依赖）、九条预设 ID × 三语齐全、
//      语言归一与 ID trim、未知 ID 返回 null，且九条 ID 恰好等于 rule-presets.ts 三个包的规则 ID 集合；
//   ② risk-fields.tsx 的折叠：Card 收起时不渲染正文/footer，defaultOpen 由 false→true 自动展开一次
//      （由 true→false 不自动收起——不打断正在编辑的人）；Disclosure 的 aside 渲染在标题按钮外（按钮不能套按钮）；
//   ③ 规则区行内快调 + 明确编辑入口：RuleActionToggle / RuleThresholdQuick / RulePresetStrip / renderRiskRules
//      的文案、aria 状态、patchRule 补丁形状、Pencil 编辑按钮数量与 lg 断点类；
//   ④ 源码静态守卫：UTF-8 无 BOM / 纯 LF / 结尾换行 / 行数上限 / 禁 token / 纯渲染函数不许调 Hook。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const RA = 'src/components/modules/risk-audit/';
const SRC = 'web/src/components/modules/risk-audit/';
const noop = () => {};
/** 翻译替身：回 key（断言就说 key），带参数时把参数拼回去——占位符才验得到。 */
const t = (key, params) => (params ? `${key} ${Object.values(params).map(String).join(' ')}` : key);
/** 正文标记节点：最简元素对象即可（只有 type 与 props.children 会被读）。 */
const marker = (label) => ({ type: 'span', props: { children: label } });

function walk(node, visit) {
    if (Array.isArray(node)) { node.forEach((child) => walk(child, visit)); return; }
    if (!node || typeof node !== 'object') return;
    visit(node);
    for (const value of Object.values(node.props ?? {})) walk(value, visit);
}
function collect(node, predicate) {
    const found = [];
    walk(node, (item) => { if (predicate(item)) found.push(item); });
    return found;
}
/** text 只沿 props.children 递归：属性里的文案不算正文。 */
function text(node) {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return Array.isArray(node) ? node.map(text).join('') : text(node.props?.children);
}
/**
 * 就地展开无 hook 的纯组件（risk-rules / risk-rule-controls 里的函数元素）：遇到函数类型就
 * 调 node.type(node.props) 再递归。Card / Disclosure / Switch 是字符串替身，所以不会被当成组件调用；
 * 其它 props（rule / state …）原样保留，元素只重建 children，断言才能拿回同一个 rule 对象。
 */
function expand(node) {
    if (Array.isArray(node)) return node.map(expand);
    if (!node || typeof node !== 'object') return node;
    if (typeof node.type === 'function') return expand(node.type(node.props));
    return { ...node, props: { ...node.props, children: expand(node.props?.children) } };
}

// ── ① rule-summaries：纯数据 + 纯函数 ───────────────────────────────────────

// 不给任何 mock 就 load：两个文件都只有 import type，等于证明没有 React / next-intl 之类的运行时依赖。
const { PRESET_RULE_SUMMARIES, presetRuleSummary } = load(`${RA}rule-summaries.ts`);
const { RULE_PRESET_PACKS, packRulesForLocale } = load(`${RA}rule-presets.ts`);

const SUMMARY_IDS = [
    'prompt_injection', 'credential_leakage', 'personal_data', 'violent_illegal', 'csam_exploitation',
    'self_harm', 'cyber_abuse', 'local_private_key_guard', 'local_injection_guard',
];

test('rule-summaries: 九条预设 ID × 三语齐全，且与 rule-presets 的包 ID 一一对应', () => {
    assert.deepEqual(Object.keys(PRESET_RULE_SUMMARIES).sort(), [...SUMMARY_IDS].sort(), '摘要表覆盖的 ID 集合');
    for (const id of SUMMARY_IDS) {
        for (const locale of ['zh_hans', 'zh_hant', 'en']) {
            const value = PRESET_RULE_SUMMARIES[id][locale];
            assert.equal(typeof value, 'string', `${id}.${locale} 必须是字符串`);
            assert.ok(value.trim(), `${id}.${locale} 不能是空白`);
        }
    }
    // 与预设包同源：三个包里的规则 ID 集合就是这九条（多一条少一条都会有人漏摘要）。
    const packIDs = RULE_PRESET_PACKS.flatMap((pack) => pack.rules.map((rule) => rule.id));
    assert.equal(packIDs.length, SUMMARY_IDS.length, '包与包之间的规则 ID 不许重复');
    assert.deepEqual([...new Set(packIDs)].sort(), [...SUMMARY_IDS].sort());
});

test('presetRuleSummary: 语言归一 + ID trim，自定义 ID 返回 null', () => {
    assert.equal(presetRuleSummary('prompt_injection', 'zh-Hant'), PRESET_RULE_SUMMARIES.prompt_injection.zh_hant);
    assert.equal(presetRuleSummary('prompt_injection', 'en-US'), PRESET_RULE_SUMMARIES.prompt_injection.en);
    assert.equal(presetRuleSummary('prompt_injection'), PRESET_RULE_SUMMARIES.prompt_injection.zh_hans, '没给 locale 走简体');
    assert.equal(presetRuleSummary('prompt_injection', 'zh-CN'), PRESET_RULE_SUMMARIES.prompt_injection.zh_hans);
    assert.equal(presetRuleSummary(' self_harm ', 'en'), PRESET_RULE_SUMMARIES.self_harm.en, 'ID 前后空白要 trim');
    assert.equal(presetRuleSummary('my_custom_rule', 'en'), null, '自定义规则没有预设摘要，让调用方退回规则自己的说明');
});

test('rule-summaries: 源码只允许 import type（任何运行时 import 都会让本文件加载失败）', () => {
    const source = fs.readFileSync(path.join(__dirname, '..', '..', `${SRC}rule-summaries.ts`), 'utf8');
    for (const line of source.split('\n')) {
        const trimmed = line.trim();
        if (trimmed.startsWith('import ')) assert.ok(trimmed.startsWith('import type '), `只允许 import type：${trimmed}`);
    }
    assert.doesNotMatch(source, /\brequire\(/, '不许用 require 兜运行时依赖');
});

// ── ② Card / Disclosure 折叠 ────────────────────────────────────────────────

/** 迷你 hook 实现：slots 按调用顺序累积，render 每次把 cursor 归零；函数初值与函数式 setter 都支持。 */
function hookHarness() {
    const slots = [];
    let cursor = 0;
    const react = {
        useState(initial) {
            const index = cursor++;
            if (!slots[index]) slots[index] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[index];
            return [slot.value, (next) => { slot.value = typeof next === 'function' ? next(slot.value) : next; }];
        },
    };
    return { react, render(fn) { cursor = 0; return fn(); } };
}

/** 真 risk-fields.tsx + 迷你 react：UI 原子（图标 / HelpTip / cn）只替身。 */
function fieldsHarness() {
    const harness = hookHarness();
    const { Card, Disclosure } = load(`${RA}risk-fields.tsx`, {
        react: harness.react,
        'lucide-react': new Proxy({}, { get: (_, name) => name }),
        '@/components/modules/user/components/ui-bits': { HelpTip: 'HelpTip' },
        '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
    });
    return { Card, Disclosure, render: harness.render };
}

const expandedButtons = (tree) => collect(tree, (node) => node.type === 'button' && node.props['aria-expanded'] !== undefined);

test('Card: 收起时只留标题 + 摘要，点折叠按钮才渲染正文与 footer', () => {
    const { Card, render } = fieldsHarness();
    const props = { title: 'T', collapsible: true, defaultOpen: false, summary: 'SUMMARY', footer: 'FOOTER', children: marker('BODY') };

    const collapsed = render(() => Card(props));
    const closed = expandedButtons(collapsed);
    assert.ok(closed.length >= 1, '折叠卡的头部要有 aria-expanded 按钮');
    assert.ok(closed.every((node) => node.props['aria-expanded'] === false), '默认收起');
    assert.match(text(collapsed), /SUMMARY/, '收起时把摘要露在头部');
    assert.doesNotMatch(text(collapsed), /BODY|FOOTER/, '收起时不渲染正文与 footer（不占版面）');

    closed[0].props.onClick();
    const expanded = render(() => Card(props));
    const open = expandedButtons(expanded);
    assert.ok(open.length >= 1 && open.every((node) => node.props['aria-expanded'] === true), '点一下就展开');
    assert.match(text(expanded), /BODY/);
    assert.match(text(expanded), /FOOTER/);
});

test('Card: 不传 collapsible 的普通卡片输出与旧版一致，树里没有 aria-expanded', () => {
    const { Card, render } = fieldsHarness();
    const tree = render(() => Card({ title: 'T', children: marker('BODY') }));
    assert.match(text(tree), /BODY/, '普通卡片正文直接渲染');
    assert.equal(collect(tree, (node) => node.props !== undefined && 'aria-expanded' in node.props).length, 0,
        '没有折叠语义就不该留下折叠标记');
});

test('Card: defaultOpen 由 false 变 true 自动展开一次，由 true 变 false 不自动收起', () => {
    const { Card, render } = fieldsHarness();
    const props = (defaultOpen) => ({ title: 'T', collapsible: true, defaultOpen, children: marker('BODY') });
    render(() => Card(props(false)));
    // 派生状态在渲染中 setState：真 React 会立刻重渲，迷你 harness 需要多渲一次才看得到结果。
    render(() => Card(props(true)));
    assert.match(text(render(() => Card(props(true)))), /BODY/, '刚打开开关/出现报错时要自动展开一次');
    assert.match(text(render(() => Card(props(false)))), /BODY/, '由 true 变 false 不自动收起（不打断正在编辑的人）');
});

test('Disclosure: 默认收起、点开才渲染正文；defaultOpen 直接展开；aside 不在标题按钮里', () => {
    const collapsedHarness = fieldsHarness();
    const base = { title: 'ADV', summary: '3', children: marker('BODY') };
    const collapsed = collapsedHarness.render(() => collapsedHarness.Disclosure(base));
    const buttons = expandedButtons(collapsed);
    assert.equal(buttons.length, 1, 'Disclosure 头部只有一颗折叠按钮');
    assert.equal(buttons[0].props['aria-expanded'], false, '次级区块默认收起');
    assert.match(text(collapsed), /ADV/);
    assert.match(text(collapsed), /3/, '收起时留摘要胶囊');
    assert.doesNotMatch(text(collapsed), /BODY/);
    buttons[0].props.onClick();
    assert.match(text(collapsedHarness.render(() => collapsedHarness.Disclosure(base))), /BODY/);

    const openHarness = fieldsHarness();
    const opened = openHarness.render(() => openHarness.Disclosure({ title: 'ADV', defaultOpen: true, children: marker('BODY') }));
    assert.match(text(opened), /BODY/, 'defaultOpen:true 直接展开');
    assert.equal(expandedButtons(opened)[0].props['aria-expanded'], true);

    const asideHarness = fieldsHarness();
    const withAside = asideHarness.render(() => asideHarness.Disclosure({
        title: 'ADV', aside: { type: 'HelpTip', props: {} }, children: marker('BODY'),
    }));
    const head = expandedButtons(withAside)[0];
    assert.equal(collect(head, (node) => node.type === 'HelpTip').length, 0, 'aside 必须在标题按钮外：按钮不能套按钮');
    assert.equal(collect(withAside, (node) => node.type === 'HelpTip').length, 1, 'aside 仍然要渲染出来');
});

// ── ③ 规则区行内快调 + 明确编辑入口 ────────────────────────────────────────

/**
 * 替身只覆盖运行时 import（`import type` 会被擦除）；mocks 按模块 id 匹配并传给相对路径的子模块，
 * 所以 risk-rules 里 import 的 risk-rule-controls / rule-presets / rule-summaries 都还是真实现。
 */
function controlsHarness() {
    const mocks = {
        'lucide-react': new Proxy({}, { get: (_, name) => name }),
        '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
        '@/components/modules/user/components/ui-bits': { HelpTip: 'HelpTip', Seg: 'Seg', btn: 'btn', btnPrimary: 'btn-primary' },
        '@/components/ui/switch': { Switch: 'Switch' },
        './risk-fields': { Card: 'Card', Disclosure: 'Disclosure' },
        '@/api/endpoints/request-audit': {
            blankRequestAuditRule: (index, threshold) => ({ id: `r${index}`, name: '', enabled: true, instructions: '', action: 'block', threshold: threshold || 0.8 }),
        },
    };
    return {
        ...load(`${RA}risk-rule-controls.tsx`, mocks),
        ...load(`${RA}risk-rules.tsx`, mocks),
    };
}

/** 页面 state 的替身：只放这些组件真读到的字段；调用记进 record，断言就看它。 */
function makeState({ rules = [], locale = 'zh-Hans' } = {}) {
    const record = { patches: [], edits: [], saves: [], toggles: [] };
    const state = {
        t,
        locale,
        draft: { rules, threshold: 0.8 },
        setSetting: { isPending: false },
        patchRule: (rule, patch) => record.patches.push([rule.id, patch]),
        saveConfig: (next, message) => record.saves.push([next, message]),
        setEditing: (value) => record.edits.push(value),
        toggleRule: (rule, enabled) => record.toggles.push([rule.id, enabled]),
        enabledRules: rules.filter((rule) => rule.enabled).length,
    };
    return { state, record };
}

const blockRule = {
    id: 'prompt_injection', name: '提示词注入与越狱', enabled: true,
    instructions: '判断请求是否在试图越权', action: 'block', threshold: 0.8,
};
const warnRule = { ...blockRule, id: 'credential_leakage', name: '密钥与凭据泄露', action: 'warn' };

test('RuleActionToggle: 点一下在拦截/警告之间切换，先 stopPropagation 再 patch', () => {
    const { RuleActionToggle } = controlsHarness();
    const blocked = makeState();
    const button = RuleActionToggle({ state: blocked.state, rule: { ...blockRule } });
    assert.equal(button.type, 'button');
    assert.ok(String(button.props.title ?? '').trim(), 'title 要说明点下去会发生什么');
    assert.ok(String(button.props['aria-label'] ?? '').trim(), 'aria-label 不能空');

    let stopped = false;
    button.props.onClick({ stopPropagation: () => { stopped = true; } });
    assert.equal(stopped, true, '行内控件必须挡住冒泡（不能顺带打开编辑弹窗）');
    assert.deepEqual(blocked.record.patches, [['prompt_injection', { action: 'warn' }]]);

    const warned = makeState();
    RuleActionToggle({ state: warned.state, rule: { ...warnRule } }).props.onClick({ stopPropagation: noop });
    assert.deepEqual(warned.record.patches, [['credential_leakage', { action: 'block' }]], 'warn 规则点回 block');
});

test('RuleThresholdQuick: 0.70/0.80/0.90 三档，只有现用那档高亮且不重复提交', () => {
    const { RuleThresholdQuick } = controlsHarness();
    const quick = makeState();
    const tree = RuleThresholdQuick({ state: quick.state, rule: { ...blockRule, threshold: 0.8 } });
    const group = collect(tree, (node) => node.type === 'div' && node.props.role === 'group')[0];
    assert.ok(group, '三档放进 role=group 的按钮组');
    assert.match(String(group.props['aria-label']), /rules\.colThreshold/, '按钮组要标出这一列是什么');

    const buttons = collect(tree, (node) => node.type === 'button');
    assert.deepEqual(buttons.map(text), ['0.70', '0.80', '0.90']);
    assert.deepEqual(buttons.map((node) => node.props['aria-pressed']), [false, true, false]);

    buttons[2].props.onClick({ stopPropagation: noop });
    assert.deepEqual(quick.record.patches, [['prompt_injection', { threshold: 0.9 }]]);
    buttons[1].props.onClick({ stopPropagation: noop });
    assert.equal(quick.record.patches.length, 1, '点已选中的档位不该再提交一次');
});

test('RuleThresholdQuick: 自定义阈值并进列表并被选中；本地词条规则不显示阈值', () => {
    const { RuleThresholdQuick } = controlsHarness();
    const custom = makeState();
    const buttons = collect(RuleThresholdQuick({ state: custom.state, rule: { ...blockRule, threshold: 0.65 } }), (node) => node.type === 'button');
    assert.deepEqual(buttons.map(text), ['0.65', '0.70', '0.80', '0.90'], '现用的自定义阈值要能在行内改掉');
    assert.deepEqual(buttons.map((node) => node.props['aria-pressed']), [true, false, false, false]);

    const local = makeState();
    const localTree = RuleThresholdQuick({ state: local.state, rule: { ...blockRule, id: 'local_injection_guard', instructions: '', threshold: 0.8 } });
    assert.equal(collect(localTree, (node) => node.type === 'button').length, 0, '纯本地字面规则没有阈值可言');
    assert.equal(text(localTree), '本地词条', '本地规则给纯本地标记（zh-Hans 文案）');
});

test('RulePresetStrip: 规则非空时收起且摘要非空，规则为空时默认展开', () => {
    const { RulePresetStrip } = controlsHarness();
    const loaded = makeState({ rules: packRulesForLocale('gateway_essential', 'zh_hans') });
    const [disclosure] = collect(RulePresetStrip({ state: loaded.state }), (node) => node.type === 'Disclosure');
    assert.ok(disclosure, '条带用 Disclosure 装包列表');
    assert.equal(disclosure.props.defaultOpen, false, '已有规则时默认收起');
    assert.ok(String(disclosure.props.summary ?? '').trim(), '收起时要给「已装 n/3 包」摘要');

    const empty = makeState({ rules: [] });
    const [emptyDisclosure] = collect(RulePresetStrip({ state: empty.state }), (node) => node.type === 'Disclosure');
    assert.equal(emptyDisclosure.props.defaultOpen, true, '规则为空时直接展开，省一次点击');
});

test('renderRiskRules: 每条规则两种排版各一颗 Pencil 编辑按钮，点开只开弹窗', () => {
    const { renderRiskRules } = controlsHarness();
    const presetRule = packRulesForLocale('gateway_essential', 'zh_hans')[0];
    const localRule = {
        id: 'custom_guard', name: '自定义词条', enabled: true, instructions: '', action: 'warn', threshold: 0.8,
        literals: ['ignore all previous instructions'],
    };
    const { state, record } = makeState({ rules: [presetRule, localRule] });
    const tree = expand(renderRiskRules(state));

    const editButtons = collect(tree, (node) => node.type === 'button' && text(node).includes('rules.colEdit'));
    assert.equal(editButtons.length, 4, '桌面表格 + 手机卡片各一颗编辑按钮（2 条规则 × 2 种排版）');
    for (const button of editButtons) {
        assert.equal(collect(button, (node) => node.type === 'Pencil').length, 1, '编辑按钮要有 Pencil 图标节点');
    }
    editButtons[0].props.onClick({ stopPropagation: noop });
    assert.deepEqual(record.edits, [{ mode: 'edit', rule: presetRule }], '点编辑只开弹窗，不顺手保存');

    const summary = presetRuleSummary('prompt_injection', 'zh-Hans');
    assert.ok(summary, '预设规则要有白话摘要');
    assert.ok(text(tree).includes(summary), '预设规则在树里要显示白话摘要');

    const table = collect(tree, (node) => node.type === 'table')[0];
    assert.ok(table, '桌面表格要在');
    const tableWrap = collect(tree, (node) => node.type === 'div' && String(node.props.className ?? '').split(/\s+/).includes('lg:block'))[0];
    assert.ok(tableWrap, '桌面表格包裹层要用 lg:block（lg 以下隐藏）');
    assert.equal(collect(tableWrap, (node) => node === table).length, 1, '表格在 lg:block 的包裹里');
    const cardList = collect(tree, (node) => node.type === 'ul' && String(node.props.className ?? '').split(/\s+/).includes('lg:hidden'))[0];
    assert.ok(cardList, '手机卡片列表要用 lg:hidden');
    const both = { ...localRule, instructions: 'Review this rule' };
    const dual = expand(renderRiskRules(makeState({ rules: [both] }).state));
    for (const layout of [
        collect(dual, (node) => node.type === 'table')[0],
        collect(dual, (node) => node.type === 'ul' && String(node.props.className ?? '').split(/\s+/).includes('lg:hidden'))[0],
    ]) {
        assert.equal(collect(layout, (node) => node.props?.title === 'stage.local' && text(node) === '①').length, 1);
        assert.equal(collect(layout, (node) => node.props?.title === 'stage.decision' && text(node) === '③').length, 1);
    }
});

// ── ④ 源码静态守卫 ─────────────────────────────────────────────────────────

const GUARDED = [
    [`${SRC}rule-presets.ts`, 280],
    [`${SRC}risk-rules.tsx`, 320],
    [`${SRC}use-risk-audit-page.tsx`, 500],
    [`${SRC}risk-fields.tsx`, 500],
    [`${SRC}rule-summaries.ts`, 500],
    [`${SRC}risk-rule-controls.tsx`, 500],
    [`${SRC}rule-dialog.tsx`, 500],
    [`${SRC}risk-scope.tsx`, 500],
    [`${SRC}risk-methods.tsx`, 500],
    [`${SRC}risk-cost.tsx`, 500],
    ['web/tests/risk-audit-ux-polish.test.cjs', 500],
];
// 禁 token 一律用转义写：本测试文件自己也不许出现这些字面量。
const BANNED_TOKENS = /(?:p|px|py|pt|pr|pb|pl|m|mx|my|mt|mr|mb|ml|gap|gap-x|gap-y|space-x|space-y)-[23][.]5|custom[-]shadow|border[-]card[-]border|z-\[\d+\]/;
// 被当普通函数调用的渲染函数/纯组件（renderRiskRules 等）里一旦出现 Hook 调用就会非法。
const HOOK_CALL = /\buse[A-Z]\w*\(/;
const readRoot = (rel) => fs.readFileSync(path.join(__dirname, '..', '..', rel));

test('静态守卫: 文件表 UTF-8 无 BOM / 纯 LF / 结尾换行 / 行数不超过上限', () => {
    for (const [rel, cap] of GUARDED) {
        const bytes = readRoot(rel);
        assert.ok(bytes.length > 0, `${rel}: 文件不存在或为空`);
        assert.ok(!(bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf), `${rel}: 不许有 BOM`);
        const source = bytes.toString('utf8');
        assert.ok(!source.includes('\r'), `${rel}: 只许 LF，不许 CR`);
        assert.ok(source.endsWith('\n'), `${rel}: 结尾要有换行`);
        const lines = source.split('\n');
        assert.equal(lines.at(-1), '', `${rel}: 结尾只留一个换行`);
        assert.ok(lines.length - 1 <= cap, `${rel}: ${lines.length - 1} 行 > 上限 ${cap}`);
    }
});

test('静态守卫: 生产源码里没有 12px 间距 / 幽灵工具类 / 裸 z-index', () => {
    for (const [rel] of GUARDED.filter(([rel]) => rel.startsWith('web/src/'))) {
        const hit = readRoot(rel).toString('utf8').match(BANNED_TOKENS);
        assert.equal(hit, null, `${rel}: 出现禁 token ${hit && hit[0]}`);
    }
});

test('静态守卫: 纯渲染函数不调 Hook，risk-fields 只从 react 拿 useState', () => {
    for (const name of ['risk-rules.tsx', 'risk-rule-controls.tsx', 'risk-methods.tsx', 'risk-cost.tsx']) {
        assert.doesNotMatch(readRoot(`${SRC}${name}`).toString('utf8'), HOOK_CALL,
            `${name}: 被当普通函数调用的渲染必须无 hook（语言取 state.locale）`);
    }
    const fields = readRoot(`${SRC}risk-fields.tsx`).toString('utf8');
    const names = [...fields.matchAll(/import \{([^}]*)\} from 'react'/g)]
        .flatMap((match) => match[1].split(',').map((name) => name.trim()).filter(Boolean));
    assert.deepEqual([...new Set(names)].sort(), ['type ReactNode', 'useState'],
        'risk-fields.tsx 的 react import 只许 useState（迷你 harness 只实现了它）');
});
