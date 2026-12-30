'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { setImmediate } = require('node:timers/promises');
const { load } = require('./load-typescript.cjs');
const { testIntl } = require('./read-split-source.cjs');
const { createRuntime, findAll, findElement, squash, widgets } = require('./hlwy-harness.cjs');
const v6 = () => load('src/components/modules/model-audit/v6.ts', {});
function pelicanPage(options = {}) {
    const runtime = createRuntime();
    const state = { commands: [], created: [], pinned: [], deleted: [], cleared: 0, toasts: [], refetched: [], uploaded: [] };
    const toast = new Proxy({}, { get: (_, kind) => (...a) => state.toasts.push([kind, ...a]) });
    const items = options.items ?? [];
    const { PelicanTest } = load('src/components/modules/model-audit/PelicanTest.tsx', {
        react: runtime.react,
        'next-intl': testIntl,
        './use-creative-clock': { useCreativeClock: () => 0, useCreativeForeground: () => true },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/switch': widgets('Switch'),
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogDescription DialogHeader DialogTitle'),
        '@/components/ui/searchable-select': widgets('SearchableSelect'),
        '@/components/common/Toast': { toast },
        '@/lib/utils': { cn: (...p) => p.filter(Boolean).join(' ') },
        '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (ch) => ch.selected_models ?? [] },
        './MultiPicker': widgets('MultiPicker'),
        '@/api/endpoints/model-audit': {
            useCreativeControl: () => ({ isPending: false, mutateAsync: async cmd => {
                state.commands.push(cmd); if(options.rejectCommand) throw new Error('409');
                return {changed:1,settling_running:1};
            }}),
            useCreativeProgress: (round) => {
                const data = !round ? undefined : options.legacy ? items : {round_id:round,mode:'open',revision:1,
                    server_now:'2026-01-01T00:00:00Z',auto_retry_invalid:false,allowed_actions:['pause','resume','cancel','retry-failed'],counts:{},items};
                return {data, dataUpdatedAt:0,isError:options.itemsError===true,
                    refetch:async()=>{state.refetched.push('progress'); return {data:options.recheck ?? data,isError:false};}};
            },
            useCreativeRounds: () => ({
                data: options.rounds ?? [],
                isError: options.roundsError === true,
                refetch: () => { state.refetched.push('rounds'); },
            }),
            useCreativeRound: () => ({
                data: items,
                isLoading: false,
                isError: options.itemsError === true,
                refetch: () => { state.refetched.push('round'); },
            }),
            useAuditBudget: () => ({ data: options.budget ?? { used: 0, limit: 200, remaining: 200 } }),
            useCreateCreativeRound: () => ({ isPending: false, mutate: (vars, cb) => { state.created.push(vars); cb?.onSuccess?.({ round_id: 'r1', ids: [1] }); } }),
            usePinCreative: () => ({ isPending: false, mutate: (vars) => state.pinned.push(vars) }),
            useDeleteCreative: () => ({ isPending: false, mutate: (id, cb) => { state.deleted.push(id); cb.onSuccess({ deleted: 1 }); } }),
            useClearUnpinnedCreatives: () => ({ isPending: false, mutate: () => { state.cleared += 1; } }),
            uploadCreativePNG: async (id, blob, generation) => { state.uploaded.push({ id, generation, size: blob?.size ?? 0 }); return { stored: true }; },
            fetchCreativePNG: async () => new Blob(['png']),
        },
        './creative-png': { rasterizeCreative: async () => new Blob(['png'], { type: 'image/png' }) },
    });
    const channels = options.channels ?? [
        { id: 3, name: 'mistral', enabled: true, type: 0, selected_models: ['deepseek-v4.1-flash', 'zai-glm-5-3'] },
        { id: 4, name: 'emb', enabled: true, type: 5, selected_models: ['text-embedding'] },
        { id: 5, name: 'decisions', enabled: true, type: 8, selected_models: ['decision'] },
        { id: 6, name: 'moderation', enabled: true, type: 9, selected_models: ['moderation'] },
    ];
    return { state, render: () => runtime.render(PelicanTest, { channels }), runEffects: () => runtime.runEffects() };
}

