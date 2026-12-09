// Run from web/: node --test tests/log-tps-badge.test.cjs
//
// 生成速度徽标的界面契约（2026-12 Track 1，对齐 new-api）：
//   1. 文本生成行**恒有**徽标——主徽标只有一条口径：诚实全程均速（输出 token ÷ 总耗时）；
//      算不出给中性的「TPS —」+ 人话原因；首字后生成速度只在气泡里当参考（窗口可采信时）。
//   2. 绝不拿 0 冒充速度，也不把机器码糊到界面上；
//   3. 原因说明走 Popover（点按/Enter/Space 可达），不依赖只有鼠标能看见的 title；
//   4. 图/视频/音频/向量/审核/重排端点与连通性测试行整块不出；
//   5. 管理员载荷（有 error）与用户摘要载荷（只有 error_code/error_status）结论一致。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const React = require('react');
const { load } = require('./load-typescript.cjs');

function hooks() {
    const slots = [];
    let cursor = 0;
    return {
        react: {
            ...React,
            useMemo(fn, deps) {
                const i = cursor++;
                const d = deps ?? [];
                if (!slots[i] || !deps || d.some((value, j) => !Object.is(value, slots[i].deps[j]))) slots[i] = { deps: d, value: fn() };
                return slots[i].value;
            },
            useState(initial) { return [typeof initial === 'function' ? initial() : initial, () => {}]; },
            useCallback(fn) { return fn; },
            useEffect() {},
        },
    };
}

const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));

function collect(node, predicate, out = []) {
    if (Array.isArray(node)) { node.forEach((child) => collect(child, predicate, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (predicate(node)) out.push(node);
    collect(node.props?.children, predicate, out);
    return out;
}

function findElement(node, predicate) {
    if (Array.isArray(node)) {
        for (const child of node) {
            const found = findElement(child, predicate);
            if (found) return found;
        }
        return undefined;
    }
    if (!node || typeof node !== 'object') return undefined;
    if (predicate(node)) return node;
    return findElement(node.props?.children, predicate);
}

function text(node) {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(text).join(' ');
    return text(node.props?.children);
}

function loadCard(severity = 'success') {
    const cardHooks = hooks();
    return load('src/components/modules/log/Item.tsx', {
        react: cardHooks.react,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        'next-intl': { useTranslations: () => (key) => key },
        'motion/react': { motion: {}, AnimatePresence: 'AnimatePresence' },
        '@uiw/react-json-view': {},
        '@uiw/react-json-view/githubDark': {},
        '@uiw/react-json-view/githubLight': {},
        'next-themes': {},
        zustand: { create: (init) => { const state = init(() => {}); return (select) => select(state); } },
        '@/api/endpoints/log': { getRelayLogSeverity: () => severity },
        './humanize': load('src/components/modules/log/humanize.ts'),
        '@/lib/model-icons': { getModelIcon: () => ({ Avatar: 'Avatar', color: '#000' }) },
        '@/lib/model-aliases': { marketModelName: (name) => name },
        '@/components/ui/popover': widgets('Popover PopoverContent PopoverTrigger'),
        '@/components/ui/badge': widgets('Badge'),
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        '@/components/common/CopyButton': widgets('CopyIconButton'),
        './LogImagePlaceholder': { LogImagePlaceholderText: 'LogImagePlaceholderText', renderLogImageJsonString: () => undefined },
        '@/components/common/SafeText': widgets('ErrorSafeText MonoSafeText SafeText'),
        '@/components/ui/morphing-dialog': widgets('MorphingDialog MorphingDialogTrigger MorphingDialogContainer MorphingDialogContent MorphingDialogClose MorphingDialogTitle MorphingDialogDescription'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogHeader DialogTitle'),
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role: 'admin' } }) },
    });
}

const sampleLog = (overrides = {}) => ({
    id: 1, time: 1, channel: 7, channel_name: 'c',
    request_model_name: 'deepseek-v4.1-flash', actual_model_name: 'deepseek-v4.1-flash',
    upstream_response_model: '', upstream_model_mismatch: undefined,
    upstream_mismatch_code: '', model_family_verdict: '',
    request_user_agent: 'pi/1.0', is_stream: true,
    request_endpoint: 'chat', request_path: '/v1/chat/completions',
    attempts: [], input_tokens: 0, output_tokens: 0, cache_hit_tokens: 0, cost: 0,
    use_time: 0, ftut: 0,
    ...overrides,
});

// 1000 token / 总 10s → 主徽标（全程均速）= 100；首字 2s 后窗口 8s → 参考值 125。
const goodTimings = { output_tokens: 1000, use_time: 10000, ftut: 2000 };

