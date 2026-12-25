// Run from web/: node --test tests/channel-revision-conflict.test.cjs
//
// Wave 3 Stage 1 B-lane regression: the channel edit dialog must pin the revision
// when editing opens, submit expected_revision, handle 428/409 by keeping the draft
// and never auto-retry, and quick write entry points must carry expected_revision.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');

const ROOT = path.join(__dirname, '..');
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');

test('channel edit pins revision on open and submits expected_revision', () => {
    const card = read('src/components/modules/channel/CardContent.tsx');
    assert.match(card, /const \[revisionAtEdit, setRevisionAtEdit\] = useState\(channel\.config_revision \?\? 0\)/);
    assert.match(card, /const req: UpdateChannelRequest = \{ id: channel\.id, expected_revision: revisionAtEdit,/);
    assert.match(card, /setRevisionAtEdit\(channel\.config_revision \?\? 0\)/);
});

test('428/409 conflict keeps the draft and does not auto-retry', () => {
    const card = read('src/components/modules/channel/CardContent.tsx');
    assert.match(card, /err\?\.code === 409 \|\| err\?\.code === 428/);
    assert.match(card, /channel_revision_conflict/);
    assert.match(card, /setRevisionConflict\(/);
    assert.match(card, /onSuccess: \(\) => \{[\s\S]*setIsEditing\(false\)/);
    const onError = card.slice(card.indexOf('onError: (error) => {'), card.indexOf('});', card.indexOf('onError: (error) => {')));
    assert.doesNotMatch(onError, /updateChannel\.mutate|setFormData|setIsEditing\(false\)/,
        'conflict handler must keep the draft and never automatically retry');
});

test('quick enable, probe toggle, redact card and key paste carry expected_revision', () => {
    assert.match(read('src/components/modules/channel/Card.tsx'), /expected_revision: channel\.config_revision \?\? 0/);
    assert.match(read('src/components/modules/channel/ChannelProbeToggle.tsx'), /expected_revision: channel\.config_revision \?\? 0/);
    assert.match(read('src/components/modules/redact/ChannelRedactCard.tsx'), /expected_revision: raw\.config_revision \?\? 0/);
    assert.match(read('src/components/modules/channel/createPayload.ts'), /expected_revision: existing\.config_revision \?\? 0/);
    assert.match(read('src/api/endpoints/channel/hooks/types.ts'), /expected_revision: number;/);
    assert.match(read('src/api/endpoints/channel/hooks/list.ts'), /config_revision: item\.config_revision \?\? 0/);
});

const { load } = require('./load-typescript.cjs');

function makeCardHarness() {
    const slots = [];
    const writes = [];
    const closed = [];
    const effects = [];
    const jsx = (type, props) => ({ type, props });
    const noop = () => {};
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
        react,
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_, name) => name }),
        'next-intl': { useTranslations: () => (name) => name },
        '@/api/error-message': { getApiErrorMessage: (error, fallback) => error?.message || fallback || 'error' },
        '@/api/endpoints/channel': {
            ...types,
            useUpdateChannel: () => ({ isPending: false, mutate: (req, callbacks) => writes.push({ req, callbacks }) }),
            useDeleteChannel: () => ({ isPending: false, mutate: noop }),
        },
        '@/api/endpoints/channel/hooks/types': types,
        '@/components/ui/morphing-dialog': {
            MorphingDialogTitle: 'Title', MorphingDialogDescription: 'Description', MorphingDialogClose: 'Close',
            useMorphingDialog: () => ({ setIsOpen: (open) => closed.push(open) }),
        },
        '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
        '@/hooks/useIsMobile': { useIsMobile: () => false },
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
    const nodes = (node) => Array.isArray(node) ? node.flatMap(nodes)
        : node && typeof node === 'object' ? [node, ...nodes(node.props?.children)] : [];
    const allText = (node) => Array.isArray(node) ? node.map(allText).join('')
        : typeof node === 'string' ? node : node?.props ? allText(node.props.children) : '';
    const form = (tree) => nodes(tree).find((node) => node.type === 'ChannelForm').props;
    const edit = (tree) => nodes(tree).find((node) => node.type === 'Button' && allText(node) === 'actions.edit').props.onClick();
    const render = (current) => {
        cursor = 0;
        const tree = CardContent({ channel: current, stats });
        for (const effect of effects.splice(0)) effect();
        return tree;
    };
    return {
        render, edit, form, writes,
        submit: (tree) => form(tree).onSubmit({ preventDefault: noop }),
        cancel: (tree) => form(tree).onCancel(),
        alert: (tree) => allText(nodes(tree).find((item) => item.props?.role === 'alert')),
        change: (tree, patch) => form(tree).onFormDataChange({ ...form(tree).formData, ...patch }),
    };
}