const creative = (over) => ({
    id: 1, round_id: 'r1', channel_id: 3, channel_name: 'mistral', model: 'deepseek-v4.1-flash', kind: 'pelican',
    prompt: 'Generate an SVG of a pelican riding a bicycle', format: 'svg', content: '<svg></svg>', raw: '```svg\n<svg></svg>\n```',
    status: 'done', error: '', duration_ms: 18000, input_tokens: 20, output_tokens: 1900, pinned: false,
    png_size: 0,
    created_at: new Date().toISOString(), ...over,
});

test('pelican: picks only chat models, reserves one card each (not an actual upstream-request count), and sends the parsed targets', () => {
    const p = pelicanPage();
    let tree = p.render();
    const picker = findElement(tree, (n) => n.type === 'MultiPicker');
    assert.deepEqual(picker.props.options.map((o) => o.value), ['3::deepseek-v4.1-flash', '3::zai-glm-5-3'], 'embedding channels are not offered');
    const start = () => findElement(p.render(), (n) => n.type === 'Button' && squash(n).startsWith('一起出图'));
    assert.equal(start().props.disabled, true, 'nothing picked, nothing to send');
    picker.props.onChange(['3::deepseek-v4.1-flash', '3::zai-glm-5-3']);
    tree = p.render();
    assert.match(squash(start()), /一起出图 · 2 张卡/);
    start().props.onClick();
    assert.deepEqual(p.state.created, [{
        kind: 'pelican',
        reasoning_effort: 'high',
        prompt: undefined,
        targets: [{ channel_id: 3, model: 'deepseek-v4.1-flash' }, { channel_id: 3, model: 'zai-glm-5-3' }],
    }]);
});

test('pelican: selected effort reaches the create request', () => {
    const p = pelicanPage();
    findElement(p.render(), n => n.type === 'MultiPicker').props.onChange(['3::deepseek-v4.1-flash']);
    for (const [label, value] of [['极高', 'xhigh'], ['关闭', 'off']]) {
        findElement(p.render(), n => n.type === 'button' && squash(n) === label).props.onClick();
        findElement(p.render(), n => n.type === 'Button' && squash(n).startsWith('一起出图')).props.onClick();
        assert.equal(p.state.created.at(-1).reasoning_effort, value);
    }
});

test('pelican: distinguish requested effort, clamping and reported usage', () => {
    const { creativeMeta } = v6();
    const text = over => creativeMeta(creative(over));
    const base = '18 秒 · 1,920 token';
    assert.equal(text({ reasoning_tokens: null }), base);
    assert.equal(text({ reasoning_effort: 'high', reasoning_tokens: 0 }), `${base} · 高思考 · 思考 0`);
    assert.equal(text({ reasoning_effort: 'high', reasoning_tokens: 822 }), `${base} · 高思考 · 思考 822`);
    assert.equal(text({ reasoning_effort: 'off', effective_reasoning_effort: 'low' }), `${base} · 关思考→低思考`);
    assert.equal(text({ reasoning_effort: 'high', effective_reasoning_effort: 'budget:16384' }), `${base} · 高思考（预算 16,384 token）`);
    assert.equal(text({ reasoning_effort: 'high', effective_reasoning_effort: 'unsupported' }), `${base} · 高思考（模型不支持）`);
});

test('pelican: a round that does not fit today budget is not sent', () => {
    const p = pelicanPage({ budget: { used: 199, limit: 200, remaining: 1 } });
    const tree = p.render();
    findElement(tree, (n) => n.type === 'MultiPicker').props.onChange(['3::deepseek-v4.1-flash', '3::zai-glm-5-3']);
    const body = squash(p.render());
    assert.match(body, /今天的检测额度只剩 1 次，不够这一轮的 2 张卡/);
    assert.equal(findElement(p.render(), (n) => n.type === 'Button' && squash(n).startsWith('一起出图')).props.disabled, true);
});

