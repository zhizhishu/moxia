'use strict';

const test = require('node:test');
const path = require('node:path');
const read = (file) => require('node:fs').readFileSync(path.join(__dirname, '..', file), 'utf8');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const dir = 'src/components/modules/risk-audit/';
const noop = () => {};
const empty = () => ({});
const audit = load('src/api/endpoints/request-audit.ts', {
    react: { useMemo: (fn) => fn() },
    '@tanstack/react-query': { useQuery: (options) => options, useMutation: empty, useQueryClient: empty },
    '../client': { apiClient: { get: (url) => url } },
    './setting': { useSettingList: empty },
});

test('changing either filter resets pagination, preserves the other filter and refetches under its own key', () => {
    const slots = [];
    let cursor = 0;
    const { useRiskAuditPage } = load(dir + 'use-risk-audit-page.tsx', {
        react: {
            useState(initial) {
                const index = cursor++;
                if (!(index in slots)) slots[index] = typeof initial === 'function' ? initial() : initial;
                return [slots[index], (value) => { slots[index] = value; }];
            },
            useMemo: (fn) => fn(), useRef: (current) => ({ current }), useEffect: noop, useLayoutEffect: noop,
        },
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/request-audit': audit,
        '@/api/endpoints/apikey': { useAPIKeyList: empty },
        '@/api/endpoints/channel': { useChannelList: empty },
        '@/api/endpoints/model': { useModelTest: empty },
        '@/api/endpoints/setting': { useSetSetting: empty },
        '@/components/common/Toast': {}, '@/lib/channel-test': {}, '@/components/modules/channel/channel-utils': {},
    });
    const render = () => { cursor = 0; return useRiskAuditPage(); };
    const all = render();
    const base = '/api/v1/request-audit/records?page=1&page_size=20';
    assert.equal(all.recordsQuery.queryFn(), base);
    all.setRecordsPage(3);
    render().setRecordMethodFilter('reply_local');
    const replies = render();
    assert.equal(replies.recordsQuery.queryFn(), base + '&method=reply_local');
    assert.notDeepEqual(replies.recordsQuery.queryKey, all.recordsQuery.queryKey);
    replies.setRecordsPage(2);
    render().setRecordVerdictFilter('abnormal');
    const both = render();
    assert.equal(both.recordsQuery.queryFn(), base + '&method=reply_local&verdict=abnormal');
    assert.notDeepEqual(both.recordsQuery.queryKey, replies.recordsQuery.queryKey);
    both.setRecordMethodFilter('');
    assert.equal(render().recordsQuery.queryFn(), base + '&verdict=abnormal');
    both.setRecordLogID(121);
    assert.equal(render().recordsQuery.queryFn(), base + '&relay_log_id=121&verdict=abnormal');
});

