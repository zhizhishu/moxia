'use strict';

// Run from web: node --test tests/model-audit-mobile-ui.test.cjs
//
// Track 19：检测页移动端重构 —— MultiPicker 的两个断点、选模型边框溢出与
// 「搜不到」的根治，以及「明确全不选」不再回退到第一个模型。
//
// 这里驱动的是真实组件：MultiPicker 在两个断点各挂一次，use-audit-page-state
// 也真跑一遍 hook。源码正则只用来守文件预算/LF/几个不可退的标记，行为一律走
// 真实元素树与真实事件回调。

const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findElement, findAll, squash, text } = require('./hlwy-harness.cjs');

const read = (rel) => readFileSync(path.join(__dirname, '..', rel), 'utf8');
const physicalLines = (src) => src.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n').length;
const hasToken = (cls, token) => new RegExp(`(^|\\s)${token.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(\\s|$)`).test(cls);

function mountRuntime(mobile) {
    const runtime = createRuntime();
    const seen = { snapshots: [], serverSnapshots: [], subscribe: null };
    const react = {
        ...runtime.react,
        useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot) {
            seen.subscribe = subscribe;
            seen.snapshots.push(getSnapshot());
            seen.serverSnapshots.push(typeof getServerSnapshot === 'function' ? getServerSnapshot() : undefined);
            return mobile;
        },
    };
    return { runtime, react, seen };
}

const OPTIONS = [
    { value: 'deepseek-v4.1-flash', label: 'deepseek-v4.1-flash', keywords: '职业渠道 #3', hint: '职业渠道' },
    { value: 'zai-glm-5-3', label: 'zai-glm-5-3', keywords: 'GLM 智谱 #7', hint: '智谱渠道' },
    { value: 'claude-opus-5-5', label: 'claude-opus-5-5', keywords: 'Anthropic 直连', hint: '直连渠道' },
];

function mountPicker(props, { mobile, controlled = false, initial = [] } = {}) {
    const { runtime, react, seen } = mountRuntime(mobile);
    const captured = { dialog: null, sheet: null, popover: null };
    const { MultiPicker } = load('src/components/modules/model-audit/MultiPicker.tsx', {
        react,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/dialog': {
            Dialog: (p) => { captured.dialog = p; return { type: 'Dialog', props: p }; },
            DialogTrigger: (p) => ({ type: 'DialogTrigger', props: p }),
            DialogContent: (p) => { captured.sheet = p; return { type: 'DialogContent', props: p }; },
            DialogTitle: (p) => ({ type: 'DialogTitle', props: p }), DialogDescription: (p) => ({ type: 'DialogDescription', props: p }),
        },
        '@/components/ui/popover': {
            Popover: (p) => { captured.popoverRoot = p; return { type: 'Popover', props: p }; },
            PopoverTrigger: (p) => ({ type: 'PopoverTrigger', props: p }), PopoverContent: (p) => { captured.popover = p; return { type: 'PopoverContent', props: p }; },
        },
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
    });
    const base = { value: [], onChange: () => {}, options: OPTIONS, ariaLabel: '选择要检测的模型', ...props };
    const values = [];
    function Harness() {
        const [value, setValue] = react.useState(initial);
        return {
            type: MultiPicker,
            props: { ...base, value, onChange: (next) => { values.push(next); setValue(next); } },
        };
    }
    const mount = {
        runtime,
        seen,
        captured,
        values,
        render() {
            return controlled ? runtime.render(Harness, {}) : runtime.render(MultiPicker, base);
        },
        open() {
            const change = captured.dialog?.onOpenChange ?? captured.popoverRoot.onOpenChange;
            change(true);
            return mount.render();
        },
        query(tree, value) {
            findElement(tree, (n) => n.type === 'input').props.onChange({ target: { value } });
            return mount.render();
        },
        optionRows(tree) {
            return findAll(tree, (n) => n.type === 'button' && n.props.role === 'checkbox');
        },
    };
    mount.render();
    return mount;
}

const triggerOf = (tree) => findElement(tree, (n) => n.type === 'button' && n.props['aria-label'] === '选择要检测的模型');

