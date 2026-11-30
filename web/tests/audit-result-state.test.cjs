'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

// 原始观测行的状态归类是纯函数，但它住在组件文件里（渲染与判定必须同一口径，
// 各写一遍迟早漂移）。这里直接装载组件模块，只测那个导出函数。
const { auditResultState } = load('src/components/modules/log/AuditReportPanel.tsx', {
    react: { useMemo: (fn) => fn(), useState: (v) => [v, () => {}] },
    'lucide-react': new Proxy({}, { get: (_, key) => key }),
    'next-intl': { useTranslations: () => (key) => key },
    '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
});

test('ok=true 也可能「测出异常」：后端给了正分 finding 就不能显绿', () => {
    // 已标定的 token_delta：跑通了（ok=true），但 Δ 偏离金测 ⇒ 后端 25 分 finding。
    const delta = {
        probe_id: 'token_delta',
        ok: true,
        data: { method: 'differential', usable: true, delta: 100, expected_delta: 80 },
    };
    assert.equal(auditResultState(delta, { hasAnomalyFinding: true }), 'flagged');
    // 同一份 ok=true，但后端没出风险项（Δ=80）才是绿。
    assert.equal(auditResultState(delta), 'ok');
});

test('执行失败只认 error 字段', () => {
    assert.equal(auditResultState({ probe_id: 'liveness', ok: false, error: '上游超时' }), 'failed');
    // 有 error 时哪怕 data 里带了别的标记，也以执行失败为准。
    assert.equal(
        auditResultState({ probe_id: 'glitch', ok: false, error: 'x', data: { analyzable: false } }),
        'failed'
    );
});

test('ok=false 且有可分析证据 + 后端出了风险项才算「测出异常」', () => {
    assert.equal(auditResultState({ probe_id: 'liveness', ok: false, data: {} }, { hasAnomalyFinding: true }), 'flagged');
    // 后端自己都没出风险项：不能替它下结论（回归：长上下文尾部未回显但回答被截断）。
    assert.equal(auditResultState({ probe_id: 'context_canary', ok: false, data: { truncated: true } }), 'insufficient');
});

test('不可解析 / 没拿到样本 / 不适用都不是「测出异常」', () => {
    // glitch_probe.go: Result.OK=obs.Analyzable，不可解析的回复是证据不足。
    assert.equal(auditResultState({ probe_id: 'glitch', ok: false, data: { analyzable: false } }), 'insufficient');
    assert.equal(
        auditResultState({ probe_id: 'fingerprint', ok: true, data: { insufficient_evidence: true } }),
        'insufficient'
    );
    // 上游没报输入用量：工具没拿到样本。
    assert.equal(auditResultState({ probe_id: 'token_delta', ok: true, data: { usable: false } }), 'insufficient');
    // 不适用（签名探针对非 Claude 出站 / token_delta 未标定家族）。
    assert.equal(
        auditResultState({ probe_id: 'signature', ok: true, data: { applicable: false } }),
        'skipped'
    );
    assert.equal(
        auditResultState({ probe_id: 'token_delta', ok: true, data: { not_applicable_reason: 'uncalibrated_family' } }),
        'skipped'
    );
});

test('后端标了 insufficient_evidence 的 ok=false 一律归证据不足', () => {
    // 探针层已盖章“没拿到能下结论的样本”（截断且未回显）：即使外面传了
    // hasAnomalyFinding，也不能归「测出异常」。
    for (const probe of ['liveness', 'echo_rewrite', 'context_canary']) {
        assert.equal(
            auditResultState(
                { probe_id: probe, ok: false, data: { truncated: true, insufficient_evidence: true } },
                { hasAnomalyFinding: true }
            ),
            'insufficient',
            probe
        );
    }
});

test('正常跑通才是 ok，旧报告缺字段时沿用旧口径', () => {
    assert.equal(auditResultState({ probe_id: 'liveness', ok: true, data: {} }), 'ok');
    // 旧报告没有 usable/analyzable/applicable 任何一个键：仍按 ok 渲染。
    assert.equal(auditResultState({ probe_id: 'liveness', ok: true, data: undefined }), 'ok');
});
