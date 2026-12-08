const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const { load } = require('./load-typescript.cjs');

const { routePromptRows, planRouteRows, matchesPromptSearch, sortChannelsStable } = load('src/components/modules/prompt/prompt-rows.ts');

const target = (request_model, channel_id, upstream_model, prompt = '', mode, promptEnabled) => ({
    request_model, channel_id, upstream_model, priority: 1, weight: 1, enabled: true,
    system_prompt_override: prompt, prompt_override_mode: mode, prompt_override_enabled: promptEnabled,
});

test('模型映射提示词一条规则一行，计数按规则算', () => {
    const plans = [
        {
            id: 1, slug: 'vip', display_name: 'VIP',
            route_targets: [
                target('gpt-4o', 11, 'gpt-4o', '只用中文', 'before', true),
                target('gpt-4o', 12, 'gpt-4o-2024', '只用中文', 'before', true),
                target('gpt-4o', 13, 'gpt-4o', '只用中文', 'before', true),
                target('claude', 11, 'claude-sonnet', ''),
                target('gemini', 15, 'gemini-pro', '补一句', 'after', false),
            ],
        },
        {
            id: 2, slug: 'svip', display_name: 'SVIP',
            route_targets: [
                target('gpt-4o', 11, 'gpt-4o', '简短', 'replace_system'),
                target('deepseek', 14, 'deepseek-chat', '  '),
            ],
        },
    ];
    const rows = routePromptRows(plans);
    assert.equal(rows.length, 3, '3 个目标同一规则 + gemini 1 条 + 另一方案 1 条 = 3 行');
    assert.deepEqual(rows.map((r) => [r.plan.id, r.requestModel, r.targetCount, r.upstreamModels, r.mode, r.enabled]), [
        [1, 'gpt-4o', 3, ['gpt-4o', 'gpt-4o-2024'], 'before', true],
        // 关着的也列出来（标「已关闭」），文字保留
        [1, 'gemini', 1, ['gemini-pro'], 'after', false],
        // 旧的 replace_system、没有开关字段：有文字算「开 + 前面」（后端同样按它处理）
        [2, 'gpt-4o', 1, ['gpt-4o'], 'before', true],
    ]);
});

test('没有 route_targets 或都没写提示词时为空', () => {
    assert.deepEqual(routePromptRows([{ id: 1, route_targets: [] }, { id: 2 }]), []);
});

test('渠道按 id 升序，与接口返回顺序无关，且不改原数组', () => {
    const a = [{ id: 3 }, { id: 1 }, { id: 2 }];
    const b = [{ id: 2 }, { id: 3 }, { id: 1 }];
    assert.deepEqual(sortChannelsStable(a).map((c) => c.id), [1, 2, 3]);
    assert.deepEqual(sortChannelsStable(b).map((c) => c.id), [1, 2, 3]);
    assert.deepEqual(a.map((c) => c.id), [3, 1, 2]);
});

test('planRouteRows：一个方案的所有路由都列出来（没写提示词的也在，方便在提示词页补）', () => {
    const plan = {
        id: 1, slug: 'vip', route_targets: [
            target('gpt-4o', 11, 'gpt-4o', '只用中文', 'after', true),
            target('GPT-4o', 12, 'gpt-4o-2024', '只用中文', 'after', true),
            target('claude', 11, 'claude-sonnet', ''),
            target('', 11, 'x', ''),
        ],
    };
    const rows = planRouteRows(plan);
    assert.deepEqual(rows.map((r) => [r.requestModel, r.targetCount, r.upstreamModels, r.mode, r.enabled, r.text]), [
        ['gpt-4o', 2, ['gpt-4o', 'gpt-4o-2024'], 'after', true, '只用中文'],
        ['claude', 1, ['claude-sonnet'], 'before', false, ''],
    ]);
});

test('matchesPromptSearch：每个词都要命中某个字段，不分大小写', () => {
    assert.equal(matchesPromptSearch('', 'a'), true);
    assert.equal(matchesPromptSearch('VIP gpt', 'vip', 'gpt-4o'), true);
    assert.equal(matchesPromptSearch('vip claude', 'vip', 'gpt-4o'), false);
    assert.equal(matchesPromptSearch('中文', null, undefined, '只用中文回答'), true);
    assert.equal(matchesPromptSearch('#3', 'Codex', '#3'), true);
});

// ---------------------------------------------------------------------------
// Track 6 B: prompt draft preservation / pending lock / nested-control guards.
// ---------------------------------------------------------------------------

