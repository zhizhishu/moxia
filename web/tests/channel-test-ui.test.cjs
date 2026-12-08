'use strict';

// Run from web/: node --test tests/channel-test-ui.test.cjs
// Exercise production React handlers with the lightweight hook harness used by
// the existing dialog tests. No browser, upstream calls, or extra dependencies.
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

const ChannelType = { OpenAIChat: 0, OpenAIResponse: 1, Anthropic: 2, Gemini: 3, OpenAIEmbedding: 5, CustomOpenAIChat: 6, SystemOne: 7 };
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
        proxy: false, auto_sync: false, match_regex: '', openai_chat_path: '', openai_models_path: '',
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
    const h = hooks(), writes = [];
    let tree, key;
    let respond = async () => ({ results: [{ success: true, duration_ms: 20 }] });
    const { ChannelTestDialog } = load('src/components/modules/channel/channel-test-dialog.tsx', {
        ...commonMocks, react: h.react,
        '@/api/endpoints/channel': { ChannelType },
        '@/api/endpoints/model': {
            useModelTest: () => ({ mutateAsync: async (request) => { writes.push(request); return respond(request); } }),
            useChannelTestIdentity: () => ({ data: { profile_name: 'fixture', codex: { user_agent: 'codex fixture' }, claude: { user_agent: 'claude fixture' }, generic: { user_agent: 'generic fixture' } } }),
        },
    });
    const props = { channel: initial, open: true, onOpenChange: noop };
    return {
        writes, props,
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

test('draft form exposes image choice, transmits selected endpoint/prompt/config only on click', () => {
    const h = formHarness(draft({ capabilities: ['embeddings'], openai_embeddings_path: '/custom/embeddings', openai_images_path: 'https://upstream.example/custom/images' }));
    h.render();
    assert.equal(h.selector().props.value, 'openai_chat');
    assert.ok(find(h.selector(), (node) => node.type === 'SelectItem' && text(node) === 'Image Generation').length);
    h.selector().props.onValueChange('openai_images_generations');
    h.render();
    assert.equal(h.selector().props.value, 'openai_images_generations');
    assert.match(text(h.tree()), /会真实生成1张图片并消耗额度/);
    assert.equal(h.writes.length, 0);
    h.button().props.onClick();
    const { request } = h.writes[0];
    assert.equal(request.endpoint, 'openai_images_generations');
    assert.equal(request.test_upstream_endpoint, true);
    assert.equal(request.prompt, 'a cute cat');
    assert.doesNotMatch(request.prompt, /算式|\+/);
    assert.equal(request.channel.openai_images_path, 'https://upstream.example/custom/images');
    assert.equal(request.channel.openai_embeddings_path, '/custom/embeddings');
    assert.deepEqual(request.channel.capabilities, ['embeddings']);
});

test('same-mounted form retains choice on ordinary edits but resets choice/results on type change', () => {
    const h = formHarness();
    h.render();
    h.selector().props.onValueChange('openai_images_generations');
    h.render();
    h.props.formData = { ...h.props.formData, name: 'renamed' };
    h.render();
    assert.equal(h.selector().props.value, 'openai_images_generations');
    h.button().props.onClick();
    h.writes[0].callbacks.onSuccess({ results: [{ success: true, response_preview: 'IMAGE_PREVIEW' }] });
    h.render();
    assert.match(text(h.tree()), /IMAGE_PREVIEW/);
    h.props.formData = { ...h.props.formData, type: 2 };
    h.render();
    assert.equal(h.selector().props.value, 'anthropic_messages');
    assert.doesNotMatch(text(h.tree()), /IMAGE_PREVIEW/);
    h.button().props.onClick();
    assert.equal(h.writes[1].request.endpoint, 'anthropic_messages');
    assert.match(h.writes[1].request.prompt, /算式/);
    h.setPending(true); h.render();
    assert.equal(h.selector().props.disabled, true);
    assert.ok(find(h.tree(), (node) => node.type === 'fieldset' && node.props.disabled).length);
});

test('custom image test uses the same-origin standard path while the saved field is still transmitted', () => {
    const h = formHarness(draft({ type: 6 }));
    h.render();
    // 默认接口（Custom）下不该出现图片接口说明。
    assert.doesNotMatch(text(h.tree()), /图片测试使用同源/);

    h.selector().props.onValueChange('openai_images_generations');
    h.render();
    // 图片接口走后端同源标准地址：留空也是这个走法，不再要求先填完整前缀。
    assert.match(text(h.tree()), /图片测试使用同源 \/v1\/images\/generations。/);
    assert.doesNotMatch(text(h.tree()), /图片测试需先填写完整的图片接口前缀/);
    assert.doesNotMatch(text(h.tree()), /留空不支持/);

    // 生产字段照旧原样传出去：地址推导在后端，前端不改写、也不追加 generations。
    const field = find(h.tree(), (node) => node.props?.id === 'channel-openai-images-path')[0];
    assert.equal(field.props.placeholder, 'https://upstream.example/v1/images');
    field.props.onChange({ target: { value: ' https://upstream.example/custom/images ' } });
    h.render();
    h.button().props.onClick();
    assert.equal(h.writes[0].request.endpoint, 'openai_images_generations');
    assert.equal(h.writes[0].request.channel.openai_images_path, 'https://upstream.example/custom/images');
});

test('dialog mixed tests send per-endpoint prompts and show sanitized image evidence', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.respond(async () => ({ results: [{ success: true, duration_ms: 20, upstream_path: 'https://upstream.example/v1/images/generations?token=private', response_preview: 'IMAGE_OK https://upstream.example/result.png token=private' }] }));
    h.render(); h.choice('Image Generation').props.onClick(); h.render();
    assert.equal(h.writes.length, 0);
    await h.run().props.onClick();
    h.render();
    const image = h.writes.find((request) => request.endpoint === 'openai_images_generations');
    const response = h.writes.find((request) => request.endpoint === 'openai_responses');
    assert.equal(image.prompt, 'a cute cat');
    assert.equal(image.stream, false);
    assert.match(response.prompt, /算式/);
    assert.equal(response.stream, true);
    assert.ok(h.writes.every((request) => request.test_upstream_endpoint === true));
    assert.match(text(h.tree()), /实际路径：\/v1\/images\/generations/);
    assert.match(text(h.tree()), /IMAGE_OK/);
    assert.doesNotMatch(text(h.tree()), /upstream\.example|private/);
});