test('multi-picker: 手机是底部抽屉（定高/安全区/去重关闭钮），不是居中小弹层', () => {
    const p = mountPicker({ value: ['zai-glm-5-3'], onChange: () => {} }, { mobile: true });
    const tree = p.open();
    const sheet = p.captured.sheet;
    assert.ok(sheet, '手机必须走共享 Dialog');
    const cls = sheet.className;
    for (const token of [
        'inset-x-0', 'bottom-0', 'top-auto', 'translate-x-0', 'translate-y-0',
        'w-full', 'max-w-full', 'rounded-t-2xl', 'rounded-b-none', 'max-h-[85dvh]',
        'flex', 'flex-col', 'overflow-hidden', 'p-0', 'pb-[max(0.75rem,env(safe-area-inset-bottom))]',
    ]) {
        assert.ok(hasToken(cls, token), `抽屉必须带 ${token}（拿到：${cls}）`);
    }
    // 共享 DialogContent 自带右上角关闭钮：抽屉自己有一个 44px 的，不能长出两个。
    assert.equal(sheet.showCloseButton, false, '默认关闭钮必须关掉，只留抽屉自己的');

    const title = findElement(tree, (n) => n.props?.tabIndex === -1);
    assert.ok(title, '标题要可聚焦但不是输入框（手机不弹软键盘）');
    assert.equal(squash(title), '选择要检测的模型');
    const close = findElement(tree, (n) => n.type === 'button' && n.props['aria-label'] === '关闭');
    assert.ok(close, '抽屉要有自己的关闭钮');
    assert.ok(hasToken(close.props.className, 'size-11'), '关闭钮 44px');
    const done = findElement(tree, (n) => n.type === 'button' && squash(n).startsWith('完成'));
    assert.ok(done, '底部要有「完成」');
    assert.equal(squash(done), '完成（已选 1 项）');
    assert.ok(hasToken(done.props.className, 'h-11'), '完成钮 44px');
    assert.match(squash(tree), /已选 1/);

    // 列表是抽屉里唯一滚动的层：定高 + 内部滚动 + iOS 惯性。
    const list = findElement(tree, (n) => String(n.props?.className || '').includes('[-webkit-overflow-scrolling:touch]'));
    assert.ok(list, '列表要自己滚');
    for (const token of ['min-h-0', 'flex-1', 'overflow-y-auto', 'overscroll-contain']) {
        assert.ok(hasToken(list.props.className, token), `抽屉列表必须带 ${token}`);
    }
});

test('multi-picker: 抽屉不给输入框自动聚焦，键盘不会一开就顶上来', () => {
    const p = mountPicker({}, { mobile: true });
    const tree = p.open();
    const inputs = findAll(tree, (n) => n.type === 'input');
    assert.equal(inputs.length, 1, '只有一个搜索框');
    assert.equal(inputs[0].props.autoFocus, undefined, 'autoFocus 会直接弹软键盘');
    // 打开时拦截 Radix 的默认聚焦，手动把焦点放到标题上（标题可聚焦但不是输入框）。
    let prevented = false;
    p.captured.sheet.onOpenAutoFocus({ preventDefault: () => { prevented = true; } });
    assert.equal(prevented, true, '必须 preventDefault，否则 Radix 会聚焦第一个可聚焦元素');
    const focusCalls = [];
    findAll(tree, (n) => n.props?.tabIndex === -1)[0].props.ref.current = { focus: () => focusCalls.push('title') };
    findElement(tree, (n) => n.type === 'input').props.ref.current = { focus: () => focusCalls.push('input') };
    p.captured.sheet.onOpenAutoFocus({ preventDefault() {} });
    assert.deepEqual(focusCalls, ['title'], '手机焦点落在标题，不起键盘');
});

test('multi-picker: 搜索框固定 type=search / 44 高 / 可清空，清空后还能接着打', () => {
    const p = mountPicker({ onChange: () => {} }, { mobile: true });
    let tree = p.open();
    let input = findElement(tree, (n) => n.type === 'input');
    assert.equal(input.props.type, 'search');
    assert.ok(hasToken(input.props.className, 'h-11'), '手机输入框 44px');
    assert.ok(hasToken(input.props.className, 'text-base'), '16px 防 iOS 缩放');

    tree = p.query(tree, 'glm');
    assert.equal(findElement(tree, (n) => n.type === 'input').props.value, 'glm');
    const clear = findElement(tree, (n) => n.type === 'button' && n.props['aria-label'] === '清空搜索');
    assert.ok(clear, '有字就有清空按钮');
    assert.ok(hasToken(clear.props.className, 'size-11'), '清空按钮 44px');

    clear.props.onClick();
    tree = p.render();
    input = findElement(tree, (n) => n.type === 'input');
    assert.equal(input.props.value, '', '清空后输入值为空');
    assert.equal(findElement(tree, (n) => n.type === 'button' && n.props['aria-label'] === '清空搜索'), undefined);
    assert.equal(p.optionRows(tree).length, OPTIONS.length, '清空后选项全回来');

    // 输入框没被换掉/卸载：同一个节点还能继续改字并重新过滤。
    input.props.onChange({ target: { value: 'claude' } });
    tree = p.render();
    assert.equal(p.optionRows(tree).length, 1, '清空后仍可编辑');
    assert.match(squash(p.optionRows(tree)[0]), /claude-opus-5-5/);
});

