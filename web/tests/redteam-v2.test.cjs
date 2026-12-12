const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, '..', 'src');
const ui = fs.readFileSync(path.join(root, 'components/modules/prompt/RedTeamV2.tsx'), 'utf8');
const host = fs.readFileSync(path.join(root, 'components/modules/prompt/RedTeamLab.tsx'), 'utf8');
const api = fs.readFileSync(path.join(root, 'api/endpoints/redteam-lab-v2.ts'), 'utf8');

test('V2 is a separate tabbed workspace without replacing the legacy single-case lab', () => {
    assert.match(host, /<RedTeamV2 enabled=\{saved\.enabled\}/);
    assert.match(host, /旧版单题实验与兼容配置/);
    assert.match(host, /<details open className/);
    assert.match(host, /快速单题测试/);
    assert.match(host, /高级案例库与多轮评估（可选）/);
    assert.ok(host.indexOf('快速单题测试') < host.indexOf('高级案例库与多轮评估（可选）'), 'quick experiment must appear before advanced V2');
    assert.match(ui, /01 案例库/);
    assert.match(ui, /02 新建评估/);
    assert.match(ui, /03 任务与结果/);
});

test('V2 execution is explicit and billed only after confirmation with an idempotency key', () => {
    assert.match(ui, /costConfirmed/);
    assert.match(ui, /confirm_cost: true/);
    assert.match(ui, /idempotency_key: key/);
    assert.match(ui, /crypto\.randomUUID/);
    assert.match(ui, /setIdempotencyKey\(''\);/);
    assert.match(ui, /setSelectedID\(null\)/);
    assert.match(ui, /discardCheck/);
    assert.match(ui, /!enabled \|\| dirtyConfig/);
    assert.match(ui, /取消后续请求/);
});

test('V2 case contract has immutable revisions and license-confirmed import', () => {
    // 新案例写 moxia schema；旧库里的 octopus schema 仍原样可读（两者都是常量）。
    assert.match(api, /moxia\.redteam\.case\.v1/);
    assert.match(api, /octopus\.redteam\.case\.v1/);
    assert.match(api, /revision: number/);
    assert.match(api, /confirmed_license: true/);
    assert.match(ui, /licenseConfirmed/);
    assert.match(ui, /保存会创建新版本，不影响历史记录/);
    // 复制/导出必须用“提交快照”（含已解析的标签），不能直接用未解析的草稿对象。
    assert.match(ui, /caseSubmitSnapshot\(draft, tagsText\)/);
    assert.match(ui, /JSON\.stringify\(\[caseSubmitSnapshot\(draft, tagsText\)\]/);
    assert.doesNotMatch(ui, /JSON\.stringify\(\[draft\]/, '旧写法会把未解析的标签一起发出去');
    assert.match(api, /useReviewRedTeamV2Run/);
    assert.match(api, /useRedTeamV2Revisions/);
    assert.match(ui, /历史版本对照/);
    assert.match(ui, /人工复核/);
});

test('V2 remains separate from the identity-detection UI and its API', () => {
    assert.doesNotMatch(api, /model-audit|model_audit|modelverify/);
    assert.doesNotMatch(ui, /model-audit|model_audit/);
    assert.match(ui, /评估记录不进入模型真伪报告/);
});

// ---------------------------------------------------------------------------
// Track 6 B: the pure case-draft helpers are the contract for raw tag text.
// ---------------------------------------------------------------------------
const { load } = require('./load-typescript.cjs');
const caseKit = load('src/components/modules/prompt/redteam-v2-case.ts');

test('raw tag text survives typing; commas are only split on blur/submit/dirty checks', () => {
    assert.deepEqual(caseKit.parseTags('a, b ,,c,'), ['a', 'b', 'c']);
    assert.deepEqual(caseKit.parseTags('1,2,3,4,5,6,7,8,9'), ['1', '2', '3', '4', '5', '6', '7', '8'], '最多八个');
    assert.equal(caseKit.caseTagsText(['a', 'b']), 'a, b');
    assert.equal(caseKit.caseTagsDirty('a, b,', ['a', 'b']), false, '尾逗号/尾空格不算改动');
    assert.equal(caseKit.caseTagsDirty('a, b, c', ['a', 'b']), true);

    const spec = { id: 'case_x', tags: ['old'] };
    const snapshot = caseKit.caseSubmitSnapshot(spec, 'x, y');
    assert.deepEqual(snapshot.tags, ['x', 'y'], '提交快照带的是已解析标签');
    assert.notEqual(snapshot, spec, '快照必须是新对象');
    assert.deepEqual(spec.tags, ['old'], '原草稿不能被改写');
});

test('V2 saves the pre-await snapshot and the detail error banner is independent of the run', () => {
    assert.match(ui, /const submitted = caseSubmitSnapshot\(draft, tagsText\);/);
    assert.match(ui, /await saveCase\.mutateAsync\(submitted\)/);
    assert.match(ui, /JSON\.stringify\(current\) === JSON\.stringify\(submitted\)/,
        '后改的草稿不能被旧响应吞掉');
    assert.match(ui, /savingID/, '保存中的行要用独立状态挡住重复点');
    assert.match(ui, /detailQuery\.isError/);
    assert.match(ui, /detailQuery\.error/, '错误 banner 取查询自己的错误，而不是当前 run');
});
