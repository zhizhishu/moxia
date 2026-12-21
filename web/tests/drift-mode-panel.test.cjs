'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const file = 'src/components/modules/model-audit/DriftModePanel.tsx';
const source = fs.readFileSync(path.join(__dirname, '..', file), 'utf8');
const key = 'model_audit_drift_enabled';
const hash = '0123456789abcdef'.repeat(4);
const Switch = () => null;
const element = (type, props) => ({ type, props: props || {} });
const jsxRuntime = { jsx: element, jsxs: element, Fragment: Symbol('Fragment') };

function fixture() {
    const settings = { data: [{ key, value: 'true' }], isError: false, error: null };
    const changes = { mutations: [], invalidations: [], repeats: [], log: [] };
    const setting = {
        isPending: false, error: null,
        mutate: (payload, options) => changes.mutations.push({ payload, options }),
    };
    const plan = {
        enabled: true, repeats: 1, want_logprobs: false, planned_calls: 12, timeout_seconds: 240,
        suite_id: 'fixture-suite-12', suite_sha256: hash, logprobs_protocol_supported: true,
        billing_note: 'duplicate billing fixture',
    };
    const p = {
        repeats: 1, wantLogprobs: false, plan, planLoading: false, planError: '',
        onRepeatsChange: n => changes.repeats.push(n),
        onWantLogprobsChange: v => changes.log.push(v),
    };
    const { DriftModePanel } = load(file, {
        'react/jsx-runtime': jsxRuntime,
        'next-intl': { useTranslations: () => (label, vars) => {
            if (label === 'quote') return 'quote:' + vars.calls + '/' + vars.seconds;
            if (label === 'rounds') return 'rounds:' + vars.n;
            return label;
        } },
        '@tanstack/react-query': { useQueryClient: () => ({
            invalidateQueries: q => changes.invalidations.push(q),
        }) },
        '@/api/endpoints/setting': { useSettingList: () => settings, useSetSetting: () => setting },
        '@/lib/audit-budget': { settingBool: (v, fallback) => v === undefined ? fallback : v === 'true' },
        '@/components/ui/switch': { Switch },
    });
    return { settings, setting, changes, plan, render: (overrides = {}) => DriftModePanel({ ...p, ...overrides }) };
}

// Walk only rendered children, never attributes; in particular title is not visible text.
function walk(node, visit) {
    if (Array.isArray(node)) { node.forEach(child => walk(child, visit)); return; }
    if (node == null || typeof node === 'boolean') return;
    visit(node);
    if (typeof node === 'object') walk(node.props?.children, visit);
}

function elements(tree, predicate) {
    const result = [];
    walk(tree, n => { if (typeof n === 'object' && predicate(n)) result.push(n); });
    return result;
}

function visible(tree) {
    const result = [];
    walk(tree, n => { if (typeof n === 'string' || typeof n === 'number') result.push(String(n)); });
    return result;
}

function namedSwitch(tree, label) {
    const hits = elements(tree, n => n.type === Switch && n.props['aria-label'] === label);
    assert.equal(hits.length, 1, label);
    return hits[0].props;
}