test('pelican: cards render in a sandboxed frame, failures show why, and deletes ask first', () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 3, active: 0, pinned: 0 }],
        items: [
            creative({}),
            creative({ id: 2, model: 'gemini', status: 'invalid', format: '', content: '', raw: 'I cannot draw.' }),
            creative({ id: 3, model: 'slow', status: 'timeout', format: '', content: '', raw: '', error: '超时（600 秒没出完）' }),
        ],
    });
    let tree = p.render();
    const frames = findAll(tree, (n) => n.type === 'iframe');
    assert.equal(frames.length, 1, 'only the good one is drawn');
    assert.equal(frames[0].props.sandbox, 'allow-scripts');
    assert.match(frames[0].props.srcDoc, /Content-Security-Policy/);
    const body = squash(tree);
    assert.match(body, /未取得合法 SVG\/HTML/);
    assert.match(body, /看原文/);
    const statusLines = findAll(tree, n => n.type === 'p' && squash(n).startsWith('超时'));
    assert.deepEqual(statusLines.map(n => squash(n)), ['超时（600 秒没出完）']);
    assert.doesNotMatch(body, /未报告实际请求总数/);
    assert.doesNotMatch(body, /。\s*·/u);
    assert.match(body, /出图模型今日剩余 200 \/ 200 次/u);
    assert.match(body, /每张卡预留 1 份共享额度.*补试增加/u);
    assert.match(body, /保留 7 天.*收藏的保留/u);
    assert.doesNotMatch(body, /一起出图 · 0 张卡/u);
    assert.match(body, /18 秒 · 1,920 token/);

    findElement(tree, (n) => n.type === 'button' && squash(n).endsWith('收藏')).props.onClick();
    assert.deepEqual(p.state.pinned, [{ id: 1, pinned: true }]);

    findAll(tree, (n) => n.type === 'button' && n.props['aria-label'] === '删掉这张')[0].props.onClick();
    assert.deepEqual(p.state.deleted, [], 'the first click only asks');
    tree = p.render();
    findElement(tree, (n) => n.type === 'Button' && squash(n) === '删除').props.onClick();
    assert.deepEqual(p.state.deleted, [1]);

    findElement(tree, (n) => n.type === 'Button' && squash(n) === '清空未收藏').props.onClick();
    tree = p.render();
    assert.match(squash(tree), /收藏、暂停、退避和在途记录保留/);
    assert.equal(p.state.cleared, 0);
    findElement(tree, (n) => n.type === 'Button' && squash(n) === '确认').props.onClick();
    assert.equal(p.state.cleared, 1);
});

test('pelican: timeout without a backend detail keeps its status; paid retry is an opt-in switch', () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', created_at: '2026-01-01', total: 1, active: 0, pinned: 0 }],
        items: [creative({ status: 'timeout', format: '', content: '', raw: '', error: '' })],
    });
    const tree = p.render();
    assert.match(squash(tree), /超时/);
    assert.doesNotMatch(squash(tree), /费用以实际回报为准/);
    const retry = () => findElement(p.render(), n => n.type === 'Switch' && n.props['aria-label'].includes('自动补画'));
    assert.equal(retry().props.checked, false);
    retry().props.onCheckedChange(true);
    assert.equal(retry().props.checked, true);
    findElement(p.render(), n => n.type === 'MultiPicker').props.onChange(['3::deepseek-v4.1-flash']);
    findElement(p.render(), n => n.type === 'Button' && squash(n).startsWith('一起出图')).props.onClick();
    assert.equal(p.state.created.at(-1).auto_retry_invalid, true);
    assert.equal(retry().props.checked, false, 'the next round must opt in again');
});

test('pelican: deleting the last item in the selected older round returns to the latest', () => {
    const rounds = ['r2', 'r1'].map(round_id => ({ round_id, created_at: new Date().toISOString(), total: 1, active: 0, pinned: 0 }));
    const p = pelicanPage({ rounds, items: [creative({ round_id: 'r1' })] });
    const history = () => findElement(p.render(), n => n.type === 'SearchableSelect' && n.props.placeholder === '历史轮次');
    history().props.onValueChange('r1');
    assert.equal(history().props.value, 'r1');
    findElement(p.render(), n => n.type === 'button' && n.props['aria-label'] === '删掉这张').props.onClick();
    findElement(p.render(), n => n.type === 'Button' && squash(n) === '删除').props.onClick();
    assert.equal(history().props.value, 'r2');
});

