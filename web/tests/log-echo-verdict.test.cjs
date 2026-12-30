const assert = require('node:assert/strict');
const { test } = require('node:test');
const React = require('react');
const { load } = require('./load-typescript.cjs');

const { describeEchoComparison, isRegionNamespaceHint, humanizeClient } = load('src/components/modules/log/humanize.ts');
const display = (value) => value ?? '';
const base = {
    request_model_name: '',
    actual_model_name: '',
    upstream_response_model: '',
    upstream_model_mismatch: undefined,
    upstream_mismatch_code: '',
    model_family_verdict: '',
    model_vendor_hint: '',
};

test('cn: prefix strict equivalence is not flagged as an amber mismatch', () => {
    const sample = { ...base, request_model_name: 'cn:deepseek-v4.1-flash', actual_model_name: 'cn:deepseek-v4.1-flash', upstream_response_model: 'deepseek-v4.1-flash', upstream_model_mismatch: true, model_family_verdict: 'suspect' };
    const c = describeEchoComparison(sample, display);
    assert.equal(c.tone, 'equivalent');
    assert.equal(c.toLabel, 'deepseek-v4.1-flash');
    assert.notEqual(c.tone, 'name-mismatch');
});

test('legacy cn: equivalence (verdict empty) also shows the echo name plainly', () => {
    const c = describeEchoComparison({ ...base, actual_model_name: 'cn:deepseek-v4.1-flash', upstream_response_model: 'deepseek-v4.1-flash', upstream_model_mismatch: true }, display);
    assert.equal(c.tone, 'equivalent');
});

test('cross_family code = actual vs echo -> comparison is actual -> echo (request may equal echo)', () => {
    // request == echo, but actual was swapped: a request->echo comparison would be empty.
    const c = describeEchoComparison({ ...base, request_model_name: 'deepseek-v4.1-flash', actual_model_name: 'gpt-5.5', upstream_response_model: 'deepseek-v4.1-flash', upstream_mismatch_code: 'cross_family' }, display);
    assert.equal(c.tone, 'cross-family');
    assert.equal(c.fromRaw, 'gpt-5.5');
    assert.equal(c.toRaw, 'deepseek-v4.1-flash');
    assert.equal(c.showComparison, true);
});

test('legacy suspect && mismatch===false = request vs echo -> comparison is request -> echo', () => {
    const c = describeEchoComparison({ ...base, request_model_name: 'gpt-5.5', actual_model_name: 'deepseek-v4.1-flash', upstream_response_model: 'deepseek-v4.1-flash', upstream_model_mismatch: false, model_family_verdict: 'suspect' }, display);
    assert.equal(c.tone, 'cross-family');
    assert.equal(c.fromRaw, 'gpt-5.5');
    assert.equal(c.toRaw, 'deepseek-v4.1-flash');
});

test('other unknown difference is amber, from=actual to=echo', () => {
    const c = describeEchoComparison({ ...base, actual_model_name: 'claude-opus-4-8', upstream_response_model: 'gpt-5.5', upstream_model_mismatch: true, model_family_verdict: 'suspect' }, display);
    assert.equal(c.tone, 'name-mismatch');
    assert.equal(c.fromRaw, 'claude-opus-4-8');
    assert.equal(c.toRaw, 'gpt-5.5');
});

test('alias variant is detected separately from cross-family', () => {
    const c = describeEchoComparison({ ...base, actual_model_name: 'model-family-alpha', upstream_response_model: 'model-family-alpha-20251101', upstream_model_mismatch: true, upstream_mismatch_code: 'alias_variant', model_family_verdict: 'suspect' }, display);
    assert.equal(c.tone, 'alias-variant');
});

test('kimi canonical echo: alias_variant code renders the variant tone, never 回显不符', () => {
    const c = describeEchoComparison({
        ...base,
        request_model_name: 'kimi-3.1-pro',
        actual_model_name: 'kimi-3.1-pro',
        upstream_response_model: 'moonshotai/Kimi-K3',
        upstream_model_mismatch: true,
        upstream_mismatch_code: 'alias_variant',
        model_family_verdict: 'suspect',
    }, display);
    assert.equal(c.tone, 'alias-variant');
    assert.notEqual(c.tone, 'name-mismatch');
    assert.equal(c.fromRaw, 'kimi-3.1-pro');
    assert.equal(c.toRaw, 'moonshotai/Kimi-K3');
});

test('kimi canonical echo without alias code still renders 回显不符', () => {
    const c = describeEchoComparison({
        ...base,
        request_model_name: 'kimi-3.1-pro',
        actual_model_name: 'kimi-3.1-pro',
        upstream_response_model: 'moonshotai/Kimi-K3',
        upstream_model_mismatch: true,
        upstream_mismatch_code: '',
        model_family_verdict: 'suspect',
    }, display);
    assert.equal(c.tone, 'name-mismatch');
});