test('region has no boxed inner card, native checkbox/radio or fractional spacing', () => {
    assert.doesNotMatch(source, /<input\b[^>]*\btype\s*=\s*["'](?:checkbox|radio)["']/i);
    assert.doesNotMatch(source, /\bborder(?:-[\w-]+)?\b/);
    assert.doesNotMatch(source, /\b(?:p[xytrbl]?|gap(?:-[xy])?|space-[xy])-(?:2\.5|3\.5)\b/);
    const tree = fixture().render();
    assert.match(tree.props.className, /\bbg-surface-region\b/);
    assert.equal(elements(tree, n => n.type === Switch).length, 2);
    for (const unwanted of ['disclaimer', 'manual', 'duplicate billing fixture']) {
        assert.ok(!visible(tree).includes(unwanted), unwanted);
    }
});

test('permission switch persists the new value and invalidates only after success', () => {
    const f = fixture();
    const allow = namedSwitch(f.render(), 'allow');
    assert.equal(allow.checked, true);
    assert.equal(allow.disabled, false);
    for (const v of [false, true]) allow.onCheckedChange(v);
    assert.deepEqual(f.changes.mutations.map(x => ({ ...x.payload })), [
        { key, value: 'false' }, { key, value: 'true' },
    ]);
    assert.deepEqual(f.changes.invalidations, []);
    for (const m of f.changes.mutations) m.options.onSuccess();
    assert.deepEqual(f.changes.invalidations.map(q => ({ queryKey: [...q.queryKey] })), [
        { queryKey: ['model-audit', 'drift-plan'] }, { queryKey: ['model-audit', 'drift-plan'] },
    ]);
    f.settings.data[0].value = 'false';
    assert.equal(namedSwitch(f.render(), 'allow').checked, false);
    assert.ok(visible(f.render()).includes('disabled'));
    assert.equal(namedSwitch(f.render(), 'allow').disabled, false);
    f.setting.isPending = true;
    assert.equal(namedSwitch(f.render(), 'allow').disabled, true);
    f.setting.isPending = false;
    f.settings.isError = true;
    f.settings.error = new Error('load failed');
    f.setting.error = new Error('save failed');
    const errorTree = f.render();
    assert.equal(namedSwitch(errorTree, 'allow').disabled, true);
    assert.deepEqual(elements(errorTree, n => n.props.role === 'alert').map(n => visible(n).join('')),
        ['load failed', 'save failed']);
    f.settings.isError = false;
    f.settings.data = undefined;
    assert.equal(namedSwitch(f.render(), 'allow').disabled, true);
});

test('repeat pills and logprobs switch report exact controlled values without saving settings', () => {
    const f = fixture();
    for (const repeats of [1, 2]) {
        const tree = f.render({ repeats });
        const groups = elements(tree, n => n.props.role === 'group' && n.props['aria-label'] === 'repeats');
        assert.equal(groups.length, 1);
        const pills = elements(groups[0], n => n.type === 'button');
        assert.deepEqual(pills.map(n => visible(n).join('')), ['rounds:1', 'rounds:2']);
        assert.deepEqual(pills.map(n => n.props.type), ['button', 'button']);
        assert.deepEqual(pills.map(n => n.props['aria-pressed']), [repeats === 1, repeats === 2]);
        for (const b of pills) b.props.onClick();
    }
    for (const v of [false, true]) {
        const tree = f.render({ wantLogprobs: v });
        assert.ok(visible(tree).includes('requestLogHint'));
        const control = namedSwitch(tree, 'requestLog');
        assert.equal(control.checked, v);
        control.onCheckedChange(!v);
    }
    assert.deepEqual(f.changes.repeats, [1, 2, 1, 2]);
    assert.deepEqual(f.changes.log, [true, false]);
    assert.deepEqual(f.changes.mutations, []);
});

test('the current quote shows only its estimate and info glyph; hash and suite live in title', () => {
    const f = fixture();
    const summary = elements(f.render(), n => n.props['aria-live'] === 'polite');
    assert.equal(summary.length, 1);
    assert.deepEqual(visible(summary[0]), ['quote:12/240', 'ⓘ']);
    const tips = elements(summary[0], n => n.props.title);
    assert.equal(tips.length, 1);
    assert.equal(tips[0].props.title, 'suiteHashLabel: fixture-suite-12 · SHA-256: ' + hash);
    assert.deepEqual(visible(tips[0]), ['ⓘ']);
});

test('stale, missing or failed plans never display an old estimate or suite', () => {
    const f = fixture();
    for (const [overrides, line] of [
        [{ repeats: 2 }, 'needPlan'],
        [{ wantLogprobs: true }, 'needPlan'],
        [{ plan: null, planLoading: true }, 'loading'],
        [{ planError: 'quote failed' }, 'quote failed'],
    ]) {
        const tree = f.render(overrides);
        assert.ok(visible(tree).includes(line));
        assert.ok(!visible(tree).some(s => s.startsWith('quote:')));
        assert.equal(elements(tree, n => n.props.title).length, 0);
        if (overrides.planError) assert.equal(elements(tree, n => n.props.role === 'alert').length, 1);
    }
    const plan = { ...f.plan, enabled: false, logprobs_protocol_supported: false };
    assert.ok(visible(f.render({ plan })).includes('disabled'));
    assert.ok(!visible(f.render({ plan })).includes('unsupported'));
    assert.ok(visible(f.render({ plan: { ...plan, want_logprobs: true }, wantLogprobs: true })).includes('unsupported'));
});
