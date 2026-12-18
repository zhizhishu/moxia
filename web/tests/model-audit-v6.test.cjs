'use strict';

const { readSplitSource, testIntl } = require('./read-split-source.cjs');

// Run from web: node --test tests/model-audit-v6.test.cjs

const test = require('node:test');
const assert = require('node:assert');
const readFileSync = readSplitSource;
const path = require('node:path');
const { setImmediate } = require('node:timers/promises');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findAll, findElement, squash, text, widgets, baselineEntryFixture } = require('./hlwy-harness.cjs');

/**
 * 检测页 v6：三栏（检测 / 任务 / 鹈鹕测试）。
 *
 * 这里守四件事：
 *  1. 估次数按每个模型自己的计划加，Claude 多出来的签名不被平均掉；
 *  2. 任务卡片的小方块只用后端给的进度，读不到写「等待」；
 *  3. 鹈鹕图放在 sandbox="allow-scripts"（不带 allow-same-origin）+ CSP 的隔离框里；
 *  4. 记录、鹈鹕图都能删，删之前都先问一句。
 */

const V6 = 'src/components/modules/model-audit/v6.ts';
const v6 = () => load(V6, {});

const planWith = (rows) => ({
    protocol: 'anthropic-messages',
    model: 'm',
    probes: rows.map(([id, requests, applicable = true]) => ({ id, requests, applicable })),
    quick: { ids: [], requests: 0 },
    full: { ids: [], requests: 0 },
});

test('request estimate follows each model plan and skips probes that do not apply', () => {
    const { requestsFor, totalRequests } = v6();
    // 现在的主动检测只有三项：连通 1 次、用量差分 2 次、指纹 3 次。
    const full = planWith([['liveness', 1], ['token_delta', 2], ['fingerprint', 3]]);
    const noFingerprint = planWith([['liveness', 1], ['token_delta', 2], ['fingerprint', 0, false]]);
    assert.equal(requestsFor(full, ['liveness', 'token_delta', 'fingerprint']), 6, 'full = 1 + 2 + 3');
    assert.equal(requestsFor(full, ['liveness', 'token_delta']), 3, 'quick = 1 + 2');
    assert.equal(requestsFor(noFingerprint, ['liveness', 'token_delta', 'fingerprint']), 3, 'a probe that does not apply costs nothing');
    // 计划没读到时按每项的已知成本兜底（不是每项 1 次）：少报次数等于少报钱。
    assert.equal(requestsFor(undefined, ['liveness', 'token_delta']), 3, 'no plan yet: quick still costs 1 + 2');
    assert.equal(requestsFor(undefined, ['liveness', 'token_delta', 'fingerprint']), 6, 'no plan yet: full still costs 1 + 2 + 3');
    assert.equal(requestsFor(null, ['liveness', 'token_delta', 'fingerprint']), 6, 'a null plan is the same as no plan');
    assert.equal(
        requestsFor(planWith([['liveness', 1]]), ['liveness', 'token_delta', 'fingerprint']),
        6,
        'a missing plan row falls back to the known cost, not to 1',
    );
    assert.equal(requestsFor(undefined, ['some_unknown_probe']), 1, 'unknown ids can only be guessed at 1');
    const plans = { a: full, b: full };
    assert.equal(
        totalRequests(['a', 'b'], (m) => plans[m], () => ['liveness', 'token_delta', 'fingerprint']),
        12,
        'two models are summed with their own plans, not first × count',
    );
    assert.equal(totalRequests(['a', 'b'], (m) => plans[m], () => ['liveness', 'token_delta']), 6);
});

test('models are grouped by the checks they will actually run (no Claude split any more)', () => {
    const { groupModelsByProbes } = v6();
    // signature 退役后，Claude 和非 Claude 跑的是同一套检查 → 必须合成一单。
    const groups = groupModelsByProbes(['claude-a', 'gpt-b', 'claude-c'], () => ['liveness', 'token_delta', 'fingerprint']);
    assert.deepEqual(groups, [
        { models: ['claude-a', 'gpt-b', 'claude-c'], probes: ['liveness', 'token_delta', 'fingerprint'] },
    ]);
    // 没有可跑检查的模型不进单（hlwy 是另一种 kind，不走这里）。
    const none = groupModelsByProbes(['none', 'gpt-b'], (m) => (m === 'none' ? [] : ['liveness']));
    assert.deepEqual(none, [{ models: ['gpt-b'], probes: ['liveness'] }]);
});

