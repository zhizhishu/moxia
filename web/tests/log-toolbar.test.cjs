const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');
const { testIntl } = require('./read-split-source.cjs');
const jsx = (type, props, key) => ({ type, props, key });
const widgets = new Proxy({}, { get: (_, name) => String(name) });
const root = 'src/components/modules/log/';
const mocks = {
    react: { useMemo: f => f(), useState: initial => [initial, () => {}] },
    'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
    'next-intl': testIntl, 'lucide-react': widgets,
    '@/lib/log-export': { formatBytes: String }, '@/lib/utils': { cn: (...x) => x.filter(Boolean).join(' ') },
    '@/lib/log-live-buffer': { pendingUnreadLabel: String }, './Item': widgets, './ExactRequest': widgets,
    '@/components/common/VirtualizedGrid': widgets, '@/components/common/PageWrapper': widgets,
    '@/components/ui/calendar': widgets, '@/components/ui/dialog': widgets, '@/components/ui/popover': widgets,
    '@/components/ui/button': widgets, '@/components/ui/badge': widgets, '@/components/ui/select': widgets,
    '@/components/ui/searchable-select': widgets, '@/components/animate-ui/components/animate/tooltip': widgets,
};
const { renderLogRequestPage } = load(root + 'log-request-page.tsx', mocks);
const t = testIntl.useTranslations('log');
function find(tree, match) {
    if (Array.isArray(tree)) return tree.flatMap(n => find(n, match));
    if (!tree?.props) return [];
    return [...(match(tree) ? [tree] : []), ...find(tree.props.children, match)];
}
const nodes = (tree, type) => find(tree, n => (n.type?.name || n.type) === type);
const render = n => n.type(n.props);
function mount(overrides = {}) {
    const events = [];
    const mark = key => value => events.push([key, value]);
    const state = {
        t, isAdmin: true, autoRefresh: { mode: 'live', pauseReason: null, setMode: mark('live') },
        users: [], apiKeysForSelectedUser: [], selectedUserID: 61, selectedAPIKeyID: 17,
        setSelectedUserID: mark('user'), setSelectedAPIKeyID: mark('key'), setRequestSource: mark('source'),
        setMismatchFilter: mark('echo'), mismatchFilter: 'all', selectedModel: 'example', setModelPickerOpen: mark('open'),
        handleSelectModel: mark('model'), selectedEndpoint: '', selectedProvider: '',
        activePills: [], searchKeyword: '', currentPage: 1, setCurrentPage: mark('page'), pageJumpInput: '',
        setPageJumpInput: mark('jump'), setDirectRequest: mark('direct'), setSearchKeyword: mark('search'),
        badgeCount: () => 10, severityFilter: 'all', setSeverityFilter: mark('status'),
        activeDateShortcut: 'last7Days', applyDateRangeShortcut: mark('date'), handleResetFilters: mark('reset'),
        hasPagination: true, canGoNextPage: true, canGoPrevPage: false, exportLogs: { isPending: false },
        handleExport: mark('export'), setSensitiveVisible: mark('visible'), isConnected: true, logs: [],
        ...overrides,
    };
    const page = renderLogRequestPage(state, null);
    const primary = find(page, n => n.props['data-log-filters'])[0];
    const controls = find(page, n => n.props['data-log-controls'])[0];
    return { events, primary, controls, page, sheet: nodes(page, 'Dialog')[0] };
}

