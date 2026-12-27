'use strict';

// Run from web/: node --test tests/channel-test-ui.test.cjs
// Inline (form) channel-test handlers: Scheme A literal endpoint, image controls,
// stream flags, missing-field toasts. Harness lives in channel-test-harness.test.cjs.
const test = require('node:test');
const assert = require('node:assert/strict');
const { formHarness, draft, find, text, CHAT_MODEL, MODERATION_MODEL, EMBEDDING_MODEL } = require('./channel-test-harness.test.cjs');

test('protocol switch preserves the model draft and sends the current alias and key policy', () => {
    const initial = draft({ type: 2, model: 'draft-a', selected_models: ['draft-a'], custom_model: 'personal',
        model_mapping: { 'draft-a': 'actual-b' }, model_mapping_alias_only: ['draft-a'], key_select_strategy: 1,
        circuit_mode: 'gentle', thinking_to_content: true });
    const h = formHarness(initial);
    for (const value of ['1', '2']) {
        const type = find(h.render(), (n) => n.type === 'Select' && find(n, (child) => child.props?.id?.endsWith('-type')).length > 0)[0];
        assert.ok(type, 'type selector');
        type.props.onValueChange(value);
        assert.equal(h.props.formData.type, Number(value));
        for (const k of ['selected_models', 'model', 'custom_model', 'model_mapping', 'model_mapping_alias_only']) {
            assert.deepEqual(h.props.formData[k], initial[k]);
        }
    }
    h.render();
    assert.equal(h.writes.length, 0);
    h.button().props.onClick();
    const channel = h.writes[0].request.channel;
    assert.equal(channel.model_mapping['draft-a'], 'actual-b');
    assert.deepEqual(channel.model_mapping_alias_only, ['draft-a']);
    assert.equal(channel.key_select_strategy, 1);
    assert.equal(channel.circuit_mode, 'gentle');
    assert.equal(channel.thinking_to_content, true);
});

test('draft form exposes image choice, transmits selected endpoint/prompt/config only on click', () => {
    const h = formHarness(draft({ capabilities: ['embeddings'], openai_embeddings_path: '/custom/embeddings', openai_images_path: 'https://upstream.example/custom/images' }));
    h.render();
    assert.equal(h.selector().props.value, 'openai_chat');
    assert.ok(find(h.selector(), (node) => node.type === 'SelectItem' && text(node) === 'Image Generation').length);
    h.selector().props.onValueChange('openai_images_generations');
    h.render();
    assert.equal(h.selector().props.value, 'openai_images_generations');
    assert.match(text(h.tree()), /会真实生成1张图片并消耗额度/);
    assert.equal(h.writes.length, 0);
    h.button().props.onClick();
    const { request } = h.writes[0];
    assert.equal(request.endpoint, 'openai_images_generations');
    assert.equal(request.test_upstream_endpoint, true);
    assert.equal(request.prompt, 'a cute cat');
    assert.doesNotMatch(request.prompt, /算式|\+/);
    assert.equal(request.channel.openai_images_path, 'https://upstream.example/custom/images');
    assert.equal(request.channel.openai_embeddings_path, '/custom/embeddings');
    assert.deepEqual(request.channel.capabilities, ['embeddings']);
});

test('same-mounted form retains choice on ordinary edits but resets choice/results on type change', () => {
    const h = formHarness();
    h.render();
    h.selector().props.onValueChange('openai_images_generations');
    h.render();
    h.props.formData = { ...h.props.formData, name: 'renamed' };
    h.render();
    assert.equal(h.selector().props.value, 'openai_images_generations');
    h.button().props.onClick();
    h.writes[0].callbacks.onSuccess({ results: [{ success: true, response_preview: 'IMAGE_PREVIEW' }] });
    h.render();
    assert.match(text(h.tree()), /IMAGE_PREVIEW/);
    h.props.formData = { ...h.props.formData, type: 2 };
    h.render();
    assert.equal(h.selector().props.value, 'anthropic_messages');
    assert.doesNotMatch(text(h.tree()), /IMAGE_PREVIEW/);
    h.button().props.onClick();
    assert.equal(h.writes[1].request.endpoint, 'anthropic_messages');
    assert.match(h.writes[1].request.prompt, /算式/);
    h.setPending(true); h.render();
    assert.equal(h.selector().props.disabled, true);
    assert.ok(find(h.tree(), (node) => node.type === 'fieldset' && node.props.disabled).length);
});

