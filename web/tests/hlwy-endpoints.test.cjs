'use strict';

// Run from web/: node --test tests/hlwy-endpoints.test.cjs

const test = require('node:test');
const assert = require('node:assert');
const { load } = require('./load-typescript.cjs');

/**
 * hlwy 的请求面。
 *
 * 这一层是「客户端能对服务端做什么」的唯一出口，所以断言都落在**实际发出的
 * 路径、方法和请求体**上：入队体里多一个 probes 或 log_id，多探针与日志回填
 * 的语义就会混进对照任务里；少一个 kind，后端就分不清这是哪种任务。
 */

function endpoint() {
    const calls = [];
    const invalidated = [];
    const apiClient = {
        get: async (path, params) => {
            calls.push({ method: 'GET', path, params });
            return { ok: true };
        },
        post: async (path, body) => {
            calls.push({ method: 'POST', path, body });
            return { ok: true };
        },
    };
    const queryClient = {
        invalidateQueries: (arg) => invalidated.push(arg),
    };
    const errors = [];
    const api = load('src/api/endpoints/model-audit.ts', {
        '@tanstack/react-query': {
            useQuery: (options) => options,
            useMutation: (options) => options,
            useQueryClient: () => queryClient,
        },
        '../client': { apiClient },
        '@/lib/logger': { logger: { error: (...args) => errors.push(args), warn: () => {}, info: () => {} } },
    });
    return { api, calls, invalidated, errors };
}

/* ------------------------------------------------------------------ *
 * 计划：零请求地读「这一单要花多少」
 * ------------------------------------------------------------------ */

test('plan query carries kind, channel, model, samples and the frozen baseline', async () => {
    const { api, calls } = endpoint();
    const options = api.useHlwyPlan({
        channelId: 7,
        model: 'gpt-test',
        samples: 200,
        baselineId: 'hlwy:base@aaa111',
    });
    assert.equal(options.enabled, true);
    assert.deepEqual(options.queryKey, [
        'model-audit',
        'hlwy-plan',
        7,
        'gpt-test',
        200,
        'hlwy:base@aaa111',
    ]);

    await options.queryFn();
    assert.equal(calls.length, 1);
    assert.equal(calls[0].method, 'GET');
    assert.equal(calls[0].path, '/api/v1/model-audit/plan');
    assert.deepEqual(calls[0].params, {
        kind: 'hlwy_compare',
        channel_id: 7,
        model: 'gpt-test',
        samples: 200,
        baseline_id: 'hlwy:base@aaa111',
    });
});

test('plan query stays disabled until there is a target and a baseline', () => {
    const { api } = endpoint();
    assert.equal(api.useHlwyPlan({ channelId: 0, model: 'gpt-test', samples: 100, baselineId: 'x' }).enabled, false);
    assert.equal(api.useHlwyPlan({ channelId: 7, model: '  ', samples: 100, baselineId: 'x' }).enabled, false);
    assert.equal(api.useHlwyPlan({ channelId: 7, model: 'gpt-test', samples: 100, baselineId: '' }).enabled, false);
    // 显式关掉（例如切回探针模式）时不发请求。
    assert.equal(
        api.useHlwyPlan({ channelId: 7, model: 'gpt-test', samples: 100, baselineId: 'x', enabled: false }).enabled,
        false
    );
});

test('baseline catalog is readable and can be switched off', async () => {
    const { api, calls } = endpoint();
    const on = api.useHlwyBaselines();
    assert.equal(on.enabled, true);
    await on.queryFn();
    assert.equal(calls[0].path, '/api/v1/model-audit/hlwy-baselines');
    assert.equal(api.useHlwyBaselines(false).enabled, false);
});

/* ------------------------------------------------------------------ *
 * 提交
 * ------------------------------------------------------------------ */

