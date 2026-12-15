'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const { hooks, helpers, noop } = require('./channel-test-harness.test.cjs');
const root = 'src/components/modules/risk-audit/';
const { buildChannelModelOptions } = load(root + 'model-options.ts');
const decision = '决策/gpt-6-luna';
const moderation = '安全/识别';
const mod = 'omni-moderation-latest';
const base = 'gpt-6-luna';
const cfg = { chosen: decision, probe: 'probe', aliasLabel: 'Alias', directLabel: 'Direct', excludeModeration: true };

test('别名和直连分组：探测置顶但不授权，Type 8 按实际发送值排除审查模型，Type 9 保留', () => {
    const mapping = { [decision]: base, [moderation]: mod, unselected: 'probe', chain: decision };
    const selected = [base, mod, 'probe-copy', base];
    const audit = buildChannelModelOptions(selected, mapping, cfg);
    assert.deepEqual(audit.options.map((opt) => opt.value), [decision, 'probe', base, 'probe-copy']);
    assert.equal(audit.options[0].group, 'Alias');
    assert.equal(audit.options[0].keywords, base);
    assert.equal(audit.options[1].group, 'Direct');
    assert.equal(audit.upstream, base);
    assert.equal(audit.stale, false);
    const secondary = buildChannelModelOptions(selected, mapping, { ...cfg, chosen: moderation, excludeModeration: false });
    assert.equal(secondary.upstream, mod);
    assert.deepEqual(secondary.options.map((opt) => opt.value), [decision, moderation, 'probe', base, mod, 'probe-copy']);
    const disguised = buildChannelModelOptions([base], { [mod]: base }, { ...cfg, chosen: mod });
    assert.equal(disguised.upstream, base);
});

test('同名映射优先、只解析一跳；失效时留禁选原值，旧拼法按折叠回显', () => {
    const build = (chosen, mapping) => buildChannelModelOptions(['A', 'B', 'C'], mapping, { ...cfg, chosen });
    const chain = build('A', { A: ' B ', B: 'C' });
    assert.equal(chain.upstream, 'B');
    assert.equal(chain.options.filter((o) => o.value === 'A').length, 1);
    const old = build('a', { A: 'B' });
    assert.equal(old.upstream, 'B');
    assert.ok(old.options.some((o) => o.value === 'a' && !o.disabled));
    for (const chosen of ['A', 'gone']) {
        const stale = build(chosen, { A: 'not-selected' });
        assert.equal(stale.stale, true);
        assert.equal(stale.upstream, undefined);
        assert.deepEqual(stale.options.filter((o) => o.value === chosen),
            [{ value: chosen, label: chosen, disabled: true, muted: true }]);
    }
});

function harness() {
    const h = hooks();
    const calls = [], saves = [], notices = [];
    let position = 0;
    const channels = [
        { id: 2, name: 'chat', type: 0, enabled: true, selected_models: [base] },
        { id: 93, name: 'decision', type: 8, enabled: true, selected_models: [base, 'second'],
            model_mapping: { [decision]: base }, model_mapping_alias_only: [decision] },
        { id: 94, name: 'moderation', type: 9, enabled: true, selected_models: [mod, 'other'],
            model_mapping: { [moderation]: mod } },
    ];
    const audit = load('src/api/endpoints/request-audit.ts', {
        react: h.react, '@tanstack/react-query': {}, '../client': {}, './setting': {},
    });
    const raw = JSON.stringify({ enabled: true, scope: 'global', openai: { channel_id: 94, model: moderation } });
    const baseRaw = JSON.stringify({ channel_id: 93, model: decision, timeout_seconds: 6 });
    const config = { ...audit.parseRequestAuditConfig(raw).config, channel_id: 93, model: decision };
    const { useRiskAuditPage } = load(root + 'use-risk-audit-page.tsx', {
        react: h.react, 'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/request-audit': {
            ...audit,
            useRequestAuditSetting: () => ({ raw, baseRaw, config, error: null, isLoading: false }),
            useRequestAuditRecords: () => ({}), useRequestAuditCost: () => ({}), useReleaseRequestAuditPolicyBlock: () => ({}),
        },
        '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [] }) },
        '@/api/endpoints/channel': { useChannelList: () => ({ data: channels.map((raw) => ({ raw })) }) },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (channel) => channel.selected_models },
        '@/api/endpoints/model': { useModelTest: () => {
            const index = position++ % 2;
            return { isPending: false, mutate: (body, callbacks) => calls.push({ index, body, callbacks }) };
        } },
        '@/api/endpoints/setting': { useSetSetting: () => ({
            isPending: false, mutateAsync: async (payload) => saves.push(payload),
            mutate(payload, callbacks) { saves.push(payload); callbacks.onSuccess(); },
        }) },
        '@/components/common/Toast': { toast: { success: (key) => notices.push(key), error: (key) => notices.push(key), warning: noop } },
        '@/lib/channel-test': helpers,
    });
    return { render: () => h.render(() => useRiskAuditPage()), channels, calls, saves, notices };
}

test('公共配置与审查配置分别保存原别名，连通测试也把原值送给各自的端点', async () => {
    const h = harness();
    let page = h.render();
    assert.deepEqual(page.decisionChannelOptions.map((o) => o.value), ['93', '2', '94']);
    assert.deepEqual(page.openaiChannelOptions.map((o) => o.value), ['94', '2', '93']);
    assert.ok(page.decisionChannelOptions[0].keywords.includes(decision));
    assert.ok(page.channelModels.includes(base));
    assert.equal(page.decisionSelection.upstream, base);
    assert.equal(page.openaiSelection.upstream, mod);
    page.pickChannel('93');
    h.render().setBaseDraft({ channel_id: 93, model: decision, timeout_seconds: 6 });
    await h.render().saveBase();
    h.render().pickOpenAIChannel('94');
    assert.equal(h.saves.length, 1);
    h.render().mutateOpenAI({ model: moderation });
    assert.deepEqual(h.saves.map((item) => item.key), ['decision_base', 'request_audit']);
    assert.equal(JSON.parse(h.saves[0].value).model, decision);
    assert.equal(JSON.parse(h.saves[1].value).openai.model, moderation);
    page = h.render();
    page.connectivity.decision.run();
    page.connectivity.openai.run();
    assert.deepEqual(h.calls.map((call) => call.index), [0, 1]);
    for (const [i, name, id, endpoint] of [[0, decision, 93, 'openai_decisions'], [1, moderation, 94, 'openai_moderations']]) {
        assert.deepEqual(h.calls[i].body, {
            channel_id: id, models: [name], test_upstream_endpoint: true, endpoint, stream: false,
            timeout_seconds: helpers.DEFAULT_MODEL_TEST_TIMEOUT_SECONDS, audit_log: true,
        });
    }
});

test('只改右侧名称也作废旧连通结果和在途反馈，回切不恢复旧绿灯', () => {
    const h = harness();
    const page = h.render();
    page.connectivity.decision.run();
    page.connectivity.openai.run();
    const result = { results: [{ success: true, duration_ms: 17 }] };
    h.calls[0].callbacks.onSuccess(result);
    assert.equal(h.render().connectivity.decision.result.ok, true);
    h.channels[1].model_mapping[decision] = 'second';
    h.channels[2].model_mapping[moderation] = 'other';
    assert.equal(h.render().connectivity.decision.result, null);
    h.calls[1].callbacks.onSuccess(result);
    assert.equal(h.render().connectivity.openai.result, null);
    h.channels[1].model_mapping[decision] = base;
    assert.equal(h.render().connectivity.decision.result, null);
    assert.deepEqual(h.notices, ['connectivity.success']);
});