test('same-mounted dialog keeps reopen choice but resets on type and id changes; selections lock during run', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.render(); h.choice('Responses').props.onClick(); h.choice('Image Generation').props.onClick(); h.render();
    await h.run().props.onClick(); h.render();
    assert.ok(find(h.tree(), (node) => node.type === 'TableRow').length > 0);
    h.props.open = false; h.render(); h.props.open = true; h.render();
    assert.equal(h.choice('Image Generation').props['aria-pressed'], true);
    h.props.channel = { ...h.props.channel, type: 2 }; h.render();
    assert.equal(h.choice('Claude Messages').props['aria-pressed'], true);
    assert.equal(h.choice('Image Generation').props['aria-pressed'], false);
    assert.equal(find(h.tree(), (node) => node.type === 'TableRow').length, 0);
    const running = h.run().props.onClick(); h.render();
    assert.equal(h.choice('Chat').props.disabled, true);
    assert.equal(h.choice('sample-model').props.disabled, true);
    await running;
    assert.equal(h.writes.at(-1).endpoint, 'anthropic_messages');
    h.props.channel = { ...h.props.channel, id: 2 }; h.render();
    assert.equal(find(h.tree(), (node) => node.type === 'TableRow').length, 0);
});

test('switching Responses channel to Claude uses Claude test identity and sends chosen endpoint', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.render(); h.choice('Responses').props.onClick(); h.choice('Claude Messages').props.onClick(); h.render();
    assert.match(text(h.tree()), /claude fixture/);
    assert.doesNotMatch(text(h.tree()), /codex fixture/);
    await h.run().props.onClick();
    assert.equal(h.writes[0].endpoint, 'anthropic_messages');
    assert.equal(h.writes[0].test_upstream_endpoint, true);
});

/* ------------------------------------------------------------------------- *
 * Track10 → Scheme A：端点由人选，模型名只用来**提示**
 *
 * reference/repos/new-api-learning/controller/channel-test.go:150-181：只要 endpointType
 * 不为空，就只发那个端点；只有没给端点时才按模型名推断。前端原来反过来——按模型名把
 * 审查 / 嵌入模型从对话端点「改投」到专用端点，等于偷偷换掉被测对象，还让界面上的
 * 勾选变成一句谎（#93 假红的根因）。
 *
 * 现在钉的是：内联测试与对话框都把人选的端点**原样发出去**；专用模型落在对话端点上
 * 时只弹一条琥珀色提示 + 一颗「改用 X 测这 N 个模型」的显式按钮，点了才改选择。
 * 计划与分组的纯函数判定由 lib 单测钉（planChannelTestJobs /
 * findChannelTestEndpointMismatches）。
 * ------------------------------------------------------------------------- */

// #93 的真实样本：一条 Responses 渠道里既有对话模型，也有审查模型。
const CHAT_MODEL = 'gpt-6-luna';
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

