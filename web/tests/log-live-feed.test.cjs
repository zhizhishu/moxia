// Run from web/: node --test tests/log-live-feed.test.cjs
// (also picked up by `npm test` -> node --test tests/*.test.cjs)
//
// PR3「实时」页：合并/分区/过期与终态行的真模块测试。
// 断言跑的是线上同一份实现（request-state-feed.ts / live-finished-row.tsx），
// 不是正则猜源码；React 只替换 jsx-runtime 与 UI 原子，逻辑一行不替。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const FEED = 'src/api/endpoints/log/hooks/request-state-feed.ts';
const feed = load(FEED);

const running = (overrides = {}) => ({
    id: 1,
    status: 'running',
    started_at: '2026-03-04T05:06:07.000Z',
    model: 'claude-sonnet-4-5',
    endpoint: 'chat_completions',
    round: 1,
    sending: true,
    ...overrides,
});

const finished = (overrides = {}) => running({
    id: 2,
    status: 'success',
    finished_at: '2026-03-04T05:06:10.000Z',
    expires_at: '2026-03-04T05:06:55.000Z',
    sending: false,
    ...overrides,
});

test('merge: 终态不会被迟到的 running 帧改回去，终态之间也不改写结论', () => {
    const done = finished({ status: 'failed', error: 'upstream 500' });
    const lateRunning = running({ id: done.id, round: 3 });
    assert.deepEqual(feed.mergeRequestState(done, lateRunning).status, 'failed', '终态不能回退成 running');

    const otherTerminal = finished({ id: done.id, status: 'canceled' });
    assert.equal(feed.mergeRequestState(done, otherTerminal).status, 'failed', '先到的终态就是结论');

    const runningNow = running();
    const becameDone = finished({ id: runningNow.id, status: 'failed' });
    assert.equal(feed.mergeRequestState(runningNow, becameDone).status, 'failed', 'running → 终态必须接受');
});

test('merge: 同一轮进度只增不减，迟到的旧帧不能把 token 数拉回去', () => {
    const newer = running({ output_tokens: 120, output_token_source: 'estimated', first_output_ms: 900 });
    const late = running({ output_tokens: 40, output_token_source: 'estimated' });
    const merged = feed.mergeRequestState(newer, late);
    assert.equal(merged.output_tokens, 120, 'token 单调：不能被旧帧覆盖');
    assert.equal(merged.output_token_source, 'estimated');
    assert.equal(merged.first_output_ms, 900, '首字一旦有值就保留');

    // 来源优先：上游实报压过虚高估算（哪怕数值更小），晚到的估算也不能盖回去。
    const authoritative = running({ output_tokens: 80, output_token_source: 'upstream_partial' });
    const estimateAhead = running({ output_tokens: 90, output_token_source: 'estimated' });
    const preferUpstream = feed.mergeRequestState(estimateAhead, authoritative);
    assert.deepEqual(
        [preferUpstream.output_tokens, preferUpstream.output_token_source],
        [80, 'upstream_partial'],
        '权威值压过虚高估算（允许向下修正）'
    );
    const ignoreLateEstimate = feed.mergeRequestState(authoritative, estimateAhead);
    assert.deepEqual(
        [ignoreLateEstimate.output_tokens, ignoreLateEstimate.output_token_source],
        [80, 'upstream_partial'],
        '晚到的估算不能盖掉权威值'
    );
});

test('merge: 更大的轮次优先（新一轮的 token 从头计）', () => {
    const firstRound = running({ round: 1, output_tokens: 500, output_token_source: 'estimated' });
    const secondRound = running({ round: 2, output_tokens: 3, output_token_source: 'estimated' });
    assert.equal(feed.mergeRequestState(firstRound, secondRound).round, 2);
    assert.equal(feed.mergeRequestState(secondRound, firstRound).round, 2);
});