// t() 在测试里返回键名本身，所以徽标文字以 'tps' 开头。
const tpsBadges = (tree) => collect(tree, (node) => node.type === 'Badge' && text(node).trim().startsWith('tps'));

function renderOne(log) {
    const { LogCard } = loadCard();
    const tree = LogCard.type({ log });
    return { tree, badges: tpsBadges(tree) };
}

test('主徽标 = 全程均速，首字后速度只作气泡里的参考', () => {
    const { tree, badges } = renderOne(sampleLog(goodTimings));
    assert.equal(badges.length, 1, 'exactly one TPS badge');
    const label = text(badges[0]);
    assert.ok(label.includes('100'), `badge shows the overall speed 1000/10s; got ${label}`);
    assert.equal(label.includes('≈'), false, `主徽标不再带约等前缀; got ${label}`);
    assert.ok(label.includes('tpsUnit'), 'unit comes from the existing locale key');
    const popover = findElement(tree, (node) => node.type === 'Popover' && text(node).includes('tpsHintOverall'));
    assert.ok(popover, 'the primary reading explains its formula');
    const content = text(popover);
    assert.ok(content.includes('100 tpsUnit'), `气泡里列出主徽标值; got ${content}`);
    assert.ok(content.includes('125'), `参考值 1000/8s = 125; got ${content}`);
    assert.ok(content.includes('tpsHintGen'), '参考值自带说明（它不是主徽标）');
    // 悬停也要能看到同一个参考值（原生 title），不只有点击才看得到。
    const trigger = findElement(tree, (node) => node.type === 'button' && String(node.props.title ?? '').includes('tps'));
    assert.ok(trigger, 'popover trigger button exists');
    assert.ok(String(trigger.props.title).includes('100 tpsUnit'), '悬停文本带主徽标值');
    assert.ok(String(trigger.props.title).includes('125'), '悬停文本也列出合格的首字后参考值');
    assert.ok(String(trigger.props.title).includes('tpsHintGen'), '悬停文本说明参考值不是主徽标');
});

test('不可采信窗口：主徽标照旧给全程均速，气泡只给参考缺席的原因；退不出的仍给中性「TPS —」，绝不填 0', () => {
    // 73 token 样本过短：首字后窗口不采信，但行本身有效 → 主徽标 73 ÷ 10s = 7.30（<10 → 2 位小数）。
    const approx = renderOne(sampleLog({ ...goodTimings, output_tokens: 73 }));
    assert.equal(approx.badges.length, 1, 'the badge is still there — absence is not the answer');
    const approxLabel = text(approx.badges[0]);
    assert.equal(approxLabel.includes('≈'), false, `主徽标不再带约等前缀; got ${approxLabel}`);
    assert.ok(approxLabel.includes('7.30'), `overall speed 73/10s; got ${approxLabel}`);
    // 没有合格窗口时不往悬停里塞参考值。
    const approxTrigger = findElement(approx.tree, (node) => node.type === 'button' && String(node.props.title ?? '').includes('tps'));
    assert.equal(String(approxTrigger.props.title).includes('tpsHintGen'), false, '没有合格窗口时悬停不列参考值');
    const approxPopover = findElement(approx.tree, (node) => node.type === 'Popover' && text(node).includes('tpsHintOverall'));
    assert.ok(approxPopover, 'the primary reading explains its overall basis in the popover');
    const approxContent = text(approxPopover);
    assert.ok(approxContent.includes('tpsHintOverall'), '气泡仍有主口径说明');
    assert.ok(approxContent.includes('tpsReasonTooShort'), 'the precise reason is translated to a human label');
    assert.equal(approxContent.includes('output_too_short'), false, 'raw reason code never reaches the user');
    assert.equal(approxContent.includes('tpsHintGen'), false, '没有可采信的窗口就不列参考值');

    // 分母就是真实 use_time：500 token / 5ms = 100000 tok/s 超上限 → 保留中性「TPS —」。
    const dash = renderOne(sampleLog({ output_tokens: 500, use_time: 5 }));
    assert.equal(dash.badges.length, 1, 'the badge is still there — absence is not the answer');
    const dashLabel = text(dash.badges[0]);
    assert.ok(dashLabel.includes('—'), `badge shows a neutral dash; got ${dashLabel}`);
    assert.equal(/\d/.test(dashLabel), false, `never fake a speed; got ${dashLabel}`);
    assert.doesNotMatch(String(dash.badges[0].props.className), /amber-|destructive|red-/, 'a missing reading is not a failure colour');
    const dashPopover = findElement(dash.tree, (node) => node.type === 'Popover' && text(node).includes('tpsUnavailableHint'));
    assert.ok(dashPopover, 'the reason is reachable in the popover');
    const dashContent = text(dashPopover);
    assert.ok(dashContent.includes('tpsReasonImplausible'), 'reason is translated to a human label');
    assert.equal(dashContent.includes('duration_invalid'), false, 'raw reason code never reaches the user');
});

