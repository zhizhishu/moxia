/* eslint-disable @typescript-eslint/no-require-imports */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

function harness() {
    let user = { id: 10, role: 'user' };
    const calls = [];
    const endpoint = load('src/api/endpoints/usage-report.ts', {
        '@tanstack/react-query': { useQuery: options => options },
        './user': { useAuthStore: selector => selector({ user }) },
        '../client': { apiClient: {
            get: async (...args) => { calls.push(args); return { rows: [], summary: {} }; },
            getBlob: async () => { throw new Error('export failed'); },
        } },
    });
    return { endpoint, calls, login: value => { user = value; } };
}

test('usage hook scopes its cache to identity and query and disables incomplete custom dates', async () => {
    const h = harness();
    const query = { range: '7d', group: 'user', user_id: undefined, model: '' };
    const alice = h.endpoint.useUsageReport(query);
    const aliceKeys = h.endpoint.useUsageReportKeys();
    assert.equal(alice.enabled, true);
    assert.deepEqual(await alice.queryFn({ signal: undefined }), { rows: [], summary: {} });
    assert.deepEqual(h.calls[0][1], { range: '7d', group: 'user' });
    h.login({ id: 20, role: 'user' });
    assert.notDeepEqual(h.endpoint.useUsageReport(query).queryKey, alice.queryKey);
    assert.notDeepEqual(h.endpoint.useUsageReportKeys().queryKey, aliceKeys.queryKey);
    h.login({ id: 10, role: 'admin' });
    assert.notDeepEqual(h.endpoint.useUsageReport(query).queryKey, alice.queryKey);
    assert.notDeepEqual(h.endpoint.useUsageReport({ ...query, group: 'model' }).queryKey, alice.queryKey);
    assert.equal(h.endpoint.useUsageReport({ range: 'custom', group: 'user' }).enabled, false);
    h.login(null);
    assert.equal(h.endpoint.useUsageReport(query).enabled, false);
    assert.equal(h.endpoint.useUsageReportKeys().enabled, false);
    await assert.rejects(h.endpoint.downloadUsageReport(query), /export failed/);
});

test('previous report is retained only for a ready query in the same identity and owner/key scope', () => {
    const h = harness();
    const q = { range: '7d', group: 'model', user_id: 3, api_key_id: 4 };
    const previous = h.endpoint.useUsageReport(q);
    const data = { rows: ['private'] };
    const retained = (next = q) => h.endpoint.useUsageReport(next).placeholderData(data, previous);
    assert.equal(retained({ ...q, range: 'today', group: 'day' }), data);
    assert.equal(retained({ ...q, user_id: 8 }), undefined);
    assert.equal(retained({ ...q, api_key_id: 9 }), undefined);
    assert.equal(retained({ ...q, range: 'custom' }), undefined);
    h.login({ id: 20, role: 'user' });
    assert.equal(retained(), undefined);
    h.login({ id: 10, role: 'admin' });
    assert.equal(retained(), undefined);
    h.login(null);
    assert.equal(retained(), undefined);
});

test('CSV download uses the authenticated blob endpoint and releases its object URL', async () => {
    const calls = [];
    const endpoint = load('src/api/endpoints/usage-report.ts', {
        '@tanstack/react-query': {}, './user': {},
        '../client': { apiClient: { getBlob: async path => { calls.push(path); return new Blob(['csv']); } } },
    });
    const oldDocument = global.document;
    const oldCreate = URL.createObjectURL;
    const oldRevoke = URL.revokeObjectURL;
    const anchor = { click: () => calls.push('clicked') };
    global.document = { createElement: () => anchor };
    URL.createObjectURL = () => 'blob:test';
    URL.revokeObjectURL = url => calls.push(url);
    try {
        await endpoint.downloadUsageReport({ range: 'today', group: 'apikey', api_key_id: 101, model: 'fake/model' });
        assert.equal(calls[0], '/api/v1/stats/usage-report.csv?range=today&group=apikey&api_key_id=101&model=fake%2Fmodel');
        assert.equal(anchor.download, 'usage-report.csv');
        assert.deepEqual(calls.slice(1), ['clicked', 'blob:test']);
    } finally {
        global.document = oldDocument;
        URL.createObjectURL = oldCreate;
        URL.revokeObjectURL = oldRevoke;
    }
});