test('multi-picker: 过滤大小写不敏感、多词 AND，label/keywords/hint 都算', () => {
    const p = mountPicker({}, { mobile: true });
    let tree = p.open();
    const values = (t) => p.optionRows(t).map((row) => squash(row));

    tree = p.query(tree, 'GLM');
    assert.equal(values(tree).length, 1, '大小写不敏感');
    assert.match(values(tree)[0], /zai-glm-5-3/);

    tree = p.query(tree, 'glm 智谱');
    assert.equal(values(tree).length, 1, '多词必须同时命中（label + keywords）');

    tree = p.query(tree, '直连渠道 claude');
    assert.equal(values(tree).length, 1, 'hint 也参与匹配');
    assert.match(values(tree)[0], /claude-opus-5-5/);

    tree = p.query(tree, 'glm claude');
    assert.equal(p.optionRows(tree).length, 0, '两个词各命中一个时 AND 为空');

    tree = p.query(tree, 'anthropic');
    assert.equal(p.optionRows(tree).length, 1, 'keywords 独占命中');
    assert.match(squash(p.optionRows(tree)[0]), /claude-opus-5-5/);

    tree = p.query(tree, '不存在的模型');
    assert.equal(p.optionRows(tree).length, 0);
    assert.match(squash(tree), /没有匹配项/, '空结果给明确文案');
});

test('multi-picker: 受控往返 —— 增选/重渲染勾选与计数/选满禁用/取消后恢复/全不选与顺序', () => {
    const p = mountPicker({ max: 2 }, { mobile: true, controlled: true });
    let tree = p.open();
    const snap = (t) => ({
        checked: p.optionRows(t).map((row) => row.props['aria-checked']),
        blocked: p.optionRows(t).map((row) => row.props.disabled === true),
        count: (squash(t).match(/已选 (\d+)/) || [])[1],
    });
    for (const row of p.optionRows(tree)) {
        assert.ok(hasToken(row.props.className, 'max-sm:min-h-11'), '每个选项手机 44 高');
    }
    assert.ok(findElement(p.optionRows(tree)[0], (n) => hasToken(String(n.props?.className || ''), 'break-all')), '选项文字要能断行');
    assert.deepEqual(snap(tree).checked, [false, false, false], '起于空');
    assert.equal(snap(tree).count, '0');

    let prevented = false;
    p.optionRows(tree)[0].props.onMouseDown({ preventDefault: () => { prevented = true; } });
    assert.equal(prevented, true, '只拦鼠标按下（不拦触摸/键盘）');

    p.optionRows(tree)[0].props.onClick();
    tree = p.render();
    assert.deepEqual(snap(tree).checked, [true, false, false], '点了就勾上，重渲染后保持');
    assert.equal(snap(tree).count, '1', '计数跟着变');

    p.optionRows(tree)[1].props.onClick();
    tree = p.render();
    assert.deepEqual(snap(tree).checked, [true, true, false], '再选一个');
    assert.deepEqual(snap(tree).blocked, [false, false, true], '选满 max 后第三项勾不上');
    assert.equal(snap(tree).count, '2');

    p.optionRows(tree)[0].props.onClick();
    tree = p.render();
    assert.deepEqual(snap(tree).checked, [false, true, false], '取消后重渲染真的变了');
    assert.deepEqual(snap(tree).blocked, [false, false, false], '腾出名额后第三项恢复可选');
    assert.equal(snap(tree).count, '1');

    p.optionRows(tree)[2].props.onClick();
    tree = p.render();
    assert.deepEqual(p.values.at(-1), ['zai-glm-5-3', 'claude-opus-5-5'], '顺序 = 勾选顺序，已恢复可加入');

    const clearAll = findElement(tree, (n) => n.type === 'button' && squash(n) === '全不选');
    assert.ok(clearAll, '有已选就得有「全不选」');
    assert.ok(hasToken(clearAll.props.className, 'min-h-11'), '全不选 44 高');
    clearAll.props.onClick();
    tree = p.render();
    assert.deepEqual(snap(tree).checked, [false, false, false], '全不选清空所有勾');
    assert.equal(snap(tree).count, '0');
    assert.deepEqual(p.values.at(-1), [], '全不选是明确的空选择，不是「回退到默认」');
});

