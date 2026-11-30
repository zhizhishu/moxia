const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');

const { load } = require('./load-typescript.cjs');

const { parseAuditReport, dropRetiredProbes } = load('src/components/modules/log/audit-report.ts');

// `model_audit_report` 是 Go 侧 behavior.ViewReport 的 JSON，前端照着读。
// 两侧字段名对不上时前端**不会报错**：JSON.parse 成功，每个字段都是 undefined，
// 面板静默变空白。没有编译期信号，也没有运行期信号。
//
// 所以这里做两件事：
//   1. 对着 Go 源码的 struct tag 逐字核对前端类型声明（防"改了 Go 忘了前端"）
//   2. 钉住解析的边界行为（空/坏/数组 都不能炸整个弹窗）

const GO_VIEW = path.resolve(__dirname, '../../internal/modelverify/behavior/view.go');
const GO_SCORE = path.resolve(__dirname, '../../internal/modelverify/behavior/score.go');

/** 从 Go 源码里抠某个 struct 的全部 json tag。 */
function goJSONTags(source, structName) {
    const start = source.indexOf(`type ${structName} struct {`);
    assert.ok(start >= 0, `Go 源码里找不到 struct ${structName}`);
    const body = source.slice(start, source.indexOf('\n}', start));
    return [...body.matchAll(/json:"([a-zA-Z0-9_]+)[,"]/g)].map((m) => m[1]);
}

test('前端报告的字段名与 Go 侧 ViewReport 的 json tag 逐字一致', () => {
    const src = readFileSync(GO_VIEW, 'utf8');
    const goTags = goJSONTags(src, 'ViewReport');

    // 前端真正消费的字段（渲染时会读的）。results/findings 的元素结构另有断言。
    const consumed = [
        'requested_model',
        'score',
        'verdict',
        'findings',
        'errors',
        'disclaimer',
        'plain',
        'family',
    ];

    for (const field of consumed) {
        assert.ok(
            goTags.includes(field),
            `Go ViewReport 没有 json tag "${field}"，但前端在读它 —— ` +
                `字段一旦改名，前端不会报错，面板会静默变空。Go 侧现有 tag: ${goTags.join(', ')}`
        );
    }
});

test('plain 的四段人话文案字段名前后端一致', () => {
    const src = readFileSync(path.resolve(__dirname, '../../internal/modelverify/behavior/plain.go'), 'utf8');
    const goTags = goJSONTags(src, 'PlainVerdict');

    for (const field of ['level', 'headline', 'meaning', 'caveat', 'next_step']) {
        assert.ok(
            goTags.includes(field),
            `Go PlainVerdict 没有 json tag "${field}"。` +
                `其中 caveat 尤其不能丢 —— 它是"这不能说明什么"的诚实边界，` +
                `前端藏掉它就会把检测结论读成验真证书。现有 tag: ${goTags.join(', ')}`
        );
    }
});

test('findings 的元素字段名与 Go ViewFinding 一致', () => {
    const src = readFileSync(GO_VIEW, 'utf8');
    const goTags = goJSONTags(src, 'ViewFinding');
    // status 是可选提示位（omitempty）：缺省 = 可判，not_applicable = 未标定/歧义只作提示。
    for (const field of ['probe', 'severity', 'score', 'title', 'evidence', 'recommendation', 'status']) {
        assert.ok(goTags.includes(field), `Go ViewFinding 没有 json tag "${field}"`);
    }

    // 面板的独立类型声明也必须跟着走：它不 import 接口，字段名写错不会报错。
    const ts = readFileSync(path.resolve(__dirname, '../src/components/modules/log/audit-report.ts'), 'utf8');
    const start = ts.indexOf('interface AuditReportFinding {');
    assert.ok(start >= 0, '前端缺少 AuditReportFinding 接口');
    const body = ts.slice(start, ts.indexOf('\n}', start));
    assert.match(body, /\bstatus\?:/, '前端 AuditReportFinding 缺少字段 status');
});