// D1 回归：普通用户拿到的是 RelayLogUserSummary（没有 error 字段，只有 error_code/error_status）。
// 同一个失败行两种载荷必须给出同一个原因——不能管理员显示「TPS —」、用户看到编出来的速度。
test('同一条失败行：管理员载荷与用户摘要载荷渲染一致', () => {
    const timings = goodTimings;
    const adminBadge = text(renderOne(sampleLog({ ...timings, error: 'upstream 500', error_code: 'server_error', error_status: 500 })).badges[0]);
    const summaryBadge = text(renderOne(sampleLog({ ...timings, error_code: 'server_error', error_status: 500 })).badges[0]);
    assert.equal(adminBadge, summaryBadge, 'both payload shapes render the same badge');
    assert.equal(/\d/.test(adminBadge), false, 'a failed row never shows a speed');

    const summaryTree = renderOne(sampleLog({ ...timings, error_code: 'server_error', error_status: 500 })).tree;
    const popover = findElement(summaryTree, (node) => node.type === 'Popover' && text(node).includes('tpsUnavailableHint'));
    assert.ok(text(popover).includes('tpsReasonFailed'), 'the summary payload still lands on request_failed');
});

test('重试后成功（warn）照常给数字：闸门只拒失败，不拒重试', () => {
    const { badges } = renderOne(sampleLog({ ...goodTimings, total_attempts: 3 }));
    assert.ok(text(badges[0]).includes('100'), 'a retried-but-successful row keeps its overall reading');
});

test('图/视频/音频/向量/审核/重排端点与连通性测试行整块不出 TPS', () => {
    for (const endpoint of ['images', 'images_generations', 'images_async', 'videos', 'videos_poll', 'audio_speech', 'audio_tts', 'audio_transcriptions', 'embeddings', 'edits', 'moderations', 'rerank']) {
        const { badges } = renderOne(sampleLog({ ...goodTimings, request_endpoint: endpoint, request_path: '/v1/images/generations' }));
        assert.equal(badges.length, 0, `${endpoint} must not show a token/s reading`);
    }
    const { badges } = renderOne(sampleLog({ ...goodTimings, request_endpoint: 'model_test_chat', request_path: '/v1/test' }));
    assert.equal(badges.length, 0, 'connectivity test rows stay out of the TPS story');
});

test('旧行/未知端点沿用旧口径：仍然给徽标 + 原因，而不是少一个指标', () => {
    // 非流式行（ftut=0）：首字后窗口不可用，但主徽标照算 500 ÷ 5s = 100（≥100 → 取整）。
    const { tree, badges } = renderOne(sampleLog({ output_tokens: 500, use_time: 5000, ftut: 0, request_endpoint: '', request_path: '' }));
    assert.equal(badges.length, 1, 'legacy row without an endpoint keeps the badge');
    const label = text(badges[0]);
    assert.equal(label.includes('≈'), false, `主徽标不再带约等前缀; got ${label}`);
    assert.ok(label.includes('100'), `legacy row shows the overall speed 500/5s; got ${label}`);
    const popover = findElement(tree, (node) => node.type === 'Popover' && text(node).includes('tpsHintOverall'));
    assert.ok(text(popover).includes('tpsReasonNoFirstToken'), 'legacy row explains why the reference is missing instead of disappearing');

    // 500 token / 5ms = 100000 tok/s 超上限 → 仍是中性「TPS —」。
    const dash = renderOne(sampleLog({ output_tokens: 500, use_time: 5, request_endpoint: '', request_path: '' }));
    assert.equal(dash.badges.length, 1, 'a row that cannot even fall back keeps the badge');
    assert.ok(text(dash.badges[0]).includes('—'), 'a row that cannot even fall back keeps the neutral dash');
});

