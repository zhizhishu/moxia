'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const snapshot = load('src/components/modules/channel/key-edit-snapshot.ts');
const noop = () => {};
const key = (id, extra = {}) => ({
    id, channel_id: 7, enabled: true, channel_key: `synthetic-${id}`,
    remark: '', status_code: 0, last_use_time_stamp: 0, total_cost: 0, ...extra,
});
const channel = (keys, extra = {}) => ({
    id: 7, name: 'Fixture', type: 0, priority: 0, max_concurrent: 0, rpm_limit: 0, tpm_limit: 0,
    queue_size: 0, queue_timeout_ms: 0, race_mode: false, race_key_concurrency: 2, race_delay_ms: 0,
    key_select_strategy: 0, enabled: true, base_urls: [{ url: 'https://upstream.example', delay: 0 }],
    custom_header: [], channel_proxy: '', param_override: '', keys, model: 'fixture', custom_model: '',
    discovered_models: [], selected_models: [], anthropic_context_1m: false, thinking_to_content: false,
    capabilities: [], proxy: false, match_regex: '', openai_chat_path: '', openai_models_path: '',
    openai_embeddings_path: '', openai_images_path: '', access_plan_ids: [], model_mapping: {},
    probe_enabled: false, probe_daily_cap: 0, probe_max_failures: 0, probe_model: '',
    cloak: { mode: 'auto', profile_id: 0, shape: '' }, ...extra,
});

function makeHarness(isMobile = false) {
    const slots = [], writes = [], closed = [], effects = [];
    const jsx = (type, props) => ({ type, props });
    let cursor = 0;
    const react = {
        useState(initial) {
            const i = cursor++;
            if (!(i in slots)) slots[i] = { value: typeof initial === 'function' ? initial() : initial };
            return [slots[i].value, (next) => { slots[i].value = typeof next === 'function' ? next(slots[i].value) : next; }];
        },
        useRef(initial) {
            const i = cursor++;
            if (!(i in slots)) slots[i] = { current: initial };
            return slots[i];
        },
        useEffect(fn, deps) {
            const i = cursor++;
            if (!(i in slots) || deps.some((value, index) => !Object.is(value, slots[i][index]))) {
                slots[i] = deps;
                effects.push(fn);
            }
        },
    };
    const types = load('src/api/endpoints/channel/hooks/types.ts');
    const { CardContent } = load('src/components/modules/channel/CardContent.tsx', {
        react, 'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_, name) => name }),
        'next-intl': { useTranslations: () => (name) => name },
        '@/api/endpoints/channel': {
            ...types, useUpdateChannel: () => ({ isPending: false, mutate: (req, callbacks) => writes.push({ req, callbacks }) }),
            useDeleteChannel: () => ({ isPending: false, mutate: noop }),
        },
        '@/api/endpoints/channel/hooks/types': types,
        '@/components/ui/morphing-dialog': {
            MorphingDialogTitle: 'Title', MorphingDialogDescription: 'Description', MorphingDialogClose: 'Close',
            useMorphingDialog: () => ({ setIsOpen: (open) => closed.push(open) }),
        },
        '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
        '@/hooks/useIsMobile': { useIsMobile: () => isMobile },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/badge': { Badge: 'Badge' },
        '@/components/common/SafeText': { MonoSafeText: 'MonoSafeText', SafeText: 'SafeText' },
        '@/lib/utils': { cn: (...parts) => parts.join(' '), formatMoney: () => ({ formatted: { value: '0', unit: '' } }) },
        '@/lib/model-aliases': load('src/lib/model-aliases.ts'),
        './ChannelDetailBaseUrls': { ChannelDetailBaseUrls: 'BaseUrls' },
        './ChannelDetailMetrics': { ChannelDetailMetrics: 'Metrics' },
        './Form': { ChannelForm: 'ChannelForm', normalizeBaseUrlForChannelType: (_, url) => url },
        './audit/ModelAuditList': { ModelAuditList: 'ModelAuditList' },
        './CircuitList': { CircuitList: 'CircuitList' },
        './ChannelProbeToggle': { ChannelProbeToggle: 'ChannelProbeToggle' },
        './ProbeHistoryList': { ProbeHistoryList: 'ProbeHistoryList' },
        '../../ui/slide-confirm': { SlideConfirm: 'SlideConfirm' },
        '../../ui/number-ticker': { NumberTicker: 'NumberTicker' },
    });
    const stats = { wait_time: { formatted: { value: '0', unit: 'ms' } } };
    function nodes(node) {
        if (Array.isArray(node)) return node.flatMap(nodes);
        return node && typeof node === 'object' ? [node, ...nodes(node.props?.children)] : [];
    }
    const allText = (node) => Array.isArray(node) ? node.map(allText).join('') : typeof node === 'string' ? node : node?.props ? allText(node.props.children) : '';
    const form = (tree) => nodes(tree).find((node) => node.type === 'ChannelForm').props;
    const edit = (tree) => nodes(tree).find((node) => node.type === 'Button' && allText(node) === 'actions.edit').props.onClick();
    const render = (current) => {
        cursor = 0;
        const tree = CardContent({ channel: current, stats });
        for (const effect of effects.splice(0)) effect();
        return tree;
    };
    const changeKeys = (tree, keys) => form(tree).onFormDataChange({ ...form(tree).formData, keys });
    const submit = (tree) => form(tree).onSubmit({ preventDefault: noop });
    const alert = (tree) => allText(nodes(tree).find((item) => item.props?.role === 'alert'));
    const mobileSave = (tree) => nodes(tree).find((item) => item.type === 'Button' && item.props.type === 'submit');
    return { render, edit, changeKeys, submit, form, alert, mobileSave, writes, closed };
}

