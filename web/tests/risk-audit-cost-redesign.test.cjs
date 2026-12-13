'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { renderToStaticMarkup } = require('react-dom/server');
const { load } = require('./load-typescript.cjs');

const base = 'src/components/modules/risk-audit/';
const { auditCostDay, auditCostTotals } = load(base + 'cost-series.ts');
const { renderRiskCost } = load(base + 'risk-cost.tsx', {
    './risk-fields': { Card: 'section' },
    '@/components/ui/button': { Button: 'button' },
});
const day = {
    date: '2026-12-13', decisions_calls: 3, openai_calls: 256, local_runs: 2, reply_guard_blocks: 3,
    blocked: 4, warned: 1, cost: 9, decisions_cost: 0.0004, config_incomplete: 0,
    unpriced_calls: 0, estimated_calls: 0,
};

test('按天取决策费，旧行才回退；本地与中途合计，不把审查结果当调用', () => {
    const legacy = { ...day, cost: 0.25, decisions_cost: undefined, reply_guard_blocks: undefined };
    assert.equal(auditCostDay({ ...day, decisions_cost: 0 }).decisionsCost, 0);
    assert.deepEqual(auditCostTotals([day, legacy]), {
        decisions: 6, decisionsCost: 0.2504, openai: 512, local: 7, replyGuardBlocks: 3,
        blocked: 8, warned: 2, cost: 9.25, unpriced: 0, estimated: 0,
    });
});

const audit = require('../public/locale/zh_hans.json').riskAudit;
function card(row, options) {
    const rows = [row];
    const t = (key, values) => audit.cost[key.split('.')[1]].replace(/\{(\w+)\}/g, (_, name) => values[name]);
    return renderRiskCost({
        t, costRows: rows, costTotals: auditCostTotals(rows), costQuery: { isSuccess: true, data: { rows } },
    }, options).props;
}

test('按日卡片和表格共用金额与计数；仅有配置缺失才显示该列', () => {
    assert.equal(card(day).defaultOpen, false);
    const expanded = card(day, { defaultOpen: true });
    assert.equal(expanded.defaultOpen, true);
    const html = renderToStaticMarkup(expanded.children);
    const [table, mobile] = html.split('</table>');
    for (const part of [table, mobile]) {
        for (const value of ['3 次 · $0.0004', '256 轮 · $0', '5 次 · $0', '4 拦 · 1 警']) assert.ok(part.includes(value), value);
        assert.doesNotMatch(part, /配置不完整/);
    }
    assert.ok(mobile.includes('合计 $0.0004（决策计费）'));
    const incomplete = card({ ...day, config_incomplete: 1, decisions_cost: 0, unpriced_calls: 3 });
    assert.equal(incomplete.defaultOpen, true);
    assert.match(renderToStaticMarkup(incomplete.children), /配置不完整.*3 次 · 缺单价/);
});

test('费用与中途拦截新增词条三语占位一致', () => {
    const params = (s) => [...s.matchAll(/\{(\w+)[,}]/g)].map((match) => match[1]).sort();
    for (const locale of ['zh_hans', 'zh_hant', 'en']) {
        const { cost, records } = require('../public/locale/' + locale + '.json').riskAudit;
        assert.ok(records.methodReplyLocal.trim());
        for (const key of ['decisionTotal', 'decisionPaid', 'openaiFree', 'localFree', 'decisionColumn', 'openaiColumn', 'localColumn', 'runs', 'rounds', 'outcomes']) {
            assert.ok(cost[key].trim());
            assert.deepEqual(params(cost[key]), params(audit.cost[key]), locale + ': ' + key);
        }
    }
});
