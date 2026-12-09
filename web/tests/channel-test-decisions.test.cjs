'use strict';

// Run from web/: node --test tests/channel-test-decisions.test.cjs
// Track 3: Jev naming, one unified model/endpoint mismatch helper, explicit switch
// semantics, and sanitized audit previews on both the dialog and form surfaces.
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const {
    ChannelType, helpers, draft, formHarness, savedChannel, dialogHarness, find, text, CHAT_MODEL, MODERATION_MODEL,
} = require('./channel-test-harness.test.cjs');

const aliases = load('src/lib/model-aliases.ts');
const utils = load('src/components/modules/channel/channel-utils.ts', {
    '@/api/endpoints/channel': { ChannelType },
    '@/lib/model-aliases': aliases,
});
const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
const results = load('src/components/modules/channel/channel-test-results.tsx', {
    'lucide-react': new Proxy({}, { get: (_, name) => name }),
    '@/components/ui/button': widgets('Button'),
    '@/components/ui/table': widgets('Table TableBody TableCell TableHead TableHeader TableRow'),
    '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
    '@/lib/model-aliases': aliases,
    '@/lib/channel-test': helpers,
});

const RAW_PREVIEW = '{"answers":[{"name":"q1","probability":1}],"url":"https://upstream.example/v1/decisions","token":"cut-off-secret"}';
const CARD_TOKENS = [
    'rounded-lg', 'border-border/60', 'bg-muted/30', 'px-2', 'py-1', 'font-mono',
    'text-[11px]', 'leading-relaxed', 'min-w-0', 'max-w-full', 'whitespace-pre-wrap', 'break-all',
];
const DECISIONS_MODEL = 'gpt-6-luna';

const classTokens = (node) => String(node?.props?.className ?? '').split(/\s+/).filter(Boolean);
const auditCard = (tree) => find(tree, (node) => classTokens(node).includes('bg-muted/30') && classTokens(node).includes('font-mono'))[0];
const switchButtons = (tree) => find(tree, (node) => node.type === 'Button' && text(node).startsWith('改用 '));

function assertAuditCard(node, label) {
    assert.ok(node, `${label}: 审计预览卡片必须存在`);
    const tokens = classTokens(node);
    for (const token of CARD_TOKENS) assert.ok(tokens.includes(token), `${label}: 缺少 ${token}`);
}
function assertSanitized(value, label) {
    assert.doesNotMatch(String(value), /upstream\.example|cut-off-secret/, `${label}: 原始主机/凭据泄露`);
}
function requestModels(request) {
    return request.models ?? (request.model ? [request.model] : []);
}

test('SystemOne family and result notice are Jev (SystemOne), not OpenAI Decisions', () => {
    const family = utils.getChannelEndpointFamily(ChannelType.SystemOne);
    assert.equal(family.id, 'systemone');
    assert.equal(family.label, 'Jev (SystemOne)');
    assert.equal(family.shortLabel, 'Jev');
    assert.equal(family.lane, 'JEV');
    assert.equal(family.description, '/v1/systemone · Jev 决策协议');
    assert.equal(utils.getChannelTypeLabel(7), 'Jev (SystemOne)');
    assert.equal(helpers.MODEL_TEST_ENDPOINT_LABELS.systemone, 'Jev (SystemOne)');
    assert.notEqual(helpers.MODEL_TEST_ENDPOINT_LABELS.systemone, helpers.MODEL_TEST_ENDPOINT_LABELS.openai_decisions);
    assert.match(results.streamNoticeNames(['systemone']), /Jev/);
    assert.notEqual(results.streamNoticeNames(['systemone']), results.streamNoticeNames(['openai_decisions']));
});

test('preview helper accepts images/all audit endpoints and drops everything else', () => {
    for (const endpoint of ['openai_images_generations', 'openai_decisions', 'openai_moderations', 'systemone']) {
        const preview = helpers.channelTestResponsePreview(endpoint, RAW_PREVIEW);
        assert.ok(preview, endpoint);
        assertSanitized(preview, endpoint);
        assert.match(preview, /q1/);
    }
    for (const endpoint of ['openai_chat', 'openai_responses', 'openai_embeddings', 'custom', '']) {
        assert.equal(helpers.channelTestResponsePreview(endpoint, RAW_PREVIEW), undefined, endpoint || '<empty>');
    }
    assert.equal(helpers.channelTestResponsePreview('openai_decisions', '   '), undefined);
});

test('form single-test preview is sanitized at persistence and cleared when the endpoint changes', () => {
    const h = formHarness(draft({ type: 0, model: DECISIONS_MODEL, selected_models: [DECISIONS_MODEL] }));
    h.render();
    h.selector().props.onValueChange('openai_decisions');
    h.render();
    h.button().props.onClick();
    h.writes.at(-1).callbacks.onSuccess({ results: [{ success: true, duration_ms: 5, response_preview: RAW_PREVIEW }] });
    h.render();
    assertSanitized(text(h.tree()), 'form decisions');
    assert.match(text(h.tree()), /q1/);
    assertAuditCard(auditCard(h.tree()), 'form decisions');

    h.selector().props.onValueChange('openai_chat');
    h.render();
    assert.doesNotMatch(text(h.tree()), /q1/);

    const chat = formHarness(draft({ type: 0, model: CHAT_MODEL, selected_models: [CHAT_MODEL] }));
    chat.render();
    chat.button().props.onClick();
    chat.writes.at(-1).callbacks.onSuccess({ results: [{ success: true, response_preview: 'CHAT_MARKER' }] });
    chat.render();
    assert.doesNotMatch(text(chat.tree()), /CHAT_MARKER/);
});

