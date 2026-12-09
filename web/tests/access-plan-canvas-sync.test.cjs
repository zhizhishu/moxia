// Run from web/: node --test tests/access-plan-canvas-sync.test.cjs
//
// Team-2 regression: plan member channels (API contract, pure helpers, dialog wiring) and the
// canvas rule that keeps an EMPTY route rule visible. Pure logic + source only: fs/path,
// node:test and the shared TS loader — no build, no browser, no network. Sections below:
// (a) preselect + counter, (b) model summary + search, (c) bound rows vs pending rules,
// (d) index/card wiring, (e) API contract, (f) copy, (g) static caps & guards over touched files.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync, readdirSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const MOD = 'src/components/modules/access-plan';
const HELPERS = `${MOD}/plan-channels-helpers.ts`;
const DIALOG = `${MOD}/components/plan-channels-dialog.tsx`;
const TEXT = `${MOD}/text.ts`;
const INDEX = `${MOD}/index.tsx`;
const CANVAS = `${MOD}/components/route-flow-canvas.tsx`;
const CARDS = `${MOD}/components/flow-cards.tsx`;
const BUILD = `${MOD}/build-route-flow.ts`;
const API = 'src/api/endpoints/access-plan.ts';
const SELF = 'tests/access-plan-canvas-sync.test.cjs';
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');
const tree = (dir) => readdirSync(path.join(ROOT, dir), { withFileTypes: true })
    .flatMap((ent) => (ent.isDirectory() ? tree(`${dir}/${ent.name}`) : [`${dir}/${ent.name}`]));
const lines = (source) => source.replace(/\n$/, '').split('\n').length;

const aliases = load('src/lib/model-aliases.ts');
const h = load(HELPERS, { '@/lib/model-aliases': aliases });
const core = load(`${MOD}/helpers.ts`, { '@/lib/model-aliases': aliases });
const flow = load(BUILD, { '@/lib/model-aliases': aliases });
const planText = load(TEXT);

const CHANNELS = [
    { id: 9, name: 'Alpha', enabled: true }, { id: 77, name: 'Zulu', enabled: true },
    { id: 85, name: 'Bravo', enabled: true }, { id: 5, name: 'Yankee', enabled: false },
];
const planOf = (over = {}) => ({
    id: 3, slug: 'vip', display_name: 'VIP', enabled: true, is_default: false,
    default_multiplier: 1, billing_rules: [], route_targets: [], member_channel_ids: [], ...over,
});
const targetOf = (over = {}) => ({ request_model: 'claude-opus-4-8', channel_id: 9, upstream_model: 'claude-opus-4-8', priority: 1, weight: 1, enabled: true, ...over });
const ids = (set) => [...set].sort((a, b) => a - b);

// ── (a) preselect + counter ─────────────────────────────────────────────────
test('derive: a legacy plan is preselected from the canvas, a stored member set wins', () => {
    const legacy = h.derivePlanChannelSelection(planOf({ route_targets: [targetOf(), targetOf({ channel_id: 12 })] }), CHANNELS);
    assert.equal(legacy.isLegacyEmptyMembers, true, 'empty member set + routes = legacy');
    assert.deepEqual(ids(legacy.explicitMemberIds), []);
    assert.deepEqual(ids(legacy.activeTargetChannelIds), [9, 12]);
    assert.deepEqual(ids(legacy.initialSelectedIds), [9, 12], 'the canvas decides the preselect');
    assert.deepEqual(legacy.unassignedEnabledChannels.map((c) => c.id), [77, 85], 'disabled #5 never nags');

    const saved = h.derivePlanChannelSelection(planOf({ member_channel_ids: [77], route_targets: [targetOf()] }), CHANNELS);
    assert.equal(saved.isLegacyEmptyMembers, false, 'a stored set is authoritative');
    assert.deepEqual(ids(saved.initialSelectedIds), [77]);
    assert.deepEqual(saved.unassignedEnabledChannels.map((c) => c.id), [9, 85], 'the canvas channel is unjoined now');
});

