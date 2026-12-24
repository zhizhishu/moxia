'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const noop = () => {};
const audit = load('src/api/endpoints/request-audit.ts', {
    react: {}, '@tanstack/react-query': {}, '../client': {}, './setting': {},
});
const rule = (over = {}) => ({ ...audit.blankRequestAuditRule(), instructions: 'check sample', ...over });
const config = (rules, over = {}) => ({ ...audit.blankRequestAuditConfig(), enabled: true, scope: 'channels', channel_id: 2, model: 'fixture', rules, ...over });
const wire = (value) => JSON.parse(audit.serializeRequestAuditConfig(value));

test('strict reader/writer round trip; explicit allow differs from inherited policy', () => {
    const targets = { user_ids: [9, 3, 9], plan_ids: [8], channel_ids: [7, 4] };
    for (const on_error of ['allow', 'block', undefined]) {
        const data = config([rule({ targets, on_error }), rule({ id: 'legacy' })]);
        const parsed = audit.parseRequestAuditConfig(JSON.stringify(data));
        assert.equal(parsed.error, null);
        const saved = wire(parsed.config);
        assert.deepEqual(saved.rules[0].targets, { user_ids: [3, 9], plan_ids: [8], channel_ids: [4, 7] });
        assert.equal(Object.hasOwn(saved.rules[0], 'on_error'), on_error !== undefined);
        assert.equal(saved.rules[0].on_error, on_error);
        assert.equal(Object.hasOwn(saved.rules[1], 'targets'), false);
        assert.equal(Object.hasOwn(saved.rules[1], 'on_error'), false);
        assert.deepEqual(wire(audit.parseRequestAuditConfig(JSON.stringify(saved)).config), saved);
        assert.deepEqual(data.rules[0].targets.user_ids, [9, 3, 9], 'writer does not mutate the form');
    }
});

test('invalid policy rejects the whole import, local save and direct serialization even when disabled', () => {
    const invalid = [
        ...[null, {}, [], '', { user_ids: [] }, { plan_ids: [] }, { channel_ids: [] },
            { user_ids: [2], plan_ids: [] }, { user_ids: [2], group_ids: [4] },
            { user_ids: 4 }, { plan_ids: null }, { channel_ids: {} },
            ...[0, -1, 1.5, true, null, '2', Number.MAX_SAFE_INTEGER + 1].map((id) => ({ user_ids: [1, id] })),
        ].map((targets) => ({ targets })),
        ...[null, '', 'ALLOW', ' block', 'continue', 0, false].map((on_error) => ({ on_error })),
    ];
    for (const fields of invalid) {
        const bad = config([rule(), rule({ id: 'bad', enabled: false, ...fields })], { enabled: false, scope: 'global' });
        const { config: fallback, error } = audit.parseRequestAuditConfig(JSON.stringify(bad));
        assert.match(error, /^rules\[1\]\.(targets|on_error)/);
        assert.equal(fallback.enabled, false);
        assert.deepEqual(fallback.rules, []);
        assert.equal(audit.requestAuditSaveIssue(bad), 'invalidRulePolicy');
        assert.throws(() => audit.serializeRequestAuditConfig(bad), /rules\[1\]\.(targets|on_error)/);
        assert.equal(audit.requestAuditEffective({ ...bad, enabled: true }), false);
    }
});

test('each rule axis alone can enable channels without creating public includes', () => {
    for (const targets of [{ user_ids: [2] }, { plan_ids: [3] }, { channel_ids: [4] }]) {
        const limited = config([rule({ targets })]);
        assert.equal(audit.requestAuditSaveIssue(limited), null);
        assert.equal(audit.requestAuditEffective(limited), true);
        const saved = wire(limited);
        assert.equal(saved.scope, 'channels');
        for (const key of ['plan_ids', 'channel_ids', 'plan_channels']) assert.deepEqual(saved[key], []);
        assert.deepEqual(saved.rules[0].targets, targets);
        assert.equal(audit.requestAuditSaveIssue({ ...limited, scope: 'off' }), 'scopeOff');
        assert.equal(audit.requestAuditEffective({ ...limited, scope: 'off' }), false);
        assert.equal(audit.requestAuditEffective({ ...limited, enabled: false }), false);
        const disabled = { ...limited, rules: [rule({ targets, enabled: false })] };
        assert.equal(audit.requestAuditSaveIssue(disabled), 'scopeEmpty');
        assert.equal(audit.requestAuditEffective(disabled), false);
    }
});

test('OR of reachable axes; exclusions beat the corresponding axis but not independent candidates', () => {
    const targeted = { plan_ids: [3], channel_ids: [7] };
    const limited = config([rule({ targets: targeted })], { exclude_plan_ids: [3] });
    assert.equal(audit.requestAuditEffective(limited), true);
    const excluded = { ...limited, exclude_channel_ids: [7] };
    assert.equal(audit.requestAuditEffective(excluded), false);
    assert.equal(audit.requestAuditEffective({ ...excluded, scope: 'global' }), false, 'global is no override for a targeted rule');
    assert.equal(audit.requestAuditEffective({ ...excluded, rules: [rule({ targets: { ...targeted, user_ids: [5] } })] }), true);
    const pair = { plan_id: 3, channel_id: 7 };
    assert.equal(audit.requestAuditEffective(config([rule()], { plan_channels: [pair], exclude_plan_channels: [pair] })), false);
    assert.equal(audit.requestAuditEffective(config([rule({ targets: { plan_ids: [3] } })], { exclude_plan_channels: [pair] })), true);
});