test('actual card refreshes keys on every Edit, including the previously empty placeholder', () => {
    const h = makeHarness();
    const first = h.render(channel([]));
    assert.deepEqual(h.form(first).formData.keys, [{ enabled: true, channel_key: '', remark: '' }]);
    const updated = channel([key(11)]);
    h.edit(h.render(updated));
    const entered = h.render(updated);
    assert.deepEqual(h.form(entered).formData.keys.map((row) => row.id), [11]);
    h.submit(entered);
    assert.deepEqual(h.writes[0].req, { id: 7, expected_revision: 0 });
    h.form(entered).onCancel();
    const later = channel([key(11), key(12)]);
    h.edit(h.render(later));
    assert.deepEqual(h.form(h.render(later)).formData.keys.map((row) => row.id), [11, 12]);
});

test('actual card merges concurrent addition while preserving and diffing only the local edit baseline', () => {
    const h = makeHarness();
    const start = channel([key(11), key(12)]);
    h.edit(h.render(start));
    const entered = h.render(start);
    const rows = h.form(entered).formData.keys;
    const draft = [{ ...rows[0], remark: 'local note' }, { enabled: true, channel_key: 'synthetic-new', remark: '' }];
    h.changeKeys(entered, draft);
    const latest = channel([key(11, { status_code: 429, last_use_time_stamp: 22, total_cost: 9 }), key(12), key(13)]);
    const polled = h.render(latest);
    assert.deepEqual(h.form(polled).formData.keys, draft, 'poll must not override unsaved typing');
    h.submit(polled);
    assert.deepEqual(h.writes[0].req, {
        id: 7,
        expected_revision: 0,
        keys_to_add: [{ enabled: true, channel_key: 'synthetic-new', remark: '' }],
        keys_to_update: [{ id: 11, remark: 'local note' }],
        keys_to_delete: [12],
    });
    assert.equal(h.closed.length, 0, 'wait for successful response to close');
});