test('trusted: region/namespace prefix is not shown as a vendor', () => {
    const c = describeEchoComparison({ ...base, upstream_response_model: 'cn:deepseek-v4.1-flash', model_family_verdict: 'trusted', model_vendor_hint: 'cn' }, display);
    assert.equal(c.tone, 'trusted');
    assert.equal(c.vendorPrefix, '');
    assert.equal(c.modelName, 'deepseek-v4.1-flash');
});

test('trusted: a genuine vendor prefix is shown as a self-reported prefix', () => {
    const c = describeEchoComparison({ ...base, upstream_response_model: 'vercel-deepseek/deepseek-v4.1', model_family_verdict: 'trusted', model_vendor_hint: 'vercel-deepseek' }, display);
    assert.equal(c.tone, 'trusted');
    assert.equal(c.vendorPrefix, 'vercel-deepseek');
    assert.equal(c.modelName, 'deepseek-v4.1');
});

test('no upstream echo yields none', () => {
    assert.equal(describeEchoComparison({ ...base, actual_model_name: 'x' }, display).tone, 'none');
});

test('region/namespace hint detection', () => {
    assert.equal(isRegionNamespaceHint('cn'), true);
    assert.equal(isRegionNamespaceHint('global'), true);
    assert.equal(isRegionNamespaceHint('us-east'), true);
    assert.equal(isRegionNamespaceHint('vercel-deepseek'), false);
    assert.equal(isRegionNamespaceHint(''), false);
});

test('unrecognized long client identifiers remain complete before layout', () => {
    for (const ua of ['deepseek-harness/0.1.5-rc.2 (win32; x64)', 'pi (win32 10.0.26200; x64) production-worker']) {
        assert.equal(humanizeClient(ua), ua, 'the formatter must not pre-truncate the client label');
    }
    assert.equal(humanizeClient('claude-cli/2.1.296 (external, sdk-cli)'), 'Claude CLI');
});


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

function loadCard(severity = 'success', role = 'admin') {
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
        // 图片占位符卡片有自己的测试（log-image.test.cjs）；这里只要形状对得上。
        './LogImagePlaceholder': { LogImagePlaceholderText: 'LogImagePlaceholderText', renderLogImageJsonString: () => undefined },
        '@/components/common/SafeText': widgets('ErrorSafeText MonoSafeText SafeText'),
        '@/components/ui/morphing-dialog': widgets('MorphingDialog MorphingDialogTrigger MorphingDialogContainer MorphingDialogContent MorphingDialogClose MorphingDialogTitle MorphingDialogDescription'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogHeader DialogTitle'),
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role } }) },
    });
}

function renderCardHeader(LogCard, log) {
    const tree = LogCard.type({ log });
    const headerEl = findElement(tree, (node) => typeof node.type === 'function' && node.type.name === 'LogRouteHeader' && node.props?.variant === 'card');
    assert.ok(headerEl, 'card variant LogRouteHeader element must exist');
    return headerEl.type(headerEl.props);
}