test('auto baseline: own capture of the same model, then hlwy builtin of the same model, never silently substitute a different model', () => {
    const { autoBaselineFor } = v6();
    const builtinOther = baselineEntryFixture({ id: 'b-other', source_kind: 'builtin_hlwy', declared_model: 'deepseek' });
    const builtinSame = baselineEntryFixture({ id: 'b-same', source_kind: 'builtin_hlwy', declared_model: 'GPT-X' });
    const localSame = baselineEntryFixture({ id: 'l-same', source_kind: 'local_capture', declared_model: 'gpt-x' });
    const localBroken = baselineEntryFixture({ id: 'l-bad', source_kind: 'local_capture', declared_model: 'gpt-x', unavailable: true });
    assert.equal(autoBaselineFor('gpt-x', [builtinOther, builtinSame, localSame]).id, 'l-same');
    assert.equal(autoBaselineFor('gpt-x', [builtinOther, builtinSame, localBroken]).id, 'b-same', 'a broken capture is never picked');
    assert.equal(autoBaselineFor('gpt-x', [localBroken, builtinOther]), null);
    assert.equal(autoBaselineFor('gpt-x', [localBroken]), null);
});

test('task blocks come from live progress, hlwy ledger, or say 等待', () => {
    const { taskBlocks, queueOrder } = v6();
    const live = taskBlocks({
        id: 1, status: 'running', kind: 'audit', probes: 'liveness,fingerprint,tokenizer_id',
        live: {
            result_id: 9, model: 'm', sent: 5, planned: 16, started_at: '',
            probes: [
                { id: 'liveness', status: 'done', sent: 1, planned: 1 },
                { id: 'fingerprint', status: 'running', sent: 2, planned: 3 },
                { id: 'tokenizer_id', status: 'waiting', sent: 0, planned: 12 },
            ],
        },
    });
    assert.deepEqual(live.map((b) => [b.label, b.state, b.detail]), [
        ['连通', 'done', '✓ 1/1'],
        ['取数指纹', 'running', '进行中 2/3'],
        // 退役项没有短名了，回落原始 id：旧任务仍能看出当时跑了什么。
        ['tokenizer_id', 'waiting', '等待'],
    ]);
    const hlwy = taskBlocks({ id: 2, status: 'running', kind: 'hlwy_compare', hlwy_summary: { counts: { planned_calls: 100, started_slots: 60, valid: 58 } } });
    assert.deepEqual(hlwy.map((b) => [b.label, b.state, b.detail]), [['数字习惯', 'running', '采样 60 / 100']]);
    const queued = taskBlocks({ id: 3, status: 'queued', kind: 'audit', probes: 'liveness,echo_rewrite' });
    assert.ok(queued.every((b) => b.state === 'waiting' && b.detail === '等待'), 'nothing is invented for a queued job');
    assert.deepEqual(queued.map((b) => b.label), ['连通', 'echo_rewrite'], '退役项回落原始 id，不编造新短名');

    const order = queueOrder([
        { id: 5, status: 'queued' }, { id: 3, status: 'running' }, { id: 4, status: 'queued' }, { id: 2, status: 'done' },
    ]);
    assert.deepEqual(order.map((o) => [o.job.id, o.position]), [[3, 0], [4, 1], [5, 2]]);
});

test('creative frames get a no-network CSP and the pelican prompt is the original one', () => {
    const { creativeSrcDoc, PELICAN_PROMPT, CREATIVE_FRAME_CSP, creativeFailureText } = v6();
    assert.equal(PELICAN_PROMPT, 'Generate an SVG of a pelican riding a bicycle');
    const svg = creativeSrcDoc({ format: 'svg', content: '<svg><circle r="1"/></svg>' });
    assert.ok(svg.includes(CREATIVE_FRAME_CSP) && svg.includes('<svg><circle r="1"/></svg>'));
    assert.match(CREATIVE_FRAME_CSP, /default-src 'none'/);
    const page = creativeSrcDoc({ format: 'html', content: '<!doctype html><html><head><title>x</title></head><body>hi</body></html>' });
    assert.ok(page.indexOf('Content-Security-Policy') < page.indexOf('<title>'), 'the CSP goes first inside <head>');
    assert.equal(creativeFailureText({ status: 'invalid', kind: 'pelican', error: '' }), '没返回合法 SVG');
    assert.equal(creativeFailureText({ status: 'timeout', kind: 'pelican', error: '超时（180 秒没出完）' }), '超时（180 秒没出完）');
    assert.equal(
        creativeFailureText({ status: 'invalid', kind: 'pelican', error: '回复是空的' }),
        '回复是空的',
        'the invalid branch shows the backend reason instead of a generic line',
    );
    assert.equal(creativeFailureText({ status: 'invalid', kind: 'html', error: '' }), '没返回能用的 HTML');
});