test('multi-picker: 完成按钮关闭抽屉，关掉重开保留选择并清空搜索', () => {
    const picked = [];
    const p = mountPicker({ value: ['zai-glm-5-3'], onChange: (next) => picked.push(next) }, { mobile: true });
    let tree = p.open();
    tree = p.query(tree, '智谱');
    assert.equal(p.optionRows(tree).length, 1);

    findElement(tree, (n) => n.type === 'button' && squash(n).startsWith('完成')).props.onClick();
    tree = p.render();
    assert.equal(p.captured.dialog.open, false, '完成 = 关闭');

    p.captured.dialog.onOpenChange(true);
    tree = p.render();
    assert.equal(p.captured.dialog.open, true, '重开成功');
    assert.equal(findElement(tree, (n) => n.type === 'input').props.value, '', '重开时搜索词已清空');
    assert.match(squash(triggerOf(tree)), /zai-glm-5-3/, '触发按钮上的选择没丢');
    assert.deepEqual(picked, [], '开开关关不会改选择');
});

test('multi-picker: 桌面是 Popover —— 只挂搜索/列表、贴边 8、可用高度定死、自动聚焦输入框', () => {
    const p = mountPicker({ value: [] }, { mobile: false });
    const tree = p.open();
    assert.equal(findAll(tree, (n) => n.type === 'DialogContent').length, 0, '桌面不挂抽屉');
    const content = p.captured.popover;
    assert.ok(content, '桌面走 Popover');
    assert.equal(content.collisionPadding, 8, '贴边 8，不顶到视口外');
    const cls = content.className;
    assert.ok(hasToken(cls, 'flex') && hasToken(cls, 'flex-col'), '内部纵向排布');
    assert.ok(cls.includes('max-h-[min(24rem,var(--radix-popover-content-available-height))]'), '高度跟可用空间走');
    assert.ok(cls.includes('w-[min(max(var(--radix-popover-trigger-width),18rem),calc(100vw-1rem))]'), '宽度有下限也永不超视口');
    assert.ok(hasToken(cls, 'overflow-hidden'), '外层裁切，滚动交给列表');
    const list = findElement(tree, (n) => String(n.props?.className || '').includes('overflow-y-auto'));
    assert.ok(list, '列表自己有滚动');
    for (const token of ['min-h-0', 'flex-1', 'overflow-y-auto', 'overscroll-contain']) {
        assert.ok(hasToken(list.props.className, token), `列表必须带 ${token}`);
    }
    assert.ok(list.props.className.includes('[-webkit-overflow-scrolling:touch]'), 'iOS 惯性滚动');

    let prevented = false;
    p.captured.popover.onOpenAutoFocus({ preventDefault: () => { prevented = true; } });
    assert.equal(prevented, true, '桌面上要把焦点从触发器挪到搜索框');
    const focusCalls = [];
    const input = findElement(tree, (n) => n.type === 'input');
    input.props.ref.current = { focus: () => focusCalls.push('input') };
    p.captured.popover.onOpenAutoFocus({ preventDefault() {} });
    assert.deepEqual(focusCalls, ['input'], '桌面焦点真进搜索框');
    assert.equal(input.props.type, 'search');
});

