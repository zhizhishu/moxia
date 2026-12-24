'use strict';

// Run from web/: node --test tests/hr-map-presentation.test.cjs
//
// HR02r 模型重定向界面修正：
//   - 左侧是用户填写名称，右侧是本渠道实际调用模型；
//   - 「隐藏原名，只用别名」仍按既有 alias_only 能力保存，不改数据结构；
//   - 新建未保存不声称「待同步」（显示保存后生效），已保存行才用待同步；
//   - 跨渠道同别名指向不同上游是正常配置，只用中性说明，不套冲突警示色；
//   - 同渠道重复名 / 仅大小写不同才是需要提醒的歧义。
//   - 行内不再重复渲染「名称 → 模型」摘要（输入框本身已经展示）。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const form = 'src/components/modules/channel/form/';
const { mappingExposure, mappingInsights, packRows } = load(form + 'model-mapping.ts');

const jsx = (type, props) => ({ type, props });
const { ModelMappingEditor } = load(form + 'ModelMappingEditor.tsx', {
    'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
    'lucide-react': new Proxy({}, { get: (_, name) => name }),
    '@/components/ui/button': { Button: 'Button' },
    '@/components/ui/input': { Input: 'Input' },
    '@/components/ui/accordion': {
        Accordion: 'Accordion', AccordionContent: 'AccordionContent',
        AccordionItem: 'AccordionItem', AccordionTrigger: 'AccordionTrigger',
    },
    '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
    '../ChannelPlanBadges': { ChannelPlanBadges: 'ChannelPlanBadges' },
});

const row = (id, client, upstream, aliasOnly = false) => ({ id, client, upstream, aliasOnly });
const alias = '决策/gpt-6-luna';
const model = 'gpt-6-luna';

function walk(node, visit) {
    if (Array.isArray(node)) return node.forEach((child) => walk(child, visit));
    if (!node || typeof node !== 'object') return;
    visit(node);
    walk(node.props?.children, visit);
}

function collect(tree, predicate) {
    const found = [];
    walk(tree, (node) => { if (predicate(node)) found.push(node); });
    return found;
}

function text(node) {
    if (node === null || node === undefined || typeof node === 'boolean') return '';
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(text).join('');
    return text(node.props?.children);
}

const tKey = (key, values) => (values && values.status ? `${key}:${values.status}` : key);

function renderEditor(rows, channelId, options = {}) {
    const { paused = false, peers = [], plans = [], selected = [model] } = options;
    const insights = mappingInsights(rows, selected, channelId, plans, peers);
    const catalog = { options: [], insights, visible: [], hidden: [], paused };
    return ModelMappingEditor({
        rows, onChange() {}, catalog, t: tKey, idPrefix: 'channel',
    });
}

test('新建未保存的行显示保存后生效，不声称待同步；已保存行才区分生效/停用/待同步', () => {
    const rows = [row(1, alias, model, true)];
    const draft = renderEditor(rows, undefined);
    assert.match(text(draft), /mapPending:draft/);
    assert.doesNotMatch(text(draft), /mapPending:pending/);
    assert.equal(mappingInsights(rows, [model], undefined, [], []).get(1).saved, false);

    const saved = renderEditor(rows, 93);
    assert.match(text(saved), /mapPending:pending/);
    assert.doesNotMatch(text(saved), /mapPending:draft/);
    assert.equal(mappingInsights(rows, [model], 93, [], []).get(1).saved, true);

    const paused = renderEditor(rows, 93, { paused: true });
    assert.match(text(paused), /mapPending:paused/);
    const pausedDraft = renderEditor(rows, undefined, { paused: true });
    assert.match(text(pausedDraft), /mapPending:draft/, '未保存行即使渠道停用也先说保存后生效，不冒充待同步');

    const plans = [{
        id: 9, enabled: true, display_name: 'SVIP', slug: 'svip',
        route_targets: [{
            id: 1, channel_id: 93, request_model: alias, upstream_model: model, enabled: true, priority: 1,
        }],
    }];
    const live = renderEditor(rows, 93, { plans });
    assert.match(text(live), /mapPending:live/);
    assert.equal(collect(live, (node) => node.type === 'ChannelPlanBadges').length, 1);
});

test('行内不再重复渲染「名称 → 模型」摘要，输入框仍保留编辑能力', () => {
    const rows = [row(1, alias, model, true)];
    const tree = renderEditor(rows, 93);
    assert.ok(!text(tree).includes(`${alias} → ${model}`), '输入框下方不再重复同一对名称');
    const client = collect(tree, (node) => node.type === 'Input');
    const picker = collect(tree, (node) => node.type === 'SearchableSelect');
    assert.equal(client.length, 1);
    assert.equal(client[0].props.value, alias);
    assert.equal(picker.length, 1);
    assert.equal(picker[0].props.value, model);
    assert.equal(picker[0].props.allowCustomValue, true);
});

