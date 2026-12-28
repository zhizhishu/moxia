'use strict';

// Node component tests. Only the update boundary is captured; nothing contacts a server.
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const {
    ChannelType: T, apiChannelTypes, commonMocks, hooks, formHarness, savedChannel,
    find, text, widgets, noop,
} = require('./channel-test-harness.test.cjs');

const root = 'src/components/modules/channel/';
const { normalizeBaseUrlForChannelType } = load(root + 'form/helpers.ts', {
    '@/api/endpoints/channel': { ChannelType: T },
});
const { mappingExposure } = load(root + 'form/model-mapping.ts');
const base = 'fixture-core', extra = 'fixture-secondary', candidate = 'fixture-candidate';
const client = 'menu-alpha', renamed = 'menu-beta';
const initial = (over = {}) => savedChannel({
    type: T.OpenAIResponse, config_revision: 11, model: base, custom_model: extra,
    selected_models: [base], discovered_models: [candidate, base],
    model_mapping: { [client]: base }, model_mapping_alias_only: [client],
    id: 17, base_urls: [{ url: 'https://fixture.invalid', delay: 0 }],
    keys: [], custom_header: [], ...over,
});
const only = (tree, predicate) => {
    const matches = find(tree, predicate);
    assert.equal(matches.length, 1, 'expected one matching control');
    return matches[0];
};
const select = (tree) => only(tree, n => n.type === 'Select' &&
    find(n, c => c.type === 'SelectTrigger' && c.props.id === 'channel-type').length === 1);
function switchTo(tree, type) {
    const field = select(tree);
    assert.equal(field.props.disabled, false);
    only(field, n => n.type === 'SelectItem' && n.props.value === String(type));
    field.props.onValueChange(String(type));
}
const editor = tree => only(tree, n => n.type?.name === 'ModelMappingEditor');
const editorView = tree => { const e = editor(tree); return e.type(e.props); };
const selected = tree => only(tree, n => n.type?.name === 'EnabledModelsToolbar').props.models;
const rowLabels = tree => editor(tree).props.rows.map(r => [r.client, r.upstream, r.aliasOnly]);

test('each existing protocol round-trips without rewriting catalog fields or an unfinished mapping row', () => {
    const protocols = [T.OpenAIChat, T.OpenAIResponse, T.Anthropic, T.Gemini, T.OpenAIEmbedding,
        T.CustomOpenAIChat, T.SystemOne, T.OpenAIDecisions, T.OpenAIModeration];
    const dedicated = new Set([T.OpenAIEmbedding, T.SystemOne, T.OpenAIDecisions, T.OpenAIModeration]);
    const h = formHarness(initial({ keys: [{ enabled: true, channel_key: '' }] }));
    const render = () => h.render();
    const v = (tree) => editorView(tree);
    only(v(render()), n => n.type === 'Button' && text(n) === 'modelMappingAdd').props.onClick();
    const names = find(v(render()), n => n.type === 'Input' && n.props['aria-label'] === 'modelMappingClientName');
    assert.equal(names.length, 2);
    names[1].props.onChange({ target: { value: 'still-typing' } });
    const ids = editor(render()).props.rows.map(r => r.id);
    const expectedRows = [[client, base, true], ['still-typing', '', false]];
    for (const other of protocols) {
        const before = h.toasts.length;
        for (const type of [other, T.OpenAIResponse]) {
            switchTo(render(), type);
            const tree = render(), d = h.props.formData;
            assert.equal(select(tree).props.value, String(type));
            assert.deepEqual([d.model, d.custom_model, d.selected_models, d.discovered_models],
                [base, extra, [base], [candidate, base]]);
            assert.deepEqual(selected(tree), [base], 'CSV and fetched candidates cannot replace an explicit selection');
            assert.deepEqual(rowLabels(tree), expectedRows);
            assert.deepEqual(editor(tree).props.rows.map(r => r.id), ids);
            assert.deepEqual(d.model_mapping, { [client]: base });
            assert.deepEqual(d.model_mapping_alias_only, [client]);
        }
        const notices = h.toasts.slice(before).map(x => [x.kind, x.message]);
        const warning = ['warning', 'checkModelsAfterProtocolChange'];
        assert.deepEqual(notices, dedicated.has(other) ? [warning, warning] : []);
    }
    assert.equal(h.writes.length, 0);
});