test('an svg without a viewBox is not stretched to fill the frame', () => {
    const { creativeSrcDoc } = v6();
    const FULL = 'svg{max-width:100%;max-height:100%;width:100%;height:100%}';
    const FIT = 'svg{max-width:100%;max-height:100%}';
    const withBox = creativeSrcDoc({ format: 'svg', content: '<svg viewBox="0 0 500 450"><rect/></svg>' });
    assert.ok(withBox.includes(FULL), 'a viewBox svg may fill the box: preserveAspectRatio keeps it even');
    const noBox = creativeSrcDoc({ format: 'svg', content: '<svg><circle r="4"/></svg>' });
    assert.equal(noBox.includes(FULL), false, 'no viewBox: never force width/height 100% (that stretches it)');
    assert.ok(noBox.includes(FIT), 'no viewBox: only cap the size');
    assert.ok(noBox.includes('align-items:center;justify-content:center'), 'still centered');
});

test('the creative iframe never gets allow-same-origin', () => {
    const src = readFileSync(path.join(__dirname, '..', 'src/components/modules/model-audit/PelicanTest.tsx'), 'utf8');
    assert.match(src, /sandbox="allow-scripts"/);
    assert.equal(/sandbox="[^"]*allow-same-origin/.test(src), false, 'scripts in the frame must not reach our origin');
    assert.ok(src.includes("t('retention')"));
});

/* ------------------------------------------------------------------ 鹈鹕测试页 */

/* ------------------------------------------------------------------ 任务页 */

test('tasks: running card shows request ledger and blocks, queued ones say where they stand', () => {
    const runtime = createRuntime();
    const cancelled = [];
    const jobs = [
        {
            id: 11, channel_name: 'mistral', status: 'running', total: 1, finished: 0, probes: 'liveness,fingerprint', trigger: 'manual',
            preset: '自定义', created_at: new Date().toISOString(), planned_requests: 4, sent_requests: 2,
            live: { result_id: 1, model: 'zai-glm-5-3', sent: 2, planned: 4, started_at: '', probes: [
                { id: 'liveness', status: 'done', sent: 1, planned: 1 },
                { id: 'fingerprint', status: 'running', sent: 1, planned: 3 },
            ] },
        },
        { id: 12, channel_name: 'workbuddy', status: 'queued', total: 1, finished: 0, probes: 'liveness', trigger: 'manual', created_at: new Date().toISOString() },
        { id: 10, channel_name: 'old', status: 'done', total: 1, finished: 1, probes: 'liveness', trigger: 'schedule', created_at: new Date().toISOString() },
    ];
    const { TasksView } = load('src/components/modules/model-audit/TasksView.tsx', {
        react: runtime.react,
        'next-intl': testIntl,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/button': widgets('Button'),
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
        '@/api/endpoints/model-audit': {
            useAuditJobs: () => ({ data: jobs }),
            usePauseHlwyJob: () => ({ isPending: false }), useResumeHlwyJob: () => ({ isPending: false }),
            useCancelAuditJob: () => ({ isPending: false, variables: undefined, mutate: (id) => cancelled.push(id) }),
        },
        './Queue': { ModelAuditQueue: (props) => ({ type: 'Records', props: { hideActive: props.hideActive, children: null } }), cancelFailureOptions: () => ({ onError: () => {} }) },
    });
    const tree = runtime.render(TasksView, {});
    const body = squash(tree);
    assert.match(body, /近期未完成任务 · 2/);
    assert.match(body, /mistral · zai-glm-5-3/);
    assert.match(body, /2 \/ 4 次/);
    assert.match(body, /连通✓ 1\/1/);
    assert.match(body, /取数指纹进行中 1\/3/);
    assert.match(body, /最近队列第 1/);
    assert.equal(body.includes('old'), false, 'finished jobs live in the records table, not as cards');
    assert.equal(findElement(tree, (n) => n.type === 'Records').props.hideActive, true);
    findAll(tree, (n) => n.type === 'Button' && squash(n) === '取消')[1].props.onClick();
    assert.deepEqual(cancelled, [12], 'cancel targets the job on that card');
});

