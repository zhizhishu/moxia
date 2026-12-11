// Run from web/: node --test tests/channel-gate-hints.test.cjs
//
// 限流卡（src/components/modules/channel/form/SchedulingSections.tsx）的文案位置规矩：
//   1 卡里不再有任何「行内提示段」：gateNoQueueHint / gateQueueNeedsLimit 都不许当 <p> 渲染
//   2 「先设同时请求上限，才会有排队」只在【禁用状态的排队按钮 title】上出现（鼠标悬停才知道为什么点不动）
//   3 底行摘要只在真有闸门（同时上限 > 0 或 RPM > 0）时出现；两个都是 0 就整段不画，
//      不许退化成一句裸的「不限」（gateUnlimited 只允许作为摘要里的分句参数）
//
// useSchedulingSections 是纯函数 hook（只吃 context + 一个 query hook），这里直接调用它，
// 断言返回的 gateCard 元素树，属于真渲染而不是源码文本检查。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const jsxRuntime = {
    jsx: (type, props) => ({ type, props }),
    jsxs: (type, props) => ({ type, props }),
    Fragment: 'Fragment',
};
// 插值也吐出来，才看得见摘要到底拿到了哪几段
const tWithValues = (ns) => (key, values) => (values && Object.keys(values).length
    ? `${key}(${JSON.stringify(values)})`
    : key);

const { useSchedulingSections } = load('src/components/modules/channel/form/SchedulingSections.tsx', {
    'react/jsx-runtime': jsxRuntime,
    'react': { useState: (v) => [v, () => {}], useMemo: (fn) => fn(), useCallback: (fn) => fn() },
    '@/api/endpoints/channel': { useChannelRPMs: () => ({ data: undefined }), channelRPMOf: () => 0 },
    '@/components/ui/input': { Input: 'Input' },
    '@/components/ui/switch': { Switch: 'Switch' },
    '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
    './SectionPrimitives': { HelpTip: 'HelpTip' },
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

const baseForm = (extra = {}) => ({
    name: 'ch', type: 0, priority: 0, max_concurrent: 0, rpm_limit: 0, tpm_limit: 0,
    queue_size: 0, queue_timeout_ms: 0, race_mode: false, race_key_concurrency: 2, race_delay_ms: 0,
    ...extra,
});

function gateCard(formData) {
    const writes = [];
    const { gateCard: card } = useSchedulingSections({
        formData,
        onFormDataChange: (next) => writes.push(next),
        t: tWithValues('channel.form'),
        idPrefix: 'channel',
        channelId: undefined,
    });
    const paragraphs = collect(card, (node) => node.type === 'p');
    const radios = collect(card, (node) => node.props?.role === 'radio');
    const queueButton = radios.find((node) => text(node).includes('gateFullQueue'));
    const rejectButton = radios.find((node) => text(node).includes('gateFullReject'));
    return { card, writes, paragraphs, radios, queueButton, rejectButton, body: text(card) };
}

test('限流卡根节点不携带任何 col-span-*（列宽只由桌面父栅格的 4 / 8 / 12 统一分配）', () => {
    for (const formData of [baseForm(), baseForm({ max_concurrent: 4, rpm_limit: 30, queue_size: 5, queue_timeout_ms: 1500 })]) {
        const { card } = gateCard(formData);
        assert.equal(card.type, 'div', 'gateCard 根节点仍是 div');
        const className = String(card.props.className ?? '');
        assert.doesNotMatch(className, /col-span-/, '根节点不许自带宽列覆盖（会和父级 [&>*]:col-span-4 / lg:[&>*]:col-span-6 抢层叠）');
        assert.doesNotMatch(className, /\bmd:col-span-\d|\blg:col-span-\d/, '旧宽列覆盖已删，不许回流');
        // 外观跟着 D3 走：桌面限流卡是一块 Region（发丝描边由 globals 里 [data-slot="region"] 给，
        // 所以类名里不写 border/shadow），8pt 节奏保持不变，只掉列宽断言。
        for (const token of ['space-y-4', 'rounded-2xl', 'bg-surface-region', 'p-4']) {
            assert.ok(className.split(/\s+/).includes(token), `根节点丢了 ${token}`);
        }
        assert.equal(card.props['data-slot'], 'region', '桌面限流卡要标 data-slot="region"');
    }
});

test('行内提示段全部消失：卡里没有任何「不配排队＝…」「先设同时请求上限…」的段落', () => {
    for (const formData of [baseForm(), baseForm({ max_concurrent: 3 }), baseForm({ max_concurrent: 0, queue_size: 5 })]) {
        const view = gateCard(formData);
        for (const paragraph of view.paragraphs) {
            const body = text(paragraph);
            assert.doesNotMatch(body, /gateNoQueueHint/, 'gateNoQueueHint 不许再当段落渲染');
            assert.doesNotMatch(body, /gateQueueNeedsLimit/, 'gateQueueNeedsLimit 只许出现在按钮 title');
        }
        assert.doesNotMatch(view.body, /gateNoQueueHint/);
    }
});

test('排队按钮在没设同时上限时禁用，并把「先设上限」挂在 title 上说清原因', () => {
    const view = gateCard(baseForm({ max_concurrent: 0 }));
    assert.equal(view.queueButton.props.disabled, true);
    assert.match(String(view.queueButton.props.title ?? ''), /gateQueueNeedsLimit/);
    assert.equal(view.rejectButton.props.disabled, undefined, '「立刻回错」永远可点');
});

test('设了同时上限就解除禁用，title 也不再留那句「先设上限」', () => {
    const view = gateCard(baseForm({ max_concurrent: 4 }));
    assert.ok(!view.queueButton.props.disabled);
    assert.doesNotMatch(String(view.queueButton.props.title ?? ''), /gateQueueNeedsLimit/);
});

test('两个闸门都是 0 时不画底行摘要（不再退化成一句裸的「不限」）', () => {
    const view = gateCard(baseForm({ max_concurrent: 0, rpm_limit: 0, tpm_limit: 0 }));
    assert.doesNotMatch(view.body, /gateSummaryLine/, '没闸门就没有摘要');
    const standalone = collect(view.card, (node) => node.type === 'p' && text(node) === 'gateUnlimited');
    assert.equal(standalone.length, 0, 'gateUnlimited 不许单独成段');
});

test('只要有一个闸门大于 0 就给摘要，且句子里带上各自的分量', () => {
    const withMax = gateCard(baseForm({ max_concurrent: 4, rpm_limit: 0 }));
    const summaryMax = withMax.paragraphs.find((node) => text(node).includes('gateSummaryLine'));
    assert.ok(summaryMax, '只设同时上限也要有摘要');
    assert.match(text(summaryMax), /gateMaxPhrase/);
    assert.match(text(summaryMax), /gateSummaryReject/, '没排队时说明满了立刻回错');

    const withRpm = gateCard(baseForm({ max_concurrent: 0, rpm_limit: 30 }));
    const summaryRpm = withRpm.paragraphs.find((node) => text(node).includes('gateSummaryLine'));
    assert.ok(summaryRpm, '只设 RPM 也要有摘要');
    assert.match(text(summaryRpm), /gateRpmPhrase/);
    assert.match(text(summaryRpm), /gateUnlimited/, '缺的那一半用「不限」当分句参数，而不是另起一段');

    const queuing = gateCard(baseForm({ max_concurrent: 2, rpm_limit: 0, queue_size: 5, queue_timeout_ms: 1500 }));
    assert.match(text(queuing.paragraphs.find((node) => text(node).includes('gateSummaryLine'))), /gateSummaryQueue/);
});