// Real CardContent edit-entry, diff, submit, success-close and reopen; the
// child uses the real ChannelForm in the project's existing form harness.
// Only the server-side patch store is synthetic. No database/browser coverage.
function card(seed = initial()) {
    const h = hooks(), writes = [], closes = [];
    let channel = structuredClone(seed), child;
    const { CardContent } = load(root + 'CardContent.tsx', {
        ...commonMocks, react: h.react,
        '@/api/error-message': { getApiErrorMessage: (_error, fallback) => fallback },
        '@/api/endpoints/channel': {
            ...apiChannelTypes,
            useUpdateChannel: () => ({ isPending: false, mutate: (req, cb) => writes.push({ req, cb }) }),
            useDeleteChannel: () => ({ isPending: false, mutate: () => assert.fail('unexpected delete') }),
        },
        '@/components/ui/morphing-dialog': {
            ...widgets('MorphingDialogTitle MorphingDialogDescription MorphingDialogClose'),
            useMorphingDialog: () => ({ setIsOpen: value => closes.push(value) }),
        },
        './Form': { ChannelForm: 'ChannelForm', normalizeBaseUrlForChannelType },
        './ChannelDetailBaseUrls': widgets('ChannelDetailBaseUrls'),
        './ChannelDetailMetrics': widgets('ChannelDetailMetrics'),
        './audit/ModelAuditList': widgets('ModelAuditList'),
        './CircuitList': widgets('CircuitList'),
        './ChannelProbeToggle': widgets('ChannelProbeToggle'),
        './ProbeHistoryList': widgets('ProbeHistoryList'),
        '@/components/common/SafeText': widgets('MonoSafeText SafeText'),
        '../../ui/slide-confirm': widgets('SlideConfirm'),
        '../../ui/number-ticker': widgets('NumberTicker'),
    });
    const stats = { wait_time: { formatted: { value: '0', unit: 'ms' } } };
    const render = () => h.render(() => CardContent({ channel, stats }));
    const props = () => only(render(), n => n.type === 'ChannelForm').props;
    const tree = () => { Object.assign(child.props, props()); return child.render(); };
    return {
        open() {
            only(render(), n => n.type === 'Button' && text(n) === 'actions.edit').props.onClick();
            child = formHarness(props().formData);
            return tree();
        },
        tree, props,
        replaceSnapshot(latest) {
            assert.equal(latest.id, channel.id);
            assert.ok(latest.config_revision > channel.config_revision);
            channel = structuredClone(latest);
        },
        save() {
            const n = writes.length, c = closes.length;
            props().onSubmit({ preventDefault: noop });
            assert.equal(writes.length, n + 1, 'save must reach the update boundary exactly once');
            const { req, cb } = writes[n];
            assert.equal(req.id, channel.id);
            assert.equal(req.expected_revision, channel.config_revision);
            const { id, expected_revision, ...patch } = req;
            channel = { ...structuredClone(channel), ...structuredClone(patch), config_revision: expected_revision + 1 };
            cb.onSuccess();
            assert.deepEqual(closes.slice(c), [false], 'successful save closes the editor');
            return patch;
        },
    };
}

test('save one protocol change, reopen from the patch, then rename and explicitly clear a mapping', () => {
    const h = card();
    switchTo(h.open(), T.OpenAIDecisions);
    assert.deepEqual(h.save(), { type: T.OpenAIDecisions, base_urls: initial().base_urls });
    let tree = h.open();
    assert.equal(select(tree).props.value, String(T.OpenAIDecisions));
    assert.deepEqual(selected(tree), [base]);
    assert.deepEqual(rowLabels(tree), [[client, base, true]]);
    const rename = only(editorView(tree), n => n.type === 'Input' && n.props['aria-label'] === 'modelMappingClientName');
    rename.props.onChange({ target: { value: renamed } });
    // Editing the alias must survive switching back before submit.
    switchTo(h.tree(), T.OpenAIResponse);
    assert.deepEqual(h.save(), { type: T.OpenAIResponse, base_urls: initial().base_urls,
        model_mapping: { [renamed]: base }, model_mapping_alias_only: [renamed] });
    tree = h.open();
    assert.equal(select(tree).props.value, String(T.OpenAIResponse));
    assert.deepEqual(selected(tree), [base]);
    assert.deepEqual(rowLabels(tree), [[renamed, base, true]]);
    assert.deepEqual(mappingExposure(selected(tree), h.props().formData),
        { aliases: [renamed], visible: [renamed], hidden: [base] });
    only(editorView(tree), n => n.props?.['aria-label'] === 'mapRemove').props.onClick();
    assert.deepEqual(h.save(), { model_mapping: {}, model_mapping_alias_only: [] });
    tree = h.open();
    assert.deepEqual(rowLabels(tree), []);
    assert.deepEqual(selected(tree), [base]);
    assert.deepEqual(h.save(), {}, 'untouched edit does not send a destructive clear');
});

test('legacy CSV fallback survives a save; only explicit candidate selection promotes it', () => {
    const h = card(initial({ selected_models: [], type: T.Anthropic }));
    let tree = h.open();
    assert.deepEqual(selected(tree), [base, extra]);
    switchTo(tree, T.OpenAIResponse);
    assert.deepEqual(h.save(), { type: T.OpenAIResponse, base_urls: initial().base_urls });
    tree = h.open();
    assert.deepEqual(h.props().formData.selected_models, []);
    assert.deepEqual(selected(tree), [base, extra]);
    const chip = only(tree, n => n.type === 'button' && n.props['data-fetched-model'] === candidate);
    assert.equal(chip.props.disabled, false);
    chip.props.onClick();
    assert.deepEqual(h.save(), { model: [base, extra, candidate].join(','), custom_model: '',
        selected_models: [base, extra, candidate] });
    tree = h.open();
    assert.deepEqual(selected(tree), [base, extra, candidate]);
    assert.deepEqual(rowLabels(tree), [[client, base, true]]);
    assert.deepEqual(h.props().formData.discovered_models, [candidate, base]);
    assert.deepEqual(h.save(), {});
});

test('reopen uses the newer list snapshot, not the last submitted alias/selection', () => {
    const h = card();
    switchTo(h.open(), T.Gemini);
    assert.deepEqual(h.save(), { type: T.Gemini, base_urls: initial().base_urls });
    h.replaceSnapshot(initial({
        config_revision: 21, type: T.OpenAIChat, model: candidate, custom_model: '',
        selected_models: [candidate], model_mapping: { [renamed]: candidate },
        model_mapping_alias_only: [],
    }));
    const tree = h.open();
    assert.equal(select(tree).props.value, String(T.OpenAIChat));
    assert.deepEqual(selected(tree), [candidate]);
    assert.deepEqual(rowLabels(tree), [[renamed, candidate, false]]);
    assert.deepEqual(h.save(), {});
});