function collect(node, predicate, out = []) {
    if (Array.isArray(node)) { node.forEach((child) => collect(child, predicate, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (predicate(node)) out.push(node);
    collect(node.props?.children, predicate, out);
    return out;
}

function fireKey(handler, key) {
    const calls = { preventDefault: 0, stopPropagation: 0, click: 0 };
    handler({
        key,
        preventDefault: () => { calls.preventDefault += 1; },
        stopPropagation: () => { calls.stopPropagation += 1; },
        currentTarget: { click: () => { calls.click += 1; } },
    });
    return calls;
}

const sampleLog = (overrides = {}) => ({
    id: 1, time: 1, channel: 7, channel_name: 'workbuddy',
    request_model_name: 'deepseek-v4.1-flash', actual_model_name: 'cn:deepseek-v4.1-flash',
    upstream_response_model: 'deepseek-v4.1-flash', upstream_model_mismatch: true,
    upstream_mismatch_code: '', model_family_verdict: 'suspect',
    request_user_agent: 'pi/1.0', is_stream: true,
    attempts: [
        { status: 'failed', channel_name: 'workbuddy', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 1 },
        { status: 'success', channel_name: 'workbuddy', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 2 },
    ],
    input_tokens: 0, output_tokens: 0, cache_hit_tokens: 0, cost: 0, use_time: 1, ftut: 1,
    ...overrides,
});

// 名称不符才展示「回显不符」与 from → to 对照。
const mismatchLog = (overrides = {}) => sampleLog({
    request_model_name: 'claude-example',
    actual_model_name: 'gpt-example',
    upstream_response_model: 'claude-example',
    upstream_model_mismatch: true,
    upstream_mismatch_code: '',
    model_family_verdict: 'suspect',
    ...overrides,
});

// 带上 request_endpoint 与 attempt.upstream_path，才能同时渲染「接口」与「上游路径」两个 14rem 徽标。
const routedLog = (overrides = {}) => sampleLog({
    request_endpoint: '/v1/chat/completions',
    attempts: [
        { status: 'failed', channel_name: 'workbuddy', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 1, upstream_path: '/v1/chat/completions' },
        { status: 'success', channel_name: 'workbuddy', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 2 },
    ],
    ...overrides,
});

test('card header groups route and identity/evidence into two wrapping semantic bands', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog());
    assert.notEqual(grid.props['data-log-header'], undefined, 'header root carries data-log-header');

    const cls = String(grid.props.className);
    assert.match(cls, /min-w-0/, 'header can shrink without a separate mobile avatar gutter');
    assert.doesNotMatch(cls, /grid-cols-\[minmax\(0,1fr\)_auto\]/, 'mobile no longer gives the model its own full row');
    assert.doesNotMatch(cls, /grid-rows-\[/, 'no forced equal-height row track rem');
    assert.doesNotMatch(cls, /fit-content/, 'no fit-content squeeze column');

    const bands = collect(grid, (node) => node.props?.['data-log-band'] !== undefined);
    assert.deepEqual(bands.map((node) => node.props['data-log-band']), ['1', '2']);
    for (const band of bands) {
        assert.match(String(band.props.className), /flex-wrap/);
        assert.match(String(band.props.className), /min-w-0/);
        assert.doesNotMatch(String(band.props.className), /flex-col|grid-cols-/);
    }
    assert.ok(findElement(bands[0], (node) => node.props?.value === 'deepseek-v4.1-flash'), 'requested model remains in route band');
    assert.ok(findElement(bands[0], (node) => node.props?.value === 'cn:deepseek-v4.1-flash'), 'actual model remains in route band');
    assert.ok(findElement(bands[1], (node) => node.props?.['data-echo-state'] !== undefined), 'echo evidence shares identity band');
    assert.ok(findElement(bands[1], (node) => node.props?.children === 'stream'), 'stream remains in identity band');

    // 重试渠道徽标是一个独立元素（不是把 Fragment 当一个 grid 子节点撑破列）。
    const retry = findElement(grid, (node) => typeof node.type === 'function' && node.type.name === 'RetryBadgeWithPopover');
    assert.ok(retry, 'retry channel badge lives inside the route zone');
    const retryTree = retry.type(retry.props);
    assert.ok(findElement(retryTree, (node) => node.type === 'Badge' && String(node.props.className).includes('max-w-[min(12rem,100%)]')), 'retry badge must stay within the channel track');
});

test('endpoint / upstream-path badges use a single fixed max-w (no breakpoint ladder)', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, routedLog());
    const badges = collect(grid.props.children, (node) => node.props && String(node.props.className).includes('max-w-[14rem]'));
    assert.equal(badges.length, 2, 'endpoint badge + upstream-path badge both capped at 14rem');
    for (const node of badges) {
        const cls = String(node.props.className);
        assert.doesNotMatch(cls, /sm:max-w-/, 'no sm: max-w tier');
        assert.doesNotMatch(cls, /lg:max-w-/, 'no lg: max-w tier');
        assert.match(cls, /border-border\/70 bg-muted\/40/, 'same quiet warm-paper chrome');
    }
});

test('echo evidence wraps inline in band two and preserves both comparison names', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, mismatchLog());
    const band = findElement(grid, (node) => node.props?.['data-log-band'] === '2');
    assert.ok(band, 'identity/evidence band exists');
    const inner = findElement(band, (node) => node.props?.['data-echo-state'] !== undefined);
    assert.match(String(inner.props.className), /flex-wrap/);
    assert.match(String(inner.props.className), /\bmin-w-0\b/);
    assert.ok(findElement(inner, (node) => node.props?.value === 'gpt-example'));
    assert.ok(findElement(inner, (node) => node.props?.value === 'claude-example'));
    assert.ok(findElement(inner, (node) => node.type === 'ArrowRight'), 'source → echo reading order retained');
    assert.ok(findElement(inner, (node) => node.props?.children === 'echoMismatch'));
});