test('enqueue payload is exactly what the contract allows', async () => {
    const { api, calls, invalidated } = endpoint();
    const options = api.useEnqueueHlwyCompare();
    const payload = {
        channel_id: 7,
        models: ['gpt-test'],
        kind: 'hlwy_compare',
        hlwy: { samples: 100, baseline_id: 'hlwy:base@aaa111', protocol_id: 'hlwy-number355-v1' },
    };
    await options.mutationFn(payload);

    assert.equal(calls[0].method, 'POST');
    assert.equal(calls[0].path, '/api/v1/model-audit/enqueue');
    assert.deepEqual(calls[0].body, payload);

    const body = calls[0].body;
    assert.equal('probes' in body, false, 'multi-probe settings do not belong to a comparison');
    assert.equal('log_id' in body, false, 'a comparison is not a log refill');
    assert.equal('timeout_seconds' in body, false, 'timeout comes from the plan, not the client');
    assert.deepEqual(Object.keys(body.hlwy).sort(), ['baseline_id', 'protocol_id', 'samples']);
    assert.equal(body.models.length, 1, 'one channel + one model per run');

    options.onSuccess();
    assert.deepEqual(invalidated, [{ queryKey: ['model-audit', 'jobs'] }]);
});

test('import, save-from-result and recompare hit their own paths', async () => {
    const { api, calls, invalidated } = endpoint();

    const imported = api.useImportHlwyBaseline();
    await imported.mutationFn({ name: 'x', rawData: [1], distribution: [], stats: {} });
    const saved = api.useSaveHlwyBaselineFromResult();
    await saved.mutationFn({ result_id: 11, label: '我的基准' });
    await api.useRecompareHlwy().mutationFn({ result_id: 11, baseline_id: 'hlwy:other@bbb222' });

    assert.deepEqual(
        calls.map((call) => [call.method, call.path]),
        [
            ['POST', '/api/v1/model-audit/hlwy-baselines/import'],
            ['POST', '/api/v1/model-audit/hlwy-baselines/from-result'],
            ['POST', '/api/v1/model-audit/hlwy-compare'],
        ]
    );
    assert.deepEqual(calls[1].body, { result_id: 11, label: '我的基准' });
    assert.deepEqual(calls[2].body, { result_id: 11, baseline_id: 'hlwy:other@bbb222' });

    // 导入与存基准改变了服务端事实，要刷基准目录。
    assert.deepEqual(invalidated, [], 'nothing is invalidated merely by firing the request');
    imported.onSuccess();
    saved.onSuccess();
    assert.deepEqual(invalidated, [
        { queryKey: ['model-audit', 'hlwy-baselines'] },
        { queryKey: ['model-audit', 'hlwy-baselines'] },
    ]);
});

test('recompare never invalidates anything', () => {
    const { api, invalidated } = endpoint();
    const options = api.useRecompareHlwy();
    // 换基准重算只在浏览器里把同一批数字重算一遍：没有服务端事实改变，
    // 一旦 invalidate 就会变成「重算触发重新拉取/重跑」。
    assert.equal(options.onSuccess, undefined);
    assert.deepEqual(invalidated, []);
});

/* ------------------------------------------------------------------ *
 * 轮询：跑完就停，但取消要等最后那一刀落地
 * ------------------------------------------------------------------ */

test('job polling stops on done and keeps going while a canceled run still has work', () => {
    const { api } = endpoint();
    const options = api.useAuditJobDetail(5);
    const interval = (data) => options.refetchInterval({ state: { data } });

    assert.equal(interval(undefined), 3_000, 'nothing loaded yet: keep polling');
    assert.equal(interval({ job: { status: 'running' }, results: [] }), 3_000);
    assert.equal(interval({ job: { status: 'done' }, results: [{ status: 'running' }] }), false, 'done is done');
    // 取消只挡住**新的**采样：已经发出去的那一次还在跑，停下轮询就会把它
    // 钉死在「检测中」。
    assert.equal(interval({ job: { status: 'canceled' }, results: [{ status: 'running' }] }), 3_000);
    assert.equal(interval({ job: { status: 'canceled' }, results: [{ status: 'done' }] }), false);
    assert.equal(interval({ job: { status: 'canceled' }, results: [] }), false);
});