test('prune: 终态按服务端 expires_at 过期，running 不按本地时长淘汰', () => {
    const now = Date.parse('2026-03-04T05:06:50.000Z');
    const alive = finished();
    assert.deepEqual(feed.pruneRequestStates([alive], now).map((s) => s.id), [2], '保留期内可见');
    assert.deepEqual(
        feed.pruneRequestStates([alive], Date.parse('2026-03-04T05:06:55.001Z')),
        [],
        '服务端说过期就过期（恰到期也不留）'
    );

    // 没给 expires_at 时按 finished_at + 45s 兜底（后端默认保留期）。
    const legacy = finished({ expires_at: undefined });
    assert.equal(feed.pruneRequestStates([legacy], Date.parse('2026-03-04T05:06:50.000Z')).length, 1);
    assert.equal(feed.pruneRequestStates([legacy], Date.parse('2026-03-04T05:06:56.000Z')).length, 0);

    // 长跑请求（开始于 1 小时前）仍在途：本地不许因为「超过 10 分钟」把它删掉。
    const longRunner = running({ started_at: '2026-03-04T04:06:07.000Z' });
    assert.equal(feed.pruneRequestStates([longRunner], now).length, 1, 'running 不受终态 TTL 影响');
    // 引用的数组没变化时原样返回（避免每 5s 触发一次无意义的重渲染）。
    const untouched = [alive];
    assert.equal(feed.pruneRequestStates(untouched, now), untouched);
});

test('partition: 在途按开始时间升序、刚结束按完成时间倒序，终态状态齐全', () => {
    const older = running({ id: 1, started_at: '2026-03-04T05:00:00.000Z' });
    const newer = running({ id: 2, started_at: '2026-03-04T05:05:00.000Z' });
    const doneOld = finished({ id: 3, status: 'failed', finished_at: '2026-03-04T05:06:00.000Z' });
    const doneNew = finished({ id: 4, status: 'blocked', finished_at: '2026-03-04T05:06:30.000Z' });
    const groups = feed.partitionLiveStates([newer, doneOld, older, doneNew]);
    assert.deepEqual(groups.active.map((s) => s.id), [1, 2]);
    assert.deepEqual(groups.finished.map((s) => s.id), [4, 3]);
    for (const status of ['success', 'failed', 'blocked', 'canceled']) {
        assert.equal(feed.isFinishedState(finished({ status })), true, `${status} 是终态`);
    }
    assert.equal(feed.isFinishedState(running()), false);
});

test('liveOutputView: 未知 / 估算 / 上游实报三态，首字未到不冒充 0', () => {
    assert.deepEqual(feed.liveOutputView(running()), { tokens: null, source: 'unavailable', firstOutputMs: null });
    assert.deepEqual(
        feed.liveOutputView(running({ output_tokens: 42, output_token_source: 'estimated', first_output_ms: 850 })),
        { tokens: 42, source: 'estimated', firstOutputMs: 850 }
    );
    assert.deepEqual(
        feed.liveOutputView(running({ output_tokens: 7, output_token_source: 'upstream_partial' })),
        { tokens: 7, source: 'upstream_partial', firstOutputMs: null }
    );
    // 未知来源即使带了 0 也不能显示成「已知 0 输出」。
    assert.equal(feed.liveOutputView(running({ output_tokens: 0 })).tokens, null);
});

test('finishedStatusKey: 结论文案一一对应，未知状态不刷成失败', () => {
    assert.equal(feed.finishedStatusKey('success'), 'statusSuccess');
    assert.equal(feed.finishedStatusKey('failed'), 'statusFailed');
    assert.equal(feed.finishedStatusKey('blocked'), 'statusBlocked');
    assert.equal(feed.finishedStatusKey('canceled'), 'statusCanceled');
    assert.equal(feed.finishedStatusKey('something-new'), 'statusUnknown');
});

// ---------------------------------------------------------------------------
// 终态行组件：结论 / 错误码 / 救援轮数 / token 来源都按角色投影，且没有任何控制按钮。
// ---------------------------------------------------------------------------
const jsx = (type, props) => ({ type, props: props ?? {} });
const jsxRuntime = { jsx, jsxs: jsx, jsxDEV: jsx, Fragment: 'Fragment' };