test('desktop separates identities and remote model from the on-demand panel; mobile retains the complete role-specific block', () => {
    for (const isAdmin of [true, false]) {
        const { primary, controls, sheet, events } = mount({ isAdmin });
        const [main, other] = nodes(primary, 'LogFilterBar');
        assert.equal(main.props.group, 'primary');
        assert.equal(other.props.group, 'more');
        assert.equal(nodes(nodes(primary, 'PopoverContent')[0], 'LogFilterBar')[0], other);
        assert.equal(nodes(primary, 'input').length, 1);
        assert.equal(nodes(controls, 'LogFilterBar').length, 0);
        const regular = render(main);
        const ids = nodes(regular, 'LogHistoryIDPicker');
        assert.equal(ids.length, isAdmin ? 2 : 0);
        if (isAdmin) {
            assert.deepEqual(ids.map(n => render(n).props.value), ['61', '17']);
            assert.equal(render(ids[0]).props.options.at(-1).label, '#61', 'missing catalogue entry still selectable');
        }
        assert.deepEqual(nodes(regular, 'SearchableSelect').map(n => n.props.ariaLabel), [t('list.filters.model')]);
        const model = nodes(regular, 'SearchableSelect')[0].props;
        assert.ok(model.remoteSearch && model.allowCustomValue);
        model.onOpenChange(true);
        model.onValueChange('another');
        assert.deepEqual(events.splice(0), [['open', true], ['model', 'another']]);
        const more = render(other);
        assert.deepEqual(nodes(more, 'SearchableSelect').map(n => n.props.ariaLabel), [t('list.filters.endpoint'), t('list.filters.provider')]);
        const selects = nodes(more, 'Select');
        assert.equal(selects.length, isAdmin ? 2 : 1);
        selects[0].props.onValueChange('mcp');
        selects[0].props.onValueChange('all');
        assert.deepEqual(events.splice(0), [['source', 'mcp'], ['page', 1], ['source', undefined], ['page', 1]]);
        if (isAdmin) {
            selects[1].props.onValueChange('mismatch');
            assert.deepEqual(events.splice(0), [['echo', 'mismatch'], ['page', 1]]);
        }
        const phone = render(nodes(sheet, 'LogFilterBar')[0]);
        assert.equal(nodes(phone, 'LogHistoryIDPicker').length, ids.length);
        assert.equal(nodes(phone, 'SearchableSelect').length, 3);
        assert.equal(nodes(phone, 'Select').length, selects.length);
        for (const n of [...nodes(phone, 'SearchableSelect'), ...nodes(phone, 'SelectTrigger')]) assert.match(n.props.className, /min-h-11/);
        assert.equal(nodes(sheet, 'AutoRefreshControl').length, 0);
    }
});

test('actions stay outside filters: one live toggle, pause/freeze and failed count fallback keep the next page available', () => {
    const { page, controls, events } = mount({ countsError: true, totalPages: undefined, isLiveFrozen: true });
    assert.equal(nodes(page, 'AutoRefreshControl').length, 2, 'one per mutually exclusive breakpoint');
    assert.equal(nodes(controls, 'AutoRefreshControl').length, 1);
    assert.equal(nodes(controls, 'AutoRefreshStatus').length, 0, 'no second live label beside the switch');
    const live = render(nodes(controls, 'AutoRefreshControl')[0]);
    assert.equal(live.props['aria-pressed'], true);
    assert.equal(nodes(live, 'AutoRefreshStatus')[0].props.frozen, true);
    live.props.onClick();
    assert.deepEqual(events.splice(0), [['live', 'off'], ['page', 1]]);
    const next = nodes(controls, 'Button').find(n => n.props['aria-label'] === '下一页');
    assert.ok(!next.props.disabled);
    next.props.onClick();
    assert.equal(events.pop()[1](1), 2);
    assert.equal(nodes(controls, 'input')[0].props.disabled, true);
    assert.equal(find(page, n => n.props.role === 'alert').length, 1);
    nodes(controls, 'Button').find(n => n.props['aria-label'] === t('list.export')).props.onClick();
    assert.deepEqual(events.pop(), ['export', undefined]);
    const jumped = mount({ totalPages: 4, pageJumpInput: '3' });
    nodes(jumped.controls, 'input')[0].props.onKeyDown({ key: 'Enter' });
    assert.deepEqual(jumped.events, [['page', 3], ['jump', '']]);
    const interrupted = mount({ isConnected: false, streamError: new Error('disconnected') });
    assert.match(render(nodes(interrupted.controls, 'AutoRefreshControl')[0]).props.className, /destructive/);
});

test('active filters clear individually; exact lookup never rounds the id or replaces the current search', () => {
    let cleared = false;
    const { page, primary, controls, events } = mount({ hasActiveFilter: true, searchKeyword: 'old',
        activePills: [{ key: 'source', label: 'MCP', onClear: () => { cleared = true; } }] });
    const pill = render(nodes(page, 'FilterPill')[0]);
    nodes(pill, 'button')[0].props.onClick();
    assert.ok(cleared);
    const id = '9223372036854775807';
    let prevented = false;
    const paste = { clipboardData: { getData: () => `message (request id: ${id})` }, preventDefault() { prevented = true; } };
    nodes(primary, 'input')[0].props.onPaste(paste);
    assert.ok(prevented);
    assert.deepEqual(events.splice(0), [['direct', id]]);
    prevented = false;
    nodes(mount({ isAdmin: false }).primary, 'input')[0].props.onPaste(paste);
    assert.equal(prevented, false);
    nodes(controls, 'button').find(n => n.props.children === t('list.dateRanges.today')).props.onClick();
    assert.deepEqual(events.pop(), ['date', 'today']);
    nodes(controls, 'button').find(n => n.props['aria-label'] === `${t('list.filters.error')} 10`).props.onClick();
    assert.deepEqual(events, [['status', 'error'], ['page', 1]]);
});