test('custom image test uses the same-origin standard path while the saved field is still transmitted', () => {
    const h = formHarness(draft({ type: 6 }));
    h.render();
    // 默认接口（Custom）下不该出现图片接口说明。
    assert.doesNotMatch(text(h.tree()), /图片测试使用同源/);

    h.selector().props.onValueChange('openai_images_generations');
    h.render();
    // 图片接口走后端同源标准地址：留空也是这个走法，不再要求先填完整前缀。
    assert.match(text(h.tree()), /图片测试使用同源 \/v1\/images\/generations。/);
    assert.doesNotMatch(text(h.tree()), /图片测试需先填写完整的图片接口前缀/);
    assert.doesNotMatch(text(h.tree()), /留空不支持/);

    // 生产字段照旧原样传出去：地址推导在后端，前端不改写、也不追加 generations。
    const field = find(h.tree(), (node) => node.props?.id === 'channel-openai-images-path')[0];
    assert.equal(field.props.placeholder, 'https://upstream.example/v1/images');
    field.props.onChange({ target: { value: ' https://upstream.example/custom/images ' } });
    h.render();
    h.button().props.onClick();
    assert.equal(h.writes[0].request.endpoint, 'openai_images_generations');
    assert.equal(h.writes[0].request.channel.openai_images_path, 'https://upstream.example/custom/images');
});

/* ---------------------- 内联测试（渠道编辑页） ---------------------- */