test('pelican: a failed read says so and offers a retry instead of pretending the images were deleted', () => {
    const rounds = [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 2, active: 0, pinned: 0 }];

    const roundFailed = pelicanPage({ rounds, itemsError: true });
    let tree = roundFailed.render();
    let body = squash(tree);
    assert.match(body, /读取失败/);
    assert.equal(/都删掉了/.test(body), false, 'a read failure must not claim the images were deleted');
    findElement(tree, (n) => n.type === 'Button' && squash(n) === '重新读取').props.onClick();
    assert.deepEqual(roundFailed.state.refetched, ['rounds','progress']);

    const roundsFailed = pelicanPage({ roundsError: true });
    tree = roundsFailed.render();
    body = squash(tree);
    assert.match(body, /读取失败/);
    assert.equal(/还没有出过图/.test(body), false, 'a failed round list is not an empty history');
    findElement(tree, (n) => n.type === 'Button' && squash(n) === '重新读取').props.onClick();
    assert.deepEqual(roundsFailed.state.refetched, ['rounds']);
});

test('pelican: a failure card shows the backend reason and still offers the raw reply', () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 2, active: 0, pinned: 0 }],
        items: [
            creative({ id: 1, status: 'invalid', format: '', content: '', raw: '', error: '回复是空的' }),
            creative({ id: 2, status: 'invalid', format: '', content: '', raw: '<svg viewBox="0 0 500', error: '没返回合法的 SVG/HTML' }),
        ],
    });
    const body = squash(p.render());
    assert.match(body, /回复是空的/, 'the real reason from the server is visible');
    assert.match(body, /没返回合法的 SVG\/HTML/);
    const rawLinks = findAll(p.render(), (n) => n.type === 'button' && squash(n) === '看原文 ›');
    assert.equal(rawLinks.length, 1, 'only the item that has a raw reply offers it');
});

/* ------------------------------------------------------------------ SVG / HTML 自动存 PNG */

test('creative svg intrinsic size: width/height first, viewBox fallback, junk ignored', () => {
    const { creativeSVGIntrinsicSize } = v6();
    assert.deepEqual(
        creativeSVGIntrinsicSize('<svg xmlns="http://www.w3.org/2000/svg" width="500" height="450"><circle/></svg>'),
        { width: 500, height: 450 },
    );
    assert.deepEqual(creativeSVGIntrinsicSize('<svg viewBox="0 0 500 450"></svg>'), { width: 500, height: 450 });
    assert.deepEqual(creativeSVGIntrinsicSize("<svg viewBox='0 0 16 9'></svg>"), { width: 16, height: 9 });
    // px 后缀认，百分比不认。
    assert.deepEqual(creativeSVGIntrinsicSize('<svg width="100px" height="50px"></svg>'), { width: 100, height: 50 });
    assert.equal(creativeSVGIntrinsicSize('<svg width="100%" height="50%"></svg>'), null);
    // data-width 这类前缀属性不能误当成 width。
    assert.equal(creativeSVGIntrinsicSize('<svg data-width="900"></svg>'), null);
    // 只有一边时按 1:1 补另一边；什么都没有才返回 null。
    assert.deepEqual(creativeSVGIntrinsicSize('<svg width="300"></svg>'), { width: 300, height: 300 });
    assert.equal(creativeSVGIntrinsicSize('<svg><circle/></svg>'), null);
    assert.equal(creativeSVGIntrinsicSize('not an svg at all'), null);
});

test('creative png raster size: long edge clamped to [512, 2048], default when unknown', () => {
    const { creativePNGRasterSize } = v6();
    assert.deepEqual(creativePNGRasterSize({ width: 500, height: 450 }), { width: 512, height: 461 });
    assert.deepEqual(creativePNGRasterSize({ width: 100, height: 50 }), { width: 512, height: 256 });
    assert.deepEqual(creativePNGRasterSize({ width: 4000, height: 2000 }), { width: 2048, height: 1024 });
    assert.deepEqual(creativePNGRasterSize(null), { width: 1024, height: 768 });
});

