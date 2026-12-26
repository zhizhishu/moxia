// Run from web/: node --test tests/redact-scope.test.cjs
// 脱敏保护范围（保存态 / 草稿）与渠道覆盖统计的契约：
//   - normalizeRedactScope：七个键走共享归一，legacy_derived 只认严格的 true；
//   - channelScopeCoverage：目标 = 没有方案（plan 0）+ 每个在册方案，逐条按 policyScopeAllows 判定；
//   - redactScopeKey：草稿与保存态的比较口径（顺序、重复项、脏值都不影响结论）；
//   - 静态接线：范围卡在 TelemetryPanel 与 EventStream 之间，渠道卡只剩 redact_flags 编辑。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

// redact.ts 的装载 mock 与 redact-telemetry.test.cjs 完全一致：react-query 四个钩子、apiClient、logger。
const api = load('src/api/endpoints/redact.ts', {
    '@tanstack/react-query': {
        useQuery: () => ({}),
        useInfiniteQuery: () => ({}),
        useMutation: () => ({}),
        useQueryClient: () => ({}),
    },
    '../client': { apiClient: { get: () => Promise.resolve(), post: () => Promise.resolve() } },
    '@/lib/logger': { logger: { error: () => {} } },
});
// 纯函数、只 import common/policy-scope（相对路径）：不需要任何 mock。
const helper = load('src/components/modules/redact/redact-scope.ts');

const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');
const source = (file) => read(`src/components/modules/redact/${file}`);

// VIP = #3，SVIP = #7，渠道 A = #12；覆盖目标恒为 plan 0 + 这两个方案。
const PLANS = [3, 7];
const CHANNEL_A = 12;
const CHANNEL_B = 34;

const policy = (overrides = {}) => ({
    scope: 'channels',
    plan_ids: [],
    channel_ids: [],
    plan_channels: [],
    exclude_plan_ids: [],
    exclude_channel_ids: [],
    exclude_plan_channels: [],
    ...overrides,
});

const coverage = (value, channelID = CHANNEL_A, planIDs = PLANS) =>
    helper.channelScopeCoverage(value, channelID, planIDs);

// ── normalizeRedactScope：共享归一 + legacy_derived ─────────────────────────

test('normalizeRedactScope: empty and junk input become an off scope with empty groups', () => {
    const empty = {
        scope: 'off', plan_ids: [], channel_ids: [], plan_channels: [],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [],
    };
    assert.deepEqual(api.normalizeRedactScope(null), empty);
    assert.deepEqual(api.normalizeRedactScope(undefined), empty);
    assert.deepEqual(api.normalizeRedactScope('global'), empty, '非对象不当范围用');
    assert.deepEqual(api.normalizeRedactScope({ scope: 'channels', plan_ids: null, channel_ids: undefined }),
        { ...empty, scope: 'channels' }, 'null / 缺字段的组就是空数组，模式原样归一到白名单里');
});

test('normalizeRedactScope: mode/ids/pairs normalize; bad ids and half pairs are dropped', () => {
    const value = api.normalizeRedactScope({
        scope: ' CUSTOM ',
        plan_ids: [12, 12, 3, 0, -3, 7.5, '9', null, true],
        channel_ids: {},
        plan_channels: [
            { plan_id: 7, channel_id: 12 }, { plan_id: 3, channel_id: 34 }, { plan_id: 7, channel_id: 12 },
            { plan_id: 0, channel_id: 12 }, { plan_id: 3, channel_id: 0 }, { plan_id: 3 }, null, 'x',
        ],
        exclude_plan_ids: ['3', NaN],
        exclude_channel_ids: [34, 34],
        exclude_plan_channels: [{ plan_id: 7, channel_id: 34 }],
    });
    assert.equal(value.scope, 'channels', '历史值 custom 归一成 channels');
    assert.deepEqual(value.plan_ids, [3, 12]);
    assert.deepEqual(value.channel_ids, []);
    assert.deepEqual(value.plan_channels, [{ plan_id: 3, channel_id: 34 }, { plan_id: 7, channel_id: 12 }]);
    assert.deepEqual(value.exclude_plan_ids, []);
    assert.deepEqual(value.exclude_channel_ids, [34]);
    assert.deepEqual(value.exclude_plan_channels, [{ plan_id: 7, channel_id: 34 }]);
    assert.equal(api.normalizeRedactScope({ scope: 'GLOBAL' }).scope, 'global');
    assert.equal(api.normalizeRedactScope({ scope: 'nonsense' }).scope, 'off', '未知模式只可能少脱敏');
});

