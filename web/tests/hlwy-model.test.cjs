'use strict';

// Run from web/: node --test tests/hlwy-model.test.cjs

const test = require('node:test');
const assert = require('node:assert');
const { load } = require('./load-typescript.cjs');
const {
    comparisonFixture,
    countsFixture,
    dist355,
    makeJob,
    reportFixture,
    rawNumbers,
    baselineEntryFixture,
    snapshotFixture,
} = require('./hlwy-harness.cjs');

/**
 * hlwy 纯读模型（model-audit/hlwy.ts）的契约测试。
 *
 * 这一层是「报告 → 界面」之间唯一的翻译层，所有「能不能显示分数」「缺字段时
 * 说什么」的判断都在这里，所以盒子在外面测：界面只负责把这里算出来的东西画出来。
 */

const hlwy = load('src/components/modules/model-audit/hlwy.ts');

/* ------------------------------------------------------------------ *
 * 解析：旧报告不受影响，坏报告不编数字
 * ------------------------------------------------------------------ */

test('legacy probe report stays on the old path', () => {
    // 多探针报告没有 baseline_comparison：必须返回 null，让页面继续走旧的展示，
    // 不能因为读不出对照就把一份正常报告显示成空的。
    assert.equal(hlwy.readHlwyComparison({ verdict: 'none', results: [] }), null);
    assert.equal(hlwy.readHlwyComparison(null), null);
    assert.equal(hlwy.readHlwyComparison(undefined), null);
    assert.equal(hlwy.readHlwyComparison({}), null);
});

test('a hlwy report without a comparison block is openable but says so', () => {
    // 只有 kind、没有 baseline_comparison：能打开（它不是坏文件），但什么都不许编。
    const view = hlwy.readHlwyComparison({ kind: 'hlwy_compare' });
    assert.ok(view, 'kind alone identifies the report');
    assert.equal(view.counts, null, 'no counts object is invented');
    assert.equal(view.hasScore, false);
    assert.match(view.problem, /没有对照细节/);
});

test('missing counts never turn into zeros', () => {
    const view = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ counts: undefined }) })
    );
    assert.equal(view.counts, null);
    assert.equal(view.hasScore, false, 'cannot score without a sample ledger');
    assert.match(view.problem, /采样计数缺失/);
});

test('a damaged count field drops the whole ledger instead of half of it', () => {
    const view = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ counts: countsFixture({ valid: '100' }) }) })
    );
    assert.equal(view.counts, null, 'one wrong type invalidates the ledger, it is not silently patched');
});

/* ------------------------------------------------------------------ *
 * 分数：只在报告自己说可评分时出现
 * ------------------------------------------------------------------ */

test('scorable report shows a score', () => {
    const view = hlwy.readHlwyComparison(reportFixture());
    assert.equal(view.hasScore, true);
    assert.equal(view.chosen.percent, '86.50%', '0..1 raw value is rendered as a percent');
});

test('unknown comparability does not suppress the score', () => {
    // 「采样条件没记录全」是一条警告，不是「不能比」。把它当成不能比，
    // 会把一份算得出来的分布对比直接藏掉。
    const view = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ comparability: 'unknown' }) })
    );
    assert.equal(view.hasScore, true);
    assert.match(hlwy.hlwyComparabilityLabel(view.comparability), /没有完整记录/);
});

test('incompatible and insufficient never show a percent', () => {
    const incompatible = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ comparability: 'incompatible' }) })
    );
    assert.equal(incompatible.hasScore, false);
    assert.equal(incompatible.sufficiency, 'scorable', 'sufficiency is separate from comparability');

    const insufficient = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ sufficiency: 'insufficient' }) })
    );
    assert.equal(insufficient.hasScore, false);
});

test('an explicit scorable=false wins over the enum', () => {
    const view = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ scorable: false }) })
    );
    assert.equal(view.scorable, false);
    assert.equal(view.hasScore, false, 'the report said it is not scorable; we do not overrule it');
});

test('canceled / timed_out / interrupted are marked partial', () => {
    for (const execution of ['canceled', 'timed_out', 'interrupted']) {
        const view = hlwy.readHlwyComparison(
            reportFixture({ baseline_comparison: comparisonFixture({ execution }) })
        );
        assert.equal(view.partial, true, execution);
    }
    assert.equal(hlwy.readHlwyComparison(reportFixture()).partial, false);
});

/* ------------------------------------------------------------------ *
 * 分箱
 * ------------------------------------------------------------------ */

