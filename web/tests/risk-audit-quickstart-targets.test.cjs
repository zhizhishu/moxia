'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const noop = () => {};
const audit = load('src/api/endpoints/request-audit.ts', {
    react: {}, '@tanstack/react-query': {}, '../client': {}, './setting': {},
});
const { buildQuickStartConfig } = load('src/components/modules/risk-audit/rule-presets.ts');
const rule = (over = {}) => ({ ...audit.blankRequestAuditRule(), instructions: 'fixture', ...over });
const config = (rules, over = {}) => ({ ...audit.blankRequestAuditConfig(), enabled: false, scope: 'channels', rules, ...over });
const channel = (id, type) => ({ id, type, name: 'Fixture', enabled: true, selected_models: ['fixture-model'] });
const decisions = channel(8, 8), moderation = channel(9, 9);
const checkLimited = (plan, rules) => {
    assert.equal(plan.nextConfig.scope, 'channels');
    assert.deepEqual(plan.nextConfig.rules, rules);
    assert.equal(plan.packId, null, 'no automatic unscoped pack in target-only scope');
    assert.equal(plan.addedRuleCount, 0);
};

test('quickstart preserves target-only channels; off re-enables only target scope, never global', () => {
    for (const scope of ['off', 'channels']) {
        const rules = [rule({ targets: { user_ids: [7], plan_ids: [3], channel_ids: [4] }, on_error: 'block' })];
        const start = config(rules, { scope });
        const plan = buildQuickStartConfig(start, [decisions, moderation]);
        checkLimited(plan, rules);
        assert.equal(plan.scopeChanged, scope === 'off');
        assert.equal(plan.canEnable, true);
        assert.equal(audit.requestAuditEffective(plan.nextConfig), true);
        assert.equal(audit.requestAuditSaveIssue(plan.nextConfig), null);
        const saved = JSON.parse(audit.serializeRequestAuditConfig(plan.nextConfig));
        assert.deepEqual(saved.rules[0].targets, rules[0].targets);
        assert.equal(saved.rules[0].on_error, 'block');
        for (const field of ['plan_ids', 'channel_ids', 'plan_channels']) assert.deepEqual(saved[field], []);
        assert.equal(start.scope, scope, 'does not mutate original draft');
    }
});

test('target-only local and OpenAI routes can enable without assigning a public pack', () => {
    const localRules = [rule({ instructions: '', literals: ['sample'], targets: { channel_ids: [8] } })];
    const localPlan = buildQuickStartConfig(config(localRules), []);
    checkLimited(localPlan, localRules);
    assert.equal(localPlan.canEnable, true);
    assert.equal(audit.requestAuditEffective(localPlan.nextConfig), true);
    const rules = [rule({ targets: { plan_ids: [3] } })];
    const moderated = buildQuickStartConfig(config(rules, { decision: { mode: 'off' } }), [moderation]);
    checkLimited(moderated, rules);
    assert.equal(moderated.canEnable, true, 'target authorizes OpenAI prerequisite outside public scope');
    assert.equal(moderated.openaiChannel.id, 9);
    assert.equal(audit.requestAuditEffective(moderated.nextConfig), true);
    const disabled = buildQuickStartConfig(config(rules, { decision: { mode: 'off' }, openai: { mode: 'off', channel_id: 9, model: 'fixture-model' } }), [moderation]);
    assert.equal(disabled.canEnable, false);
});

test('unreachable target rules cannot borrow public rules or OpenAI to enable', () => {
    for (const targeted of [
        rule({ targets: { user_ids: [1] }, enabled: false }),
        rule({ targets: { channel_ids: [4] } }),
        rule({ targets: { plan_ids: [3], channel_ids: [4] } }),
    ]) {
        const rules = [targeted, rule({ id: 'old', literals: ['sample'] })];
        const start = config(rules, { exclude_plan_ids: [3], exclude_channel_ids: [4] });
        const plan = buildQuickStartConfig(start, [decisions, moderation]);
        checkLimited(plan, rules);
        assert.equal(plan.canEnable, false);
        assert.equal(plan.nextConfig.enabled, false);
        assert.equal(audit.requestAuditEffective({ ...plan.nextConfig, enabled: true }), false);
    }
});

test('invalid or empty target draft never becomes a legacy public rule', () => {
    for (const targets of [{}, null, { channel_ids: [] }, { user_ids: [7], extra: [9] }, { user_ids: [0] }]) {
        const rules = [rule({ targets }), rule({ id: 'old', literals: ['sample'] })];
        for (const scope of ['channels', 'off']) {
            const plan = buildQuickStartConfig(config(rules, { scope }), [decisions, moderation]);
            checkLimited(plan, rules);
            assert.equal(plan.canEnable, false);
            assert.equal(plan.nextConfig.enabled, false);
            assert.equal(audit.requestAuditSaveIssue(plan.nextConfig), 'invalidRulePolicy');
        }
    }
});

test('mixed public include/exclude does not cancel a still reachable independent rule target', () => {
    const rules = [rule({ targets: { user_ids: [7] } })];
    const plan = buildQuickStartConfig(config(rules, { channel_ids: [4], exclude_channel_ids: [4] }), [moderation]);
    checkLimited(plan, rules);
    assert.equal(plan.canEnable, true);
    assert.equal(audit.requestAuditEffective(plan.nextConfig), true);
    assert.deepEqual(plan.nextConfig.channel_ids, [4]);
    assert.deepEqual(plan.nextConfig.exclude_channel_ids, [4]);
});

function render(draft, channels, extra = {}) {
    const saves = [];
    const jsx = (type, props) => ({ type, props });
    const { RiskQuickStart } = load('src/components/modules/risk-audit/risk-quickstart.tsx', {
        react: { useEffect: noop, useState: (initial) => [initial, noop] },
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useLocale: () => 'en' },
        '@/api/endpoints/request-audit': audit,
        '@/components/modules/user/components/ui-bits': { btnPrimary: 'btn' },
        '@/lib/utils': { cn: (...items) => items.join(' ') },
    });
    const tree = RiskQuickStart({ state: {
        draft, config: draft, channels, t: (key) => key, setSetting: { isPending: false }, saveConfig: (next) => saves.push(next), ...extra,
    } });
    function nodes(node) {
        if (Array.isArray(node)) return node.flatMap(nodes);
        if (!node || typeof node !== 'object') return [];
        return [node, ...nodes(node.props?.children)];
    }
    return { tree, saves, action: nodes(tree).find((node) => node.type === 'button' && 'disabled' in node.props) };
}

test('real QuickStart button refuses invalid targets even if invoked, and saves exact limited scope after correction', () => {
    const invalid = config([rule({ targets: {} })], { scope: 'off' });
    const blocked = render(invalid, [decisions, moderation]);
    assert.equal(blocked.action.props.disabled, true);
    blocked.action.props.onClick();
    assert.deepEqual(blocked.saves, []);
    assert.equal(render(config([]), [decisions], { error: 'invalid targets' }).tree, null);

    const good = config([rule({ targets: { user_ids: [11] }, on_error: 'block' })], { scope: 'off' });
    const ready = render(good, [decisions, moderation]);
    assert.equal(ready.action.props.disabled, false);
    ready.action.props.onClick();
    assert.equal(ready.saves.length, 1);
    assert.equal(ready.saves[0].scope, 'channels');
    assert.deepEqual(ready.saves[0].rules, good.rules);
    assert.equal(audit.requestAuditSaveIssue(ready.saves[0]), null);
});