test('row without any passive data shows no passive chip (old rows / passive off stay quiet)', () => {
    const { LogCard } = loadCard();
    // 无回显/无主动字段；nil 被动字段 -> 不出徽章（旧记录或没开被动检测，不再显示「未分析」）。
    const grid = renderCardHeader(LogCard, sampleLog({
        channel_name: '', upstream_response_model: '', upstream_model_mismatch: undefined,
        upstream_mismatch_code: '', model_family_verdict: '',
    }));
    const cell = findElement(grid, (node) => node.props?.['data-log-band'] === '2');
    assert.ok(cell, 'identity/evidence band still exists');
    for (const key of ['passiveBadgeMissing', 'passiveVerdictClean', 'passiveVerdictSuspicious']) {
        assert.equal(findElement(grid, (node) => node.props?.children === key), undefined, `nil passive -> no ${key} chip`);
    }
});

test('passive badge turns amber with the strongest reason when a hint fires', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({
        // 适用行（不是 not_applicable）：线索可以把它推成可疑。
        passive_summary: { version: 'v1', status: 'insufficient_evidence', reason: 'no_calibrated_profile' },
        passive_source: { hints: [
            { platform: 'aws', strength: 'medium', code: 'header_aws', evidence: 'x-amz*' },
            { platform: 'aws_kiro', strength: 'strong', code: 'model_prefix_kiro', evidence: 'kiro-claude-sonnet' },
        ] },
    }));
    const badge = collect(grid.props.children, (node) => node.type === 'Badge' && node.props?.children === 'passiveVerdictSuspicious')[0];
    assert.ok(badge, 'suspicious passive badge exists');
    assert.match(String(badge.props.className), /amber-/, 'suspicious badge is amber');
    const popover = findElement(grid, (node) => node.type === 'Popover' && text(node).includes('passiveVerdictSuspicious'));
    assert.ok(popover, 'suspicious popover exists');
    const content = text(popover);
    assert.ok(content.includes('kiro-claude-sonnet'), 'hint evidence shown');
    assert.ok(content.includes('passiveVerdictCaveat'), 'caveat shown: passive can only disprove');
});

test('not_applicable row never turns suspicious, even with strong hints', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({
        passive_summary: { version: 'v1', status: 'not_applicable', reason: 'tool_output' },
        passive_source: { hints: [
            { platform: 'aws_kiro', strength: 'strong', code: 'model_prefix_kiro', evidence: 'kiro-claude-sonnet' },
        ] },
    }));
    const suspicious = collect(
        grid.props.children,
        (node) => node.type === 'Badge' && node.props?.children === 'passiveVerdictSuspicious',
    );
    assert.equal(suspicious.length, 0, 'not_applicable must never be suspicious');
});

test('passive summary badge shows the six features and stays neutral (never a risk colour)', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({
        passive_summary: {
            version: 'v1', status: 'insufficient_evidence', reason: 'no_calibrated_profile', language: 'zh',
            features: { chars: 120, lines: 4, paragraphs: 2, code_blocks: 0, code_ratio: 0, markdown_lines: 1 },
        },
    }));
    const badge = collect(grid.props.children, (node) => node.type === 'Badge' && node.props?.children === 'passiveVerdictClean')[0];
    assert.ok(badge, 'no-issue passive badge exists');
    const cls = String(badge.props.className);
    assert.doesNotMatch(cls, /amber-/, 'passive badge never amber');
    assert.doesNotMatch(cls, /red-/, 'passive badge never red');
    assert.match(cls, /text-muted-foreground/, 'passive badge is neutral');
    const popover = findElement(grid, (node) => node.type === 'Popover' && text(node).includes('passiveVerdictClean'));
    assert.ok(popover, 'passive popover exists');
    const content = text(popover);
    assert.match(content, /passiveFeatureChars/);
    assert.ok(content.includes('120'), 'chars value shown');
    assert.ok(content.includes('v1'), 'version shown');
    assert.ok(content.includes('zh'), 'coarse language shown');
    assert.ok(content.includes('no_calibrated_profile') === false, 'insufficient reason is not dumped as a raw code');
});

test('not_applicable passive summary is neutral and shows its reason, never a warning', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({
        passive_summary: { version: 'v1', status: 'not_applicable', reason: 'tool_output' },
    }));
    // 正文没有评估不等于判定没问题；原因仍在弹层里。
    const badge = collect(grid.props.children, (node) => node.type === 'Badge' && node.props?.children === 'passiveBodyNotEvaluated')[0];
    assert.ok(badge, 'tool-output row shows a neutral unevaluated badge');
    const cls = String(badge.props.className);
    assert.doesNotMatch(cls, /amber-/, 'not a warning colour');
    assert.doesNotMatch(cls, /red-/, 'not a risk colour');
    const popover = findElement(grid, (node) => node.type === 'Popover' && text(node).includes('passiveBodyNotEvaluated'));
    assert.ok(popover, 'not-applicable popover exists');
    assert.ok(text(popover).includes('tool_output'), 'reason shown in the popover');
});

