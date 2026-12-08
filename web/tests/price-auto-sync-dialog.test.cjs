// Run from web/: node --test tests/price-auto-sync-dialog.test.cjs
// The price-interval input moved from a blur-save field on the price page into the
// 自动更新 dialog, which saves on its own button. These cover that save path: only
// changed settings are written, a failed save is visible and keeps the dialog open
// with the draft, and an invalid interval never reaches the wire.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

function find(node, pred, out = []) {
    if (Array.isArray(node)) { node.forEach((c) => find(c, pred, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (pred(node)) out.push(node);
    find(node.props?.children, pred, out);
    return out;
}
const text = (node) => {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(text).join('');
    return text(node.props?.children);
};
const widgets = (names) => Object.fromEntries(names.split(' ').map((n) => [n, n]));

function harness(status, { failWrites = false, failKeys = [] } = {}) {
    const writes = [];
    const notes = [];
    const closes = [];
    const slots = [];
    let cursor = 0;
    const effects = [];
    const react = {
        useState(initial) {
            const i = cursor++;
            if (i >= slots.length) slots[i] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[i];
            return [slot.value, (v) => { slot.value = typeof v === 'function' ? v(slot.value) : v; }];
        },
        useEffect(fn, deps) {
            const i = cursor++;
            if (!slots[i] || deps.some((d, j) => !Object.is(d, slots[i].deps[j]))) {
                slots[i] = { deps };
                effects.push(fn);
            }
        },
        useRef(initial) {
            const i = cursor++;
            if (!slots[i]) slots[i] = { current: initial };
            return slots[i];
        },
    };
    const { AutoSyncDialog } = load('src/components/modules/model/AutoSyncDialog.tsx', {
        react,
        '@tanstack/react-query': { useQueryClient: () => ({ invalidateQueries: async () => {} }) },
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/setting': {
            SettingKey: { PriceAutoSyncEnabled: 'price_auto_sync_enabled', PriceSyncHoldBigChange: 'price_sync_hold_big_change', ModelInfoUpdateInterval: 'model_info_update_interval' },
            useSetSetting: () => ({
                mutateAsync: async (v) => {
                    writes.push(v);
                    if (failWrites || failKeys.includes(v.key)) throw new Error('500');
                    return v;
                },
            }),
        },
        '@/api/error-message': { getApiErrorMessage: (error) => (error && error.message) || String(error) },
        '@/components/common/Toast': { toast: { success: (m) => notes.push(['success', m]), error: (m) => notes.push(['error', m]) } },
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogTitle'),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/input': widgets('Input'),
        '@/components/ui/switch': widgets('Switch'),
        './price-sync-ui': { Chip: 'Chip', Hint: 'Hint', useDayTime: () => () => '' },
        '@/lib/utils': { cn: (...a) => a.filter(Boolean).join(' ') },
        'lucide-react': new Proxy({}, { get: (_, k) => k }),
    });
    let tree;
    const props = { open: true, onOpenChange: (v) => closes.push(v), status };
    const h = {
        writes, notes, closes,
        // 轮询/重取会用一个新的 status 对象回来；草稿不能因此被重置。
        setStatus(next) { props.status = next; },
        async render() {
            cursor = 0; effects.length = 0;
            tree = AutoSyncDialog(props);
            for (const fn of effects.splice(0)) fn();
            await Promise.resolve(); await Promise.resolve();
            cursor = 0; effects.length = 0;
            tree = AutoSyncDialog(props);
            return tree;
        },
        switches: () => find(tree, (n) => n.type === 'Switch'),
        input: () => find(tree, (n) => n.type === 'Input')[0],
        button: (label) => find(tree, (n) => n.type === 'Button' && text(n).includes(label))[0],
    };
    return h;
}

const status = { auto_enabled: true, hold_big_change: true, interval_hours: 24, last_fetch_at: '', runs: [], held_pending: [] };
const flush = () => new Promise((r) => setTimeout(r, 0));

test('loads the stored values; the manual lock is always on and disabled', async () => {
    const h = harness(status);
    await h.render();
    const [enabled, locked, hold] = h.switches();
    assert.equal(enabled.props.checked, true);
    assert.equal(locked.props.checked, true);
    assert.equal(locked.props.disabled, true);
    assert.equal(hold.props.checked, true);
    assert.equal(String(h.input().props.value), '24');
});

test('save writes only the settings that changed, then closes', async () => {
    const h = harness(status);
    await h.render();
    h.switches()[2].props.onCheckedChange(false);
    h.input().props.onChange({ target: { value: '12' } });
    await h.render();
    h.button('save').props.onClick();
    await flush();
    assert.deepEqual(h.writes, [
        { key: 'price_sync_hold_big_change', value: 'false' },
        { key: 'model_info_update_interval', value: '12' },
    ]);
    assert.deepEqual(h.closes, [false]);
    assert.deepEqual(h.notes, [['success', 'saved']]);
});

test('a failed save toasts once, keeps the dialog open and the draft', async () => {
    const h = harness(status, { failWrites: true });
    await h.render();
    h.switches()[0].props.onCheckedChange(false);
    await h.render();
    h.button('save').props.onClick();
    await flush();
    assert.equal(h.notes.filter(([k]) => k === 'error').length, 1);
    assert.ok(!h.notes.some(([k]) => k === 'success'));
    assert.deepEqual(h.closes, []);
    await h.render();
    assert.equal(h.switches()[0].props.checked, false, 'draft kept');
});

test('an invalid interval never reaches the wire', async () => {
    const h = harness(status);
    await h.render();
    h.input().props.onChange({ target: { value: '0' } });
    await h.render();
    h.button('save').props.onClick();
    await flush();
    assert.deepEqual(h.writes, []);
    assert.deepEqual(h.notes, [['error', 'intervalInvalid']]);
});

// Track 6 A: a multi-key save must settle every write. Stopping at the first failure
// reported “failed” for settings that were never attempted and hid the real states.
test('a partial failure still writes every setting and reports per key', async () => {
    const h = harness({ ...status, hold_big_change: false }, { failKeys: ['price_sync_hold_big_change'] });
    await h.render();
    h.switches()[2].props.onCheckedChange(true);
    h.input().props.onChange({ target: { value: '12' } });
    await h.render();
    h.button('save').props.onClick();
    await flush();
    assert.deepEqual(h.writes, [
        { key: 'price_sync_hold_big_change', value: 'true' },
        { key: 'model_info_update_interval', value: '12' },
    ], 'the write that would have run after the failed one must still be attempted');
    assert.deepEqual(h.closes, [], 'a partial failure keeps the dialog open for retry');
    const errors = h.notes.filter(([kind]) => kind === 'error');
    assert.equal(errors.length, 1, 'one error toast per failed key');
    assert.ok(errors[0][1].includes('hold'), 'the error names the key that failed');
    assert.ok(!h.notes.some(([kind, message]) => kind === 'success' && message === 'saved'), 'never claim all-success');
    assert.ok(h.notes.some(([kind, message]) => kind === 'success' && message.includes('1/2')),
        'the keys that did land are reported too');
});

// Round-1 rework: a poll that ships a new status object must not reseed the draft.
test('a status poll while the dialog is open keeps the dirty draft', async () => {
    const h = harness(status);
    await h.render();
    h.switches()[2].props.onCheckedChange(false);
    h.input().props.onChange({ target: { value: '12' } });
    await h.render();
    h.setStatus({ ...status, hold_big_change: true, interval_hours: 24 });
    await h.render();
    assert.equal(h.switches()[2].props.checked, false, 'poll must not clobber the draft');
    assert.equal(String(h.input().props.value), '12');
});

test('a partially failed save leaves the failed key editable and retryable', async () => {
    const h = harness({ ...status, hold_big_change: false }, { failKeys: ['price_sync_hold_big_change'] });
    await h.render();
    h.switches()[2].props.onCheckedChange(true);
    await h.render();
    h.button('save').props.onClick();
    await flush();
    assert.deepEqual(h.closes, [], 'partial failure keeps the dialog open');
    await h.render();
    assert.equal(h.switches()[2].props.checked, true, 'the failed key keeps its draft');
    h.button('save').props.onClick();
    await flush();
    assert.equal(h.writes.filter((w) => w.key === 'price_sync_hold_big_change').length, 2,
        'retry must reach the wire again');
});

// Round-2 rework: before the first status response there is no baseline, so the dialog
// must not accept edits and must never write.
test('no status yet: controls and save stay disabled and nothing is written', async () => {
    const h = harness(undefined);
    await h.render();
    const [enabled, locked, hold] = h.switches();
    assert.equal(enabled.props.disabled, true);
    assert.equal(locked.props.disabled, true);
    assert.equal(hold.props.disabled, true);
    assert.equal(h.input().props.disabled, true);
    assert.equal(h.button('save').props.disabled, true);
    h.button('save').props.onClick();
    await flush();
    assert.deepEqual(h.writes, []);
    assert.deepEqual(h.closes, []);
});
