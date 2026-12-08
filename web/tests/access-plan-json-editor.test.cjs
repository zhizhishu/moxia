const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync, readdirSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const MODULE = 'src/components/modules/access-plan/json-editor-helpers.ts';
const PANEL = 'src/components/modules/access-plan/components/route-json-editor.tsx';
const TEXT = 'src/components/modules/access-plan/text.ts';
const SELF = 'tests/access-plan-json-editor.test.cjs';
const aliases = load('src/lib/model-aliases.ts');
const j = load(MODULE, { '@/lib/model-aliases': aliases });
const planText = load(TEXT);
const read = (rel) => readFileSync(path.join(__dirname, '..', rel), 'utf8');
const tree = (dir) => readdirSync(path.join(__dirname, '..', dir), { withFileTypes: true })
    .flatMap((ent) => (ent.isDirectory() ? tree(`${dir}/${ent.name}`) : [`${dir}/${ent.name}`]));

const CHANNELS = [{ id: 1, name: 'Alpha', enabled: true }, { id: 2, name: 'Beta', enabled: true }, { id: 3, name: 'Gamma', enabled: false }];
const MODELS = [
    { channel_id: 1, name: 'alpha-model' }, { channel_id: 1, name: 'plain-model' },
    { channel_id: 2, name: 'plain-model' }, { channel_id: 2, name: 'hidden-model', enabled: false },
    { channel_id: 3, name: 'alpha-model' },
];
const MAPPINGS = [
    { channelId: 2, channelName: 'Beta', fromModel: 'ghost-model', toModel: 'alias-model' },
    { channelId: 1, channelName: 'Alpha', fromModel: 'plain-model', toModel: 'alpha-model' },
    { channelId: 2, channelName: 'Beta', fromModel: 'alias-model', toModel: 'plain-model' },
];
const CONFIG = [
    { id: 1, request_model: 'plain-model', channel_id: 2, upstream_model: 'plain-model', priority: 5, weight: 1, enabled: true, mode: 3, priority_overridden: true, billing_model_source: 'request_model', fallback_mode: 'return_group' },
    { id: 2, request_model: 'plain-model', channel_id: 1, upstream_model: 'alpha-model', priority: 1, weight: 4, enabled: false, mode: 3, priority_overridden: true, billing_model_source: 'override_model', billing_model_override: 'bill-model', fallback_mode: 'return_group', system_prompt_override: 'hidden' },
];
const EXISTING = [
    {
        id: 7, access_plan_id: 3, request_model: 'a-model', channel_id: 1, upstream_model: 'a-model', priority: 4, weight: 2, enabled: false,
        mode: 6, priority_overridden: false, billing_model_source: 'upstream_model', fallback_mode: 'none', system_prompt_override: 'keep',
    },
    { id: 8, request_model: 'a-model', channel_id: 2, upstream_model: 'a-model', priority: 1, weight: 1, enabled: true, mode: 6 },
];
const directory = () => j.buildRouteDirectory(CHANNELS, MODELS, MAPPINGS);
const line = (extra = {}) => ({ request_model: 'plain-model', channel_id: 2, upstream_model: 'plain-model', priority: 1, weight: 1, enabled: true, ...extra });
const pair = (rows) => rows.map((row) => [row.request_model, row.channel_id, row.upstream_model]);
const codes = (result) => result.issues.map((issue) => issue.code);
const issuesOf = (rows, ready) => j.validateRouteJSON(JSON.stringify(rows), CHANNELS, directory(), ready);

test('directory: every channel is listed with its status, disabled ones included', () => {
    const dir = directory();
    assert.deepEqual(dir.map((channel) => [channel.id, channel.enabled]), [[1, true], [2, true], [3, false]]);
    assert.deepEqual(dir[2].models, [{ request_model: 'alpha-model', upstream_model: 'alpha-model' }]);
});