test('rows: enabled+unjoined first, joined second, disabled last and still joinable', () => {
    const rows = h.buildPlanChannelRows({ channels: CHANNELS, selectedIds: new Set([9]), channelModels: [], channelMappings: [] });
    assert.deepEqual(rows.map((row) => [row.id, row.selected]), [[85, false], [77, false], [9, true], [5, false]]);
    assert.deepEqual(rows.filter((row) => !row.enabled).map((row) => row.id), [5], 'disabled stays listed');

    const all = h.toggleAllEnabledChannels(CHANNELS, new Set([5]), true);
    assert.deepEqual(ids(all), [5, 9, 77, 85], 'select-all adds enabled only, keeps the disabled seat');
    assert.deepEqual(ids(h.toggleAllEnabledChannels(CHANNELS, all, false)), [5], 'unselect leaves disabled alone');
    assert.deepEqual(h.sortedMemberChannelIds(new Set([85, 9, 85, 0, -2])), [9, 85], 'payload: unique, positive, sorted');
});

// ── (b) model summary + search ──────────────────────────────────────────────
test('summarize: direct models plus mapping aliases, deduped, three names only', () => {
    const models = ['alpha-one', 'alpha-two', 'alpha-three', 'alpha-four', 'alpha-hidden']
        .map((name, i) => ({ channel_id: 9, name, ...(i === 4 ? { enabled: false } : {}) })).concat([{ channel_id: 77, name: 'zulu-one' }]);
    const mappings = [
        { channelId: 9, channelName: 'Alpha', channelEnabled: true, fromModel: 'alias-x', toModel: 'alpha-one' },
        { channelId: 9, channelName: 'Alpha', channelEnabled: true, fromModel: ' ALPHA-ONE ', toModel: 'alpha-one' },
        { channelId: 77, channelName: 'Zulu', channelEnabled: true, fromModel: 'zulu-alias', toModel: 'zulu-one' },
    ];
    const alpha = h.summarizeChannelModels(9, models, mappings);
    assert.equal(alpha.count, 5, 'four served models + one alias, the disabled model excluded');
    assert.deepEqual(alpha.names, ['alias-x', 'alpha-four', 'alpha-one'], 'first three of the sorted names');
    assert.deepEqual(h.summarizeChannelModels(77, models, mappings), { count: 2, names: ['zulu-alias', 'zulu-one'] });
});

test('search: channel name, #ID and a model outside the three shown names', () => {
    const models = ['alpha-one', 'alpha-two', 'alpha-three', 'alpha-four', 'needle-model'].map((name) => ({ channel_id: 9, name }));
    const query = (q) => h.buildPlanChannelRows({ channels: CHANNELS, selectedIds: new Set(), channelModels: models, channelMappings: [], query: q });
    assert.deepEqual(query('needle').map((row) => row.id), [9], 'the fifth model is searchable');
    assert.deepEqual(query('#77').map((row) => row.id), [77], '#ID is an exact match');
    assert.deepEqual(query('zul').map((row) => row.id), [77], 'channel name matches');
    assert.deepEqual(query('nothing-here'), []);
});