test('client badge shows fully: no ellipsis, wraps long words, badge overflow unlocked', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog());
    const client = collect(grid.props.children, (node) => node.type === 'Badge' && String(node.props.className).includes('break-all'))[0];
    assert.ok(client, 'client badge exists');
    const cls = String(client.props.className);
    assert.match(cls, /overflow-visible/, 'overrides Badge base overflow-hidden');
    assert.match(cls, /whitespace-normal/, 'overrides Badge base whitespace-nowrap');
    assert.match(cls, /break-all/, 'long client tokens break instead of ellipsis');
    assert.doesNotMatch(cls, /truncate/, 'never degrades to ellipsis');
});

test('card model names use compact disclosures without changing raw names', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog());
    const modelTexts = collect(grid.props.children, (node) => node.props && node.props.mode === 'truncate');
    assert.ok(modelTexts.length >= 2, 'request model and sent model truncate inside the card');
});

test('summary band no longer forces both rows onto one line', () => {
    const { LogCard } = loadCard();
    const tree = LogCard.type({ log: sampleLog({ id: 3 }) });
    const rows = collect(tree, (node) => node.props && (node.props['data-log-band'] === '3' || node.props['data-log-band'] === '4')).map((node) => node.props);
    assert.equal(rows.length, 2, 'both summary rows present');
    for (const p of rows) {
        assert.match(String(p.className), /flex-wrap/, 'summary rows wrap instead of clipping');
        assert.doesNotMatch(String(p.className), /flex-nowrap/, 'no forced single line');
        assert.doesNotMatch(String(p.className), /overflow-hidden/, 'no clipping that hides metrics');
    }
});

test('echo comparison text wraps and risk badges override the Badge overflow clip', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, mismatchLog());

    const echoGroupEl = findElement(grid, (node) => node.props?.['data-echo-state'] !== undefined);
    assert.ok(echoGroupEl, 'echo group exists for a name mismatch');
    const echoTexts = collect(echoGroupEl, (node) => node.type === 'SafeText');
    assert.ok(echoTexts.length >= 2, 'both sides of the comparison are rendered');
    for (const node of echoTexts) {
        assert.equal(node.props.mode, 'wrap', 'echo/comparison text wraps instead of falling back to truncate');
    }

    const risk = collect(grid.props.children, (node) => node.type === 'Badge' && node.props?.children === 'echoMismatch')[0];
    assert.ok(risk, 'echo-mismatch risk badge exists');
    const cls = String(risk.props.className);
    assert.match(cls, /overflow-visible/, 'risk badge overrides Badge base overflow-hidden');
    assert.match(cls, /whitespace-normal/, 'risk badge overrides Badge base whitespace-nowrap');
    assert.doesNotMatch(cls, /truncate/, 'risk badge never truncates its title');
});

test('interactive badges activate on Enter/Space in place, and ignore other keys', () => {
    const { LogCard } = loadCard();
    // name-mismatch 渲染「回显不符」Popover 徽标 + 客户端徽标（grid 内 2 个）+ 重试渠道徽标（retryTree 1 个）。
    // 该行没有被动字段 → 不出被动徽章；也没有本行审计字段 → 无 detect 触发器（快照不冒充本行）。
    const grid = renderCardHeader(LogCard, mismatchLog());

    const retry = findElement(grid, (node) => typeof node.type === 'function' && node.type.name === 'RetryBadgeWithPopover');
    assert.ok(retry, 'retry badge element found');
    const retryTree = retry.type(retry.props);

    const triggers = [grid, retryTree].flatMap((source) => collect(source, (node) => typeof node.props?.onKeyDown === 'function'));
    assert.equal(triggers.length, 3, 'client + echo-mismatch + retry; no passive data -> no passive trigger; no own audit fields -> no detect trigger');
    const handlers = triggers.map((node) => node.props.onKeyDown);
    for (const trigger of triggers) {
        let bubbled = 1;
        trigger.props.onClick({ stopPropagation() { bubbled = 0; } });
        assert.equal(bubbled, 0, 'the dispatched click is stopped before reaching the card');
    }

    for (const handler of handlers) {
        for (const key of ['Enter', ' ']) {
            assert.deepEqual(fireKey(handler, key), { preventDefault: 1, stopPropagation: 1, click: 1 }, `key "${key}" activates the badge and stops bubbling`);
        }
        assert.deepEqual(fireKey(handler, 'Tab'), { preventDefault: 0, stopPropagation: 1, click: 0 }, 'other keys only stop bubbling, never open the card');
    }
});

