'use strict';

// Shared harness for the channel-test UI suites: production React handlers with the
// lightweight hook harness used by the existing dialog tests. No browser, upstream
// calls, or extra dependencies. Imported by channel-test-ui / -dialog / -decisions.
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const ChannelType = { OpenAIChat: 0, OpenAIResponse: 1, Anthropic: 2, Gemini: 3, OpenAIEmbedding: 5, CustomOpenAIChat: 6, SystemOne: 7, OpenAIDecisions: 8, OpenAIModeration: 9 };
const aliases = load('src/lib/model-aliases.ts');
const helpers = load('src/lib/channel-test.ts', { '@/api/endpoints/channel': { ChannelType } });
const capabilities = load('src/lib/channel-capabilities.ts');
// 渠道表单现在内含「绑定方案」多选（AccessPlansField → @/api/endpoints/access-plan），
// channel-plan-utils 又会转出 api 层的 normalizePlanIds：两个别名都要喂替身。
const apiChannelTypes = load('src/api/endpoints/channel/hooks/types.ts');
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
        reset() { slots = []; },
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
    const h = hooks(), writes = [], toasts = [];
    let pending = false, tree;
    // 内联测试的「缺字段先报」是靠 toast 表达的：把调用记下来，不能只断言
    // 「没发请求」——那样 toast 被删掉也不会红。
    const record = (kind) => (message, options) => toasts.push({ kind, message, options });
    const { ChannelForm } = load('src/components/modules/channel/Form.tsx', {
        ...commonMocks,
        react: h.react,
        '@/components/common/Toast': { toast: { success: record('success'), error: record('error'), warning: record('warning') } },
        '@/api/endpoints/channel': {
            ChannelType, KeySelectStrategy: { CostBalanced: 0, Sticky: 1 },
            useChannelList: (options) => { assert.deepEqual(options, { enabled: false }); return {}; },
            useFetchModel: () => ({ isPending: false, mutate: noop }),
            useTestChannelConfig: () => ({ isPending: pending, mutate: (request, callbacks) => writes.push({ request, callbacks }) }),
            useTestChannelProxy: () => ({ isPending: false, mutate: noop }),
            useChannelRPMs: () => ({ data: undefined }),
            channelRPMOf: () => 0,
        },
        '@/api/endpoints/fingerprint-profile': { useFingerprintProfileList: () => ({ data: [{ id: 1, name: 'fixture' }] }) },
        '../navbar/nav-store': { useNavStore: (select) => select({ setActiveItem: noop }) },
        './audit/ModelChipDots': { ...widgets('ModelAuditChipDot ModelAuditChipExpand ModelAuditChipToolbar'), useModelAuditChips: () => [], filterAuditChips: (items) => items },
    });
    const props = {
        formData: initial, onFormDataChange(next) { props.formData = typeof next === 'function' ? next(props.formData) : next; },
        onSubmit: noop, isPending: false, submitText: 'save', pendingText: 'saving',
    };
    return {
        writes, toasts, props,
        render() { tree = h.render(() => ChannelForm(props)); return tree; },
        setPending(value) { pending = value; },
        selector: () => find(tree, (node) => node.type === 'Select' && find(node, (child) => child.props?.id === 'channel-test-endpoint').length > 0)[0],
        button: () => find(tree, (node) => node.type === 'Button' && text(node) === 'modelTest')[0],
        tree: () => tree,
    };
}
function savedChannel(overrides = {}) {
    return { ...draft(), id: 1, cloak: { mode: 'auto', profile_id: 1 }, ...overrides };
}
function dialogHarness(initial = savedChannel()) {
    const h = hooks(), writes = [], toasts = [];
    const record = (kind) => (message) => toasts.push({ kind, message });
    let tree, key;
    let respond = async () => ({ results: [{ success: true, duration_ms: 20 }] });
    const { ChannelTestDialog } = load('src/components/modules/channel/channel-test-dialog.tsx', {
        ...commonMocks, react: h.react,
        '@/components/common/Toast': { toast: { success: record('success'), error: record('error'), warning: record('warning') } },
        '@/api/endpoints/channel': { ChannelType },
        '@/api/endpoints/model': {
            useModelTest: () => ({ mutateAsync: async (request) => { writes.push(request); return respond(request); } }),
            useChannelTestIdentity: () => ({ data: { profile_name: 'fixture', codex: { user_agent: 'codex fixture' }, claude: { user_agent: 'claude fixture' }, generic: { user_agent: 'generic fixture' } } }),
        },
    });
    const props = { channel: initial, open: true, onOpenChange: noop };
    return {
        writes, toasts, props,
        respond(fn) { respond = fn; },
        render() {
            const child = ChannelTestDialog(props);
            if (child.key !== key) { h.reset(); key = child.key; }
            tree = h.render(() => child.type(child.props));
            return tree;
        },
        // 端点 / 模型胶囊（原生 <button>）。全选按钮是 ui Button（大写组件名），
        // 不许混进这里：两者同名会指向不同的节点类型，单独给 selectAll()。
        choice: (label) => find(tree, (node) => node.type === 'button' && text(node) === label)[0],
        selectAll: () => find(tree, (node) => (node.type === 'Button' || node.type === 'button') && /^全(不)?选$/.test(text(node)))[0],
        run: () => find(tree, (node) => node.type === 'Button' && text(node).startsWith('测试选中'))[0],
        // Scheme A 的不匹配提示里那颗显式切换按钮（ui Button，文字以「改用」开头）。
        mismatchSwitches: () => find(tree, (node) => node.type === 'Button' && text(node).startsWith('改用')),
        mismatchSwitch: () => find(tree, (node) => node.type === 'Button' && text(node).startsWith('改用'))[0],
        // 流式开关：实现可能用 onCheckedChange 或原生 onChange，两个都接。
        streamSwitch: () => find(tree, (node) => node.type === 'Switch')[0],
        toggleStream(value) {
            const node = find(tree, (child) => child.type === 'Switch')[0];
            const handler = node?.props?.onCheckedChange ?? node?.props?.onChange;
            assert.equal(typeof handler, 'function', '流式开关必须可切换（onCheckedChange 或 onChange）');
            handler(value);
        },
        repeatInput: () => find(tree, (node) => node.type === 'Input' && node.props?.type === 'number')[0],
        tree: () => tree,
    };
}


