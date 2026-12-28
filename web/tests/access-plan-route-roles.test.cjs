// Synthetic canvas projections and rendered graph cards. No API, storage or timer.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const mod = 'src/components/modules/access-plan';
const aliases = { '@/lib/model-aliases': load('src/lib/model-aliases.ts') };
const { groupedRouteTargets } = load(mod + '/helpers.ts', aliases);
const { buildRouteFlow } = load(mod + '/build-route-flow.ts', aliases);
const { EMPTY_ROUTE_FILTERS, filterBoundRows, splitRouteRows, withChannelState } = load(mod + '/route-canvas-projection.ts');
const plan = { slug: 'demo', display_name: 'Demo', default_multiplier: 1.2, billing_rules: [{ model_name: 'example', multiplier: 1.5 }] };
const names = new Map([[1, 'Alpha'], [2, 'Bravo'], [3, 'Charlie'], [4, 'Delta'], [5, 'Echo'], [6, 'Foxtrot']]);
const target = (id, mode, priority, enabled = true) => ({
    id, channel_id: id, request_model: 'example', upstream_model: 'up-' + id, mode, priority, enabled, weight: 1,
});
function project(lines, { off = [], filters = {}, freeze = false } = {}) {
    const raw = groupedRouteTargets(lines);
    // Same shape as the editor's frozen projection: positions stop moving, current ranks do not.
    const rows = freeze ? raw.map((row) => ({
        ...row, targets: row.targets.slice().reverse(), ranks: row.targets.map((_, index) => row.targets.length - index),
    })) : raw;
    const channels = [...names.keys()].map((id) => ({ id, enabled: !off.includes(id) }));
    const { boundRows } = splitRouteRows(withChannelState(rows, channels));
    const visible = filterBoundRows(boundRows, { ...EMPTY_ROUTE_FILTERS, ...filters }, names);
    return buildRouteFlow(plan, visible, names, () => {}).nodes.filter((node) => node.type === 'target').map((node) => node.data);
}
const roles = (items) => Object.fromEntries(items.map(({ channelId, role }) => [channelId, role]));

test('configured failover skips disabled lines/channels; ties break on channel ID, not the frozen display position', () => {
    const lines = [target(4, 3, 2), target(3, 3, 1), target(2, 3, 1), target(1, 3, 1, false)];
    const all = project(lines, { off: [2], freeze: true });
    assert.deepEqual(all.map((item) => item.channelId), [4, 3, 2, 1]);
    assert.deepEqual(roles(all), { 1: 'disabled', 2: 'disabled', 3: 'primary', 4: 'backup' });
    assert.equal(lines[2].enabled, true, 'channel state must not modify a saved route or draft');
    assert.deepEqual(roles(project(lines)), { 1: 'disabled', 2: 'primary', 3: 'backup', 4: 'backup' });
    const filtered = project(lines, { off: [2], freeze: true, filters: { query: 'delta' } });
    assert.deepEqual(filtered.map(({ channelId, role, orderIndex }) => [channelId, role, orderIndex]), [[4, 'backup', 4]]);
});

test('plain round-robin ignores stored numbers and keeps hidden peers in the rotation', () => {
    const lines = [target(1, 1, 70), target(2, 1, 2), target(3, 1, 1, false)];
    assert.deepEqual(roles(project(lines)), { 1: 'primaryRotation', 2: 'primaryRotation', 3: 'disabled' });
    const narrowed = project(lines, { filters: { viewMode: 'channel', channelId: '2' } });
    assert.deepEqual(narrowed.map(({ role, priority }) => [role, priority]), [['primaryRotation', 1]]);
    assert.deepEqual(roles(project(lines, { off: [1] })), { 1: 'disabled', 2: 'primary', 3: 'disabled' });
});

test('tiered rotation keeps the highest enabled tier and distinguishes rotation at each fallback tier', () => {
    const lines = [target(1, 6, 10, false), target(2, 6, 7), target(3, 6, 7), target(4, 6, 4), target(5, 6, 4), target(6, 6, 1)];
    assert.deepEqual(roles(project(lines)), { 1: 'disabled', 2: 'primaryRotation', 3: 'primaryRotation', 4: 'backupRotation', 5: 'backupRotation', 6: 'backup' });
    assert.deepEqual(roles(project(lines, { filters: { query: 'up-5' } })), { 5: 'backupRotation' });
    assert.deepEqual(roles(project(lines, { off: [2, 3], filters: { viewMode: 'channel', channelId: '5' } })), { 5: 'primaryRotation' });
    assert.deepEqual(roles(project(lines, { off: [2, 3, 5] })), { 1: 'disabled', 2: 'disabled', 3: 'disabled', 4: 'primary', 5: 'disabled', 6: 'backup' });
});

test('a disabled-only tier has no primary, backup or rotating members', () => {
    for (const mode of [1, 3, 6]) {
        assert.deepEqual(roles(project([target(1, mode, 2, false), target(2, mode, 1)], { off: [2] })), { 1: 'disabled', 2: 'disabled' });
    }
});

function renderedText(node) {
    if (Array.isArray(node)) return node.map(renderedText).join('');
    if (node && typeof node === 'object') return renderedText(node.props?.children);
    return node == null || typeof node === 'boolean' ? '' : String(node);
}

test('target cards actually render the localized role, the effective multiplier alone and the full channel/model names', () => {
    const lines = [target(1, 6, 3), target(2, 6, 1), target(3, 6, 1)];
    const [item] = project(lines, { filters: { query: 'bravo' } });
    const jsx = (type, props) => ({ type, props });
    for (const [locale, expected] of [['en', 'Same-tier rotation'], ['zh_hans', '同级轮询'], ['zh_hant', '同級輪詢']]) {
        const messages = require('../public/locale/' + locale + '.json').accessPlan;
        const { flowNodeTypes } = load(mod + '/components/flow-cards.tsx', {
            ...aliases, react: { memo: (fn) => fn }, 'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
            '@xyflow/react': { Handle: 'Handle', Position: { Left: 'left', Right: 'right' } },
            'lucide-react': { PencilLine: 'Pencil' }, '@/components/ui/badge': { Badge: 'Badge' },
            '@/components/ui/button': { Button: 'Button' }, '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
            'next-intl': { useTranslations: (namespace) => {
                assert.equal(namespace, 'accessPlan');
                return (key) => {
                    const value = key.split('.').reduce((node, part) => node?.[part], messages);
                    assert.equal(typeof value, 'string', locale + ' lacks ' + key);
                    return value;
                };
            } },
        });
        const tree = flowNodeTypes.target({ data: item });
        const visible = renderedText(tree);
        assert.ok(visible.includes(expected));
        assert.doesNotMatch(visible, /备用|備用|主用|Backup|Primary/i);
        assert.ok(visible.includes(messages.routes.priorityLabel + ' 1'), 'actual tier stays visible with hidden peers');
        assert.ok(visible.includes('Bravo') && visible.includes('up-2'));
        const multiplierCell = tree.props.children.at(-1);
        assert.equal(renderedText(multiplierCell), '1.8×', 'route-specific rule × plan default; no billing or fallback prose');
        assert.doesNotMatch(visible, /接全部流量|all traffic/i);
        assert.equal(renderedText(flowNodeTypes.plan({ data: { slug: 'demo', name: 'Demo', multiplier: 1 } })), 'demoDemo1×');
    }
});
