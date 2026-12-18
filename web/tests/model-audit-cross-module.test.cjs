'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findAll, findElement, squash, widgets } = require('./hlwy-harness.cjs');

const base = 'src/components/modules/model-audit/';
const meta = load(base + 'audit-summary-meta.ts');

test('keeps recent job units separate from rounds; missing or failed reads never turn into zero', () => {
    const jobs = ['pending', 'queued', 'running', 'pausing', 'paused', 'done'].map((status) => ({ status }));
    assert.deepEqual(meta.recentJobCounts(jobs, false), { queued: 2, running: 1, pausing: 1, paused: 1, total: 5 });
    assert.equal(meta.recentJobCounts([], true), null);
    assert.equal(meta.recentJobCounts(undefined, false), null);
    assert.equal(meta.recentActiveRounds([{ active: 5 }, { active: 4 }, { active: 0 }], false), 2);
    assert.equal(meta.recentActiveRounds([], false), 0);
    assert.equal(meta.recentActiveRounds([], true), null);
    assert.equal(meta.recentActiveRounds([{ active: null }], false), null);
});

test('only recorded identity is evidence: no fallback to result winner, aliases or bare request name', () => {
    assert.deepEqual(meta.recordedHlwyIdentity(null), {});
    const summary = { best_match: 'winner', chosen_baseline_id: 'reference', upstream_model: 'mapped' };
    assert.deepEqual(meta.recordedHlwyIdentity(summary), { upstream: 'mapped', baseline: 'reference' });
    assert.equal(meta.recordedHlwyIdentity({ model: 'alias', best_match: 'winner' }).upstream, undefined);
});

function card(status, kind = 'hlwy_compare', hasSummary = true) {
    const runtime = createRuntime();
    const calls = [];
    const job = { id: 17, total: 1, finished: 0, status, kind, single_model: 'request-alias',
        drift_summary: kind === 'drift_check' && hasSummary ? { planned_calls: 24, started_calls: 18, total: 24, passed: 0 } : null,
        hlwy_summary: hasSummary ? { upstream_model: 'upstream-snapshot', chosen_baseline_id: 'selected-baseline',
            counts: { started_slots: 60, valid: 56, planned_calls: 100 } } : null };
    const mutation = (action) => () => ({ isPending: false, mutate: (id) => calls.push([action, id]) });
    const { TasksView } = load(base + 'TasksView.tsx', {
        react: runtime.react,
        'next-intl': { useTranslations: () => (key, args) => [key, ...Object.values(args ?? {})].join(' ') },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/components/ui/button': widgets('Button'), '@/components/common/Toast': { toast: { error: () => {} } },
        '../../ui/number-ticker': { NumberTicker: ({ value }) => String(value) },
        '@/api/endpoints/model-audit': { useAuditJobs: () => ({ data: [job] }), useCancelAuditJob: mutation('cancel'),
            usePauseHlwyJob: mutation('pause'), useResumeHlwyJob: mutation('resume') },
        './hlwy': { isHlwyJob: (row) => row.kind === 'hlwy_compare' },
        './Queue': { ModelAuditQueue: () => null, cancelFailureOptions: () => ({}) },
    });
    return { tree: runtime.render(TasksView, {}), calls };
}

test('hlwy card: recorded labels, honest sampling counts, reversible controls only on explicit click', () => {
    for (const [status, action] of [['pending', 'pause'], ['queued', 'pause'], ['running', 'pause'], ['paused', 'resume']]) {
        const { tree, calls } = card(status);
        const body = squash(tree);
        for (const evidence of ['request-alias', 'upstream-snapshot', 'selected-baseline', 'sampleProgress 56 60 100'])
            assert.ok(body.includes(evidence), evidence);
        assert.deepEqual(calls, []);
        const button = findElement(tree, (el) => el.type === 'Button' && squash(el) === action);
        assert.ok(button, status + ' expected ' + action);
        assert.equal(button.props.disabled, false);
        button.props.onClick();
        assert.deepEqual(calls, [[action, 17]]);
    }
});

test('drift task has no pause/resume, no probe progress and does not equate dispatched calls to grades', () => {
    for (const hasSummary of [true, false]) {
        const { tree, calls } = card('running', 'drift_check', hasSummary);
        assert.deepEqual(calls, []);
        assert.equal(findElement(tree, (el) => el.props.role === 'progressbar'), undefined);
        assert.equal(findAll(tree, (el) => el.type === 'Button' && ['pause', 'resume'].includes(squash(el))).length, 0);
        assert.match(squash(tree), hasSummary ? /started 18 24/ : /noLedger/);
    }
});

test('no controls on ordinary jobs or while pausing; missing observations stay missing', () => {
    for (const status of ['pausing', 'running']) {
        const { tree } = card(status, status === 'running' ? 'probe' : 'hlwy_compare', false);
        assert.equal(findAll(tree, (el) => el.type === 'Button' && ['resume', 'pause'].includes(squash(el))).length, 0);
        if (status === 'pausing') {
            assert.match(squash(tree), /noProgress/);
            assert.ok(!squash(tree).includes('sampleProgress 0'));
        }
    }
});
