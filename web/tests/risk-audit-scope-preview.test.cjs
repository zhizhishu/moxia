'use strict';

// Run from web/: node --test tests/risk-audit-scope-preview.test.cjs
//
// 范围卡 / 记录卡的纯逻辑与静态契约（不跑组件、不发请求）：
//   - 标签：类型前缀（方案·/渠道·）+ 真实名称 + ID，查不到名字只显示 ID，绝不硬编码档名；
//   - 人话摘要：必须列出包含项与排除项的**具体名字/ID**，不能只说「排除 n 个」；
//   - 排除优先：整方案 / 整渠道 / 同名 pair 任一层命中都算「已排除」；
//   - 方案内渠道候选：同方案成员优先，其余真实渠道跟在后面（不预展开、不造笛卡尔积）；
//   - 记录卡的「方法 / 调用状态」：policy 行不套方法、未知 method 显示原值不猜 decisions、
//     只有「!called + pass/block + reason 为空」才判指纹命中；
//   - 静态证据：药丸整颗是按钮且手机 ≥44（不写紧凑退出属性）、栅格子项 min-w-0、
//     新增/改动生产文件 ≤500 物理行、无禁 token。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const scope = load('src/components/modules/risk-audit/scope-draft.ts');
const recordView = load('src/components/modules/risk-audit/record-view.ts');

const MODULE_DIR = path.join(__dirname, '..', 'src', 'components', 'modules', 'risk-audit');
const SHARED_DIR = path.join(__dirname, '..', 'src', 'components', 'common', 'policy-scope');
const readModule = (file) => fs.readFileSync(path.join(MODULE_DIR, file), 'utf8');
/** 共享策略范围模块（范围控件已抽到 common/policy-scope，静态断言跟着搬到真身所在文件）。 */
const readShared = (file) => fs.readFileSync(path.join(SHARED_DIR, file), 'utf8');
const readSrc = (rel) => fs.readFileSync(path.join(__dirname, '..', 'src', rel), 'utf8');

const PLANS = [{ id: 3, display_name: 'Pro 方案', member_channel_ids: [34, 12] }, { id: 7, display_name: '' }];
const CHANNELS = [{ id: 12, name: '上游 A' }, { id: 34, name: '' }, { id: 93, name: '上游 B' }];
const lookups = { plans: PLANS, channels: CHANNELS };

/** 翻译替身：回 key，带参数时把参数拼回去（摘要就靠这个验真实名称进没进去）。 */
const t = (key, params) => (params ? `${key} ${Object.values(params).map((value) => String(value)).join(' ')}` : key);

const config = (overrides = {}) => ({
    enabled: true,
    channel_id: 68,
    rules: [],
    model: 'gpt-x',
    threshold: 0,
    scope: 'channels',
    channel_ids: [],
    plan_ids: [],
    plan_channels: [],
    exclude_plan_ids: [],
    exclude_channel_ids: [],
    exclude_plan_channels: [],
    openai: null,
    ...overrides,
});

// ── 标签：类型前缀 + 真实名称/ID ──────────────────────────────────────────────

test('primitive labels show real names with ids and fall back to bare ids', () => {
    assert.equal(scope.channelLabel(12, CHANNELS), '#12 上游 A');
    assert.equal(scope.channelLabel(34, CHANNELS), '#34', '名字为空不补占位名');
    assert.equal(scope.channelLabel(99, CHANNELS), '#99', '查不到的渠道只显示 ID');
    assert.equal(scope.planLabel(3, PLANS), '#3 Pro 方案');
    assert.equal(scope.planLabel(7, PLANS), '#7');
});

test('typed labels keep plan and channel apart even with the same id', () => {
    assert.equal(scope.refLabel(t, scope.planRef(3), lookups), 'scope.planTitle·#3 Pro 方案');
    assert.equal(scope.refLabel(t, scope.channelRef(3), lookups), 'scope.channelTitle·#3');
    assert.equal(scope.refLabel(t, scope.comboRef({ plan_id: 3, channel_id: 12 }), lookups),
        'scope.planTitle·#3 Pro 方案 → scope.channelTitle·#12 上游 A');
    assert.equal(scope.refsLabel(t, [scope.planRef(3), scope.channelRef(93)], lookups),
        'scope.planTitle·#3 Pro 方案, scope.channelTitle·#93 上游 B');
});

test('labels never hardcode a plan or channel name', () => {
    const source = readModule('scope-draft.ts');
    assert.doesNotMatch(source, /Pro 方案|上游 A|默认方案|默认渠道/);
});