test('directory: a redirect beats identity, never chains, and ignores mapping order', () => {
    const dir = directory();
    assert.deepEqual(dir[0].models, [
        { request_model: 'alpha-model', upstream_model: 'alpha-model' },
        { request_model: 'plain-model', upstream_model: 'alpha-model' },
    ]);
    assert.deepEqual(dir[1].models, [
        { request_model: 'alias-model', upstream_model: 'plain-model' },
        { request_model: 'plain-model', upstream_model: 'plain-model' },
    ]);
});

test('candidates: enabled channels only, existing pairs filtered, redirect upstream carried', () => {
    const rows = j.scanRouteCandidates(directory(), [{ request_model: ' PLAIN-model', channel_id: 2 }]);
    assert.deepEqual(pair(rows), [
        ['alpha-model', 1, 'alpha-model'],
        ['plain-model', 1, 'alpha-model'],
        ['alias-model', 2, 'plain-model'],
    ]);
    assert.equal(rows[0].enabled, true);
    assert.equal(rows[0].mode, undefined);
});

test('serialize: real full config, server metadata and prompt echo excluded', () => {
    const [row] = JSON.parse(j.serializeRouteTargets([{
        id: 9, access_plan_id: 4, request_model: ' alpha-model ', channel_id: 1, upstream_model: 'alpha-model',
        priority: 5, weight: 3, enabled: false, mode: 6, priority_overridden: true,
        billing_model_source: 'override_model', billing_model_override: 'bill-model', fallback_mode: 'none',
        system_prompt_override: 'secret', prompt_override_enabled: true,
    }]));
    assert.deepEqual(Object.keys(row).sort(), [
        'billing_model_override', 'billing_model_source', 'channel_id', 'enabled', 'fallback_mode',
        'mode', 'priority', 'priority_overridden', 'request_model', 'upstream_model', 'weight',
    ]);
    assert.equal(row.request_model, 'alpha-model');
    assert.deepEqual([row.priority, row.weight, row.enabled, row.mode], [5, 3, false, 6]);
    assert.equal(row.priority_overridden, true);
    assert.deepEqual([row.fallback_mode, row.billing_model_source, row.billing_model_override], ['none', 'override_model', 'bill-model']);
});

test('serialize: priority and priority_overridden are reported as stored, only gaps default', () => {
    const [spread] = JSON.parse(j.serializeRouteTargets([line({ mode: 1, priority: 5, priority_overridden: true })]));
    assert.deepEqual([spread.priority, spread.priority_overridden], [5, true], 'plain spread keeps its stored number and lock');
    const [quiet] = JSON.parse(j.serializeRouteTargets([line({ mode: 6, priority_overridden: false })]));
    assert.equal(quiet.priority_overridden, false, 'an explicit false stays false');
    const [gap] = JSON.parse(j.serializeRouteTargets([{ request_model: 'm-model', channel_id: 1, upstream_model: 'm-model', priority: 1, weight: 1, enabled: true }]));
    assert.deepEqual([gap.mode, gap.priority_overridden, gap.fallback_mode], [3, true, 'return_group'], 'only a missing value takes the rule default');
});

test('round trip: serialize -> validate -> serialize is identical and issue free', () => {
    const text = j.serializeRouteTargets(CONFIG);
    const result = j.validateRouteJSON(text, CHANNELS, directory());
    assert.deepEqual([result.errors, result.warnings], [[], []]);
    assert.equal(j.serializeRouteTargets(result.targets), text);
    assert.equal(result.targets[1].weight, 4, 'weight is preserved, never forced to 1');
    assert.equal(result.targets[0].priority, 5, 'priority is preserved, never renumbered by mode');
});

