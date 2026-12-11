// Run from web/: node --test tests/redteam-policy.test.cjs
//
// 破甲实验的「模拟方案」：v1（RedTeamLab）与 v2（RedTeamV2）共用同一个下拉 + 一行预览结论，
// 运行时把 plan_id 一起发出去；历史行给出方案徽章与命中的提示词来源药丸。
// 方案清单只读 access-plan 的 React Query 缓存（useAccessPlanList），不另建清单、不写死 VIP/SVIP。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const SRC = path.join(__dirname, '..', 'src');
const read = (rel) => fs.readFileSync(path.join(SRC, rel), 'utf8');

const policy = read('components/modules/prompt/redteam-policy.tsx');
const lab = read('components/modules/prompt/RedTeamLab.tsx');
const v2 = read('components/modules/prompt/RedTeamV2.tsx');
const api = read('api/endpoints/redteam-lab.ts');
const apiV2 = read('api/endpoints/redteam-lab-v2.ts');

test('模拟方案下拉：0 号固定是「无 · 仅测渠道」，其余只来自活跃方案缓存', () => {
    assert.match(policy, /export function useAccessPlans\(\)/, '方案清单要有唯一入口');
    assert.match(policy, /useAccessPlanList\(\)/, '复用 access-plan 的同一份缓存，不另建查询');
    assert.match(policy, /\{ value: '0', label: t\('planNone'\) \}/, '第一项固定是仅测渠道');
    assert.match(policy, /display_name\?\.trim\(\) \|\| `#\$\{plan\.id\}`/, 'display_name 优先，缺省退回 #id');
    assert.doesNotMatch(policy, /VIP|SVIP/, '不许把方案档名写死在前端');
});

test('策略预览：只读 POST，键含 plan/channel/model，没有渠道或模型就不打请求', () => {
    assert.match(api, /apiClient\.post<RedTeamPolicyPreview>\(`\$\{BASE\}\/policy-preview`, request\)/);
    assert.match(api, /queryKey: \['redteam-lab', 'policy-preview', request\.plan_id, request\.channel_id, request\.model\]/);
    assert.match(api, /enabled: enabled && request\.channel_id > 0 && request\.model\.trim\(\)\.length > 0/);
    assert.match(api, /export type RedTeamPolicyPreview = \{/);
    assert.match(api, /redact_global_enabled: boolean/);
    assert.match(api, /audit_enabled: boolean/);
});

test('v1 与 v2 都接上模拟方案、plan_id 与历史徽章/来源药丸', () => {
    for (const [name, source] of [['RedTeamLab.tsx', lab], ['RedTeamV2.tsx', v2]]) {
        assert.match(source, /<RedTeamPlanSimulation planId=\{planId\}/, `${name}: 没有模拟方案控件`);
        assert.match(source, /plan_id: planId,/, `${name}: 运行请求没带 plan_id`);
        assert.match(source, /<RedTeamRunPlanBadge planId=\{item\.plan_id\} planName=\{item\.plan_name\} \/>/,
            `${name}: 历史行缺方案徽章`);
        assert.match(source, /<RedTeamRunSources sources=\{item\.applied_prompt_sources\}/,
            `${name}: 历史行缺命中来源`);
    }
    assert.match(apiV2, /plan_id\?: number;/, 'V2 运行请求要能带 plan_id');
    assert.match(apiV2, /plan_name\?: string;/, 'V2 运行记录要带 plan_name');
    assert.match(apiV2, /applied_prompt_sources\?: string\[\];/, 'V2 运行记录要带命中的提示词来源');
});

test('一行预览结论：仅渠道、命中数+来源、脱敏与审查都走 next-intl 词条', () => {
    assert.match(policy, /useTranslations\('redteamPolicy'\)/);
    assert.match(policy, /<RedTeamPolicyLine\s+planId=\{planId\}/, '状态行紧跟在下拉下面');
    // plan_id 0 是 channel-only 基线：同样要请求只读预览，不许退回「只写仅渠道」的短路分支。
    assert.match(policy, /useRedTeamPolicyPreview\(\{ plan_id: planId, channel_id: channelId, model \}, true\)/,
        'plan 0 也要预览：够不够格只由 hook 的 guard 决定');
    assert.doesNotMatch(policy, /channelOnlyLine/, 'channel-only 不再走单独文案分支');
    assert.match(policy, /planId <= 0 \? t\('channelOnly'\)/, 'plan 0 的方案位固定写「仅渠道」');
    assert.match(policy, /t\('previewLine', \{/, '主结论只拼一行');
    assert.match(policy, /data\.redact_global_enabled \?/,
        '全局脱敏关掉时不能说这一档「已脱敏」');
    assert.match(policy, /t\('hitNone'\)|t\('hitSome', \{ count: data\.prompt_count \}\)/);
    assert.match(policy, /title=\{tag\}/, '长来源名截断但 title 给全名');
    assert.match(policy, /flex-wrap/, '来源药丸要能换行');
    assert.match(policy, /min-w-0 max-w-full break-words/, '状态行在 390px 下不许横向溢出');
});

// 纯格式化层：load-typescript 只解析相对导入，这个模块零导入。
const fmt = load('src/components/modules/prompt/redteam-policy-format.ts');

test('来源名：去空、去重、保序，一行最多两个名字', () => {
    assert.deepEqual(fmt.sourceTags([' VIP防护 ', 'VIP防护', '', '  ', '渠道层']), ['VIP防护', '渠道层']);
    assert.deepEqual(fmt.sourceTags(undefined), []);
    assert.equal(fmt.sourceText([]), '');
    assert.equal(fmt.sourceText(['A']), 'A');
    assert.equal(fmt.sourceText(['A', 'B']), 'A, B');
    assert.equal(fmt.sourceText(['A', 'B', 'C']), 'A, B…');
    assert.equal(fmt.sourceText(['A', 'B', 'C'], 1), 'A…');
});

test('历史徽章：plan_name 优先，缺省 #id，0/缺省 = 仅渠道', () => {
    assert.deepEqual(fmt.runPlanBadge(undefined), { channelOnly: true, label: '' });
    assert.deepEqual(fmt.runPlanBadge(0, 'VIP'), { channelOnly: true, label: '' });
    assert.deepEqual(fmt.runPlanBadge(3, '  VIP防护  '), { channelOnly: false, label: 'VIP防护' });
    assert.deepEqual(fmt.runPlanBadge(42), { channelOnly: false, label: '#42' });
});

test('下拉值 → plan_id：空/非法一律 0，绝不让 NaN 进请求', () => {
    assert.equal(fmt.planIDFromValue('0'), 0);
    assert.equal(fmt.planIDFromValue(''), 0);
    assert.equal(fmt.planIDFromValue('abc'), 0);
    assert.equal(fmt.planIDFromValue('-3'), 0);
    assert.equal(fmt.planIDFromValue('7'), 7);
});