const promptModule = (file) => fs.readFileSync(path.join(__dirname, '..', 'src/components/modules/prompt', file), 'utf8');

const draftValue = (overrides = {}) => ({ text: 'server text', mode: 'before', enabled: true, audience: 'all', ...overrides });

test('草稿按规则 key 存在面板之上：行折叠 / 列表刷新都不会把改动丢掉', () => {
    const state = load('src/components/modules/prompt/prompt-ui-state.ts');
    // B is still reworking this helper's name: resolve by capability, not by spelling.
    const acceptSave = state.acceptPromptSave ?? state.acceptRuleDraftSave ?? state.acceptRuleSave;
    assert.equal(typeof acceptSave, 'function', '草稿接受保存的 helper 必须存在');
    const saved = draftValue();
    let map = {};
    map = state.editPromptDraft(map, '7', saved, (value) => ({ ...value, text: 'typed' }));
    // 同一 key 再改一次：基于草稿而不是重新从服务端快照起步
    map = state.editPromptDraft(map, '7', saved, (value) => ({ ...value, text: `${value.text}!` }));
    assert.equal(map['7'].value.text, 'typed!');
    assert.equal(map['7'].baseline.text, 'server text');
    assert.equal(map['7'].baseline, saved);

    // 保存响应回来时，如果用户又改了（草稿 ≠ 提交内容），必须保留后改的草稿，只把 baseline 推到提交值。
    const submitted = draftValue({ text: 'typed!' });
    map = acceptSave(map, '7', submitted);
    assert.equal(map['7'].value.text, 'typed!');
    assert.equal(map['7'].baseline.text, 'typed!');
    map = state.editPromptDraft(map, '7', map['7'].baseline, (value) => ({ ...value, text: 'typed again' }));
    map = acceptSave(map, '7', submitted);
    assert.equal(map['7'].value.text, 'typed again', 'late save must keep the newer draft');
    assert.equal(map['7'].baseline, submitted, 'baseline still confirms what the server acked');
});

test('规则页把草稿表挂在面板上方，切页签只提示不销草稿', () => {
    const source = promptModule('index.tsx');
    assert.match(source, /const \[drafts, setDrafts\] = useState<PromptRuleDraftMap>\(\{\}\)/);
    assert.match(source, /dirtyRuleDraftKeys\(drafts\)/);
    assert.match(source, /const draft = selectedKey \? drafts\[selectedKey\] \?\? null : null;/);
    assert.match(source, /acceptRuleDraftSave\(/);
    const switchTab = source.slice(source.indexOf('const switchTab'), source.indexOf('const switchTab') + 600);
    assert.match(switchTab, /dirtyCount > 0/);
    assert.match(switchTab, /setTab\(next\)/);
    assert.doesNotMatch(switchTab, /setDrafts\(\{\}\)/, '切页签不能清空草稿');
});

test('规则编辑器：保存中的 textarea 锁住，不会把刚打的字送给旧响应覆盖', () => {
    const source = promptModule('rule-editor.tsx');
    assert.match(source, /<textarea id="prompt-rule-text"[\s\S]{0,600}?disabled=\{saving\}/, '主内容 textarea 在保存中必须禁用');
    assert.match(source, /onChange=\{\(event\) => onChange\(\(current\) => \(\{ \.\.\.current, text: event\.target\.value \}\)\)\}/);
    // 保存按钮自身也不能在 pending 时重复提交。
    assert.match(source, /disabled=\{saving \|\| !dirty \|\| Boolean\(saveProblem\)\}/);
    // 名字、分段控件与模型模式的多行输入都被同一个 pending 开关锁住。
    assert.ok((source.match(/disabled=\{saving\}/g) || []).length >= 4, 'saving 必须锁住不止一个输入');
});

test('规则列表：回车/空格只在卡片自己被聚焦时开弹窗，嵌套控件不重复触发', () => {
    const source = promptModule('rule-list.tsx');
    assert.ok((source.match(/if \(event\.target !== event\.currentTarget\) return;/g) || []).length >= 2,
        '桌面行与手机卡都要先判嵌套目标');
    assert.match(source, /event\.key === 'Enter' \|\| event\.key === ' '/);
    assert.match(source, /key=\{rule\.id\}/);
    assert.match(source, /dirtyKeys\.has\(String\(rule\.id\)\)/);
    assert.doesNotMatch(source, /key=\{index\}/, '列表 key 不能用下标（嵌套重排会串行）');
});