test('multi-picker: 服务端快照固定桌面，SSR/首帧不会先渲染抽屉', () => {
    const p = mountPicker({}, { mobile: false });
    assert.equal(p.seen.serverSnapshots[0], false, 'getServerSnapshot 必须是桌面');
    // 没有 window 时 getSnapshot 也得给出一个确定的布尔值，而不是抛错。
    assert.equal(p.seen.snapshots[0], false);
    assert.equal(typeof p.seen.subscribe, 'function');
    assert.equal(p.seen.subscribe(() => {})(), undefined, '退订函数可以安全调用');
});
// 检测调用方：明确全不选 ≠ 回退第一个模型。
function mountPageState() {    const runtime = createRuntime(false);
    const { useAuditPageState } = load('src/components/modules/model-audit/use-audit-page-state.tsx', {
        react: runtime.react,
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/api/endpoints/channel': {
            useChannelList: () => ({
                data: [{ raw: { id: 7, name: 'c', enabled: true, type: 2, selected_models: ['m-1', 'm-2'] } }],
                isLoading: false,
            }),
        },
        '@/api/endpoints/model-audit': {
            useEnqueueAudit: () => ({ isPending: false, mutateAsync: async () => ({ job_id: 1 }) }),
            useAuditPlans: (channelId, models) => models.map(() => ({ data: undefined })),
            useAuditBudget: () => ({ data: undefined }), useAuditJobs: () => ({ data: [] }),
            useEnqueueHlwyCompare: () => ({ isPending: false, mutateAsync: async () => ({ job_id: 2 }) }),
            useDriftPlan: () => ({ data: undefined, error: null, isFetching: false }), useEnqueueDriftCheck: () => ({ isPending: false, mutateAsync: async () => { throw Error('unexpected drift enqueue'); } }),
            useHlwyBaselines: () => ({ data: { baselines: [] } }), useHlwyPlan: () => ({ data: undefined, error: undefined, isLoading: false }), useRecompareHlwy: () => ({ isPending: false, mutate: () => {} }), useSaveHlwyBaselineFromResult: () => ({ isPending: false, mutate: () => {} }),
        },
        '@/api/endpoints/setting': { useSettingList: () => ({ data: [] }) },
        '@/lib/audit-budget': { settingBool: (value, fallback) => (value === 'true' ? true : value === 'false' ? false : fallback) },
        '@/lib/channel-test': { sanitizeChannelTestError: (value) => value },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (channel) => channel?.selected_models ?? [] },
        './v6': {
            ACTIVE_PROBE_IDS: ['liveness', 'token_delta', 'fingerprint'],
            autoBaselineFor: () => null, isActiveJob: () => false, requestsFor: () => 0, totalRequests: () => 0,
            groupModelsByProbes: (models, idsFor) => (models.length === 0 ? [] : [{ models, probes: idsFor() }]),
            // page-model 也从这里取这几个纯函数：给全，免得加载期拿到 undefined。
            probeShortLabel: (id) => String(id), evidenceKeyLabel: (k) => String(k), evidenceValueText: (v) => String(v),
            differentialCalibrated: () => false, isDifferentialResult: () => false,
        },
        './hlwy': { hlwyStartState: () => ({ disabled: false, reason: '' }) },
    });
    return () => runtime.render(useAuditPageState, {});
}

test('page state: 没挑过 = 默认第一个；明确全不选 = 一个都不测，禁止零模型入队', () => {
    const render = mountPageState();
    let state = render();
    assert.deepEqual(state.targetModels, ['m-1'], '初始默认是这个渠道的第一个模型');
    assert.equal(state.startDisabled, false);

    state.setModelNamesExplicit([]);
    state = render();
    assert.deepEqual(state.targetModels, [], '明确的「全不选」不许回退成第一个模型');
    assert.equal(state.startDisabled, true, '零模型就不能提交');
    assert.equal(state.startReason, '先选要检测的模型', '要说清为什么按不下去');

    state.setModelNamesExplicit(['m-2']);
    state = render();
    assert.deepEqual(state.targetModels, ['m-2'], '自己挑的只认挑过的');
    assert.equal(state.startDisabled, false);
});

test('page state: 换渠道回到「默认第一个」，再跑回填仍然是明确选中的那一个', () => {
    const render = mountPageState();
    let state = render();
    state.setModelNamesExplicit(['m-2']);
    state = render();
    assert.deepEqual(state.targetModels, ['m-2']);

    state.setModelNames([]);
    state = render();
    assert.deepEqual(state.targetModels, ['m-1'], '换渠道不该把用户上一轮的全不选带过来');

    state.setModelNames(['m-2']);
    state = render();
    assert.deepEqual(state.targetModels, ['m-2']);
});

