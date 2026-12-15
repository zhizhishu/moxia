'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const { aliases, apiChannelTypes, formHarness, draft, find, text } = require('./channel-test-harness.test.cjs');
const form = 'src/components/modules/channel/form/';
const { lookupOne, packRows, rowsOf, mappingPatch, mappingExposure, mappingInsights, readMappingFields } = load(form + 'model-mapping.ts');
const row = (id, client, upstream, aliasOnly = false) => ({ id, client, upstream, aliasOnly });
const alias = '决策/gpt-6-luna';
const model = 'gpt-6-luna';
const input = [row(1, alias, model, true)];
const fields = packRows(input);

test('仅持久化完整行，精确重复以最后一个完整行为准，开关跟随名称而非底模', () => {
    const data = packRows([row(1, ' hi ', ' first ', true), row(2, 'HI', 'Y', true), row(3, 'hi', ' Y '),
        row(4, 'hi', ' ', true), row(5, '__proto__', 'ok'), row(6, '', 'skip', true)]);
    assert.deepEqual(data.model_mapping, { hi: 'Y', HI: 'Y', ['__proto__']: 'ok' });
    assert.deepEqual(data.model_mapping_alias_only, ['HI']);
    assert.deepEqual(rowsOf(data).map((x) => x.aliasOnly), [false, true, false]);
    const before = readMappingFields({ ...data, model_mapping_alias_only: [' HI ', 'HI', 'deleted', 1] });
    assert.deepEqual(before, data);
    assert.deepEqual(readMappingFields({ model_mapping_alias_only: null }).model_mapping_alias_only, []);
    assert.deepEqual(mappingPatch({}, { model_mapping_alias_only: [] }), {});
    assert.deepEqual(mappingPatch(fields, packRows([])), { model_mapping: {}, model_mapping_alias_only: [] });
    assert.deepEqual(mappingPatch(fields, packRows([row(1, alias, model)])), { model_mapping_alias_only: [] });
});

test('单跳：精确优先，其次 Unicode 简单折叠 + 最小键，模型名不是正则', () => {
    const map = { foo: 'b', Foo: ' a ', a: 'final', 'Σ+[/]': 'x' };
    assert.deepEqual(lookupOne(map, ' foo '), { key: 'foo', upstream: 'b' });
    assert.deepEqual(lookupOne(map, 'FOO'), { key: 'Foo', upstream: 'a' });
    assert.deepEqual(lookupOne(map, 'ς+[/]'), { key: 'Σ+[/]', upstream: 'x' });
    assert.equal(lookupOne(map, 'ΣΣ/'), undefined);
    assert.equal(lookupOne({ Foo: '', foo: 'b' }, 'Foo'), undefined);
    assert.equal(lookupOne({}, 'constructor'), undefined);
    assert.deepEqual(lookupOne({ ' foo ': 'padded', Foo: 'upper' }, 'foo'), { key: 'foo', upstream: 'padded' });
    assert.equal(lookupOne({ Foo: ' ', foo: 'b' }, 'FOO'), undefined);
    const duplicates = { model_mapping: { foo: 'b', Foo: 'a' } };
    assert.deepEqual(mappingExposure(['a', 'b'], duplicates).visible, ['a', 'b', 'Foo']);
    assert.deepEqual(mappingExposure(['b'], duplicates).visible, ['b', 'foo']);
});

test('只按已选模型授权；同底模、自映射、链和重复 1M 后缀', () => {
    assert.deepEqual(mappingExposure([], fields), { aliases: [], visible: [], hidden: [] });
    assert.deepEqual(mappingExposure([model], fields), { aliases: [alias], visible: [alias], hidden: [model] });
    assert.deepEqual(mappingExposure([model], { ...fields, model_mapping_alias_only: [] }).visible, [model, alias]);
    const many = packRows([...input, row(2, 'other', model)]);
    assert.deepEqual(mappingExposure([model], many).hidden, [model]);
    assert.deepEqual(mappingExposure([model], packRows([row(1, model, model, true)])).hidden, []);
    const chain = packRows([row(1, 'A', 'B', true), row(2, 'B', 'C', true)]);
    assert.deepEqual(mappingExposure(['B', 'C'], chain), { aliases: ['A', 'B'], visible: ['A', 'B'], hidden: ['C'] });
    const legacy = packRows([row(1, 'old', 'opus[1m] [1M]', true)]);
    assert.deepEqual(mappingExposure(['claude-opus-4-8'], legacy).hidden, ['claude-opus-4-8']);
    assert.equal(legacy.model_mapping.old, 'opus[1m] [1M]');
});

test('编辑器半行、改名与重排保留开关和行身份，外部替换才重建', () => {
    const h = formHarness(draft({ ...fields, model, selected_models: [model] }));
    const editor = () => find(h.render(), (node) => node.type?.name === 'ModelMappingEditor')[0];
    const view = () => { const el = editor(); return el.type(el.props); };
    const add = () => find(view(), (el) => el.type === 'Button' && text(el) === 'modelMappingAdd')[0].props.onClick();
    const setName = (i, value) => find(view(), (el) => el.type === 'Input')[i].props.onChange({ target: { value } });
    add();
    setName(1, ' second ');
    const second = editor().props.rows[1];
    assert.equal(second.client, ' second ');
    assert.deepEqual(h.props.formData.model_mapping, fields.model_mapping);
    const picker = find(view(), (el) => el.type === 'SearchableSelect')[1];
    assert.equal(picker.props.allowCustomValue, true);
    picker.props.onValueChange('unselected');
    assert.ok(editor().props.catalog.insights.get(second.id).warnings.includes('mapInactive'));
    setName(0, 'renamed');
    assert.deepEqual(h.props.formData.model_mapping_alias_only, ['renamed']);
    find(view(), (el) => el.props?.role === 'switch')[1].props.onClick();
    find(view(), (el) => el.props?.['aria-label'] === 'mapRemove')[0].props.onClick();
    assert.deepEqual(h.props.formData.model_mapping_alias_only, ['second']);
    assert.equal(editor().props.rows[0].id, second.id);
    add();
    assert.ok(editor().props.rows[1].id > second.id);
    h.props.formData = { ...h.props.formData, ...fields };
    assert.deepEqual(editor().props.rows, input);
});

