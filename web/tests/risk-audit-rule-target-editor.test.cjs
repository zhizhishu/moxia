'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const root = 'src/components/modules/risk-audit/';
const { ruleWithScope, setTargetID } = load(root + 'rule-target-draft.ts');
const { ruleTargetText } = load(root + 'rule-target-text.ts');
const rule = { id: 'test-rule', name: 'Fixture', instructions: 'Synthetic review', action: 'block', enabled: true, threshold: 0.79, literals: ['fixture'] };
const channels = { OpenAIChat: 0, OpenAIResponse: 1, Anthropic: 2, Gemini: 3, OpenAIEmbedding: 5, CustomOpenAIChat: 6 };
const noop = () => {};

function walk(node, visit) {
    if (Array.isArray(node)) { node.forEach((child) => walk(child, visit)); return; }
    if (!node || typeof node !== 'object') return;
    if (typeof node.type === 'function') { walk(node.type(node.props), visit); return; }
    visit(node);
    walk(node.props?.children, visit);
}

function dialog(initial, locale = 'en') {
    const calls = [], slots = [];
    let cursor = 0;
    const react = { useState: (init) => {
        const i = cursor++;
        if (!(i in slots)) slots[i] = typeof init === 'function' ? init() : init;
        return [slots[i], (next) => { slots[i] = typeof next === 'function' ? next(slots[i]) : next; }];
    } };
    // Only synthetic lookup rows. No HTTP client, credentials, real accounts or external model calls.
    const { RuleDialog } = load(root + 'rule-dialog.tsx', {
        react, 'lucide-react': new Proxy({}, { get: (_, key) => String(key) }),
        'next-intl': { useLocale: () => locale, useTranslations: () => (key) => key },
        '@/api/endpoints/request-audit': { DEFAULT_REQUEST_AUDIT_THRESHOLD: 0.8, requestAuditRuleProblem: () => null },
        '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: [{ id: 32, display_name: 'Plan fixture' }] }) },
        '@/api/endpoints/user': { useUserList: () => ({ data: [{ id: 32, username: 'User fixture' }] }) },
        '@/api/endpoints/channel': { ChannelType: channels, useChannelList: () => ({ data: [
            { raw: { id: 32, name: 'Business fixture', type: 0 } }, { raw: { id: 33, name: 'Audit fixture', type: 8 } },
        ] }) },
        '@/components/ui/searchable-select': { SearchableSelect: 'Picker' },
        '@/components/ui/dialog': { Dialog: 'Dialog', DialogContent: 'DialogContent', DialogTitle: 'DialogTitle' },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/components/modules/user/components/ui-bits': { HelpTip: 'HelpTip', Seg: 'Seg', chip: 'chip' },
        '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
        '../../ui/slide-confirm': { SlideConfirm: 'SlideConfirm' },
        './risk-fields': { Disclosure: 'Disclosure' },
    });
    const props = { mode: 'edit', rule: initial, others: [], saving: false, onClose: noop, onDelete: noop, onSave: (next) => calls.push(next) };
    const nodes = () => {
        cursor = 0;
        const result = [];
        walk(RuleDialog(props), (node) => result.push(node));
        return result;
    };
    const find = (pred) => {
        const node = nodes().find(pred);
        assert.ok(node, 'required control must be reachable');
        return node.props;
    };
    return {
        calls, nodes,
        save: () => find((n) => n.type === 'button' && Object.hasOwn(n.props, 'aria-busy')),
        mode: (next) => find((n) => n.type === 'Seg' && n.props.options.some((o) => o.value === 'targeted')).onChange(next),
        policy: (next) => find((n) => n.type === 'Seg' && n.props.options.some((o) => o.value === 'default')).onChange(next),
        pick: (label) => find((n) => n.type === 'Picker' && n.props.ariaLabel === label),
        remove: (label) => find((n) => n.type === 'button' && n.props['aria-label'] === label).onClick(),
    };
}

test('unchanged public rule omits new keys; explicit policy on a legacy public rule survives unrelated edits', () => {
    for (const initial of [rule, { ...rule, on_error: 'block' }]) {
        const ui = dialog(initial);
        assert.ok(!ui.nodes().some((node) => node.type === 'Picker'));
        ui.save().onClick();
        assert.deepEqual(ui.calls, [initial]);
    }
});

test('same positive ID in three independent dimensions remains a union, empty selection cannot be committed', () => {
    const ui = dialog(rule);
    ui.mode('targeted');
    assert.equal(ui.save().disabled, true);
    ui.save().onClick();
    assert.equal(ui.calls.length, 0);
    assert.ok(ui.nodes().some((n) => n.props?.role === 'alert'));
    for (const [label, name] of [['User', 'User fixture'], ['Plan', 'Plan fixture'], ['Business channel', 'Business fixture']]) {
        const picker = ui.pick(label);
        assert.deepEqual(picker.options, [{ value: '32', label: name + ' · #32' }]);
        picker.onValueChange('32');
    }
    ui.policy('block');
    ui.mode('shared');
    ui.mode('targeted');
    ui.save().onClick();
    assert.deepEqual(ui.calls, [{ ...rule, targets: { user_ids: [32], plan_ids: [32], channel_ids: [32] }, always_review: true, on_error: 'block' }]);
    ui.remove('Remove · Plan · Plan fixture · #32');
    ui.remove('Remove · User · User fixture · #32');
    ui.policy('allow');
    ui.save().onClick();
    assert.deepEqual(ui.calls.at(-1), { ...rule, targets: { channel_ids: [32] }, always_review: true, on_error: 'allow' });
    ui.remove('Remove · Business channel · Business fixture · #32');
    assert.equal(ui.save().disabled, true);
    ui.save().onClick();
    assert.equal(ui.calls.length, 2);
});