test('summary exposes metadata and performance/cost bands 3 and 4', () => {
    const { LogCard } = loadCard();
    const tree = LogCard.type({ log: sampleLog({ id: 2, channel_name: 'c', upstream_response_model: '', upstream_model_mismatch: undefined, model_family_verdict: '', attempts: [] }) });
    const rows = collect(tree, (node) => node.props && (node.props['data-log-band'] === '3' || node.props['data-log-band'] === '4')).map((node) => node.props['data-log-band']);
    assert.ok(rows.includes('3'), 'summary row 3 present');
    assert.ok(rows.includes('4'), 'summary row 4 present');
});

test('echo tone none still shows the existing echo name (never an empty row)', () => {
    const { LogCard } = loadCard();
    // mismatch 未计算/为 false（非 true）+ verdict 空 + 非 cn: 等价 -> tone none，但上游已自报。
    const grid = renderCardHeader(LogCard, sampleLog({ upstream_model_mismatch: false, model_family_verdict: '', upstream_response_model: 'gpt-5.5-2025', actual_model_name: 'gpt-5.5' }));
    assert.ok(findElement(grid, (node) => node.props?.value === 'gpt-5.5-2025'), 'echo name is displayed when present');
});

test('echo tone none with no echo shows upstreamSilent', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({ upstream_response_model: '', upstream_model_mismatch: undefined, model_family_verdict: '' }));
    assert.ok(findElement(grid, (node) => node.props?.children === 'upstreamSilent'), 'upstreamSilent placeholder is displayed');
});

// 真实生产样本：request=actual=grok-4.7，echo=grok-4.7-build，code=alias_variant，mismatch=true，verdict=suspect，
// 行审计字段为空。这是「名字变体被展示成风险」的现象修正：仍保留原始对照，只把语义降为中性名称变体。
test('real Grok alias sample: name variant stays visible, neutral tone, raw names untouched', () => {
    const grokLog = sampleLog({
        request_model_name: 'grok-4.7',
        actual_model_name: 'grok-4.7',
        upstream_response_model: 'grok-4.7-build',
        upstream_model_mismatch: true,
        upstream_mismatch_code: 'alias_variant',
        model_family_verdict: 'suspect',
    });
    // 判定层：仍是 alias-variant，tone 与原始字段不改（不统统等价、不改后台 mismatch）。
    const c = describeEchoComparison(grokLog, display);
    assert.equal(c.tone, 'alias-variant');
    assert.equal(c.fromRaw, 'grok-4.7');
    assert.equal(c.toRaw, 'grok-4.7-build');
    assert.equal(c.showComparison, true);

    // 展示层：中性低强调徽标（非风险色），两侧原始名（含 -build）都在、未被删改。
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, grokLog);
    const badge = collect(grid.props.children, (node) => node.type === 'Badge' && node.props?.children === 'echoAliasVariant')[0];
    assert.ok(badge, 'alias-variant badge exists');
    const cls = String(badge.props.className);
    assert.doesNotMatch(cls, /amber-/, 'alias badge is not amber');
    assert.doesNotMatch(cls, /red-/, 'alias badge is not red');
    assert.match(cls, /text-muted-foreground/, 'alias badge is low emphasis');
    assert.ok(findElement(grid, (node) => node.props?.value === 'grok-4.7-build'), 'echo name kept verbatim');
    assert.ok(findElement(grid, (node) => node.props?.value === 'grok-4.7'), 'sent name kept verbatim');
});

// 未知家族：不得被归成 cross-family 红标（证据不足就证据不足）。
test('unknown family verdict never becomes a cross-family red flag', () => {
    const c = describeEchoComparison({ ...base, request_model_name: 'grok-4.7', actual_model_name: 'grok-4.7', upstream_response_model: 'some-other-model', upstream_model_mismatch: true, model_family_verdict: 'unknown' }, display);
    assert.notEqual(c.tone, 'cross-family');
});

// 已知 cross-family 仍可见、不隐藏：保留徽标与两侧对照。
test('known cross-family stays visible with both sides of the comparison', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({
        request_model_name: 'gpt-5.5',
        actual_model_name: 'gpt-5.5',
        upstream_response_model: 'deepseek-v4.1-flash',
        upstream_model_mismatch: false,
        upstream_mismatch_code: 'cross_family',
        model_family_verdict: 'suspect',
    }));
    assert.ok(collect(grid.props.children, (node) => node.type === 'Badge' && node.props?.children === 'familyReplaced')[0], 'cross-family badge still rendered');
    assert.ok(findElement(grid, (node) => node.props?.value === 'deepseek-v4.1-flash'), 'echo side visible');
    assert.ok(findElement(grid, (node) => node.props?.value === 'gpt-5.5'), 'source side visible');
});

