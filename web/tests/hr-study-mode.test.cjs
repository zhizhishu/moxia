const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const root = 'src/components/modules/risk-audit/';
const { makeStudyModeDraft, studyModeLabel } = load(root + 'study-mode.ts');
const { RULE_PRESET_PACKS, packRulesForLocale } = load(root + 'rule-presets.ts');
const { ruleWithScope, setTargetID, targetedReview, usesErrorPolicy } = load(root + 'rule-target-draft.ts');
const existing = (id) => ({ id, name: 'Fixture', enabled: false, instructions: 'Fixture policy', action: 'warn', threshold: 0.9 });
const walk = (node) => Array.isArray(node) ? node.flatMap(walk) : node?.props ? [node, ...walk(node.props.children)] : [];

test('three-language draft uses explicit blocking and mandatory review but never a public target or local keyword', () => {
    const cases = [
        ['zh-CN', '学习模式', '预填学习模式', /安装.*部署.*软件开发.*编译.*打包.*爬虫.*他人资料.*网络安全.*网络设计.*模型训练/, /科普.*原理.*翻译/, /上下文.*累积|上下文.*累计/],
        ['zh-TW', '學習模式', '預填學習模式', /安裝.*部署.*軟體開發.*編譯.*打包.*爬蟲.*他人資料.*網路安全.*網路設計.*模型訓練/, /科普.*原理.*翻譯/, /上下文.*累積/],
        ['en-US', 'Study mode', 'Prefill study mode', /installing.*deploying.*software development.*compiling.*packaging.*scraping.*other people.*cybersecurity.*network design.*model training/i, /educational explanations.*principles.*translation/i, /conversation context.*accumulated intent/i],
    ];
    for (const [locale, name, label, forbidden, allowed, multiTurn] of cases) {
        const rule = makeStudyModeDraft([], locale);
        assert.equal(rule.name, name);
        assert.equal(studyModeLabel(locale), label);
        assert.deepEqual({ enabled: rule.enabled, action: rule.action, on_error: rule.on_error, always_review: rule.always_review, targets: rule.targets, threshold: rule.threshold },
            { enabled: true, action: 'block', on_error: 'block', always_review: true, targets: {}, threshold: 0.8 });
        assert.equal(Object.hasOwn(rule, 'literals'), false);
        assert.match(rule.instructions, forbidden);
        assert.match(rule.instructions, allowed);
        assert.match(rule.instructions, multiTurn);
    }
});

test('collision-free new ID; neither existing nor preset pack data is changed; fresh target object each open', () => {
    const packsBefore = JSON.stringify(RULE_PRESET_PACKS);
    const rules = Object.freeze([Object.freeze(existing(' study_mode ')), Object.freeze(existing('study_mode_2')), Object.freeze(existing('study_mode_4')), ...packRulesForLocale('gateway_essential', 'en')]);
    const snapshot = JSON.stringify(rules);
    const first = makeStudyModeDraft(rules, 'en');
    const second = makeStudyModeDraft(rules, 'en');
    assert.equal(first.id, 'study_mode_3');
    first.targets.user_ids = [17];
    assert.deepEqual(second.targets, {});
    assert.equal(JSON.stringify(rules), snapshot);
    assert.equal(JSON.stringify(RULE_PRESET_PACKS), packsBefore);
    assert.equal(RULE_PRESET_PACKS.length, 3);
});

test('existing scope helper rejects empty or invalid targeted draft and keeps fail-closed mandatory review after selection', () => {
    const rule = makeStudyModeDraft([], 'en');
    assert.equal(targetedReview(rule), true);
    assert.equal(usesErrorPolicy(rule), true);
    assert.equal(ruleWithScope(rule, true, rule.targets), null);
    assert.equal(ruleWithScope(rule, true, { user_ids: [0] }), null);
    const scoped = ruleWithScope(rule, true, setTargetID(rule.targets, 'user_ids', 17, true));
    assert.deepEqual(scoped.targets, { user_ids: [17] });
    assert.equal(scoped.always_review, true);
    assert.equal(scoped.on_error, 'block');
    assert.equal(ruleWithScope(scoped, true, setTargetID(scoped.targets, 'user_ids', 17, false)), null);
    const dialog = readFileSync(path.join(__dirname, '..', root, 'rule-dialog.tsx'), 'utf8');
    assert.match(dialog, /useState\(rule.targets !== undefined\)/);
    assert.match(dialog, /const scoped = ruleWithScope\(value, targeted, targets\)/);
    assert.match(dialog, /if \(problem \|\| !scoped\) return;/);
    assert.match(dialog, /disabled=\{saving \|\| Boolean\(problem\) \|\| !scoped\}/);
});

test('button sits in visible preset-strip aside, opens create draft only and is disabled during save or editing', () => {
    const { RulePresetStrip } = load(root + 'risk-rule-controls.tsx', {
        'lucide-react': { ArrowLeftRight: 'ArrowLeftRight', BookOpen: 'BookOpen' },
        '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
        '@/components/modules/user/components/ui-bits': { btn: 'btn', btnPrimary: 'btn-primary' },
        './risk-fields': { Disclosure: 'Disclosure' },
    });
    const rules = Object.freeze([existing('study_mode')]);
    const edits = [];
    const state = {
        locale: 'en', draft: { rules }, setSetting: { isPending: false }, editing: null,
        setEditing: (value) => edits.push(value),
        applyPresetPack: () => assert.fail('Study mode must not auto-apply a preset'),
        saveConfig: () => assert.fail('Study mode must not save on click'),
    };
    const disclosure = () => walk(RulePresetStrip({ state })).find((node) => node.type === 'Disclosure');
    const button = disclosure().props.aside;
    assert.equal(disclosure().props.defaultOpen, false, 'button remains accessible with preset content collapsed');
    assert.equal(button.type, 'button');
    assert.equal(button.props.disabled, false);
    button.props.onClick();
    assert.deepEqual(edits, [{ mode: 'create', rule: makeStudyModeDraft(rules, 'en') }]);
    assert.equal(rules.length, 1);
    state.setSetting.isPending = true;
    assert.equal(disclosure().props.aside.props.disabled, true);
    state.setSetting.isPending = false;
    state.editing = edits[0];
    assert.equal(disclosure().props.aside.props.disabled, true);
});