// ── (c) empty rule + channel filter ─────────────────────────────────────────
test('empty rule: the row survives whole, the main graph only draws bound rows', () => {
    const rows = core.groupedRouteTargets(
        [targetOf({ request_model: 'claude-sonnet-4-5', upstream_model: 'claude-sonnet-4-5' })],
        [{ request_model: 'claude-opus-4-8', mode: 1 }],
    );
    assert.deepEqual(rows.map((row) => [row.requestModel, row.targets.length]), [['claude-opus-4-8', 0], ['claude-sonnet-4-5', 1]], 'groupedRouteTargets still returns every rule');
    const built = flow.buildRouteFlow(planOf(), rows, new Map([[9, 'Alpha']]), () => {});
    assert.equal(built.nodes.some((node) => node.data.requestModel === 'claude-opus-4-8'), false, 'the pending rule is collected in the top-bar entry, not drawn here');
    assert.deepEqual(built.edges.filter((edge) => edge.source === 'plan').map((edge) => edge.target), ['req:claude-sonnet-4-5'], 'no orphan request node is left behind');
    assert.equal(built.nodes.filter((node) => node.type === 'target').length, 1, 'only the filled rule has a target');
    const band = built.nodes.find((node) => node.type === 'familyBand');
    assert.deepEqual([band.data.label, band.data.modelCount, band.data.targetCount], ['Claude', 1, 1], 'the band counts only the drawn rule');
    const filled = built.nodes.find((node) => node.type === 'request' && node.data.requestModel === 'claude-sonnet-4-5');
    assert.deepEqual([filled.data.editTarget, filled.data.mode, Object.hasOwn(filled.data, 'empty')], ['claude-sonnet-4-5', 3, false], 'a drawn rule keeps editTarget + mode and the unreachable empty flag is gone');
    // Rule metadata survives for the first target added back into an emptied rule.
    assert.equal(rows.find((row) => row.requestModel === 'claude-sonnet-4-5').mode, 3, 'mode comes from the rule head');
    const head = core.routeRuleHead({ request_model: 'claude-opus-4-8', mode: 1, fallback_mode: 'none' });
    assert.deepEqual([head.mode, head.fallback_mode], [1, 'none'], 'the first added target inherits the rule');
});

test('canvas: the split runs on the raw target count before any filter touches a row', () => {
    const canvas = read(CANVAS);
    const splitAt = canvas.indexOf('splitRouteRows(rows)');
    const filterAt = canvas.indexOf('filterBoundRows(boundRows');
    const pendingAt = canvas.indexOf('unboundEntries(unboundRows');
    assert.ok(splitAt > 0 && filterAt > splitAt && pendingAt > splitAt, 'split first, then filter bound rows / build the pending list');
    assert.match(canvas, /const \{ boundRows, unboundRows \} = useMemo/, 'the split is the only projection of the incoming rows');
    const projection = read(`${MOD}/route-canvas-projection.ts`);
    assert.match(projection, /row\.targets\.length > 0/, 'the split key is the raw target count (a disabled target is still a line)');
    const pendingBlock = projection.slice(projection.indexOf('export function unboundEntries('), projection.indexOf('export function matchedUnboundCount'));
    assert.ok(pendingBlock.length > 0, 'unboundEntries must stay a readable pure function');
    assert.doesNotMatch(pendingBlock, /channelId|channelFilterId/, 'no channel filter may narrow the pending list');
});

// ── (d) index/card wiring ───────────────────────────────────────────────────
test('index + card: trimmed mapping names, disabled channel skipped, grey map-to card', () => {
    const src = read(INDEX);
    assert.match(src, /const channelEnabled = channel\.raw\.enabled !== false;/, 'channelEnabled derived cleanly');
    assert.match(src, /if \(!channelEnabled\) continue;/, 'disabled channels leave the mapping band');
    assert.match(src, /channelEnabled,/, 'channelEnabled is forwarded');
    assert.match(src, /const from = typeof fromModel === 'string' \? fromModel\.trim\(\) : '';/, 'from is trimmed');
    assert.match(src, /const to = typeof toModel === 'string' \? toModel\.trim\(\) : '';/, 'to is trimmed');
    assert.match(src, /if \(!from \|\| !to\) continue;/, 'a blank side never becomes a mapping row');
    assert.match(src, /<PlanChannelsDialog/, 'the member dialog sits in the plan top bar');

    const cards = read(CARDS);
    const at = cards.indexOf('const MapToCard');
    const stop = cards.indexOf('const ChannelMapBandCard', at);
    assert.ok(at >= 0 && stop > at, 'MapToCard must stay a readable block');
    const mapTo = cards.slice(at, stop);
    assert.match(mapTo, /data\.enabled/, 'the card reads the forwarded flag');
    assert.match(mapTo, /opacity-\d+/, 'a disabled mapping is visibly grey');
    assert.match(mapTo, /routes\.mappingDisabled/, 'and says so in words');
    assert.match(read(BUILD), /channelEnabled !== false/, 'buildRouteFlow forwards the channel state');
});

