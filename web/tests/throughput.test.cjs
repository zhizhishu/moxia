const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

const {
    describeThroughput,
    assessThroughput,
    assessOverallThroughput,
    assessGenerationThroughput,
    throughputReasonLabelKey,
    throughputEndpointEligible,
    throughputOutputIsEstimated,
} = load('src/components/modules/log/throughput.ts');

// 2026-12 Track 1（对齐 new-api）定下的口径：
//   - 主徽标只有一条公式：**诚实全程均速 = 输出 token ÷ 总耗时**（含首字等待）。
//     不再按窗口在「首字后」/「全程」两套公式之间暗切，也不再给约值加 ≈。
//   - 首字后生成速度只作气泡里的参考值（窗口可采信时才列）；不可采信就给原因。
//   - 生成窗口的 6 个闸门（输出≥100、总耗时≥1s、首字合法、窗口≥1s、窗口占比≥25%、
//     速度≤1000）与 internal/op/throughput.go 的 relayLogTPSSample 一一对应，
//     那是首页中位数的采样闸门，一个字都没动。
//   - 主口径算不出来（失败 / 无输出 / 速度离谱 / 无总耗时）时给原因码，绝不显示 0。

const GOOD = { output_tokens: 1000, use_time: 10000, ftut: 2000 };

test('主徽标 = 全程均速：输出 token ÷ 总耗时，不掺首字', () => {
    // 1000 token / 10s = 100 tok/s；首字后窗口 8s 的 125 只作参考。
    const a = assessThroughput(GOOD);
    assert.equal(a.available, true);
    assert.equal(a.text, '100');
    assert.ok(Math.abs(a.tps - 100) < 1e-9);
    assert.deepEqual(a.generation, { text: '125', tps: 125 });
});

test('同一条用时/用量，换首字时间也不改主徽标（没有第二套公式）', () => {
    const rows = [
        { output_tokens: 1000, use_time: 10000, ftut: 2000 },
        { output_tokens: 1000, use_time: 10000, ftut: 9500 },
        { output_tokens: 1000, use_time: 10000, ftut: 0 },
        { output_tokens: 1000, use_time: 10000 },
        { output_tokens: 1000, use_time: 10000, ftut: 12000 },
    ];
    for (const log of rows) {
        const a = assessThroughput(log);
        assert.equal(a.available, true, `${JSON.stringify(log)} 主口径必须可算`);
        assert.equal(a.text, '100', `${JSON.stringify(log)} 主徽标必须一直是全程均速`);
        assert.equal(a.tps, 100);
    }
    // 没有可信窗口的那几行只是不给参考值，主徽标照旧。
    assert.equal(assessThroughput(rows[2]).generation, undefined);
    assert.equal(assessThroughput(rows[2]).generationReason, 'first_token_missing');
});

test('不再有 kind / preciseReason 两套口径的痕迹，也不再带 ≈ 前缀', () => {
    const a = assessThroughput(GOOD);
    assert.equal('kind' in a, false, 'kind 已经退休：主徽标不再分 generation/overall');
    assert.equal('preciseReason' in a, false, 'preciseReason 已经退休：参考值不冒充主徽标');
    assert.doesNotMatch(a.text, /≈/, '主徽标不许再带约值前缀');
});

test('首字后参考：窗口可采信时一并给出（与主徽标分开）', () => {
    // 500 token / 3.525s：全程 141.8，首字后窗口 3.022s → 165.5
    const a = assessThroughput({ output_tokens: 500, use_time: 3525, ftut: 503 });
    assert.equal(a.available, true);
    assert.equal(a.text, '142');
    assert.ok(Math.abs(a.tps - 500 / 3.525) < 1e-9);
    assert.equal(a.generation.text, '165');
    assert.ok(Math.abs(a.generation.tps - 500 / 3.022) < 0.001);
    assert.notEqual(a.generation.text, a.text, '参考值不能悄悄变成主徽标');
});

// --- 生成窗口的 6 个闸门（口径与后端 relayLogTPSSample 一致，一个都不许动）---

