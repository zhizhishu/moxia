/* eslint-disable @typescript-eslint/no-require-imports */

'use strict';

// Run from web/: node --test tests/channel-model-acquisition.test.cjs
//
// 「推荐模型一键加 + 手动刷新智能过滤」的回归：
//   1. 推荐胶囊只属于 7/8/9（SystemOne / OpenAI Decisions / OpenAI Moderation），
//      聊天类渠道一个都不渲染；点一下就把模型加进 selected_models，已选的变灰不可再点；
//   2. 手动刷新拉回的是**候选**，按渠道类型分成相关项 / 其它项：默认只显相关项，
//      可一键展开全部，搜索时在全量里按子串找（相关项在前）；
//   3. 「全选」只选当前可见项；刷新成功与切换渠道类型都回到「只看相关项」；
//      关键词 0 命中或全命中时兜底显示全部，绝不把候选列表藏空。
//
// harness 与 channel-custom-endpoint.test.cjs 同源：轻量 hook 实现 + 组件桩，
// 无浏览器、无上游调用、无额外依赖。setState 不会自动重渲染，每个动作后都要再 render()。
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

// 枚举值与 src/api/endpoints/channel.ts 的真实定义逐一对齐。
const ChannelType = { OpenAIChat: 0, OpenAIResponse: 1, Anthropic: 2, Gemini: 3, OpenAIEmbedding: 5, CustomOpenAIChat: 6, SystemOne: 7, OpenAIDecisions: 8, OpenAIModeration: 9 };
const aliases = load('src/lib/model-aliases.ts');
const helpers = load('src/lib/channel-test.ts', { '@/api/endpoints/channel': { ChannelType } });
const capabilities = load('src/lib/channel-capabilities.ts');
const apiChannelTypes = load('src/api/endpoints/channel/hooks/types.ts');
const {
    recommendedModelsForChannelType,
    partitionFetchedModelsForChannelType,
} = load('src/components/modules/channel/form/helpers.ts', { '@/api/endpoints/channel': { ChannelType } });

const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));
const noop = () => {};

