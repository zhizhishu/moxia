'use strict';

// Track1 目标 C：pending 卡片的全局 FIFO 队列位置（queue_position）。
// Run from web: node --test tests/creative-queue-position.test.cjs

const test = require('node:test');
const assert = require('node:assert/strict');
const { testIntl } = require('./read-split-source.cjs');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findAll, squash, widgets } = require('./hlwy-harness.cjs');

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
        'next-intl': testIntl,
        './use-creative-clock': {useCreativeClock:()=>0,useCreativeForeground:()=>true},
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/switch': widgets('Switch'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/common/Toast': { toast: quiet },
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (ch) => ch.selected_models ?? [] },
        './MultiPicker': widgets('MultiPicker'),
        '@/api/endpoints/model-audit': {
            useCreativeControl:()=>({isPending:false}),
            useCreativeProgress:()=>({data:items,refetch:()=>{},dataUpdatedAt:0}),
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

test('pending positions distinguish next, number ahead and unknown', () => {
    const { creativeFailureText, creativeQueueText } = v6();
    const pending = (over) => creativeFailureText({ status: 'pending', kind: 'pelican', error: '', ...over });

    const unknown = pending({});
    const next = pending({ queue_position: 1 });
    assert.ok(unknown.trim() && next.trim());
    assert.notEqual(unknown, next);
    assert.doesNotMatch(unknown, /\d/);
    for (const position of [2, 5, 132]) {
        const label = pending({ queue_position: position });
        assert.deepEqual(label.match(/\d+/g), [String(position - 1)]);
        assert.notEqual(label, next);
    }
    for (const junk of [0, undefined, null, -1, 1.5, Number.NaN, '3']) {
        assert.equal(pending({ queue_position: junk }), unknown, `invalid position ${String(junk)}`);
    }
    // 只有 pending 用得上这段文案。
    assert.equal(creativeQueueText({ status: 'running', queue_position: 3 }), '');
    assert.equal(creativeQueueText({ status: 'done', queue_position: 1 }), '');
});

test('other states keep their copy even when a queue_position is around', () => {
    const { creativeFailureText } = v6();
    const text = (status, over = {}) => creativeFailureText({ status, kind: 'pelican', error: '', queue_position: 4, ...over });

    for (const status of ['running', 'timeout', 'invalid', 'failed']) {
        assert.ok(text(status).trim());
        assert.equal(text(status), text(status, { queue_position: undefined }));
    }
    assert.equal(text('done'), '');
    assert.match(text('invalid'), /SVG/i);
    assert.match(text('invalid', { kind: 'html' }), /HTML/i);
    for (const status of ['timeout', 'invalid', 'failed']) {
        const error = `upstream-${status}-503`;
        assert.ok(text(status, { error }).includes(error));
    }
});

test('pelican: pending cards show all three queue states in place', () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 3, active: 3, pinned: 0 }],
        items: [
            creative({ id: 1, model: 'has-ahead', status: 'pending', queue_position: 4 }),
            creative({ id: 2, model: 'next-item', status: 'pending', queue_position: 1 }),
            creative({ id: 3, model: 'unknown-position', status: 'pending' }),
        ],
    });
    const cards = findAll(p.render(), (node) => node.type === 'article').map(squash);
    const card = (model) => cards.find((body) => body.includes(model));
    const t = testIntl.useTranslations('modelAudit.pelican');
    const ahead = t('queueAhead', { count: 3 });
    const next = t('queueNext');
    assert.ok(ahead.includes('3'));
    assert.ok(card('has-ahead').includes(ahead));
    assert.ok(card('next-item').includes(next));
    const unknown = card('unknown-position');
    assert.ok(unknown.includes(t('pending')));
    assert.ok(!unknown.includes(next) && !unknown.includes(ahead));
});

test('queue positions arrive with the round, without extra polling or writes on pin', async () => {
    const calls = [];
    const items = [{ id: 3, queue_position: 4 }, { id: 4 }];
    const hooks = load(HOOKS, {
        '@tanstack/react-query': { useQuery: (opts) => opts, useMutation: (opts) => opts, useQueryClient: () => ({}) },
        '../client': { apiClient: {
            get: (url) => { calls.push(['GET', url]); return items; },
            post: (url, body) => calls.push(['POST', url, body]),
        } },
    });
    const round = hooks.useCreativeRound('r1');
    const result = await round.queryFn({});
    assert.deepEqual(result, items);
    assert.equal(round.refetchInterval, false);
    assert.equal(hooks.useCreativeRounds().refetchInterval, false);
    await hooks.usePinCreative().mutationFn({ ...result[0], pinned: true });
    assert.deepEqual(calls, [
        ['GET', '/api/v1/model-audit/creative/rounds/r1'],
        ['POST', '/api/v1/model-audit/creative/items/3/pin', { pinned: true }],
    ]);
});

test('only the visible selected round polls; no periodic GET after pause, failure or finish', () => {
    let options;
    const {useCreativeProgress} = load('src/api/endpoints/model-audit/hooks/creative-progress.ts',{
        '@tanstack/react-query':{useQuery:o=>(options=o)}, '../client':{apiClient:{}},
    });
    for(const [visible, status, error, expected] of [
        [true,'running',false,4],[true,'pending',false,4],[true,'retry_wait',false,4],[true,'paused',false,0],
        [true,'done',false,0],[true,'canceled',false,0],[false,'pending',false,0],[true,'pending',true,0],
    ]){
        useCreativeProgress('selected',visible);
        const ms=options.refetchInterval({state:{data:{items:[{status}]},status:error?'error':'success'}});
        const periodic=ms?Math.floor(10000/ms):0;
        assert.deepEqual(options.queryKey,['model-audit','creative','progress','selected']);
        assert.equal(options.refetchIntervalInBackground,false);
        assert.equal(periodic,expected);
        assert.equal(options.enabled,visible);
    }
});