test('爆表原型：ftut 落在 use_time-1ms → 不出首字后参考，主徽标照常', () => {
    // 实测数据：5874 token / 24133ms / ftut 24132ms，1ms 窗口会算出 5,874,000 tok/s。
    const a = assessThroughput({ output_tokens: 5874, use_time: 24133, ftut: 24132 });
    assert.equal(a.available, true);
    assert.equal(a.text, '243');
    assert.equal(a.generation, undefined);
    assert.equal(a.generationReason, 'generation_window_short');
});

test('生成窗口占比不足 25% / 输出不足 100 / 首字缺失 / 速度离谱：各自给原因码', () => {
    const shareLow = assessThroughput({ output_tokens: 500, use_time: 10000, ftut: 9000 });
    assert.equal(shareLow.text, '50.0');
    assert.equal(shareLow.generationReason, 'generation_share_low');

    const tooShort = assessThroughput({ output_tokens: 99, use_time: 5000, ftut: 1000 });
    assert.equal(tooShort.text, '19.8');
    assert.equal(tooShort.generationReason, 'output_too_short');

    const implausible = assessThroughput({ output_tokens: 5000, use_time: 3000, ftut: 1000 });
    assert.equal(implausible.text, '1667');
    assert.equal(implausible.generationReason, 'implausible_speed');

    // 总耗时不足 1s：生成窗口不采信，但全程均速照算。
    const shortTotal = assessThroughput({ output_tokens: 500, use_time: 999, ftut: 100 });
    assert.equal(shortTotal.text, '501');
    assert.equal(shortTotal.generationReason, 'duration_invalid');
});

// --- 主口径的拒绝面：算不出来给原因码，绝不显示 0 / 0.0 -------------------

function reason(log) {
    const assessed = assessThroughput(log);
    assert.equal(assessed.available, false, `expected unavailable for ${JSON.stringify(log)}`);
    return assessed.reason;
}

test('失败行不显示速度，与后端分桶一致（管理员 / 用户摘要两路同结论）', () => {
    assert.equal(reason({ ...GOOD, error: 'upstream 500' }), 'request_failed');
    assert.equal(reason({ ...GOOD, error: '  boom  ' }), 'request_failed');
    assert.equal(reason({ ...GOOD, error_status: 429 }), 'request_failed');
    assert.equal(reason({ ...GOOD, error_code: 'rate_limited' }), 'request_failed');
    // 空白错误 / 重试后成功（warn）都不是失败。
    assert.equal(assessThroughput({ ...GOOD, error: '   ' }).text, '100');
    assert.equal(assessThroughput({ ...GOOD, total_attempts: 3 }).text, '100');
    // 管理员载荷（带 error）与用户摘要载荷（只有 error_code/error_status）同一结论。
    const admin = { ...GOOD, error: 'upstream returned 500', error_code: 'server_error', error_status: 500 };
    const summary = { ...GOOD, error_code: 'server_error', error_status: 500 };
    assert.deepEqual(assessThroughput(admin), assessThroughput(summary));
});

test('无输出 / 无总耗时 / 负数 / NaN / 空对象：一律给原因码，不拿 0 占位', () => {
    assert.equal(reason({ output_tokens: 0, use_time: 10000, ftut: 2000 }), 'output_missing');
    assert.equal(reason({ use_time: 10000, ftut: 2000 }), 'output_missing');
    assert.equal(reason({ output_tokens: -5, use_time: 10000 }), 'output_missing');
    assert.equal(reason({ output_tokens: NaN, use_time: 10000 }), 'output_missing');
    assert.equal(reason({}), 'output_missing');

    assert.equal(reason({ output_tokens: 1000, ftut: 200 }), 'duration_invalid');
    assert.equal(reason({ output_tokens: 1000, use_time: -1 }), 'duration_invalid');
    assert.equal(reason({ output_tokens: 1000, use_time: NaN }), 'duration_invalid');
    assert.equal(reason({ output_tokens: 1000, use_time: Infinity }), 'duration_invalid');

    // 分母就是真实 use_time：500 token / 5ms = 100000 tok/s，超上限 → 不展示（不是显示一个大数）。
    assert.equal(reason({ output_tokens: 500, use_time: 5 }), 'implausible_speed');
});