test('creative png candidate: capture finished SVG and HTML only when PNG is missing', () => {
    const { creativePNGCandidate, creativeHasPNG, creativePNGFileName } = v6();
    assert.equal(creativeHasPNG({ png_size: 0 }), false);
    assert.equal(creativeHasPNG({ png_size: 4321 }), true);
    assert.equal(creativeHasPNG({}), false, 'missing png_size counts as none (old payload)');
    const base = { status: 'done', format: 'svg', content: '<svg/>', png_size: 0 };
    assert.equal(creativePNGCandidate(base), true);
    assert.equal(creativePNGCandidate({ ...base, status: 'running' }), false);
    assert.equal(creativePNGCandidate({ ...base, format: 'html', content: '<html></html>' }), true);
    assert.equal(creativePNGCandidate({ ...base, content: '' }), false);
    assert.equal(creativePNGCandidate({ ...base, png_size: 4096 }), false, 'already stored: never upload twice');
    assert.equal(creativePNGFileName({ id: 42 }), 'creative-42.png');
});

test('pelican: finished SVG and HTML upload once, stored PNGs are skipped', async () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 3, active: 0, pinned: 0 }],
        items: [
            creative({ id: 7 }),
            creative({ id: 8, png_size: 99 }),
            creative({ id: 9, format: 'html', content: '<!doctype html><html></html>' }),
        ],
    });
    p.render();
    p.runEffects();
    await setImmediate();
    await setImmediate();
    assert.deepEqual(p.state.uploaded, [{ id: 7, generation: 1, size: 3 }, { id: 9, generation: 1, size: 3 }]);
});

test('pelican: a stored png offers a download and HTML opens live', () => {
    const p = pelicanPage({
        rounds: [{ round_id: 'r1', kind: 'pelican', prompt: 'x', created_at: new Date().toISOString(), total: 3, active: 0, pinned: 0 }],
        items: [
            creative({ id: 1, png_size: 4096 }),
            creative({ id: 2 }),
            creative({ id: 3, format: 'html', content: '<!doctype html><html><body><p>hi</p></body></html>' }),
        ],
    });
    const tree = p.render();
    const downloads = findAll(tree, (n) => n.type === 'button' && n.props['aria-label'] === '下载 PNG');
    assert.equal(downloads.length, 1, 'only the item with a stored png offers the download');
    assert.equal(p.state.uploaded.length, 0, 'a plain render never uploads anything');

    // 放大有 PNG 的那张：放大框里有「下载 PNG」。
    findAll(tree, (n) => n.type === 'button' && n.props['aria-label'] === '放大看')[0].props.onClick();
    assert.match(squash(p.render()), /下载 PNG/);
    // 放大 HTML 那张：直接看实时画面。
    const tree2 = p.render();
    findAll(tree2, (n) => n.type === 'button' && n.props['aria-label'] === '放大看')[2].props.onClick();
    const zoom = findAll(p.render(), (n) => n.type === 'iframe').at(-1);
    assert.match(zoom.props.srcDoc, /<p>hi<\/p>/);
    assert.equal(zoom.props.sandbox, 'allow-scripts');
});