test('inline test sends the moderation model to the selected dialogue endpoint literally (Scheme A)', () => {
    const h = formHarness(draft({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    assert.equal(h.selector().props.value, 'openai_responses');
    h.button().props.onClick();
    assert.equal(h.writes.length, 1, '内联测试一次只发一个模型');
    const { request } = h.writes[0];
    // 🔴 Scheme A：人选的 Responses 原样发出，绝不按模型名偷偷改投 moderations。
    assert.equal(request.endpoint, 'openai_responses');
    assert.equal(request.model, MODERATION_MODEL);
    assert.equal(request.test_upstream_endpoint, true);
    assert.equal(request.stream, undefined, '对话端点不显式传 stream，由后端默认');
    // 审查不是图片端点：题面仍是算术题，图片尺寸/质量不许混进来。
    assert.match(request.prompt, /请只回答算式结果/);
    assert.equal(request.size, undefined);
    assert.equal(request.quality, undefined);
});

test('inline test sends an embedding model to the chosen chat endpoint and only locks explicit dedicated choices non-stream', () => {
    const h = formHarness(draft({ type: 0, model: EMBEDDING_MODEL, selected_models: [EMBEDDING_MODEL] }));
    h.render();
    assert.equal(h.selector().props.value, 'openai_chat');
    h.button().props.onClick();
    const { request } = h.writes[0];
    assert.equal(request.endpoint, 'openai_chat', '嵌入模型也照人选的 chat 端点发，不许改投');
    assert.equal(request.model, EMBEDDING_MODEL);
    assert.equal(request.stream, undefined, 'chat 端点不显式传 stream');
    assert.match(request.prompt, /请只回答算式结果/);

    // 四种对话端点 × 专用模型：端点一律原样发（保留人选的协议），也不显式传 stream。
    for (const endpoint of ['openai_chat', 'openai_responses', 'anthropic_messages', 'gemini_generate_content']) {
        for (const model of [MODERATION_MODEL, EMBEDDING_MODEL]) {
            const literal = formHarness(draft({ type: 1, model, selected_models: [model] }));
            literal.render();
            literal.selector().props.onValueChange(endpoint);
            literal.render();
            literal.button().props.onClick();
            assert.equal(literal.writes[0].request.endpoint, endpoint, `${endpoint} × ${model} 必须原样发`);
            assert.equal(literal.writes[0].request.model, model, `${endpoint} × ${model} 模型名不改`);
            assert.equal(literal.writes[0].request.stream, undefined, `${endpoint} 不显式传 stream（后端默认）`);
        }
    }

    // 人显式选专用端点时才锁非流式：嵌入 / 审查 / 决策都必须带 stream:false。
    const cases = [
        ['openai_embeddings', EMBEDDING_MODEL],
        ['openai_moderations', MODERATION_MODEL],
        ['openai_decisions', CHAT_MODEL],
        ['systemone', CHAT_MODEL],
    ];
    for (const [endpoint, model] of cases) {
        const explicit = formHarness(draft({ type: 0, model, selected_models: [model] }));
        explicit.render();
        explicit.selector().props.onValueChange(endpoint);
        explicit.render();
        explicit.button().props.onClick();
        assert.equal(explicit.writes[0].request.endpoint, endpoint, `${endpoint} 原样发`);
        assert.equal(explicit.writes[0].request.model, model, `${endpoint} 模型名不改`);
        assert.equal(explicit.writes[0].request.stream, false, `${endpoint} 必须显式 stream:false`);
        assert.match(explicit.writes[0].request.prompt, /请只回答算式结果/, `${endpoint} 题面仍是算术题`);
    }
});

test('inline test leaves an ordinary chat model on the selected dialogue endpoint untouched', () => {
    const h = formHarness(draft({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.button().props.onClick();
    const { request } = h.writes[0];
    // 只看第一个模型：普通对话模型不是专用模型 → 端点原样
    assert.equal(request.endpoint, 'openai_responses');
    assert.equal(request.model, CHAT_MODEL);
    assert.equal(request.stream, undefined, '对话端点保持原语义：不显式传 stream，由后端默认');
    assert.match(request.prompt, /算式/);
});

test('inline test keeps the custom full-URL endpoint for a moderation model', () => {
    const h = formHarness(draft({ type: 6, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    assert.equal(h.selector().props.value, 'custom');
    h.button().props.onClick();
    const { request } = h.writes[0];
    // custom = 渠道自己配置的完整网址：人选的什么就发什么，不许按模型名改投。
    assert.equal(request.endpoint, 'custom');
    assert.equal(request.stream, undefined);
});

test('inline test respects an explicitly chosen dedicated endpoint instead of re-routing', () => {
    const h = formHarness(draft({ type: 0, model: CHAT_MODEL, selected_models: [CHAT_MODEL] }));
    h.render();
    h.selector().props.onValueChange('openai_decisions');
    h.render();
    assert.equal(h.selector().props.value, 'openai_decisions');
    h.button().props.onClick();
    const { request } = h.writes[0];
    assert.equal(request.endpoint, 'openai_decisions', '人选过的专用端点不许被二次改投');
    assert.equal(request.stream, false, '决策端点固定非流式，必须显式 false');
});

test('inline test pins stream:false for non-stream endpoints and never for streaming image', () => {
    const image = formHarness(draft({ type: 1 }));
    image.render();
    image.selector().props.onValueChange('openai_images_generations');
    image.render();
    image.button().props.onClick();
    assert.equal(image.writes[0].request.endpoint, 'openai_images_generations');
    assert.equal(image.writes[0].request.stream, false, '非流式出图：后端写死 stream := false，请求也别留空');
    assert.equal(image.writes[0].request.prompt, 'a cute cat');

    const streamImage = formHarness(draft({ type: 1 }));
    streamImage.render();
    streamImage.selector().props.onValueChange('openai_images_generations_stream');
    streamImage.render();
    streamImage.button().props.onClick();
    assert.equal(streamImage.writes[0].request.endpoint, 'openai_images_generations_stream');
    // 流式出图是真的流：true 或留空交给后端都行，但绝不能被「非流式」判定误伤成 false。
    assert.notEqual(streamImage.writes[0].request.stream, false, '流式出图端点不许被非流式 helper 误伤');
    assert.equal(streamImage.writes[0].request.prompt, 'a cute cat');
});

test('inline test still reports missing fields before sending anything', () => {
    const cases = [
        ['no key', draft({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL], keys: [] })],
        ['no base url', draft({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL], base_urls: [{ url: '', delay: 0 }] })],
        ['no model', draft({ type: 1, model: '', custom_model: '', selected_models: [] })],
    ];
    for (const [label, initial] of cases) {
        const h = formHarness(initial);
        h.render();
        h.button().props.onClick();
        assert.equal(h.writes.length, 0, `${label}: 缺字段时一个请求都不许发`);
        assert.deepEqual(
            h.toasts.map((call) => [call.kind, call.message]),
            [['error', 'testNeedFields']],
            `${label}: 仍要先报缺字段`,
        );
    }
});
