const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

// 模型排行展示映射（web/src/api/endpoints/stats.ts）。
// 真实 formatTime/formatCount 依赖 clsx / tailwind-merge（本仓工作树没有 node_modules），
// 这里注入同样返回形状的替身：被测的是 stats.ts 的**取值口径**（0 = 无样本 vs 实测 0、
// 缺失/NaN/负数怎么走），不是单位换算本身。正数必须原样透传给既有格式器。
const DASH = { raw: 0, formatted: { value: '—', unit: '' } };
const utils = {
    formatCount: (n) => ({ raw: n ?? 0, formatted: { value: String(n ?? 0), unit: '' } }),
    formatMoney: (n) => ({ raw: n ?? 0, formatted: { value: `$${Number(n ?? 0).toFixed(6)}`, unit: '' } }),
    formatPercent: (r) => ({ raw: r ?? 0, formatted: { value: `${Number(r ?? 0).toFixed(3)}%`, unit: '' } }),
    formatTime: (ms) => ({ raw: ms ?? 0, formatted: { value: String(ms ?? 0), unit: 'ms' } }),
};

let lastQuery = null;
const stats = load('src/api/endpoints/stats.ts', {
    '@tanstack/react-query': {
        useQuery: (options) => {
            lastQuery = options;
            return { select: options?.select, data: undefined };
        },
    },
    '../client': { apiClient: { get: async () => [] } },
    '@/lib/utils': utils,
});

const row = (overrides = {}) => ({
    request_model_name: 'gpt-x',
    request_count: 3,
    request_success: 2,
    request_failed: 1,
    input_token: 10,
    output_token: 20,
    total_token: 30,
    total_cost: 0.5,
    cache_hit_token: 1,
    cache_input_token: 2,
    cache_write_token: 0,
    cache_hit_rate: 0.5,
    first_token_p90_ms: 120,
    avg_throughput: 42.55,
    avg_throughput_samples: 3,
    recent_actual_models: ['gpt-x'],
    ...overrides,
});

test('首字 P90：0 是无样本哨兵 → —；缺失/负数/NaN/Infinity 同样 —', () => {
    for (const bad of [0, undefined, null, -5, NaN, Infinity]) {
        assert.deepEqual(stats.formatFirstTokenP90(bad), DASH, `${String(bad)} 必须给 —`);
    }
});

test('首字 P90：正数原样交给既有格式器（单位/形状都不改）', () => {
    assert.deepEqual(stats.formatFirstTokenP90(120), utils.formatTime(120));
    assert.equal(stats.formatFirstTokenP90(120).formatted.unit, 'ms');
    assert.equal(stats.formatFirstTokenP90(1).raw, 1);
});

test('吞吐：样本 0/缺失/非数值或值非法 → --，绝不显示 0.0', () => {
    assert.equal(stats.formatAvgThroughput(12.34, 0), '--');
    assert.equal(stats.formatAvgThroughput(12.34, undefined), '--');
    assert.equal(stats.formatAvgThroughput(12.34, null), '--');
    assert.equal(stats.formatAvgThroughput(undefined, 3), '--');
    assert.equal(stats.formatAvgThroughput(NaN, 3), '--');
    assert.equal(stats.formatAvgThroughput(Infinity, 3), '--');
    assert.equal(stats.formatAvgThroughput(-1, 3), '--');
});

test('吞吐：有效样本→一位小数（不缩写成 K）；实测 0 且有样本 → 0.0 是真实值', () => {
    assert.equal(stats.formatAvgThroughput(42.55, 3), '42.6');
    assert.equal(stats.formatAvgThroughput(10453.2, 5), '10453.2');
    assert.equal(stats.formatAvgThroughput(0, 2), '0.0');
});

test('行映射：无样本时段 P90 与吞吐各自独立给占位，其余字段照直透传', () => {
    const empty = stats.formatModelRankRow(row({ first_token_p90_ms: 0, avg_throughput: 0, avg_throughput_samples: 0 }));
    assert.deepEqual(empty.first_token_p90_ms, DASH);
    assert.equal(empty.avg_throughput, '--');
    assert.equal(empty.model, 'gpt-x');
    assert.deepEqual(empty.request_count, utils.formatCount(3));
    assert.deepEqual(empty.request_success, utils.formatCount(2));
    assert.deepEqual(empty.request_failed, utils.formatCount(1));
    assert.deepEqual(empty.total_token, utils.formatCount(30));
    assert.deepEqual(empty.total_cost, utils.formatMoney(0.5));
    assert.deepEqual(empty.cache_hit_rate, utils.formatPercent(0.5));
    assert.deepEqual(empty.recent_actual_models, ['gpt-x']);

    const sampled = stats.formatModelRankRow(row());
    assert.deepEqual(sampled.first_token_p90_ms, utils.formatTime(120));
    assert.equal(sampled.avg_throughput, '42.6');

    // P90 与吞吐是两件独立的事：P90 有样本不代表吞吐有样本，反之亦然。
    const p90Only = stats.formatModelRankRow(row({ avg_throughput_samples: 0 }));
    assert.deepEqual(p90Only.first_token_p90_ms, utils.formatTime(120));
    assert.equal(p90Only.avg_throughput, '--');
});

test('行映射：字段整体缺失也不编数字（模型名 unknown、P90 —、吞吐 --）', () => {
    const bare = stats.formatModelRankRow({});
    assert.equal(bare.model, 'unknown');
    assert.deepEqual(bare.first_token_p90_ms, DASH);
    assert.equal(bare.avg_throughput, '--');
    assert.deepEqual(bare.request_count, utils.formatCount(0));
});

test('hook 的 select 真的走同一个映射（不是测试专用的旁路）', () => {
    const query = stats.useStatsModelRank();
    assert.equal(typeof lastQuery?.select, 'function', 'useStatsModelRank 必须带 select 映射');
    const data = [row({ first_token_p90_ms: 0, avg_throughput: 0, avg_throughput_samples: 0 })];
    assert.deepEqual(query.select(data), [stats.formatModelRankRow(data[0])]);
});