// 源码护栏：文件预算 / 换行 / 溢出与布局标记。
const CHANGED = [
    'src/components/modules/model-audit/MultiPicker.tsx',
    'src/components/modules/model-audit/audit-params.tsx',
    'src/components/modules/model-audit/index.tsx',
    'src/components/modules/model-audit/use-audit-page-state.tsx',
    'src/components/modules/model-audit/audit-report-view.tsx',
    'src/components/modules/model-audit/QueueRows.tsx',
    'src/components/modules/model-audit/PageSideCards.tsx',
    'src/components/modules/model-audit/BackgroundAuditPanel.tsx',
    'src/components/modules/model-audit/HlwyModePanel.tsx',
    'src/components/modules/model-audit/TasksView.tsx',
    'src/components/modules/model-audit/Queue.tsx',
    'src/components/modules/model-audit/CreativeCard.tsx',
    'src/components/modules/model-audit/PelicanTest.tsx',
    'tests/model-audit-mobile-ui.test.cjs',
];

test('files: 13 个改动 TSX 与本单测都 ≤500 行、LF、无 BOM、无行尾空白；JSX 专用守卫只跑 .tsx', () => {
    assert.equal(CHANGED.filter((rel) => rel.endsWith('.tsx')).length, 13, '改动清单就是这 13 个 TSX');
    for (const rel of CHANGED) {
        const raw = read(rel);
        assert.ok(physicalLines(raw) <= 500, `${rel}: ${physicalLines(raw)} 行`);
        assert.ok(!raw.includes('\r'), `${rel}: 只留 LF`);
        assert.ok(!raw.startsWith('\uFEFF'), `${rel}: 不能带 BOM`);
        assert.doesNotMatch(raw, /[\t ]+$/m, `${rel}: 行尾不许留空白`);
        // 单测自己就写着这些正则字面量：只对生产 TSX 做 JSX/Tailwind 守卫，不拿它自测自。
        if (!rel.endsWith('.tsx')) continue;
        assert.doesNotMatch(raw, /<select\b/, `${rel}: 用 Radix 而不是原生 select`);
        assert.doesNotMatch(raw, /(?<![\w-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)(?![\w-])/, `${rel}: 8pt 间距`);
        assert.doesNotMatch(raw, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])|(?<![\w-])z-\[\d+\]/, `${rel}: 设计系统幽灵类`);
    }
});