test('分母不许被换成其它时间量：20 token / 5ms = 4000 tok/s（真值照显）', () => {
    const fast = assessThroughput({ output_tokens: 20, use_time: 5 });
    assert.equal(fast.available, true);
    assert.equal(fast.text, '4000');
    assert.equal(fast.tps, 4000);
    // 若拿 "10ms 兑底" 当分母，这里只会得到 2000——那就不是这条行自己的耗时了。
    assert.deepEqual(assessOverallThroughput({ output_tokens: 20, use_time: 5 }), { available: true, text: '4000', tps: 4000 });
    // 首字后窗口仍然各自独立：20 token 不足 100 token 门槛先被拒，参考值缺席；
    // 满 100 token 但总耗时不足 1s 时，拒因才落到 duration_invalid。
    assert.equal(fast.generation, undefined);
    assert.equal(fast.generationReason, 'output_too_short');
    const shortTotal = assessThroughput({ output_tokens: 100, use_time: 500 });
    assert.equal(shortTotal.available, true);
    assert.equal(shortTotal.generation, undefined);
    assert.equal(shortTotal.generationReason, 'duration_invalid');
});

test('NaN 首字只影响参考值，不影响主徽标', () => {
    const a = assessThroughput({ output_tokens: 1000, use_time: 10000, ftut: NaN });
    assert.equal(a.available, true);
    assert.equal(a.text, '100');
    assert.equal(a.generation, undefined);
    assert.equal(a.generationReason, 'first_token_missing');
});

test('小数值不许被舍成 0：极小的给下限写法', () => {
    // 100 token / 12s = 8.33；首字后 11s → 9.09
    const slow = assessThroughput({ output_tokens: 100, use_time: 12000, ftut: 1000 });
    assert.equal(slow.text, '8.33');
    assert.equal(slow.generation.text, '9.09');
    // 100 token / 48000s ≈ 0.00208 → 低于可显示精度
    assert.equal(assessThroughput({ output_tokens: 100, use_time: 48000000 }).text, '<0.01');
});

test('assessOverallThroughput 是主口径本体：可用给数字，不可用给原因', () => {
    assert.deepEqual(assessOverallThroughput(GOOD), { available: true, text: '100', tps: 100 });
    assert.deepEqual(assessOverallThroughput({ output_tokens: 500, use_time: 5000 }), { available: true, text: '100', tps: 100 });
    assert.deepEqual(
        assessOverallThroughput({ output_tokens: 500, use_time: 5 }),
        { available: false, reason: 'implausible_speed' },
    );
    assert.equal(assessOverallThroughput({ output_tokens: 500, use_time: 5000, error: 'boom' }).reason, 'request_failed');
    assert.equal(assessOverallThroughput({ output_tokens: 0, use_time: 5000 }).reason, 'output_missing');
});

test('assessGenerationThroughput 是参考口径本体：拒绝顺序与后端一致', () => {
    assert.deepEqual(assessGenerationThroughput(GOOD), { available: true, text: '125', tps: 125 });
    // 失败 → 无输出 → 输出过短 → 总耗时非法 → 首字非法 → 窗口过短 → 占比过低 → 速度离谱
    assert.equal(assessGenerationThroughput({ ...GOOD, error: 'x' }).reason, 'request_failed');
    assert.equal(assessGenerationThroughput({ output_tokens: 0, use_time: 10000, ftut: 2000 }).reason, 'output_missing');
    assert.equal(assessGenerationThroughput({ output_tokens: 73, use_time: 46271, ftut: 3995 }).reason, 'output_too_short');
    assert.equal(assessGenerationThroughput({ output_tokens: 1000, ftut: 200 }).reason, 'duration_invalid');
    assert.equal(assessGenerationThroughput({ ...GOOD, ftut: 0 }).reason, 'first_token_missing');
    assert.equal(assessGenerationThroughput({ output_tokens: 5874, use_time: 24133, ftut: 24132 }).reason, 'generation_window_short');
    assert.equal(assessGenerationThroughput({ output_tokens: 500, use_time: 10000, ftut: 9000 }).reason, 'generation_share_low');
    assert.equal(assessGenerationThroughput({ output_tokens: 5000, use_time: 3000, ftut: 1000 }).reason, 'implausible_speed');
});