test('a newer generation never inherits a previous raw reply or artwork', () => {
    const {mergeRound,artifactKey,terminalStamp} = load('src/components/modules/model-audit/creative-control-model.ts',{});
    const a = creative({generation:1});
    const b = {...a,generation:2};
    delete b.content; delete b.raw;
    const v = {items:[b]};
    assert.notEqual(artifactKey(a),artifactKey(b));
    assert.notEqual(terminalStamp(v),terminalStamp({items:[a]}));
    assert.deepEqual([mergeRound(v,[a])[0].content,mergeRound(v,[a])[0].raw],['','']);
    assert.equal(mergeRound(v,[{...a,generation:2}])[0].content,a.content);
    assert.equal(mergeRound(v,[{...a,generation:2,round_id:'other'}])[0].content,'');
});
test('capabilities fail closed; bulk redraw excludes completed and canceled cards', () => {
    const m = load('src/components/modules/model-audit/creative-control-model.ts',{});
    const v = {mode:'open',revision:1,allowed_actions:['retry-failed'],items:['invalid','failed','timeout','done','canceled'].map(status=>({status}))};
    assert.ok(m.controlReady(v));
    assert.ok(!m.controlReady(v.items));
    assert.ok(!m.controlReady({...v,items:[{status:'future'}]}));
    assert.ok(m.mayRound(v,'retry-failed',3));
    assert.ok(!m.mayRound(v,'retry-failed',2));
    assert.ok(!m.mayRound({...v,allowed_actions:[]},'retry-failed',100));
    for (const status of ['pending','paused','running','retry_wait'])
        assert.ok(!m.mayRound({...v,items:[...v.items,{status}]},'retry-failed',100));
    assert.equal(m.secondsToRetry('2026-12-01T01:00:10Z',Date.parse('2026-12-01T01:00:01.100Z')),9);
    assert.equal(m.secondsToRetry('bad',0),null);
});
test('six control paths and payloads; a lost receipt is reconciled only by reads', async () => {
    let opts;
    const calls=[], refresh=[];
    const {useCreativeControl}=load('src/api/endpoints/model-audit/hooks/creative-control.ts',{
        '@tanstack/react-query':{useQueryClient:()=>({invalidateQueries:q=>refresh.push(q)}),useMutation:o=>(opts=o)},
        '../client':{apiClient:{post:(url,body)=>{calls.push({url,body});throw new Error('lost receipt');}}},
    });
    useCreativeControl();
    assert.equal(opts.retry,false); assert.equal(opts.networkMode,'always');
    for (const [id,action] of [[1,'cancel'],[1,'retry'],[undefined,'cancel'],[undefined,'pause'],[undefined,'resume'],[undefined,'retry-failed']]){
        const c=id ? {round:'r/1',action,id,generation:3} : {round:'r/1',action,revision:7};
        await assert.rejects(opts.mutationFn(c));
        await opts.onSettled(undefined,new Error(),c);
        const last=calls.at(-1);
        assert.ok(last.url.endsWith((id?'items/1':'rounds/r%2F1')+'/'+action));
        assert.deepEqual(last.body,id?{generation:3}:{expected_revision:7});
    }
    assert.equal(calls.length,6); assert.equal(refresh.length,18);
});

test('paid redraw checks the snapshot again; mismatch or 409 never issues a second POST', async () => {
    const round = {round_id:'r1',created_at:'2026-01-01',total:2,active:0,pinned:0};
    const items=[creative({status:'failed',content:'',id:1}),creative({status:'done',id:2})];
    for(const changed of [true,false]) {
        const q=pelicanPage({rounds:[round],items,rejectCommand:!changed,recheck:changed?{
            round_id:'r1',mode:'open',revision:2,allowed_actions:['retry-failed'],items:[...items,creative({id:3,status:'invalid'})]
        }:undefined});
        findElement(q.render(),n=>n.type==='Button' && squash(n)==='只重画失败（1）').props.onClick();
        assert.equal(q.state.commands.length,0);
        const confirm=findElement(q.render(),n=>n.type==='Button' && squash(n)==='确认');
        confirm.props.onClick(); confirm.props.onClick();
        await setImmediate();
        assert.equal(q.state.commands.length,changed?0:1);
        assert.equal(q.state.refetched.filter(s=>s==='progress').length,1);
        assert.equal(q.state.created.length,0);
    }
});
test('idle, legacy and unknown status cards never get a fabricated control permission', () => {
    const rounds=[{round_id:'r1',created_at:'2026-01-01',total:1,active:0,pinned:0}];
    for(const options of [{legacy:true,status:'failed'},{legacy:false,status:'new_status'}]) {
        const q=pelicanPage({rounds,legacy:options.legacy,items:[creative({status:options.status})]});
        const tree=q.render();
        assert.equal(findElement(tree,n=>n.type==='Button' && /重画这张|重新画这张|停止整轮/.test(squash(n))),undefined);
        assert.equal(findElement(tree,n=>n.type==='button' && n.props['aria-label']==='删掉这张'),undefined);
    }
});
