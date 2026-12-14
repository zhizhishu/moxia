// 生成刹停卡片的纯逻辑测试（node:test，Node ≥ 23.6 默认剥类型）：
//   cd web && node --test src/components/modules/risk-audit/reply-guard-draft.test.ts
// 不在 `npm test` 的 tests/*.test.cjs 通配里（那套是静态契约脚本），这里跑 Node 内置测试器。
// 两个被测模块都带 `@/` 类型导入，只能「运行时用带 .ts 后缀的 URL 动态 import」加载：
// 静态写 .ts 后缀会被 tsc 判 TS5097（未开 allowImportingTsExtensions），静态写无后缀路径 Node 又解析不到。
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import type { ReplyGuardConfig, ReplyGuardRule, WithReplyGuard } from '@/api/endpoints/request-audit-reply-guard';

type DraftModule = typeof import('./reply-guard-draft');
type ApiModule = typeof import('../../../api/endpoints/request-audit-reply-guard');

const draft = import(new URL('./reply-guard-draft.ts', import.meta.url).href) as Promise<DraftModule>;
const api = import(new URL('../../../api/endpoints/request-audit-reply-guard.ts', import.meta.url).href) as Promise<ApiModule>;

/** 一份最小的页面草稿：withReplyGuard 要保留的「其他键」都能在这里比对。 */
function baseConfig(): RequestAuditConfig {
    return {
        enabled: false,
        channel_id: 7,
        rules: [],
        model: 'm',
        threshold: 0.8,
        scope: 'global',
        channel_ids: [1, 2],
        plan_ids: [],
        plan_channels: [],
        exclude_plan_ids: [],
        exclude_channel_ids: [],
        exclude_plan_channels: [],
        openai: null,
    };
}

function rule(patch: Partial<ReplyGuardRule> = {}): ReplyGuardRule {
    return {
        id: 'rg1',
        name: '',
        enabled: true,
        keywords: [],
        regexes: [],
        skip_models: [],
        case_sensitive: false,
        check_reasoning: false,
        ...patch,
    };
}

test('VIP v2 与 Go 内嵌预设逐字段一致，无共享数组', async () => {
    const d = await draft;
    const file = new URL('../../../../../internal/relay/requestaudit/reply_guard_preset_vip.json', import.meta.url);
    const expected = JSON.parse(readFileSync(file, 'utf8'));
    const first = d.vipBrandMoatRules();
    assert.equal(first.length, 13);
    assert.deepEqual(first, expected);
    assert.equal(d.replyGuardProblem({ ...d.blankReplyGuard(), rules: first }), null);
    first[0].skip_models.push('other');
    first[1].regexes.length = 0;
    assert.deepEqual(d.vipBrandMoatRules(), expected);
});

test('同步替换旧预设，按 ID 刷新、保留开关和自定义规则', async () => {
    const d = await draft;
    const custom = rule({ id: 'vip-brand-moat-custom', name: 'mine' });
    const legacy = rule({ id: d.VIP_BRAND_MOAT_RULE_ID, enabled: false });
    const prior = { ...d.blankReplyGuard(), rules: [legacy, custom] };
    const synced = d.syncVipBrandMoatRules(prior);
    assert.equal(prior.rules.length, 2);
    assert.equal(synced.rules.length, 14);
    assert.equal(synced.rules[0], custom);
    assert.ok(synced.rules.slice(1).every((item) => !item.enabled));
    assert.ok(!synced.rules.some((item) => item.id === legacy.id));
    synced.rules[1].enabled = true;
    synced.rules[1].name = 'old';
    const again = d.syncVipBrandMoatRules(synced);
    assert.equal(again.rules[1].enabled, true);
    assert.equal(again.rules[1].name, d.vipBrandMoatRules()[0].name);
    assert.equal(again.rules[2].enabled, false);
    assert.deepEqual(d.syncVipBrandMoatRules(again), again);
});

test('skip_models 支持换行与逗号，校验数量和单项长度', async () => {
    const d = await draft;
    assert.equal(d.blankReplyGuard().standalone, false);
    assert.deepEqual(d.parseSkipModels(' a*, b，c\r\na*\n'), ['a*', 'b', 'c']);
    assert.equal(d.replyGuardRuleProblem(rule({ skip_models: Array(101).fill('m') }), []), 'tooManyModels');
    assert.equal(d.replyGuardRuleProblem(rule({ skip_models: ['模'.repeat(129)] }), []), 'modelTooLong');
});

test('nextReplyGuardRuleId 跳过已占用 ID', async () => {
    const d = await draft;
    assert.equal(d.nextReplyGuardRuleId([]), 'rg1');
    assert.equal(d.nextReplyGuardRuleId([rule({ id: 'rg1' })]), 'rg2');
    assert.equal(d.nextReplyGuardRuleId([rule({ id: ' rg1 ' }), rule({ id: 'rg3' })]), 'rg2');
    const blank = d.blankReplyGuardRule([rule({ id: 'rg1' })]);
    assert.equal(blank.id, 'rg2');
    assert.equal(blank.enabled, true);
    assert.deepEqual(blank.keywords, []);
    assert.deepEqual(blank.regexes, []);
    assert.equal(blank.case_sensitive, false);
    assert.equal(blank.check_reasoning, false);
});

