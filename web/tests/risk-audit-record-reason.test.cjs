'use strict';

// Run from web/: node --test tests/risk-audit-record-reason.test.cjs
//
// 拦截记录 reason 白话化 + 徽标的契约（真实现，不跑浏览器）：
//   ① 后端语法逐类映射：固定未覆盖串、`uncovered input:` 清单、上游状态 + detail、
//      超时、config_incomplete、整笔未审的方法前缀；detail 里的逗号不能把一句话切成两段；
//   ② 认不出的段原样透出（不吞原因），重复段只留一份，空 reason 给空串；
//   ③ 徽标：拦截 > 部分未覆盖 > 放行但命中（warn，琥珀）> 放行 > 已解除 > 配置不完整 > 未审；
//   ④ 三语词条齐全（18 条）、zh_hans 逐字钉住、占位符三语一致。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const read = (rel) => fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
const messages = Object.fromEntries(LOCALES.map((name) => [
    name,
    JSON.parse(read(`public/locale/${name}.json`)),
]));

const { formatRecordReason } = load('src/components/modules/risk-audit/record-reason.ts');
const {
    RECORD_VERDICT_LABEL_KEY, recordPartiallyUncovered, recordVerdictKind, recordVerdictToneOf,
} = load('src/components/modules/risk-audit/record-view.ts');

/** 真语言包 + next-intl 的最小替身：键不存在就得到 "undefined"，断言当场红。 */
const t = (key, params) => String(key.split('.').reduce((value, part) => value?.[part], messages.zh_hans.riskAudit))
    .replace(/\{(\w+)\}/g, (match, id) => (params && params[id] !== undefined ? String(params[id]) : match));
/** 简体 records 词条的原文（断言直接对着语言包说，不重复抄一遍中文）。 */
const zh = (key) => messages.zh_hans.riskAudit.records[key];
const record = (overrides = {}) => ({ verdict: 'pass', reason: undefined, rules_hit: '', ...overrides });

const NEW_KEYS = [
    'reasonTextTooLong', 'reasonUnsupportedPart', 'reasonAudio', 'reasonVideo', 'reasonFile',
    'reasonImageTooLarge', 'reasonBodyTooLarge', 'reasonRemoteImage', 'reasonUpstream429',
    'reasonUpstream400', 'reasonUpstreamStatus', 'reasonDecisionsStatus', 'reasonTimeout',
    'reasonConfigIncomplete', 'reasonNoInput', 'reasonWithDetail', 'reasonRaw', 'verdictWarn',
];

// ── ① 后端语法 → 词条 ──────────────────────────────────────────────────────

test('reason: every fixed backend string maps to its own plain-language key', () => {
    const exact = {
        'text exceeds 12000 characters': 'reasonTextTooLong',
        'content part is not supported': 'reasonUnsupportedPart',
        'audio is not supported': 'reasonAudio',
        'video is not supported': 'reasonVideo',
        'file is not supported': 'reasonFile',
        'image exceeds 20 MiB': 'reasonImageTooLarge',
        'request body exceeds 32 MiB': 'reasonBodyTooLarge',
        'remote image URL is not fetched': 'reasonRemoteImage',
        'no auditable input (uncovered)': 'reasonNoInput',
        config_incomplete: 'reasonConfigIncomplete',
    };
    for (const [reason, key] of Object.entries(exact)) {
        assert.equal(formatRecordReason(reason, t), zh(key), `${reason} → ${key}`);
        assert.ok(zh(key).trim(), `${key} 不能是空白`);
    }
});

test('reason: uncovered input list is split per item and each item is translated', () => {
    assert.equal(
        formatRecordReason('uncovered input: image exceeds 20 MiB, audio is not supported', t),
        `${zh('reasonImageTooLarge')} · ${zh('reasonAudio')}`,
    );
    // 放行但只审了一半：`partially uncovered: ` 前缀不显示，剥掉后照常翻译。
    assert.equal(
        formatRecordReason('partially uncovered: uncovered input: text exceeds 12000 characters, content part is not supported', t),
        `${zh('reasonTextTooLong')} · ${zh('reasonUnsupportedPart')}`,
    );
});

test('reason: upstream statuses keep the method, the code and the optional detail', () => {
    assert.equal(formatRecordReason('moderations upstream status 429', t), zh('reasonUpstream429'));
    assert.equal(formatRecordReason('moderations upstream status 400', t), zh('reasonUpstream400'));
    assert.equal(formatRecordReason('moderations upstream status 503', t), t('records.reasonUpstreamStatus', { code: '503' }));
    assert.equal(formatRecordReason('decisions upstream status 500', t), t('records.reasonDecisionsStatus', { code: '500' }));

    // 整笔未审：方法前缀要在词条里消失，detail 里的逗号属于同一段（不能被当清单切开）。
    assert.equal(
        formatRecordReason('openai: moderations upstream status 429 (rate_limit_exceeded: Too many requests, retry later); decisions: config_incomplete', t),
        `${t('records.reasonWithDetail', { text: zh('reasonUpstream429'), detail: 'rate_limit_exceeded: Too many requests, retry later' })} · ${zh('reasonConfigIncomplete')}`,
    );
    assert.equal(
        formatRecordReason('openai: moderations upstream status 400 (invalid_request: bad image, bad model)', t),
        t('records.reasonWithDetail', { text: zh('reasonUpstream400'), detail: 'invalid_request: bad image, bad model' }),
    );
});