function childElements(node) {
    const children = node?.props?.children;
    if (children === undefined || children === null || typeof children === 'boolean') return [];
    return (Array.isArray(children) ? children.flat(Infinity) : [children])
        .filter((child) => child !== null && child !== undefined && typeof child !== 'boolean');
}
function findAll(node, predicate) {
    const hits = [];
    const visit = (current) => {
        if (Array.isArray(current)) { current.forEach(visit); return; }
        if (!current || typeof current !== 'object') return;
        if (predicate(current)) hits.push(current);
        childElements(current).forEach(visit);
    };
    visit(node);
    return hits;
}
function collectText(node) {
    const out = [];
    const visit = (current) => {
        if (typeof current === 'string' || typeof current === 'number') { out.push(String(current)); return; }
        if (Array.isArray(current)) { current.forEach(visit); return; }
        if (current && typeof current === 'object') childElements(current).forEach(visit);
    };
    visit(node);
    return out;
}
const translator = (namespace) => (key, values) => (values === undefined
    ? `${namespace}.${key}`
    : `${namespace}.${key}(${Object.entries(values).map(([name, value]) => `${name}=${value}`).join(',')})`);

function renderFinishedRow(state, isAdmin) {
    const mod = load('src/components/modules/log/live-finished-row.tsx', {
        'react/jsx-runtime': jsxRuntime,
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/components/ui/badge': { Badge: 'Badge' },
        'next-intl': { useTranslations: () => translator('log.live') },
    });
    return mod.renderLiveFinishedRow(state, { isAdmin, t: translator('log.live') });
}

test('finished row: 管理员看到结论 + 错误码 + 救援轮数，普通用户只看结论', () => {
    const state = finished({
        status: 'failed',
        error: 'upstream 503 overloaded',
        rescue_rounds: 2,
        output_tokens: 30,
        output_token_source: 'upstream_partial',
        first_output_ms: 1200,
        target_channel: 'claude-max',
    });
    const adminRow = renderFinishedRow(state, true);
    const adminText = collectText(adminRow).join('|');
    for (const expected of ['log.live.statusFailed', 'log.live.rescueRounds(count=2)', 'upstream 503 overloaded', 'claude-max']) {
        assert.ok(adminText.includes(expected), `管理员终态行缺少 ${expected}：${adminText}`);
    }
    assert.equal(findAll(adminRow, (node) => node.type === 'Button').length, 0, '终态行不许有取消/转救援按钮');

    const userRow = renderFinishedRow(state, false);
    const userText = collectText(userRow).join('|');
    assert.ok(userText.includes('log.live.statusFailed'), '普通用户仍能看到结论');
    for (const forbidden of ['upstream 503 overloaded', 'claude-max', 'log.live.rescueRounds']) {
        assert.ok(!userText.includes(forbidden), `普通用户终态行泄漏了 ${forbidden}：${userText}`);
    }
    assert.equal(findAll(userRow, (node) => node.type === 'Button').length, 0, '普通用户终态行同样没有控制按钮');
});

test('finished row: token 三态与首字占位符用已有键，且不会把未知显示成 0', () => {
    const estimated = renderFinishedRow(finished({ output_tokens: 12, output_token_source: 'estimated' }), true);
    assert.ok(collectText(estimated).join('|').includes('log.live.outputTokensEstimated(tokens=12)'), '估算必须标「估算」');
    // 已经结束的请求不再承诺「还在等首字」：没拿到值就按交付语义分开说（C14）。
    assert.ok(collectText(estimated).join('|').includes('log.live.firstOutputUnrecorded'), '成功但无首字数据 = 未采集，不是「等待首字」');

    const unknown = renderFinishedRow(finished(), true);
    const unknownText = collectText(unknown).join('|');
    assert.ok(unknownText.includes('log.live.outputTokensUnknown'), '未知来源不显示数字');
    assert.ok(!/\b0 tokens\b/.test(unknownText), '未知不能冒充已知 0');
    assert.ok(!unknownText.includes('log.live.firstOutputPending'), '终态行里不允许再出现「等待首字」');
});