test('validate: accepts a bare array or { targets }, rejects broken JSON and a wrong shape', () => {
    const bare = issuesOf([line()]);
    const wrapped = j.validateRouteJSON(JSON.stringify({ targets: [line()] }), CHANNELS, directory());
    assert.deepEqual([bare.errors, wrapped.errors, wrapped.targets], [[], [], bare.targets]);
    assert.deepEqual(codes(j.validateRouteJSON('[{', CHANNELS, directory())), ['syntax']);
    for (const text of ['{}', '"x"', 'null', '{"targets":{}}', '{"targets":null}', '3']) {
        assert.deepEqual(codes(j.validateRouteJSON(text, CHANNELS, directory())), ['shape'], text);
    }
    const failed = j.validateRouteJSON('{}', CHANNELS, directory());
    assert.deepEqual([failed.targets, failed.errors.length], [[], 1]);
});

test('validate: non object rows and empty model names are errors', () => {
    const rows = [null, 'x', 4, line({ request_model: '  ' }), { ...line(), upstream_model: undefined }, line({ upstream_model: 7 })];
    const result = issuesOf(rows);
    assert.deepEqual(codes(result), ['rowNotObject', 'rowNotObject', 'rowNotObject', 'rowRequestModel', 'rowUpstreamModel', 'rowUpstreamModel']);
    assert.deepEqual(result.issues.map((issue) => issue.row), [1, 2, 3, 4, 5, 6]);
});

test('validate: channel_id must be a positive safe integer and the channel must exist', () => {
    const bad = [0, -3, 1.5, '2', 'x', undefined, null, 2 ** 53];
    const result = issuesOf(bad.map((channel_id) => line({ channel_id })));
    assert.deepEqual(new Set(codes(result)), new Set(['rowChannelId']));
    assert.equal(result.issues.length, bad.length);
    const missing = issuesOf([line({ channel_id: 99 })]);
    assert.deepEqual(codes(missing), ['rowChannelMissing']);
    assert.equal(missing.issues[0].params.channel, 99);
});

test('validate: illegal mode, enums, booleans, numbers and explicit nulls are rejected by code', () => {
    const cases = [
        [{ mode: 2 }, 'rowMode'], [{ mode: 0 }, 'rowMode'], [{ mode: 5 }, 'rowMode'], [{ mode: '3' }, 'rowMode'], [{ mode: null }, 'rowMode'],
        [{ fallback_mode: 'other' }, 'rowFallbackMode'], [{ fallback_mode: null }, 'rowFallbackMode'],
        [{ enabled: 'yes' }, 'rowEnabled'], [{ enabled: null }, 'rowEnabled'],
        [{ priority_overridden: 1 }, 'rowPriorityOverridden'], [{ priority_overridden: null }, 'rowPriorityOverridden'],
        [{ weight: 0 }, 'rowWeight'], [{ weight: -1 }, 'rowWeight'], [{ weight: '2' }, 'rowWeight'], [{ weight: null }, 'rowWeight'],
        [{ priority: 0 }, 'rowPriority'], [{ priority: 1.5 }, 'rowPriority'], [{ priority: '2' }, 'rowPriority'], [{ priority: 2 ** 53 }, 'rowPriority'],
        [{ billing_model_source: 'plan' }, 'rowBillingSource'], [{ billing_model_source: null }, 'rowBillingSource'],
        [{ billing_model_source: 'override_model' }, 'rowBillingOverride'], [{ billing_model_override: 5 }, 'rowBillingOverride'],
    ];
    for (const [patch, code] of cases) {
        assert.deepEqual(codes(issuesOf([line(patch)])), [code], JSON.stringify(patch));
    }
});

test('validate: duplicate (request model, channel) pair names both rows', () => {
    const result = issuesOf([line(), line({ upstream_model: 'other-model' })]);
    assert.deepEqual(codes(result), ['rowDuplicate']);
    assert.deepEqual([result.issues[0].params.first, result.issues[0].params.second], [1, 2]);
});

