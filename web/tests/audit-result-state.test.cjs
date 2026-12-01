'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

// 原始观测行的状态归类是纯函数，但它住在组件文件里（渲染与判定必须同一口径，
// 各写一遍迟早漂移）。这里直接装载组件模块，只测那个导出函数。
const { auditResultState, auditEvidenceText, auditReasonLabel, evidenceLabel } = load(
    'src/components/modules/log/AuditReportPanel.tsx',
    {
        react: { useMemo: (fn) => fn(), useState: (v) => [v, () => {}] },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
    }
);

test('ok=true 也可能「测出异常」：后端给了正分 finding 就不能显绿', () => {
    // 当前口径的 token_delta：跑通了（ok=true）且已标定，但 Δ 偏离金测 ⇒ 后端 25 分 finding。
    const delta = {
        probe_id: 'token_delta',
        ok: true,
        data: { method: 'differential', calibrated: true, usable: true, delta: 100, expected_delta: 80 },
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

test('优先级：正分风险项先于「证据不足」标记，显式跳过与执行失败又各自更优先', () => {
    // 后端真给出了计分风险项：这是「测出异常」。两个视图（本文件与检测页的行）用同
    // 一套顺序：error → 显式跳过 → 正分风险项 → 证据不足标记 → 可判 ok。
    for (const probe of ['liveness', 'echo_rewrite', 'context_canary']) {
        assert.equal(
            auditResultState(
                { probe_id: probe, ok: false, data: { truncated: true, insufficient_evidence: true } },
                { hasAnomalyFinding: true }
            ),
            'flagged',
            probe
        );
        // 没有风险项时，insufficient_evidence 照旧是证据不足：不显绿、也不算执行失败。
        assert.equal(
            auditResultState({ probe_id: probe, ok: false, data: { truncated: true, insufficient_evidence: true } }),
            'insufficient',
            probe
        );
        assert.equal(
            auditResultState({ probe_id: probe, ok: true, data: { insufficient_evidence: true } }),
            'insufficient',
            probe
        );
    }
    // 显式不适用比正分风险项更优先：后端已经声明这项对本家族不成立。
    assert.equal(
        auditResultState({ probe_id: 'signature', ok: true, data: { applicable: false } }, { hasAnomalyFinding: true }),
        'skipped'
    );
    assert.equal(
        auditResultState(
            { probe_id: 'token_delta', ok: true, data: { method: 'differential', calibrated: false } },
            { hasAnomalyFinding: true }
        ),
        'skipped'
    );
    // 执行失败压过一切。
    assert.equal(
        auditResultState({ probe_id: 'liveness', ok: false, error: '上游超时', data: { applicable: false } }, { hasAnomalyFinding: true }),
        'failed'
    );
});

test('不适用原因只认非空字符串：null / 空串 / 纯空白压不掉正分风险项', () => {
    // 脏值（历史行里写坏的 data）不是「后端声明了不适用」。以前只判 `!== undefined`，
    // 一个 null 或空串就能把一条真出了正分 finding 的观测显示成「不适用」。
    for (const blank of [null, '', '   ', '\n\t']) {
        assert.equal(
            auditResultState(
                { probe_id: 'liveness', ok: true, data: { not_applicable_reason: blank } },
                { hasAnomalyFinding: true }
            ),
            'flagged',
            `blank reason must not hide a scored finding: ${JSON.stringify(blank)}`
        );
        // 没风险项时，脏值也不能把一条跑通的样本说成「不适用」。
        assert.equal(
            auditResultState({ probe_id: 'liveness', ok: true, data: { not_applicable_reason: blank } }),
            'ok',
            `blank reason is not an explicit skip: ${JSON.stringify(blank)}`
        );
    }
    // 真正的显式跳过照旧最优先（applicable=false / 后端标了 not_applicable / calibrated=false），
    // 即使同一条 data 上还带着空原因也不能改变这一档。
    assert.equal(
        auditResultState(
            { probe_id: 'liveness', ok: true, data: { applicable: false, not_applicable_reason: '' } },
            { hasAnomalyFinding: true }
        ),
        'skipped'
    );
    assert.equal(
        auditResultState(
            { probe_id: 'liveness', ok: true, data: { not_applicable_reason: '   ' } },
            { hasNotApplicableFinding: true, hasAnomalyFinding: true }
        ),
        'skipped'
    );
    assert.equal(
        auditResultState(
            { probe_id: 'token_delta', ok: true, data: { method: 'differential', calibrated: false, not_applicable_reason: null } },
            { hasAnomalyFinding: true }
        ),
        'skipped'
    );
    // 非空字符串照旧是显式不适用；前后带空白也不影响。
    for (const reason of ['uncalibrated_family', '  no_calibrated_profile  ']) {
        assert.equal(
            auditResultState(
                { probe_id: 'liveness', ok: true, data: { not_applicable_reason: reason } },
                { hasAnomalyFinding: true }
            ),
            'skipped',
            reason
        );
    }
    // 旧字段名 reason 只是补充说明：它单独出现不算「后端声明了不适用」。
    assert.equal(
        auditResultState(
            { probe_id: 'liveness', ok: true, data: { reason: 'no_calibrated_profile' } },
            { hasAnomalyFinding: true }
        ),
        'flagged'
    );
});

test('正常跑通才是 ok，旧报告缺字段时沿用旧口径', () => {
    assert.equal(auditResultState({ probe_id: 'liveness', ok: true, data: {} }), 'ok');
    // 旧报告没有 usable/analyzable/applicable 任何一个键：仍按 ok 渲染。
    assert.equal(auditResultState({ probe_id: 'liveness', ok: true, data: undefined }), 'ok');
});

/* ------------------------------------------------------------------ *
 * 切片 3：旧差分样本的标定口径（只读报告存下来的家族，不拿型号猜）
 * ------------------------------------------------------------------ */

// 旧版本产出的差分结果只写 usable=true，没有 calibrated 键；报告里也可能没有
// not_applicable 提示。这类样本能证明什么，全看报告里存下来的家族。
const legacyDifferential = (data = {}) => ({
    probe_id: 'token_delta',
    ok: true,
    data: { method: 'differential', usable: true, delta: 80, expected_delta: 80, ...data },
});

test('旧差分样本：存下来的家族是 OpenAI 才算已标定，可以显绿', () => {
    assert.equal(auditResultState(legacyDifferential(), { family: 'openai' }), 'ok');
    // 旧报告可能没有 family 单值，只有唯一的 requested_families。
    assert.equal(auditResultState(legacyDifferential(), { families: ['openai'] }), 'ok');
    // 规范名的大小写/空白不影响判断。
    assert.equal(auditResultState(legacyDifferential(), { family: ' OpenAI ' }), 'ok');
    // 新报告自己写 calibrated=true：不看家族。
    assert.equal(auditResultState(legacyDifferential({ calibrated: true })), 'ok');
});

test('旧差分样本：非 OpenAI 或家族不明一律中性，不显绿', () => {
    for (const opts of [
        { family: 'anthropic' },
        { family: 'qwen' },
        { family: 'xai' },
        { family: '' },
        { families: [] },
        // 多个家族 = 歧义，选不出唯一标定区间（后端 tokenDeltaCalibratedDelta 同口径）。
        { families: ['openai', 'qwen'] },
        undefined,
    ]) {
        assert.equal(auditResultState(legacyDifferential(), opts), 'insufficient', JSON.stringify(opts));
    }
    // 多家族时后端要求「恰好一个」家族才算已标定：展示用的 family 单值是 openai 也不算。
    assert.equal(
        auditResultState(legacyDifferential(), { family: 'openai', families: ['openai', 'qwen'] }),
        'insufficient'
    );
});

test('历史家族不拿型号别名猜，也不把泛化别名当规范名', () => {
    // 报告里只有型号名（requested_model）、没有家族元数据：gpt- 前缀不能当 OpenAI。
    assert.equal(
        auditResultState({ ...legacyDifferential(), requested_model: 'gpt-5.5' }, { family: '' }),
        'insufficient'
    );
    for (const alias of ['gpt', 'chatgpt', 'oai', 'openai-compatible']) {
        assert.equal(auditResultState(legacyDifferential(), { family: alias }), 'insufficient', alias);
    }
});

test('显式的不适用优先：calibrated=false / 后端标了 not_applicable 都算跳过', () => {
    assert.equal(auditResultState(legacyDifferential({ calibrated: false }), { family: 'openai' }), 'skipped');
    assert.equal(auditResultState(legacyDifferential(), { hasNotApplicableFinding: true }), 'skipped');
});

/* ------------------------------------------------------------------ *
 * 家族元数据：requested_families 只在缺失时回退；写坏了/矛盾了不能翻绿
 * ------------------------------------------------------------------ */

// 日志详情视图的夹具：同一条旧差分样本，报告里存下来的家族元数据不同。
const legacyWithCalibrated = (calibrated) => legacyDifferential({ calibrated });

test('requested_families 只在缺失时才回退到 family', () => {
    // 缺失（连键都没有）= 只能看单值 family。
    assert.equal(auditResultState(legacyWithCalibrated(undefined), { family: 'openai' }), 'ok');
    assert.equal(auditResultState(legacyWithCalibrated(undefined), { family: 'xai' }), 'insufficient');
    // 存在且唯一：按它判，不因为 family 写了别的就冲掉（矛盾见下一条）。
    assert.equal(auditResultState(legacyWithCalibrated(undefined), { families: ['openai'] }), 'ok');
    assert.equal(auditResultState(legacyWithCalibrated(undefined), { families: [' OpenAI '] }), 'ok');
});

test('requested_families 为空/多个/类型不对时不能靠 calibrated=true 翻绿', () => {
    // 空数组、多家族、元素不是字符串、整个字段不是数组：全部是「读不出唯一家族」，
    // 不能回退到 family，也不能被结果自己写的 calibrated=true 洗白。
    for (const families of [[], ['openai', 'qwen'], ['openai', 7], [''], ['   '], 'openai', 7, {}]) {
        assert.equal(
            auditResultState(legacyWithCalibrated(true), { families }),
            'insufficient',
            JSON.stringify(families)
        );
    }
    // 没有回退：family 写了 openai 也不能把空的 requested_families 补好。
    assert.equal(
        auditResultState(legacyWithCalibrated(true), { families: [], family: 'openai' }),
        'insufficient'
    );
    assert.equal(
        auditResultState(legacyWithCalibrated(undefined), { families: [], family: 'openai' }),
        'insufficient'
    );
});

test('明确的非 OpenAI 家族压过 calibrated=true（矛盾的元数据不能翻绿）', () => {
    assert.equal(auditResultState(legacyWithCalibrated(true), { family: 'xai' }), 'insufficient');
    assert.equal(auditResultState(legacyWithCalibrated(true), { families: ['qwen'] }), 'insufficient');
    // 两处并存但矛盾：只要有一处明确不是已标定家族，就走保守那一侧。
    assert.equal(
        auditResultState(legacyWithCalibrated(true), { families: ['openai'], family: 'xai' }),
        'insufficient'
    );
    assert.equal(
        auditResultState(legacyWithCalibrated(true), { families: ['qwen'], family: 'openai' }),
        'insufficient'
    );
    // 没有任何家族元数据时，新报告自己写的 calibrated=true 仍然是准的。
    assert.equal(auditResultState(legacyWithCalibrated(true)), 'ok');
    assert.equal(auditResultState(legacyWithCalibrated(true), { family: '' }), 'ok');
    // calibrated=false 照旧是显式跳过（不因为家族是 OpenAI 就改口）。
    assert.equal(auditResultState(legacyWithCalibrated(false), { families: ['openai'] }), 'skipped');
});

test('真风险项压过家族推断：旧报告里的正分 finding 仍然算测出异常', () => {
    assert.equal(
        auditResultState(legacyDifferential({ delta: 100 }), { hasAnomalyFinding: true }),
        'flagged',
        '后端自己给出的正分 finding 不能被家族推断盖掉'
    );
});

test('裸 ok=false（没 error、没 finding）是中性证据不足，不是执行失败', () => {
    assert.equal(auditResultState({ probe_id: 'token_delta', ok: false }), 'insufficient');
    assert.equal(auditResultState({ probe_id: 'liveness', ok: false, data: {} }), 'insufficient');
    // 有 error 才是执行失败。
    assert.equal(auditResultState({ probe_id: 'token_delta', ok: false, error: '上游超时' }), 'failed');
});

test('证据键与原因码说人话，认不出的原样露出', () => {
    assert.equal(auditReasonLabel('uncalibrated_family'), '模型家族未标定，这项不参与判定');
    assert.equal(auditReasonLabel('no_calibrated_profile'), '没有可比的标定样本');
    assert.equal(auditReasonLabel('brand_new_code'), 'brand_new_code', '未知码回落到裸码');
    assert.equal(auditReasonLabel(undefined), '');

    assert.equal(evidenceLabel('expected_delta'), '标定用量差');
    assert.equal(evidenceLabel('brand_new_key'), 'brand_new_key');

    assert.equal(auditEvidenceText('calibrated', true), '是');
    assert.equal(auditEvidenceText('delta', 80), '80');
    assert.equal(auditEvidenceText('reason', 'uncalibrated_family'), '模型家族未标定，这项不参与判定');
    assert.equal(auditEvidenceText('usage_base', { prompt: 3 }), '{"prompt":3}');
    assert.equal(auditEvidenceText('brand_new_key', null), '—');
});
