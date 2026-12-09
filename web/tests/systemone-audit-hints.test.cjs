'use strict';

// Run from web/: node --test tests/systemone-audit-hints.test.cjs
//
// 三种语言的文案回归（纯 JSON 断言，不加载组件）：
//   1. channel.form.typeSystemOne 统一叫「SystemOne (Jev)」，不再是含糊的 Decision；
//   2. typeSystemOneHint 必须说清：自动拼 /v1/systemone（**不是** OpenAI 的 /v1/decisions）、
//      不会自动同步模型列表、可以手动刷新拉候选、上游没有 models 接口时手填模型名；
//   3. typeSystemOneRefreshHint：手动刷新只拉候选，不是端点授权保证；
//   4. riskAudit.decision.channelTip：复用已启用的 OpenAI 兼容根地址或 /v1 渠道，
//      不需要专门配 SystemOne 渠道；
//   5. riskAudit.openai.categoriesTip / categoriesHint：留空 = 用上游 categories 布尔标记，
//      填 (0,1] 的数字阈值才改成 score >= threshold —— **不再宣称留空 = 不检查**；
//   6. 不出现硬编码凭据/主机/模型授权承诺（sk-、http(s)://、具体模型名）。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];

function readLocale(name) {
    return JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'public', 'locale', `${name}.json`), 'utf8'));
}

test('typeSystemOne is labelled SystemOne (Jev) in every locale', () => {
    for (const name of LOCALES) {
        const form = readLocale(name).channel.form;
        assert.equal(form.typeSystemOne, 'SystemOne (Jev)', `${name}: typeSystemOne`);
    }
});

test('typeOpenAIDecisions and typeOpenAIModeration labels and hints exist in every locale', () => {
    const wantDecisions = { zh_hans: 'OpenAI Decisions（决策）', zh_hant: 'OpenAI Decisions（決策）', en: 'OpenAI Decisions' };
    const wantModeration = { zh_hans: 'OpenAI Moderation（风控）', zh_hant: 'OpenAI Moderation（風控）', en: 'OpenAI Moderation' };
    for (const name of LOCALES) {
        const form = readLocale(name).channel.form;
        assert.equal(form.typeOpenAIDecisions, wantDecisions[name], `${name}: typeOpenAIDecisions`);
        assert.equal(form.typeOpenAIModeration, wantModeration[name], `${name}: typeOpenAIModeration`);
        assert.match(form.typeOpenAIDecisionsHint, /\/v1\/decisions/, `${name}: typeOpenAIDecisionsHint`);
        assert.match(form.typeOpenAIModerationHint, /\/v1\/moderations/, `${name}: typeOpenAIModerationHint`);
    }
});

test('typeSystemOneHint says /v1/systemone, NOT /v1/decisions, no auto-sync, manual candidates allowed', () => {
    const manual = { zh_hans: /手动刷新/, zh_hant: /手動刷新/, en: /Manual Refresh/ };
    const typeByHand = { zh_hans: /手填模型名/, zh_hant: /手填模型名/, en: /type (the )?(model )?names by hand/ };
    const negation = { zh_hans: /不是 OpenAI/, zh_hant: /不是 OpenAI/, en: /NOT OpenAI/ };
    const noAuto = { zh_hans: /不会自动同步/, zh_hant: /不會自動同步/, en: /Auto-sync stays off/ };
    for (const name of LOCALES) {
        const hint = readLocale(name).channel.form.typeSystemOneHint;
        assert.ok(hint, `${name}: typeSystemOneHint missing`);
        assert.match(hint, /\/v1\/systemone/, `${name}: 必须写真实的 /v1/systemone`);
        assert.match(hint, /\/v1\/decisions/, `${name}: 要点名它不是 /v1/decisions`);
        assert.match(hint, negation[name], `${name}: 必须明确否定 OpenAI /v1/decisions`);
        assert.match(hint, noAuto[name], `${name}: 必须说明不自动同步`);
        assert.match(hint, manual[name], `${name}: 必须说明可手动刷新拉候选`);
        assert.match(hint, typeByHand[name], `${name}: 必须说明没有 models 接口时可手填`);
    }
});

