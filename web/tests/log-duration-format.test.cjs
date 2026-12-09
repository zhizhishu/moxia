const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

// 逐行日志卡片的耗时格式化（format.ts）。
// 旧实现直接 (ms / 1000).toFixed(2)：字段缺失时把 "NaNs" 送上界面。现在只有有限
// 非负数才给秒，其余一律中性占位。formatDuration(0) 仍是真实值（没发包的尝试）；
// 首字另有更严的 formatFirstToken：0 = 从没盖过首字章 → 占位。
const { formatDuration, formatFirstToken, latencyTextColor } = load('src/components/modules/log/item/format.ts');

test('耗时：有限非负数给秒', () => {
    assert.equal(formatDuration(0), '0.00s');
    assert.equal(formatDuration(1500), '1.50s');
    assert.equal(formatDuration(24133), '24.13s');
});

test('耗时：NaN / undefined / 非有限 / 负数一律给 --，绝不出现 NaNs', () => {
    // 回归护栏：旧口径对 undefined 就是字面上的 "NaNs"。
    assert.equal(`${(undefined / 1000).toFixed(2)}s`, 'NaNs');

    for (const bad of [undefined, null, NaN, Infinity, -Infinity, -1, -0.5]) {
        const text = formatDuration(bad);
        assert.equal(text, '--', `${String(bad)} 必须给中性占位`);
        assert.doesNotMatch(text, /NaN|Infinity|undefined/);
    }
});

test('首字时间：只有有限正数才算测到，摘要与详情面板共用同一条规则', () => {
    // 真正的 0 首字没人测过（纯非流式路径从不盖章）：摘要与详情都必须给占位，
    // 不能一个显示 0.00s、另一个显示 --。
    for (const bad of [0, undefined, null, NaN, Infinity, -Infinity, -1]) {
        assert.equal(formatFirstToken(bad), '--', `${String(bad)} 的首字必须给 --`);
    }
    assert.equal(formatFirstToken(1500), '1.50s');
    assert.equal(formatFirstToken(0.4), '0.00s', '正的小值走真耗时，不当缺失');
    // 而通用 formatDuration 的 0 仍是真实值（没发包的尝试 / 真的 0ms）。
    assert.equal(formatDuration(0), '0.00s');
});

test('耗时上色：无有效耗时不去声称快慢', () => {
    assert.equal(latencyTextColor(NaN, 1500, 4000), 'text-muted-foreground');
    assert.equal(latencyTextColor(-1, 1500, 4000), 'text-muted-foreground');
    assert.equal(latencyTextColor(0, 1500, 4000), 'text-muted-foreground');
    assert.match(latencyTextColor(800, 1500, 4000), /emerald/);
    assert.match(latencyTextColor(3000, 1500, 4000), /amber/);
    assert.match(latencyTextColor(9000, 1500, 4000), /destructive/);
});