test('跨渠道同别名不同上游是中性说明，不套警示样式；同渠道歧义才警告', () => {
    const rows = [row(1, alias, model, false)];
    const peers = [{
        id: 2, name: 'peer-channel', selected: ['other-model'],
        mapping: { [alias]: 'other-model' },
    }];
    const info = mappingInsights(rows, [model], 93, [], peers).get(1);
    assert.deepEqual(info.peers.map((peer) => [peer.id, peer.conflict]), [[2, true]]);

    const tree = renderEditor(rows, 93, { peers });
    const peerLine = collect(tree, (node) => node.type === 'p' && text(node) === 'mapConflict')[0];
    assert.ok(peerLine, '跨渠道同名别名仍给出中性提示');
    assert.doesNotMatch(String(peerLine.props.className ?? ''), /amber|destructive/,
        '跨渠道不同上游属正常配置，不得套用警示样式');

    const duplicate = mappingInsights(
        [row(1, alias, model), row(2, ` ${alias} `, 'other-model')],
        [model, 'other-model'], 93, [], [],
    );
    assert.ok(duplicate.get(1).warnings.includes('mapDuplicate'));
    assert.ok(duplicate.get(2).warnings.includes('mapDuplicate'));
    const duplicateTree = renderEditor(
        [row(1, alias, model), row(2, ` ${alias} `, 'other-model')], 93,
        { selected: [model, 'other-model'] },
    );
    const warning = collect(duplicateTree, (node) => node.type === 'p' && text(node) === 'mapDuplicate')[0];
    assert.ok(warning, '同一渠道重复名称必须警告');
    assert.match(String(warning.props.className ?? ''), /amber/);

    const caseOnly = mappingInsights(
        [row(1, 'Alias', model), row(2, 'alias', model)], [model], 93, [], [],
    );
    assert.ok(caseOnly.get(1).warnings.includes('mapCase'));
    assert.ok(caseOnly.get(2).warnings.includes('mapCase'));
});

test('隐藏原名只用别名仍是旧能力：开关仅隐藏对应裸原名，不改映射内容和保存字段', () => {
    const hidden = packRows([row(1, alias, model, true)]);
    assert.deepEqual(hidden.model_mapping, { [alias]: model });
    assert.deepEqual(hidden.model_mapping_alias_only, [alias]);
    assert.deepEqual(mappingExposure([model], hidden), {
        aliases: [alias], visible: [alias], hidden: [model],
    });
    const shown = packRows([row(1, alias, model, false)]);
    assert.deepEqual(mappingExposure([model], shown).visible, [model, alias]);
    assert.deepEqual(shown.model_mapping_alias_only, []);
});

test('三语文案：左侧用户填写名称、右侧本渠道实际调用模型、开关隐藏原名只用别名、draft 分支', () => {
    const locales = ['zh_hans', 'zh_hant', 'en'];
    const parsed = Object.fromEntries(locales.map((name) => [
        name, JSON.parse(fs.readFileSync(path.join(__dirname, '../public/locale', `${name}.json`), 'utf8')),
    ]));
    const formText = (name) => parsed[name].channel.form;

    assert.equal(formText('zh_hans').modelMappingClientName, '用户填写名称');
    assert.equal(formText('zh_hant').modelMappingClientName, '使用者填寫名稱');
    assert.equal(formText('en').modelMappingClientName, 'User-entered name');

    assert.equal(formText('zh_hans').modelMappingUpstreamName, '本渠道实际调用模型');
    assert.equal(formText('zh_hant').modelMappingUpstreamName, '本渠道實際呼叫模型');
    assert.equal(formText('en').modelMappingUpstreamName, 'Actual model called by this channel');

    assert.equal(formText('zh_hans').mapOnly, '隐藏原名，只用别名');
    assert.equal(formText('zh_hant').mapOnly, '隱藏原名，只用別名');
    assert.equal(formText('en').mapOnly, 'Hide original name, use alias only');
    for (const name of locales) {
        assert.doesNotMatch(formText(name).mapOnly, /仅暴露|僅公開|Expose only/i);
    }

    assert.match(formText('zh_hans').mapPending, /draft \{保存后生效\}/);
    assert.match(formText('zh_hant').mapPending, /draft \{儲存後生效\}/);
    assert.match(formText('en').mapPending, /draft \{Takes effect on save\}/);

    for (const name of locales) {
        assert.match(formText(name).mapPeer, /其他渠道|another channel/i, `${name}: 跨渠道提示要中性说明`);
        assert.match(formText(name).mapConflict, /其他渠道|another channel/i, `${name}: 跨渠道不同上游要说明渠道范围`);
        assert.doesNotMatch(formText(name).mapConflict, /冲突|指向不同|different model|conflict/i, `${name}: 跨渠道同别名不同上游应中性说明`);
        assert.doesNotMatch(formText(name).mapDuplicate, /请检查|check the spelling/i);
    }
});