// ── 人话摘要：列出具体包含项 / 排除项 ────────────────────────────────────────

test('preview: off says nothing is audited', () => {
    assert.equal(scope.scopePreviewText(t, config({ scope: 'off' }), lookups), 'scope.previewOff');
});

test('preview: global names every excluded plan/channel instead of a count', () => {
    assert.equal(scope.scopePreviewText(t, config({ scope: 'global' }), lookups), 'scope.previewGlobal scope.noExcludes');
    assert.equal(
        scope.scopePreviewText(t, config({ scope: 'global', exclude_plan_ids: [3], exclude_channel_ids: [93] }), lookups),
        'scope.previewGlobal scope.planTitle·#3 Pro 方案, scope.channelTitle·#93 上游 B',
    );
});

test('preview: channels lists includes and the concrete exceptions', () => {
    assert.equal(scope.scopePreviewText(t, config({ scope: 'channels' }), lookups), 'scope.previewEmpty');
    assert.equal(
        scope.scopePreviewText(t, config({
            scope: 'channels',
            plan_ids: [3],
            channel_ids: [93],
            plan_channels: [{ plan_id: 3, channel_id: 12 }],
            exclude_channel_ids: [34],
        }), lookups),
        'scope.previewChannels scope.planTitle·#3 Pro 方案, scope.channelTitle·#93 上游 B, '
        + 'scope.planTitle·#3 Pro 方案 → scope.channelTitle·#12 上游 A scope.channelTitle·#34',
        '包含 3 项要列名字，排除项也要点名',
    );
    assert.equal(
        scope.scopePreviewText(t, config({ scope: 'channels', channel_ids: [12] }), lookups),
        'scope.previewChannels scope.channelTitle·#12 上游 A scope.noExcludes',
    );
});

test('exclude priority notice shows in global and channels modes, never in off', () => {
    assert.equal(scope.showsExcludePriority(config({ scope: 'off', exclude_channel_ids: [12] })), false);
    assert.equal(scope.showsExcludePriority(config({ scope: 'global' })), true);
    assert.equal(scope.showsExcludePriority(config({ scope: 'channels', exclude_plan_ids: [3] })), true);
});

// ── 排除优先：整方案 / 整渠道 / 同名 pair 都算 ───────────────────────────────

test('refExcluded covers whole-plan, whole-channel and exact pair exclusions', () => {
    const excludes = (overrides = {}) => ({
        plan_ids: [], channel_ids: [], plan_channels: [], ...overrides,
    });
    // 同名 pair
    assert.equal(scope.refExcluded(scope.comboRef({ plan_id: 3, channel_id: 12 }), excludes({ plan_channels: [{ plan_id: 3, channel_id: 12 }] })), true);
    // 整方案排除覆盖该方案下的 channel 组合
    assert.equal(scope.refExcluded(scope.comboRef({ plan_id: 3, channel_id: 12 }), excludes({ plan_ids: [3] })), true);
    // 整渠道排除也覆盖它
    assert.equal(scope.refExcluded(scope.comboRef({ plan_id: 3, channel_id: 12 }), excludes({ channel_ids: [12] })), true);
    // 不相干的不标
    assert.equal(scope.refExcluded(scope.comboRef({ plan_id: 3, channel_id: 12 }), excludes({ plan_ids: [7], channel_ids: [93] })), false);
    assert.equal(scope.refExcluded(scope.planRef(3), excludes({ plan_ids: [3] })), true);
    assert.equal(scope.refExcluded(scope.planRef(3), excludes({ channel_ids: [3] })), false, '方案项只被整方案排除命中');
    assert.equal(scope.refExcluded(scope.channelRef(3), excludes({ channel_ids: [3] })), true);
    assert.equal(scope.refExcluded(scope.channelRef(3), excludes({ plan_ids: [3] })), false, '渠道项只被整渠道排除命中');
});

// ── 目标集合增删、归一与写回 ─────────────────────────────────────────────────