test('36 bins cover 1..355 and add up to the whole distribution', () => {
    const shares = hlwy.hlwyBinShares(dist355());
    assert.equal(shares.length, hlwy.HLWY_BIN_COUNT);
    const total = shares.reduce((sum, v) => sum + v, 0);
    assert.ok(Math.abs(total - 1) < 1e-9, `bins must sum to 1, got ${total}`);
    // 第一段吃下 dist[0..9]（数字 1..10），最后一段吃下 dist[350..354]（数字 351..355）。
    assert.ok(Math.abs(shares[0] - 0.6) < 1e-12, `first bin is digits 1..10, got ${shares[0]}`);
    assert.ok(Math.abs(shares[35] - 0.4) < 1e-12, `last bin is digits 351..355, got ${shares[35]}`);
    assert.deepEqual(hlwy.hlwyBinRange(0), { from: 1, to: 10, label: '1–10' });
    assert.deepEqual(hlwy.hlwyBinRange(35), { from: 351, to: 355, label: '351–355' });
});

test('a damaged distribution falls back to the raw numbers instead of drawing garbage', () => {
    // 数组长度对但内容坏了：整条分布丟掉，改用原始数字重算（原始数字本身仍然有效），
    // 而不是拿着一个带字符串的数组去画图。
    const view = hlwy.readHlwyComparison(
        reportFixture({
            baseline_comparison: comparisonFixture({ distribution: new Array(355).fill('x') }),
        })
    );
    assert.equal(view.distribution.length, 355);
    const sum = view.distribution.reduce((a, b) => a + b, 0);
    assert.ok(Math.abs(sum - 1) < 1e-9, `distribution is rebuilt from raw numbers, got ${sum}`);
    const shares = hlwy.hlwyBinShares(view.distribution);
    assert.equal(shares.length, hlwy.HLWY_BIN_COUNT);
    assert.equal(shares[35], 0, 'the fixture only sampled digits 1..100');
});

test('a wrong-length distribution yields no bins at all', () => {
    assert.deepEqual(hlwy.hlwyBinShares(null), []);
    assert.deepEqual(hlwy.hlwyBinShares([1, 2, 3]), [], 'length is 355 or nothing — no truncation, no padding');
});

/* ------------------------------------------------------------------ *
 * 基准快照 = numberdist.Baseline 的完整形状
 * ------------------------------------------------------------------ */

test('a baseline snapshot is read as a full Baseline: source.kind, raw numbers, counts', () => {
    const base = snapshotFixture();
    const view = hlwy.readHlwyComparison(
        reportFixture({
            baseline_comparison: comparisonFixture({
                baseline_snapshots: [base],
                matches: [{ baseline_id: base.id, rank: 1, overall: 0.8 }],
                chosen_baseline_id: base.id,
            }),
        })
    );
    const chosen = view.chosen;
    assert.equal(chosen.label, '社区基准 A');
    assert.equal(chosen.sourceKind, 'builtin_hlwy', 'the source lives at source.kind');
    assert.match(chosen.sourceText, /hlwy 社区基准/);
    assert.equal(chosen.validCount, 200, 'valid count is len(raw_numbers), not a stored derived copy');
    assert.equal(chosen.collectedAt, '2026-01-02T03:04:05Z');
    assert.equal(view.snapshots[0].payloadSha256.length, 64);
});

test('the baseline series comes from the counts when raw numbers are gone', () => {
    const base = snapshotFixture();
    delete base.raw_numbers;
    const view = hlwy.readHlwyComparison(
        reportFixture({
            baseline_comparison: comparisonFixture({
                baseline_snapshots: [base],
                matches: [{ baseline_id: base.id, rank: 1, overall: 0.8 }],
                chosen_baseline_id: base.id,
            }),
        })
    );
    const baseline = view.bins.map((bin) => bin.baseline);
    assert.equal(baseline.every((share) => typeof share === 'number'), true, 'counts still give a distribution');
    const total = baseline.reduce((sum, share) => sum + share, 0);
    assert.ok(Math.abs(total - 1) < 1e-9, `baseline shares must sum to 1, got ${total}`);
});