/* ---------------------- 内联测试（渠道编辑页） ---------------------- */

test('inline test sends the moderation model to the selected dialogue endpoint literally (Scheme A)', () => {
    const h = formHarness(draft({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    assert.equal(h.selector().props.value, 'openai_responses');
    h.button().props.onClick();
    assert.equal(h.writes.length, 1, '内联测试一次只发一个模型');
    const { request } = h.writes[0];
    // 🔴 Scheme A：人选的 Responses 原样发出，绝不按模型名偷偷改投 moderations。
    assert.equal(request.endpoint, 'openai_responses');
    assert.equal(request.model, MODERATION_MODEL);
    assert.equal(request.test_upstream_endpoint, true);
    assert.equal(request.stream, undefined, '对话端点不显式传 stream，由后端默认');
    // 审查不是图片端点：题面仍是算术题，图片尺寸/质量不许混进来。
    assert.match(request.prompt, /请只回答算式结果/);
    assert.equal(request.size, undefined);
    assert.equal(request.quality, undefined);
});

test('inline test sends an embedding model to the chosen chat endpoint and only locks explicit dedicated choices non-stream', () => {
    const h = formHarness(draft({ type: 0, model: EMBEDDING_MODEL, selected_models: [EMBEDDING_MODEL] }));
    h.render();
    assert.equal(h.selector().props.value, 'openai_chat');
    h.button().props.onClick();
    const { request } = h.writes[0];
    assert.equal(request.endpoint, 'openai_chat', '嵌入模型也照人选的 chat 端点发，不许改投');
    assert.equal(request.model, EMBEDDING_MODEL);
    assert.equal(request.stream, undefined, 'chat 端点不显式传 stream');
    assert.match(request.prompt, /请只回答算式结果/);

    // 四种对话端点 × 专用模型：端点一律原样发（保留人选的协议），也不显式传 stream。
    for (const endpoint of ['openai_chat', 'openai_responses', 'anthropic_messages', 'gemini_generate_content']) {
        for (const model of [MODERATION_MODEL, EMBEDDING_MODEL]) {
            const literal = formHarness(draft({ type: 1, model, selected_models: [model] }));
            literal.render();
            literal.selector().props.onValueChange(endpoint);
            literal.render();
            literal.button().props.onClick();
            assert.equal(literal.writes[0].request.endpoint, endpoint, `${endpoint} × ${model} 必须原样发`);
            assert.equal(literal.writes[0].request.model, model, `${endpoint} × ${model} 模型名不改`);
            assert.equal(literal.writes[0].request.stream, undefined, `${endpoint} 不显式传 stream（后端默认）`);
        }
    }

    // 人显式选专用端点时才锁非流式：嵌入 / 审查 / 决策都必须带 stream:false。
    const cases = [
        ['openai_embeddings', EMBEDDING_MODEL],
        ['openai_moderations', MODERATION_MODEL],
        ['openai_decisions', CHAT_MODEL],
        ['systemone', CHAT_MODEL],
    ];
    for (const [endpoint, model] of cases) {
        const explicit = formHarness(draft({ type: 0, model, selected_models: [model] }));
        explicit.render();
        explicit.selector().props.onValueChange(endpoint);
        explicit.render();
        explicit.button().props.onClick();
        assert.equal(explicit.writes[0].request.endpoint, endpoint, `${endpoint} 原样发`);
        assert.equal(explicit.writes[0].request.model, model, `${endpoint} 模型名不改`);
        assert.equal(explicit.writes[0].request.stream, false, `${endpoint} 必须显式 stream:false`);
        assert.match(explicit.writes[0].request.prompt, /请只回答算式结果/, `${endpoint} 题面仍是算术题`);
    }
});

test('inline test leaves an ordinary chat model on the selected dialogue endpoint untouched', () => {
    const h = formHarness(draft({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.button().props.onClick();
    const { request } = h.writes[0];
    // 只看第一个模型：gpt-6-luna 不是专用模型 → 端点原样
    assert.equal(request.endpoint, 'openai_responses');
    assert.equal(request.model, CHAT_MODEL);
    assert.equal(request.stream, undefined, '对话端点保持原语义：不显式传 stream，由后端默认');
    assert.match(request.prompt, /算式/);
});

test('inline test keeps the custom full-URL endpoint for a moderation model', () => {
    const h = formHarness(draft({ type: 6, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    assert.equal(h.selector().props.value, 'custom');
    h.button().props.onClick();
    const { request } = h.writes[0];
    // custom = 渠道自己配置的完整网址：人选的什么就发什么，不许按模型名改投。
    assert.equal(request.endpoint, 'custom');
    assert.equal(request.stream, undefined);
});

test('inline test respects an explicitly chosen dedicated endpoint instead of re-routing', () => {
    const h = formHarness(draft({ type: 0, model: CHAT_MODEL, selected_models: [CHAT_MODEL] }));
    h.render();
    h.selector().props.onValueChange('openai_decisions');
    h.render();
    assert.equal(h.selector().props.value, 'openai_decisions');
    h.button().props.onClick();
    const { request } = h.writes[0];
    assert.equal(request.endpoint, 'openai_decisions', '人选过的专用端点不许被二次改投');
    assert.equal(request.stream, false, '决策端点固定非流式，必须显式 false');
});

test('inline test pins stream:false for non-stream endpoints and never for streaming image', () => {
    const image = formHarness(draft({ type: 1 }));
    image.render();
    image.selector().props.onValueChange('openai_images_generations');
    image.render();
    image.button().props.onClick();
    assert.equal(image.writes[0].request.endpoint, 'openai_images_generations');
    assert.equal(image.writes[0].request.stream, false, '非流式出图：后端写死 stream := false，请求也别留空');
    assert.equal(image.writes[0].request.prompt, 'a cute cat');

    const streamImage = formHarness(draft({ type: 1 }));
    streamImage.render();
    streamImage.selector().props.onValueChange('openai_images_generations_stream');
    streamImage.render();
    streamImage.button().props.onClick();
    assert.equal(streamImage.writes[0].request.endpoint, 'openai_images_generations_stream');
    // 流式出图是真的流：true 或留空交给后端都行，但绝不能被「非流式」判定误伤成 false。
    assert.notEqual(streamImage.writes[0].request.stream, false, '流式出图端点不许被非流式 helper 误伤');
    assert.equal(streamImage.writes[0].request.prompt, 'a cute cat');
});

test('inline test still reports missing fields before sending anything', () => {
    const cases = [
        ['no key', draft({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL], keys: [] })],
        ['no base url', draft({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL], base_urls: [{ url: '', delay: 0 }] })],
        ['no model', draft({ type: 1, model: '', custom_model: '', selected_models: [] })],
    ];
    for (const [label, initial] of cases) {
        const h = formHarness(initial);
        h.render();
        h.button().props.onClick();
        assert.equal(h.writes.length, 0, `${label}: 缺字段时一个请求都不许发`);
        assert.deepEqual(
            h.toasts.map((call) => [call.kind, call.message]),
            [['error', 'testNeedFields']],
            `${label}: 仍要先报缺字段`,
        );
    }
});

/* ---------------------- 对话框（多端点 × 多模型） ---------------------- */

test('dialog sends dedicated models to the selected dialogue endpoint and warns (Scheme A)', async () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.respond(async () => ({ results: [{ success: true, duration_ms: 20, upstream_path: 'https://upstream.example/v1/responses?token=private' }] }));
    h.render();
    // #93 原样：默认只选第一个（对话）模型
    assert.equal(h.choice(CHAT_MODEL).props['aria-pressed'], true);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], false);
    // 全选是 ui Button（不是胶囊），走单独的 selectAll 契约。
    h.selectAll().props.onClick();
    h.render();
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], true);

    // 只提示、不改路由：点名模型 + 说清会被发到当前对话接口且可能被上游拒，且不是渠道坏了。
    assert.match(text(h.tree()), /下列专用模型仍会被发到当前对话接口，可能被上游拒绝（这不代表渠道坏了）/);
    assert.match(text(h.tree()), /它们的专用接口是 OpenAI Moderation（\/v1\/moderations）。/);
    assert.ok(h.mismatchSwitch(), '提示里必须有一颗显式切换按钮');
    assert.match(text(h.mismatchSwitch()), /^改用 OpenAI Moderation 测这 1 个模型$/);

    await h.run().props.onClick();
    h.render();

    // 🔴 直接运行：两条都发 openai_responses（没有偷偷改投）。
    assert.equal(h.writes.length, 2, '两个模型各一发');
    assert.ok(h.writes.every((request) => request.endpoint === 'openai_responses'), '专用模型绝不许被改投');
    assert.ok(jobWrite(h.writes, 'openai_responses', MODERATION_MODEL), '审查模型照人选的 Responses 发');
    assert.ok(h.writes.every((request) => request.stream === true), 'Responses 渠道恒流式');
    assert.match(jobWrite(h.writes, 'openai_responses', MODERATION_MODEL).prompt, /算式/);

    // 结果表如实显示真正发过的组合（Responses × 两个模型），路径已脱敏。
    const rows = rowTexts(h.tree());
    assert.ok(rows.some((row) => row.includes('Responses') && row.includes(MODERATION_MODEL)), '结果表要如实显示 Responses × 审查模型');
    assert.ok(rows.some((row) => row.includes('Responses') && row.includes(CHAT_MODEL)));
    assert.match(text(h.tree()), /实际路径：\/v1\/responses/);
    assert.doesNotMatch(text(h.tree()), /upstream\.example|private/);
    assert.match(text(h.tree()), /测试选中（2 组端点/);
});

test('dialog stream lock follows the selected endpoint, not an inferred one (Scheme A)', () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.choice(CHAT_MODEL).props.onClick();        // 取消对话模型
    h.choice(MODERATION_MODEL).props.onClick();  // 只留审查模型
    h.render();
    // 勾的还是 Responses（恒流式）：开关必须按它算，不许因为“模型像审查”就改成关。
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    const toggle = h.streamSwitch();
    assert.equal(toggle.props.checked, true, '锁的判据是勾选的 Responses，不是推断出来的 moderations');
    assert.equal(toggle.props.disabled, true, 'Responses 恒流式：开关仍锁死');
    assert.match(text(h.tree()), /responses 恒流式返回，不能关闭/);
    assert.doesNotMatch(text(h.tree()), /仅支持非流式返回/, '没选专用端点就不许宣称非流式');
    // 提示同时在：审查模型确实会被发到 responses 上。
    assert.match(text(h.tree()), /可能被上游拒绝/);
    // 身份按选中的 Responses 算（codex），不会只剩 generic。
    assert.match(text(h.tree()), /codex fixture/);
    assert.match(text(h.tree()), /测试选中（1 组端点/);
});

test('dialog mismatch switch narrows endpoints and models without sending anything until run', async () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.selectAll().props.onClick();
    h.render();
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], true);

    const button = h.mismatchSwitch();
    assert.ok(button, '提示里必须有一颗显式切换按钮');
    assert.equal(button.props.disabled, false);
    button.props.onClick();
    assert.equal(h.writes.length, 0, '点切换按钮本身不许发任何请求');
    h.render();

    // 一键切换：端点只剩 openai_moderations，模型只剩 omni-moderation-latest。
    assert.equal(h.choice('OpenAI Moderation').props['aria-pressed'], true);
    assert.equal(h.choice('Responses').props['aria-pressed'], false);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], true);
    assert.equal(h.choice(CHAT_MODEL).props['aria-pressed'], false);
    // 换完就不再是不匹配（提示消失），流式开关按 moderations 锁死为关。
    assert.doesNotMatch(text(h.tree()), /可能被上游拒绝/);
    const toggle = h.streamSwitch();
    assert.equal(toggle.props.checked, false, '审查端点恒非流式：开关显示关');
    assert.equal(toggle.props.disabled, true, '没有可控端点：开关禁用');
    assert.match(text(h.tree()), /审查接口仅支持非流式返回，已自动关闭流式/);
    assert.match(text(h.tree()), /测试选中（1 组端点/);

    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1, '切完只有 1 组端点×模型');
    assert.equal(h.writes[0].endpoint, 'openai_moderations');
    assert.deepEqual(requestModels(h.writes[0]), [MODERATION_MODEL]);
    assert.equal(h.writes[0].stream, false, '审查端点必须 stream:false');
});

