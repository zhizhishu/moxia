'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

/**
 * 「最近检测」的时间/结论标签回归。
 *
 * 旧实现两个坑：
 *  1. 非当天一律写「昨天」，前天/上周的记录都被说成昨天；
 *  2. 只要没有中/高风险就涂成绿色「没发现问题」，low、unknown、取消、跳过、
 *     批次里混着失败、hlwy 执行失败全被当成干净结论。
 *
 * 这里用真实的 queueJobBucket / hlwyJobBucket 走一遍这些边界。
 */

const labels = load('src/components/modules/model-audit/recent-audit-label.ts', {
    'lucide-react': new Proxy({}, { get: (_target, name) => String(name) }),
    // queue-model 只把端点类型用作类型；给个空替身也不影响行为，避免 loader 版本差异。
    '@/api/endpoints/model-audit': {},
});

const job = (over = {}) => ({
    id: 1,
    channel_id: 7,
    channel_name: '测试渠道',
    status: 'done',
    total: 1,
    finished: 1,
    probes: '',
    timeout_seconds: 0,
    trigger: 'manual',
    created_at: '2026-01-02T03:04:05Z',
    ...over,
});

const hlwy = (execution, over = {}) => job({
    kind: 'hlwy_compare',
    hlwy_summary: { execution, sufficiency: execution === 'complete' ? 'scorable' : 'insufficient', comparability: 'matched' },
    ...over,
});

test('same-day records keep the clock time', () => {
    const now = new Date(2026, 0, 10, 18, 30);
    assert.equal(labels.recentWhenLabel(new Date(2026, 0, 10, 9, 5).toISOString(), now), '09:05');
});

test('non-today records show the real date instead of yesterday', () => {
    const now = new Date(2026, 0, 10, 18, 30);
    assert.equal(labels.recentWhenLabel(new Date(2026, 0, 8, 9, 5).toISOString(), now), '1/8');
    assert.equal(labels.recentWhenLabel(new Date(2025, 11, 31, 9, 5).toISOString(), now), '2025/12/31');
    assert.equal(labels.recentWhenLabel(new Date(2026, 1, 2, 9, 5).toISOString(), now), '2/2');
    assert.equal(labels.recentWhenLabel(undefined, now), '');
    assert.equal(labels.recentWhenLabel('not-a-date', now), '');
});

test('only none is a clean green result', () => {
    const clean = labels.recentJobLabel(job({ single_verdict: 'none' }));
    assert.deepEqual([clean.status, clean.tone], ['没发现问题', 'ok']);
    const batch = labels.recentJobLabel(job({ verdict_counts: { none: 2 } }));
    assert.deepEqual([batch.status, batch.tone], ['没发现问题', 'ok']);
    // 没有可读结论（空 verdict / 脏数据）不能涂成绿色「已完成」。
    const empty = labels.recentJobLabel(job());
    assert.equal(empty.tone, 'ref');
    assert.equal(empty.status, '已完成');
});

test('low verdict and mixed low batches are small suspicions, never clean', () => {
    const single = labels.recentJobLabel(job({ single_verdict: 'low' }));
    assert.deepEqual([single.status, single.tone], ['有小疑点', 'warn']);
    // none 混着 low：不是「只有 none」，不能绿。
    const mixed = labels.recentJobLabel(job({ verdict_counts: { none: 1, low: 2 } }));
    assert.deepEqual([mixed.status, mixed.tone], ['有小疑点', 'warn']);
});

test('batch high / medium verdicts stay suspicious, batch failed stays failed', () => {
    const high = labels.recentJobLabel(job({ verdict_counts: { none: 1, high: 1 } }));
    assert.deepEqual([high.status, high.tone], ['有可疑点', 'warn']);
    const medium = labels.recentJobLabel(job({ single_verdict: 'medium' }));
    assert.deepEqual([medium.status, medium.tone], ['有可疑点', 'warn']);
    const failed = labels.recentJobLabel(job({ verdict_counts: { none: 1, failed: 1 } }));
    assert.deepEqual([failed.status, failed.tone], ['没测成', 'ref']);
    const singleFailed = labels.recentJobLabel(job({ single_status: 'failed' }));
    assert.deepEqual([singleFailed.status, singleFailed.tone], ['没测成', 'ref']);
});

test('unknown verdicts are data-insufficient, not clean', () => {
    const single = labels.recentJobLabel(job({ single_verdict: 'unknown' }));
    assert.deepEqual([single.status, single.tone], ['数据不够', 'ref']);
    const batch = labels.recentJobLabel(job({ verdict_counts: { none: 1, unknown: 1 } }));
    assert.deepEqual([batch.status, batch.tone], ['数据不够', 'ref']);
});

test('canceled and skipped rows are never green clean', () => {
    const canceled = labels.recentJobLabel(job({ status: 'canceled', single_status: 'skipped' }));
    assert.deepEqual([canceled.status, canceled.tone], ['已取消', 'ref']);
    const batchSkipped = labels.recentJobLabel(job({ verdict_counts: { skipped: 2 } }));
    assert.deepEqual([batchSkipped.status, batchSkipped.tone], ['已取消', 'ref']);
});

test('hlwy execution failures/stops are not green; completed comparison is neutral', () => {
    const failed = labels.recentJobLabel(hlwy('failed'));
    assert.deepEqual([failed.status, failed.tone], ['对照失败', 'ref']);
    const stopped = labels.recentJobLabel(hlwy('canceled'));
    assert.deepEqual([stopped.status, stopped.tone], ['对照已停止', 'ref']);
    const insufficient = labels.recentJobLabel(hlwy('complete', {
        hlwy_summary: { execution: 'complete', sufficiency: 'insufficient', comparability: 'matched' },
    }));
    assert.deepEqual([insufficient.status, insufficient.tone], ['样本不足', 'ref']);
    // 对照只比数字分布，完成 ≠ 没问题：不能显示绿色「没发现问题」。
    const complete = labels.recentJobLabel(hlwy('complete'));
    assert.deepEqual([complete.status, complete.tone], ['对照完成', 'ref']);
});

test('recent row keeps its title/subtitle and running progress', () => {
    const now = new Date(2026, 0, 10, 18, 30);
    const done = labels.recentJobLabel(job({
        single_model: 'gpt-test',
        single_verdict: 'medium',
        report_at: new Date(2026, 0, 3, 10, 0).toISOString(),
    }), now);
    assert.equal(done.title, 'gpt-test');
    assert.equal(done.sub, '测试渠道 · 1/3');
    const running = labels.recentJobLabel(job({ status: 'running', total: 4, finished: 2 }), now);
    assert.deepEqual([running.tone, running.status], ['run', '2/4']);
    assert.equal(running.sub, '');
});