test('缓冲/部分窗口不冒充精确速度：主徽标仍是全程均速，参考缺席给原因', () => {
    const cases = {
        buffered: { output_tokens: 5874, use_time: 24133, ftut: 24132, text: '243', reason: 'tpsReasonWindowShort' },
        partial: { output_tokens: 500, use_time: 10000, ftut: 9000, text: '50.0', reason: 'tpsReasonShareLow' },
        blowup: { output_tokens: 5000, use_time: 3000, ftut: 1000, text: '1667', reason: 'tpsReasonImplausible' },
        noTimings: { output_tokens: 500, use_time: 5000, ftut: 0, text: '100', reason: 'tpsReasonNoFirstToken' },
    };
    for (const [name, timings] of Object.entries(cases)) {
        const { tree, badges } = renderOne(sampleLog(timings));
        assert.equal(badges.length, 1, `${name}: badge present`);
        const label = text(badges[0]);
        assert.equal(label.includes('≈'), false, `${name}: 主徽标不再带约等前缀; got ${label}`);
        assert.ok(label.includes(timings.text), `${name}: 主徽标 = 全程均速 ${timings.text}; got ${label}`);
        const popover = findElement(tree, (node) => node.type === 'Popover' && text(node).includes('tpsHintOverall'));
        const content = text(popover);
        assert.ok(content.includes(timings.reason), `${name}: precise reason translated to a human label`);
        assert.equal(content.includes('tpsHintGen'), false, `${name}: 没有可采信的窗口就不列参考值`);
    }
    // 500 token / 5ms = 100000 tok/s 超上限 → 中性「TPS —」，绝不填 0。
    const dash = renderOne(sampleLog({ output_tokens: 500, use_time: 5 }));
    assert.equal(dash.badges.length, 1, 'dash case: badge present');
    assert.equal(/\d/.test(text(dash.badges[0])), false, 'dash case: no fabricated speed');
});

test('估算用量在详情里点明分子是估算值', () => {
    const estimated = renderOne(sampleLog({ ...goodTimings, usage_source: 'local_estimate' }));
    assert.ok(text(findElement(estimated.tree, (node) => node.type === 'Popover' && text(node).includes('tpsHintGen'))).includes('tpsEstimateCaveat'), 'local_estimate gets the caveat');

    const reported = renderOne(sampleLog({ ...goodTimings, usage_source: 'upstream_usage' }));
    assert.equal(text(reported.tree).includes('tpsEstimateCaveat'), false, 'upstream-reported usage has no caveat');
});

test('徽标现在是原生 button：键盘/触摸可展开，且不误开整卡', () => {
    // 真浏览器的 Tab 顺序 / Enter 触发 click 这一层仍待实测（这里只验静态结构）：
    // 断言的是「不再手工造 key 处理器」，不是「浏览器已经测过」。
    const { tree, badges } = renderOne(sampleLog({ ...goodTimings, output_tokens: 73 }));
    const badge = badges[0];
    // 语义来自原生元素：不再给 span 手工按 role/tabIndex/keyDown 补一套。
    assert.equal(badge.props.role, undefined, 'no hand-rolled role="button" on the badge');
    assert.equal(badge.props.tabIndex, undefined, 'no hand-rolled tabIndex on the badge');
    assert.equal(badge.props.onKeyDown, undefined, 'no hand-rolled key handler on the badge');

    const trigger = findElement(tree, (node) => node.type === 'button' && String(node.props.title ?? '').includes('tps'));
    assert.ok(trigger, 'the popover trigger is a native <button>');
    assert.equal(trigger.props.type, 'button', 'type="button": never submits an enclosing form');

    let clickBubbled = 1;
    trigger.props.onClick({ stopPropagation() { clickBubbled = 0; } });
    assert.equal(clickBubbled, 0, 'the click is stopped before reaching the card');

    // Enter/Space 由浏览器转成 click：keydown 只拦冒泡，不自己 preventDefault + click()。
    const calls = { preventDefault: 0, stopPropagation: 0, click: 0 };
    trigger.props.onKeyDown({
        key: 'Enter',
        preventDefault: () => { calls.preventDefault += 1; },
        stopPropagation: () => { calls.stopPropagation += 1; },
        currentTarget: { click: () => { calls.click += 1; } },
    });
    assert.deepEqual(calls, { preventDefault: 0, stopPropagation: 1, click: 0 }, 'keydown only stops bubbling to the card; activation stays native');

    assert.ok(String(trigger.props.title).includes('tpsHintOverall'), 'hover text also carries the explanation, never only a number');
    assert.ok(findElement(tree, (node) => node.type === 'PopoverContent'), 'popover content exists for touch/keyboard users');

    // 算不出主徽标的行（500 token / 5ms = 100000 tok/s 超上限）hover 仍给不可用说明。
    const dash = renderOne(sampleLog({ output_tokens: 500, use_time: 5 }));
    const dashTrigger = findElement(dash.tree, (node) => node.type === 'button' && String(node.props.title ?? '').includes('tps'));
    assert.ok(dashTrigger, 'a row with no reading at all still gets a trigger button');
    assert.ok(String(dashTrigger.props.title).includes('tpsUnavailableHint'), 'a row with no reading at all keeps the unavailable hover text');
});

test('Fast badge follows the recorded request service_tier only', () => {
    const { shouldShowFastServiceTier } = loadCard();
    assert.equal(shouldShowFastServiceTier('priority'), true);
    assert.equal(shouldShowFastServiceTier('fast'), true);
    for (const tier of ['', 'flex', undefined]) assert.equal(shouldShowFastServiceTier(tier), false);
});
