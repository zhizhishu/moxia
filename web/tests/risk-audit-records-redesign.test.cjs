'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const dir = 'src/components/modules/risk-audit/';
const { recordMethod, recordCallState, recordHitInfo, recordCostLabel, recordVerdictKind } = load(dir + 'record-view.ts');

test('命中来源与引擎一致，输出拦截不是缓存或上游调用', () => {
    const reply = { method: 'reply_local', verdict: 'block', called: false, rules_hit: ' output_a,output_b ' };
    assert.equal(recordMethod(reply), 'reply_local');
    assert.equal(recordCallState(reply), 'notCalled');
    assert.equal(recordHitInfo(reply), 'output_a · output_b');
    assert.equal(recordHitInfo({ method: 'openai', categories: 'hate, sexual', rules_hit: 'openai:hate' }), 'hate · sexual');
    assert.equal(recordHitInfo({ method: 'openai', rules_hit: 'local-id, openai:violence' }), 'violence');
    assert.equal(recordHitInfo({ method: 'decisions', rules_hit: ' , ' }), null);
    assert.equal(recordVerdictKind({ verdict: 'warn' }), 'warn');
});

test('单次费用区分免费、缓存、小额、缺价与政策事件', () => {
    const decision = { method: 'decisions', called: true, verdict: 'pass' };
    const label = (extra) => recordCostLabel({ ...decision, ...extra }, 'zh-Hans');
    for (const method of ['local', 'reply_local']) assert.equal(label({ method }), '免费');
    assert.equal(label({ method: 'openai' }), '未提供费用');
    assert.equal(label({ method: 'openai', usage_state: 'reported', cost: 0 }), '$0');
    assert.equal(label({ method: 'openai', usage_state: 'partial', cost: 0.25 }), '部分 $0.2500');
    assert.equal(label({ method: 'openai', called: false, dispatch_count: 0, cache_hit: true }), '缓存 · $0');
    assert.equal(label({ method: 'openai', called: false, dispatch_count: 0 }), '—');
    assert.equal(label({ called: false }), '缓存 · $0');
    assert.equal(label({ cost: 0.000001 }), '<$0.0001');
    assert.equal(label({ cost: 0.0001 }), '$0.0001');
    assert.equal(label({ cost: 0, cost_state: 'platform_unpriced' }), '缺单价');
    assert.equal(label({ policy_event: 'admin_release' }), '');
    assert.equal(recordCostLabel({ method: 'reply_local' }, 'zh-Hant'), '免費');
    assert.equal(recordCostLabel({ method: 'local' }, 'en'), 'Free');
});

function recordsView(mobile = false) {
    let selected = null;
    const records = load(dir + 'risk-records.tsx', {
        react: { ...require('react'), useState: () => [selected, (value) => { selected = value; }] },
        '@/hooks/useIsMobile': { useIsMobile: () => mobile },
        '@/components/modules/user/components/ui-bits': { Pill: 'Pill', btn: 'btn' },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        './risk-fields': { Card: 'Card', formatRecordTime: (iso) => iso, formatScore: String },
        './audit-review': { AuditReview: 'AuditReview' },
        './audit-review-rules': { ReviewRules: 'ReviewRules', ThresholdTrial: 'ThresholdTrial' },
        '../../ui/bottom-sheet': { BottomSheet: 'BottomSheet' },
        './record-detail-sheet': { RecordDetailSheet: 'RecordDetailSheet' },
    });
    return {
        groupAuditRecords: records.groupAuditRecords,
        renderRiskRecords(state) {
            const view = records.renderRiskRecords(state);
            return view.type(view.props);
        },
    };
}
const { renderRiskRecords, groupAuditRecords } = recordsView();

function nodes(tree) {
    if (Array.isArray(tree)) return tree.flatMap(nodes);
    if (tree == null || typeof tree === 'boolean') return [];
    return typeof tree === 'object' ? [tree, ...nodes(tree.props.children), ...nodes(tree.props.actions), ...nodes(tree.props.footer)] : [tree];
}