// --- 输出不完整：中性事实徽标，不参与严重等级 ---------------------------------
// 上游未发可识别结束标记时，只在最终成功尝试上标「输出不完整」；成功/警告/失败
// 的措词与配色一律不变，竞速落选/失败的尝试不得污染整行。

function renderHeader(LogCard, log, variant) {
    // detail 变体只属于页面级单例弹窗那一份（detailOnly）：行内卡片不再构建详情子树，
    // 所以这里要按真实调用方式渲染 detailOnly，而不是拿行内树去凑。
    const tree = variant === 'detail'
        ? LogCard.type({ log, detailOnly: true, detailOpen: true })
        : LogCard.type({ log });
    const headerEl = findElement(tree, (node) => typeof node.type === 'function' && node.type.name === 'LogRouteHeader' && node.props?.variant === variant);
    assert.ok(headerEl, `${variant} variant LogRouteHeader element must exist`);
    return headerEl.type(headerEl.props);
}

const incompleteBadges = (header) => collect(header.props.children, (node) => node.type === 'Badge' && node.props?.['data-output-incomplete'] !== undefined);

test('output-incomplete badge is neutral and additive next to the status badge', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({ output_incomplete: true }));
    const badges = incompleteBadges(grid);
    assert.equal(badges.length, 1, 'exactly one marker');
    assert.equal(text(badges[0]), 'outputIncomplete');
    const cls = String(badges[0].props.className);
    assert.match(cls, /text-muted-foreground/, 'neutral wording');
    assert.doesNotMatch(cls, /amber-|destructive|red-/, 'never borrows warning/error colour');
    assert.ok(findElement(grid, (node) => node.type === 'Badge' && text(node).trim() === 'successStatus'), 'status badge still rendered beside it');
});

test('a marked row keeps its original status: success stays success, error stays error', () => {
    const okGrid = renderCardHeader(loadCard().LogCard, sampleLog({ output_incomplete: true }));
    const okStatus = collect(okGrid.props.children, (node) => node.type === 'Badge' && text(node).trim() === 'successStatus')[0];
    assert.ok(okStatus, 'success wording untouched');
    assert.match(String(okStatus.props.className), /bg-muted/, 'success badge stays calm neutral');
    assert.doesNotMatch(String(okStatus.props.className), /amber-|destructive/, 'success badge never turns into warn/error tint');
    assert.ok(findElement(okGrid, (node) => node.type === 'CheckCircle2'), 'success icon untouched');
    assert.equal(incompleteBadges(okGrid).length, 1, 'the marker is additive');

    const errGrid = renderCardHeader(loadCard('error').LogCard, sampleLog({ output_incomplete: true, error_code: 'upstream_error' }));
    const errStatus = collect(errGrid.props.children, (node) => node.type === 'Badge' && text(node).trim() === 'failedStatus')[0];
    assert.ok(errStatus, 'failure wording untouched');
    assert.match(String(errStatus.props.className), /destructive/, 'failure tint untouched');
    assert.equal(incompleteBadges(errGrid).length, 1, 'a failure is never softened into “incomplete” only');
});

test('old rows and race losers never show the marker', () => {
    const { LogCard } = loadCard();
    assert.equal(incompleteBadges(renderCardHeader(LogCard, sampleLog())).length, 0, 'old row without either field: no marker');

    // 竞速：只在落选那次写了原因，最终那次成功没写 -> 整行不算不完整
    const race = sampleLog({
        attempts: [
            { status: 'success', channel_name: 'a', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 1, output_incomplete_reason: 'upstream_missing_terminal' },
            { status: 'success', channel_name: 'b', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 2 },
        ],
    });
    const raceGrid = renderCardHeader(LogCard, race);
    assert.equal(incompleteBadges(raceGrid).length, 0, 'losing attempt never marks the row');
    const raceRetry = findElement(raceGrid, (node) => typeof node.type === 'function' && node.type.name === 'RetryBadgeWithPopover');
    assert.ok(raceRetry, 'retry trail present for two attempts');
    assert.equal(collect(raceRetry.type(raceRetry.props), (node) => node.props?.['data-output-incomplete'] !== undefined).length, 0, 'and no attempt row is annotated either');

    // 只有失败尝试带原因 -> 失败不适用这条规则
    const failedMarked = sampleLog({
        attempts: [
            { status: 'failed', channel_name: 'a', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 1, output_incomplete_reason: 'upstream_missing_terminal' },
            { status: 'success', channel_name: 'b', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 2 },
        ],
    });
    assert.equal(incompleteBadges(renderCardHeader(LogCard, failedMarked)).length, 0, 'a failed attempt is not an incomplete success');
});

