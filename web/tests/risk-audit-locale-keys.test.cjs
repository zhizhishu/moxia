'use strict';

// Run from web/: node --test tests/risk-audit-locale-keys.test.cjs
//
// 范围卡 / 总览卡 / 记录卡新增（和改动）的词条契约：
//   - riskAudit.channelsClear（根路径）三语都在：channel-multiselect 的「清空」按钮一直引用它，
//     之前语言包里缺这个键、且取错层级，运行时会露 key 名；
//   - 下面 NEW_KEYS 全部三语齐全、非空白、占位符三语一致；
//   - 改过的键（CHANGED_KEYS）也要三语齐全（值由 language 侧定稿，这里只钉存在与占位符）。
//
// 语言包由主线程统一合入：合入前这个文件会是红的（缺键），这是预期，不是回归。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const parsed = Object.fromEntries(LOCALES.map((name) => [
    name,
    JSON.parse(fs.readFileSync(path.join(__dirname, '../public/locale', `${name}.json`), 'utf8')),
]));
const at = (dictionary, key) => key.split('.').reduce((value, part) => value?.[part], dictionary);
const placeholders = (value) => [...new Set([...String(value).matchAll(/\{([A-Za-z][\w]*)\s*[,}]/g)].map((match) => match[1]))].sort();

const NEW_KEYS = [
    'riskAudit.overview.title',
    'riskAudit.overview.desc',
    'riskAudit.overview.stateOn',
    'riskAudit.overview.stateDraft',
    'riskAudit.overview.stateOff',
    'riskAudit.overview.stateSaving',
    'riskAudit.overview.stateInactive',
    'riskAudit.overview.noAudit',
    'riskAudit.scope.title',
    'riskAudit.scope.includes',
    'riskAudit.scope.includesHint',
    'riskAudit.scope.excludes',
    'riskAudit.scope.excludesHint',
    'riskAudit.scope.excludeWins',
    'riskAudit.scope.excludeTag',
    'riskAudit.scope.groupEmpty',
    'riskAudit.scope.planTitle',
    'riskAudit.scope.channelTitle',
    'riskAudit.scope.comboTitle',
    'riskAudit.scope.pickPlan',
    'riskAudit.scope.searchPlan',
    'riskAudit.scope.noPlan',
    'riskAudit.scope.pickPlanFirst',
    'riskAudit.scope.pickChannelInPlan',
    'riskAudit.scope.remove',
    'riskAudit.scope.previewOff',
    'riskAudit.scope.previewGlobal',
    'riskAudit.scope.previewEmpty',
    'riskAudit.scope.previewChannels',
    'riskAudit.scope.noExcludes',
    'riskAudit.scope.needScope',
    'riskAudit.scope.needInclude',
    'riskAudit.channelsClear',
    'riskAudit.decision.rulesRequired',
    'riskAudit.cost.loading',
    'riskAudit.records.colMethod',
    'riskAudit.records.methodLocal',
    'riskAudit.records.methodOpenAI',
    'riskAudit.records.methodDecisions',
    'riskAudit.records.calledUpstream',
    'riskAudit.records.calledCache',
    'riskAudit.records.calledNone',
];

// 值变了，键没增没减：范围卡独立、记录卡多了方法/调用一列之后，描述要跟着说实话。
const CHANGED_KEYS = [
    'riskAudit.decision.scopeTip',
    'riskAudit.decision.scopeGlobal',
    'riskAudit.decision.scopeChannels',
    'riskAudit.decision.scopeNeedChannel',
    'riskAudit.openai.scopeShared',
    'riskAudit.records.desc',
    'riskAudit.cost.blockedSub',
];

const EXPECTED_PLACEHOLDERS = {
    'riskAudit.scope.remove': ['name'],
    'riskAudit.scope.previewGlobal': ['excluded'],
    'riskAudit.scope.previewChannels': ['excluded', 'names'],
};

test('every new riskAudit key exists in all three locales and is non-empty', () => {
    for (const key of NEW_KEYS) {
        for (const name of LOCALES) {
            const value = at(parsed[name], key);
            assert.equal(typeof value, 'string', `${name}: ${key} 必须是字符串`);
            assert.ok(String(value).trim(), `${name}: ${key} 不能是空白`);
        }
    }
});

test('channelsClear specifically: root key (not under decision) exists so the clear button never shows a raw key', () => {
    for (const name of LOCALES) {
        const value = at(parsed[name], 'riskAudit.channelsClear');
        assert.equal(typeof value, 'string', `${name}: riskAudit.channelsClear 缺失`);
        assert.ok(String(value).trim(), `${name}: riskAudit.channelsClear 不能是空白`);
        assert.equal(at(parsed[name], 'riskAudit.decision.channelsClear'), undefined,
            `${name}: 清空按钮已改用根路径，不该再依赖 decision.channelsClear`);
    }
    const source = fs.readFileSync(path.join(__dirname, '..', 'src', 'components', 'modules', 'risk-audit', 'channel-multiselect.tsx'), 'utf8');
    assert.match(source, /useTranslations\('riskAudit'\)/, '组件命名空间必须在 riskAudit 根');
    assert.match(source, /t\('channelsClear'\)/, '清空按钮取根路径 key');
});

test('changed keys still exist in all three locales', () => {
    for (const key of CHANGED_KEYS) {
        for (const name of LOCALES) {
            const value = at(parsed[name], key);
            assert.equal(typeof value, 'string', `${name}: ${key} 必须是字符串`);
            assert.ok(String(value).trim(), `${name}: ${key} 不能是空白`);
        }
    }
});

test('placeholders agree across locales for the keys that take one', () => {
    for (const [key, expected] of Object.entries(EXPECTED_PLACEHOLDERS)) {
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(at(parsed[name], key)), expected, `${name}: ${key} 占位符`);
        }
    }
    // 其余新键不该悄悄引入占位符（否则页面会显示原文 {x}）。
    for (const key of NEW_KEYS) {
        if (Object.hasOwn(EXPECTED_PLACEHOLDERS, key)) continue;
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(at(parsed[name], key)), [], `${name}: ${key} 不该有占位符`);
        }
    }
});