test('normalizeRedactScope: legacy_derived only survives as a strict boolean true', () => {
    const derived = api.normalizeRedactScope({ scope: 'global', legacy_derived: true });
    assert.equal(derived.legacy_derived, true);
    assert.equal(derived.scope, 'global');
    for (const junk of ['true', 1, {}, [], 'yes', false, null]) {
        const value = api.normalizeRedactScope({ scope: 'global', legacy_derived: junk });
        assert.equal(Object.hasOwn(value, 'legacy_derived'), false, `${String(junk)} 不能冒充旧版推导`);
    }
});

// ── channelScopeCoverage：渠道在三类目标（plan 0 / VIP / SVIP）下的覆盖 ──────

test('coverage: global redacts the channel for plans and for keys without a plan', () => {
    assert.deepEqual(coverage(policy({ scope: 'global' })), { kind: 'all', covered: 3, total: 3 });
});

test('coverage: whole VIP only keeps SVIP -> the same channel passing through', () => {
    assert.deepEqual(coverage(policy({ plan_ids: [3] })), { kind: 'partial', covered: 1, total: 3 });
});

test('coverage: global minus SVIP -> channel A is partial, and channel B stays all', () => {
    const value = policy({ scope: 'global', exclude_plan_channels: [{ plan_id: 7, channel_id: CHANNEL_A }] });
    assert.deepEqual(coverage(value), { kind: 'partial', covered: 2, total: 3 });
    assert.deepEqual(coverage(value, CHANNEL_B), { kind: 'all', covered: 3, total: 3 }, '排除只认那一对');
});

test('coverage: channels mode with only VIP -> channel A is one target out of three', () => {
    const value = policy({ plan_channels: [{ plan_id: 3, channel_id: CHANNEL_A }] });
    assert.deepEqual(coverage(value), { kind: 'partial', covered: 1, total: 3 });
    assert.deepEqual(coverage(value, CHANNEL_B), { kind: 'none', covered: 0, total: 3 });
});

test('coverage: whole channel A is every target, minus SVIP -> A it is partial', () => {
    assert.deepEqual(coverage(policy({ channel_ids: [CHANNEL_A] })), { kind: 'all', covered: 3, total: 3 });
    assert.deepEqual(
        coverage(policy({ channel_ids: [CHANNEL_A], exclude_plan_channels: [{ plan_id: 7, channel_id: CHANNEL_A }] })),
        { kind: 'partial', covered: 2, total: 3 },
    );
    assert.deepEqual(
        coverage(policy({ channel_ids: [CHANNEL_A], exclude_channel_ids: [CHANNEL_A] })),
        { kind: 'none', covered: 0, total: 3 },
        '整渠道排除盖过整渠道包含',
    );
});

test('coverage: off or an unselected channel is none — never a silent all', () => {
    assert.deepEqual(coverage(policy({ scope: 'off', channel_ids: [CHANNEL_A] })), { kind: 'none', covered: 0, total: 3 });
    assert.deepEqual(coverage(policy({ scope: 'bogus', channel_ids: [CHANNEL_A] })), { kind: 'none', covered: 0, total: 3 });
    assert.deepEqual(coverage(policy({ channel_ids: [CHANNEL_B] })), { kind: 'none', covered: 0, total: 3 });
});

test('coverage: plan 0 counts once; junk plan ids cannot inflate the denominator', () => {
    assert.deepEqual(coverage(policy({ channel_ids: [CHANNEL_A] }), CHANNEL_A, []), { kind: 'all', covered: 1, total: 1 },
        '没有在册方案时，整渠道包含就是唯一目标');
    assert.deepEqual(coverage(policy(), CHANNEL_A, []), { kind: 'none', covered: 0, total: 1 });
    assert.equal(coverage(policy({ scope: 'global' }), CHANNEL_A, [3, 3, 0, -1, 7.5]).total, 2,
        '重复 / 0 / 负数 / 小数都不进目标数');
    assert.deepEqual(coverage(policy({ scope: 'global' }), 0, PLANS), { kind: 'none', covered: 0, total: 3 },
        '非法渠道号不冒充覆盖');
});