// #93 的真实样本：一条 Responses 渠道里既有普通对话模型，也有审查模型；gpt-6-luna 在 Decisions 用例里显式写。
const CHAT_MODEL = 'gpt-5.5';
const MODERATION_MODEL = 'omni-moderation-latest';
const EMBEDDING_MODEL = 'text-embedding-3-small';
// 长厂商前缀 + 长别名：390px 下最容易被撑破的一类模型名。
const LONG_EMBEDDING_MODEL = 'openai/text-embedding-3-small-enterprise-alias-very-long-name';
// 单 token、≥100 字符、没有 `-` `/` 空白：flex-wrap 只能把整颗胶囊换行，break-words
// 也断不了它——只有 break-all / anywhere 才不会在 390px 上横向溢出。
const LONG_SINGLE_TOKEN_MODEL = `moxia${'longtoken'.repeat(12)}model`;

const requestModels = (request) => request.models ?? (request.model ? [request.model] : []);
/** 找「这个端点 × 这个模型」的那一发请求。对话框可能用 model 也可能用 models[]。 */
const jobWrite = (writes, endpoint, model) =>
    writes.find((request) => request.endpoint === endpoint && requestModels(request).includes(model));
const rowTexts = (tree) => find(tree, (node) => node.type === 'TableRow').map((row) => text(row));
/** 可收缩 / 可断行的 class token（手机上不许把容器顶宽）。 */
const WRAP_TOKENS = /\b(min-w-0|max-w-full|break-words|break-all|whitespace-pre-wrap|flex-wrap)\b/;
/** 「任意位置断词」的 class token（break-words 不够：它不会断无分隔符的长单 token）。 */
const ANYWHERE_BREAK = /\b(break-all|break-anywhere|overflow-wrap-anywhere)\b|overflow-wrap:\s*anywhere|word-break:\s*break-all/;

/**
 * 收集「最内层」命中的节点，并带回从根到它的 className 链。
 *
 * 为什么不用 find + 二次包含判断：父容器的 text 也含同样的字，得筛掉祖先；而
 * children 可能是数组里套数组（.map 返回值嵌套），单独写 contains 很容易漏走
 * 嵌套数组这一层。这里一次性递归完（数组/嵌套数组都走），命中后只保留不再包含
 * 其它命中的那一层。
 */
function collectLeaves(node, predicate, chain = [], out = []) {
    if (Array.isArray(node)) {
        for (const child of node) collectLeaves(child, predicate, chain, out);
        return out;
    }
    if (!node || typeof node !== 'object') return out;
    const own = [...chain, String(node.props?.className ?? '')];
    const before = out.length;
    collectLeaves(node.props?.children, predicate, own, out);
    // 子节点里已经有命中：这一层只是把同样的文字包起来的容器，不算「提示本身」。
    if (out.length === before && predicate(node)) out.push({ node, chain: own });
    return out;
}
/** 任一命中节点的 class 链必须真的能收缩/断行，且文字自身不许 nowrap。 */
function assertShrinkable(entries, label) {
    assert.ok(entries.length > 0, `${label}：节点必须存在`);
    for (const { node, chain } of entries) {
        const own = String(node.props?.className ?? '');
        assert.doesNotMatch(own, /\bwhitespace-nowrap\b/, `${label}：不许 nowrap（${own}）`);
        assert.ok(
            chain.some((cls) => WRAP_TOKENS.test(cls)),
            `${label}：容器链里必须有人声明可收缩/断行（${chain.join(' | ')}）`,
        );
    }
}

/**
 * 「自身」就能断词：不能只靠祖先 flex-wrap——父容器换行只能把整颗胶囊挪到下一行，
 * 胶囊内部那个 ≥100 字符的单 token 照样横向溢出。所以三个约束必须写在它自己的 class 上。
 */
function assertSelfBreakable(node, label) {
    assert.ok(node, `${label}：节点必须存在`);
    const own = String(node.props?.className ?? '');
    assert.match(own, /\bmin-w-0\b/, `${label}：自身要允许收缩（${own}）`);
    assert.match(own, /\bmax-w-full\b/, `${label}：自身要被宽度夹住（${own}）`);
    assert.ok(ANYWHERE_BREAK.test(own), `${label}：自身要能任意位置断词（break-all / anywhere），flex-wrap 断不了单 token（${own}）`);
    assert.doesNotMatch(own, /\bwhitespace-nowrap\b/, `${label}：不许 nowrap（${own}）`);
}


module.exports = {
    assert, ChannelType, aliases, helpers, capabilities, apiChannelTypes, widgets, noop,
    find, text, hooks, commonMocks, draft, formHarness, savedChannel, dialogHarness,
    CHAT_MODEL, MODERATION_MODEL, EMBEDDING_MODEL, LONG_EMBEDDING_MODEL, LONG_SINGLE_TOKEN_MODEL,
    requestModels, jobWrite, rowTexts, WRAP_TOKENS, ANYWHERE_BREAK,
    collectLeaves, assertShrinkable, assertSelfBreakable,
};