test('audit-params: 预设档选中不再用 -m-px 负边距，改成等宽分段 + 单一 pill', () => {
    const src = read('src/components/modules/model-audit/audit-params.tsx');
    assert.doesNotMatch(src, /-m-px/, '负边距会把选中卡顶出卡片边界');
    assert.doesNotMatch(src, /border-2 border-primary/, '2px 边框 + 负边距的组合已删');
    assert.match(src, /data-slot="seg-glide"[\s\S]*aria-pressed=\{preset === option\.id\}/, '三档预设改成等宽分段，每档仍带 aria-pressed');
    assert.match(src, /grid-cols-3/, '渠道筛选三段等宽');
    assert.match(src, /whitespace-nowrap/, '三段不折行');
    assert.match(src, /setModelNamesExplicit\(targetModels\.length === models\.length \? models\.slice\(0, 1\)/, '「只测第一个」是明确选一个，不是清空');
    assert.match(src, /contentClassName=/, '渠道下拉要单独给弹层宽度');
    assert.match(src, /flex min-h-11 min-w-0 flex-1 items-center">数字习惯/, '数字习惯的 htmlFor label 自己 44 高（不是只靠外层惰性 div）');
});

test('index: 参数表单只挂一份，真 4/8/12 列，手机顶部三栏等分', () => {
    const src = read('src/components/modules/model-audit/index.tsx');
    assert.equal((src.match(/renderAuditParams\(state\)/g) || []).length, 1, '参数表单只许挂载一份');
    assert.doesNotMatch(src, /md:hidden\">\{renderParams\(\)\}/, '旧的手机/桌面双份渲染已删');
    for (const token of ['grid-cols-4', 'md:grid-cols-8', 'lg:grid-cols-12', 'lg:col-span-5', 'lg:col-span-7']) {
        assert.ok(src.includes(token), `index 缺 ${token}`);
    }
    assert.match(src, /grid w-full min-w-0 grid-cols-3 gap-1/, '手机顶部三栏等宽');
    assert.match(src, /overflow-x-clip/, '页面不许横向溢出');
});

test('源码护栏（余项）：触发器 44/截断、记录行栅格进度、报告卡、侧卡、记录页搜索、鹈鹕卡与沙箱', () => {
    const long = 'a-very-long-model-name-that-would-overflow-the-card';
    const trigger = triggerOf(mountPicker({ value: [long], options: [{ value: long, label: long }] }, { mobile: true }).render());
    for (const token of ['w-full', 'min-w-0', 'max-w-full', 'max-sm:min-h-11']) assert.ok(hasToken(trigger.props.className, token), `触发器缺 ${token}`);
    assert.ok(findElement(trigger, (n) => String(n.props?.className || '').includes('truncate')), '触发器文字要 truncate');
    assert.equal(text(trigger).includes(long), true, '真实模型名原样显示');
    const rows = read('src/components/modules/model-audit/QueueRows.tsx');
    assert.match(rows, /grid-cols-\[auto_minmax\(0,1fr\)\]/, '手机摘要与进度用两列栅格');
    assert.match(rows, /col-start-2 w-full shrink-0 md:w-24/, '同一个进度节点手机独占一行、md 起回右侧 96px');
    assert.equal((rows.match(/width: `\$\{pct\}%`/g) || []).length, 1, '全文件只有一个进度节点');
    assert.doesNotMatch(rows, /max-sm:min-h-0/, '主要操作不退出 44px');
    assert.match(read('src/components/modules/model-audit/audit-report-view.tsx'), /bg-card p-4 sm:p-5/, '报告卡手机 p-4');
    assert.match(read('src/components/modules/model-audit/PageSideCards.tsx'), /max-sm:\[&_button\]:min-h-11/, '侧卡容器上给 44px');
    assert.match(read('src/components/modules/model-audit/Queue.tsx'), /basis-full/, '手机搜索真独占一行');
    const creative = read('src/components/modules/model-audit/CreativeCard.tsx');
    assert.match(creative, /max-sm:\[&_button\]:min-h-11 max-sm:\[&_button\]:min-w-11/, '图标按钮 44×44');
    assert.match(creative, /sandbox="allow-scripts"/, '沙箱属性原样保留');
    assert.match(read('src/components/modules/model-audit/HlwyModePanel.tsx'), /className="w-full min-w-0 max-w-full"/, '被精确断言的 className 字面不动');
});

test('multi-picker: 真 MultiPicker + 真 DialogContent + 真 twMerge 合出的抽屉类名', () => {
    const { runtime, react } = mountRuntime(true);
    const primitive = (name) => (p) => ({ type: `Radix${name}`, props: p });
    const realUtils = load('src/lib/utils.ts');
    const realDialog = load('src/components/ui/dialog.tsx', {
        react,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/lib/utils': realUtils,
        '@radix-ui/react-dialog': {
            Root: primitive('Root'), Trigger: primitive('Trigger'), Portal: primitive('Portal'),
            Overlay: primitive('Overlay'), Content: primitive('Content'), Title: primitive('Title'),
            Description: primitive('Description'), Close: primitive('Close'),
        },
    });
    const { MultiPicker } = load('src/components/modules/model-audit/MultiPicker.tsx', {
        react,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/dialog': realDialog,
        '@/components/ui/popover': {
            Popover: (p) => ({ type: 'Popover', props: p }), PopoverTrigger: (p) => ({ type: 'PopoverTrigger', props: p }),
            PopoverContent: (p) => ({ type: 'PopoverContent', props: p }),
        },
        '@/lib/utils': realUtils,
    });
    const props = { value: [], onChange: () => {}, options: OPTIONS, ariaLabel: '选择要检测的模型' };
    let tree = runtime.render(MultiPicker, props);
    findElement(tree, (n) => n.type === 'RadixRoot').props.onOpenChange(true);
    tree = runtime.render(MultiPicker, props);
    const node = findElement(tree, (n) => n.props?.['data-slot'] === 'dialog-content');
    assert.ok(node, '真 MultiPicker 必须把抽屉交给真 DialogContent');
    const cls = String(node.props.className);
    for (const gone of ['left-[50%]', 'top-[50%]', 'translate-x-[-50%]', 'translate-y-[-50%]', 'w-[calc(100vw-1rem)]', 'max-w-[calc(100vw-1rem)]', 'grid', 'p-4', 'gap-4', 'overflow-y-auto']) {
        assert.equal(hasToken(cls, gone), false, `默认/居中样式 ${gone} 必须被合并掉（实际 ${cls}）`);
    }
    for (const keep of ['bottom-0', 'h-[85dvh]', 'max-h-[85dvh]', 'flex', 'flex-col', 'p-0', 'overflow-hidden', 'rounded-t-2xl', 'rounded-b-none']) {
        assert.ok(hasToken(cls, keep), `必须保留 ${keep}`);
    }
});