test('validate: same model rule conflicts are rejected, failover equals return_group', () => {
    const first = line({ channel_id: 1, upstream_model: 'alpha-model', mode: 3 });
    assert.deepEqual(codes(issuesOf([first, line({ channel_id: 2, mode: 6 })])), ['rowModeConflict']);
    assert.deepEqual(codes(issuesOf([{ ...first, fallback_mode: 'none' }, line({ channel_id: 2, fallback_mode: 'return_group' })])), ['rowFallbackConflict']);
    assert.deepEqual(codes(issuesOf([{ ...first, priority_overridden: true }, line({ channel_id: 2, priority_overridden: false })])), ['rowPriorityConflict']);
    assert.deepEqual(issuesOf([{ ...first, fallback_mode: 'failover' }, line({ channel_id: 2, fallback_mode: 'return_group' })]).errors, []);
});

test('validate: rule fields propagate, a supplied priority_overridden is kept as given', () => {
    const result = issuesOf([line({ channel_id: 1, upstream_model: 'alpha-model', mode: 6 }), line({ channel_id: 2 })]);
    assert.deepEqual(result.targets.map((row) => [row.mode, row.priority_overridden]), [[6, true], [6, true]]);
    const locked = issuesOf([line({ channel_id: 1, upstream_model: 'alpha-model', mode: 3, priority_overridden: false })]);
    assert.deepEqual([locked.targets[0].mode, locked.targets[0].priority_overridden], [3, false], 'explicit false survives');
    const silent = issuesOf([line()]).targets[0];
    assert.deepEqual([silent.mode, silent.fallback_mode, silent.priority_overridden], [undefined, undefined, undefined]);
});

test('validate: missing support and a redirect mismatch are warnings, ready=false silences them', () => {
    const rows = [line({ request_model: 'alpha-model', channel_id: 2 })];
    const result = issuesOf(rows);
    assert.deepEqual(result.errors, []);
    assert.deepEqual(codes(result), ['rowUnsupported']);
    assert.equal(result.targets.length, 1);
    assert.deepEqual([issuesOf(rows, false).errors, issuesOf(rows, false).warnings], [[], []]);
    const mapped = issuesOf([line({ channel_id: 1, upstream_model: 'plain-model' })]);
    assert.deepEqual([mapped.errors, codes(mapped), mapped.issues[0].params.mapped], [[], ['rowUpstreamMapped'], 'alpha-model']);
});

test('validate: an empty array is a warning and empties the table', () => {
    const result = j.validateRouteJSON('[]', CHANNELS, directory());
    assert.deepEqual([result.errors, codes(result), result.targets], [[], ['jsonEmpty'], []]);
});

test('summary: counts by request model + channel, metadata and prompt echo ignored', () => {
    const current = [
        { ...line({ request_model: 'a-model', channel_id: 1 }), id: 1, access_plan_id: 2, system_prompt_override: 'x' },
        { ...line({ request_model: 'a-model', channel_id: 2 }), id: 2 }, { ...line({ request_model: 'b-model', channel_id: 2 }), id: 3 },
    ];
    const same = current.map(({ id, access_plan_id, system_prompt_override, ...rest }) => rest);
    assert.deepEqual(j.routeReplacementSummary(current, same), { added: 0, modified: 0, removed: 0, clearsAll: false });
    assert.deepEqual(j.routeReplacementSummary([current[0], current[1]], [same[1], same[0]]), { added: 0, modified: 0, removed: 0, clearsAll: false });
    const next = [same[1], { ...same[0], upstream_model: 'alpha-model' }, line({ request_model: 'c-model', channel_id: 1 })];
    assert.deepEqual(j.routeReplacementSummary(current, next), { added: 1, modified: 1, removed: 1, clearsAll: false });
    assert.deepEqual(j.routeReplacementSummary(current, []), { added: 0, modified: 0, removed: 3, clearsAll: true });
    assert.deepEqual(j.routeReplacementSummary([], []), { added: 0, modified: 0, removed: 0, clearsAll: true }, 'an empty import always needs confirmation');
});