test('普通放行不造额外面板和原文占位；两类筛选各自回传', () => {
    const record = { id: 7, api_key_id: 29, audit_model: 'example-model', duration_ms: 182, called: true, verdict: 'pass', cost: 0.0004 };
    const state = {
        t: (key) => key, locale: 'zh-Hans', recordsQuery: {}, records: [record], retention: {}, expandedRecords: new Set(),
        recordKeyLabel: () => '#29', recordOwnerLabel: () => '', recordVerdictTone: () => 'ok', recordVerdictLabel: () => '放行',
    };
    const [card] = nodes(renderRiskRecords(state)).filter((n) => n.type === 'li');
    const contents = nodes(card);
    assert.deepEqual(contents.filter((n) => n.type === 'button').map((n) => n.props.children), []);
    assert.equal(contents.some((n) => n.type === 'RecordDetailSheet' || n.type === 'AuditReview'), false);
    for (const value of ['example-model', '182ms', '$0.0004', 'Key #29']) assert.ok(contents.includes(value));
    assert.doesNotMatch(contents.filter((n) => typeof n === 'string').join(''), /\u2014|records\.noSample|records\.colRules/);
    const calls = [];
    const tree = nodes(renderRiskRecords({
        ...state, setRecordMethodFilter: (v) => calls.push(v), setRecordVerdictFilter: (v) => calls.push(v),
    }));
    tree.find((n) => n.type === 'button' && n.props.children === '边生成边拦截').props.onClick();
    const toggle = tree.find((n) => n.type === 'Switch');
    toggle.props.onCheckedChange(true);
    toggle.props.onCheckedChange(false);
    assert.deepEqual(calls, ['reply_local', 'abnormal', '']);
});
test('桌面和手机只标记记录编号，不挂载复核工作台，保留原文、日志与解禁入口', () => {
    for (const mobile of [false, true]) {
        const { renderRiskRecords: render } = recordsView(mobile);
        const calls = [];
        const rule = { id: 'r1', threshold: 0.7 };
        const state = {
            t: (key) => key, locale: 'zh-Hans', recordsQuery: {}, retention: {}, expandedRecords: new Set(),
            records: [
                { id: 8, verdict: 'block', rules_hit: 'r1', relay_log_id: 72, sample_text: 'raw', policy_block_id: 'p1' },
                { id: 9, verdict: 'pass' },
            ],
            draft: { rules: [] }, config: { rules: [rule] }, setSetting: { isPending: false }, setEditing: (v) => calls.push(v),
            recordKeyLabel: () => '', recordOwnerLabel: () => '', recordVerdictTone: () => 'ok', recordVerdictLabel: (r) => r.verdict,
            recordPolicyEventLabel: () => '', setDetailLogID: (id) => calls.push(id), handleReleasePolicyBlock: (id) => calls.push(id),
            toggleRecord: (id) => calls.push(id),
        };
        const tree = () => nodes(render(state));
        const entries = tree().filter(n => n.props?.['data-audit-record-id']);
        assert.ok(entries.some(n => n.props['data-audit-record-id'] === 8));
        assert.ok(entries.some(n => n.props['data-audit-record-id'] === 9));
        assert.ok(!tree().some(n => ['ReviewRules','ThresholdTrial','AuditReview'].includes(n.type)));
        assert.deepEqual(calls, []);
        const button = (label) => tree().find((n) => n.type === 'button' && n.props.children === label);
        button('records.openLog').props.onClick();
        button('查看原文').props.onClick();
        button('records.release').props.onClick();
        assert.deepEqual(calls, [72, 8, 'p1']);
    }
});

test('an audit reason can be read in full without a captured sample', () => {
    const { renderRiskRecords: render } = recordsView();
    const reason = 'model_timeout: unexpected\n<example>';
    const state = {t:key=>key,locale:'zh-Hans',recordsQuery:{},retention:{},expandedRecords:new Set([18]),
        records:[{id:18,verdict:'block',reason}],recordKeyLabel:()=>'',recordOwnerLabel:()=>'',
        recordVerdictTone:()=>'',recordVerdictLabel:()=> 'block',recordPolicyEventLabel:()=>''};
    const all=nodes(render(state));
    assert.ok(all.some(n=>n.type?.name==='RawReason' && n.props.reason===reason));
    assert.ok(!all.some(n=>n.type?.name==='SampleViewer'));
});

test('按真实请求折叠，拦截优先，未关联的旧记录不合并', () => {
    const rows = [{ id: 8, relay_log_id: 9, verdict: 'observe' }, { id: 7 }, { id: 6, relay_log_id: 9, verdict: 'block' }, { id: 5, relay_log_id: 0 }];
    assert.equal(recordVerdictKind(rows[0]), 'observe');
    const folded = groupAuditRecords(rows, new Set());
    assert.deepEqual(folded.map((r) => [r.record.id, r.count]), [[6, 2], [7, 1], [5, 1]]);
    const shown = groupAuditRecords(rows, new Set([folded[0].key]));
    assert.deepEqual(shown.map((r) => r.record.id), [6, 8, 7, 5]);
});