test('explicit mode switch to public drops targets only; stale IDs survive nominal lookup and unrelated edits', () => {
    const initial = { ...rule, targets: { plan_ids: [99] }, always_review: true, on_error: 'block' };
    const ui = dialog(initial);
    assert.ok(ui.nodes().some((n) => n.props?.['aria-label'] === 'Remove · Plan · #99'));
    ui.save().onClick();
    assert.deepEqual(ui.calls[0], initial);
    ui.mode('shared');
    ui.save().onClick();
    // An own undefined clears the previous queued value. The public wire omits it.
    assert.deepEqual(ui.calls[1], { ...rule, always_review: true, on_error: 'block', targets: undefined });
    assert.ok(!Object.hasOwn(JSON.parse(JSON.stringify(ui.calls[1])), 'targets'));
    ui.mode('targeted');
    ui.policy('default');
    ui.save().onClick();
    assert.ok(Object.hasOwn(ui.calls[2], 'on_error'));
    assert.equal(ui.calls[2].on_error, undefined);
    assert.ok(!Object.hasOwn(JSON.parse(JSON.stringify(ui.calls[2])), 'on_error'));
    assert.deepEqual(ui.calls[2].targets, initial.targets);
});

test('typed ID checks reject unsafe numbers; cannot coerce invalid dimensions to public or add empty arrays', () => {
    for (const id of [0, -2, 2.5, NaN, Infinity, Number.MAX_SAFE_INTEGER + 1]) {
        assert.deepEqual(setTargetID({}, 'user_ids', id, true), {});
        assert.equal(ruleWithScope(rule, true, { user_ids: [id] }), null);
    }
    assert.equal(ruleWithScope(rule, true, { user_ids: [1], plan_ids: [] }), null);
    let ids = setTargetID({}, 'plan_ids', 7, true);
    ids = setTargetID(setTargetID(ids, 'plan_ids', 2, true), 'plan_ids', 7, true);
    assert.deepEqual(ids, { plan_ids: [2, 7] });
    assert.deepEqual(setTargetID(setTargetID(ids, 'plan_ids', 2, false), 'plan_ids', 7, false), {});
});

test('literal-only and warn modes cannot select error blocking; global boundaries are shown in every locale', () => {
    for (const partial of [{ instructions: ' ' }, { action: 'warn' }]) {
        const initial = { ...rule, ...partial, targets: { user_ids: [32] } };
        const ui = dialog(initial);
        assert.ok(!ui.nodes().some((n) => n.type === 'Seg' && n.props.options.some((o) => o.value === 'default')));
        ui.save().onClick();
        assert.deepEqual(ui.calls[0], partial.action === 'warn' ? { ...initial, always_review: true } : initial);
    }
    for (const [locale, word, target, order] of [
        ['zh-CN', '明确排除', '用户', '匹配任一所选目标的请求按已开启的云端审查顺序检查，其他请求不因此扩大审查范围。'],
        ['zh-TW', '明確排除', '使用者', '符合任一所選目標的請求按已啟用的雲端審查順序檢查，其他請求不因此擴大審查範圍。'],
        ['en-US', 'Explicit exclusions', 'User', 'Requests matching any selected target follow the enabled cloud review stages in order; other requests are not added to the audit scope.'],
    ]) {
        const ui = dialog({ ...rule, targets: { user_ids: [32] } }, locale);
        assert.ok(ui.pick(target));
        assert.ok(ui.nodes().some((n) => typeof n.props?.children === 'string' && n.props.children.includes(word)));
        assert.ok(ui.nodes().some((n) => n.props?.children === order));
        ui.mode('shared');
        assert.ok(!ui.nodes().some((n) => n.props?.children === order));
        assert.ok(ruleTargetText(locale).needTarget);
    }
});

test('desktop and mobile lock targeted review, show all three typed IDs and retain the public quick toggle', () => {
    const { renderRiskRules } = load(root + 'risk-rules.tsx', {
        'lucide-react': { Pencil: 'Pencil', Plus: 'Plus' }, '@/api/endpoints/request-audit': {},
        '@/components/ui/switch': { Switch: 'Switch' }, '@/components/modules/user/components/ui-bits': {},
        '@/lib/utils': { cn: (...v) => v.filter(Boolean).join(' ') },
        '../../ui/intent-actions': { IntentActions: 'IntentActions' }, './risk-fields': { Card: 'Card' },
        './risk-rule-controls': { RuleActionToggle: 'QuickAction', RulePresetStrip: 'Strip', RuleThresholdQuick: 'QuickThreshold' },
        './stage-controls': { StageModeSeg: 'Mode' },
    });
    const target = { ...rule, id: 'targeted', targets: { user_ids: [21], plan_ids: [21], channel_ids: [21] }, on_error: 'block' };
    const calls = [], nodes = [];
    walk(renderRiskRules({
        t: (key) => key, draft: { rules: [target, rule] }, setEditing: noop, toggleRule: noop, enabledRules: 2,
        locale: 'en', patchRule: (r, diff) => calls.push([r.id, diff]),
    }), (n) => nodes.push(n));
    const toggles = nodes.filter((n) => n.type === 'input' && n.props.type === 'checkbox');
    assert.equal(toggles.length, 4);
    assert.equal(toggles.filter((n) => n.props.disabled && n.props.checked).length, 2);
    for (const toggle of toggles) toggle.props.onChange({ target: { checked: true } });
    assert.deepEqual(calls, [[rule.id, { always_review: true }], [rule.id, { always_review: true }]]);
    const summary = 'Specific targets: User #21 · Plan #21 · Business channel #21 · If the decision fails: Block';
    assert.equal(nodes.filter((n) => n.props.title === summary).length, 2);
});