test('dialog locks each dedicated non-stream endpoint to stream:false on Responses and Anthropic channels', async () => {
    const channels = [
        { type: 1, defaultLabel: 'Responses' },
        { type: 2, defaultLabel: 'Claude Messages' },
    ];
    for (const { type, defaultLabel } of channels) {
        for (const label of ['Embeddings', 'OpenAI Decisions', 'OpenAI Moderation', 'SystemOne']) {
            const h = dialogHarness(savedChannel({ type }));
            h.render();
            h.choice(defaultLabel).props.onClick(); // 关掉默认对话端点，只留这一个专用端点
            h.choice(label).props.onClick();
            h.render();
            const toggle = h.streamSwitch();
            assert.equal(toggle.props.checked, false, `${label} @ type ${type} 开关应显示关`);
            assert.equal(toggle.props.disabled, true, `${label} @ type ${type} 开关应禁用`);
            // 纯非流式说明：必须含「非流式」，且不许出现「真开真关」这句谎。
            assert.match(text(h.tree()), /仅支持非流式返回，已自动关闭流式/, `${label} @ type ${type} 说明要如实`);
            assert.doesNotMatch(text(h.tree()), /真开真关/, `${label} @ type ${type} 不许说可控`);
            await h.run().props.onClick();
            h.render();
            assert.equal(h.writes.length, 1, `${label} @ type ${type} 只发一发`);
            assert.equal(h.writes[0].stream, false, `${label} @ type ${type} 每次请求都要 stream:false`);
        }
    }
});

