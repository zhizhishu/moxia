'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const noop = () => {};
const root = 'src/components/modules/risk-audit/';
const audit = load('src/api/endpoints/request-audit.ts', {
    react: {}, '@tanstack/react-query': {}, '../client': {}, './setting': {},
});
const { ruleWithScope } = load(root + 'rule-target-draft.ts');
const targeted = { ...audit.blankRequestAuditRule(), id: 'fixture', name: 'Fixture', instructions: 'Review a synthetic example',
    targets: { user_ids: [2], plan_ids: [4] }, on_error: 'block', always_review: true };
const config = (over = {}) => ({
    ...audit.blankRequestAuditConfig(), enabled: false, scope: 'channels',
    channel_id: 2, model: 'fixture', rules: [targeted], ...over,
});

function pageHarness(input) {
    const raw = JSON.stringify(input);
    const slots = [], saves = [], errors = [];
    let cursor = 0;
    const react = {
        useEffect: noop, useLayoutEffect: noop, useMemo: (fn) => fn(),
        useState(initial) {
            const index = cursor++;
            if (!(index in slots)) slots[index] = typeof initial === 'function' ? initial() : initial;
            return [slots[index], (next) => { slots[index] = typeof next === 'function' ? next(slots[index]) : next; }];
        },
        useRef(initial) { return react.useState(() => ({ current: initial }))[0]; },
    };
    const { useRiskAuditPage } = load(root + 'use-risk-audit-page.tsx', {
        react, 'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/request-audit': {
            ...audit, useRequestAuditSetting: () => ({ raw, ...audit.parseRequestAuditConfig(raw) }),
            useRequestAuditRecords: () => ({}), useRequestAuditCost: () => ({}), useReleaseRequestAuditPolicyBlock: () => ({}),
        },
        '@/api/endpoints/setting': { useSetSetting: () => ({ mutate: (payload, callbacks) => saves.push({ payload, callbacks }) }) },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [] }) }, '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/api/endpoints/model': { useModelTest: () => ({}) }, '@/lib/channel-test': {},
        '@/components/common/Toast': { toast: { success: noop, warning: noop, error: (msg) => errors.push(msg) } },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: () => [] },
    });
    const render = () => { cursor = 0; return useRiskAuditPage(); };
    const edit = () => { render().setEditing({ mode: 'edit', rule: render().draft.rules[0] }); return render(); };
    const wire = (index) => JSON.parse(saves[index].payload.value);
    return { saves, errors, render, edit, wire };
}

// This uses the real form projection (including RuleDialog's final spread) then
// the real page upsert, FIFO queue, policy checker and wire serializer.
function submit(page, draft, specific, targets) {
    const scoped = ruleWithScope(draft, specific, targets);
    if (scoped) page.upsertRule({ ...scoped, id: scoped.id.trim(), name: scoped.name.trim() });
    return scoped;
}

test('switch targeted to shared: explicit deletion survives queued quick edits without widening global scope', () => {
    const h = pageHarness(config({ plan_ids: [5], exclude_channel_ids: [9] }));
    const page = h.edit();
    const draft = page.draft.rules[0];
    const scoped = submit(page, draft, false, draft.targets);
    assert.ok(Object.hasOwn(scoped, 'targets'));
    assert.equal(scoped.targets, undefined);
    page.patchRule(draft, { threshold: 0.9 });
    page.toggleRule(draft, false);
    assert.equal(h.saves.length, 1);
    for (let i = 0; i < 3; i++) {
        const wire = h.wire(i);
        assert.ok(!Object.hasOwn(wire.rules[0], 'targets'));
        assert.equal(wire.rules[0].on_error, 'block', 'inactive policy is intentionally retained');
        assert.equal(wire.scope, 'channels');
        assert.deepEqual(wire.plan_ids, [5]);
        assert.deepEqual(wire.exclude_channel_ids, [9]);
        if (i > 0) assert.equal(wire.rules[0].threshold, 0.9);
        if (i === 2) assert.equal(wire.rules[0].enabled, false);
        h.saves[i].callbacks.onSuccess();
    }
    assert.equal(h.saves.length, 3);
    assert.equal(h.render().editing, null);
});

test('block to default is explicit; old partial editor and enable toggle preserve unrelated target policy', () => {
    const h = pageHarness(config());
    const page = h.edit();
    const draft = page.draft.rules[0];
    const scoped = submit(page, { ...draft, on_error: undefined }, true, draft.targets);
    assert.ok(Object.hasOwn(scoped, 'on_error'));
    assert.equal(scoped.on_error, undefined);
    const { targets, on_error, ...legacyEdit } = draft;
    page.upsertRule({ ...legacyEdit, name: 'Retitled' });
    page.toggleRule(draft, false);
    assert.equal(h.saves.length, 1);
    for (let i = 0; i < 3; i++) {
        const rule = h.wire(i).rules[0];
        assert.ok(!Object.hasOwn(rule, 'on_error'));
        assert.deepEqual(rule.targets, targeted.targets);
        assert.equal(rule.always_review, true);
        if (i > 0) assert.equal(rule.name, 'Retitled');
        if (i === 2) assert.equal(rule.enabled, false);
        h.saves[i].callbacks.onSuccess();
    }
    assert.equal(h.saves.length, 3);
});

test('untouched explicit policy retained; bad targets and clearing final active include never auto-expand scope', () => {
    const h = pageHarness(config({ enabled: true }));
    const page = h.edit();
    const draft = page.draft.rules[0];
    for (const bad of [{}, { user_ids: [] }, { user_ids: [0] }, { user_ids: [2], plan_ids: [] }]) {
        assert.equal(submit(page, draft, true, bad), null);
        page.upsertRule({ ...draft, targets: bad });
    }
    assert.equal(h.saves.length, 0);
    submit(page, draft, false, draft.targets);
    assert.equal(h.saves.length, 0, 'removing last active target leaves empty shared range and cannot save');
    assert.deepEqual(h.render().draft.rules[0].targets, targeted.targets);
    submit(page, { ...draft, name: 'Retitled' }, true, draft.targets);
    assert.equal(h.saves.length, 1);
    assert.deepEqual(h.wire(0).rules[0].targets, targeted.targets);
    assert.equal(h.wire(0).rules[0].on_error, 'block');
    assert.equal(h.wire(0).rules[0].name, 'Retitled');
    assert.equal(h.wire(0).scope, 'channels');
    assert.deepEqual(h.wire(0).channel_ids, []);
    assert.deepEqual(h.wire(0).plan_ids, []);
});
