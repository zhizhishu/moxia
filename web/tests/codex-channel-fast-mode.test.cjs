const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');
const { findAll, widgets } = require('./hlwy-harness.cjs');

const channel = 'src/components/modules/channel/';
const form = channel + 'form/';
// Import the production enum and the real helper implementation. Replace only the
// boundaries unrelated to Fast (network-backed data, widget presentation and
// other create-form fields), so every Fast assertion crosses production code.
const baseTypes = load('src/api/endpoints/channel/hooks/types.ts');
const { ChannelType } = baseTypes;
const enumMocks = {
    '@/api/endpoints/channel': { ChannelType },
    '@/api/endpoints/channel/hooks/types': { ChannelType },
};
const helpers = load(form + 'helpers.ts', enumMocks);
const { normalizeCloakFastMode, buildChannelCloakPayload } = helpers;
const cn = (...names) => names.filter(Boolean).join(' ');
const { useIdentitySection } = load(form + 'IdentitySection.tsx', {
    ...enumMocks,
    './helpers': helpers,
    '@/lib/utils': { cn },
    '@/api/endpoints/fingerprint-profile': { useFingerprintProfileList: () => ({ data: [] }) },
    'lucide-react': widgets('Fingerprint'),
    '@/components/ui/switch': widgets('Switch'),
    '@/components/ui/select': widgets('Select SelectContent SelectItem SelectTrigger SelectValue'),
});
const { createInitialChannelFormData, buildCreateChannelPayload } = load(channel + 'createPayload.ts', {
    ...enumMocks,
    './form/helpers': helpers,
    './import-parser': { dedupeKeys: (keys) => ({ keys, removed: 0 }) },
    './import-parser-formats': { isPlaceholder: () => false, stripBearer: (key) => key },
    './form/model-mapping': { normalizeAliasOnly: (value) => value ?? [] },
    './channel-plan-utils': { normalizePlanIds: (value) => value ?? [] },
    '@/lib/channel-capabilities': { channelCapabilitiesPayload: () => ({}) },
    '@/lib/model-aliases': { cleanOneMillionModelName: (value) => value },
});
const { DesktopSectionNav } = load(form + 'DesktopSectionNav.tsx', {
    ...enumMocks,
    './helpers': helpers,
    '@/lib/utils': { cn },
    '../channel-utils': { channelProtectionFields: () => ({ circuit_mode: 'standard' }) },
    'react-dom': { flushSync: (fn) => fn() },
});

test('normalization trims and folds explicit overrides; all other input inherits', () => {
    for (const [raw, expected] of [
        [undefined, ''], [null, ''], ['', ''], ['  ', ''], ['inherit', ''], ['unknown', ''],
        ['on', 'on'], ['  ON ', 'on'], ['off', 'off'], [' OfF  ', 'off'],
    ]) {
        assert.equal(normalizeCloakFastMode(raw), expected);
    }
});

test('an inherited payload omits the key; explicit Fast overrides retain other cloak fields', () => {
    const source = { cloak_mode: 'auto', cloak_profile_id: 17, cloak_shape: 'codex' };
    const base = { mode: 'auto', profile_id: 17, shape: 'codex' };
    assert.deepEqual(buildChannelCloakPayload({}), { mode: 'auto', profile_id: 0, shape: '' });
    for (const raw of [null, '', 'inherit', 'future-mode']) {
        const payload = buildChannelCloakPayload({ ...source, cloak_fast_mode: raw });
        assert.deepEqual(payload, base);
        assert.equal(Object.hasOwn(payload, 'fast_mode'), false);
    }
    for (const [raw, expected] of [[' ON ', 'on'], [' off ', 'off']]) {
        assert.deepEqual(buildChannelCloakPayload({ ...source, cloak_fast_mode: raw }), { ...base, fast_mode: expected });
    }
});