function find(node, predicate, found = []) {
    if (Array.isArray(node)) { node.forEach((child) => find(child, predicate, found)); return found; }
    if (!node || typeof node !== 'object') return found;
    if (predicate(node)) found.push(node);
    find(node.props?.children, predicate, found);
    return found;
}
function text(node) {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return Array.isArray(node) ? node.map(text).join('') : text(node.props?.children);
}
function hooks() {
    let slots = [], cursor = 0, effects = [];
    const react = {
        useState(initial) {
            const index = cursor++;
            if (!slots[index]) slots[index] = { value: typeof initial === 'function' ? initial() : initial };
            const slot = slots[index];
            return [slot.value, (next) => { slot.value = typeof next === 'function' ? next(slot.value) : next; }];
        },
        useRef(initial) { return react.useState(() => ({ current: initial }))[0]; },
        useMemo(fn) { return fn(); },
        useEffect(fn, deps) {
            const index = cursor++;
            if (!slots[index] || !deps || deps.some((value, i) => !Object.is(value, slots[index].deps[i]))) {
                slots[index] = { deps };
                effects.push(fn);
            }
        },
    };
    react.useLayoutEffect = react.useEffect;
    return {
        react,
        render(fn) {
            cursor = 0; effects = [];
            let tree = fn();
            for (const effect of effects) effect();
            cursor = 0; effects = [];
            tree = fn();
            for (const effect of effects) effect();
            return tree;
        },
    };
}
const commonMocks = {
    'next-intl': { useTranslations: () => (key) => key },
    'lucide-react': new Proxy({}, { get: (_, name) => name }),
    '@/components/common/Toast': { toast: { success: noop, error: noop, warning: noop } },
    '@/components/ui/button': widgets('Button'),
    '@/components/ui/input': widgets('Input'),
    '@/components/ui/searchable-select': widgets('SearchableSelect'),
    '@/components/ui/switch': widgets('Switch'),
    '@/components/ui/select': widgets('Select SelectContent SelectItem SelectTrigger SelectValue'),
    '@/components/ui/badge': widgets('Badge'),
    '@/components/ui/accordion': widgets('Accordion AccordionContent AccordionItem AccordionTrigger'),
    '@/components/ui/dialog': widgets('Dialog DialogContent DialogHeader DialogTitle'),
    '@/components/ui/table': widgets('Table TableBody TableCell TableHead TableHeader TableRow'),
    '@/components/animate-ui/components/animate/tooltip': widgets('Tooltip TooltipContent TooltipProvider TooltipTrigger'),
    '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
    '@/lib/model-aliases': aliases,
    '@/lib/channel-test': helpers,
    '@/lib/channel-capabilities': capabilities,
    '@/hooks/useIsMobile': { useIsMobile: () => false },
    '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: [] }) },
    '@/api/endpoints/channel/hooks/types': apiChannelTypes,
};
function draft(overrides = {}) {
    return {
        name: 'test channel', type: 0, priority: 0, max_concurrent: 0, rpm_limit: 0,
        race_mode: false, race_key_concurrency: 2, race_delay_ms: 0, key_select_strategy: 0,
        disable_circuit_breaker: false, base_urls: [{ url: 'https://upstream.example', delay: 0 }],
        custom_header: [{ header_key: '', header_value: '' }], cloak_mode: 'auto', cloak_profile_id: 1,
        cloak_shape: '', channel_proxy: '', param_override: '', keys: [{ enabled: true, channel_key: 'fixture-key' }],
        model: 'sample-model', custom_model: '', discovered_models: [], selected_models: ['sample-model'],
        anthropic_context_1m: false, thinking_to_content: false, capabilities: [], enabled: true,
        proxy: false, match_regex: '', openai_chat_path: '', openai_models_path: '',
        openai_embeddings_path: '', openai_images_path: '', access_plan_ids: [], ...overrides,
    };
}
function formHarness(initial = draft()) {
    const h = hooks();
    let tree;
    const fetchCalls = [];
    const { ChannelForm } = load('src/components/modules/channel/Form.tsx', {
        ...commonMocks,
        react: h.react,
        '@/api/endpoints/channel': {
            ChannelType, KeySelectStrategy: { CostBalanced: 0, Sticky: 1 },
            useChannelList: (options) => { assert.deepEqual(options, { enabled: false }); return {}; },
            useFetchModel: () => ({ isPending: false, mutate: (payload, callbacks) => fetchCalls.push({ payload, callbacks }) }),
            useTestChannelConfig: () => ({ isPending: false, mutate: noop }),
            useTestChannelProxy: () => ({ isPending: false, mutate: noop }),
            useChannelRPMs: () => ({ data: undefined }),
            channelRPMOf: () => 0,
        },
        '@/api/endpoints/fingerprint-profile': { useFingerprintProfileList: () => ({ data: [{ id: 1, name: 'fixture' }] }) },
        '../navbar/nav-store': { useNavStore: (select) => select({ setActiveItem: noop }) },
        './audit/ModelChipDots': { ...widgets('ModelAuditChipDot ModelAuditChipExpand ModelAuditChipToolbar'), useModelAuditChips: () => [], filterAuditChips: (items) => items },
    });
    const props = {
        formData: initial,
        onFormDataChange(next) { props.formData = typeof next === 'function' ? next(props.formData) : next; },
        onSubmit: noop, isPending: false, submitText: 'save', pendingText: 'saving',
    };
    return {
        props,
        fetchCalls,
        render() { tree = h.render(() => ChannelForm(props)); return tree; },
        tree: () => tree,
    };
}
const hasProp = (node, name) => Boolean(node.props) && node.props[name] !== undefined;
const recommendedChips = (tree) => find(tree, (node) => node.type === 'button' && hasProp(node, 'data-recommended-model'));
const recommendedNames = (tree) => recommendedChips(tree).map((node) => node.props['data-recommended-model']);
const fetchedChips = (tree) => find(tree, (node) => node.type === 'button' && hasProp(node, 'data-fetched-model'))
    .map((node) => node.props['data-fetched-model']);
const buttonByText = (tree, label) => find(tree, (node) => node.type === 'Button' && text(node) === label)[0];
const filterInput = (tree) => find(tree, (node) => node.type === 'Input' && node.props.placeholder === 'modelFilterPlaceholder')[0];

// 混合候选：只有 omni-* / text-moderation-* 与 type 9 相关。
const MODERATION_MIXED = ['gpt-realtime-mini', 'omni-moderation-latest', 'gpt-4o', 'text-moderation-latest'];

test('manual model refresh stays visible while clear-all remains intent-only', () => {
    const h = formHarness(draft({ selected_models: ['sample-model'] }));
    const tree = h.render();
    assert.ok(buttonByText(tree, 'modelRefresh'), 'refresh renders without hover');
    const groups = find(tree, (node) => node.type?.name === 'IntentActions');
    assert.ok(groups.some((group) => buttonByText(group, 'modelClearAll')), 'clear-all remains inside IntentActions');
    assert.ok(groups.every((group) => !buttonByText(group, 'modelRefresh')), 'refresh must not be inside IntentActions');
    assert.equal(h.fetchCalls.length, 0, 'opening a form must not fetch models');
});