test('errors 的元素是 {probe,error}，不是 probe_id/message', () => {
    const src = readFileSync(GO_SCORE, 'utf8');
    const goTags = goJSONTags(src, 'ProbeError');
    assert.deepEqual(goTags, ['probe', 'error']);
});

test('results 的元素是 {probe_id,ok,data,error}，不是 probe/title', () => {
    // 注意：results 用的是 probe_id（ViewResult），而 findings/errors 用的是 probe。
    // 两边混用不会报错，只会让「原始观测」整块静默变成空白。
    const src = readFileSync(GO_VIEW, 'utf8');
    const goTags = goJSONTags(src, 'ViewResult');
    assert.deepEqual(goTags, ['probe_id', 'ok', 'data', 'error']);

    // 前端类型声明必须跟着这几个 tag 走，不能自己改名字。
    const ts = readFileSync(path.resolve(__dirname, '../src/components/modules/log/audit-report.ts'), 'utf8');
    const start = ts.indexOf('interface AuditReportResult {');
    assert.ok(start >= 0, '前端缺少 AuditReportResult 接口 —— results 会退回 unknown[]');
    const body = ts.slice(start, ts.indexOf('\n}', start));
    for (const field of goTags) {
        assert.match(body, new RegExp(`\\b${field}\\?:`), `前端 AuditReportResult 缺少字段 ${field}`);
    }
});

// ── 解析边界 ────────────────────────────────────────────────────────────────

test('空列与空串都视为"没检测过"，返回 null 而不是空壳报告', () => {
    assert.equal(parseAuditReport(undefined), null);
    assert.equal(parseAuditReport(null), null);
    assert.equal(parseAuditReport(''), null);
    assert.equal(parseAuditReport('   \n\t '), null);
});

test('坏 JSON 返回 null，绝不抛异常', () => {
    // 库里可能存着旧版本写下的或人工改坏的历史记录。为一条读不懂的旧记录
    // 让整个详情弹窗白屏，等于用脏数据惩罚正在查当前问题的用户。
    assert.equal(parseAuditReport('{'), null);
    assert.equal(parseAuditReport('not json at all'), null);
    assert.equal(parseAuditReport('{"a":'), null);
});

test('合法 JSON 但不是报告（数组 / null / 标量）也返回 null', () => {
    // 这些都能被 JSON.parse 吞下，放过去会在渲染时按对象取属性而炸。
    assert.equal(parseAuditReport('[]'), null);
    assert.equal(parseAuditReport('[1,2,3]'), null);
    assert.equal(parseAuditReport('null'), null);
    assert.equal(parseAuditReport('42'), null);
    assert.equal(parseAuditReport('"a string"'), null);
});

test('真实形态的报告能被解析出来，关键字段可读', () => {
    const raw = JSON.stringify({
        requested_model: 'gpt-6-astra',
        score: 42,
        verdict: 'high',
        findings: [
            {
                probe: 'token_arithmetic',
                severity: 'high',
                score: 30,
                title: 'token 对不上',
                evidence: { input: 10, output: 5, sum: 15, total: 99 },
                recommendation: '换渠道复核',
            },
        ],
        errors: [{ probe: 'ttft_histogram', error: '上游没返回首字时间' }],
        disclaimer: '检查结果提供参考，不等同模型真实性证明。',
        plain: {
            level: 'high',
            headline: '看着像换过模型',
            meaning: '这次回复的 token 总量对不上。',
            caveat: '这不能证明模型是假的 —— 上游可能只是做了截断。',
            next_step: '换一个渠道再测一次。',
        },
        family: 'openai',
    });

    const parsed = parseAuditReport(raw);
    assert.ok(parsed);
    assert.equal(parsed.verdict, 'high');
    assert.equal(parsed.score, 42);
    assert.equal(parsed.findings.length, 1);
    assert.equal(parsed.findings[0].title, 'token 对不上');
    assert.equal(parsed.errors[0].error, '上游没返回首字时间');
    // caveat 必须在 —— 它是最容易被"优化"掉、又最不能丢的一段。
    assert.match(parsed.plain.caveat, /不能证明/);
});