test('pause/resume mutate existing job only, not enqueue', async () => {
    const { api, calls } = endpoint();
    await api.usePauseHlwyJob().mutationFn(17);
    await api.useResumeHlwyJob().mutationFn(17);
    assert.deepEqual(calls, ['pause','resume'].map(action => ({
        method: 'POST', path: '/api/v1/model-audit/hlwy-' + action, body: {job_id:17},
    })));
});

test('model name, mapped version, ambiguity and unavailable catalog', () => {
    const { matchHlwyBaseline: match } = load('src/components/modules/model-audit/hlwy-match.ts', {});
    const base = 'deepseek-v4.1-flash';
    const all = ['-1017','','-1214'].map(s => ({ id: s || 'series', canonical_stem: base + s,
        builtin:true, source_kind:'builtin_hlwy', declared_model:'deepseek-flash' }));
    assert.equal(match('vendor/'+base+'-1214',undefined,all).baseline.id,'-1214');
    assert.equal(match('alias',base+'-1214',all).reason,'upstream_exact');
    assert.equal(match(base+'-1017',base+'-1214',all).baseline,null);
    assert.equal(match('deepseek-flash',undefined,all).baseline.id,'series');
    assert.equal(match('unrelated',undefined,all).matchKind,'fallback');
    assert.equal(match('alias',undefined,all.map(b => ({...b,unavailable:true}))).matchKind,'none');
});

const hlwy = load('src/components/modules/model-audit/hlwy.ts');
const {reportFixture, comparisonFixture, countsFixture, rawNumbers} = require('./hlwy-harness.cjs');
/* ------------------------------------------------------------------ *
 * 「开始」按钮的资格：没有计划就没有价格承诺
 * ------------------------------------------------------------------ */

function startState(over = {}) {
    return hlwy.hlwyStartState({
        hasTarget: true,
        baselineId: 'hlwy:base@aaa111',
        flagEnabled: true,
        plan: {
            enabled: true,
            max_calls: 200,
            protocol_id: 'hlwy-number355-v1',
            sample_timeout_seconds: 60,
            timeout_seconds: 1800,
        },
        planError: '',
        planLoading: false,
        pending: false,
        ...over,
    });
}

test('start is enabled only when every condition holds', () => {
    assert.deepEqual(startState(), { disabled: false, reason: '' });
});

test('a failed plan disables start and says why, in order', () => {
    assert.match(startState({ planError: 'boom', plan: null }).reason, /^计划没读出来：boom/);
    assert.equal(startState({ planError: 'boom', plan: null }).disabled, true);
    // 还在读（且没有旧计划）时说「正在读」，不是「读不到」。
    assert.match(startState({ plan: null, planLoading: true }).reason, /正在读取/);
    // 读完了但是没有计划：不给提交。
    const none = startState({ plan: null, planLoading: false });
    assert.equal(none.disabled, true);
    assert.match(none.reason, /计划没读出来/);
    // 计划在、但服务端关了这个能力。
    assert.match(startState({ plan: { enabled: false, max_calls: 200 } }).reason, /没有启用/);
    assert.match(startState({ plan: { enabled: true, max_calls: 0 } }).reason, /调用额度/);
});

test('a selected baseline that turned unusable blocks start with a reason', () => {
    const blocked = startState({ baselineUnavailable: true });
    assert.equal(blocked.disabled, true);
    assert.match(blocked.reason, /选中的基准现在不能用/);
    // 其它条件都满足时，未选到不可用件的状况照旧可提交。
    assert.equal(startState({ baselineUnavailable: false }).disabled, false);
});

