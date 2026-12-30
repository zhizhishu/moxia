const assert = require('node:assert/strict');
const { test } = require('node:test');
const { setImmediate } = require('node:timers/promises');
const { QueryClient, QueryObserver } = require('@tanstack/react-query');
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const { load } = require('./load-typescript.cjs');

test('only an open admin palette subscribes to channel polling; reopening reuses the list', async (t) => {
    const state = { open: false, role: 'admin' };
    const requests = [];
    const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity, retry: false } } });
    const rows = [{ id: 7, name: 'fixture-channel', stats: {} }];
    client.setQueryData(['channels', 'list'], rows);
    let query;
    const channel = load('src/api/endpoints/channel/hooks/list.ts', {
        '@tanstack/react-query': { useQuery(options) {
            query = options;
            // Disabled queries can still return cached administrator data.
            return { data: options.select(client.getQueryData(options.queryKey) ?? []) };
        } },
        '../client': { apiClient: { async get(url) { requests.push(url); return rows; } } },
        '@/lib/utils': { formatCount: String, formatMoney: String, formatTime: String },
        './types': { normalizePlanIds: () => [] },
    });
    const pass = ({ children }) => children;
    const { CommandPalette } = load('src/components/modules/command/command-palette.tsx', {
        '@radix-ui/react-dialog': {
            Root: pass, Portal: pass, Overlay: () => null, Content: pass, Title: pass, Description: pass,
        },
        'lucide-react': { Search: () => null },
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: () => '' },
        '@/components/modules/navbar/nav-store': { useNavStore: (select) => select({}) },
        '@/route/config': { routesForRole: () => [] },
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role: state.role } }) },
        '@/api/endpoints/channel': channel,
        '@/components/modules/toolbar': { useSearchStore: (select) => select({}) },
        '@/components/ui/button': {},
        './command-store': { useCommandStore: (select) => select(state) },
    });

    channel.useChannelList();
    const page = query;
    assert.deepEqual(page.queryKey, ['channels', 'list']);
    assert.equal(page.enabled, true);
    assert.equal(page.subscribed, true);
    assert.equal(page.refetchInterval, 30000);
    assert.equal(page.refetchOnMount, 'always');
    channel.useChannelList({ enabled: false });
    assert.equal(query.enabled, false);
    assert.equal(query.subscribed, true, 'cache-only consumers still track list updates');

    const observer = new QueryObserver(client, query);
    let unsubscribe;
    t.after(() => { unsubscribe?.(); client.clear(); });
    for (const [open, role, active, expectedRequests] of [
        [false, 'admin', false, 0], [true, 'admin', true, 1], [false, 'admin', false, 1],
        [true, 'admin', true, 2], [true, 'user', false, 2], [true, undefined, false, 2],
    ]) {
        Object.assign(state, { open, role });
        query = undefined;
        const html = renderToStaticMarkup(React.createElement(CommandPalette));
        assert.deepEqual(query.queryKey, page.queryKey);
        assert.equal(query.enabled, active);
        assert.equal(query.subscribed, active);
        assert.equal(query.refetchInterval, active ? 30000 : false);
        assert.equal(html.includes('#7 fixture-channel'), active);
        // Mirror the subscription switch in useQuery and let React Query decide when to fetch.
        unsubscribe?.();
        observer.setOptions(query);
        unsubscribe = query.subscribed ? observer.subscribe(() => {}) : undefined;
        await setImmediate();
        assert.equal(requests.length, expectedRequests);
        assert.equal(observer.getCurrentQuery().getObserversCount(), Number(active));
    }
    assert.deepEqual(requests, ['/api/v1/channel/list', '/api/v1/channel/list']);
    const pageObserver = new QueryObserver(client, page);
    unsubscribe = pageObserver.subscribe(() => {});
    await setImmediate();
    assert.equal(requests.length, 3, 'mounting the channel page still refetches the shared list');
});
