const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const { LiveView } = load('src/api/endpoints/log/hooks/live-view.ts');
const feed = load('src/api/endpoints/log/hooks/request-state-feed.ts');
const frame = (kind, watermark, extra) => ({ kind, watermark, epoch: 'a', server_now_ms: 10000, ...extra });
const row = (row_version, sending, status = 'running') => ({ id: 4, row_version, sending, status });

test('snapshot publishes atomically; stale same-round row cannot overwrite sending/rescuable', () => {
    const view = new LiveView();
    assert.equal(view.accept(frame('reset', 1), 200), 'skip');
    view.accept(frame('snapshot', 2, { rows: [row(1, false)] }), 201);
    assert.equal(view.ready, false);
    view.accept(frame('ready', 3), 202);
    view.accept(frame('delta', 4, { rows: [{...row(3, true), rescuable: true}, row(2, false)] }), 203);
    const [v] = view.visible(203).rows;
    assert.deepEqual([v.sending, v.rescuable, v.row_version], [true, true, 3]);
    assert.equal(view.accept(frame('ready', 3), 204), 'skip');
    assert.equal(view.accept(frame('snapshot', 5, { rows: [row(2, false)] }), 205), 'gap');
    assert.equal(view.accept(frame('delta', 6), 206), 'gap');
    assert.equal(view.accept(frame('delta', 5, { epoch: 'b' }), 207), 'gap');
    const next = new LiveView();
    next.accept(frame('reset', 1, { epoch: 'b' }), 208);
    next.accept(frame('snapshot', 2, { epoch: 'b', rows: [row(1, false)] }), 209);
    next.accept(frame('ready', 3, { epoch: 'b' }), 210);
    assert.deepEqual(next.visible(210).rows, [row(1, false)]);
});

test('server anchor and monotonic elapsed time expire at the exact boundary; capacity gap removes only named rows', () => {
    const v = new LiveView();
    v.accept(frame('reset', 1), 400);
    v.accept(frame('snapshot', 2, { rows: [{...row(1, false, 'success'), expires_at: new Date(11000).toISOString()}, {...row(1, true), id: 8}] }), 400);
    v.accept(frame('ready', 3), 400);
    assert.equal(v.visible(1399).rows.length, 2);
    assert.deepEqual(v.visible(1400).rows.map(r => r.id), [8]);
    v.accept(frame('delta', 4, { evicted: [8] }), 1401);
    assert.equal(v.hasGap, true);
    assert.equal(v.visible(1401).rows.length, 0);
    assert.equal(v.accept(frame('delta', 5, { rows: Array(65).fill(row(1, true)) }), 1401), 'gap');
});

test('known zero-time first content is not confused with upstream-only usage', () => {
    assert.equal(feed.liveOutputView({ first_output_known: true }).firstOutputMs, 0);
    assert.deepEqual(feed.firstOutputView({ first_output_known: true }), { kind: 'value', ms: 0 });
    assert.equal(feed.liveOutputView({ output_token_source: 'upstream_partial' }).tokens, 0);
    assert.equal(feed.liveOutputView({ output_token_source: 'upstream_partial' }).firstOutputMs, null);
});

test('2000 terminal rows use the existing viewport without rendering every row', () => {
    const jsx = (type, props) => ({ type, props });
    const runtime = { jsx, jsxs: jsx, Fragment: 'fragment' };
    const viewport = {};
    const noop = () => {};
    const react = { useRef: () => ({ current: null }), useEffect: noop, useLayoutEffect: noop,
        useMemo: f => f(), useState: v => [typeof v === 'function' ? v() : v, noop] };
    let flat = 0;
    const { LiveActivityPanel } = load('src/components/modules/log/LiveActivityPanel.tsx', {
        react, 'react/jsx-runtime': runtime, 'next-intl': { useTranslations: () => k => k },
        './live-finished-list': { FinishedLiveList: 'finished-window' },
        './live-virtual-rows': { LIVE_VIRTUAL_THRESHOLD: 80 }, './live-state-row': {},
        './live-finished-row': { renderLiveFinishedRow() { flat++; } }, './live-intervention-row': {},
        'lucide-react': {}, '@/lib/utils': { cn: () => '' }, '@/components/ui/badge': {},
        '@/components/common/Toast': {}, '@/lib/log-auto-refresh': {},
        '@/api/endpoints/intervention': { useInterventionList: () => ({}), useAbortIntervention: noop,
            useAbortRunningRequest: noop, useRescueRunningRequest: noop, useRetryIntervention: noop },
    });
    const states = Array.from({ length: 2000 }, (_, id) => ({ id, status: 'success', finished_at: '2026-01-01' }));
    const tree = LiveActivityPanel({ isAdmin: false, enabled: true, requestStates: states, requestStateConnected: true,
        historyLogIDs: new Set(), fullPage: true, scrollElement: viewport });
    const find = (node, tag) => {
        if (!node || typeof node !== 'object') return;
        if (node.type === tag) return node;
        return [node.props?.children].flat(Infinity).map(n => find(n, tag)).find(Boolean);
    };
    const host = find(tree, 'finished-window');
    assert.equal(flat, 0);
    assert.equal(host.props.states.length, 2000);
    assert.equal(host.props.viewport, viewport);
    const { FinishedLiveList } = load('src/components/modules/log/live-finished-list.tsx', {
        react: { ...react, useState: () => [{ element: viewport, margin: 230 }, noop] },
        'react/jsx-runtime': runtime, './live-virtual-rows': { LiveVirtualRows: 'virtual' },
    });
    const window = find(FinishedLiveList(host.props), 'virtual');
    assert.equal(window.props.scrollElement, viewport);
    assert.equal(window.props.scrollMargin, 230);
});