test('recommendedModelsForChannelType offers candidates for 7/8/9 only', () => {
    assert.deepEqual([...recommendedModelsForChannelType(ChannelType.OpenAIModeration)],
        ['omni-moderation-latest', 'omni-moderation-2024-09-26', 'text-moderation-latest']);
    assert.deepEqual([...recommendedModelsForChannelType(ChannelType.OpenAIDecisions)], ['gpt-6-luna']);
    assert.deepEqual([...recommendedModelsForChannelType(ChannelType.SystemOne)], ['jev-latest', 'jev-1.13.0', 'jev-preview']);
    for (const type of [0, 1, 2, 3, 5, 6]) {
        assert.deepEqual([...recommendedModelsForChannelType(type)], [], `type ${type} 不该有推荐模型`);
    }
});

test('partitionFetchedModelsForChannelType splits candidates per channel type', () => {
    const moderation = partitionFetchedModelsForChannelType(ChannelType.OpenAIModeration, MODERATION_MIXED);
    assert.deepEqual(moderation.relevant, ['omni-moderation-latest', 'text-moderation-latest']);
    assert.deepEqual(moderation.other, ['gpt-realtime-mini', 'gpt-4o']);
    assert.equal(moderation.smartFiltered, true);

    const decisions = partitionFetchedModelsForChannelType(ChannelType.OpenAIDecisions, ['gpt-4o', 'gpt-6-luna', 'relay-guard']);
    assert.deepEqual(decisions.relevant, ['gpt-6-luna', 'relay-guard']);
    assert.deepEqual(decisions.other, ['gpt-4o']);
    assert.equal(decisions.smartFiltered, true);

    const systemOne = partitionFetchedModelsForChannelType(ChannelType.SystemOne, ['jev-latest', 'typesafe/jev-1.13', 'gpt-4o']);
    assert.deepEqual(systemOne.relevant, ['jev-latest', 'typesafe/jev-1.13']);
    assert.deepEqual(systemOne.other, ['gpt-4o']);
    assert.equal(systemOne.smartFiltered, true);
});

test('partitionFetchedModelsForChannelType never hides the list and leaves the input untouched', () => {
    const models = ['relay-a', 'relay-b'];
    const noMatch = partitionFetchedModelsForChannelType(ChannelType.OpenAIModeration, models);
    assert.deepEqual(noMatch.relevant, ['relay-a', 'relay-b']);
    assert.deepEqual(noMatch.other, []);
    assert.equal(noMatch.smartFiltered, false);

    const allMatch = partitionFetchedModelsForChannelType(ChannelType.OpenAIModeration, ['omni-moderation-latest', 'text-moderation-latest']);
    assert.deepEqual(allMatch.relevant, ['omni-moderation-latest', 'text-moderation-latest']);
    assert.deepEqual(allMatch.other, []);
    assert.equal(allMatch.smartFiltered, false);

    const chat = partitionFetchedModelsForChannelType(ChannelType.OpenAIChat, ['gpt-4o', 'claude-opus-4-8']);
    assert.deepEqual(chat.relevant, ['gpt-4o', 'claude-opus-4-8']);
    assert.deepEqual(chat.other, []);
    assert.equal(chat.smartFiltered, false);

    assert.deepEqual(models, ['relay-a', 'relay-b'], '入参数组必须原样不动');
});

test('recommended models add with one click and stay hidden on chat channels', () => {
    const h = formHarness(draft({ type: ChannelType.OpenAIModeration, selected_models: ['sample-model'] }));
    h.render();
    assert.match(text(h.tree()), /modelRecommendedLabel/);
    assert.deepEqual(recommendedNames(h.tree()),
        ['omni-moderation-latest', 'omni-moderation-2024-09-26', 'text-moderation-latest']);
    const target = recommendedChips(h.tree())[0];
    assert.equal(target.props.disabled, false);
    target.props.onClick();
    h.render();
    assert.deepEqual(h.props.formData.selected_models, ['sample-model', 'omni-moderation-latest'],
        '点推荐胶囊直接把模型加进已启用模型');
    const picked = recommendedChips(h.tree()).find((node) => node.props['data-recommended-model'] === 'omni-moderation-latest');
    assert.equal(picked.props.disabled, true, '已加入的推荐胶囊不可重复点');
    assert.match(text(picked), /modelAlreadySelected/);

    const chat = formHarness(draft({ type: ChannelType.OpenAIChat }));
    chat.render();
    assert.doesNotMatch(text(chat.tree()), /modelRecommendedLabel/);
    assert.deepEqual(recommendedNames(chat.tree()), []);
});

test('fetched candidates start filtered to matching models and can be expanded', () => {
    const h = formHarness(draft({ type: ChannelType.OpenAIModeration, discovered_models: [...MODERATION_MIXED] }));
    h.render();
    assert.deepEqual(fetchedChips(h.tree()), ['omni-moderation-latest', 'text-moderation-latest'],
        '默认只显相关项');
    assert.match(text(h.tree()), /modelFetchedSmartHint/);
    const expand = buttonByText(h.tree(), 'modelFetchedShowAll');
    assert.ok(expand, '默认视图要有「查看全部」切换');
    expand.props.onClick();
    h.render();
    assert.deepEqual(fetchedChips(h.tree()),
        ['omni-moderation-latest', 'text-moderation-latest', 'gpt-realtime-mini', 'gpt-4o'],
        '展开后全量显示，相关项仍在前');
    assert.match(text(h.tree()), /modelFetchedAllHint/);
    assert.ok(buttonByText(h.tree(), 'modelFetchedShowMatched'), '展开后切换按钮变成「仅看匹配」');
});