// ── redactScopeKey / sameRedactScope：动作行只认真的改动 ─────────────────────

test('draft compare: order and duplicates collapse, real edits do not', () => {
    const saved = policy({ plan_ids: [3, 7], channel_ids: [CHANNEL_A] });
    assert.equal(helper.redactScopeKey(saved), helper.redactScopeKey(policy({ plan_ids: [7, 3, 3], channel_ids: [CHANNEL_A] })));
    assert.equal(helper.sameRedactScope(saved, policy({ plan_ids: [7, 3], channel_ids: [CHANNEL_A] })), true);
    assert.equal(helper.redactScopeKey({ ...saved, scope: ' CUSTOM ' }), helper.redactScopeKey(saved),
        '模式先归一，大小写/空白不算改动');
    assert.notEqual(helper.redactScopeKey({ ...saved, scope: 'global' }), helper.redactScopeKey(saved));
    assert.notEqual(helper.redactScopeKey({ ...saved, plan_ids: [3] }), helper.redactScopeKey(saved));
    assert.notEqual(helper.redactScopeKey({ ...saved, exclude_plan_ids: [3] }), helper.redactScopeKey(saved));
    assert.notEqual(
        helper.redactScopeKey({ ...saved, plan_channels: [{ plan_id: 3, channel_id: 7 }] }),
        helper.redactScopeKey(saved),
    );
    assert.equal(helper.sameRedactScope({ ...saved, plan_channels: null }, saved), true, 'null 数组就是空');
});

// ── 静态接线：卡片的输入、位置与「不再写 redact_enabled」 ────────────────────