test('upsertReplyGuardRule 换 ID 算改同一条，removeReplyGuardRule 按 trim 后的 ID 删', async () => {
    const d = await draft;
    let guard = d.blankReplyGuard();
    guard = d.upsertReplyGuardRule(guard, rule({ id: 'rg1' }));
    assert.equal(guard.rules.length, 1);
    guard = d.upsertReplyGuardRule(guard, rule({ id: 'rg9', name: '换了 ID' }), 'rg1');
    assert.equal(guard.rules.length, 1);
    assert.equal(guard.rules[0].id, 'rg9');
    guard = d.removeReplyGuardRule(guard, ' rg9 ');
    assert.equal(guard.rules.length, 0);
});

test('parsePatternLines 去空、去重、保留词内空格、兼容 CRLF', async () => {
    const d = await draft;
    assert.deepEqual(
        d.parsePatternLines(' 我是 DeepSeek \r\n\r\n我是DeepSeek\n 我是 DeepSeek \nfoo bar'),
        ['我是 DeepSeek', '我是DeepSeek', 'foo bar'],
    );
    assert.deepEqual(d.parsePatternLines(''), []);
    assert.deepEqual(d.parsePatternLines('\n \r\n'), []);
    assert.equal(d.formatPatternLines(['a', 'b c']), 'a\nb c');
});

test('regexProblem 拦 RE2 不支持的构造，转义与字符类内的不误报', async () => {
    const d = await draft;
    for (const pattern of ['(?=x)', '(?!x)', '(?<=x)', '(?<!x)', '(?>x)', '(?(1)a)', '\\1', '(a)\\2', '\\k<name>']) {
        assert.equal(d.regexProblem(pattern), 'unsupportedRegex', pattern);
    }
    for (const pattern of ['\\(?=', '[(?=]', '[\\1]', 'a(?:b)']) {
        assert.equal(d.regexProblem(pattern), null, pattern);
    }
});

test('regexProblem 拦 JS 也当场抛错的写法：未闭合字符类与超 1000 的重复', async () => {
    const d = await draft;
    assert.equal(d.regexProblem('['), 'badRegex');
    assert.equal(d.regexProblem('a{1001}'), 'badRegex');
    assert.equal(d.regexProblem('a{1,1001}'), 'badRegex');
    assert.equal(d.regexProblem('a{1000}'), null);
    assert.equal(d.regexProblem('a{1000,1000}'), null);
    assert.equal(d.regexProblem('\\{1001\\}'), null); // 转义花括号是字面量
});

test('regexProblem 放行 RE2 专有写法（换个等价物给 JS 试编译）', async () => {
    const d = await draft;
    for (const pattern of ['(?i)deepseek', '(?is:a.b)', '(?i-s:ab)', '(?P<n>x)', '\\pL+', '\\-', '\\#', 'foo\\z', '\\Afoo']) {
        assert.equal(d.regexProblem(pattern), null, pattern);
    }
});

test('replyGuardRuleProblem：ID、重复、长度、数量与空规则', async () => {
    const d = await draft;
    assert.equal(d.replyGuardRuleProblem(rule({ id: '  ' }), []), 'needId');
    assert.equal(d.replyGuardRuleProblem(rule({ id: 'rg1' }), [rule({ id: ' rg1 ' })]), 'dupId');
    assert.equal(d.replyGuardRuleProblem(rule({ keywords: ['a'.repeat(128)] }), []), null);
    assert.equal(d.replyGuardRuleProblem(rule({ keywords: ['a'.repeat(129)] }), []), 'keywordTooLong');
    assert.equal(d.replyGuardRuleProblem(rule({ keywords: ['中'.repeat(129)] }), []), 'keywordTooLong');
    assert.equal(d.replyGuardRuleProblem(rule({ regexes: ['a'.repeat(1024)] }), []), null);
    assert.equal(d.replyGuardRuleProblem(rule({ regexes: ['a'.repeat(1025)] }), []), 'regexTooLong');
    const many = Array.from({ length: 201 }, (_, index) => `k${index}`);
    assert.equal(d.replyGuardRuleProblem(rule({ keywords: many }), []), 'tooManyPatterns');
    assert.equal(d.replyGuardRuleProblem(rule({ keywords: many.slice(0, 200) }), []), null);
    assert.equal(d.replyGuardRuleProblem(rule(), []), null); // 空规则（没有词条/正则）不算错
    assert.equal(d.replyGuardRuleProblem(rule({ regexes: ['(?=x)'] }), []), 'unsupportedRegex');
});