test('describeThroughput 是历史入口：只返回主徽标的数字', () => {
    assert.deepEqual(describeThroughput(GOOD), { text: '100' });
    assert.deepEqual(describeThroughput({ output_tokens: 5874, use_time: 24133, ftut: 24132 }), { text: '243' });
    // 算不出来就 null，让界面整块不渲染——不拿 0 占位。
    assert.equal(describeThroughput({ output_tokens: 0, use_time: 5000 }), null);
    assert.equal(describeThroughput({ output_tokens: 100, use_time: 0 }), null);
    assert.equal(describeThroughput({}), null);
    assert.equal(describeThroughput({ output_tokens: -5, use_time: 5000 }), null);
});

test('每个原因码都有给人看文案键，机器码不外露', () => {
    const codes = [
        'request_failed', 'output_missing', 'output_too_short', 'duration_invalid',
        'first_token_missing', 'generation_window_short', 'generation_share_low', 'implausible_speed',
    ];
    const keys = codes.map((code) => throughputReasonLabelKey(code));
    for (const key of keys) assert.match(key, /^tpsReason[A-Z]/, 'reason code must map to a log.card.tpsReason* label');
    assert.equal(new Set(keys).size, codes.length, 'one label per reason, no shared fallback');
});

test('估算用量要标明分子是估算值（不能把估算说成实测）', () => {
    assert.equal(throughputOutputIsEstimated({ ...GOOD, usage_source: 'local_estimate' }), true);
    assert.equal(throughputOutputIsEstimated({ ...GOOD, usage_source: '  LOCAL_ESTIMATE ' }), true);
    assert.equal(throughputOutputIsEstimated({ ...GOOD, usage_source: 'upstream_usage' }), false);
    assert.equal(throughputOutputIsEstimated(GOOD), false);
});

// 图片/视频/音频/向量/审核/重排按张、按秒、按条计费，token 数不是生成量 → 整块不出。
// 端点名都用后端实际落库的 request_endpoint（raw_protocol.go:92-197、images.go:506、
// relay.go:4843-4861），不用归一化显示名，也不靠模型名/URL 猜。
// 认不出的端点（空值、旧行、systemone 之类）沿用旧行为：照常给徽标 + 原因。
test('非文本生成端点不出 TPS，文本/未知端点照常出', () => {
    for (const endpoint of ['images', 'images_generations', 'images_edits', 'images_async', 'images_midjourney', 'edits', 'videos', 'videos_poll', 'audio_speech', 'audio_tts', 'audio_transcriptions', 'audio_realtime', 'embeddings', 'moderations', 'rerank']) {
        assert.equal(throughputEndpointEligible(endpoint), false, `${endpoint} is not a text generation endpoint`);
    }
    for (const endpoint of ['chat', 'responses', 'messages', 'gemini_generate_content', 'gemini_stream_generate_content', 'completions', 'responses_compact', 'systemone', 'avideos']) {
        assert.equal(throughputEndpointEligible(endpoint), true, `${endpoint} keeps the badge`);
    }
    assert.equal(throughputEndpointEligible(''), true, 'legacy row without an endpoint keeps the old eligibility');
    assert.equal(throughputEndpointEligible(undefined), true, 'legacy row without an endpoint keeps the old eligibility');
    assert.equal(throughputEndpointEligible('  Images  '), false, 'matching is case/space tolerant');
});

// --- 卡片源码契约：主徽标单一口径，气泡里保留首字后参考 -------------------
// 组件本身不跑构建（Windows 禁跑），但这两条是口径本身的硬约束：主徽标不许再用
// 约等前缀暗示「另一套公式」，气泡必须同时给出主口径说明和首字后参考。
const fs = require('node:fs');
const path = require('node:path');

test('卡片源码：主徽标不带约等前缀，气泡保留首字后参考', () => {
    const src = fs.readFileSync(path.join(__dirname, '../src/components/modules/log/item/throughput.tsx'), 'utf8');
    assert.doesNotMatch(src, /≈/, '主徽标不许再用约等前缀（那正是两套公式的痕迹）');
    assert.match(src, /tpsHintOverall/, '气泡必须说明主徽标是全程均速');
    assert.match(src, /tpsHintGen/, '气泡必须保留首字后生成速度参考与说明');
    assert.match(src, /tpsAssessment\.generation/, '参考值只在窗口可采信时列出');
});
