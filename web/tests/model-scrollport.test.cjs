// Run from web/: node --test tests/model-scrollport.test.cjs
// The model page stopped clipping its grid with rounded-t-3xl: the outer wrapper
// keeps overflow-hidden but drops the top radius, the price bar becomes shrink-0,
// and the grid scroller takes scrollClassName="rounded-none" instead. The
// VirtualizedGrid exposes the same scrollport and end-of-list behavior with
// and without a caller's style override.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');
const { createRuntime } = require('./hlwy-harness.cjs');

function find(node, pred, out = []) {
    if (Array.isArray(node)) { node.forEach((c) => find(c, pred, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (pred(node)) out.push(node);
    find(node.props?.children, pred, out);
    return out;
}

const reactHarness = (effects) => {
    const slots = [];
    let cursor = 0;
    return {
        useState(initial) {
            const i = cursor++;
            if (i >= slots.length) slots[i] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[i];
            return [slot.value, (v) => { slot.value = typeof v === 'function' ? v(slot.value) : v; }];
        },
        useEffect(fn) { effects.push(fn); cursor++; },
        useMemo(fn) { cursor++; return fn(); },
        useCallback(fn) { cursor++; return fn; },
        useRef(initial) { cursor++; return { current: initial }; },
    };
};

for (const itemCount of [8, 81]) {
    for (const scrollClassName of [undefined, 'caller-scroll-style']) {
        test(`VirtualizedGrid exposes one scrollport and reports reaching the end once (${itemCount} items, ${scrollClassName ?? 'default'})`, () => {
            const runtime = createRuntime();
            let options;
            let firstVisible = 0;
            let reached = 0;
            const { VirtualizedGrid } = load('src/components/common/VirtualizedGrid.tsx', {
                react: runtime.react,
                '@tanstack/react-virtual': {
                    useVirtualizer: (config) => {
                        options = config;
                        return {
                            getVirtualItems: () => [{ index: firstVisible, key: firstVisible, start: firstVisible * 100 }],
                            getTotalSize: () => config.count * 100,
                            measureElement: () => {},
                        };
                    },
                },
            });
            const scrollerRef = { current: null };
            const props = {
                items: Array.from({ length: itemCount }, (_, id) => ({ id })),
                columns: { default: 1 }, estimateItemHeight: 100,
                getItemKey: (item) => item.id, renderItem: (item) => String(item.id),
                scrollerRef, scrollClassName, reachEndEnabled: true, onReachEnd: () => reached++,
            };
            const render = () => runtime.render(VirtualizedGrid, props);
            const port = find(render(), (n) => typeof n.props?.ref === 'function')[0];
            const element = { clientWidth: 400, clientHeight: 200, scrollHeight: itemCount * 100, scrollTop: 0 };
            port.props.ref(element);
            assert.equal(scrollerRef.current, element);
            assert.equal(options.getScrollElement(), element);
            if (scrollClassName) assert.ok(port.props.className.split(/\s+/).includes(scrollClassName));
            const scroll = (atEnd) => {
                element.scrollTop = atEnd ? element.scrollHeight - element.clientHeight : 0;
                firstVisible = atEnd ? itemCount - 1 : 0;
                if (itemCount === 8) port.props.onScroll();
                else { render(); runtime.runEffects(); }
            };
            scroll(false);
            assert.equal(reached, 0);
            scroll(true);
            scroll(true);
            assert.equal(reached, 1, 'no repeated loads while resting at the bottom');
            scroll(false);
            scroll(true);
            assert.equal(reached, 2, 'leaving the bottom re-arms the next load');
            port.props.ref(null);
            assert.equal(scrollerRef.current, null);
        });
    }
}

test('model page: outer keeps overflow-hidden but drops rounded-t-3xl; price bar shrink-0; list flex-1 min-h-0; scroller rounded-none', () => {
    const effects = [];
    const model = { name: 'gpt-x', source: 'manual', input: 1, output: 2, cache_read: 0.5, cache_write: 0.25, per_call: 0 };
    const { Model } = load('src/components/modules/model/index.tsx', {
        react: reactHarness(effects),
        '@/api/endpoints/model': { useModelList: () => ({ data: [model] }) },
        '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: [] }) },
        './plan-pricing-bar': { PlanPricingBar: 'PlanPricingBar' },
        './Item': { ModelItem: (props) => ({ type: 'ModelItem', props }) },
        './PriceCatalog': { ModelPriceCatalog: 'ModelPriceCatalog' },
        '@/components/modules/toolbar': {
            useSearchStore: (sel) => sel({ getSearchTerm: () => '' }),
            useToolbarViewOptionsStore: (sel) => sel({ getLayout: () => 'grid', getSortOrder: () => 'asc', modelFilter: 'all' }),
        },
        '@/components/common/VirtualizedGrid': { VirtualizedGrid: 'VirtualizedGrid' },
        'next-intl': { useTranslations: () => (key) => key },
    });
    const tree = Model();
    const grid = find(tree, (n) => n.type === 'VirtualizedGrid')[0];
    assert.equal(grid.props.scrollClassName, 'rounded-none', 'model passes the square scroller override');

    const outer = find(tree, (n) => typeof n.props?.className === 'string' && n.props.className.includes('overflow-hidden'))[0];
    assert.ok(outer, 'outer wrapper with overflow-hidden exists');
    assert.ok(!outer.props.className.includes('rounded-t-3xl'), 'outer no longer clips the top radius');

    const priceBarWrapper = find(tree, (n) =>
        n.props?.children?.type === 'ModelPriceCatalog'
    )[0];
    assert.ok(priceBarWrapper, 'price bar has a dedicated wrapper');
    assert.ok(priceBarWrapper.props.className.includes('shrink-0'), 'price bar is shrink-0');

    const listWrapper = find(tree, (n) =>
        n.props?.children?.type === 'VirtualizedGrid'
    )[0];
    assert.ok(listWrapper.props.className.includes('flex-1') && listWrapper.props.className.includes('min-h-0'), 'list container is flex-1 min-h-0');
});
