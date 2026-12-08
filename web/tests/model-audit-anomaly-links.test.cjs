'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findElement, squash } = require('./hlwy-harness.cjs');

/**
 * 「日常监测发现用量对不上」不能是死按钮，也不能数一套、点进去筛另一套。
 *
 * 检测页没有单独的异常报告，这些线索本来就落在日志里：点击必须真的跳到日志页，
 * 并按选中的那个模型 + 窗口天数把筛选带上，同时弹出可见反馈。
 */

const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');

function loadLinks() {
    const state = { preset: undefined, route: undefined, toasts: [] };
    const toast = new Proxy({}, {
        get: (_target, kind) => (...args) => state.toasts.push([String(kind), ...args]),
    });
    const module = load('src/components/modules/model-audit/anomaly-links.ts', {
        '@/components/common/Toast': { toast },
        '@/components/modules/log/log-preset': {
            useLogPresetStore: { getState: () => ({ setPreset: (preset) => { state.preset = preset; } }) },
        },
        '@/components/modules/navbar/nav-store': {
            useNavStore: { getState: () => ({ setActiveItem: (route) => { state.route = route; } }) },
        },
    });
    return { module, state };
}

const finding = (over = {}) => ({
    code: 'latency_spike',
    severity: 'low',
    channel_id: 1,
    channel_name: '渠道',
    model: 'model-a',
    title: '近期成功调用明显变慢',
    ...over,
});

const probe = (over = {}) => ({
    code: 'token_arithmetic',
    severity: 'medium',
    channel_id: 1,
    channel_name: '渠道',
    model: 'model-b',
    count: 3,
    total: 10,
    title: '总 token 不等于输入加输出',
    ...over,
});

function loadSideCards(report) {
    const runtime = createRuntime();
    const opened = [];
    const module = load('src/components/modules/model-audit/PageSideCards.tsx', {
        react: runtime.react,
        'lucide-react': new Proxy({}, { get: (_target, name) => String(name) }),
        '@/api/endpoints/model-audit': {
            useLogAnomalies: () => ({ data: report }),
            useAuditJobs: () => ({ data: [] }),
        },
        '@/components/common/Toast': { toast: { success() {}, error() {}, warning() {}, info() {} } },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/api/endpoints/setting': {
            useSettingList: () => ({ data: [] }),
            useSetSetting: () => ({ mutate() {}, isPending: false }),
            SettingKey: {},
        },
        './page-model': { windowDays: (hours) => (hours ? Math.max(1, Math.round(hours / 24)) : 7) },
    });
    const render = () => runtime.render(module.PassiveProbeCard, {
        onOpenFindings: (model, days) => opened.push([model, days]),
    });
    return { module, render, opened };
}

test('clicking the anomaly hint opens the log page filtered to the model and window', () => {
    const { module, state } = loadLinks();
    module.openAnomalyLogs('gpt-test', 2, new Date(2026, 0, 10, 12));
    assert.equal(state.route, 'log', 'must really switch to the log route');
    assert.deepEqual(state.preset, {
        model: 'gpt-test',
        startDate: '2026-01-09',
        endDate: '2026-01-10',
    });
    assert.equal(state.toasts[0][0], 'info', 'the jump is announced');
    assert.match(state.toasts[0][1], /gpt-test/);
    assert.match(state.toasts[0][1], /只按模型/, 'toast is explicit that only the selected model is filtered');
});

test('an anomaly without a model still opens the log page with the time window and says why', () => {
    const { module, state } = loadLinks();
    module.openAnomalyLogs('', 7, new Date(2026, 0, 10, 12));
    assert.equal(state.route, 'log');
    assert.deepEqual(state.preset, { startDate: '2026-01-04', endDate: '2026-01-10' });
    assert.equal(state.toasts[0][0], 'warning');
    assert.match(state.toasts[0][1], /未按模型过滤/);
});

test('focus picks one model and keeps the displayed count in that same scope', () => {
    const { anomalyFocus, anomalyFocusLabel } = load('src/components/modules/model-audit/anomaly-summary.ts', {});
    const twoModels = anomalyFocus(
        [probe({ model: 'model-b' })],
        [finding({ model: 'model-a' }), finding({ model: 'model-a', code: 'output_token_drop', severity: 'medium' })],
    );
    assert.deepEqual(twoModels, { model: 'model-b', count: 1, hardCount: 1, usageCount: 1 });
    const usageLabel = anomalyFocusLabel(twoModels, 2);
    assert.match(usageLabel, /「model-b」有 1 条/);
    assert.match(usageLabel, /用量对不上/);
    assert.equal(usageLabel.includes('model-a'), false);

    // 只有延迟/输出这类行为线索：选条数最多的模型，但不能叫「用量对不上」。
    const behavior = anomalyFocus(undefined, [
        finding({ model: 'model-a' }),
        finding({ model: 'model-a', code: 'output_token_drop' }),
        finding({ model: 'model-b', code: 'echo_mismatch_rate', severity: 'medium' }),
    ]);
    assert.deepEqual(behavior, { model: 'model-a', count: 2, hardCount: 0, usageCount: 0 });
    const behaviorLabel = anomalyFocusLabel(behavior, 7);
    assert.match(behaviorLabel, /「model-a」有 2 条异常线索/);
    assert.equal(behaviorLabel.includes('用量对不上'), false);

    // 没有带模型名的线索：计数是全部线索，链接退化为只按时间筛。
    const noModel = anomalyFocus([probe({ model: '' })], [finding({ model: '' })]);
    assert.deepEqual(noModel, { model: '', count: 2, hardCount: 0, usageCount: 0 });
    assert.match(anomalyFocusLabel(noModel, 7), /2 条异常线索（未带模型）/);

    // 硬校验里不是用量账目的码（例如回显型号不符）也不能叫「用量对不上」。
    const echo = anomalyFocus([probe({ model: 'model-c', code: 'model_echo_spurious' })], undefined);
    assert.deepEqual(echo, { model: 'model-c', count: 1, hardCount: 1, usageCount: 0 });
    const echoLabel = anomalyFocusLabel(echo, 7);
    assert.match(echoLabel, /硬校验异常/);
    assert.equal(echoLabel.includes('用量对不上'), false);
});