test('typeSystemOneRefreshHint exists and says candidates only, not an authorization guarantee', () => {
    const candidates = { zh_hans: /候选/, zh_hant: /候選/, en: /candidate/i };
    for (const name of LOCALES) {
        const hint = readLocale(name).channel.form.typeSystemOneRefreshHint;
        assert.ok(hint, `${name}: typeSystemOneRefreshHint missing`);
        assert.match(hint, candidates[name], `${name}: 必须说清只拉候选`);
        assert.match(hint, /models/, `${name}: 要提到 models 接口`);
    }
});

test('decision channel hint: reuse an OpenAI-compatible root or /v1 channel, no SystemOne needed', () => {
    const compatible = { zh_hans: /OpenAI 兼容/, zh_hant: /OpenAI 相容/, en: /OpenAI-compatible/ };
    const noNeedSystemOne = { zh_hans: /不需要专门配 SystemOne/, zh_hant: /不需要專門配 SystemOne/, en: /no dedicated SystemOne/ };
    for (const name of LOCALES) {
        const tip = readLocale(name).riskAudit.decision.channelTip;
        assert.match(tip, compatible[name], `${name}: 渠道提示要说兼容渠道`);
        assert.match(tip, /\/v1/, `${name}: 渠道提示要提 /v1 渠道`);
        assert.match(tip, noNeedSystemOne[name], `${name}: 渠道提示要说不需要 SystemOne`);
    }
});

test('OpenAI category tips describe boolean flag vs numeric threshold, never "blank disables"', () => {
    const booleanFlag = { zh_hans: /布尔标记/, zh_hant: /布林標記/, en: /boolean flag/ };
    const scoreRule = { zh_hans: /score ≥ 阈值/, zh_hant: /score ≥ 閾值/, en: /score >= threshold/ };
    const forbidden = [
        /留空表示该类别不检查/,
        /留空表示該類別不檢查/,
        /Empty means the category is not checked/,
        /留空 = 不检查/,
        /留空 = 不檢查/,
        /Empty = not checked/,
    ];
    for (const name of LOCALES) {
        const openai = readLocale(name).riskAudit.openai;
        for (const key of ['categoriesTip', 'categoriesHint']) {
            const text = openai[key];
            assert.ok(text, `${name}: openai.${key} missing`);
            assert.match(text, /[（(]0,1\]/, `${name}/${key}: 要写清阈值区间 (0,1]`);
            assert.match(text, scoreRule[name], `${name}/${key}: 数字阈值按 score >= threshold`);
            assert.ok(!forbidden.some((re) => re.test(text)), `${name}/${key}: 不能再宣称留空 = 不检查`);
        }
        // 布尔标记至少在两处之一出现（Tip 讲判定口径，Hint 讲空/0 的后果）。
        assert.match(openai.categoriesTip, booleanFlag[name], `${name}: categoriesTip 要提上游类别布尔标记`);
        assert.match(openai.categoriesHint, booleanFlag[name], `${name}: categoriesHint 要提上游类别布尔标记`);
    }
});

test('the new riskAudit strings exist in all locales', () => {
    for (const name of LOCALES) {
        const audit = readLocale(name).riskAudit;
        assert.ok(audit.noMethodRequired, `${name}: noMethodRequired missing`);
        assert.ok(audit.records.retention, `${name}: records.retention missing`);
        for (const placeholder of ['{text}', '{row}']) {
            assert.ok(audit.records.retention.includes(placeholder), `${name}: records.retention missing ${placeholder}`);
        }
    }
});

test('no hardcoded credentials, hosts or model entitlement claims in the edited hints', () => {
    const fields = [
        ['channel.form', 'typeSystemOneHint'],
        ['channel.form', 'typeSystemOneRefreshHint'],
        ['riskAudit.decision', 'channelTip'],
        ['riskAudit.openai', 'categoriesTip'],
        ['riskAudit.openai', 'categoriesHint'],
        ['riskAudit', 'noMethodRequired'],
    ];
    const forbidden = [/sk-/, /https?:\/\//, /gpt-6-luna/, /omni-moderation/];
    for (const name of LOCALES) {
        const data = readLocale(name);
        for (const [group, key] of fields) {
            const text = group.split('.').reduce((node, part) => node?.[part], data)?.[key];
            assert.ok(typeof text === 'string' && text.length > 0, `${name}: ${group}.${key} missing`);
            for (const re of forbidden) {
                assert.ok(!re.test(text), `${name}: ${group}.${key} 不该出现 ${re}`);
            }
        }
    }
});