test('an abbreviated snapshot does not get silently reshaped into a Baseline', () => {
    // 后端曾回过一份「只有 id/label/valid_count」的缩水快照：那不是能离线重算的证据。
    const abbreviated = {
        id: 'hlwy:base@aaa111',
        label: '社区基准 A',
        source_kind: 'builtin_hlwy',
        valid_count: 200,
        distribution: dist355(),
        mode: 43,
    };
    const view = hlwy.readHlwyComparison(
        reportFixture({
            baseline_comparison: comparisonFixture({
                baseline_snapshots: [abbreviated],
                matches: [{ baseline_id: abbreviated.id, rank: 1, overall: 0.8 }],
                chosen_baseline_id: abbreviated.id,
            }),
        })
    );
    const chosen = view.chosen;
    assert.equal(chosen.sourceKind, '', 'no flat source_kind fallback');
    assert.match(chosen.sourceText, /来源未标注/);
    assert.equal(chosen.validCount, null, 'no fabricated sample count');
    assert.equal(
        view.bins.every((bin) => bin.baseline === null),
        true,
        'no distribution means no baseline series, and the UI shows a dash instead'
    );
});

test('an empty counts array is not turned into a zero distribution', () => {
    const base = snapshotFixture({ raw_numbers: [], counts: new Array(355).fill(0) });
    const view = hlwy.readHlwyComparison(
        reportFixture({
            baseline_comparison: comparisonFixture({
                baseline_snapshots: [base],
                matches: [{ baseline_id: base.id, rank: 1, overall: 0.8 }],
                chosen_baseline_id: base.id,
            }),
        })
    );
    assert.equal(view.snapshots[0].distribution, null);
    assert.equal(view.snapshots[0].validCount, 0, 'an empty baseline is 0 samples, which is a fact, not a guess');
});

/* ------------------------------------------------------------------ *
 * 打开历史结果
 * ------------------------------------------------------------------ */

test('stored report reader accepts hlwy reports that have no results array', () => {
    const raw = reportFixture();
    delete raw.results;
    const read = hlwy.readStoredReport(JSON.stringify(raw));
    assert.equal(read.ok, true);
    assert.equal(read.hlwy, true);
    assert.deepEqual(read.view.results, [], 'results is filled in so the old page shell still works');
});

test('stored report reader keeps rejecting broken files, with a reason', () => {
    assert.deepEqual(hlwy.readStoredReport(''), { ok: false, error: '这份报告是空的' });
    assert.deepEqual(hlwy.readStoredReport('   '), { ok: false, error: '这份报告是空的' });
    assert.equal(hlwy.readStoredReport('{oops').ok, false);
    assert.match(hlwy.readStoredReport('{oops').error, /解析失败/);
    // 更早期的旧报告根本没有 results 键（不是「有这个键但坏了」）：能打开，
    // 补空数组；存下来的 verdict/summary 一律不动。
    const legacy = hlwy.readStoredReport(JSON.stringify({ verdict: 'none', score: 0 }));
    assert.equal(legacy.ok, true);
    assert.equal(legacy.hlwy, false, '一份旧的多探针报告不是对照报告');
    assert.deepEqual(legacy.view.results, [], 'absent results is filled in for the old page shell');
    assert.equal(legacy.view.verdict, 'none', 'stored verdict is untouched');
    // results 存在且是空数组：照旧可以打开。
    const legacyOk = hlwy.readStoredReport(JSON.stringify({ verdict: 'none', results: [] }));
    assert.equal(legacyOk.ok, true);
    assert.equal(legacyOk.hlwy, false);
});

test('stored report reader still rejects present-but-malformed results', () => {
    // 「没有这个键」和「有这个键但不是数组」是两件事：后者是脏数据，不能补成空数组，
    // 否则一份读不懂的报告会被伪装成「跑过但没结果」。
    for (const results of ['x', 3, {}, null, true]) {
        const read = hlwy.readStoredReport(JSON.stringify({ verdict: 'none', results }));
        assert.equal(read.ok, false, JSON.stringify(results));
        assert.match(read.error, /不完整/, JSON.stringify(results));
    }
    // hlwy 报告的 results 本来就不是展示依据：那边照旧补空数组（行为不变）。
    const hlwyMalformed = hlwy.readStoredReport(JSON.stringify(reportFixture({ results: 'x' })));
    assert.equal(hlwyMalformed.ok, true);
    assert.equal(hlwyMalformed.hlwy, true);
    assert.deepEqual(hlwyMalformed.view.results, []);
});