test('replyGuardProblem：整体条数、文案长度与指向具体规则', async () => {
    const d = await draft;
    const guard = d.blankReplyGuard();
    guard.rules = Array.from({ length: 101 }, (_, index) => rule({ id: `rg${index + 1}` }));
    assert.deepEqual(d.replyGuardProblem(guard), { ruleId: null, problem: 'tooManyRules' });
    guard.rules = [];
    guard.message = '触'.repeat(501);
    assert.deepEqual(d.replyGuardProblem(guard), { ruleId: null, problem: 'messageTooLong' });
    guard.message = '触'.repeat(500);
    assert.equal(d.replyGuardProblem(guard), null);
    guard.message = '';
    guard.rules = [rule({ id: 'rg1', keywords: ['我是 DeepSeek'] })];
    assert.equal(d.replyGuardProblem(guard), null);
    guard.rules = [rule({ id: 'rg1' }), rule({ id: 'rg2', regexes: ['[a-'] })];
    assert.deepEqual(d.replyGuardProblem(guard), { ruleId: 'rg2', problem: 'badRegex' });
});

test('withReplyGuard 保留其他键，replyGuardOf 缺省与脏值回空白', async () => {
    const d = await draft;
    const base = baseConfig();
    assert.deepEqual(d.replyGuardOf(base), d.blankReplyGuard());
    const dirty: unknown = { ...base, reply_guard: { enabled: true, message: '', check_reasoning: false, rules: 'nope' } };
    assert.deepEqual(d.replyGuardOf(dirty as RequestAuditConfig), d.blankReplyGuard());

    const guard: ReplyGuardConfig = { enabled: true, standalone: false, message: '停', check_reasoning: true, rules: [] };
    const next = d.withReplyGuard(base, guard);
    assert.equal(next.reply_guard, guard);
    assert.equal(next.channel_id, base.channel_id);
    assert.equal(next.model, base.model);
    assert.equal(next.scope, base.scope);
    assert.deepEqual(next.channel_ids, base.channel_ids);
    assert.equal((base as WithReplyGuard<RequestAuditConfig>).reply_guard, undefined); // 不改入参
    assert.equal(d.replyGuardOf(next).message, '停');
});

test('parseReplyGuardConfig 宽容解析：非对象 undefined，布尔只认 true', async () => {
    const a = await api;
    assert.equal(a.parseReplyGuardConfig(undefined), undefined);
    assert.equal(a.parseReplyGuardConfig(null), undefined);
    assert.equal(a.parseReplyGuardConfig('x'), undefined);
    assert.equal(a.parseReplyGuardConfig([]), undefined);
    assert.equal(a.parseReplyGuardConfig(0), undefined);
    const parsed = a.parseReplyGuardConfig({
        enabled: 'yes',
        message: 3,
        check_reasoning: 1,
        rules: [
            { id: 'rg1', name: 7, enabled: undefined, keywords: ['k', 2, 'k2'], regexes: null, case_sensitive: 'true', check_reasoning: true },
            'junk',
        ],
    });
    assert.deepEqual(parsed, {
        enabled: false,
        standalone: false,
        message: '',
        check_reasoning: false,
        rules: [{ id: 'rg1', name: '', enabled: false, keywords: ['k', 'k2'], regexes: [], skip_models: [], case_sensitive: false, check_reasoning: true }],
    });
});

test('serializeReplyGuardConfig 对齐 omitempty，且能原样往返', async () => {
    const a = await api;
    assert.equal(a.serializeReplyGuardConfig(undefined), undefined);

    // 空值一个都不写：message/check_reasoning/rules 缺省，规则里的空词条与 false 开关也缺省
    const blankish = a.parseReplyGuardConfig({ enabled: true, rules: [{ id: 'rg1', name: 'n', enabled: false }] }) as ReplyGuardConfig;
    assert.deepEqual(a.serializeReplyGuardConfig(blankish), {
        enabled: true,
        rules: [{ id: 'rg1', name: 'n', enabled: false }],
    });

    // trim + 丢空 + 去重：id/name/词条/正则都规范化后才写
    const dirty = a.parseReplyGuardConfig({ enabled: true, rules: [{ id: ' rg1 ', name: ' 名 ', enabled: true, keywords: [' a ', 'a', ''], regexes: [' x ', 'x'] }] }) as ReplyGuardConfig;
    assert.deepEqual(a.serializeReplyGuardConfig(dirty), {
        enabled: true,
        rules: [{ id: 'rg1', name: '名', enabled: true, keywords: ['a'], regexes: ['x'] }],
    });

    // 已规范化的配置：serialize → parse 逐字往返
    const full = a.parseReplyGuardConfig({
        enabled: true,
        message: '停',
        standalone: true,
        check_reasoning: true,
        rules: [{ id: 'rg1', name: 'n', enabled: false, keywords: ['k'], regexes: ['r'], skip_models: ['target-*'], case_sensitive: true, check_reasoning: true }],
    }) as ReplyGuardConfig;
    const serialized = a.serializeReplyGuardConfig(full);
    assert.deepEqual(serialized, {
        enabled: true,
        message: '停',
        standalone: true,
        check_reasoning: true,
        rules: [{ id: 'rg1', name: 'n', enabled: false, keywords: ['k'], regexes: ['r'], skip_models: ['target-*'], case_sensitive: true, check_reasoning: true }],
    });
    assert.deepEqual(a.parseReplyGuardConfig(serialized), full);
});