test('create-form defaults inherit and payload serializes only explicit channel overrides', () => {
    const formData = { ...createInitialChannelFormData(), type: ChannelType.OpenAIResponse, cloak_profile_id: 17 };
    assert.equal(formData.cloak_fast_mode, '');
    for (const [raw, expected] of [['', ''], ['unknown', ''], [' ON ', 'on'], [' off ', 'off']]) {
        const { cloak } = buildCreateChannelPayload({ ...formData, cloak_fast_mode: raw });
        const base = { mode: 'auto', profile_id: 17, shape: '' };
        assert.deepEqual(cloak, expected ? { ...base, fast_mode: expected } : base);
        assert.equal(Object.hasOwn(cloak, 'fast_mode'), Boolean(expected));
    }
});

function advancedCount(extra) {
    const badge = [];
    DesktopSectionNav({
        active: 'basic',
        idPrefix: 'test-channel',
        onChange() {},
        formData: { ...createInitialChannelFormData(), ...extra },
        t: (key, vars) => {
            if (key === 'desktopSections.configured') badge.push(vars.count);
            return key;
        },
    });
    assert.ok(badge.length <= 1);
    return badge[0] ?? 0;
}

test('advanced nav counts an explicit Responses override once within its identity category', () => {
    for (const [raw, count] of [[undefined, 0], ['', 0], ['inherit', 0], ['unknown', 0], [' ON ', 1], ['off', 1]]) {
        assert.equal(advancedCount({ type: ChannelType.OpenAIResponse, cloak_fast_mode: raw }), count);
    }
    for (const type of [ChannelType.OpenAIChat, ChannelType.Anthropic]) {
        assert.equal(advancedCount({ type, cloak_fast_mode: 'on' }), 0);
    }
    assert.equal(advancedCount({ type: ChannelType.OpenAIResponse, cloak_fast_mode: 'on', cloak_profile_id: 17 }), 1);
});

const fastGroups = (tree) => findAll(tree, (el) => el.props?.role === 'group' && el.props['aria-label'] === 'cloakFastMode');
const key = (value) => value;
const initial = { type: ChannelType.OpenAIResponse, cloak_profile_id: 17, cloak_shape: 'codex', name: 'retain-me' };

function renderIdentity(data, change = () => assert.fail('render must not change the form')) {
    return useIdentitySection({ formData: data, onFormDataChange: change, t: key, idPrefix: 'fast-test' });
}

test('Fast group is displayed only for Responses with simulation enabled', () => {
    for (const mode of [undefined, '', 'auto', 'always']) {
        assert.equal(fastGroups(renderIdentity({ ...initial, cloak_mode: mode })).length, 1);
    }
    for (const mode of ['never', ' Off ', 'FALSE', 'Disabled']) {
        assert.equal(fastGroups(renderIdentity({ ...initial, cloak_mode: mode, cloak_fast_mode: 'on' })).length, 0);
    }
    for (const type of [ChannelType.Anthropic, ChannelType.OpenAIChat]) {
        assert.equal(fastGroups(renderIdentity({ ...initial, type, cloak_mode: 'auto' })).length, 0);
    }
});

test('three Fast buttons edit only the override and follow the new value on rerender', () => {
    let data = { ...initial, cloak_mode: 'auto', cloak_fast_mode: 'future-mode' };
    const labels = ['cloakFastInherit', 'cloakFastOn', 'cloakFastOff'];
    function renderButtons() {
        const groups = fastGroups(renderIdentity(data, (next) => { data = next; }));
        assert.equal(groups.length, 1);
        const buttons = findAll(groups[0], (el) => el.type === 'button');
        assert.deepEqual(buttons.map((b) => b.props.children), labels);
        assert.ok(buttons.every((b) => b.props.type === 'button'));
        return buttons;
    }
    const pressed = (buttons) => buttons.map((b) => b.props['aria-pressed']);
    assert.deepEqual(pressed(renderButtons()), [true, false, false]);
    for (const [at, value] of [[1, 'on'], [2, 'off'], [0, '']]) {
        const previous = data;
        renderButtons()[at].props.onClick();
        assert.deepEqual(data, { ...previous, cloak_fast_mode: value });
        assert.deepEqual(pressed(renderButtons()), [0, 1, 2].map((i) => i === at));
    }
});