test('dialog single-test preview is sanitized and rendered as the audit card', async () => {
    const h = dialogHarness(savedChannel({ type: 0, model: DECISIONS_MODEL, selected_models: [DECISIONS_MODEL] }));
    h.respond(async () => ({ results: [{ success: true, duration_ms: 5, response_preview: RAW_PREVIEW }] }));
    h.render();
    h.choice('Chat').props.onClick();
    h.choice('OpenAI Decisions').props.onClick();
    h.render();
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].endpoint, 'openai_decisions');
    assertSanitized(text(h.tree()), 'dialog decisions');
    assert.match(text(h.tree()), /q1/);
    assertAuditCard(auditCard(h.tree()), 'dialog decisions');
});

test('dialog switch narrows only to its group, keeps Scheme A literal until clicked', async () => {
    const h = dialogHarness(savedChannel({
        type: 7,
        model: `${DECISIONS_MODEL},${MODERATION_MODEL}`,
        selected_models: [DECISIONS_MODEL, MODERATION_MODEL],
    }));
    h.render();
    assert.equal(h.choice('Jev (SystemOne)').props['aria-pressed'], true);
    h.selectAll().props.onClick();
    h.render();
    const buttons = switchButtons(h.tree());
    assert.equal(buttons.length, 2, 'Decisions 与 Moderation 各一组');
    const decisionsButton = buttons.find((button) => text(button).includes('OpenAI Decisions'));
    assert.ok(decisionsButton);
    assert.equal(h.writes.length, 0, '渲染提示不发请求');

    // 不点按钮：照人选的 SystemOne 原样发两条。
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 2);
    assert.ok(h.writes.every((request) => request.endpoint === 'systemone'));

    decisionsButton.props.onClick();
    assert.equal(h.writes.length, 2, '点切换按钮本身不发请求');
    h.render();
    assert.equal(h.choice('OpenAI Decisions').props['aria-pressed'], true);
    assert.equal(h.choice(DECISIONS_MODEL).props['aria-pressed'], true);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], false, '只保留该组模型');

    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.at(-1).endpoint, 'openai_decisions');
    assert.deepEqual(requestModels(h.writes.at(-1)), [DECISIONS_MODEL]);
});

test('form switch changes only testEndpoint and sends nothing by itself', () => {
    const h = formHarness(draft({ type: 0, model: DECISIONS_MODEL, selected_models: [DECISIONS_MODEL] }));
    h.render();
    h.selector().props.onValueChange('systemone');
    h.render();
    h.button().props.onClick();
    assert.equal(h.writes.at(-1).request.endpoint, 'systemone', '未点击前按人选的端点发');

    const before = h.writes.length;
    switchButtons(h.tree())[0].props.onClick();
    assert.equal(h.writes.length, before, '切换按钮不发请求');
    h.render();
    assert.equal(h.selector().props.value, 'openai_decisions');
    h.button().props.onClick();
    assert.equal(h.writes.at(-1).request.endpoint, 'openai_decisions');
});

test('OpenAIDecisions (8) and OpenAIModeration (9) have dedicated families, default endpoints, and cross-mismatch hints', () => {
    const decFamily = utils.getChannelEndpointFamily(ChannelType.OpenAIDecisions);
    assert.equal(decFamily.id, 'openai_decisions');
    assert.equal(decFamily.label, 'OpenAI Decisions（决策）');
    assert.equal(decFamily.shortLabel, 'OpenAI 决策');
    assert.equal(decFamily.lane, 'DEC');
    assert.equal(helpers.defaultModelTestEndpointForChannel(ChannelType.OpenAIDecisions), 'openai_decisions');

    const modFamily = utils.getChannelEndpointFamily(ChannelType.OpenAIModeration);
    assert.equal(modFamily.id, 'openai_moderations');
    assert.equal(modFamily.label, 'OpenAI Moderation（风控）');
    assert.equal(modFamily.shortLabel, 'OpenAI 风控');
    assert.equal(modFamily.lane, 'MOD');
    assert.equal(helpers.defaultModelTestEndpointForChannel(ChannelType.OpenAIModeration), 'openai_moderations');

    assert.equal(helpers.channelTestIdentityFor('openai_decisions', ChannelType.OpenAIDecisions), 'generic');
    assert.equal(helpers.channelTestIdentityFor('openai_moderations', ChannelType.OpenAIModeration), 'generic');
    assert.equal(helpers.shouldForceChannelTestStream({ endpoint: 'openai_decisions', channelType: ChannelType.OpenAIDecisions }), false);
    assert.equal(helpers.shouldForceChannelTestStream({ endpoint: 'openai_moderations', channelType: ChannelType.OpenAIModeration }), false);

    assert.equal(helpers.findChannelTestEndpointMismatches(['openai_decisions'], [DECISIONS_MODEL], ChannelType.OpenAIDecisions).length, 0);
    assert.equal(helpers.findChannelTestEndpointMismatches(['openai_moderations'], [MODERATION_MODEL], ChannelType.OpenAIModeration).length, 0);
    assert.equal(helpers.findChannelTestEndpointMismatches(['openai_decisions'], [MODERATION_MODEL], ChannelType.OpenAIDecisions)[0]?.endpoint, 'openai_moderations');
    assert.equal(helpers.findChannelTestEndpointMismatches(['openai_moderations'], [DECISIONS_MODEL], ChannelType.OpenAIModeration)[0]?.endpoint, 'openai_decisions');
});