test('a rerun whose channel disappeared is blocked with a reason, not swapped quietly', () => {
    // 渠道被删掉/停用以后，选择器会退到别的渠道上：按钮必须拦住，并说清是哪一条。
    const blocked = startState({ channelMissing: '上一轮用的渠道（#9）已经不在渠道列表里了，请重新选一个渠道再提交' });
    assert.equal(blocked.disabled, true);
    assert.match(blocked.reason, /上一轮用的渠道（#9）已经不在渠道列表里了/);
    // 这条比笼统的「先选渠道和模型」具体，所以排在它前面说。
    assert.equal(blocked.reason, '上一轮用的渠道（#9）已经不在渠道列表里了，请重新选一个渠道再提交');
    // 渠道还在的时候不受影响。
    assert.equal(startState({ channelMissing: '' }).disabled, false);
});

test('missing baseline and closed flag are both explicit reasons', () => {
    assert.match(startState({ baselineId: '' }).reason, /先选一份基准/);
    const off = startState({ flagEnabled: false });
    assert.equal(off.disabled, true);
    assert.match(off.reason, /设置里关闭/);
});

/* ------------------------------------------------------------------ *
 * 「存成我的基准」的资格
 * ------------------------------------------------------------------ */

const doneOpts = { resultId: 11, resultStatus: 'done' };

test('a complete, fully accounted capture may be saved as a baseline', () => {
    const view = hlwy.readHlwyComparison(reportFixture());
    assert.deepEqual(hlwy.hlwySaveEligibility(view, doneOpts), { eligible: true, reason: '' });
});

test('saving never asks for complete condition metadata', () => {
    // 采样条件很多时候就是「不知道」：不知道也要能存，存下来的仍是「不知道」，
    // 不能为了让 completeness 好看就编一个 temperature=0。
    const view = hlwy.readHlwyComparison(
        reportFixture({
            baseline_comparison: comparisonFixture({
                conditions: {
                    protocol: 'hlwy-number355-v1',
                    temperature_state: 'unknown',
                    top_p_state: 'unknown',
                    completeness: 'partial',
                    unknown_fields: ['temperature', 'top_p'],
                },
            }),
        })
    );
    assert.deepEqual(hlwy.hlwySaveEligibility(view, doneOpts), { eligible: true, reason: '' });
    // 条件里的「未知」原样留着，不被补成默认值。
    assert.equal(view.conditions.temperature_state, 'unknown');
    const rows = hlwy.hlwyConditionRows(view.conditions);
    assert.equal(rows.find((row) => row.label === 'temperature').value, '未知');
});

test('save eligibility refuses every half-finished case', () => {
    const view = (over) => hlwy.readHlwyComparison(reportFixture({ baseline_comparison: comparisonFixture(over) }));

    assert.match(hlwy.hlwySaveEligibility(null, doneOpts).reason, /没有可保存/);
    assert.match(hlwy.hlwySaveEligibility(view({}), { resultStatus: 'done' }).reason, /检测记录/);
    assert.match(hlwy.hlwySaveEligibility(view({}), { resultId: 11, resultStatus: 'failed' }).reason, /正常跑完/);
    assert.match(hlwy.hlwySaveEligibility(view({ execution: 'canceled' }), doneOpts).reason, /没有完整跑完/);
    assert.match(
        hlwy.hlwySaveEligibility(view({ counts: countsFixture({ unresolved: 3 }) }), doneOpts).reason,
        /3 个采样槽位没确认/
    );
    assert.match(
        hlwy.hlwySaveEligibility(view({ counts: countsFixture({ started_slots: 90 }) }), doneOpts).reason,
        /没有全部走完/
    );
    assert.match(
        hlwy.hlwySaveEligibility(view({ counts: countsFixture({ valid: 40 }) }), doneOpts).reason,
        /少于 100 个/
    );
    assert.match(hlwy.hlwySaveEligibility(view({ raw_numbers: undefined }), doneOpts).reason, /没有原始数字/);
    assert.match(
        hlwy.hlwySaveEligibility(view({ raw_numbers: rawNumbers(90) }), doneOpts).reason,
        /对不上/
    );
});

/* ------------------------------------------------------------------ *
 * 导出
 * ------------------------------------------------------------------ */

test('full export is a whitelist: channel plumbing never leaves the browser', () => {
    // 报告每一层都可能被塞进渠道信息。这里在三个层级都埋一遍，导出的文本里
    // 一个都不许出现——「先 spread 再删键」漏一个就泄一次渠道地址。
    const report = reportFixture({
        endpoint: 'https://secret-upstream.example/v1/chat',
        url: 'https://secret-upstream.example/v1/chat',
        headers: { authorization: 'Bearer sk-secret' },
        note: '内部备注：走的是人肉代充',
        api_key: 'sk-secret',
    });
    report.baseline_comparison.conditions.endpoint = 'https://secret-upstream.example';
    report.baseline_comparison.note = '内部备注';
    report.baseline_comparison.baseline_snapshots[0].endpoint = 'https://secret-upstream.example';
    report.baseline_comparison.matches[0].note = '内部备注';

    const payload = hlwy.hlwyExportFull(report);
    const dumped = JSON.stringify(payload);
    for (const leak of ['secret-upstream', 'sk-secret', '内部备注', 'authorization']) {
        assert.equal(dumped.includes(leak), false, `export must not contain ${leak}`);
    }

    // 该在的还在：计数、原始数字、分布、快照、匹配。
    assert.equal(payload.kind, 'hlwy_compare');
    assert.deepEqual(payload.results, [], 'empty skeleton arrays are kept');
    assert.equal(payload.baseline_comparison.counts.valid, 100);
    assert.equal(payload.baseline_comparison.raw_numbers.length, 100);
    assert.equal(payload.baseline_comparison.distribution.length, 355);
    assert.equal(payload.baseline_comparison.baseline_snapshots.length, 1);
    assert.equal(payload.baseline_comparison.matches[0].baseline_id, 'hlwy:base@aaa111');

    // 快照按完整 Baseline 导出：离线重算要用的数字都在，来源只留 kind。
    const snap = payload.baseline_comparison.baseline_snapshots[0];
    assert.deepEqual(snap.source, { kind: 'builtin_hlwy' }, 'only the source kind travels, not import prose');
    assert.equal(snap.raw_numbers.length, 200);
    assert.equal(snap.counts.length, 355);
    assert.equal(snap.schema_version, 1);
    assert.equal(Object.hasOwn(snap, 'source_kind'), false, 'the abbreviated flat copy must not reappear');
    assert.equal(Object.hasOwn(snap, 'valid_count'), false);
    assert.equal(payload.score, 0);
    assert.equal(payload.verdict, 'unknown');
});

test('full export refuses a report without a comparison block', () => {
    assert.equal(hlwy.hlwyExportFull({ verdict: 'none', results: [] }), null);
    assert.equal(hlwy.hlwyExportFull(null), null);
});

test('legacy export keeps the 8 fields and the original statistics semantics', () => {
    const view = hlwy.readHlwyComparison(reportFixture());
    const legacy = hlwy.hlwyExportLegacy(view, { model: 'gpt-test', timestamp: '2026-01-02T03:04:05Z' });
    assert.deepEqual(Object.keys(legacy).sort(), [
        'apiType',
        'distribution',
        'iterations',
        'model',
        'name',
        'rawData',
        'stats',
        'timestamp',
    ]);
    assert.equal(legacy.iterations, legacy.rawData.length, 'iterations is the raw sample count');
    assert.equal(legacy.rawData.length, 100);
    assert.equal(legacy.distribution.length, 355);
    const sum = legacy.distribution.reduce((a, b) => a + b, 0);
    assert.ok(Math.abs(sum - 1) < 1e-9, 'distribution is recomputed from raw numbers');
    // stats.mode 是数字本身，不是出现次数；次数在 modeCount。
    assert.equal(legacy.stats.mode, 43);
    assert.equal(legacy.stats.modeCount, 2);
    assert.equal(legacy.stats.median, 43, 'integer median from the report, not re-interpolated');
    assert.deepEqual(legacy.rawData, view.rawNumbers, 'raw numbers are passed through untouched');
});

test('legacy export refuses when there are no raw numbers', () => {
    const view = hlwy.readHlwyComparison(
        reportFixture({ baseline_comparison: comparisonFixture({ raw_numbers: undefined }) })
    );
    assert.equal(hlwy.hlwyExportLegacy(view, { model: 'gpt-test' }), null);
    assert.equal(hlwy.hlwyExportLegacy(null, {}), null);
});