test('fallback: the selected successful attempt marks the header and only its own row', () => {
    const { LogCard } = loadCard();
    const grid = renderCardHeader(LogCard, sampleLog({
        attempts: [
            { status: 'failed', channel_name: 'a', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 1 },
            { status: 'success', channel_name: 'b', duration: 1, model_name: 'deepseek-v4.1-flash', attempt_num: 2, output_incomplete_reason: 'upstream_missing_terminal' },
        ],
    }));
    assert.equal(incompleteBadges(grid).length, 1, 'no top-level boolean -> falls back to the selected attempt');
    const retry = findElement(grid, (node) => typeof node.type === 'function' && node.type.name === 'RetryBadgeWithPopover');
    const rows = collect(retry.type(retry.props), (node) => node.props?.['data-output-incomplete'] !== undefined);
    assert.equal(rows.length, 1, 'only the attempt that caused it is annotated, not the whole trail');
});

test('detail view explains the incomplete output, leaving the verdict colour alone', () => {
    const { LogCard } = loadCard();
    // Detail content is now a page-owned singleton rather than a modal
    // mounted under every virtualized list row.
    const marked = LogCard.type({ log: sampleLog({ output_incomplete: true }), detailOnly: true, detailOpen: true });
    assert.equal(incompleteBadges(renderHeader(LogCard, sampleLog({ output_incomplete: true }), 'detail')).length, 1, 'detail header carries the same marker');
    const note = findElement(marked, (node) => node.props?.['data-output-incomplete-explain'] !== undefined);
    assert.ok(note, 'detail explains it in words');
    assert.equal(text(note), 'outputIncompleteExplain');
    assert.equal(findElement(marked, n => n.type?.name === 'LazyLogBodies').props.incomplete, true);
    assert.ok(findElement(marked, (node) => /bg-emerald-500\/10/.test(String(node.props?.className))), 'verdict box keeps its success tint');
    const plain = LogCard.type({ log: sampleLog(), detailOnly: true, detailOpen: true });
    assert.equal(findElement(plain, (node) => node.props?.['data-output-incomplete-explain'] !== undefined), undefined, 'no note on a complete row');
});

test('detail keeps one success status in the header, alerts on failure, and mounts the reader only for administrators', () => {
    const log = sampleLog({ attempts: [], request_content: 'synthetic request', response_content: 'synthetic response', upstream_request_body: 'outbound' });
    const render = (severity, role) => loadCard(severity, role).LogCard.type({ log, detailOnly: true, detailOpen: true });
    const plain = render('success', 'admin');
    const header = findElement(plain, n => n.type?.name === 'LogRouteHeader');
    assert.equal(header.props.statusLabel, 'successStatus');
    assert.equal(findElement(plain, n => n.props?.value === '✅ 成功'), undefined);
    const body = findElement(plain, n => n.type?.name === 'LazyLogBodies');
    assert.equal(body.props.fallbackRequest, log.request_content);
    assert.equal(body.props.fallbackResponse, log.response_content);
    assert.equal(body.props.fallbackUpstreamRequest, log.upstream_request_body);
    for (const [severity, tone] of [['warn', 'border-amber-500/30'], ['error', 'border-destructive/30']]) {
        const alert = findElement(render(severity, 'admin'), n => n.props?.className?.includes?.(tone));
        assert.ok(findElement(alert, n => n.type === 'SafeText' && !!n.props.value));
    }
    const user = render('success', 'user');
    for (const name of ['LazyLogBodies', 'DetailAttachments', 'DetailDebugInfo', 'TechnicalDetails', 'Diagnostics']) {
        assert.equal(findElement(user, n => n.type?.name === name), undefined, name);
    }
});

test('route trail prefers structured status, reads old status messages, and falls back to status text', () => {
    const { LogCard } = loadCard();
    const trail = (first) => {
        const attempts = [
            { status: 'failed', channel_name: 'muse', duration: 5000, attempt_num: 1, ...first },
            { status: 'success', channel_name: 'mistral', duration: 800, attempt_num: 2, http_status: 200 },
        ];
        return findElement(renderCardHeader(LogCard, sampleLog({ attempts })), (n) => n.props?.['data-route-trail'] !== undefined).props.children;
    };
    assert.equal(trail({ http_status: 503, msg: 'status 408' }), 'muse 503 · 5s → mistral 200');
    assert.equal(trail({ msg: 'upstream HTTP 503 unavailable' }), 'muse 503 · 5s → mistral 200');
    assert.equal(trail({ msg: 'timeout 500 ms' }), 'muse failed · 5s → mistral 200');
});
