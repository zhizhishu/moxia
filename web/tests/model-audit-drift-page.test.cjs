'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { setImmediate } = require('node:timers/promises');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findElement, squash, widgets } = require('./hlwy-harness.cjs');

const suite = 'drift-fixed12-v1';
const by = (tree, type) => findElement(tree, (n) => n.type === type);
const button = (tree, label) => findElement(tree, (n) => n.type === 'button' && squash(n) === label);
const submit = (tree) => findElement(tree, (n) => n.type === 'Button' && squash(n).startsWith('driftPage.submit'));

function page() {
    const runtime = createRuntime();
    const calls = { plans: [], drift: [], probes: [], hlwy: [], toasts: [] };
    const config = { enabled: false, mismatch: false, loading: false, error: null };
    const mutation = (key) => () => ({ isPending: false, mutateAsync: async (input) => {
        calls[key].push(input);
        return { job_id: 19 };
    } });
    const noop = () => ({ isPending: false });
    const { ModelAudit } = load('src/components/modules/model-audit/index.tsx', {
        react: runtime.react,
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': new Proxy({}, { get: (_, k) => k }),
        '@/lib/utils': { cn: (...v) => v.filter(Boolean).join(' ') },
        '@/lib/channel-test': { sanitizeChannelTestError: (x) => x },
        '@/lib/audit-highlights': load('src/lib/audit-highlights.ts'),
        '@/lib/audit-budget': { settingBool: (v, fallback) => v === undefined ? fallback : v === 'true' },
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/components/common/PageWrapper': widgets('PageWrapper'),
        '@/components/common/Toast': { toast: new Proxy({}, { get: (_, k) => (msg) => calls.toasts.push([k, msg]) }) },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (ch) => ch.selected_models },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: [{ raw: {
            id: 7, name: 'channel', type: 0, enabled: true, selected_models: ['alias', 'other'],
            model_mapping: { alias: 'upstream-name' },
        } }] }) },
        '@/api/endpoints/setting': { useSettingList: () => ({ data: [] }) },
        '@/api/endpoints/model-audit': {
            useAuditPlans: () => [], useAuditBudget: () => ({}), useCreativeRounds: () => ({ data: [] }),
            useAuditJobs: () => ({ data: [] }), useHlwyBaselines: () => ({ data: { baselines: [] } }),
            useHlwyPlan: () => ({}), useEnqueueHlwyCompare: mutation('hlwy'), useEnqueueAudit: mutation('probes'),
            useRecompareHlwy: noop, useSaveHlwyBaselineFromResult: noop, useEnqueueDriftCheck: mutation('drift'),
            useDriftPlan(input) {
                calls.plans.push(input);
                return { isFetching: config.loading, error: config.error, data: input.enabled ? {
                    kind: 'drift_check', suite_id: suite, suite_sha256: 'a'.repeat(64), questions: 12,
                    enabled: config.enabled, repeats: input.repeats, want_logprobs: input.wantLogprobs,
                    planned_calls: config.mismatch ? 1 : input.repeats * 12,
                    logprobs_protocol_supported: false, timeout_seconds: 60, billing_note: 'manual',
                } : undefined };
            },
        },
        './PageSideCards': widgets('RecentAudits PassiveProbeCard FingerprintPromptToggle'),
        './TasksView': widgets('TasksView'), './PelicanTest': widgets('PelicanTest'),
        './BackgroundAuditPanel': widgets('BackgroundAuditPanel'), './MultiPicker': widgets('MultiPicker'),
        './FingerprintCard': widgets('FingerprintCard'), './ProvenanceCard': widgets('ProvenanceCard'),
        './BaselineComparisonCard': widgets('BaselineComparisonCard'), './HlwyModePanel': widgets('HlwyModePanel'),
        './DriftModePanel': widgets('DriftModePanel'), './DriftReportCard': widgets('DriftReportCard'),
    });
    return { config, calls, render: () => runtime.render(ModelAudit, {}) };
}

test('only an explicit click submits one drift job, never a probe, HLWY job, or implicit second click', async () => {
    const p = page();
    let tree = p.render();
    assert.equal(p.calls.plans.at(-1).enabled, false);
    button(tree, 'driftPage.mode').props.onClick();
    tree = p.render();
    assert.equal(p.calls.plans.at(-1).enabled, true);
    assert.equal(submit(tree).props.disabled, true);
    submit(tree).props.onClick();
    assert.deepEqual(p.calls.drift, []);
    p.config.enabled = true;
    const panel = by(tree, 'DriftModePanel');
    panel.props.onRepeatsChange(2);
    panel.props.onWantLogprobsChange(true);
    tree = p.render();
    assert.deepEqual(p.calls.plans.at(-1), { channelId: 7, model: 'alias', repeats: 2, wantLogprobs: true, enabled: true });
    assert.equal(submit(tree).props.disabled, false);
    assert.deepEqual(p.calls.drift, [], 'selecting options is free');
    submit(tree).props.onClick();
    submit(tree).props.onClick();
    await setImmediate();
    assert.deepEqual(p.calls.drift, [{ channel_id: 7, kind: 'drift_check', models: ['alias'],
        drift: { repeats: 2, want_logprobs: true, suite_id: suite } }]);
    assert.deepEqual(p.calls.probes, []);
    assert.deepEqual(p.calls.hlwy, []);
});

test('free preview fails closed for stale, missing, errored or fetching data and never substitutes a paid target', () => {
    const p = page();
    p.config.enabled = true;
    button(p.render(), 'driftPage.mode').props.onClick();
    for (const [key, val] of [['loading', true], ['mismatch', true], ['error', new Error('plan offline')]]) {
        p.config[key] = val;
        const tree = p.render();
        assert.equal(submit(tree).props.disabled, true);
        submit(tree).props.onClick();
        p.config[key] = key === 'error' ? null : false;
    }
    for (const selection of [['alias', 'other'], []]) {
        by(p.render(), 'MultiPicker').props.onChange(selection);
        const tree = p.render();
        assert.equal(p.calls.plans.at(-1).enabled, false);
        assert.equal(submit(tree).props.disabled, true);
        submit(tree).props.onClick();
    }
    assert.deepEqual(p.calls.drift, []);
    assert.deepEqual(p.calls.probes, []);
});

test('opening a stored drift result passes the actual id and raw report to the comparison card without running again', () => {
    const p = page();
    const tree = p.render();
    findElement(tree, (n) => n.type === 'button' && n.props['aria-pressed'] !== undefined && squash(n).startsWith('任务')).props.onClick();
    const raw = { schema: 'moxia-drift-report-v1', suite_id: suite, execution: 'canceled',
        items: [], summary: { total: 12, passed: 0, logprobs_status: 'unsupported_protocol' } };
    by(p.render(), 'TasksView').props.onOpenReport({ id: 901, report: JSON.stringify(raw) });
    const card = by(p.render(), 'DriftReportCard');
    assert.equal(card.props.resultId, 901);
    assert.deepEqual(card.props.report, raw);
    assert.deepEqual(p.calls.drift, []);
    assert.deepEqual(p.calls.probes, []);
});