test('toggle adds then removes the same target and never touches other groups', () => {
    let targets = { plan_ids: [], channel_ids: [93], plan_channels: [{ plan_id: 3, channel_id: 12 }] };
    targets = scope.toggleScopeTarget(targets, scope.planRef(7));
    targets = scope.toggleScopeTarget(targets, scope.planRef(3));
    assert.deepEqual(targets.plan_ids, [3, 7]);
    assert.deepEqual(targets.plan_channels, [{ plan_id: 3, channel_id: 12 }], '加方案不影响已有的 pair');
    targets = scope.toggleScopeTarget(targets, scope.planRef(7));
    assert.deepEqual(targets.plan_ids, [3]);
    // 同一 pair 再点一次就移除，别的档的 pair 不动。
    let combos = { plan_ids: [], channel_ids: [], plan_channels: [{ plan_id: 3, channel_id: 12 }, { plan_id: 7, channel_id: 12 }] };
    combos = scope.toggleScopeTarget(combos, scope.comboRef({ plan_id: 3, channel_id: 12 }));
    assert.deepEqual(combos.plan_channels, [{ plan_id: 7, channel_id: 12 }], '编辑一档不擦其他档的 pair');
});

test('multi-select values normalize into deduped positive ids', () => {
    assert.deepEqual(scope.parseScopeIDs(['12', '7', '12', '0', '-3', 'x', '7.5']), [7, 12]);
});

test('addScopeTarget only adds: re-picking the same pair changes nothing', () => {
    const start = {
        plan_ids: [],
        channel_ids: [],
        plan_channels: [{ plan_id: 3, channel_id: 12 }, { plan_id: 7, channel_id: 12 }],
    };
    assert.deepEqual(scope.addScopeTarget(start, scope.comboRef({ plan_id: 3, channel_id: 12 })).plan_channels,
        start.plan_channels, '同一个 pair 再选一次不删也不重复');
    assert.deepEqual(scope.addScopeTarget(start, scope.comboRef({ plan_id: 9, channel_id: 12 })).plan_channels, [
        { plan_id: 3, channel_id: 12 },
        { plan_id: 7, channel_id: 12 },
        { plan_id: 9, channel_id: 12 },
    ], '另一方案用同一渠道是「加一条」，不动已有 pair');
    // 删除只走药丸（toggle）：同一个 pair 点一次才移除。
    assert.deepEqual(scope.toggleScopeTarget(start, scope.comboRef({ plan_id: 3, channel_id: 12 })).plan_channels,
        [{ plan_id: 7, channel_id: 12 }]);
});

test('scopeFullyExcluded: only when every explicit include is covered by an exclusion', () => {
    assert.equal(scope.scopeFullyExcluded(config({ scope: 'channels', channel_ids: [12], exclude_channel_ids: [12] })), true);
    assert.equal(scope.scopeFullyExcluded(config({
        scope: 'channels',
        plan_ids: [3],
        plan_channels: [{ plan_id: 7, channel_id: 12 }],
        exclude_channel_ids: [12],
        exclude_plan_ids: [3],
    })), true, '整方案与整渠道分别盖住每一项');
    assert.equal(scope.scopeFullyExcluded(config({ scope: 'channels', channel_ids: [12], exclude_channel_ids: [93] })), false);
    assert.equal(scope.scopeFullyExcluded(config({ scope: 'channels' })), false, '没有显式包含不算「全被排除」');
    assert.equal(scope.scopeFullyExcluded(config({ scope: 'global', exclude_channel_ids: [12] })), false, 'global 没有包含项');
    assert.equal(scope.scopeFullyExcluded(config({ scope: 'global', plan_ids: [3], exclude_plan_ids: [3] })), false, 'global 模式下忽略残留的包含项');
});

test('withScopeTargets / withScopeExcludeTargets only touch their own three keys', () => {
    const base = config({ model: 'gpt-x', text_retention_days: 45, rules: [{ id: 'r1' }] });
    const included = scope.withScopeTargets(base, { plan_ids: [3], channel_ids: [12], plan_channels: [] });
    assert.deepEqual(included.plan_ids, [3]);
    assert.deepEqual(included.exclude_channel_ids, [], '包含改动不能顺手清排除');
    assert.equal(included.text_retention_days, 45);
    const excluded = scope.withScopeExcludeTargets(base, { plan_ids: [7], channel_ids: [93], plan_channels: [] });
    assert.deepEqual(excluded.exclude_plan_ids, [7]);
    assert.deepEqual(excluded.plan_ids, [], '排除改动不能顺手清包含');
    assert.deepEqual(excluded.rules, [{ id: 'r1' }]);
});

// ── 方案内渠道候选顺序（不预展开、不笛卡尔积） ───────────────────────────────

