const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const MOD = 'src/components/modules/access-plan';
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');
const aliases = load('src/lib/model-aliases.ts');
const members = load(`${MOD}/route-members.ts`);
const helpers = load(`${MOD}/helpers.ts`, { '@/lib/model-aliases': aliases });
const guards = load(`${MOD}/create-plan-guard.ts`);
const text = load(`${MOD}/text.ts`);

const target = (over = {}) => ({
    request_model: 'deepseek-v4.1-flash',
    channel_id: 5,
    upstream_model: 'deepseek-v4.1-flash',
    priority: 7,
    weight: 0.4,
    enabled: true,
    mode: 6,
    priority_overridden: true,
    fallback_mode: 'none',
    ...over,
});

test('disabled rows: only disabled channels actually present in the draft are sent raw', () => {
    const channels = [{ id: 1, enabled: true }, { id: 5, enabled: false }, { id: 9, enabled: false }];
    const rows = [target({ channel_id: 1 }), target({ channel_id: 5 })];
    assert.deepEqual([...members.disabledRouteTargetChannelIds(rows, channels)], [5], 'absent disabled channels are not invented');
    assert.deepEqual([...members.disabledRouteTargetChannelIds([target({ channel_id: 9 })], channels)], [9]);
    assert.deepEqual([...members.disabledRouteTargetChannelIds([target({ channel_id: 1 })], channels)], []);
});

test('route save sends disabled-channel rows raw, so a disabled-only rule keeps its config in the payload', () => {
    const editable = target({ channel_id: 1, request_model: 'gpt-5.2', upstream_model: 'gpt-5.2', priority: 1 });
    const parked = target();
    const split = members.splitRouteTargetsByChannel([editable, parked], new Set([5]));
    assert.deepEqual(split.normalized, [editable]);
    assert.deepEqual(split.raw, [parked], 'disabled row keeps priority / weight / mode / fallback untouched');
    assert.equal(split.raw[0], parked, 'the same object is carried through, not a normalized copy');
    const onlyParked = members.splitRouteTargetsByChannel([parked], new Set([5]));
    assert.equal(onlyParked.normalized.length, 0);
    const rawPayload = onlyParked.raw.map((row) => helpers.withoutPromptFields(row));
    assert.equal(rawPayload.length, 1, 'disabled-only payload is NON-empty, so the request_model rule survives');
    assert.deepEqual(rawPayload[0], parked, 'outgoing raw row keeps every non-prompt field unchanged');
});

test('route JSON replacement follows the preview byte-for-byte; deleted rows are not silently re-added', () => {
    const src = read(`${MOD}/hooks/use-route-targets-editor.ts`);
    assert.doesNotMatch(src, /restoreDisabledMemberTargets|partitionRouteTargets|disabledMemberChannelIds/);
    assert.match(src, /const next = nextTargets\.map\(\(target\) => \{/);
    const json = read(`${MOD}/components/route-json-editor.tsx`);
    assert.doesNotMatch(json, /restoreDisabledMemberTargets/);
    assert.match(json, /routeReplacementSummary\(targets, validation\.targets\)/);
});

test('new plan guard: only a successfully resolved list enables creation or claims the default', () => {
    assert.equal(guards.isPlanListReady({ isSuccess: false, hasData: false }), false, 'loading is not empty');
    assert.equal(guards.isPlanListReady({ isSuccess: false, hasData: true }), false, 'failed refetch is not resolved');
    assert.equal(guards.isPlanListReady({ isSuccess: true, hasData: true }), true);
    assert.equal(guards.shouldCreateAsDefault({ listReady: false, planCount: 0 }), false, 'unknown list must not steal default');
    assert.equal(guards.shouldCreateAsDefault({ listReady: true, planCount: 0 }), true);
    assert.equal(guards.shouldCreateAsDefault({ listReady: true, planCount: 1 }), false);
});

test('source: full save appends raw disabled rows, validates every outgoing row, and trusts the echo', () => {
    const src = read(`${MOD}/hooks/use-route-targets-editor.ts`);
    assert.match(src, /splitRouteTargetsByChannel\(/);
    assert.match(src, /disabledRouteTargetChannelIds\(nextTargets, channels\)/);
    assert.match(src, /const invalid = targets\.some/);
    assert.match(src, /targets: \[[\s\S]*?\.\.\.normalizedTargets\.map\(/, 'payload starts with normalized editable rows');
    assert.match(src, /\.\.\.rawRows\.map\(\(target\) => withoutPromptFields\(target\)\)/, 'raw disabled rows are appended to the payload');
    assert.match(src, /const fresh = \(outcome\.value\.route_targets \?\? \[\]\)\.map\(cleanRouteTargetModels\)/, 'success echo is authoritative');
    assert.doesNotMatch(src, /restoreDisabledMemberTargets|partitionRouteTargets|disabledMemberChannelIds|savableTargets/);
});

test('source: plan list loading/error never opens the create panel or seeds is_default', () => {
    const index = read(`${MOD}/index.tsx`);
    assert.match(index, /const listReady = isPlanListReady\(\{ isSuccess, hasData: planData !== undefined \}\)/);
    assert.match(index, /<CreatePlanPanel plans=\{orderedPlans\} listReady=\{listReady\}/);
    assert.match(index, /onClick=\{\(\) => void refetch\(\)\}/, 'failed list exposes a retry');
    const panel = read(`${MOD}/components/create-plan-panel.tsx`);
    assert.match(panel, /listReady: boolean/);
    assert.match(panel, /if \(!listReady\) return;/);
    assert.match(panel, /is_default: shouldCreateAsDefault\(\{ listReady, planCount: plans\.length \}\)/);
    assert.match(panel, /disabled=\{!listReady \|\| exists \|\| createPlan\.isPending\}/);
    assert.match(panel, /disabled=\{!listReady \|\| !canCreateCustom \|\| createPlan\.isPending\}/);
});

test('copy: the new plan-list guard strings all resolve', () => {
    for (const key of ['list.retry', 'list.unavailable', 'create.listUnavailable']) {
        const sentence = text.accessPlanText(key);
        assert.notEqual(sentence, key, `${key} is missing from text.ts`);
        assert.ok(sentence.length > 0);
    }
    assert.equal(text.accessPlanText('list.retry'), '重试');
});