test('dialog keeps the streaming image endpoint a real stream job and does not lock it off', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.render();
    h.choice('Responses').props.onClick();
    h.choice('Streaming Image Generation').props.onClick();
    h.render();
    // 真正的流式端点：开关不能显示成「关」，否则和实际发出去的 stream:true 相反。
    assert.equal(h.streamSwitch().props.checked, true, '流式出图必须显示为流式');
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].endpoint, 'openai_images_generations_stream');
    assert.equal(h.writes[0].stream, true, '流式出图必须真发 stream:true');
    assert.equal(h.writes[0].prompt, 'a cute cat');
});

test('dialog keeps the stream switch usable when a controllable chat endpoint is mixed in', async () => {
    const h = dialogHarness(savedChannel({ type: 0 }));
    h.render();
    // 默认 Chat（可控）+ Embeddings（固定非流式）
    h.choice('Embeddings').props.onClick();
    h.render();
    assert.equal(h.streamSwitch().props.disabled, false, '混有可控端点时开关要能按');
    h.toggleStream(false);
    h.render();
    assert.equal(h.streamSwitch().props.checked, false);
    await h.run().props.onClick();
    h.render();
    const chatOff = jobWrite(h.writes, 'openai_chat', 'sample-model');
    const embeddingJob = jobWrite(h.writes, 'openai_embeddings', 'sample-model');
    assert.ok(chatOff && embeddingJob, '两个端点各一发');
    assert.equal(chatOff.stream, false, 'chat 端点真关');
    assert.equal(embeddingJob.stream, false, '嵌入端点无论如何都非流式');

    // 开回去再跑一轮：chat 真开，嵌入仍是 false。
    h.toggleStream(true);
    h.render();
    await h.run().props.onClick();
    h.render();
    const chats = h.writes.filter((request) => request.endpoint === 'openai_chat');
    const embeddings = h.writes.filter((request) => request.endpoint === 'openai_embeddings');
    assert.equal(chats.at(-1).stream, true, 'chat 端点真开');
    assert.equal(embeddings.at(-1).stream, false, '嵌入端点仍是 false');
});