test('orderedComboChannels puts the plan members first, then the rest, no cartesian product', () => {
    const ordered = scope.orderedComboChannels(CHANNELS, PLANS[0]);
    assert.deepEqual(ordered.map((channel) => channel.id), [12, 34, 93], '成员优先且按 id，其余跟在后面');
    // 成员为空（自动纳入成员 / 还没勾）：所有真实渠道都在，按 id 排序。
    assert.deepEqual(scope.orderedComboChannels(CHANNELS, PLANS[1]).map((channel) => channel.id), [12, 34, 93]);
    assert.deepEqual(scope.orderedComboChannels(CHANNELS, undefined).map((channel) => channel.id), [12, 34, 93]);
    assert.equal(scope.orderedComboChannels(CHANNELS, PLANS[0]).length, CHANNELS.length, '只列真实渠道，不产生组合');
});

// ── 记录卡：方法 / 是否调用了上游 ─────────────────────────────────────────────

const record = (overrides = {}) => ({
    called: false,
    verdict: 'pass',
    method: 'decisions',
    policy_event: undefined,
    reason: undefined,
    ...overrides,
});

test('record method: policy has none, empty is legacy decisions, unknown stays unknown', () => {
    assert.equal(recordView.recordMethod(record({ method: 'local' })), 'local');
    assert.equal(recordView.recordMethod(record({ method: 'openai' })), 'openai');
    assert.equal(recordView.recordMethod(record({ method: 'decisions' })), 'decisions');
    assert.equal(recordView.recordMethod(record({ method: '' })), 'decisions', '旧行空 method = decisions');
    assert.equal(recordView.recordMethod(record({ method: undefined })), 'decisions');
    assert.equal(recordView.recordMethod(record({ method: 'classifier' })), 'unknown', '未知非空 method 不猜成 decisions');
    assert.equal(recordView.recordMethod(record({ policy_event: 'initial_rejection', method: undefined })), null);
    assert.equal(recordView.recordMethod(record({ policy_event: 'admin_release', method: 'decisions' })), null);
});

test('record call state: called means a real upstream call', () => {
    assert.equal(recordView.recordCallState(record({ called: true })), 'upstream');
    assert.equal(recordView.recordCallState(record({ called: true, method: 'openai' })), 'upstream');
    assert.equal(recordView.recordCallState(record({ called: true, method: 'local' })), 'upstream');
});

test('record call state: OpenAI clean pass without an upstream call is cached; local and timeout are not', () => {
    assert.equal(recordView.recordCallState(record({ method: 'local', verdict: 'block' })), 'notCalled');
    assert.equal(recordView.recordCallState(record({ method: 'openai', verdict: 'pass' })), 'cache');
    assert.equal(recordView.recordCallState(record({ method: 'openai', verdict: 'unaudited', reason: 'timeout' })), 'notCalled');
});

test('record call state: unknown method never turns into a cache hit', () => {
    assert.equal(recordView.recordCallState(record({ method: 'classifier', verdict: 'pass', reason: undefined })), 'notCalled');
    assert.equal(recordView.recordCallState(record({ method: 'classifier', verdict: 'block' })), 'notCalled');
});

test('record call state: policy rows are not audit calls at all', () => {
    assert.equal(recordView.recordCallState(record({ policy_event: 'initial_rejection', method: undefined, verdict: 'block' })), 'notCalled');
    assert.equal(recordView.recordCallState(record({ policy_event: 'replay_blocked', method: 'decisions', verdict: 'block' })), 'notCalled');
});

test('record call state: decisions audited without a call is the fingerprint cache path', () => {
    assert.equal(recordView.recordCallState(record({ method: 'decisions', verdict: 'pass' })), 'cache');
    assert.equal(recordView.recordCallState(record({ method: 'decisions', verdict: 'block' })), 'cache');
    assert.equal(recordView.recordCallState(record({ method: '', verdict: 'pass' })), 'cache', '旧行同样按当前链路读');
});

test('record call state: any reason / unaudited / released means not called, never cache', () => {
    for (const reason of ['partially uncovered: categories', 'uncovered input: multipart', 'no caller', 'timeout']) {
        assert.equal(recordView.recordCallState(record({ verdict: 'pass', reason })), 'notCalled', `reason=${reason}`);
        assert.equal(recordView.recordCallState(record({ verdict: 'block', reason })), 'notCalled', `block reason=${reason}`);
    }
    assert.equal(recordView.recordCallState(record({ verdict: 'unaudited', reason: 'config_incomplete' })), 'notCalled');
    assert.equal(recordView.recordCallState(record({ verdict: 'pass', reason: 'config_incomplete' })), 'notCalled');
    assert.equal(recordView.recordCallState(record({ verdict: 'released' })), 'notCalled');
});