function render(report, admin = false) {
    const React = require('react');
    const { renderToStaticMarkup } = require('react-dom/server');
    const wrap = ({ children }) => React.createElement('div', null, children);
    const ui = new Proxy({}, { get: () => wrap });
    const dashboard = load('src/components/modules/dashboard/model.ts');
    const queries = [];
    const { Usage, usageCacheRate, usageCostChart } = load('src/components/modules/usage.tsx', {
        'next-intl': { useTranslations: namespace => { assert.equal(namespace, 'usageReport'); return key => key; } },
        'lucide-react': ui, recharts: ui,
        '@/components/common/PageWrapper': ui,
        '@/components/ui/button': { Button: ({ children, ...props }) => React.createElement('button', props, children) },
        '@/components/ui/input': ui, '@/components/ui/select': ui, '@/components/ui/table': ui,
        '@/api/endpoints/user': { useAuthStore: selector => selector({ user: { id: 10, role: admin ? 'admin' : 'user' } }), useUserList: () => ({ data: [] }) },
        '@/api/endpoints/usage-report': { useUsageReport: q => { queries.push(q); return report; }, useUsageReportKeys: () => ({ data: [] }) },
        '@/components/modules/dashboard/model': dashboard,
        '@/components/modules/dashboard/parts': { Segmented: wrap, CostBar: wrap, Panel: wrap, SLICE_COLORS: ['1','2','3','4','5'], OTHERS_COLOR: 'gray' },
    });
    return { html: renderToStaticMarkup(React.createElement(Usage)), usageCacheRate, usageCostChart, queries };
}

test('usage renders real rows without a preview badge and reuses dashboard cache denominator', () => {
    const usage = { request_success: 3, request_failed: 1, input_token: 100, output_token: 20, cache_hit_token: 60, cache_write_token: 20, cache_input_token: 200, total_cost: 1.25 };
    const { html, usageCacheRate } = render({ data: { start: '2026-06-13', end: '2026-06-14', summary: usage, daily: [], rows: [{ id: '10', name: 'alice-live', usage, models: [] }] } });
    assert.match(html, /alice-live/);
    assert.match(html, /30\.0%/);
    assert.match(html, /\$1\.2500/);
    assert.doesNotMatch(html, /design preview|fake data/i);
    assert.doesNotMatch(html, /allUsers/);
    assert.equal(usageCacheRate({ ...usage, cache_hit_token: 0, cache_write_token: 0, cache_input_token: 0, input_token: 0 }), '—');
});

test('mobile usage cards replace the nine-column table below md and keep every metric', () => {
    const usage = { request_success: 3, request_failed: 1, input_token: 100, output_token: 20, cache_hit_token: 30, cache_write_token: 10, cache_input_token: 100, total_cost: 1 };
    const child = { id: 'm1', name: 'model-child', usage: { ...usage, total_cost: 0.5 }, models: [] };
    const { html } = render({ data: { start: '2026-06-13', end: '2026-06-14', group: 'user', summary: { ...usage, total_cost: 2 }, daily: [], rows: [{ id: '10', name: 'alice-mobile', usage, models: [child] }] } });
    assert.match(html, /data-usage-mobile="true"/);
    assert.match(html, /class="[^"]*md:hidden[^"]*"[^>]*data-usage-mobile|data-usage-mobile="true" class="[^"]*md:hidden/);
    assert.match(html, /data-usage-table="true"/);
    assert.match(html, /class="[^"]*hidden md:block[^"]*"[^>]*data-usage-table/);
    // 默认展开第一行（仅当不超过两行）：子模型在手机和桌面都能看到。
    assert.match(html, /aria-expanded="true"/);
    assert.match(html, /alice-mobile/);
    assert.match(html, /model-child/);
    assert.match(html, /50\.0%/);
    assert.match(html, /\$0\.5000/);
    assert.match(html, /min-h-11/);
    assert.doesNotMatch(html, /min-w-\[44rem\]/);
});