test('three segments keep scope and feedback in review, then reply and records', () => {
    let tab;
    const calls = [];
    const show = (name) => () => { calls.push(name); return null; };
    const { RiskTabs, SharedAuditSettings } = load(dir + 'risk-tabs.tsx', {
        react: { useState: (initial) => [tab ?? initial, (next) => { tab = next; }] },
        '@/api/endpoints/request-audit': audit,
        '@/components/modules/user/components/ui-bits': { Seg: 'Seg' },
        './risk-fields': { Disclosure: 'Disclosure' },
        './risk-scope': { RiskScope: 'RiskScope' },
        './block-response-card': { BlockResponseCard: 'BlockResponseCard', blockResponseSummary: () => '友好拒绝' },
        './risk-quickstart': { RiskQuickStart: 'RiskQuickStart' },
        './review-stage-card': { ReviewStageCard: 'ReviewStageCard' },
        './risk-methods': { renderOpenAIMethodCard: show('openai') },
        './risk-rules': { renderRiskRules: show('rules') },
        './reply-guard-card': { ReplyGuardCard: 'ReplyGuardCard' },
        './risk-cost': { renderRiskCost: (_, options) => { calls.push(options.defaultOpen); return null; } },
        './risk-records': { renderRiskRecords: show('records') },
    });
    const state = { locale: 'zh-Hans', draft: { enabled: true, scope: 'global', rules: [], openai: { channel_id: 1, model: 'mod' } }, setSetting: {} };
    const shared = SharedAuditSettings({ state });
    assert.equal(shared.props.defaultOpen, false);
    assert.equal(shared.props.summary.props.title, '全站 · 友好拒绝');
    assert.deepEqual(shared.props.children.props.children.map((child) => child.type), ['RiskScope', 'BlockResponseCard']);
    const render = () => RiskTabs({ state }).props.children;
    const [seg] = render();
    assert.equal(seg.props.glide, true);
    assert.deepEqual(seg.props.options.map((x) => x.label), ['审查与复判', '边生成边拦截', '记录与费用']);
    for (const option of seg.props.options.slice(1)) {
        seg.props.onChange(option.value);
        const [, panel] = render();
        assert.equal(panel.props['aria-label'], option.label);
        const guard = panel.props.children.find((child) => child?.props?.children?.type === 'ReplyGuardCard');
        assert.equal(guard.props.hidden, option.value !== 'reply');
    }
    assert.deepEqual(calls, ['openai', 'rules', true, 'records']);
});
test('阶段开关、灰区、始终复判和旧配置默认值往返一致', () => {
    assert.equal(audit.parseRequestAuditConfig('').config.decision.trigger, 'escalate');
    assert.equal(audit.parseRequestAuditConfig('{}').config.decision.trigger, 'always');
    const data = {
        local: { mode: 'off' }, decision: { mode: 'observe', trigger: 'escalate' },
        openai: { mode: 'block', gray: { low: 0, high: 1 }, channel_id: 4, model: 'mod' },
        rules: [{ id: 'r', instructions: 'Review', always_review: true }],
    };
    const { config } = audit.parseRequestAuditConfig(JSON.stringify(data));
    const saved = JSON.parse(audit.serializeRequestAuditConfig(config, true));
    for (const key of ['local', 'decision', 'openai']) assert.deepEqual(saved[key], data[key]);
    assert.equal(saved.rules[0].always_review, true);
    assert.ok(!('model' in saved || 'channel_id' in saved));
    const { validGray, ReviewStageCard } = load(dir + 'review-stage-card.tsx', {
        '@/components/modules/user/components/ui-bits': { Seg: 'Seg' },
        './risk-fields': { Card: 'Card', CardBody: 'CardBody', Field: 'Field' },
    });
    assert.ok(validGray(0, 1));
    for (const pair of [[0, 0], [0.6, 0.4], [-0.1, 1], [0, 1.1]]) assert.equal(validGray(...pair), false);
    const view = () => JSON.stringify(ReviewStageCard({ state: { draft: config, t: (key) => key } }));
    assert.doesNotMatch(view(), /stage\.warning/);
    config.rules[0].always_review = false;
    assert.match(view(), /stage\.warning/);
    const rules = read(dir + 'risk-rules.tsx');
    assert.match(rules, /rules\.hits7d/);
    assert.match(rules, /always_review: event\.target\.checked/);
    for (const lang of ['zh_hans', 'zh_hant', 'en']) {
        assert.equal(JSON.parse(read('public/locale/' + lang + '.json')).riskAudit.keys, undefined);
    }
});

test('渠道旧版关闭保护显示直连；换类型清模型，立即试探先重置再探测', () => {
    const channel = 'src/components/modules/channel/';
    const { channelProtectionFields } = load(channel + 'channel-utils.ts', {
        '@/api/endpoints/channel': { ChannelType: {} }, '@/lib/model-aliases': {},
    });
    assert.equal(channelProtectionFields({ disable_circuit_breaker: true }).circuit_mode, 'direct');
    assert.equal(channelProtectionFields({ disable_circuit_breaker: true, circuit_mode: 'gentle' }).circuit_mode, 'gentle');
    assert.match(read(channel + 'form/BasicSections.tsx'), /type, selected_models: \[\]/);
    assert.match(read(channel + 'Card.tsx'), /await resetCircuit\.mutateAsync\([^;]+;\s*await manualProbe\.mutateAsync\(/);
});
