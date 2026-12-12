'use strict';

// Track1 目标 C：pending 卡片的全局 FIFO 队列位置（queue_position）。
// Run from web: node --test tests/creative-queue-position.test.cjs

const test = require('node:test');
const assert = require('node:assert');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, squash, widgets } = require('./hlwy-harness.cjs');

const V6 = 'src/components/modules/model-audit/v6.ts';
const v6 = () => load(V6, {});
const HOOKS = 'src/api/endpoints/model-audit/hooks/creative.ts';

const creative = (over) => ({
    id: 1, round_id: 'r1', channel_id: 3, channel_name: 'mistral', model: 'deepseek-v4.1-flash', kind: 'pelican',
    prompt: 'Generate an SVG of a pelican riding a bicycle', format: 'svg', content: '<svg></svg>', raw: '```svg\n<svg></svg>\n```',
    status: 'done', error: '', duration_ms: 18000, input_tokens: 20, output_tokens: 1900, pinned: false,
    png_size: 0,
    created_at: new Date().toISOString(), ...over,
});

// 只装鹈鹕页真正要用的几块：q hooks 用桩数据，PNG 相关全部空转（本文件不测那个）。
function pelicanPage(options = {}) {
    const runtime = createRuntime();
    const items = options.items ?? [];
    const quiet = new Proxy({}, { get: () => () => {} });
    const { PelicanTest } = load('src/components/modules/model-audit/PelicanTest.tsx', {
        react: runtime.react,
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/common/Toast': { toast: quiet },
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (ch) => ch.selected_models ?? [] },
        './MultiPicker': widgets('MultiPicker'),
        '@/api/endpoints/model-audit': {
            useCreativeRounds: () => ({ data: options.rounds ?? [], isError: false, refetch: () => {} }),
            useCreativeRound: () => ({ data: items, isLoading: false, isError: false, refetch: () => {} }),
            useAuditBudget: () => ({ data: { used: 0, limit: 200, remaining: 200 } }),
            useCreateCreativeRound: () => ({ isPending: false, mutate: () => {} }),
            usePinCreative: () => ({ isPending: false, mutate: () => {} }),
            useDeleteCreative: () => ({ isPending: false, mutate: () => {} }),
            useClearUnpinnedCreatives: () => ({ isPending: false, mutate: () => {} }),
            uploadCreativePNG: async () => ({ stored: false }),
            fetchCreativePNG: async () => new Blob(['png']),
        },
        './creative-png': { rasterizeCreative: async () => null },
    });
    const channels = options.channels ?? [{ id: 3, name: 'mistral', enabled: true, type: 0, selected_models: ['m1'] }];
    return { render: () => runtime.render(PelicanTest, { channels }) };
}

test('pending copy: >1 says how many are ahead, 1 says it is next, missing falls back to the old line', () => {
    const { creativeFailureText, creativeQueueText } = v6();
    const pending = (over) => creativeFailureText({ status: 'pending', kind: 'pelican', error: '', ...over });

    assert.equal(pending({ queue_position: 2 }), '排队中（前面还有 1 张）');
    assert.equal(pending({ queue_position: 5 }), '排队中（前面还有 4 张）');
    assert.equal(pending({ queue_position: 1 }), '即将开始…');

    // 缺字段（老后端、刚入队还没算出来、并发被删）：还是原来那句，不自己编一个位置。
    assert.equal(pending({}), '排队中…');
    assert.equal(pending({ queue_position: 0 }), '排队中…');
    assert.equal(pending({ queue_position: undefined }), '排队中…');
    assert.equal(pending({ queue_position: null }), '排队中…');
    // 脏值一律当「没读到」：宁可不说位置，也不能说错位置。
    for (const junk of [-1, 1.5, Number.NaN, '3']) {
        assert.equal(pending({ queue_position: junk }), '排队中…', `junk position ${String(junk)} must fall back`);
    }
    // 只有 pending 用得上这段文案。
    assert.equal(creativeQueueText({ status: 'running', queue_position: 3 }), '');
    assert.equal(creativeQueueText({ status: 'done', queue_position: 1 }), '');
});

test('other states keep their copy even when a queue_position is around', () => {
    const { creativeFailureText } = v6();
    const text = (status, over = {}) => creativeFailureText({ status, kind: 'pelican', error: '', queue_position: 4, ...over });

    assert.equal(text('running'), '正在出图…');
    assert.equal(text('done'), '');
    assert.equal(text('timeout'), '超时了');
    assert.equal(text('timeout', { error: '超时（180 秒没出完）' }), '超时（180 秒没出完）');
    assert.equal(text('invalid'), '没返回合法 SVG');
    assert.equal(text('invalid', { kind: 'html' }), '没返回能用的 HTML');
    assert.equal(text('invalid', { error: '回复是空的' }), '回复是空的');
    assert.equal(text('failed'), '没出成');
    assert.equal(text('failed', { error: '上游 500' }), '没出成：上游 500');
});

test('pelican: pending cards show all three queue states in place', () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 3, active: 3, pinned: 0 }],
        items: [
            creative({ id: 1, status: 'pending', queue_position: 4 }),
            creative({ id: 2, status: 'pending', queue_position: 1 }),
            creative({ id: 3, status: 'pending' }),
        ],
    });
    const body = squash(p.render());
    assert.match(body, /排队中（前面还有 3 张）/, 'position 4 → three cards ahead');
    assert.match(body, /即将开始…/, 'position 1 → next in line');
    assert.match(body, /排队中…/, 'no position → the old line, unchanged');
});

test('the item type carries an optional queue_position and nothing else changed', () => {
    const src = readFileSync(path.join(__dirname, '..', HOOKS), 'utf8');
    // 位置是列表响应里带出来的只读字段，可选：老后端不返回它时前端照常跑。
    assert.match(src, /queue_position\?: number;/);
    // 它只出现在类型里：没有任何请求把它送回去（不因为一个展示字段多发一次请求）。
    assert.equal((src.match(/queue_position/g) || []).length, 1, 'queue_position is declared in the type only');
    // 轮询还是原来那两条：轮次里有进行中的 → 4 秒，这一轮里有 pending/running → 3 秒。
    assert.match(src, /data\?\.some\(\(round\) => round\.active > 0\) \? 4_000 : false/);
    assert.match(src, /data\?\.some\(\(item\) => item\.status === 'pending' \|\| item\.status === 'running'\) \? 3_000 : false/);
});