// C14：首字文案的三态纯函数（终态不承诺“还会来”）。
test('firstOutputView: 运行中才可能「等待首字」，终态按交付语义分开说', () => {
    assert.deepEqual(feed.firstOutputView(running()), { kind: 'pending' });
    assert.deepEqual(feed.firstOutputView(running({ first_output_ms: 850 })), { kind: 'value', ms: 850 });
    assert.deepEqual(feed.firstOutputView(finished({ status: 'failed' })), { kind: 'not_delivered' });
    assert.deepEqual(feed.firstOutputView(finished({ status: 'blocked' })), { kind: 'not_delivered' });
    assert.deepEqual(feed.firstOutputView(finished({ status: 'canceled' })), { kind: 'not_delivered' });
    // 非流式成功不经过流内观测点：只能说「未采集」，不能说没交付。
    assert.deepEqual(feed.firstOutputView(finished({ status: 'success' })), { kind: 'unrecorded' });
    assert.deepEqual(feed.firstOutputView(finished({ status: 'success', first_output_ms: 1200 })), { kind: 'value', ms: 1200 });
});

// C07：状态/码取决于服务端按角色投影；同一请求的持久 ID 不因角色而变。
test('finished row: 网关限流两角色同码，上游失败按角色展示，持久 request id 一致', () => {
    const common = {
        id: 2, request_id: '1234567890', status: 'failed',
        started_at: '2026-03-04T05:06:07.000Z', finished_at: '2026-03-04T05:06:10.000Z',
        model: 'claude-sonnet-4-5', endpoint: 'chat_completions',
    };
    const rawCode = 'moxia_upstream_unavailable';
    const diagnostic = `Upstream request failed (status 502, code ${rawCode}).`;
    function checkRow(state, isAdmin, expectedCode) {
        const row = renderFinishedRow(state, isAdmin);
        const errors = findAll(row, node => node.props['data-live-public-error']);
        const ids = findAll(row, node => node.props['data-live-request-id']);
        // 同一字段内用 textContent 语义：JSX 中的 # 与动态 ID 是相邻文本，不是两列。
        assert.deepEqual(errors.map(node => collectText(node).join('')), [expectedCode]);
        assert.deepEqual(ids.map(node => collectText(node).join('')), ['#1234567890']);
        return row;
    }
    // 网关自己的 429 没有上游值覆盖，两个角色收到相同的状态/码。
    const limited = { ...common, error_status: 429, error_code: 'channel_rate_limited' };
    for (const isAdmin of [false, true]) checkRow(limited, isAdmin, '429 · channel_rate_limited');

    // 这两份夹具模拟同一上游 502 的 RedactRequestState 输出，不是角色共享的 DTO。
    const publicState = { ...common, error_status: 503, error_code: 'service_unavailable' };
    const adminState = { ...common, error_status: 502, error_code: rawCode, error: diagnostic, target_channel: 'private-channel' };
    const adminRow = checkRow(adminState, true, `502 · ${rawCode}`);
    assert.ok(collectText(adminRow).join('').includes(diagnostic), '管理员诊断保留真实错误');

    // 正常公开投影没有 error/target_channel；第二份单测输入仅检验组件自身也挡住额外诊断字段。
    for (const state of [publicState, { ...publicState, error: diagnostic, target_channel: 'private-channel' }]) {
        const userRow = checkRow(state, false, '503 · service_unavailable');
        const privateDetail = /502|moxia_upstream_unavailable|private-channel/;
        assert.doesNotMatch(collectText(userRow).join(''), privateDetail);
        assert.equal(findAll(userRow, node => privateDetail.test(node.props.title ?? '')).length, 0);
    }
});

// B08/C03：普通用户的实时 DTO 没有 round/sending，合并也不能因此把进度判成“回退”。
test('merge: 普通用户帧缺 round/sending 时仍按同轮做进度单向合并', () => {
    const curatedA = { id: 9, status: 'running', started_at: '2026-03-04T05:06:07.000Z', model: 'm', endpoint: 'chat', output_tokens: 120, output_token_source: 'estimated' };
    const curatedB = { id: 9, status: 'running', started_at: '2026-03-04T05:06:07.000Z', model: 'm', endpoint: 'chat', output_tokens: 40, output_token_source: 'estimated' };
    const merged = feed.mergeRequestState(curatedA, curatedB);
    assert.equal(merged.output_tokens, 120, '迟到的旧帧不能把 token 拉回去');
    // 终态仍然压过 running（与是否下发 round 无关）。
    const done = { ...curatedA, status: 'failed', finished_at: '2026-03-04T05:06:09.000Z' };
    assert.equal(feed.mergeRequestState(curatedB, done).status, 'failed');
});