test('stored report reader only normalizes absent results for typed report metadata', () => {
    // `{}`、只有无关键、或者键名对但值是 null/错类型：都不是一份可读的报告。
    // 只看到一个熟悉的键名就补空数组，会让页面把读不出来的历史行说成「未见异常」。
    const rejected = [
        {},
        { foo: 'bar' },
        { verdict: null },
        { verdict: 3 },
        { verdict: { level: 'none' } },
        { plain: [] },
        { plain: null },
        { findings: 'oops' },
        { errors: {} },
        { requested_model: '   ' },
        { requested_families: 'openai' },
        { score: null },
        { disclaimer: null },
    ];
    for (const raw of rejected) {
        const read = hlwy.readStoredReport(JSON.stringify(raw));
        assert.equal(read.ok, false, JSON.stringify(raw));
        assert.match(read.error, /可识别/, JSON.stringify(raw));
    }

    // 带类型的报告元数据（非空文本 / 有限数字 / 数组 / 普通对象）才允许把缺失的
    // results 补成空数组：这是历史报告「没有这个键」的旧形状。
    const accepted = [
        { verdict: 'none' },
        { score: 0 },
        { plain: { headline: 'x' } },
        { findings: [] },
        { requested_model: 'gpt-x' },
    ];
    for (const raw of accepted) {
        const read = hlwy.readStoredReport(JSON.stringify(raw));
        assert.equal(read.ok, true, JSON.stringify(raw));
        assert.equal(read.hlwy, false, JSON.stringify(raw));
        assert.deepEqual(read.view.results, [], JSON.stringify(raw));
    }
});

/* ------------------------------------------------------------------ *
 * 文案：中性，不判真假
 * ------------------------------------------------------------------ */

test('labels stay neutral and honest about unknown values', () => {
    assert.equal(hlwy.hlwyExecutionLabel('canceled'), '已停止，保留已有结果');
    assert.equal(hlwy.hlwyExecutionLabel('nonsense'), '状态未知');
    assert.equal(hlwy.hlwyComparabilityLabel('incompatible'), '协议或题目不兼容，不能放在一起比');
    const rows = hlwy.hlwyConditionRows(null);
    assert.equal(rows.length, 1);
    assert.match(rows[0].value, /未知/);
    const typed = hlwy.hlwyConditionRows({ temperature_state: 'absent', top_p_state: 'value', stream: true });
    const byLabel = Object.fromEntries(typed.map((row) => [row.label, row.value]));
    assert.equal(byLabel.temperature, '未下发（观测到省略）');
    assert.equal(byLabel.top_p, '未知', 'state=value without a value is unknown, not 0');
    assert.equal(byLabel.stream, '是');
    assert.equal(byLabel['接口协议'], '未知');
    assert.equal(byLabel['题目协议'], '未知');
    assert.equal(hlwy.hlwySourceLabel('local_capture'), '本地自采');
    assert.match(hlwy.hlwySourceLabel('weird'), /来源未识别/);
});

test('baseline option labels contain only the human name', () => {
    assert.equal(hlwy.hlwyBaselineOptionLabel(baselineEntryFixture()), '社区基准 A');
    assert.equal(hlwy.hlwyBaselineOptionLabel(baselineEntryFixture({ collected_at: null })), '社区基准 A');
    assert.equal(hlwy.hlwyBaselineOptionLabel(baselineEntryFixture({ unavailable: true, reason_code: 'hash_mismatch' })), '社区基准 A');
});

test('report display ignores historic backend summaries and internal identifiers', () => {
    const view = hlwy.readHlwyComparison(reportFixture({
        plain: { headline: 'old internal headline', summary: 'hlwy-builtin:id@hash' },
    }));
    assert.match(view.headline, /数字习惯对照/);
    assert.match(view.summary, /收到100个有效回答/);
    assert.match(view.summary, /社区基准 A/);
    assert.doesNotMatch(view.headline + view.summary, /internal|hlwy-builtin|@hash/);
    const missing = hlwy.readHlwyComparison(reportFixture({
        baseline_comparison: comparisonFixture({ baseline_snapshots: [], counts: undefined }),
    }));
    assert.match(missing.summary, /有效回答数量未知/);
    assert.doesNotMatch(missing.summary, /hlwy:|@/);
});

test('stop reasons show readable explanations without leaking internal codes', () => {
    assert.equal(hlwy.hlwyStopReasonLabel(''), '');
    assert.equal(hlwy.hlwyStopReasonLabel('run_timeout'), '采样时间已到，提前结束');
    assert.match(hlwy.hlwyStopReasonLabel('http_401'), /认证失败/);
    assert.match(hlwy.hlwyStopReasonLabel('http_418'), /请求未被接受/);
    assert.equal(hlwy.hlwyStopReasonLabel('new_internal_code'), '采样未能继续，具体原因未记录');
});