const plan = {
    id: 9, enabled: true, display_name: 'SVIP', slug: 'svip', default_multiplier: 1, billing_rules: [],
    member_channel_ids: [93, 2, 3, 4, 5], route_targets: [
        { id: 1, channel_id: 93, request_model: alias, upstream_model: model, enabled: true, priority: 1 },
        { id: 2, channel_id: 93, request_model: model, upstream_model: model, enabled: false, priority: 1 },
        { id: 3, channel_id: 2, request_model: model, upstream_model: model, enabled: true, priority: 2 },
    ],
};

test('只订阅渠道缓存：同池并集去重、旧 CSV 与方案目标兜底，停用和未同步不亮', () => {
    const peer = (id, upstream, extra) => ({ raw: {
        id, enabled: true, name: 'ch' + id, model: upstream, model_mapping: { [alias]: upstream }, ...extra,
    } });
    let data;
    const { useModelMappingCatalog } = load(form + 'useModelMappingCatalog.ts', {
        '@/api/endpoints/channel': { ...apiChannelTypes, useChannelList: (options) => {
            assert.deepEqual(options, { enabled: false });
            return { data };
        } },
        '@/lib/model-aliases': aliases,
    });
    const context = { channelId: 93, formData: { enabled: true, access_plan_ids: [9] }, t: (key) => key };
    const models = { mappingRows: input, autoModels: [model], fetchedModels: ['candidate', model] };
    const catalog = (ctx = context, plans = [plan], loaded = true) => useModelMappingCatalog(ctx, plans, loaded, models);
    const insight = (...args) => catalog(...args).insights.get(1);
    assert.deepEqual(insight(context, [], false).peers, []);
    assert.equal(insight(context, [], false).live, false);
    assert.deepEqual(catalog().options.map(({ value, muted }) => [value, muted]), [[model, false], ['candidate', true]]);
    data = [peer(93, model), peer(2, model), peer(2, model), peer(3, 'different'), peer(4, 'gone', { enabled: false }),
        peer(5, 'candidate', { selected_models: ['other'], probe_model: 'candidate', discovered_models: ['candidate'] }),
        peer(6, 'out-of-pool')];
    assert.deepEqual(insight().peers.map((p) => [p.id, p.conflict]), [[2, false], [3, true]]);
    assert.deepEqual(insight().plans.map((p) => p.label), ['SVIP']);
    assert.deepEqual(insight(context, [{ ...plan, member_channel_ids: [] }]).peers.map((p) => p.id), [2]);
    assert.equal(insight({ ...context, channelId: undefined }).live, false);
    assert.equal(insight(context, [{ ...plan, enabled: false }]).live, false);
    assert.equal(insight(context, [{ ...plan, route_targets: plan.route_targets.slice(1) }]).live, false);
    assert.equal(insight({ ...context, formData: { ...context.formData, enabled: false } }).live, false);
    const modified = [row(1, alias, 'changed')];
    assert.equal(mappingInsights(modified, ['changed'], 93, [plan], []).get(1).live, false);
    const conflict = [row(1, alias, 'changed'), row(2, alias.toUpperCase(), model)];
    const infos = mappingInsights(conflict, [model, 'changed'], 93, [plan], []);
    assert.ok(infos.get(2).warnings.includes('mapCase'));
    assert.equal(infos.get(2).live, false);
});

test('画布真实投影：#93 别名亮、历史裸目标灰，#2 裸名仍亮', () => {
    const root = 'src/components/modules/access-plan/';
    const mocks = { '@/lib/model-aliases': aliases };
    const { groupedRouteTargets } = load(root + 'helpers.ts', mocks);
    const { splitRouteRows } = load(root + 'route-canvas-projection.ts', mocks);
    const { buildRouteFlow } = load(root + 'build-route-flow.ts', mocks);
    const { boundRows, unboundRows } = splitRouteRows(groupedRouteTargets(plan.route_targets));
    assert.equal(boundRows.length, 2);
    assert.deepEqual(unboundRows, []);
    const flow = buildRouteFlow(plan, boundRows, new Map([[93, 'decisions'], [2, 'chat']]), () => {});
    const target = (id) => flow.nodes.find((node) => node.type === 'target' && node.data.targetId === id);
    assert.equal(target(1).data.enabled, true);
    assert.equal(target(2).data.enabled, false);
    assert.equal(target(3).data.enabled, true);
    assert.equal(flow.edges.find((edge) => edge.target === target(2).id).style.strokeDasharray, '4 4');
    assert.equal(flow.edges.find((edge) => edge.target === target(1).id).style.strokeDasharray, undefined);
});
