'use strict';

const test = require('node:test');
const assert = require('node:assert');
const { load } = require('./load-typescript.cjs');

const capabilities = load('src/lib/channel-capabilities.ts');
const { channelToggleVisibility, channelCapabilityOnCount, CHANNEL_TYPE_OPENAI_DECISIONS, CHANNEL_TYPE_OPENAI_MODERATION } = capabilities;
const types = load('src/api/endpoints/channel/hooks/types.ts');

// 类型编号：0 OpenAIChat · 1 Responses · 2 Anthropic · 3 Gemini · 5 Embedding · 6 Custom · 7 SystemOne
// · 8 OpenAI Decisions · 9 OpenAI Moderation
const HIDDEN = { context1m: false, thinkingToContent: false, embeddings: false, embeddingsAnthropicNote: false, embeddingsPathOnly: false };
const CASES = {
    0: { context1m: false, thinkingToContent: true, embeddings: true, embeddingsAnthropicNote: false, embeddingsPathOnly: false },
    1: { context1m: false, thinkingToContent: true, embeddings: true, embeddingsAnthropicNote: false, embeddingsPathOnly: false },
    2: { context1m: true, thinkingToContent: true, embeddings: true, embeddingsAnthropicNote: true, embeddingsPathOnly: false },
    3: { context1m: false, thinkingToContent: true, embeddings: true, embeddingsAnthropicNote: false, embeddingsPathOnly: false },
    5: { context1m: false, thinkingToContent: false, embeddings: false, embeddingsAnthropicNote: false, embeddingsPathOnly: true },
    6: { context1m: false, thinkingToContent: true, embeddings: true, embeddingsAnthropicNote: false, embeddingsPathOnly: false },
    7: HIDDEN,
    8: HIDDEN,
    9: HIDDEN,
};

for (const [type, want] of Object.entries(CASES)) {
    test(`渠道类型 ${type} 的能力开关显示规则`, () => {
        assert.deepStrictEqual({ ...channelToggleVisibility(Number(type)) }, want);
    });
}

test('手机端「已开启 N 项」只数当前类型看得见的开关', () => {
    const allOn = { anthropic_context_1m: true, thinking_to_content: true, capabilities: ['embeddings'] };
    assert.equal(channelCapabilityOnCount({ type: 2, ...allOn }), 3);
    assert.equal(channelCapabilityOnCount({ type: 0, ...allOn }), 2); // 1M 在非 Anthropic 上看不见，不算
    assert.equal(channelCapabilityOnCount({ type: 5, ...allOn }), 0); // 嵌入渠道：两个开关都隐藏
    assert.equal(channelCapabilityOnCount({ type: 7, ...allOn }), 0);
    assert.equal(channelCapabilityOnCount({ type: 8, ...allOn }), 0);
    assert.equal(channelCapabilityOnCount({ type: 9, ...allOn }), 0);
    assert.equal(channelCapabilityOnCount({ type: 2 }), 0);
    assert.equal(channelCapabilityOnCount({ type: 0, thinking_to_content: true, capabilities: ['images'] }), 1);
});

test('决策(8) / 风控(9) 的数字常量与真实枚举逐位一致，且四个开关全隐藏', () => {
    assert.equal(CHANNEL_TYPE_OPENAI_DECISIONS, 8);
    assert.equal(CHANNEL_TYPE_OPENAI_MODERATION, 9);
    // 本文件刻意不引 @/ 别名，常量就是那份数字的第二出处：必须等于真实枚举。
    assert.equal(types.ChannelType.OpenAIDecisions, CHANNEL_TYPE_OPENAI_DECISIONS);
    assert.equal(types.ChannelType.OpenAIModeration, CHANNEL_TYPE_OPENAI_MODERATION);
    for (const type of [CHANNEL_TYPE_OPENAI_DECISIONS, CHANNEL_TYPE_OPENAI_MODERATION]) {
        const visibility = channelToggleVisibility(type);
        assert.deepEqual([visibility.context1m, visibility.thinkingToContent, visibility.embeddings,
            visibility.embeddingsAnthropicNote, visibility.embeddingsPathOnly], [false, false, false, false, false], `type ${type}`);
    }
    // 退役的 4 号位保持未知类型原样：不因为 8/9 加了档就跟着一起隐藏。
    assert.equal(channelToggleVisibility(4).thinkingToContent, true);
    assert.equal(channelToggleVisibility(4).embeddings, true);
});