test('带 results 的报告能解析出来，data 里的键值可读', () => {
    const raw = JSON.stringify({
        requested_model: 'gpt-6-astra',
        verdict: 'low',
        findings: [],
        results: [
            { probe_id: 'token_arithmetic', ok: true, data: { input: 10, output: 5, total: 99 } },
            { probe_id: 'ttft_histogram', ok: false, error: '上游没返回首字时间' },
        ],
        errors: [],
    });

    const parsed = parseAuditReport(raw);
    assert.ok(parsed);
    assert.equal(parsed.results.length, 2);
    // probe_id（不是 probe）—— 与 findings 的元素不同名。
    assert.equal(parsed.results[0].probe_id, 'token_arithmetic');
    assert.equal(parsed.results[0].ok, true);
    // data 的每个键都要能读出来：用户查的就是「你到底测出了什么数」。
    assert.deepEqual(parsed.results[0].data, { input: 10, output: 5, total: 99 });
    assert.equal(parsed.results[1].ok, false);
    assert.equal(parsed.results[1].data, undefined);
    assert.equal(parsed.results[1].error, '上游没返回首字时间');
});

test('字段缺失的报告不抛异常（老版本数据）', () => {
    const parsed = parseAuditReport('{"verdict":"low"}');
    assert.ok(parsed);
    assert.equal(parsed.verdict, 'low');
    assert.equal(parsed.findings, undefined);
    assert.equal(parsed.plain, undefined);
});

test('not_applicable 提示可读，旧报告的 finding 没有 status 也不受影响', () => {
    // 新增提示位必须沿旧逻辑：没有 status 的报告仍旧按“可判”渲染。
    const legacy = parseAuditReport(
        JSON.stringify({ verdict: 'low', findings: [{ probe: 'token_delta', score: 0, title: '旧提示' }] })
    );
    assert.ok(legacy);
    assert.equal(legacy.findings[0].status, undefined);

    const withStatus = parseAuditReport(
        JSON.stringify({
            verdict: 'unknown',
            findings: [
                {
                    probe: 'token_delta',
                    severity: 'low',
                    score: 0,
                    title: '输入用量差分未标定，不参与判定',
                    status: 'not_applicable',
                },
            ],
        })
    );
    assert.ok(withStatus);
    assert.equal(withStatus.findings[0].status, 'not_applicable');
    // 提示正文不能丢：前端靠 title/recommendation 展示“为什么这行是灰的”。
    assert.match(withStatus.findings[0].title, /未标定/);
});

// ── 退役探针（FE2）：旧报告读取时过滤，历史结论不重算 ────────────────────────

const RETIRED = [
    'identity', 'system_prompt', 'glitch', 'signature',
    'context_canary', 'echo_rewrite', 'tokenizer_id', 'tokenizer_baseline',
];

test('旧报告里的八个退役探针在读取时被剔除，未知/旧 ID 保留', () => {
    const raw = JSON.stringify({
        requested_model: 'gpt-6-astra',
        score: 42,
        verdict: 'high',
        findings: [
            ...RETIRED.map((probe) => ({ probe, severity: 'high', score: 10, title: `${probe} 的旧结论` })),
            { probe: 'token_arithmetic', severity: 'high', score: 30, title: 'token 对不上' },
        ],
        results: [
            ...RETIRED.map((probe_id) => ({ probe_id, ok: true, data: { stale: true } })),
            { probe_id: 'ttft_histogram', ok: false, error: '上游没返回首字时间' },
        ],
        errors: [
            ...RETIRED.map((probe) => ({ probe, error: '旧的失败' })),
            { probe: 'liveness', error: '真的失败了' },
        ],
        highlights: [
            { kind: 'tokenizer', text: '分词器要点' },
            { kind: 'system_prompt', text: '系统提示要点' },
            { kind: 'signature', text: '签名要点' },
            { kind: 'fingerprint', text: '指纹要点' },
        ],
        plain: { level: 'high', headline: '看着像换过模型', caveat: '这不能证明模型是假的' },
        disclaimer: '检查结果提供参考，不等同模型真实性证明。',
        family: 'openai',
    });

    const parsed = parseAuditReport(raw);
    assert.ok(parsed);
    assert.deepEqual(parsed.findings.map((f) => f.probe), ['token_arithmetic'], '退役项的结论不再展示');
    assert.deepEqual(parsed.results.map((r) => r.probe_id), ['ttft_histogram'], '退役项的原始观测不再展示');
    assert.deepEqual(parsed.errors.map((e) => e.probe), ['liveness'], '退役项的报错也不刷屏');
    assert.deepEqual(parsed.highlights.map((h) => h.kind), ['fingerprint'], '退役 kind 隐藏，指纹要点保留');
    // 历史结论不重算：分数、档位、人话、免责声明全部原样。
    assert.equal(parsed.score, 42);
    assert.equal(parsed.verdict, 'high');
    assert.equal(parsed.plain.headline, '看着像换过模型');
    assert.equal(parsed.disclaimer, '检查结果提供参考，不等同模型真实性证明。');
    assert.equal(parsed.family, 'openai');
});

