// Fusion 16:20 高-3 的测试证明：换渠道只更新草稿+清空模型，选齐才持久化；
// 首次从空配置打开 OpenAI 审查不再卡死。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const draft = () => load('src/components/modules/risk-audit/channel-draft.ts');

test('switching channel keeps model only when the new channel also offers it', () => {
    const { pickChannelDraft } = draft();
    const cur = { channel_id: 1, model: 'glm-4.6' };
    // 新渠道没有同名模型 → 清空
    assert.deepEqual(pickChannelDraft(cur, 2, ['omni-moderation-latest']), { channel_id: 2, model: '' });
    // 新渠道有同名模型 → 保留
    assert.deepEqual(pickChannelDraft(cur, 2, ['glm-4.6', 'other']), { channel_id: 2, model: 'glm-4.6' });
});

test('half-filled pick must NOT persist; complete pick must persist', () => {
    const { shouldPersist, pickChannelDraft } = draft();
    // 首次打开 OpenAI：渠道已选、模型空 → 不持久化（这是上轮卡死点）
    const first = pickChannelDraft({ channel_id: 0, model: '' }, 2, ['omni-moderation-latest']);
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