test('reason: timeouts are recognised whatever URL the Go client put in front', () => {
    const reason = 'Post "https://upstream.example/v1/moderations": context deadline exceeded';
    assert.equal(formatRecordReason(reason, t), zh('reasonTimeout'));
    // 方法前缀仍要剥掉，未收录的未覆盖串原样保留。
    assert.equal(
        formatRecordReason('local: uncovered input: multipart content type is not supported; decisions: Post "https://upstream.example/v1/decisions": context deadline exceeded', t),
        `multipart content type is not supported · ${zh('reasonTimeout')}`,
    );
});

// ── ② 黑洞防线：不吞原因 ────────────────────────────────────────────────────

test('reason: unknown segments pass through raw, identical pieces collapse, empty stays empty', () => {
    assert.equal(formatRecordReason('no moderation caller', t), 'no moderation caller');
    assert.equal(formatRecordReason('empty moderation result (uncovered)', t), 'empty moderation result (uncovered)');
    // `uncovered categories: …` 只剥不掉词条，原样显示（不按逗号拆、不改写类别名）。
    assert.equal(formatRecordReason('uncovered categories: hate,self-harm', t), 'uncovered categories: hate,self-harm');
    assert.equal(formatRecordReason('request body could not be read', t), 'request body could not be read');
    // 同一个原因出现两次只留一份。
    assert.equal(formatRecordReason('config_incomplete; decisions: config_incomplete', t), zh('reasonConfigIncomplete'));
    assert.equal(formatRecordReason('no caller; no caller', t), 'no caller');
    // 空 / 纯空白给空串，不留一个孤零零的分隔点。
    for (const empty of [undefined, null, '', '   ', '\n']) assert.equal(formatRecordReason(empty, t), '', `reason=${JSON.stringify(empty)}`);
    assert.equal(formatRecordReason('partially uncovered: ', t), '', '只剩前缀时不留空段');
});

test('reason: nothing maps to an empty string (a blank cell would hide the problem)', () => {
    for (const key of NEW_KEYS) {
        for (const name of LOCALES) {
            const value = messages[name].riskAudit.records[key];
            assert.equal(typeof value, 'string', `${name}: records.${key} 必须是字符串`);
            assert.ok(String(value).trim(), `${name}: records.${key} 不能是空白`);
        }
    }
});

// ── ③ 徽标种类与色调 ───────────────────────────────────────────────────────

test('verdict: warn is pass + a non-blank rules_hit, and it is amber, not green', () => {
    assert.equal(recordVerdictKind(record({ rules_hit: 'prompt_injection(block 1.00)' })), 'warn');
    assert.equal(recordVerdictToneOf('warn'), 'warn');
    // rules_hit 是逗号串：空串、纯空白、纯逗号都不算命中。
    for (const rules_hit of ['', '   ', ',', ' , ', undefined]) {
        assert.equal(recordVerdictKind(record({ rules_hit })), 'pass', `rules_hit=${JSON.stringify(rules_hit)}`);
    }
    // 部分未覆盖优先于 warn：覆盖不全本来就不是「通过但有命中」。
    assert.equal(recordVerdictKind(record({ reason: 'partially uncovered: uncovered categories: hate', rules_hit: 'x' })), 'partiallyUncovered');
});

test('verdict: kinds and tones keep the old precedence', () => {
    assert.equal(recordVerdictKind(record({ verdict: 'block', rules_hit: 'x' })), 'block');
    assert.equal(recordVerdictToneOf('block'), 'bad');
    assert.equal(recordVerdictKind(record({})), 'pass');
    assert.equal(recordVerdictToneOf('pass'), 'ok');
    assert.equal(recordVerdictKind(record({ verdict: 'released' })), 'released');
    assert.equal(recordVerdictToneOf('released'), 'ok');
    assert.equal(recordVerdictKind(record({ verdict: 'unaudited', reason: 'config_incomplete' })), 'configIncomplete');
    assert.equal(recordVerdictKind(record({ verdict: 'unaudited', reason: 'decisions: config_incomplete' })), 'configIncomplete', '方法前缀不影响判定');
    assert.equal(recordVerdictToneOf('configIncomplete'), 'off');
    assert.equal(recordVerdictKind(record({ verdict: 'unaudited', reason: 'no caller' })), 'unaudited');
    assert.equal(recordVerdictToneOf('unaudited'), 'off');
    assert.equal(recordVerdictToneOf('partiallyUncovered'), 'off');

    // 色调只有这四种；warn 在 ui-bits 的 Pill 里是琥珀色（组件本身不改）。
    const kinds = ['block', 'partiallyUncovered', 'warn', 'pass', 'released', 'configIncomplete', 'unaudited'];
    assert.deepEqual([...new Set(kinds.map(recordVerdictToneOf))].sort(), ['bad', 'off', 'ok', 'warn']);
    const pill = read('src/components/modules/user/components/ui-bits.tsx');
    assert.match(pill, /tone === 'warn'/, 'Pill 要以 warn 色调');
    assert.match(pill, /amber/, 'warn 色调是琥珀色（既不是绿也不是灰）');
});