test('dropRetiredProbes 只动四个数组，不改入参也不改结论', () => {
    const report = {
        score: 7,
        verdict: 'medium',
        findings: [{ probe: 'glitch', score: 3, title: '旧的' }, { probe: 'token_delta', score: 4, title: '还活着' }],
        results: [{ probe_id: 'tokenizer_id', ok: true }],
        errors: [{ probe: 'signature', error: 'x' }],
        highlights: [{ kind: 'system_prompt', text: '退役' }, { kind: 'provenance', text: '保留' }],
    };
    const clean = dropRetiredProbes(report);
    assert.deepEqual(clean.findings.map((f) => f.probe), ['token_delta']);
    assert.deepEqual(clean.results, []);
    assert.deepEqual(clean.errors, []);
    assert.deepEqual(clean.highlights.map((h) => h.kind), ['provenance']);
    assert.equal(clean.score, 7);
    assert.equal(clean.verdict, 'medium');
    // 入参一个不动：同一份历史数据要能反复读。
    assert.equal(report.findings.length, 2);
    assert.equal(report.results.length, 1);
    assert.equal(report.errors.length, 1);
    assert.equal(report.highlights.length, 2);
});

test('字段缺失仍为 undefined；字段存在但不是数组则归一为空数组', () => {
    // 旧契约：没有这个键就不能凭空造一个空数组。
    const missing = parseAuditReport('{"verdict":"low"}');
    assert.equal(missing.findings, undefined);
    assert.equal(missing.results, undefined);
    assert.equal(missing.errors, undefined);
    assert.equal(missing.highlights, undefined);

    // 脏历史数据（写成字符串/对象/数字）：归一为空数组，否则渲染端 .map 直接炸。
    const dirty = parseAuditReport(
        JSON.stringify({ verdict: 'low', findings: 'not-an-array', results: { probe_id: 'liveness' }, errors: 42, highlights: 'tokenizer' })
    );
    assert.ok(dirty);
    assert.equal(dirty.verdict, 'low');
    assert.deepEqual(dirty.findings, []);
    assert.deepEqual(dirty.results, []);
    assert.deepEqual(dirty.errors, []);
    assert.deepEqual(dirty.highlights, []);
});

test('数组里的 null / 非对象元素被跳过，其余条目照旧', () => {
    const parsed = parseAuditReport(
        JSON.stringify({
            verdict: 'low',
            findings: [null, 'x', 7, { probe: 'liveness', score: 0, title: 'ok' }],
            results: [{ probe_id: 'liveness' }, null],
        })
    );
    assert.ok(parsed);
    assert.deepEqual(parsed.findings.map((f) => f.probe), ['liveness']);
    assert.deepEqual(parsed.results.map((r) => r.probe_id), ['liveness']);
    // 没有 highlights 这个键 → 仍是 undefined，不凭空造空数组。
    assert.equal(parsed.highlights, undefined);
});
