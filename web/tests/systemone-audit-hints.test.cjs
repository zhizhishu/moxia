'use strict';

// Run from web/: node --test tests/systemone-audit-hints.test.cjs
//
// 三种语言的文案回归（纯 JSON 断言，不加载组件）：
//   1. channel.form.typeSystemOne 统一叫「SystemOne (Jev)」，不再是含糊的 Decision；
//   2. SystemOne 使用根地址，手动刷新或填写模型名；
//   3. 审查复用渠道限额，留空或 0 采用 OpenAI 判断，正阈值按分数判断；
//   4. 不出现硬编码凭据、主机或模型授权承诺。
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
        assert.match(form.typeOpenAIDecisionsHint, /审查决策|審查決策|audit decisions/);
        assert.match(form.typeOpenAIModerationHint, /内容审查|內容審查|content moderation/);
    }
});

test('typeSystemOneHint asks for a base URL and makes manual refresh and entry explicit', () => {
    const manual = { zh_hans: /手动刷新/, zh_hant: /手動重新整理/, en: /Refresh the list/ };
    const typeByHand = { zh_hans: /手填模型名/, zh_hant: /手填模型名稱/, en: /enter names manually/ };
    const noAuto = { zh_hans: /不会自动同步/, zh_hant: /不會自動同步/, en: /do not sync automatically/ };
    for (const name of LOCALES) {
        const hint = readLocale(name).channel.form.typeSystemOneHint;
        assert.ok(hint, `${name}: typeSystemOneHint missing`);
        assert.match(hint, /根地址|根位址|base URL/);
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
        assert.match(hint, /手填模型名|手填模型名稱|enter model names manually/);
    }
});

test('decision checks share an OpenAI-compatible channel and its limits', () => {
    const compatible = { zh_hans: /OpenAI 兼容/, zh_hant: /OpenAI 相容/, en: /OpenAI-compatible/ };
    for (const name of LOCALES) {
        const tip = readLocale(name).riskAudit.decision.channelTip;
        assert.match(tip, compatible[name], `${name}: 渠道提示要说兼容渠道`);
        assert.match(tip, /Key 和限额|Key 和限額|keys and limits/);
        assert.match(tip, /未审查|未審查|unaudited/);
    }
});

test('OpenAI category tips describe boolean flag vs numeric threshold, never "blank disables"', () => {
    const verdict = { zh_hans: /留空或填 0，沿用 OpenAI 的判断/, zh_hant: /留空或填 0，沿用 OpenAI 的判斷/, en: /blank or enter 0 to use OpenAI’s verdict/ };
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
            assert.match(text, verdict[name]);
            assert.ok(!forbidden.some((re) => re.test(text)), `${name}/${key}: 不能再宣称留空 = 不检查`);
        }
        assert.match(openai.categoriesTip, /大于 0、不超过 1|大於 0、不超過 1|above 0 and up to 1/);
        assert.match(openai.categoriesTip, /分数达到|分數達到|score at or above/);
        assert.match(openai.categoriesHint, /未覆盖|未涵蓋|not covered/);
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