test('verdict: partiallyUncovered only applies to pass rows and both legacy prefixes count', () => {
    assert.equal(recordPartiallyUncovered(record({ reason: 'partially uncovered: uncovered input: video is not supported' })), true);
    assert.equal(recordPartiallyUncovered(record({ reason: 'uncovered categories: hate' })), true);
    assert.equal(recordPartiallyUncovered(record({ verdict: 'block', reason: 'partially uncovered: x' })), false);
    assert.equal(recordPartiallyUncovered(record({ reason: 'config_incomplete' })), false);
    assert.equal(recordPartiallyUncovered(record({})), false);
});

test('verdict: every kind has a label key that exists in all three locales', () => {
    assert.deepEqual(Object.keys(RECORD_VERDICT_LABEL_KEY).sort(),
        ['block', 'configIncomplete', 'partiallyUncovered', 'pass', 'released', 'unaudited', 'warn']);
    assert.equal(RECORD_VERDICT_LABEL_KEY.warn, 'records.verdictWarn');
    for (const key of Object.values(RECORD_VERDICT_LABEL_KEY)) {
        for (const name of LOCALES) {
            const value = key.split('.').reduce((node, part) => node?.[part], messages[name].riskAudit);
            assert.equal(typeof value, 'string', `${name}: ${key} 缺失`);
            assert.ok(String(value).trim(), `${name}: ${key} 不能是空白`);
        }
    }
});

// ── ④ 语言包与源码守卫 ─────────────────────────────────────────────────────

test('locale: zh_hans wording is pinned verbatim', () => {
    const expected = {
        reasonTextTooLong: '单轮文本超过 12,000 字，仅审查了前半段',
        reasonUnsupportedPart: '含暂不支持的内容块（如工具/特殊部件）',
        reasonAudio: '含音频，暂不支持审查',
        reasonVideo: '含视频，暂不支持审查',
        reasonFile: '含文件，暂不支持审查',
        reasonImageTooLarge: '图片超过 20 MiB，未送审',
        reasonBodyTooLarge: '请求体超过 32 MiB，仅取样审查',
        reasonRemoteImage: '远程图片链接未抓取审查',
        reasonUpstream429: 'OpenAI 审查上游限流 (429)',
        reasonUpstream400: 'OpenAI 审查上游拒收 (400)',
        reasonUpstreamStatus: 'OpenAI 审查上游异常 ({code})',
        reasonDecisionsStatus: '决策模型上游异常 ({code})',
        reasonTimeout: '审查超时（已放行）',
        reasonConfigIncomplete: '审查配置不完整（未审查）',
        reasonNoInput: '没有可送审的内容',
        reasonWithDetail: '{text}：{detail}',
        reasonRaw: '原始原因',
        verdictWarn: '放行 · 警告',
    };
    assert.deepEqual(Object.keys(expected).sort(), [...NEW_KEYS].sort());
    for (const [key, value] of Object.entries(expected)) assert.equal(zh(key), value, `records.${key}`);
});

test('locale: placeholders agree across the three files', () => {
    const placeholders = (value) => [...new Set([...String(value).matchAll(/\{([A-Za-z]\w*)\}/g)].map((match) => match[1]))].sort();
    for (const key of NEW_KEYS) {
        const base = placeholders(zh(key));
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(messages[name].riskAudit.records[key]), base, `${name}: records.${key} 占位符`);
        }
    }
    assert.deepEqual(placeholders(zh('reasonWithDetail')), ['detail', 'text']);
    assert.deepEqual(placeholders(zh('reasonUpstreamStatus')), ['code']);
});

test('source guards: record-reason has no runtime imports, and the card keeps the raw reason in title', () => {
    for (const line of read('src/components/modules/risk-audit/record-reason.ts').split('\n')) {
        const trimmed = line.trim();
        if (trimmed.startsWith('import ')) assert.ok(trimmed.startsWith('import type '), `只允许 import type：${trimmed}`);
    }
    const card = read('src/components/modules/risk-audit/risk-records.tsx');
    assert.match(card, /title=\{record\.reason\}>\{formatRecordReason\(record\.reason, t\)\}/,
        '白话那行要带原文 title（不丢真话）');
    assert.match(card, /t\('records\.reasonRaw'\)/, '展开区要能看原始原因');
    assert.doesNotMatch(card, /formatRecordReason\(sample/, '取样原文不走 reason 翻译');
});