test('record: config_incomplete is recognised inside joined reasons (no executable rule)', () => {
    assert.equal(recordView.recordConfigIncomplete({ reason: 'config_incomplete' }), true);
    assert.equal(recordView.recordConfigIncomplete({ reason: 'decisions: config_incomplete' }), true, '后端把方法名前缀拼进 reason');
    assert.equal(recordView.recordConfigIncomplete({ reason: 'openai: timeout; decisions: config_incomplete' }), true);
    assert.equal(recordView.recordConfigIncomplete({ reason: 'partially uncovered: categories' }), false);
    assert.equal(recordView.recordConfigIncomplete({}), false);
    // 这类记录一律「未调用」，也不判缓存（即使 verdict 是 pass）。
    assert.equal(recordView.recordCallState(record({ verdict: 'pass', reason: 'decisions: config_incomplete' })), 'notCalled');
});

// Exercise the page's actual picker callback, not the retired adapter or a copy of its save logic.
test('RiskScope saves all six target sets, disables on off, and never re-enables implicitly', () => {
    const { withPolicyScope } = load('src/components/common/policy-scope/scope-logic.ts');
    const { RiskScope } = load('src/components/modules/risk-audit/risk-scope.tsx', {
        'next-intl': { useTranslations: () => t },
        '../../common/policy-scope': { PlanChannelScopePicker: 'live-picker', withPolicyScope },
        '../../common/policy-scope/PlanMatrixGrid': { matrixCopyFor: () => ({}) },
        './risk-fields': { Card: 'card', CardBody: 'body' },
    });
    const saves = [];
    const state = { draft: config(), plans: PLANS, channels: CHANNELS, locale: 'en', saveScope: (next) => saves.push(next) };
    const renderPicker = () => {
        const children = RiskScope({ state }).props.children.props.children.props.children;
        const picker = children.find((child) => child?.type === 'live-picker');
        assert.ok(picker, 'scope card must delegate to the shared picker');
        assert.equal(picker.props.value, state.draft, 'show the last saved selection');
        return picker.props;
    };
    const targets = {
        scope: 'channels', plan_ids: [3], channel_ids: [12], plan_channels: [{ plan_id: 3, channel_id: 12 }],
        exclude_plan_ids: [7], exclude_channel_ids: [93], exclude_plan_channels: [{ plan_id: 3, channel_id: 34 }],
    };
    const original = state.draft;
    renderPicker().onChange(targets);
    assert.deepEqual(saves[0], { ...original, ...targets });
    state.draft = saves[0];
    renderPicker().onChange({ ...targets, scope: 'off' });
    assert.deepEqual(saves[1], { ...original, ...targets, scope: 'off', enabled: false });
    state.draft = saves[1];
    renderPicker().onChange(targets);
    assert.deepEqual(saves[2], { ...original, ...targets, enabled: false });
    assert.equal(saves.length, 3, 'one write per action');
});

// ── 静态证据：触控 / 栅格 / 行数 / 禁 token ─────────────────────────────────

const CHANGED_FILES = [
    path.join('api', 'endpoints', 'request-audit.ts'),
    path.join('components', 'modules', 'risk-audit', 'index.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-overview.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-scope.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-fields.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-methods.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-records.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-rules.tsx'),
    path.join('components', 'modules', 'risk-audit', 'rule-dialog.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-cost.tsx'),
    path.join('components', 'modules', 'risk-audit', 'use-risk-audit-page.tsx'),
    path.join('components', 'common', 'policy-scope', 'ScopeSide.tsx'),
    path.join('components', 'modules', 'risk-audit', 'scope-draft.ts'),
    path.join('components', 'modules', 'risk-audit', 'record-view.ts'),
    path.join('components', 'modules', 'risk-audit', 'rule-draft.ts'),
    path.join('components', 'modules', 'risk-audit', 'sample-viewer.ts'),
    path.join('components', 'modules', 'risk-audit', 'scope-disclosure.tsx'),
    path.join('components', 'modules', 'risk-audit', 'cost-series.ts'),
    path.join('components', 'modules', 'risk-audit', 'connectivity-glyph.tsx'),
    path.join('components', 'modules', 'risk-audit', 'risk-rule-controls.tsx'),
    path.join('components', 'common', 'policy-scope', 'PlanMatrixGrid.tsx'),
    path.join('components', 'common', 'policy-scope', 'PlanChannelScopePicker.tsx'),
    path.join('components', 'modules', 'risk-audit', 'record-detail-sheet.tsx'),
];

