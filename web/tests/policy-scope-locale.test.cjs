'use strict';

// Run from web/: node --test tests/policy-scope-locale.test.cjs
//
// 策略范围（policy-scope）这条线新增 / 改动的 UI 与三语词条之间的静态契约：
//   (a) 五个新词条命名空间 policyScope / redteamPolicy / redact.scopeCard / redact.coverage /
//       prompt.ruleScope 在 zh_hans / zh_hant / en 三份字典里都在，叶子键集完全相同、值非空，
//       且同一叶子的 ICU 占位符（{name}）在三语里一致；
//   (b) 扫描本轮改过的 UI 文件里的 useTranslations('<ns>') 绑定与交给纯文案工厂的译者参数
//       （如 PlanChannelScopePicker 的 text、ScopeSide 的 advancedCopyFor(t)），把字面量 key
//       拼成 "<ns>.<key>" 后断言三种语言里都能解析到叶子——拼错 key 会当场红，而不是上线后显示 key。
//
// 模板字符串 key（t(`matrix.${x}`)）无法静态解析，扫描时跳过；本文件里的清单是这份代码的现状：
//   目前没有任何 UI 文件用模板字符串拼 key（2026-12 合入 lane-2 时为空）。将来若出现，
//   TEMPLATE_KEY_FILES 会断言出声，提醒把它加成显式 key 或补一条人工核对。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const NAMESPACES = [
    'policyScope',
    'redteamPolicy',
    'redact.scopeCard',
    'redact.coverage',
    'prompt.ruleScope',
];
/** 本轮新增 / 改动的 UI：common/policy-scope 的共享选择器 + 三个接入方。 */
const UI_FILES = [
    'src/components/common/policy-scope/PlanChannelScopePicker.tsx',
    'src/components/common/policy-scope/PlanMatrixGrid.tsx',
    'src/components/common/policy-scope/ScopeChip.tsx',
    'src/components/common/policy-scope/ScopeSide.tsx',
    'src/components/modules/redact/RedactScopeCard.tsx',
    'src/components/modules/redact/ChannelRedactCard.tsx',
    'src/components/modules/prompt/redteam-policy.tsx',
    'src/components/modules/prompt/rule-scope-section.tsx',
];
/**
 * 没有 useTranslations 的译者参数（纯文案工厂的入参）：缺省都携带 policyScope 命名空间，
 * risk-audit 传入自己的译者时是另一套覆盖文案，不在本测试的文件清单里。
 */
const HELPER_TRANSLATORS = {
    'src/components/common/policy-scope/ScopeSide.tsx': { t: 'policyScope' },
    'src/components/common/policy-scope/PlanChannelScopePicker.tsx': { text: 'policyScope' },
};
/** 模板字符串 key 的文件清单（见文件头说明：现状为空）。 */
const TEMPLATE_KEY_FILES = [];

const dictionaries = Object.fromEntries(LOCALES.map((name) => [
    name,
    JSON.parse(fs.readFileSync(path.join(__dirname, '../public/locale', `${name}.json`), 'utf8')),
]));

const at = (dictionary, key) => key.split('.').reduce((value, part) => (value && typeof value === 'object' ? value[part] : undefined), dictionary);

function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' && !Array.isArray(value) ? leafKeys(value, dotted) : [dotted];
    }).sort();
}

const placeholders = (value) => [...new Set([...String(value).matchAll(/\{([A-Za-z][\w]*)\s*[,}]/g)].map((match) => match[1]))].sort();

const BINDING = /\b(?:const|let)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*useTranslations\(\s*['"]([^'"]+)['"]\s*\)/g;

/** 一个 UI 文件里的译者名 → 命名空间：先放工厂参数，useTranslations 绑定再覆盖同名。 */
function translatorsOf(source, file) {
    const found = { ...(HELPER_TRANSLATORS[file] ?? {}) };
    for (const match of source.matchAll(BINDING)) found[match[1]] = match[2];
    return found;
}

/** 译者调用：第一个参数只可能是字面量 key（单/双引号）或模板字符串，分开抓。 */
const escapeRegExp = (text) => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const KEY_BODY = '([A-Za-z_$][\\w.$]*)';
// 反引号：模板字符串 key 的开头，本轮代码里没有用到（见文件头清单）。
const TICK = '`';
const literalCalls = (source, name) => [...source.matchAll(
    new RegExp('\\b' + escapeRegExp(name) + '\\(\\s*[\'"]' + KEY_BODY, 'g'),
)];
const hasTemplateCall = (source, name) => new RegExp('\\b' + escapeRegExp(name) + '\\(\\s*' + TICK).test(source);

test('命名空间三语齐全：叶子键集一致、值非空、占位符一致', () => {
    for (const namespace of NAMESPACES) {
        const expected = leafKeys(at(dictionaries.zh_hans, namespace) ?? {});
        assert.ok(expected.length > 0, `zh_hans: 命名空间 ${namespace} 不存在或是空的`);
        for (const name of LOCALES) {
            assert.ok(at(dictionaries[name], namespace), `${name}: 缺少命名空间 ${namespace}`);
            assert.deepEqual(leafKeys(at(dictionaries[name], namespace)), expected, `${name}: ${namespace} 叶子键集与 zh_hans 不一致`);
        }
        for (const key of expected) {
            const full = `${namespace}.${key}`;
            const base = placeholders(at(dictionaries.zh_hans, full));
            for (const name of LOCALES) {
                const value = at(dictionaries[name], full);
                assert.equal(typeof value, 'string', `${name}: ${full} 必须是字符串`);
                assert.ok(value.trim(), `${name}: ${full} 不能是空白`);
                assert.deepEqual(placeholders(value), base, `${name}: ${full} 的 ICU 占位符与 zh_hans 不一致`);
            }
        }
    }
});

test('UI 里的字面量 key 三语都能解析到叶子', () => {
    const templated = [];
    let checked = 0;
    for (const file of UI_FILES) {
        const source = fs.readFileSync(path.join(__dirname, '..', file), 'utf8');
        for (const [name, namespace] of Object.entries(translatorsOf(source, file))) {
            // 模板字符串 key 静态解析不了：只登记谁在用，不冒充检查过。
            if (hasTemplateCall(source, name)) templated.push(`${file}: ${name}()`);
            for (const match of literalCalls(source, name)) {
                const key = `${namespace}.${match[1]}`;
                checked += 1;
                for (const localeName of LOCALES) {
                    assert.equal(typeof at(dictionaries[localeName], key), 'string',
                        `${localeName}: ${file} 用的 ${key} 在字典里不是字符串叶子`);
                }
            }
        }
    }
    // 扫描器断了（绑定正则失配）会静默变成 0 条：给个下限，宁红不哑。
    assert.ok(checked >= 90, `只扫到 ${checked} 条字面量 key，绑定扫描疑似失效`);
    assert.deepEqual([...new Set(templated)].sort(), [...TEMPLATE_KEY_FILES].sort(),
        '模板字符串 key 的文件清单变了：要么改成显式 key，要么补人工核对并更新清单');
});
