const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

// 仪表盘的数字格式化（format.ts）与纯计算（model.ts）的「无样本」契约：
// 0 是真实值，没有样本是另一回事——后者必须显示 —，不能抬一个假 0.00s / 0.0%。
const f = load('src/components/modules/dashboard/format.ts', {});
const m = load('src/components/modules/dashboard/model.ts', {});

test('耗时：没有样本给 —，0ms 仍是真实值', () => {
    assert.equal(f.formatDurationText(null), '—');
    assert.equal(f.formatDurationText(undefined), '—');
    assert.equal(f.formatDurationText(NaN), '—');
    assert.equal(f.formatDurationText(Infinity), '—');
    assert.equal(f.formatDurationText(-1), '—');
    assert.equal(f.formatDurationText(0), '0ms');
    assert.equal(f.formatDurationText(7000), '7.0s');
    assert.equal(f.formatDurationText(120000), '2.0m');
});

test('百分比 / 金额 / 坐标：没有值与 0 分得开，NaN 不出屏', () => {
    assert.equal(f.formatPercentText(null), '—');
    assert.equal(f.formatPercentText(undefined), '—');
    assert.equal(f.formatPercentText(NaN), '—');
    assert.equal(f.formatPercentText(0), '0.0%');
    assert.equal(f.formatPercentText(0.5), '50.0%');

    assert.equal(f.formatMoneyAxis(NaN), '—');
    assert.equal(f.formatMoneyAxis(0), '$0');
    assert.equal(f.formatMoneyText(null), '$0');
    assert.equal(f.formatMoneyText(NaN), '$0');
    assert.equal(f.formatMoneyText(1.5), '$1.50');
    assert.equal(f.formatCountText(null), '0');
    assert.equal(f.formatCountText(NaN), '0');
});

test('空时段的合计：平均耗时 / 缓存率 / 成功率都是 null，卡片显示 — 而不是 0.00s', () => {
    const empty = m.summarize([]);
    assert.equal(empty.requests, 0);
    assert.equal(empty.avgMs, null);
    assert.equal(empty.cacheRate, null);
    assert.equal(empty.successRate, null);
    assert.equal(f.formatDurationText(empty.avgMs), '—');
    assert.equal(f.formatPercentText(empty.cacheRate), '—');
    assert.equal(f.formatPercentText(empty.successRate), '—');

    // 有样本才给数：0 请求的时段不会被写成「平均 0.00s」。
    const busy = m.summarize([{ success: 1, failed: 1, cost: 0, input: 0, output: 0, cacheHit: 0, cacheWrite: 0, cacheInput: 0, wait: 7000 }]);
    assert.equal(busy.avgMs, 3500);
    assert.equal(f.formatDurationText(busy.avgMs), '3.5s');
});