test('actual card blocks observed deletion/rotation/configuration conflict; cancel and reopen safely refreshes credentials', () => {
    for (const changedKeys of [[], [key(11, { channel_key: 'synthetic-rotation' })],
        [key(11, { enabled: false })], [key(11, { remark: 'other editor' })]]) {
        const h = makeHarness(true);
        const start = channel([key(11)]);
        h.edit(h.render(start));
        const entered = h.render(start);
        h.changeKeys(entered, [{ ...h.form(entered).formData.keys[0], channel_key: 'synthetic-local' }]);
        const latest = channel(changedKeys);
        const observed = h.render(latest);
        assert.match(h.alert(observed), /version_conflict/, 'polling exposes conflict before submission');
        h.submit(h.render(start)); // old props must not erase an observed conflict, even before the first submit
        h.submit(h.render(latest));
        assert.equal(h.writes.length, 0, 'no stale patch or partially saved channel fields');
        let blocked = h.render(latest);
        assert.match(h.alert(blocked), /sections\.keys.*version_conflict.*actions\.cancel.*actions\.edit/);
        assert.equal(h.form(blocked).isPending, true, 'desktop save disabled');
        assert.equal(h.mobileSave(blocked).props.disabled, true, 'mobile save disabled');
        assert.equal(h.form(blocked).formData.keys[0].channel_key, 'synthetic-local', 'do not silently replace draft');
        h.submit(h.render(start)); // even if polling happens to show the older version again
        assert.equal(h.writes.length, 0, 'must cancel and reopen after conflict');
        blocked = h.render(latest);
        h.form(blocked).onCancel();
        h.edit(h.render(latest));
        const reopened = h.render(latest);
        assert.equal(h.alert(reopened), '');
        assert.deepEqual(h.form(reopened).formData.keys.filter((row) => row.id).map((row) => row.channel_key), changedKeys.map((item) => item.channel_key));
        h.submit(reopened);
        assert.deepEqual(h.writes[0].req, { id: 7, expected_revision: 0 }, 'do not revive or overwrite a removed/rotated key');
    }
});

test('snapshot is independent of mutable props and mutable draft, and only configuration changes conflict', () => {
    const source = channel([key(11)]);
    const base = snapshot.captureKeyEditBase(source);
    const rows = snapshot.keyEditRows(base);
    rows[0].remark = 'edited';
    assert.equal(base.keys[0].remark, '');
    source.keys[0].total_cost = 123;
    assert.deepEqual(snapshot.keyEditPatch(base, rows, source), { conflict: false, patch: { keys_to_update: [{ id: 11, remark: 'edited' }] } });
    source.keys[0].channel_key = 'synthetic-new';
    assert.deepEqual(snapshot.keyEditPatch(base, rows, source), { conflict: true });
});

test('duplicates from concurrent additions, unknown IDs, and edited deletion after rotation are rejected', () => {
    const start = channel([key(11)]);
    const base = snapshot.captureKeyEditBase(start);
    const latest = channel([key(11), key(12)]);
    const rows = snapshot.keyEditRows(base);
    assert.deepEqual(snapshot.keyEditPatch(base, [...rows, { enabled: true, channel_key: 'synthetic-12' }], latest), { conflict: true });
    assert.deepEqual(snapshot.keyEditPatch(base, [{ ...rows[0], id: 12 }], latest), { conflict: true });
    assert.deepEqual(snapshot.keyEditPatch(base, [rows[0], rows[0]], latest), { conflict: true });
    assert.deepEqual(snapshot.keyEditPatch(base, [], channel([key(11, { channel_key: 'synthetic-rotation' })])), { conflict: true });
    assert.deepEqual(snapshot.keyEditPatch(base, rows, channel([key(11)], { id: 8 })), { conflict: true });
});

test('concurrent new keys from initially empty list are never a deletion candidate; exact explicit local updates remain', () => {
    const empty = snapshot.captureKeyEditBase(channel([]));
    assert.deepEqual(snapshot.keyEditPatch(empty, snapshot.keyEditRows(empty), channel([key(11)])), { conflict: false, patch: {} });
    const start = channel([key(11)]);
    const base = snapshot.captureKeyEditBase(start);
    const row = { ...snapshot.keyEditRows(base)[0], channel_key: 'synthetic-rotate', enabled: false, remark: 'new note' };
    assert.deepEqual(snapshot.keyEditPatch(base, [row], channel([key(11), key(12)])), {
        conflict: false, patch: { keys_to_update: [{ id: 11, enabled: false, remark: 'new note', channel_key: 'synthetic-rotate' }] },
    });
});