test('merge: appends new pairs only and keeps every existing row untouched', () => {
    const next = j.mergeRouteCandidates(EXISTING, [line({ request_model: 'a-model', channel_id: 9 })]);
    assert.equal(next.length, 3);
    assert.deepEqual(next.slice(0, 2), EXISTING, 'every existing route survives, with all of its fields');
    assert.equal(next[0], EXISTING[0]);
    assert.equal(next[1], EXISTING[1]);
    const added = next[2];
    assert.deepEqual(
        [added.request_model, added.channel_id, added.mode, added.fallback_mode, added.priority_overridden],
        ['a-model', 9, 6, 'none', false],
        'the new line inherits the rule mode / fallback / override lock',
    );
    assert.equal(added.id, undefined, 'a new line never inherits an id');
});

test('merge: a pair that is already routed is never duplicated or overwritten', () => {
    const next = j.mergeRouteCandidates(EXISTING, [line({ request_model: 'a-model', channel_id: 1, upstream_model: 'other-model', priority: 9, weight: 5 })]);
    assert.equal(next.length, 2);
    assert.deepEqual(next, EXISTING);
    assert.deepEqual([next[0].upstream_model, next[0].priority, next[0].weight, next[0].mode, next[0].enabled], ['a-model', 4, 2, 6, false]);
    assert.equal(next[0].billing_model_source, 'upstream_model');
});

test('merge: a new line inherits rule mode / fallback / override, or defaults without a rule', () => {
    const rotate = [{ ...line({ request_model: 'a-model', channel_id: 1, mode: 6, priority: 4 }), fallback_mode: 'none', priority_overridden: true }];
    const added = j.mergeRouteCandidates(rotate, [line({ request_model: 'a-model', channel_id: 9 })]).at(-1);
    assert.deepEqual([added.mode, added.priority, added.priority_overridden, added.fallback_mode], [6, 1, true, 'none']);
    const spread = j.mergeRouteCandidates([{ ...line({ request_model: 'a-model', channel_id: 1 }), mode: 1 }], [line({ request_model: 'a-model', channel_id: 9, priority: 7 })]).at(-1);
    assert.deepEqual([spread.mode, spread.priority, spread.priority_overridden], [1, 1, false]);
    const fresh = j.mergeRouteCandidates([], [line({ request_model: 'z-model', channel_id: 9 })]).at(-1);
    assert.deepEqual([fresh.mode, fresh.fallback_mode, fresh.priority, fresh.priority_overridden], [3, 'return_group', 1, true]);
});

test('merge: several new candidates in one fill-first rule never share a rank', () => {
    const current = [
        { ...line({ request_model: 'a-model', channel_id: 1, priority: 1 }), mode: 3 },
        { ...line({ request_model: 'a-model', channel_id: 2, priority: 2 }), mode: 3 },
    ];
    const selected = [
        line({ request_model: 'a-model', channel_id: 7, priority: 1, weight: 3 }),
        line({ request_model: 'a-model', channel_id: 8, priority: 1 }),
        line({ request_model: 'a-model', channel_id: 9, priority: 4 }),
    ];
    const snapshot = JSON.stringify([current, selected]);
    const next = j.mergeRouteCandidates(current, selected);
    assert.deepEqual(next.map((row) => row.channel_id), [1, 2, 7, 8, 9]);
    assert.deepEqual(next.map((row) => row.priority), [1, 2, 3, 4, 5]);
    assert.equal(next[2].weight, 3);
    assert.equal(JSON.stringify([current, selected]), snapshot, 'inputs are never mutated');
});

test('static: module files respect line caps, encoding, whitespace and design rules', () => {
    assert.deepEqual(JSON.parse(read('tests/fixtures/design-system-baseline.json')), { entries: {} });
    const files = tree('src/components/modules/access-plan').filter((file) => /\.tsx?$/.test(file));
    const caps = { [MODULE]: 350, [PANEL]: 450, [SELF]: 320 };
    for (const rel of [...files, SELF]) {
        const source = read(rel);
        const cap = caps[rel] ?? (rel.includes('use-route-targets-editor') ? 480 : rel.includes('route-json-directory') ? 300 : 500);
        assert.ok(source.replace(/\n$/, '').split('\n').length <= cap, `${rel} is over ${cap} lines`);
        assert.ok(!source.startsWith('\uFEFF'), `${rel} starts with a BOM`);
        assert.doesNotMatch(source, /[ \t]+$/m, `${rel} has trailing whitespace`);
        if (rel !== SELF) assert.doesNotMatch(source, /(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)|custom-shadow|border-card-border|z-\[\d+\]/, rel);
    }
});