// ── (e) API contract ────────────────────────────────────────────────────────
function apiHarness() {
    const state = { posts: [], invalidations: [], config: null };
    const module = load(API, {
        '@tanstack/react-query': {
            useQuery: (options) => options,
            useMutation: (options) => { state.config = options; return { mutate: () => {}, isPending: false }; },
            useQueryClient: () => ({ invalidateQueries: (arg) => state.invalidations.push(arg), setQueryData: () => {} }),
        },
        '../client': { apiClient: {
            get: async () => [],
            post: async (url, body) => { state.posts.push([url, body]); return { id: body.access_plan_id, member_channel_ids: body.channel_ids }; },
            delete: async () => null,
        } },
        '@/lib/logger': { logger: { log() {}, error() {} } },
    });
    return { state, module };
}

test('api: member channels post the whole set and invalidate the plan list', async () => {
    const { state, module } = apiHarness();
    module.useUpdateAccessPlanMemberChannels();
    assert.ok(state.config, 'the hook registers one mutation');
    const payload = { access_plan_id: 3, channel_ids: [77, 85] };
    const sent = await state.config.mutationFn(payload);
    assert.deepEqual(state.posts, [['/api/v1/access-plan/member-channels/update', payload]]);
    assert.equal(sent.id, 3, 'the response is the server plan');
    state.config.onSuccess(sent);
    assert.deepEqual(state.invalidations, [{ queryKey: ['access-plans', 'list'] }], 'saving refreshes every plan view');
});