test('outside public scope a matching enabled target authorizes OpenAI, never legacy literals', () => {
    const limited = config([rule({ targets: { user_ids: [2] } }), rule({ id: 'old', literals: ['fixture'] })], {
        decision: { mode: 'off' },
    });
    assert.equal(audit.requestAuditEffective(limited), false);
    assert.equal(audit.requestAuditSaveIssue(limited), 'noMethod');
    const withModeration = { ...limited, openai: { channel_id: 8, model: 'fixture' } };
    assert.equal(audit.requestAuditEffective(withModeration), true, 'reachable target authorizes the generic stage');
    assert.equal(audit.requestAuditSaveIssue(withModeration), null);
    for (const inactive of [rule({ enabled: false, targets: { user_ids: [2] } }), rule({ targets: { channel_ids: [7] } })]) {
        assert.equal(audit.requestAuditEffective({ ...withModeration, rules: [inactive, limited.rules[1]], exclude_channel_ids: [7] }), false);
    }
    assert.equal(audit.requestAuditEffective({ ...withModeration, scope: 'off' }), false);
    assert.equal(audit.requestAuditEffective({ ...withModeration, openai: { ...withModeration.openai, mode: 'off' } }), false);
    assert.equal(audit.requestAuditEffective({ ...limited, channel_ids: [8] }), true);
    assert.equal(audit.requestAuditEffective({ ...limited, rules: [rule({ targets: { user_ids: [2] }, instructions: '', literals: ['fixture'] })] }), true);
    assert.equal(audit.requestAuditEffective(config([rule()])), false);
    assert.equal(audit.requestAuditEffective(config([rule()], { scope: 'global' })), true);
});

function pageHarness(raw) {
    const slots = [], saves = [], errors = [];
    let cursor = 0;
    const react = {
        useEffect: noop, useLayoutEffect: noop, useMemo: (fn) => fn(),
        useState(initial) {
            const index = cursor++;
            if (!(index in slots)) slots[index] = typeof initial === 'function' ? initial() : initial;
            return [slots[index], (update) => { slots[index] = typeof update === 'function' ? update(slots[index]) : update; }];
        },
        useRef(initial) { return react.useState(() => ({ current: initial }))[0]; },
    };
    const { useRiskAuditPage } = load('src/components/modules/risk-audit/use-risk-audit-page.tsx', {
        react, 'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/request-audit': {
            ...audit, useRequestAuditSetting: () => ({ raw, ...audit.parseRequestAuditConfig(raw) }),
            useRequestAuditRecords: () => ({}), useRequestAuditCost: () => ({}), useReleaseRequestAuditPolicyBlock: () => ({}),
        },
        '@/api/endpoints/setting': { useSetSetting: () => ({ mutate: (payload, callbacks) => saves.push({ payload, callbacks }) }) },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [] }) }, '@/api/endpoints/channel': { useChannelList: () => ({ data: [] }) },
        '@/api/endpoints/model': { useModelTest: () => ({}) }, '@/lib/channel-test': {},
        '@/components/common/Toast': { toast: { success: noop, warning: noop, error: (message) => errors.push(message) } },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: () => [] },
    });
    return { saves, errors, render: () => { cursor = 0; return useRiskAuditPage(); } };
}

test('real hook: older editor omits policy and an in-flight preset import still preserves it; explicit deletion works', () => {
    const original = rule({ id: 'custom', targets: { user_ids: [2] }, on_error: 'block' });
    const h = pageHarness(JSON.stringify(config([original], { enabled: false })));
    h.render().setEditing({ mode: 'edit', rule: original });
    const page = h.render();
    const edit = rule({ id: 'custom', name: 'changed' });
    page.upsertRule(edit);
    assert.equal(h.saves.length, 1);
    assert.ok(page.applyPresetPack('gateway_essential') > 0);
    assert.equal(h.saves.length, 1, 'second mutation is queued');
    h.saves[0].callbacks.onSuccess();
    assert.equal(h.saves.length, 2);
    for (const { payload } of h.saves) {
        const data = JSON.parse(payload.value);
        assert.equal(data.scope, 'channels');
        assert.deepEqual(data.rules[0].targets, original.targets);
        assert.equal(data.rules[0].on_error, 'block');
        assert.equal(data.rules[0].name, 'changed');
    }
    const merged = JSON.parse(h.saves[1].payload.value);
    assert.ok(merged.rules.length > 1);
    h.saves[1].callbacks.onSuccess();
    h.render().setEditing({ mode: 'edit', rule: merged.rules[0] });
    h.render().upsertRule({ ...edit, targets: undefined, on_error: undefined });
    const cleared = JSON.parse(h.saves[2].payload.value).rules[0];
    assert.ok(!('targets' in cleared) && !('on_error' in cleared));
});

test('real hook: invalid import cannot replace stored config; invalid draft never sends or wedges queue', () => {
    const bad = config([rule({ targets: {} })], { enabled: false });
    const valid = config([rule({ targets: { user_ids: [2] } })]);
    const broken = pageHarness(JSON.stringify(bad));
    const blocked = broken.render();
    assert.ok(blocked.error);
    assert.equal(blocked.saveConfig(valid), false);
    blocked.saveConfigRaw(valid);
    assert.equal(broken.saves.length, 0);
    const h = pageHarness(JSON.stringify(valid));
    const page = h.render();
    assert.equal(page.saveScope(bad), false);
    page.saveConfigRaw(bad);
    assert.equal(h.saves.length, 0);
    assert.deepEqual(h.render().draft.rules[0].targets, { user_ids: [2] });
    assert.deepEqual(h.errors, ['saveFailed', 'saveFailed']);
    assert.equal(page.saveConfig(valid), true);
    assert.equal(h.saves.length, 1);
});