test('an unusable catalog entry explains itself in human words', () => {
    assert.equal(hlwy.hlwyEntryUnavailableText(baselineEntryFixture({ unavailable: true, reason_code: 'hash_mismatch' })), '内容和哈希对不上，可能被改过');
    assert.equal(hlwy.hlwyEntryUnavailableText(baselineEntryFixture({ unavailable: true, reason_code: 'counts_mismatch' })), '计数和原始数字对不上');
    // 不认识的原因码带上原码，方便对照后端日志，但不把机器串当成整句解释。
    assert.match(
        hlwy.hlwyEntryUnavailableText(baselineEntryFixture({ unavailable: true, reason_code: 'weird_code' })),
        /服务端校验没通过（weird_code）/
    );
});

/* ------------------------------------------------------------------ *
 * 原因码、条件对照、柱子高度：都是纯函数，单独钉住
 * ------------------------------------------------------------------ */

test('reason codes become human sentences, unrecognised ones stay honest', () => {
    const known = hlwy.hlwyReasonMessages(['protocol_mismatch', 'temperature_differs', 'conditions_incomplete']);
    assert.deepEqual(
        known.map((row) => row.severity),
        ['incompatible', 'differs', 'unknown']
    );
    assert.equal(known[0].text, '两边题目协议不同，分布不能放在一起比');
    assert.equal(known[1].text, '两边 temperature 不同');

    const unknown = hlwy.hlwyReasonMessages(['brand_new_code']);
    assert.equal(unknown.length, 1);
    assert.doesNotMatch(unknown[0].text, /brand_new_code/, 'a raw enum is not an explanation');
    assert.match(unknown[0].text, /本地还没有这条原因的说明/);
    // 码本身留着，用来对照服务端记录。
    assert.equal(unknown[0].code, 'brand_new_code');
    assert.deepEqual(hlwy.hlwyReasonMessages([]), []);
});

test('conditions are compared one by one against the baseline', () => {
    const rows = hlwy.hlwyConditionCompareRows(
        { protocol: 'anthropic-messages', parser_version: 'v1', temperature_state: 'value', temperature: 1 },
        { protocol: 'anthropic-messages', parser_version: 'v2', temperature_state: 'value', temperature: 0 }
    );
    const byLabel = Object.fromEntries(rows.map((row) => [row.label, row]));
    assert.equal(byLabel['接口协议'].state, 'same');
    assert.equal(byLabel['解析版本'].state, 'differs');
    assert.equal(byLabel.temperature.state, 'differs');
    assert.equal(byLabel.temperature.run, '1');
    assert.equal(byLabel.temperature.baseline, '0');
    // 两边都没记录 → 未知；一边没记录 → 也不能写成「一致」。
    assert.equal(byLabel['题目协议'].state, 'unknown');
    const oneSided = Object.fromEntries(
        hlwy.hlwyConditionCompareRows(
            { transport_profile: 'direct' },
            { transport_profile: '' }
        ).map((row) => [row.label, row])
    );
    assert.equal(oneSided['传输形态'].state, 'unknown');
    // 基准没有条件记录时不做对照，由界面直说。
    assert.deepEqual(hlwy.hlwyConditionCompareRows({ protocol: 'x' }, null), []);
    assert.deepEqual(hlwy.hlwyConditionCompareRows(null, { protocol: 'x' }), []);
});

test('bar heights never invent a positive bar for a zero or unknown share', () => {
    assert.equal(hlwy.hlwyBarHeightPx(0, 0.5), 0, 'a zero share is zero pixels');
    assert.equal(hlwy.hlwyBarHeightPx(0.25, 0.5), 40);
    assert.equal(hlwy.hlwyBarHeightPx(0.0001, 0.5), 1, 'a tiny but real share stays visible');
    assert.equal(hlwy.hlwyBarHeightPx(0.5, 0), 0, 'no scale, no bars');
    // 刻度按数字 1–355 均分给位置。
    assert.deepEqual(
        hlwy.HLWY_AXIS_TICKS.map((tick) => tick.digit),
        [1, 100, 200, 355]
    );
    assert.equal(hlwy.HLWY_AXIS_TICKS[0].pct, 0);
    assert.equal(hlwy.HLWY_AXIS_TICKS[3].pct, 100);
});
