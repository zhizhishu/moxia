'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const dir = 'src/components/modules/risk-audit/';
const { compareThresholds, currentRuleHits } = load(dir + 'audit-review-trial.ts');
const ui = {
    '@/components/modules/user/components/ui-bits': { btn: 'btn' },
    '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
    '@/components/ui/input': { Input: 'Input' },
};
function nodes(value) {
    if (Array.isArray(value)) return value.flatMap(nodes);
    return value?.props ? [value, ...nodes(value.props.children)] : [];
}

test('同一对样例按 >= 命中：原阈值错拦，候选阈值漏拦，边界分数 0、1 有效', () => {
    assert.deepEqual(compareThresholds({ allow: '0.7', block: '.8', original: '0.7', candidate: '0.9' }), {
        original: { threshold: 0.7, falsePositive: 1, falseNegative: 0 },
        candidate: { threshold: 0.9, falsePositive: 0, falseNegative: 1 },
    });
    const clean = compareThresholds({ allow: '0', block: '1', original: '1', candidate: '0.1' });
    for (const row of Object.values(clean)) assert.equal(row.falsePositive + row.falseNegative, 0);
    const inverted = compareThresholds({ allow: '1', block: '0', original: '1', candidate: '0.1' });
    for (const row of Object.values(inverted)) assert.equal(row.falsePositive + row.falseNegative, 2);
});

test('不把空白、非十进制、越界值或无效阈值当作有效试算', () => {
    const valid = { allow: '0', block: '0.9', original: '0.8', candidate: '0.85' };
    for (const key of Object.keys(valid)) {
        for (const value of ['', '  ', '-1', '1.01', 'NaN', 'Infinity', '0x1', '0.4x']) {
            assert.equal(compareThresholds({ ...valid, [key]: value }), null);
        }
    }
    for (const key of ['original', 'candidate']) assert.equal(compareThresholds({ ...valid, [key]: '0' }), null);
});

test('按记录命中顺序精确匹配当前请求规则，旧 ID 不回退到首条，其他引擎不串规则', () => {
    const rules = [{ id: 'a', instructions: 'First' }, { id: 'ab', instructions: 'Second', enabled: true, action: 'block', threshold: 0.8 }];
    const record = { rules_hit: ' ab, deleted, ab, , a ', max_score: 1 };
    for (const method of ['local', 'decisions', '']) {
        assert.deepEqual(currentRuleHits({ ...record, method }, rules), [
            { id: 'ab', rule: rules[1] }, { id: 'deleted', rule: undefined }, { id: 'a', rule: rules[0] },
        ]);
    }
    for (const method of ['openai', 'reply_local', 'other']) assert.deepEqual(currentRuleHits({ ...record, method }, rules), []);
    assert.deepEqual(currentRuleHits({ ...record, policy_event: 'admin_release' }, rules), []);
    const { ReviewRules, ThresholdTrial } = load(dir + 'audit-review-rules.tsx', ui);
    const edits = [];
    const renderHits = (method, overrides = {}) => nodes(ReviewRules({ record: { ...record, method }, rules: overrides.action || overrides.enabled === false ? [rules[0], { ...rules[1], ...overrides }] : rules, locale: 'zh-Hans', disabled: false, onEdit: (rule) => edits.push(rule) }));
    for (const inactive of [renderHits('decisions', { enabled: false }), renderHits('decisions', { action: 'warn' }), renderHits('local'), renderHits('')]) {
        assert.ok(!inactive.some((node) => node.type === ThresholdTrial));
    }
    const view = renderHits('decisions');
    assert.deepEqual(edits, []);
    assert.equal(view.filter((node) => node.type === 'button').length, 2);
    assert.equal(view.find((node) => node.type === ThresholdTrial).props.threshold, 0.8);
    view.find((node) => node.props['aria-label'] === '编辑此规则 ab').props.onClick();
    assert.deepEqual(edits, [rules[1]]);
});

test('复核开关仅广播数字 ID 和 null，私有反馈按记录读写，可清除，备注限制 240 个字符', async (t) => {
    const events = [];
    const calls = [];
    const oldWindow = globalThis.window;
    const oldEvent = globalThis.CustomEvent;
    t.after(() => {
        if (oldWindow === undefined) delete globalThis.window;
        else globalThis.window = oldWindow;
        if (oldEvent === undefined) delete globalThis.CustomEvent;
        else globalThis.CustomEvent = oldEvent;
    });
    globalThis.window = { dispatchEvent: ({ type, detail }) => events.push([type, detail]) };
    globalThis.CustomEvent = class { constructor(type, { detail }) { this.type = type; this.detail = detail; } };
    const slots = [];
    let cursor = 0;
    const react = {
        useState(initial) {
            const i = cursor++;
            if (!(i in slots)) slots[i] = initial;
            return [slots[i], (next) => { slots[i] = typeof next === 'function' ? next(slots[i]) : next; }];
        },
        useEffect(run, deps) {
            const i = cursor++;
            if (!slots[i] || deps.some((value, k) => value !== slots[i].deps[k])) {
                slots[i]?.cleanup?.();
                slots[i] = { deps, cleanup: run() };
            }
        },
    };
    const apiClient = {
        async get(path) {
            calls.push(['GET', path]);
            return { record_id: 17, label: '', note: '' };
        },
        async post(path, body) {
            calls.push(['POST', path, body]);
            return { ...body };
        },
    };
    const { AuditReview } = load(dir + 'audit-review.tsx', { ...ui, react, '@/api/client': { apiClient } });
    const render = () => {
        cursor = 0;
        const view = AuditReview({ recordId: 17, verdict: '放行', locale: 'zh-Hans', onClose() {} });
        const form = nodes(view).find((n) => typeof n.type === 'function');
        return nodes(form.type(form.props));
    };
    const button = (label) => render().find((n) => n.type === 'button' && n.props.children === label);
    const field = () => render().find((n) => n.type === 'textarea');
    assert.deepEqual(calls, []);
    render();
    await Promise.resolve();
    const endpoint = '/api/v1/request-audit/reviews';
    assert.deepEqual(calls, [['GET', endpoint + '/17']]);
    assert.equal(button('保存反馈').props.disabled, true);
    button('漏拦').props.onClick();
    const note = '𠮷'.repeat(240);
    field().props.onChange({ target: { value: note + '多' } });
    assert.equal(field().props.value, note);
    button('保存反馈').props.onClick();
    await Promise.resolve();
    assert.equal(button('漏拦').props['aria-pressed'], true);
    button('清除反馈').props.onClick();
    await Promise.resolve();
    assert.equal(field().props.value, '');
    assert.deepEqual(calls.slice(1), [
        ['POST', endpoint, { record_id: 17, label: 'false_negative', note }],
        ['POST', endpoint, { record_id: 17, label: '', note: '' }],
    ]);
    for (const slot of slots) slot?.cleanup?.();
    assert.deepEqual(events, [['moxia:audit-selection', 17], ['moxia:audit-selection', null]]);
});