test('scope card: shared gateway picker fed by the scope hooks and both lookups', () => {
    const card = source('RedactScopeCard.tsx');
    assert.match(card, /<PlanChannelScopePicker/);
    assert.match(card, /mode="gateway"/);
    assert.match(card, /useRedactScope\(\)/);
    assert.match(card, /useSaveRedactScope\(\)/);
    assert.match(card, /useAccessPlanList\(\)/);
    assert.match(card, /useChannelList\(\)/);
    assert.match(card, /lookupsReady=\{plansLoaded && channelsLoaded\}/);
    assert.match(card, /disabled=\{saving \|\| !scopeLoaded\}/, '保存中或范围还没读到时锁住选择器');
    assert.match(card, /const showActions = scopeLoaded && \(dirty \|\| Boolean\(saved\?\.legacy_derived\)\)/,
        '范围读到了，且改动过或旧版推导时才给动作行');
    assert.match(card, /\{showActions \?/);
    assert.match(card, /setDraft\(savedScope\)/, '撤销回到保存态');
    assert.match(card, /legacy_derived/);
    assert.match(card, /t\('scopeCard\.legacyChip'\)/);
    assert.match(card, /t\('scopeCard\.inactiveHint'\)/);
    assert.match(card, /t\('scopeCard\.save'\)/);
    assert.match(card, /t\('scopeCard\.revert'\)/);
    assert.match(card, /t\('toast\.saved'\)/);
    assert.match(card, /getApiErrorMessage\(error\)/);
    // 唯一的 D3 表面：卡壳用 Surface，选择器本身不套卡
    assert.equal((card.match(/<Surface>/g) || []).length, 1);
});

test('scope card sits between the telemetry band and the event stream', () => {
    const page = source('index.tsx');
    const telemetry = page.indexOf('<TelemetryPanel');
    const scopeCard = page.indexOf('<RedactScopeCard');
    const events = page.indexOf('<EventStream');
    assert.ok(telemetry > 0 && scopeCard > 0 && events > 0, '三个分区都必须还在页面上');
    assert.ok(telemetry < scopeCard && scopeCard < events, '顺序：TelemetryPanel → RedactScopeCard → EventStream');
    assert.match(page, /<RedactScopeCard masterEnabled=\{masterEnabled\} \/>/);
    assert.match(page, /onMasterChange=\{saveMaster\}/, '总开关仍留在顶部实证带');
    // 其余分区原样保留
    for (const marker of ['<ChannelRedactCard stats={statsQuery.data} />', '<RedactGlobalCard />', '<RedactTestCard />']) {
        assert.ok(page.includes(marker), `index.tsx 必须保留 ${marker}`);
    }
});

test('channel card: detector rules stay, per-channel redact_enabled and its grouping are gone', () => {
    const card = source('ChannelRedactCard.tsx');
    assert.match(card, /redact_flags/);
    assert.doesNotMatch(card, /redact_enabled\s*:/, '范围矩阵是唯一来源，不再写每渠道开关');
    assert.doesNotMatch(card, /raw\.redact_enabled/, '也不再读每渠道开关');
    assert.doesNotMatch(card, /<Switch/);
    assert.doesNotMatch(card, /role="tablist"|groupActive|groupInactive/, '按开关分组的分段条随开关一起下掉');
    assert.match(card, /<DetectorPicker[\s\S]*?scope="channel"/);
    assert.match(card, /const channelFlags = \(raw\.redact_flags \?\? ''\)\.trim\(\);/);
    assert.match(card, /onChange=\{\(next\) => patchChannel\(\{ id: raw\.id, expected_revision: raw\.config_revision \?\? 0, redact_flags: next \}\)\}/);
    assert.match(card, /redact_flags: ''/, '恢复继承全局默认仍在');
    assert.match(card, /channelScopeCoverage\(/, '覆盖状态必须来自已保存范围');
    assert.match(card, /if \(!savedScope \|\| !channels \|\| !planList\) return map;/,
        '方案表没到之前不算覆盖：分母不完整时显示中性的「—」，不闪「不脱敏」');
    assert.match(card, /COVERAGE_RANK/, '排序按覆盖档而不是旧渠道开关');
    assert.match(card, /t\('coverage\.all'\)|t\('coverage\.partial'|t\('coverage\.none'\)/);
});

test('scope card: an unloaded or failed scope can never overwrite the stored value', () => {
    const card = source('RedactScopeCard.tsx');
    // 读取态 / 错误态 / 重试都从同一份查询里拿，不靠草稿自己猜。
    assert.match(card, /isSuccess: scopeLoaded/);
    assert.match(card, /isError: scopeFailed/);
    assert.match(card, /isFetching: scopeFetching/);
    assert.match(card, /refetch: refetchScope/);
    // 出错：一条 role="alert" + 重试顶替选择器，不渲染可编辑的空白范围。
    assert.match(card, /\{scopeFailed \?/);
    assert.match(card, /role="alert"/);
    assert.match(card, /t\('scopeCard\.loadFailed'\)/);
    assert.match(card, /t\('scopeCard\.retry'\)/);
    assert.match(card, /disabled=\{scopeFetching\}/);
    assert.match(card, /onClick=\{\(\) => void refetchScope\(\)\}/);
    const failedAt = card.indexOf('{scopeFailed ?');
    const pickerAt = card.indexOf('<PlanChannelScopePicker');
    assert.ok(failedAt > 0 && pickerAt > failedAt, '选择器只能出现在「没出错」那条分支里');
});

test('detector hint: stopping a channel points at the scope card, not a removed per-channel switch', () => {
    const picker = source('DetectorPicker.tsx');
    assert.match(picker, /channel: '[^']*请在「脱敏范围」里排除这个渠道/);
    assert.doesNotMatch(picker, /这个渠道的脱敏开关/, '每渠道开关已经不在了，不能再让人去找它');
    assert.doesNotMatch(picker, /停用走该渠道开关/);
});

test('api: one scope key, POST returns the saved scope, red-team preview is refreshed', () => {
    const apiSource = read('src/api/endpoints/redact.ts');
    assert.match(apiSource, /queryKey: \['redact', 'scope'\]/);
    assert.match(apiSource, /'\/api\/v1\/redact\/scope'/);
    assert.match(apiSource, /normalizePolicyScope\(scope\)/, '保存前先按共享口径归一');
    assert.match(apiSource, /setQueryData<RedactScope>\(\['redact', 'scope'\]/);
    assert.match(apiSource, /queryKey: \['redteam-lab', 'policy-preview'\]/);
});