test('dialog summary mode (repeat 2) lists the really requested endpoint and preserves repeat semantics', async () => {
    const h = dialogHarness(savedChannel({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    h.repeatInput().props.onChange({ target: { value: '2' } });
    h.render();
    // 重复次数旁的总数按真实组合算：1 组 × 2 轮 = 2 次请求（不是勾选数 × 轮次）。
    assert.match(text(h.tree()), /共 2 次请求/);
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 2, '重复 2 次 = 2 个请求');
    // 照人选的 Responses 发，不因模型像审查而改投；汇总模式仍不逐条写审计日志。
    assert.ok(h.writes.every((request) => request.endpoint === 'openai_responses'));
    assert.ok(h.writes.every((request) => request.stream === true), 'Responses 渠道恒流式');
    assert.ok(h.writes.every((request) => request.audit_log === false), '汇总模式不逐条写审计日志');
    const rows = rowTexts(h.tree());
    const responseRows = rows.filter((row) => row.includes('Responses'));
    assert.equal(responseRows.length, 1, '汇总行显示真实端点（一个模型就一行）');
});

test('dialog sends two jobs and keeps the warning when Responses and Moderation are both checked', async () => {
    // Scheme A：两条都要发（Responses 上那条是真实风险），绝不合并/去重/改投。
    const h = dialogHarness(savedChannel({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    h.choice('OpenAI Moderation').props.onClick();
    h.render();
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    assert.equal(h.choice('OpenAI Moderation').props['aria-pressed'], true);
    // 审查模型仍会被发到 responses 上 → 照样提示。
    assert.match(text(h.tree()), /可能被上游拒绝/);
    assert.match(text(h.tree()), /测试选中（2 组端点/);
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 2, '两个端点各一发');
    const responses = jobWrite(h.writes, 'openai_responses', MODERATION_MODEL);
    const moderations = jobWrite(h.writes, 'openai_moderations', MODERATION_MODEL);
    assert.ok(responses, 'Responses 那一发必须真的发出去');
    assert.ok(moderations, '显式选的 Moderation 也发');
    assert.equal(responses.stream, true);
    assert.equal(moderations.stream, false, '审查端点恒非流式');
    // 混测说明：固定流 + 专用非流接口。
    assert.match(text(h.tree()), /专用非流接口（图片 \/ Embeddings \/ 审查 \/ 决策）自动非流式/);
    const rows = rowTexts(h.tree());
    assert.ok(rows.some((row) => row.includes('Responses') && row.includes(MODERATION_MODEL)));
    assert.ok(rows.some((row) => row.includes('OpenAI Moderation') && row.includes(MODERATION_MODEL)));
});

test('dialog keeps the embedding model on the selected Responses endpoint and warns with an Embeddings switch', async () => {
    const h = dialogHarness(savedChannel({ type: 1, model: EMBEDDING_MODEL, selected_models: [EMBEDDING_MODEL] }));
    h.render();
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    // 勾的是 Responses（恒流式）：开关按勾选端点显示为开、锁死；不因模型像嵌入就改成关。
    const toggle = h.streamSwitch();
    assert.equal(toggle.props.checked, true, '锁的判据是勾选的 Responses');
    assert.equal(toggle.props.disabled, true);
    assert.match(text(h.tree()), /responses 恒流式返回，不能关闭/);
    // 提示按嵌入端点分组，带真实路径与一键切换按钮。
    assert.match(text(h.tree()), /它们的专用接口是 Embeddings（\/v1\/embeddings）。/);
    assert.match(text(h.mismatchSwitch()), /^改用 Embeddings 测这 1 个模型$/);
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].endpoint, 'openai_responses', '不许把嵌入模型偷偷改投到 /v1/embeddings');
    assert.equal(h.writes[0].stream, true);
    assert.match(jobWrite(h.writes, 'openai_responses', EMBEDDING_MODEL).prompt, /算式/);
    assert.ok(rowTexts(h.tree()).some((row) => row.includes('Responses') && row.includes(EMBEDDING_MODEL)));
});

test('dialog keeps Claude and Gemini dialogue endpoints literal for dedicated models', async () => {
    // Scheme A：四种对话端点都照人选的发；不配流式锁的渠道（gemini）也不能被误伤成非流式。
    for (const { type, label, endpoint } of [
        { type: 2, label: 'Claude Messages', endpoint: 'anthropic_messages' },
        { type: 3, label: 'Gemini', endpoint: 'gemini_generate_content' },
    ]) {
        const h = dialogHarness(savedChannel({ type, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
        h.render();
        assert.equal(h.choice(label).props['aria-pressed'], true, `type ${type} 默认勾的就是对话端点`);
        assert.match(text(h.tree()), /可能被上游拒绝/, `type ${type} 必须提示`);
        await h.run().props.onClick();
        h.render();
        assert.equal(h.writes.length, 1, `type ${type} 只发一发`);
        assert.equal(h.writes[0].endpoint, endpoint, `type ${type} 的对话端点必须原样发`);
        assert.equal(h.writes[0].stream, true, `type ${type} 恒流式（claude cloak=auto / gemini 默认开）`);
    }
});

/**
 * 390px 只能静态看树/class，**不许**冒充浏览器实测。
 *
 * 四件事在这里守着：
 *   1. 对话框里不许出现放不进 390px 的固定像素宽度（对话框本身是 100vw-1rem）；
 *   2. 不匹配提示（琥珀色）必须能收缩 + 换行：它点名了哪些模型会被发到当前对话接口上，
 *      一旦 nowrap 就会把整个对话框顶出屏，手机上等于没有提示；
 *   3. 一键切换按钮用的是 shared Button，基样式带 overflow-hidden whitespace-nowrap 与固定
 *      高度，必须自己覆盖成 h-auto + whitespace-normal，否则长端点名会被裁掉而不是换行；
 *   4. 长厂商模型名 / 长单 token 模型在提示里和在模型胶囊行里都不许把宽度顶死。
 */
test('390px layout: no oversized fixed widths; mismatch alert and switch button can shrink and wrap', () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${LONG_EMBEDDING_MODEL},${LONG_SINGLE_TOKEN_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, LONG_EMBEDDING_MODEL, LONG_SINGLE_TOKEN_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.selectAll().props.onClick();
    h.render();

    const fixedWidths = [];
    for (const node of find(h.tree(), () => true)) {
        const cls = String(node.props?.className ?? '');
        for (const match of cls.matchAll(/(?:^|\s)(?:min-)?w-\[(\d+)px\]/g)) fixedWidths.push([Number(match[1]), cls]);
    }
    for (const [width, cls] of fixedWidths) {
        assert.ok(width <= 374, `固定宽度 ${width}px 放不进 390px 屏（对话框 100vw-1rem）：${cls}`);
    }

    // 琥珀色提醒容器**自己**必须带全 min-w-0 / max-w-full / break-words。
    // 不能只靠下面的 assertShrinkable：它只要求「祖先链里有人写了这三个 token 之一」，
    // 而标题 / 分组行 / 模型名三个子节点各自都带 break-words，所以「根本身漏写 break-words」
    // 这种回归照样能通过。这里直接找出那个容器并把三个 token 钉死在它自己的 class 上。
    const amberContainers = find(h.tree(), (node) => {
        const cls = String(node.props?.className ?? '');
        return /\bbg-amber-500\/10\b/.test(cls) && /\bborder-amber-500\/40\b/.test(cls);
    });
    assert.equal(amberContainers.length, 1, '琥珀色不匹配提醒容器必须唯一（就是运行键上方那一块）');
    const amberRoot = amberContainers[0];
    const amberClass = String(amberRoot.props.className);
    assert.match(amberClass, /\bborder-amber-500\/40\b/, '找错了节点：它必须是琥珀色提醒容器');
    assert.match(text(amberRoot), /可能被上游拒绝/, '找错了节点：容器里要有那句「可能被上游拒绝」说明');
    for (const token of ['min-w-0', 'max-w-full', 'break-words']) {
        assert.ok(
            new RegExp(`(^|\\s)${token}(\\s|$)`).test(amberClass),
            `琥珀色提醒容器自身必须声明 ${token}（实际：${amberClass}）`,
        );
    }
    assert.doesNotMatch(amberClass, /\bwhitespace-nowrap\b/, '提醒容器自己不许 nowrap');
    // 两个分组的一键切换按钮都必须在这块容器内部（提示与按钮同属一个可收缩的盒子）。
    assert.equal(
        find(amberRoot, (node) => node.type === 'Button' && text(node).startsWith('改用')).length,
        2,
        '两个分组的一键切换按钮必须都在提醒容器内',
    );

    // 不匹配提示本身（标题 + 分组行 + 模型名）必须能收缩换行。
    assertShrinkable(collectLeaves(h.tree(), (node) => /可能被上游拒绝/.test(text(node))), '不匹配提示标题');
    assertShrinkable(collectLeaves(h.tree(), (node) => /它们的专用接口是/.test(text(node))), '不匹配提示分组行');
    assertShrinkable(
        collectLeaves(h.tree(), (node) => text(node) === LONG_EMBEDDING_MODEL),
        '提示里的长模型名',
    );

    // 一键切换按钮：基样式是 overflow-hidden + whitespace-nowrap + 固定高度，必须被显式覆盖。
    const switchButtons = h.mismatchSwitches();
    assert.equal(switchButtons.length, 2, '两个不匹配分组各一颗切换按钮');
    for (const button of switchButtons) {
        const cls = String(button.props.className);
        assert.match(cls, /\bwhitespace-normal\b/, '按钮必须覆盖基样式的 whitespace-nowrap');
        assert.match(cls, /\bh-auto\b/, '按钮必须覆盖基样式的固定高度（h-8 / h-9）');
        assert.match(cls, /\bbreak-words\b/, '按钮文字要能断行');
        assert.doesNotMatch(cls, /\bwhitespace-nowrap\b/, '按钮自己不许声明 nowrap');
        assertShrinkable([{ node: button, chain: [cls] }], '一键切换按钮');
    }

    // 模型胶囊行：必须能换行，胶囊自己不许 nowrap（长名字不许把行顶宽）。
    const pillRow = find(h.tree(), (node) => /\bmax-h-40\b/.test(String(node.props?.className ?? '')))[0];
    assert.ok(pillRow, '模型胶囊行必须存在');
    assert.match(String(pillRow.props.className), /\bflex-wrap\b/, '模型胶囊行必须能换行');
    const longPill = h.choice(LONG_EMBEDDING_MODEL);
    assert.ok(longPill, '长厂商模型也是可选胶囊');
    assert.doesNotMatch(String(longPill.props.className), /\bwhitespace-nowrap\b/, '模型胶囊不许 nowrap');

    // 审查 D4：上面这些只保证「整颗胶囊能换行」，断不了胶囊内部的单 token。
    // 长单 token 的胶囊必须自己就 min-w-0 + max-w-full + 明确 anywhere 断词。
    assert.ok(LONG_SINGLE_TOKEN_MODEL.length >= 100, 'fixture 必须含 >=100 字符的长 token');
    assert.doesNotMatch(LONG_SINGLE_TOKEN_MODEL, /[-/\s]/, 'fixture 必须没有 - / 空白可供自然断行');
    assertSelfBreakable(h.choice(LONG_SINGLE_TOKEN_MODEL), '长单 token 模型胶囊');
    // 提示里的模型名同样不能只靠父容器：它自己就要能任意断词。
    for (const { node } of collectLeaves(h.tree(), (node) => text(node) === LONG_EMBEDDING_MODEL)) {
        assertSelfBreakable(node, '长厂商模型（提示里的 li / 模型胶囊）');
    }
});