test('backend unknown sentinel is treated as no model, never as a real filter', () => {
    const { anomalyFocus, anomalyFocusLabel } = load('src/components/modules/model-audit/anomaly-summary.ts', {});
    // 后端 logAnomalyModelName 缺模型时写死 'unknown'（internal/op/log_anomaly.go:363-371）。
    const sentinelOnly = anomalyFocus(
        [probe({ model: 'unknown' })],
        [finding({ model: 'unknown' }), finding({ model: 'unknown' })],
    );
    assert.deepEqual(sentinelOnly, { model: '', count: 3, hardCount: 0, usageCount: 0 });
    assert.match(anomalyFocusLabel(sentinelOnly, 7), /3 条异常线索（未带模型）/);

    // 哨兵混着真实模型：哨兵不入组，真实模型按自己的条数被选中。
    const mixed = anomalyFocus(
        [probe({ model: 'unknown' })],
        [
            finding({ model: 'model-a' }),
            finding({ model: 'model-a', code: 'output_token_drop' }),
            finding({ model: 'unknown' }),
        ],
    );
    assert.deepEqual(mixed, { model: 'model-a', count: 2, hardCount: 0, usageCount: 0 });
});

test('two-model card shows the selected model/count and links exactly that model', () => {
    const view = loadSideCards({
        window_hours: 48,
        sample_count: 20,
        bucket_count: 2,
        findings: [
            finding({ model: 'model-a' }),
            finding({ model: 'model-a', code: 'output_token_drop', severity: 'medium' }),
        ],
        probe_findings: [probe({ model: 'model-b' })],
        disclaimer: '仅供参考',
    });
    const tree = view.render();
    const body = squash(tree);
    assert.match(body, /「model-b」有 1 条线索（含用量对不上）/);
    assert.equal(body.includes('model-a'), false, 'count and link must describe one model, not all findings');
    const button = findElement(tree, (node) => node.type === 'button' && squash(node).includes('model-b'));
    assert.ok(button, 'anomaly hint is a real button');
    button.props.onClick();
    assert.deepEqual(view.opened, [['model-b', 2]], 'click targets the model shown on the card');
});

test('sentinel-only card falls back to the time-only callback and log filter', () => {
    const view = loadSideCards({
        window_hours: 48,
        sample_count: 20,
        bucket_count: 1,
        findings: [finding({ model: 'unknown' }), finding({ model: 'unknown' })],
        probe_findings: [probe({ model: 'unknown' })],
        disclaimer: '仅供参考',
    });
    const tree = view.render();
    const body = squash(tree);
    assert.match(body, /未带模型/);
    assert.equal(body.includes('unknown'), false, 'the backend sentinel must never reach the UI as a model');
    const button = findElement(tree, (node) => node.type === 'button' && squash(node).includes('未带模型'));
    assert.ok(button, 'sentinel-only findings still produce a real hint');
    button.props.onClick();
    assert.deepEqual(view.opened, [['', 2]], 'empty model = time-only callback');

    const links = loadLinks();
    links.module.openAnomalyLogs(view.opened[0][0], view.opened[0][1], new Date(2026, 0, 10, 12));
    assert.deepEqual(links.state.preset, { startDate: '2026-01-09', endDate: '2026-01-10' });
    assert.equal(Object.hasOwn(links.state.preset, 'model'), false, 'no model filter is sent');
});

test('the audit page wires the hint to the log jump instead of rendering a no-op', () => {
    const index = read('src/components/modules/model-audit/index.tsx');
    const cards = read('src/components/modules/model-audit/PageSideCards.tsx');
    assert.match(index, /<PassiveProbeCard onOpenFindings=\{openFindings\} \/>/);
    assert.match(index, /import\('\.\/anomaly-links'\)/);
    assert.match(index, /module\.openAnomalyLogs\(model, days\)/);
    // 异常卡片把选中的模型和天数传出去；没有模型时也照样回调，不是静默 return。
    assert.match(cards, /onOpenFindings: \(model: string, days: number\) => void/);
    assert.match(cards, /anomalyFocus\(logAnomalies\?\.probe_findings, logAnomalies\?\.findings\)/);
    assert.match(cards, /onClick=\{\(\) => onOpenFindings\(focusModel, days\)\}/);
});