test('empty usage and request failures are explicit, with CSV disabled on failures', () => {
    const summary = { request_success: 0, request_failed: 0, input_token: 0, output_token: 0, cache_hit_token: 0, cache_write_token: 0, cache_input_token: 0, total_cost: 0, wait_time: 0 };
    const { html } = render({ data: { start: '2026-06-13', end: '2026-06-14', summary, daily: [], rows: [] } }, true);
    assert.match(html, /emptyUsage/);
    assert.match(html, /allUsers/);
    const error = render({ isError: true }).html;
    assert.match(error, /role="alert"/);
    assert.match(error, /loadError/);
    assert.match(error, /disabled=""/);
    assert.match(render({ isLoading: true }).html, /role="status"/);
});

test('five cost leaders have stable series; other models preserve each daily total', () => {
    const { usageCostChart, queries } = render({});
    assert.deepEqual(queries, [{ range: '7d', group: 'model' }]);
    const daily = [
        { date: '2026-06-01', models: { a: 2, b: 1, d: 4, e: 5, rest: 9, z: 2, 'a.b': 2 } },
        { date: '2026-06-02', models: { b: 12, 'a.b': 3, other: 1 } },
    ];
    const { chart, series } = usageCostChart(daily);
    assert.deepEqual(series.map(s => s.model), ['b', 'rest', 'a.b', 'e', 'd', null]);
    assert.equal(chart[0].rest, 4);
    assert.equal(chart[1].rest, 1);
    assert.equal(chart[1].m1, 0);
    chart.forEach((d, i) => assert.equal(series.reduce((sum, s) => sum + d[s.key], 0), Object.values(daily[i].models).reduce((a,b) => a+b, 0)));
    assert.deepEqual(usageCostChart([]), { series: [], chart: [] });
    assert.equal(usageCostChart([{ date: '2026-06-01', models: { a: 0 } }]).series.length, 1);
});

test('stale report is labelled and cannot export; retention uses stats dates and only warns for earlier days', () => {
    const usage = { request_success: 1, request_failed: 0, input_token: 1, output_token: 1, cache_hit_token: 0, cache_write_token: 0, cache_input_token: 0, total_cost: 4 };
    const row = { id: 'key', name: 'group-title', usage, models: [{ id: 'a', name: 'model-child', usage: { ...usage, total_cost: 1 }, models: [] }] };
    const data = { start: '2026-06-13', end: '2026-06-15', group: 'apikey', oldest_log_time: 1, oldest_log_date: '2026-06-14', summary: usage, daily: [], rows: [row] };
    const { html } = render({ data, isPlaceholderData: true });
    assert.match(html, /retainedFrom/);
    assert.match(html, /updating/);
    assert.match(html, /disabled=""[^>]*>.*?export<\/button>/);
    assert.match(html, /model-child/);
    assert.match(html, /25\.0%/);
    assert.doesNotMatch(render({ data: { ...data, group: 'model', oldest_log_date: data.start } }).html, /model-child|retainedFrom/);
    const two = render({ data: { ...data, rows: [row, { ...row, id: '0', name: '0', models: [{ ...row.models[0], name: 'closed-model' }] }] } }).html;
    assert.match(two, /unknownGroup/);
    assert.match(two, /model-child/);
    assert.doesNotMatch(two, /closed-model/);
    assert.doesNotMatch(render({ data: { ...data, rows: [row, { ...row, id: '2' }, { ...row, id: '3' }] } }).html, /model-child/);
});