test('api: normalized plans always carry member_channel_ids; the route-rule type stays clean', () => {
    const { module } = apiHarness();
    const { select } = module.useAccessPlanList();
    const base = { id: 3, slug: 'vip', display_name: 'VIP', enabled: true, is_default: false, default_multiplier: 1 };
    assert.deepEqual([select([base])[0].member_channel_ids, select([{ ...base, member_channel_ids: null }])[0].member_channel_ids], [[], []], 'missing and null both normalize to []');
    assert.deepEqual(select([{ ...base, member_channel_ids: [77] }])[0].member_channel_ids, [77]);
    assert.deepEqual(select([base])[0].billing_rules, [], 'existing normalization is preserved');

    const src = read(API);
    const rule = src.slice(src.indexOf('export interface AccessPlanRouteRule'), src.indexOf('export interface AccessPlanRouteProfile'));
    assert.match(rule, /request_model: string/);
    for (const field of ['id?: number', 'mode?: number', 'billing_model_source?', 'billing_model_override?', 'fallback_mode?', 'priority_overridden?', 'targets?']) {
        assert.ok(rule.includes(field), `AccessPlanRouteRule keeps ${field}`);
    }
    assert.doesNotMatch(rule, /prompt/i, 'the route-rule type must stay non-sensitive');
    assert.match(src, /route_profile\?: AccessPlanRouteProfile/);
    assert.match(src, /export type UpdateAccessPlanMemberChannelsRequest = \{\n {4}access_plan_id: number;\n {4}channel_ids: number\[\];/);
});

// ── (f) copy ────────────────────────────────────────────────────────────────
test('text: the member dialog and the empty-rule keys all resolve', () => {
    const keys = [
        'title', 'description', 'trigger', 'unassigned', 'searchPlaceholder', 'searchEmpty', 'empty',
        'selectAllEnabled', 'selected', 'rowUnjoined', 'modelCount', 'modelMore', 'noModels', 'legacyHint',
        'disabledHint', 'save', 'saved', 'saveFailed',
    ].map((key) => `channels.${key}`).concat([
        'routes.unboundChannel', 'routes.noChannelsBound', 'routes.emptyRuleHint',
        'routes.addOrEditChannel', 'routes.mappingDisabled',
    ]);
    for (const key of keys) {
        const sentence = planText.accessPlanText(key, { count: 2 });
        assert.notEqual(sentence, key, `${key} is missing from text.ts`);
        assert.doesNotMatch(sentence, /\{\w+\}/, `${key} has an unfilled placeholder`);
    }
    assert.equal(planText.accessPlanText('channels.legacyHint'), '已按当前画布线路预选现有渠道，保存后启用/停用渠道将自动同步。');
    assert.equal(planText.accessPlanText('channels.unassigned', { count: 5 }), '5 个未加入');
    assert.equal(planText.accessPlanText('routes.unboundChannel'), '未绑定渠道');
    assert.equal(planText.accessPlanText('routes.noChannelsBound'), '暂无渠道');
    assert.equal(planText.accessPlanText('routes.emptyRuleHint'), '暂无渠道 · 点编辑补渠道');
    assert.equal(planText.accessPlanText('routes.addOrEditChannel'), '补渠道 / 编辑');
    assert.equal(planText.accessPlanText('routes.mappingDisabled'), '已停用');
});

// ── (g) static caps & guards ────────────────────────────────────────────────
// Raw forbidden-term scan over exactly the access-plan module files this change touches; the only allowed identifier is the route-save field filter (json-editor-helpers.ts is NOT touched).
const TOUCHED = [
    'index.tsx', 'types.ts', 'flow-types.ts', 'text.ts', 'helpers.ts', 'build-route-flow.ts',
    'hooks/use-route-targets-editor.ts', 'components/flow-cards.tsx', 'components/route-flow-canvas.tsx',
    'components/route-request-dialog.tsx', 'plan-channels-helpers.ts', 'components/plan-channels-dialog.tsx',
].map((file) => `${MOD}/${file}`);
const ALLOWED_IDENTIFIER = 'withoutPromptFields';
const proseHits = (source) => [/提示词/, /prompt/i].filter((pattern) => pattern.test(source.split(ALLOWED_IDENTIFIER).join(''))).length;

test('static: no forbidden prose in any touched access-plan module file', () => {
    assert.equal(TOUCHED.length, 12, 'the touched-file list is the user-requested scope');
    for (const rel of TOUCHED) assert.equal(proseHits(read(rel)), 0, `${rel} names the forbidden term`);
    for (const rel of [HELPERS, DIALOG, TEXT, INDEX]) assert.ok(TOUCHED.includes(rel), `${rel} is guarded`);
});

test('static: line caps, UTF-8/LF, no trailing whitespace, design tokens, no <select>', () => {
    const files = [...tree(MOD).filter((file) => /\.tsx?$/.test(file)), SELF];
    const caps = { [HELPERS]: 180, [DIALOG]: 280, [SELF]: 260, [CANVAS]: 500 };
    for (const rel of files) {
        const source = read(rel);
        const cap = caps[rel] ?? (rel.includes('use-route-targets-editor') ? 480 : rel.includes('route-json-directory') ? 300 : 500);
        assert.ok(lines(source) <= cap, `${rel} is over ${cap} lines`);
        assert.ok(!source.startsWith('\uFEFF'), `${rel} starts with a BOM`);
        assert.doesNotMatch(source, /[ \t]+$/m, `${rel} has trailing whitespace`);
        if (rel === SELF) continue;
        assert.doesNotMatch(source, /(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)|custom-shadow|border-card-border|z-\[\d+\]/, rel);
        assert.doesNotMatch(source, /<select\b/, `${rel} uses a native <select>`);
    }
    for (const rel of [HELPERS, DIALOG, TEXT, INDEX, CANVAS, CARDS, BUILD]) assert.ok(!read(rel).includes('\r'), `${rel} must stay LF-only`);
    assert.deepEqual(JSON.parse(read('tests/fixtures/design-system-baseline.json')), { entries: {} });
});