/* ------------------------------------------------------------------ 检测页 */

test('test tab: multi-model submit keeps one job per probe set, shows totals and budget', async () => {
    const runtime = createRuntime();
    const enqueued = [];
    const toasts = [];
    // 计划按现在的三探针给数：连通 1 次、用量差分 2 次、指纹 3 次 → 快速 3 次 / 全面 6 次。
    const plan = (model) => ({
        protocol: 'openai-chat', model, quick: { ids: [], requests: 0 }, full: { ids: [], requests: 0 },
        probes: [
            { id: 'liveness', requests: 1, applicable: true },
            { id: 'token_delta', requests: 2, applicable: true },
            { id: 'fingerprint', requests: 3, applicable: true },
        ],
    });
    const { ModelAudit } = load('src/components/modules/model-audit/index.tsx', {
        react: runtime.react,
        'next-intl': testIntl,
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/api/endpoints/channel': {
            ChannelType: { Chat: 0, Anthropic: 2 },
            useChannelList: () => ({ data: [{ raw: { id: 2, name: 'gemini_claude', enabled: true, type: 2, selected_models: ['claude-opus-5-5', 'grok-4.7'] } }], isLoading: false }),
        },
        '@/api/endpoints/model-audit': {
            AUDIT_PROBE_IDS: ['liveness', 'token_delta', 'fingerprint'],
            useCreativeRounds: () => ({ data: [] }),
            useLogAnomalies: () => ({ data: undefined }),
            useEnqueueAudit: () => ({ isPending: false, mutateAsync: (vars) => { enqueued.push(vars); return Promise.resolve({ job_id: enqueued.length }); } }),
            useAuditPlans: (channelId, models) => models.map((m) => ({ data: plan(m) })),
            useAuditBudget: () => ({ data: { used: 37, limit: 200, remaining: 163 } }),
            useAuditJobs: () => ({ data: [{ id: 1, status: 'running' }, { id: 2, status: 'queued' }, { id: 3, status: 'done' }] }),
            useHlwyBaselines: () => ({ data: { baselines: [] }, isLoading: false }),
            useDriftPlan: () => ({ data: undefined, error: null, isFetching: false }),
            useEnqueueDriftCheck: () => ({ isPending: false, mutateAsync: async () => { throw Error('unexpected drift enqueue'); } }),
            useHlwyPlan: () => ({ data: undefined, error: undefined, isLoading: false }),
            useEnqueueHlwyCompare: () => ({ isPending: false, mutateAsync: () => Promise.resolve({ job_id: 9 }) }),
            useRecompareHlwy: () => ({ isPending: false, mutate: () => {} }),
            useSaveHlwyBaselineFromResult: () => ({ isPending: false, mutate: () => {} }),
        },
        '@/api/endpoints/setting': { useSettingList: () => ({ data: [] }), useSetSetting: () => ({ mutate: () => {}, isPending: false }), SettingKey: {} },
        '@/components/common/PageWrapper': widgets('PageWrapper'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/ui/switch': widgets('Switch'),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/components/common/Toast': { toast: new Proxy({}, { get: (_, kind) => (...a) => toasts.push([kind, ...a]) }) },
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
        // 要点行/来源卡用真实模块：恒空替身会绕过页面真正的渲染路径。
        '@/lib/audit-highlights': load('src/lib/audit-highlights.ts'),
        '@/lib/audit-budget': { settingBool: (v, f) => (v === 'true' ? true : v === 'false' ? false : f) },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (ch) => ch?.selected_models ?? [] },
        '@/lib/channel-test': { sanitizeChannelTestError: (v) => v },
        './FingerprintCard': { FingerprintCard: () => null },
        './ProvenanceCard': { ProvenanceCard: () => null },
        './BackgroundAuditPanel': { BackgroundAuditPanel: () => 'BackgroundAuditPanel' },
        './BaselineComparisonCard': { BaselineComparisonCard: () => null },
        './DriftModePanel': widgets('DriftModePanel'),
        './DriftReportCard': widgets('DriftReportCard'),
        './HlwyModePanel': { HlwyModePanel: () => null },
        './TasksView': { TasksView: () => 'TasksView' },
        './PelicanTest': { PelicanTest: () => 'PelicanTest' },
        './MultiPicker': widgets('MultiPicker'),
    });
    let tree = runtime.render(ModelAudit, {});
    let body = squash(tree);
    assert.match(body, /任务\s*2/, 'the tasks tab carries the running count');
    // 顶部三段切换是手机主操作：必须是 44px 热区，不能再用 data-compact 缩回 22px。
    const topTabs = findAll(tree, (n) => n.type === 'button' && n.props['aria-pressed'] !== undefined
        && /^(检测|任务|鹈鹕测试)/.test(squash(n)));
    assert.equal(topTabs.length, 3, 'test / tasks / pelican tabs are all rendered');
    for (const tab of topTabs) {
        assert.equal(tab.props['data-compact'], undefined, 'compact opt-out removed');
        assert.match(tab.props.className, /min-h-11/);
        assert.match(tab.props.className, /md:min-h-9/);
    }
    assert.match(body, /鹈鹕测试/);
    assert.match(body, /公共日额度剩余 163 \/ 200（定时体检和鹈鹕共用）。/);
    assert.match(body, /放到后台跑，关掉页面也继续/);
    assert.match(body, /定时体检/);
    assert.match(body, /日常监测/);

    // 单模型：显式切到全面，3 项 = 1 + 2 + 3 = 6 次（默认快速不在此断言）。
    findElement(tree, (n) => n.type === 'button' && squash(n).includes('全面')).props.onClick();
    tree = runtime.render(ModelAudit, {});
    findElement(tree, (n) => n.type === 'MultiPicker').props.onChange(['claude-opus-5-5']);
    tree = runtime.render(ModelAudit, {});
    assert.match(squash(tree), /开始检测 · 1 个模型 · 约 6 次/);

    // 双模型：每个模型 6 次 → 合计 12 次；同一套探针只入一单，不再按 Claude 拆单。
    findElement(tree, (n) => n.type === 'MultiPicker').props.onChange(['claude-opus-5-5', 'grok-4.7']);
    tree = runtime.render(ModelAudit, {});
    body = squash(tree);
    assert.match(body, /开始检测 · 2 个模型 · 约 12 次/);
    findElement(tree, (n) => n.type === 'Button' && squash(n).startsWith('开始检测')).props.onClick();
    await setImmediate();
    assert.equal(enqueued.length, 1, 'one probe set = one job, whatever the models are');
    assert.deepEqual(enqueued[0].models, ['claude-opus-5-5', 'grok-4.7']);
    assert.deepEqual(enqueued[0].probes, ['liveness', 'token_delta', 'fingerprint'], '完整探针表，不只是子集');
    assert.ok(toasts.some(([kind]) => kind === 'success'));

    // 快速：2 项 = 3 次/模型 → 双模型 6 次，probes 只有两项。
    findElement(tree, (n) => n.type === 'button' && squash(n).includes('快速')).props.onClick();
    tree = runtime.render(ModelAudit, {});
    assert.match(squash(tree), /开始检测 · 2 个模型 · 约 6 次/);
    findElement(tree, (n) => n.type === 'Button' && squash(n).startsWith('开始检测')).props.onClick();
    await setImmediate();
    assert.equal(enqueued.length, 2, 'the second click is a second job');
    assert.deepEqual(enqueued[1].probes, ['liveness', 'token_delta']);

    // 三栏切换真的换内容。
    findElement(tree, (n) => n.type === 'button' && squash(n).startsWith('鹈鹕测试')).props.onClick();
    assert.match(squash(runtime.render(ModelAudit, {})), /PelicanTest/);
    findElement(tree, (n) => n.type === 'button' && squash(n).startsWith('任务')).props.onClick();
    assert.match(squash(runtime.render(ModelAudit, {})), /TasksView/);
    // 没有探针也会去写页面上的字：确认打开「任务」后检测页的提交按钮不在。
    assert.equal(findElement(runtime.render(ModelAudit, {}), (n) => n.type === 'Button' && squash(n).startsWith('开始检测')), undefined);
    assert.ok(text(tree).length > 0);
});