test('static: the helper is pure, prose free and exports the wired surface', () => {
    for (const name of ['buildRouteDirectory', 'scanRouteCandidates', 'serializeRouteTargets', 'validateRouteJSON', 'routeReplacementSummary', 'mergeRouteCandidates']) {
        assert.equal(typeof j[name], 'function', name);
    }
    const source = read(MODULE);
    assert.doesNotMatch(source, /[\u4e00-\u9fff]/, 'user-visible prose belongs to text.ts');
    assert.doesNotMatch(source, /\b(claude|opus|gemini|deepseek|qwen|kimi|gpt-?\d)\b/i, 'no fake model names');
    assert.doesNotMatch(source, /fetch\(|apiClient|useQuery|useState/, 'pure logic only');
});

const ISSUE_CODES = [
    'syntax', 'shape', 'rowNotObject', 'rowRequestModel', 'rowUpstreamModel', 'rowChannelId', 'rowChannelMissing', 'rowMode',
    'rowEnabled', 'rowWeight', 'rowPriority', 'rowPriorityOverridden', 'rowBillingSource', 'rowBillingOverride', 'rowFallbackMode',
    'rowDuplicate', 'rowModeConflict', 'rowFallbackConflict', 'rowPriorityConflict', 'rowUnsupported', 'rowUpstreamMapped', 'jsonEmpty',
];

test('static: all 22 issue codes resolve in text.ts and errors are exactly that text', () => {
    const params = {
        row: 7, channel: 3, model: 'alpha-model', first: 1, second: 2, firstValue: 1, secondValue: 6,
        upstream: 'up-model', request: 'req-model', mapped: 'map-model',
    };
    assert.equal(ISSUE_CODES.length, 22);
    for (const code of ISSUE_CODES) {
        const key = `routes.jsonIssue.${code}`;
        const sentence = planText.accessPlanText(key, params);
        assert.notEqual(sentence, key, `${key} is not in text.ts`);
        assert.doesNotMatch(sentence, /\{\w+\}/, `${key} has an unfilled placeholder`);
    }
    assert.equal(issuesOf([line({ channel_id: 0 })]).errors[0], planText.accessPlanText('routes.jsonIssue.rowChannelId', { row: 1 }));
});

test('static: the panel drops the old copy keys and fake placeholders, keeps jsonHelp', () => {
    const banned = ['setupTitle', 'setupHint', 'groupRouteHint', 'canvasHint', 'jsonPlaceholder'];
    const files = tree('src/components/modules/access-plan').filter((file) => /\.tsx?$/.test(file));
    assert.ok(files.length > 0);
    for (const rel of files) {
        const source = read(rel);
        for (const key of banned) assert.ok(!source.includes(`routes.${key}`), `${rel} still references routes.${key}`);
        assert.doesNotMatch(source, /claude-fable-5|gpt-5\.5/, `${rel} carries a fake model name`);
        assert.doesNotMatch(source, /<select\b/, `${rel} is using a native <select>`);
    }
    const panel = read(PANEL);
    assert.ok(panel.includes("t('routes.jsonHelp')"), 'jsonHelp stays the single boundary note');
    assert.ok(panel.includes("t('routes.jsonHelpLabel')"));
    assert.doesNotMatch(panel, /#[0-9a-fA-F]{3,8}\b/, 'no raw hex colors');
    assert.match(panel, /border-border|bg-card|rounded-2xl/, 'design tokens in use');
});