test('search looks across the whole fetched list and hides the toggle', () => {
    const h = formHarness(draft({ type: ChannelType.OpenAIModeration, discovered_models: [...MODERATION_MIXED] }));
    h.render();
    const input = filterInput(h.tree());
    assert.ok(input, '已拉取面板要有过滤输入框');
    input.props.onChange({ target: { value: 'gpt' } });
    h.render();
    assert.deepEqual(fetchedChips(h.tree()), ['gpt-realtime-mini', 'gpt-4o'],
        '搜索时在全部候选里找，不被默认筛选挡住');
    assert.equal(buttonByText(h.tree(), 'modelFetchedShowAll'), undefined);
    assert.equal(buttonByText(h.tree(), 'modelFetchedShowMatched'), undefined);
});

test('select-all only takes the currently visible candidates', () => {
    const h = formHarness(draft({
        type: ChannelType.OpenAIModeration,
        selected_models: ['sample-model'],
        discovered_models: [...MODERATION_MIXED],
    }));
    h.render();
    const selectAll = buttonByText(h.tree(), 'modelSelectAll');
    assert.ok(selectAll, '已拉取面板要有全选');
    selectAll.props.onClick();
    h.render();
    assert.deepEqual(h.props.formData.selected_models,
        ['sample-model', 'omni-moderation-latest', 'text-moderation-latest'],
        '全选只选当前可见的相关项');
});

test('a successful refresh collapses back to the matching-only view', async () => {
    const h = formHarness(draft({ type: ChannelType.OpenAIModeration, discovered_models: [...MODERATION_MIXED] }));
    h.render();
    buttonByText(h.tree(), 'modelFetchedShowAll').props.onClick();
    h.render();
    assert.equal(fetchedChips(h.tree()).length, 4, '先确认已展开');

    const refresh = buttonByText(h.tree(), 'modelRefresh');
    assert.ok(refresh, '手动刷新按钮要在');
    await refresh.props.onClick();
    assert.equal(h.fetchCalls.length, 1, '点一次刷新只发一次请求');
    h.fetchCalls[0].callbacks.onSuccess(['omni-moderation-2024-09-26', 'gpt-4o-mini', 'text-moderation-latest']);
    h.render();
    assert.deepEqual(fetchedChips(h.tree()), ['omni-moderation-2024-09-26', 'text-moderation-latest'],
        '刷新成功后回到只看新一批相关项');
    assert.ok(buttonByText(h.tree(), 'modelFetchedShowAll'), '切换按钮重新显示「查看全部」');
    assert.match(text(h.tree()), /modelFetchedSmartHint/);
});

test('switching channel type collapses the expanded fetched list', () => {
    const h = formHarness(draft({
        type: ChannelType.OpenAIModeration,
        discovered_models: ['omni-moderation-latest', 'gpt-6-luna', 'gpt-realtime-mini', 'gpt-4o'],
    }));
    h.render();
    assert.deepEqual(fetchedChips(h.tree()), ['omni-moderation-latest']);
    buttonByText(h.tree(), 'modelFetchedShowAll').props.onClick();
    h.render();
    assert.equal(fetchedChips(h.tree()).length, 4, '先确认已展开');

    h.props.formData = { ...h.props.formData, type: ChannelType.OpenAIDecisions };
    h.render();
    assert.deepEqual(fetchedChips(h.tree()), ['gpt-6-luna'], '换类型后回到只看匹配（type 8 只认 gpt-6-luna）');
    assert.ok(buttonByText(h.tree(), 'modelFetchedShowAll'), '展开状态已重置');
    assert.deepEqual(recommendedNames(h.tree()), ['gpt-6-luna'], '推荐胶囊跟着类型换');
});

test('no matching keyword shows every candidate instead of an empty list', () => {
    const h = formHarness(draft({ type: ChannelType.OpenAIModeration, discovered_models: ['relay-a', 'relay-b'] }));
    h.render();
    assert.deepEqual(fetchedChips(h.tree()), ['relay-a', 'relay-b'], '0 命中兜底显示全部候选');
    assert.equal(buttonByText(h.tree(), 'modelFetchedShowAll'), undefined);
    assert.equal(buttonByText(h.tree(), 'modelFetchedShowMatched'), undefined);
    assert.doesNotMatch(text(h.tree()), /modelFetchedSmartHint/);
});
