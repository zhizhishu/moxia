// Fusion 16:20 高-3 的测试证明：换渠道只更新草稿+清空模型，选齐才持久化；
// 首次从空配置打开 OpenAI 审查不再卡死。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const draft = () => load('src/components/modules/risk-audit/channel-draft.ts');

test('switching channel clears the selected model even when both channels offer it', () => {
    const { pickChannelDraft, shouldPersist } = draft();
    const current = { channel_id: 1, model: 'glm-4.6' };
    for (const newChannel of [
        { id: 2, models: ['omni-moderation-latest'] },
        { id: 3, models: ['glm-4.6', 'other'] },
    ]) {
        const next = { ...current, ...pickChannelDraft(newChannel.id) };
        assert.deepEqual(next, { channel_id: newChannel.id, model: '' }, `new channel models: ${newChannel.models}`);
        assert.equal(shouldPersist(next), false);
    }
});

test('half-filled pick must NOT persist; complete pick must persist', () => {
    const { shouldPersist, pickChannelDraft } = draft();
    // 首次打开 OpenAI：渠道已选、模型空 → 不持久化（这是上轮卡死点）
    const first = pickChannelDraft(2);
    assert.equal(shouldPersist(first), false, 'channel-only must stay a draft');
    // 模型再选上 → 持久化
    assert.equal(shouldPersist({ channel_id: 2, model: 'omni-moderation-latest' }), true);
    // 渠道都没选 → 不持久化
    assert.equal(shouldPersist({ channel_id: 0, model: '' }), false);
    assert.equal(shouldPersist({ channel_id: 0, model: 'x' }), false, 'model without channel is still incomplete');
});

test('model pick adopts verbatim and completes an already-picked channel', () => {
    const { pickModelDraft, shouldPersist } = draft();
    const after = pickModelDraft({ channel_id: 2, model: '' }, 'omni-moderation-latest');
    assert.deepEqual(after, { channel_id: 2, model: 'omni-moderation-latest' });
    assert.equal(shouldPersist(after), true, 'channel+model both set is the persistable moment');
});