test('every changed production file stays within 500 physical lines', () => {
    for (const rel of CHANGED_FILES) {
        const lines = readSrc(rel).split('\n').length - 1;
        assert.ok(lines > 0, `${rel}: 文件要能读到`);
        assert.ok(lines <= 500, `${rel}: ${lines} 行，超过 500 行上限`);
    }
});

test('no non-8pt spacing, ghost utility or bare z-index creeps into the changed files', () => {
    for (const rel of CHANGED_FILES) {
        const source = readSrc(rel);
        assert.doesNotMatch(source, /(?<![\w-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|pt|pr|pb|pl|m|mx|my|mt|mr|mb|ml|gap|gap-x|gap-y|space-x|space-y)-(?:2\.5|3\.5)(?![\w.-])/,
            `${rel}: 非 8pt 间距`);
        assert.doesNotMatch(source, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])/, `${rel}: 幽灵类`);
        assert.doesNotMatch(source, /(?<![\w-])(?:[a-z0-9-]+:)*z-\[\d+\]/, `${rel}: 裸 z-index`);
    }
});

test('390px: the whole scope pill is a 44px-only button (no compact opt-out), long text truncates with title', () => {
    const scopeCard = readModule('risk-scope.tsx');
    const chip = readShared('ScopeChip.tsx');
    const picker = readShared('PlanChannelScopePicker.tsx');
    const side = readShared('ScopeSide.tsx');
    const labels = readShared('scope-labels.ts');
    // 药丸整颗是按钮：手机走全局 44px 底线，不写紧凑退出属性（芯片已抽到共享模块，断言跟着搬）。
    assert.match(chip, /<button\s+type="button"\s+aria-label=\{removeLabel\}/);
    assert.match(chip, /max-sm:min-h-11/, '手机上至少 44px 高');
    assert.doesNotMatch(chip, /data-compact/, '不靠退出 44px 底线换空间');
    assert.match(chip, /className="min-w-0 truncate" title=\{label\}/);
    // 符号 +/− 明确来自 tone，而不是靠颜色猜。
    assert.match(chip, /tone === 'included' \? '\+' : '−'/);
    // 选择器自己的名字跟对象走（选方案不能读成「渠道」）。
    assert.match(side, /ariaLabel=\{copy\.planTitle\}/);
    assert.match(side, /ariaLabel=\{copy\.channelTitle\}/);
    // 标题是「生效范围」；范围卡可折叠（标题后紧跟 collapsible 等属性）。
    assert.match(scopeCard, /<Card\s+title=\{t\('scope\.title'\)\}[^>]*\bcollapsible\b/, '范围卡可折叠（标题后紧跟 collapsible 等属性）');
    // 包含区与排除区的渠道占位各说各的（不复用「选择要处理的渠道」）。
    assert.match(scopeCard, /pickChannels: t\('decision\.scopePickChannels'\)/);
    assert.match(scopeCard, /pickChannel: t\('decision\.pickChannel'\)/);
    assert.match(side, /placeholder=\{tone === 'included' \? copy\.pickChannels : copy\.pickChannel\}/);
    // 方案内渠道只能用选择器「添加」（幂等），删除只走药丸：候选里先过滤已选。
    assert.match(side, /onChange\(addScopeTarget\(targets/);
    assert.match(side, /const taken = new Set\(targets\.plan_channels/);
    // 三段范围标签允许折行、手机上仍 44px。
    assert.match(picker, /itemClassName="min-w-0 flex-1 whitespace-normal text-center leading-5"/);
    // 卡片外层封口 + 预览能折行。
    assert.match(scopeCard, /className="min-w-0 max-w-full overflow-x-clip"/);
    assert.match(picker, /break-words text-xs leading-5 text-foreground/);
    // 类型前缀只来自词条（方案·/渠道· 两处都读相对 key）。
    assert.match(labels, /t\('scope\.planTitle'\)/);
    assert.match(labels, /t\('scope\.channelTitle'\)/);
    // 主布局间距用 8/16/24，不写 12px 的主节奏。
    for (const [name, source] of [['risk-scope.tsx', scopeCard], ['PlanChannelScopePicker.tsx', picker]]) {
        assert.doesNotMatch(source, /(?:^|["\s])(?:px-3|py-3|mt-3)(?=[\s"])/m, `${name}: 主布局间距走 8/16/24/32`);
    }
});

test('engine cards: neither connectivity label squeezes and the base saves independently', () => {
    const methods = readModule('risk-methods.tsx') + readModule('decision-base-card.tsx');
    assert.equal(methods.split('ml-auto flex min-w-0 flex-wrap items-center gap-2').length - 1, 2);
    assert.match(methods, /onClick=\{state\.saveBase\}/);
    assert.doesNotMatch(methods, /renderRiskMethods|decision\.threshold/);
    // 两个测试按钮都不挤压：保持整词、不 truncate、不靠 min-w-0 让位。
    const buttonCls = [...methods.matchAll(/className=\{cn\(btn, '([^']*)'\)\}/g)];
    assert.equal(buttonCls.length, 2, '两张卡各一个测试连通按钮');
    for (const [, cls] of buttonCls) {
        assert.match(cls, /\bwhitespace-nowrap\b/, '按钮标签不折行/不截断');
        assert.doesNotMatch(cls, /\btruncate\b|\bmin-w-0\b/, '按钮不被 truncate 或 min-w-0 挤压');
    }
    // 两段描述仍在（track6 固定了 openai.desc 的渲染），同一套排版、都在 CardBody 内。
    const descLines = methods.split('\n').filter((line) => /\{t\('(?:decision|openai)\.desc'\)\}/.test(line));
    assert.equal(descLines.length, 2, '两张卡各有一段描述（对称保留）');
    for (const line of descLines) {
        assert.match(line, /break-words text-xs leading-5 text-muted-foreground/, '两段描述同一套排版');
        assert.doesNotMatch(line, /px-4|sm:px-5/, '描述在 CardBody 内，不再单独塞横向内边距');
    }
});

test('records card keeps the 7-column desktop table inside its own scroller and mobile cards below md', () => {
    const records = readModule('risk-records.tsx');
    assert.match(records, /<div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto md:block">/);
    assert.match(records, /<table className="w-full min-w-\[\d+rem\] text-sm">/);
    assert.match(records, /<div className="md:hidden">/);
    assert.match(records, /colSpan=\{7\}/);
    assert.match(records, /t\('records\.colMethod'\)/);
});

// ── 总览芯片 / 每日微柱 / 指标格两种版式 ─────────────────────────────────

test('refParts: plan / channel / combo 拆成结构化段，名字只来自真实查表', () => {
    assert.deepEqual(scope.refParts(t, scope.planRef(3), lookups), [
        { kind: 'scope.planTitle', id: '#3', name: 'Pro 方案' },
    ]);
    assert.deepEqual(scope.refParts(t, scope.planRef(7), lookups), [
        { kind: 'scope.planTitle', id: '#7', name: '' },
    ], '方案名是空串：不编名字');
    assert.deepEqual(scope.refParts(t, scope.channelRef(34), lookups), [
        { kind: 'scope.channelTitle', id: '#34', name: '' },
    ], '渠道名是空串：不编名字');
    assert.deepEqual(scope.refParts(t, scope.channelRef(99), lookups), [
        { kind: 'scope.channelTitle', id: '#99', name: '' },
    ], '查不到的渠道只给 #id');
    assert.deepEqual(scope.refParts(t, scope.comboRef({ plan_id: 3, channel_id: 12 }), lookups), [
        { kind: 'scope.planTitle', id: '#3', name: 'Pro 方案' },
        { kind: 'scope.channelTitle', id: '#12', name: '上游 A' },
    ], 'combo 返回两段：方案 → 渠道');
});

// 纯函数、只有 import type：不需要任何 mock 就能 load。
const { costSeries } = load('src/components/modules/risk-audit/cost-series.ts');
const costRow = (date, openai, decisions, blocked) => ({
    date, openai_calls: openai, decisions_calls: decisions, blocked,
});

test('costSeries: 以 UTC 今天为锚向前 7 天，缺日补 0，窗口外的行忽略', () => {
    const series = costSeries([
        costRow('2026-12-10', 3, 5, 1),
        costRow('2026-12-07', 2, 0, 4),
        costRow('2026-12-01', 9, 9, 9),
    ], 7, new Date('2026-12-11T02:00:00Z'));
    assert.deepEqual(series.openai, [0, 0, 2, 0, 0, 3, 0], '今天没有审查时末格补 0');
    assert.deepEqual(series.decisions, [0, 0, 0, 0, 0, 5, 0]);
    assert.deepEqual(series.blocked, [0, 0, 4, 0, 0, 1, 0]);
    assert.equal(series.openai.length, 7);
});

test('costSeries: 跨月按 UTC 天数对齐（不经过本地时区）', () => {
    const series = costSeries([costRow('2026-11-28', 1, 0, 0), costRow('2026-12-01', 0, 2, 0)], 7, new Date('2026-12-01T23:59:59Z'));
    assert.deepEqual(series.openai, [0, 0, 0, 1, 0, 0, 0], '11-28 在 12-01 之前 3 天');
    assert.deepEqual(series.decisions, [0, 0, 0, 0, 0, 0, 2]);
    assert.deepEqual(series.blocked, [0, 0, 0, 0, 0, 0, 0]);
});

test('costSeries: 空数组或全是非法日期 → null（调用方据此不画假柱）', () => {
    assert.equal(costSeries([]), null);
    assert.equal(costSeries([
        costRow('', 1, 1, 1),
        costRow('2026/12/10', 1, 1, 1),
        costRow('not-a-date', 1, 1, 1),
    ]), null, '没有一行能解析日期就不给序列');
});

// 指标格：真实现 + 迷你 react（这里不调 hook，但模块顶层要能加载）；UI 原子全替身，
// 这样用例不依赖 Lane A 的 number-ticker / micro-bars 文件。
const { MetricTile } = load('src/components/modules/risk-audit/risk-fields.tsx', {
    react: { useState: (value) => [typeof value === 'function' ? value() : value, () => {}] },
    'lucide-react': new Proxy({}, { get: (_, name) => name }),
    '@/components/modules/user/components/ui-bits': { HelpTip: 'HelpTip' },
    '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
    '../../ui/number-ticker': { NumberTicker: 'NumberTicker' },
    '../../ui/micro-bars': { MicroBars: 'MicroBars' },
});

/** React 元素带 $$typeof/_owner 等字段，不能直接 deepEqual：只投影断言用得到的形状。 */
function shape(node) {
    if (Array.isArray(node)) return node.map(shape);
    if (!node || typeof node !== 'object') return node;
    return {
        type: node.type,
        className: node.props?.className,
        title: node.props?.title,
        slot: node.props?.['data-slot'],
        children: shape(node.props?.children),
    };
}

function walk(node, visit) {
    if (Array.isArray(node)) { node.forEach((child) => walk(child, visit)); return; }
    if (!node || typeof node !== 'object') return;
    visit(node);
    for (const value of Object.values(node.props ?? {})) walk(value, visit);
}

function textOf(node) {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return Array.isArray(node) ? node.map(textOf).join('') : textOf(node.props?.children);
}

const PICKED = (tree) => {
    const found = [];
    walk(tree, (node) => { if (node.type === 'NumberTicker' || node.type === 'MicroBars') found.push(node.type); });
    return found;
};

const PLAIN_OUTER = 'flex min-w-0 flex-col gap-2 max-sm:flex-row max-sm:items-baseline max-sm:justify-between';

test('MetricTile plain: 缺省版式与旧版逐字一致（费用卡零影响）', () => {
    const tree = MetricTile({ label: 'L', value: '42' });
    assert.equal(tree.props.className, PLAIN_OUTER);
    const [labelNode, valueNode] = tree.props.children;
    assert.equal(labelNode.props.className, 'whitespace-nowrap text-xs text-muted-foreground');
    assert.equal(labelNode.props.children, 'L');
    assert.equal(valueNode.props.className, 'text-2xl font-semibold leading-none tabular-nums');
    assert.equal(valueNode.props.title, '42');
    assert.equal(valueNode.props.children, '42');
    assert.deepEqual(shape(MetricTile({ label: 'L', value: '42', variant: 'plain', series: [1, 2, 3] })), shape(tree),
        'plain 分支不因新入参（variant/series）变形');
});

test('MetricTile kpi: 数字格用 kpi-cell + 按位滚动 + 真每日微柱', () => {
    const tree = MetricTile({ label: 'OpenAI', value: '42', variant: 'kpi', series: [1, 2, 3] });
    assert.equal(tree.props['data-slot'], 'kpi-cell');
    assert.deepEqual(PICKED(tree), ['NumberTicker', 'MicroBars'], '值滚动 + 微柱都在');
});

test('MetricTile kpi: 「—」不滚动也不画柱（请求中 / 报错 / 无数据绝不画假柱）', () => {
    const tree = MetricTile({ label: 'OpenAI', value: '—', variant: 'kpi', series: [1, 2, 3] });
    assert.equal(tree.props['data-slot'], 'kpi-cell');
    assert.deepEqual(PICKED(tree), [], '没有可解析的数字就不画');
    assert.match(textOf(tree), /—/);
});