function channelFixture(over = {}) {
    return {
        id: 42, config_revision: 1, name: 'old-name', type: 0, enabled: true,
        priority: 1, max_concurrent: 0, rpm_limit: 0, tpm_limit: 0,
        queue_size: 0, queue_timeout_ms: 0, race_mode: false, race_key_concurrency: 2, race_delay_ms: 0,
        key_select_strategy: 0, disable_circuit_breaker: false, circuit_mode: 'standard', max_rest_seconds: 0,
        probe_enabled: false, probe_daily_cap: 0, probe_max_failures: 0, probe_model: '',
        base_urls: [{ url: 'https://old.example', delay: 0 }], custom_header: [],
        channel_proxy: '', param_override: '', match_regex: '',
        keys: [{ id: 7, channel_id: 42, enabled: true, channel_key: 'old-key', remark: '', status_code: 0, last_use_time_stamp: 0, total_cost: 0 }],
        model: 'old-model', custom_model: '', discovered_models: [], selected_models: ['old-model'],
        anthropic_context_1m: false, thinking_to_content: false, capabilities: [], proxy: false,
        openai_chat_path: '', openai_models_path: '', openai_embeddings_path: '', openai_images_path: '',
        model_mapping: {}, model_mapping_alias_only: [], access_plan_ids: [],
        cloak: { mode: 'auto', profile_id: 0, shape: '' }, ...over,
    };
}

test('409 cancel + reopen reloads the full new baseline and submits only new-revision payload', () => {
    const h = makeCardHarness();
    const oldChannel = channelFixture({ config_revision: 1, name: 'old-name', priority: 1 });
    let tree = h.render(oldChannel);
    h.edit(tree);
    tree = h.render(oldChannel);
    h.change(tree, { name: 'stale-draft', priority: 99 });
    tree = h.render(oldChannel);
    h.submit(tree);
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].req.expected_revision, 1);
    assert.equal(h.writes[0].req.name, 'stale-draft');
    // Conflict keeps the draft and pinned revision; no auto retry.
    h.writes[0].callbacks.onError({ code: 409, details: { error_code: 'channel_revision_conflict' } });
    tree = h.render(oldChannel);
    assert.match(h.alert(tree), /重新打开|修改/);

    // Another administrator saved a new revision with new baseline fields.
    const newChannel = channelFixture({
        config_revision: 2, name: 'remote-new-name', priority: 7,
        base_urls: [{ url: 'https://remote.example', delay: 0 }],
        keys: [{ id: 9, channel_id: 42, enabled: true, channel_key: 'remote-key', remark: 'remote', status_code: 0, last_use_time_stamp: 0, total_cost: 0 }],
        model: 'remote-model', selected_models: ['remote-model'],
    });
    tree = h.render(newChannel);
    h.cancel(tree);
    tree = h.render(newChannel);
    h.edit(tree);
    tree = h.render(newChannel);
    assert.equal(h.form(tree).formData.name, 'remote-new-name', 'reopen must replace the stale draft name');
    assert.equal(h.form(tree).formData.priority, 7, 'reopen must replace the stale draft priority');
    assert.equal(h.form(tree).formData.base_urls[0].url, 'https://remote.example');
    assert.equal(h.form(tree).formData.keys[0].channel_key, 'remote-key');

    // Saving without edits sends only id + the new expected_revision: no stale draft fields.
    h.submit(tree);
    assert.deepEqual(h.writes[1].req, { id: 42, expected_revision: 2 });

    // Editing one field after reopen diffs against the new baseline and pins revision 2.
    h.change(tree, { name: 'my-edit' });
    tree = h.render(newChannel);
    h.submit(tree);
    assert.deepEqual(h.writes[2].req, { id: 42, expected_revision: 2, name: 'my-edit' });
});
