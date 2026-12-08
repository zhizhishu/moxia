'use strict';

const test = require('node:test');
const assert = require('node:assert');
const { load } = require('./load-typescript.cjs');

// load-typescript.cjs 只解析相对导入，`@/` 别名要在这里喂替身。枚举值与
// src/api/endpoints/channel.ts:13-21 的真实定义逐一对齐（改那边必须同步改这里）。
const ChannelType = {
    OpenAIChat: 0,
    OpenAIResponse: 1,
    Anthropic: 2,
    Gemini: 3,
    // 4 = 退役的 Volcengine（火山那条线已砍掉），编号永久空着。
    OpenAIEmbedding: 5,
    CustomOpenAIChat: 6,
    SystemOne: 7,
};

const { defaultModelTestEndpointForChannel, shouldForceChannelTestStream, channelTestIdentityFor, makeModelTestPrompt, channelTypeForTestEndpoint, channelTestUpstreamPath, isImageTestEndpoint, isStreamImageTestEndpoint, isAuditTestEndpoint, isEmbeddingTestEndpoint, isNonStreamOnlyTestEndpoint, inferredDedicatedEndpointForModel, planChannelTestJobs, findChannelTestEndpointMismatches, MODEL_TEST_ENDPOINTS, MODEL_TEST_ENDPOINT_LABELS } =
    load('src/lib/channel-test.ts', {
        '@/api/endpoints/channel': { ChannelType },
        // 用真实语义的迷你替身：gpt-5.5 / [1m] / context-1m 命中。
        './model-aliases': { isStreamRequiredModel: (m) => /^gpt-5\.5(?:$|[-_:])/i.test((m || '').trim()) || /\[1m\]|context-1m/i.test(m || '') },
    });

/**
 * 渠道测试的默认端点必须对上该渠道的**真实出站协议**。
 *
 * 事故面（历史）：出站固定是 /responses 的渠道如果落进 default 分支按
 * openai_chat 测，测的就是这条渠道永远不会走的路径——测出来的绿是假的。
 *
 * 这类"测了一条不存在的路"的假绿比红更危险：它把问题藏起来。
 */

test('各渠道类型对上的端点与实际出站一致', () => {
    const cases = [
        [ChannelType.OpenAIChat, 'openai_chat'],
        [ChannelType.OpenAIResponse, 'openai_responses'],
        [ChannelType.Anthropic, 'anthropic_messages'],
        [ChannelType.Gemini, 'gemini_generate_content'],
        [ChannelType.OpenAIEmbedding, 'openai_embeddings'],
        [ChannelType.CustomOpenAIChat, 'custom'],
        [ChannelType.SystemOne, 'systemone'],
    ];
    for (const [type, want] of cases) {
        assert.equal(defaultModelTestEndpointForChannel(type), want, `channel type ${type}`);
    }
});

/** 退役的 4 号位：没有类型、没有出厂适配器，前端也不该给它任何特殊待遇。 */
test('退役的 4 号位按未知类型处理', () => {
    assert.equal(defaultModelTestEndpointForChannel(4), 'openai_chat');
    assert.equal(channelTestIdentityFor('openai_responses', 4), 'generic');
});

test('只有 Responses 渠道类型锁流式', () => {
    assert.equal(
        shouldForceChannelTestStream({ endpoint: 'openai_responses', channelType: ChannelType.OpenAIResponse }),
        true,
    );
    // 普通 Chat 渠道选 responses 端点**不**锁流式：后端也不给它强制流式。
    // cloak.shape=codex 同理（shape 只换身份头，不改流式）。
    assert.equal(
        shouldForceChannelTestStream({ endpoint: 'openai_responses', channelType: ChannelType.OpenAIChat }),
        false,
    );
    assert.equal(
        shouldForceChannelTestStream({
            endpoint: 'openai_responses',
            channelType: ChannelType.OpenAIChat,
            cloakShape: 'codex',
        }),
        false,
    );
});

test('Anthropic 渠道按 cloak 决定是否锁流式', () => {
    assert.equal(
        shouldForceChannelTestStream({ endpoint: 'anthropic_messages', channelType: ChannelType.Anthropic, cloakMode: 'auto' }),
        true,
    );
    assert.equal(
        shouldForceChannelTestStream({ endpoint: 'anthropic_messages', channelType: ChannelType.Anthropic, cloakMode: 'never' }),
        false,
    );
});

test('渠道类型未知时保持旧行为，不误伤', () => {
    assert.equal(shouldForceChannelTestStream({ endpoint: 'openai_responses' }), true);
});

/**
 * 身份显示必须镜像后端 header_defaults.go:78-247，而不是"端点名对应身份"。
 */

test('协议本身就是 CLI 的渠道，身份不可选', () => {
    assert.equal(channelTestIdentityFor('openai_responses', ChannelType.OpenAIResponse), 'codex');
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.Anthropic), 'claude');
});

test('Chat 渠道的身份由 cloak.shape 显式 opt-in', () => {
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.OpenAIChat), 'generic');
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.OpenAIChat, { shape: 'codex' }), 'codex');
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.OpenAIChat, { shape: 'claude' }), 'claude');
    // shape 大小写/空白要能容忍（后端用 ToLower+TrimSpace）。
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.OpenAIChat, { shape: '  Codex ' }), 'codex');
});

test('cloak 关掉时强制通用身份，优先于一切', () => {
    // header_defaults.go:81-90：cloak 关了会剥掉 codex 头并强制通用 UA。
    assert.equal(channelTestIdentityFor('openai_responses', ChannelType.OpenAIResponse, { mode: 'never' }), 'generic');
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.OpenAIChat, { mode: 'never', shape: 'codex' }), 'generic');
    // auto / always 仍按正常判据。
    assert.equal(channelTestIdentityFor('openai_responses', ChannelType.OpenAIResponse, { mode: 'auto' }), 'codex');
});

/**
 * P2-2 反例 1：模型名不该锁流式。
 *
 * runner.go:911-914 明确"显式给了 stream 就听它的"；:959 的
 * `if !streamExplicit { stream = true }` 只是**未指定时默认流式**，客户端仍可传
 * false。原来 here 按模型名锁死，等于把一个后端允许的选项藏起来。
 */
test('模型名不会锁死流式开关（后端允许非流式）', () => {
    for (const m of ['gpt-5.5', 'opus[1m]', 'some-context-1m-model']) {
        assert.equal(
            shouldForceChannelTestStream({
                models: [m],
                endpoint: 'openai_chat',
                channelType: ChannelType.OpenAIChat,
            }),
            false,
            `模型 ${m} 不该锁流式`,
        );
    }
});

/**
 * P2-2 反例 2：Anthropic + 1M 但 cloak 关掉，不该锁流式。
 *
 * 1M helper（runner.go:1240-1254）的流式来自 cloak 门（调用点是
 * `if shouldApplyChannelCloak(...)`），不来自 1M 本身。
 */
test('cloak 关掉的 Anthropic 渠道即使开 1M 也不锁流式', () => {
    assert.equal(
        shouldForceChannelTestStream({
            endpoint: 'anthropic_messages',
            channelType: ChannelType.Anthropic,
            cloakMode: 'never',
            anthropicContext1M: true,
        }),
        false,
    );
    // cloak 生效时才锁。
    assert.equal(
        shouldForceChannelTestStream({
            endpoint: 'anthropic_messages',
            channelType: ChannelType.Anthropic,
            cloakMode: 'auto',
            anthropicContext1M: true,
        }),
        true,
    );
});

/**
 * P2-1 反例：非 Chat 族渠道上的残留 cloak.shape 必须被忽略。
 *
 * header_defaults.go:210 只有 OpenAIChat / CustomOpenAIChat 进
 * `switch chatChannelShape(channel)`。Form.tsx:766 换类型时会保留原 cloak_shape，
 * 所以"配过 codex 的 Chat 渠道改成 Gemini"这条路径是真实可达的。
 */
test('非 Chat 族渠道的残留 shape 不生效', () => {
    const stale = { mode: 'auto', shape: 'codex' };
    assert.equal(channelTestIdentityFor('openai_responses', ChannelType.OpenAIEmbedding, stale), 'generic');
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.Gemini, stale), 'generic');
    assert.equal(channelTestIdentityFor('openai_embeddings', ChannelType.OpenAIEmbedding, stale), 'generic');
    // 但 Chat 族上 shape 必须生效（否则修过头了）。
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.OpenAIChat, stale), 'codex');
    assert.equal(channelTestIdentityFor('openai_chat', ChannelType.CustomOpenAIChat, stale), 'codex');
});

/**
 * 图片端点：界面不许再宣称「强制流式 + codex 指纹」。
 *
 * 读码核实的后端事实：
 *   runner.go:674     图片端点在能力位/形状逻辑**之前**就转给 tryImageChannel
 *   image_channel.go:112  `stream := false` 写死，**不读** request.Stream
 *   relay/images.go:1012  User-Agent 只套 genericUAForChannel，无任何 codex 分支
 *
 * 也就是说一条 Responses(codex) 渠道测图片端点时，上游实际收到的是**非流式的
 * 通用 UA 请求**。而前端这两条判据原来只看渠道类型 → 界面锁死流式开关、还标
 * "codex CLI"，纯撒谎；顺带把"图片其实怎么发"这件事藏了起来。
 *
 * 别名清单对齐 runner.go:535：openai_images_generations / images /
 * images_generations / openai_images，且 normalizeEndpoint 会小写、去空白、
 * 把 '-' 和 '/' 换成 '_'（runner.go:499-506）。
 */
const IMAGE_ENDPOINTS = ['openai_images_generations', 'images', 'images_generations', 'openai_images',
    // next-1129 第 10 件：流式出图端点（含别名）同样是图片端点，同样用出图题面。
    'openai_images_generations_stream', 'images_stream', 'images_generations_stream', 'openai_images_stream'];
const IMAGE_ENDPOINT_VALUES = new Set(IMAGE_ENDPOINTS);

test('image prompts describe an image; all other endpoints retain arithmetic and no-arg compatibility', () => {
    for (const endpoint of IMAGE_ENDPOINTS) assert.equal(makeModelTestPrompt(endpoint), 'a cute cat');
    for (const { value } of MODEL_TEST_ENDPOINTS.filter((e) => !IMAGE_ENDPOINT_VALUES.has(e.value))) {
        assert.match(makeModelTestPrompt(value), /请只回答算式结果，不要解释：\d{4} \+ \d{4} = \?/);
    }
    assert.match(makeModelTestPrompt(), /算式结果/);
});

/**
 * next-1129 第 10 件：流式出图端点与既有图片端点共用图片 UI/判定，但是另一个端点名：
 * 两个都算"图片端点"（共用尺寸/质量/题面/不锁流式），只有新的那个算"流式出图"。
 */
test('streaming image endpoint is an image endpoint but its own endpoint', () => {
    for (const name of ['openai_images_generations_stream', 'images_stream', 'images_generations_stream', 'openai_images_stream', 'OpenAI-Images-Generations-Stream']) {
        assert.equal(isImageTestEndpoint(name), true, `${name} 必须被当成图片端点`);
        assert.equal(isStreamImageTestEndpoint(name), true, `${name} 必须被当成流式出图端点`);
    }
    for (const name of ['openai_images_generations', 'images', 'openai_chat', 'openai_embeddings', 'systemone']) {
        assert.equal(isStreamImageTestEndpoint(name), false, `${name} 不是流式出图端点`);
    }
    assert.equal(isImageTestEndpoint('openai_images_generations'), true, '非流式图片端点仍是图片端点');
    // type 6 选择流式出图时走同源标准路径，身份/形状按 chat 算（与非流式图片端点一致）。
    assert.equal(channelTypeForTestEndpoint(6, 'openai_images_generations_stream'), 0);
    // 图片端点（含流式）不参与"强制流式"锁：后端对它写死 stream，不看开关。
    assert.equal(shouldForceChannelTestStream({ endpoint: 'openai_images_generations_stream', channelType: 1 }), false);
});

test('explicit upstream tests remap only ordinary chat protocol types', () => {
    const targets = { openai_chat: 0, openai_responses: 1, anthropic_messages: 2, gemini_generate_content: 3 };
    for (const source of [0, 1, 2, 3]) {
        for (const [endpoint, target] of Object.entries(targets)) assert.equal(channelTypeForTestEndpoint(source, endpoint), target);
        // 嵌入 / 图片 / SystemOne / OpenAI 决策 / OpenAI 审查：普通渠道一律保留存储类型。
        for (const endpoint of ['openai_embeddings', 'openai_images_generations', 'openai_images_generations_stream', 'openai_decisions', 'openai_moderations', 'systemone']) {
            assert.equal(channelTypeForTestEndpoint(source, endpoint), source, `${source} -> ${endpoint}`);
        }
    }
    // 嵌入(5) / 决策(7) 渠道换接口不改协议：它们只有那一条路。
    for (const source of [5, 7]) {
        for (const endpoint of Object.keys(targets)) assert.equal(channelTypeForTestEndpoint(source, endpoint), source);
        for (const endpoint of ['openai_decisions', 'openai_moderations', 'openai_embeddings', 'systemone']) {
            assert.equal(channelTypeForTestEndpoint(source, endpoint), source, `${source} -> ${endpoint}`);
        }
    }
});

/**
 * 自定义渠道(type 6)：只有 'custom' 保留原始类型（配置的完整地址原样发送）；
 * 选其它接口时走同源标准路径，所以按那条协议的类型算，身份/流式才跟着端点走。
 *
 * 图片端点按 chat 形状算：它走 relay 的同源标准路径，不经渠道自定义地址；而图片
 * 本身固定非流式 + 通用 UA，两个判据都不看渠道类型，这里只为口径一致。
 */
test('custom channel keeps its own type for custom, maps protocol endpoints', () => {
    assert.equal(channelTypeForTestEndpoint(6, 'custom'), 6);
    assert.equal(channelTypeForTestEndpoint(6, 'openai_chat'), 0);
    assert.equal(channelTypeForTestEndpoint(6, 'openai_responses'), 1);
    assert.equal(channelTypeForTestEndpoint(6, 'anthropic_messages'), 2);
    assert.equal(channelTypeForTestEndpoint(6, 'gemini_generate_content'), 3);
    assert.equal(channelTypeForTestEndpoint(6, 'openai_embeddings'), 5);
    assert.equal(channelTypeForTestEndpoint(6, 'systemone'), 7);
    // OpenAI 决策 / 审查：type 6 两个都按 chat 形状算（同源标准路径）。
    assert.equal(channelTypeForTestEndpoint(6, 'openai_decisions'), 0);
    assert.equal(channelTypeForTestEndpoint(6, 'openai_moderations'), 0);
    assert.equal(channelTypeForTestEndpoint(6, 'openai_images_generations'), 0);
});

test('actual upstream path excludes hosts, credentials, query strings and fragments', () => {
    assert.equal(channelTestUpstreamPath('https://user:pass@upstream.example/v1/images/generations?token=private#secret'), '/v1/images/generations');
    assert.equal(channelTestUpstreamPath('/v1/messages?api_key=private'), '/v1/messages');
    assert.equal(channelTestUpstreamPath('//upstream.example/v1/embeddings'), '/v1/embeddings');
    assert.equal(channelTestUpstreamPath('javascript:alert(1)'), '');
    assert.equal(channelTestUpstreamPath(), '');
});

test('图片端点不锁流式，哪怕渠道是 Responses(codex) 形状', () => {
    for (const endpoint of IMAGE_ENDPOINTS) {
        assert.equal(
            shouldForceChannelTestStream({ endpoint, channelType: ChannelType.OpenAIResponse }),
            false,
            `${endpoint} 不该锁流式`,
        );
        // 别名的大小写 / 连字符 / 空白写法后端也认，前端不能只认一种拼法。
        assert.equal(
            shouldForceChannelTestStream({ endpoint: `  ${endpoint.toUpperCase().replace(/_/g, '-')} `, channelType: ChannelType.OpenAIResponse }),
            false,
            `${endpoint} 的变体拼法不该锁流式`,
        );
        // 图片分支先于渠道类型判据，所以别的渠道类型上同样不锁。
        assert.equal(shouldForceChannelTestStream({ endpoint, channelType: ChannelType.Anthropic }), false);
        // 老调用方（不给渠道类型）也不锁。
        assert.equal(shouldForceChannelTestStream({ endpoint }), false);
    }
});

test('图片端点的身份是通用 UA，不是 codex / claude', () => {
    for (const endpoint of IMAGE_ENDPOINTS) {
        // relay/images.go:1012 只套 genericUAForChannel —— 与渠道类型无关。
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIResponse), 'generic', `${endpoint} @ Responses`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.Anthropic), 'generic', `${endpoint} @ Anthropic`);
        // cloak.shape=codex 也不生效：图片转发路径根本不读 shape。
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIChat, { mode: 'auto', shape: 'codex' }), 'generic', `${endpoint} @ Chat+codex shape`);
    }
});

/**
 * 防回归：同一个渠道上换个端点，结论必须跟着端点变。
 *
 * 这条同时钉住"逐端点算"这件事：如果哪天又退回"整批套一个渠道级值"，
 * 下面两组断言必然有一组红。
 */
test('同一 Responses 渠道：responses 端点仍恒流式 + codex，图片端点不锁 + generic', () => {
    const channel = { channelType: ChannelType.OpenAIResponse, cloakMode: 'auto' };
    assert.equal(shouldForceChannelTestStream({ ...channel, endpoint: 'openai_responses' }), true);
    assert.equal(channelTestIdentityFor('openai_responses', channel.channelType), 'codex');
    for (const endpoint of IMAGE_ENDPOINTS) {
        assert.equal(shouldForceChannelTestStream({ ...channel, endpoint }), false, `${endpoint} 混测时不该被整批锁`);
        assert.equal(channelTestIdentityFor(endpoint, channel.channelType), 'generic');
    }
});

test('isAuditTestEndpoint 识别 Decisions / Moderations / SystemOne 及其别名并排除聊天端点', () => {
    for (const endpoint of ['openai_decisions', 'decisions', 'OpenAI-Decisions', 'openai_moderations', 'moderations', 'moderation', 'systemone', 'system-one']) {
        assert.equal(isAuditTestEndpoint(endpoint), true, endpoint);
    }
    for (const endpoint of ['openai_chat', 'openai_responses', 'custom', '']) {
        assert.equal(isAuditTestEndpoint(endpoint), false, endpoint || '<empty>');
    }
});

test('审计端点（含别名）与图片同样豁免强制流式与 CLI 身份欺骗', () => {
    for (const endpoint of ['openai_decisions', 'decisions', 'openai_moderations', 'moderations', 'moderation', 'systemone']) {
        assert.equal(shouldForceChannelTestStream({ endpoint, channelType: ChannelType.OpenAIResponse }), false, `${endpoint} @ Responses`);
        assert.equal(shouldForceChannelTestStream({ endpoint, channelType: ChannelType.Anthropic, cloakMode: 'auto' }), false, `${endpoint} @ Anthropic`);
        assert.equal(shouldForceChannelTestStream({ endpoint }), false, `${endpoint} @ unknown`);

        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIResponse), 'generic', `${endpoint} id @ Responses`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.Anthropic), 'generic', `${endpoint} id @ Anthropic`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIChat, { mode: 'auto', shape: 'codex' }), 'generic', `${endpoint} id @ Chat+codex`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.CustomOpenAIChat, { mode: 'auto', shape: 'codex' }), 'generic', `${endpoint} id @ Custom+codex`);
    }
});

/**
 * 嵌入端点：后端 normalizeEndpoint（runner_route.go:15-17）认的两种写法都要认。
 *
 * 判定口径必须和图片 / 审计逐字一致：小写、去首尾空白、`-` 与 `/` 换 `_`。
 * 单数 `embedding` 后端**不认**，前端也不许自己发明。
 */
test('isEmbeddingTestEndpoint 覆盖后端全部别名且不吞相邻端点', () => {
    for (const endpoint of ['openai_embeddings', 'embeddings', 'OpenAI-Embeddings', 'EMBEDDINGS', ' openai/embeddings ']) {
        assert.equal(isEmbeddingTestEndpoint(endpoint), true, endpoint);
        assert.equal(isNonStreamOnlyTestEndpoint(endpoint), true, `${endpoint} 只能非流式`);
    }
    for (const endpoint of [
        'openai_chat', 'openai_responses', 'anthropic_messages', 'gemini_generate_content',
        'openai_moderations', 'openai_decisions', 'systemone',
        'openai_images_generations', 'openai_images_generations_stream',
        // 单数写法后端不认（runner_route.go:46-47 只有复数与 openai_embeddings）。
        'embedding', 'openai_embedding', 'custom', '',
    ]) {
        assert.equal(isEmbeddingTestEndpoint(endpoint), false, endpoint || '<empty>');
    }
    assert.equal(isEmbeddingTestEndpoint(), false);
    assert.equal(isEmbeddingTestEndpoint(undefined), false);
});

/**
 * 「只能非流式」= 嵌入 / 审计（含别名）/ 非流式出图。
 *
 * 流式出图**不**在此列：它的 stream 恒为 true（另一个端点、另一套判定口径），
 * 混进「非流式」会把界面文案写成反的。
 */
test('isNonStreamOnlyTestEndpoint：嵌入 / 审计 / 非流式出图，流式出图与对话端点除外', () => {
    for (const endpoint of [
        'openai_embeddings', 'embeddings', 'OpenAI-Embeddings',
        'openai_decisions', 'decisions', 'openai_moderations', 'moderations', 'moderation', 'systemone', 'system-one',
        'openai_images_generations', 'images', 'images_generations', 'openai_images', 'OpenAI-Images-Generations',
    ]) {
        assert.equal(isNonStreamOnlyTestEndpoint(endpoint), true, endpoint);
    }
    for (const endpoint of [
        'openai_images_generations_stream', 'images_stream', 'images_generations_stream', 'openai_images_stream',
        'openai_chat', 'openai_responses', 'anthropic_messages', 'gemini_generate_content', 'custom', '',
    ]) {
        assert.equal(isNonStreamOnlyTestEndpoint(endpoint), false, endpoint || '<empty>');
    }
    assert.equal(isNonStreamOnlyTestEndpoint(), false);
});

/**
 * 嵌入端点与图片 / 审计一样：不锁流式、不冒用 CLI 指纹。
 *
 * 读码事实：runner_request.go:269-278 对嵌入端点**提前返回** model+input 的报文，
 * 没有 messages / stream / 任何指纹逻辑；EmbeddingOutbound 的 TransformStream 直接
 * 报错。而 Responses/Anthropic 渠道类型的强制流式分支排在渠道类型上，不先豁免嵌入
 * 就会让界面锁死一个根本不存在的开关、还标 codex/claude CLI。
 */
test('嵌入端点（含别名）豁免强制流式与 CLI 身份', () => {
    const allTypes = [
        ChannelType.OpenAIChat, ChannelType.OpenAIResponse, ChannelType.Anthropic, ChannelType.Gemini,
        ChannelType.OpenAIEmbedding, ChannelType.CustomOpenAIChat, ChannelType.SystemOne,
    ];
    for (const endpoint of ['openai_embeddings', 'embeddings', 'OpenAI-Embeddings', ' openai/embeddings ']) {
        for (const channelType of allTypes) {
            assert.equal(
                shouldForceChannelTestStream({ endpoint, channelType, cloakMode: 'auto' }),
                false,
                `${endpoint} @ type ${channelType} 不该锁流式`,
            );
        }
        // 老调用方（不给渠道类型）同样不锁。
        assert.equal(shouldForceChannelTestStream({ endpoint }), false, `${endpoint} @ unknown 不该锁流式`);

        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIResponse), 'generic', `${endpoint} id @ Responses`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.Anthropic), 'generic', `${endpoint} id @ Anthropic`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIEmbedding), 'generic', `${endpoint} id @ Embedding`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.OpenAIChat, { mode: 'auto', shape: 'codex' }), 'generic', `${endpoint} id @ Chat+codex`);
        assert.equal(channelTestIdentityFor(endpoint, ChannelType.CustomOpenAIChat, { mode: 'auto', shape: 'codex' }), 'generic', `${endpoint} id @ Custom+codex`);
    }
    // 反向：豁免不能顺带削弱既有分支（Responses 渠道 + responses 端点照旧锁流式 + codex）。
    assert.equal(shouldForceChannelTestStream({ endpoint: 'openai_responses', channelType: ChannelType.OpenAIResponse }), true);
    assert.equal(channelTestIdentityFor('openai_responses', ChannelType.OpenAIResponse), 'codex');
});

/**
 * 专用模型推断（#93）：只认 moderations / embeddings 两个**模型名自身能确定**的端点。
 *
 * 推断只用于「该发到哪个端点」的判断，不改变模型字符串。
 */
test('inferredDedicatedEndpointForModel：审查 / 嵌入 / 负例（大小写、空白、多重厂商前缀）', () => {
    const cases = [
        // 审查：omni-moderation-* / text-moderation-* / moderation-*（归一化后判基础名）
        ['omni-moderation-latest', 'openai_moderations'],
        ['  OMNI-MODERATION-LATEST ', 'openai_moderations'],
        ['  OpenAI/Omni-Moderation-Latest  ', 'openai_moderations'],
        ['text-moderation-latest', 'openai_moderations'],
        ['//vendor//text-moderation-latest', 'openai_moderations'],
        ['moderation-001', 'openai_moderations'],
        ['vendor:openai:moderation-001', 'openai_moderations'],
        ['openai/omni-moderation-latest', 'openai_moderations'],
        ['openai:omni-moderation-latest', 'openai_moderations'],
        // 审查**优先**于 chat/instruct/rerank 排除：审查前缀规则里没有这三个词。
        ['omni-moderation-chat', 'openai_moderations'],
        ['text-moderation-instruct', 'openai_moderations'],
        ['moderation-rerank', 'openai_moderations'],
        // 嵌入：text-embedding* / 含 -embedding / 含 embedding-（不限开头）/ bge- / 基础名 embedding
        ['text-embedding-3-small', 'openai_embeddings'],
        ['TEXT-EMBEDDING-ADA-002', 'openai_embeddings'],
        ['  openai/text-embedding-3-large  ', 'openai_embeddings'],
        ['vendor:openai/text-embedding-3-small', 'openai_embeddings'],
        ['//openai//text-embedding-3-small', 'openai_embeddings'],
        ['openai:/text-embedding-3-small', 'openai_embeddings'],
        ['embedding-3-small', 'openai_embeddings'],
        // 真实模型：Google gecko（embedding- 夹在词中间）与 Qwen（无连字符）。
        ['textembedding-gecko@001', 'openai_embeddings'],
        ['qwenembedding-v1', 'openai_embeddings'],
        ['bge-m3', 'openai_embeddings'],
        ['bge-large-zh-v1.5', 'openai_embeddings'],
        ['nomic-embedding-text', 'openai_embeddings'],
        // 基础名就是 embedding：slash / colon 两种分隔符口径一致（都不回扫厂商段）。
        ['foo/embedding', 'openai_embeddings'],
        ['vendor:embedding', 'openai_embeddings'],
        ['embedding', 'openai_embeddings'],
        // 多级厂商前缀：仍按「取最后一个基础名」判，基础名是对话模型就不是嵌入模型。
        ['vendor/embedding-provider/gpt-6-luna', null],
        ['vendor:embedding-provider:gpt-6-luna', null],
        // 负例：普通对话 / 指令 / 重排模型
        ['gpt-6-luna', null],
        [' GPT-6-LUNA ', null],
        ['gpt-5.5', null],
        ['claude-sonnet-4-5', null],
        ['gemini-2.5-pro', null],
        ['qwen3-instruct', null],
        ['gpt-4o-chat', null],
        ['bge-reranker-v2-m3', null],
        ['bge-rerank-large', null],
        ['reranker-embedding-v1', null],
        // bge- 前缀 + chat / instruct / rerank（子串）→ 不是嵌入模型。
        ['bge-chat', null],
        ['bge-instruct', null],
        ['bge-reranker', null],
        // 厂商前缀里带 embedding 字样也不能诱发误判。
        ['embedding-provider/gpt-6-luna', null],
        ['', null],
        ['   ', null],
    ];
    for (const [model, want] of cases) {
        assert.equal(inferredDedicatedEndpointForModel(model), want, JSON.stringify(model));
    }
    // 绝不推断 Decisions / SystemOne：输出只可能是 null / moderations / embeddings。
    const allowed = [null, 'openai_moderations', 'openai_embeddings'];
    for (const model of ['gpt-6-luna', 'decisions', 'systemone', 'gpt-5.5', 'text-embedding-3-small', 'omni-moderation-latest']) {
        assert.ok(allowed.includes(inferredDedicatedEndpointForModel(model)), `${model} 不许被推断成审计端点`);
    }
});

/**
 * Scheme A（对齐 reference/repos/new-api-learning/controller/channel-test.go:150-181）：
 * 人给了 endpointType 就只发那个端点。前端以前按模型名把审查 / 嵌入模型从对话端点
 * 「改投」到专用端点（autoMatched / originalEndpoint），那等于偷偷换掉被测对象；现在
 * 计划就是「选中端点 × 选中模型」的诚实乘积。
 *
 * #93 现场（type 1 Responses 渠道，模型 gpt-6-luna + omni-moderation-latest）在 Scheme A
 * 下的正确答案就是**两条都发 openai_responses**：被上游拒是真实结果，界面只在一旁提示
 * 可以一键改选 OpenAI Moderation。
 */
test('Scheme A：#93 现场 [openai_responses] × [gpt-6-luna, omni-moderation-latest] 原样发两条', () => {
    assert.deepEqual(
        planChannelTestJobs(['openai_responses'], ['gpt-6-luna', 'omni-moderation-latest'], ChannelType.OpenAIResponse),
        {
            jobs: [
                { endpoint: 'openai_responses', model: 'gpt-6-luna' },
                { endpoint: 'openai_responses', model: 'omni-moderation-latest' },
            ],
        },
    );
});

/**
 * 计划是诚实乘积：不替换端点、不增不减、不写回模型字符串；custom 与专用端点一视同仁。
 * 旧的 autoMatched / originalEndpoint 元数据已删除——路由里不再有任何推断。
 */
test('planChannelTestJobs 诚实展开端点×模型，不替换任何选中端点', () => {
    for (const endpoint of ['openai_chat', 'openai_responses', 'anthropic_messages', 'gemini_generate_content', 'custom',
        'openai_embeddings', 'openai_moderations', 'openai_decisions', 'systemone',
        'openai_images_generations', 'openai_images_generations_stream']) {
        const models = ['omni-moderation-latest', 'text-embedding-3-small', 'gpt-6-luna'];
        const plan = planChannelTestJobs([endpoint], models, ChannelType.OpenAIResponse);
        assert.deepEqual(plan.jobs, models.map((model) => ({ endpoint, model })), endpoint);
        // 没有任何自动匹配残留字段。
        for (const job of plan.jobs) {
            assert.deepEqual(Object.keys(job).sort(), ['endpoint', 'model'], endpoint);
        }
        assert.deepEqual(Object.keys(plan), ['jobs'], endpoint);
    }

    // 双端点 × 双模型 = 四条，顺序为「端点外循环 × 模型内循环」。
    assert.deepEqual(
        planChannelTestJobs(['openai_responses', 'openai_moderations'], ['gpt-6-luna', 'omni-moderation-latest'], ChannelType.OpenAIResponse),
        {
            jobs: [
                { endpoint: 'openai_responses', model: 'gpt-6-luna' },
                { endpoint: 'openai_responses', model: 'omni-moderation-latest' },
                { endpoint: 'openai_moderations', model: 'gpt-6-luna' },
                { endpoint: 'openai_moderations', model: 'omni-moderation-latest' },
            ],
        },
    );

    // channelType 不参与路由：七种类型给出同一份计划。
    const baseline = planChannelTestJobs(['openai_chat'], ['omni-moderation-latest'], ChannelType.OpenAIChat);
    for (const type of [
        ChannelType.OpenAIChat, ChannelType.OpenAIResponse, ChannelType.Anthropic, ChannelType.Gemini,
        ChannelType.OpenAIEmbedding, ChannelType.CustomOpenAIChat, ChannelType.SystemOne,
    ]) {
        assert.deepEqual(planChannelTestJobs(['openai_chat'], ['omni-moderation-latest'], type), baseline, `type ${type} 不该改路由`);
    }
});

/**
 * 不匹配提示（唯一用途）：模型名自带专用端点，却又和**对话**端点一起选中。
 *
 * 提示只说明「这些模型会被发到当前对话接口，可能被上游拒」，不改任何路由。
 */
test('findChannelTestEndpointMismatches：对话端点 + 专用模型 → 按专用端点分组并带路径', () => {
    assert.deepEqual(
        findChannelTestEndpointMismatches(
            ['openai_responses'],
            ['gpt-6-luna', 'omni-moderation-latest', 'text-embedding-3-small', 'openai/omni-moderation-latest'],
        ),
        [
            { endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest', 'openai/omni-moderation-latest'] },
            { endpoint: 'openai_embeddings', path: '/v1/embeddings', models: ['text-embedding-3-small'] },
        ],
    );
    // 四种对话端点都算「真会把专用模型发出去」。
    for (const endpoint of ['openai_chat', 'openai_responses', 'anthropic_messages', 'gemini_generate_content']) {
        assert.deepEqual(
            findChannelTestEndpointMismatches([endpoint], ['omni-moderation-latest']),
            [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }],
            endpoint,
        );
    }
    // 组顺序 = 首次出现顺序；组内保持入参顺序与原始字符串。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_chat'], ['  OpenAI/Text-Embedding-3-Small ', 'omni-moderation-latest', 'bge-m3']),
        [
            { endpoint: 'openai_embeddings', path: '/v1/embeddings', models: ['  OpenAI/Text-Embedding-3-Small ', 'bge-m3'] },
            { endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] },
        ],
    );
});

test('findChannelTestEndpointMismatches：负例（无对话端点 / custom 独选 / 纯对话模型 / 空输入）', () => {
    // 没有对话端点：谁也不会被发到对话协议上。
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_moderations'], ['omni-moderation-latest']), []);
    // custom 是渠道自己配置的完整网址：不替人断言它会走哪条协议。
    assert.deepEqual(findChannelTestEndpointMismatches(['custom'], ['omni-moderation-latest']), []);
    assert.deepEqual(findChannelTestEndpointMismatches(['custom', 'openai_embeddings'], ['text-embedding-3-small']), []);
    // 专用 / 图片 / 决策 / SystemOne 端点都不是对话端点。
    assert.deepEqual(
        findChannelTestEndpointMismatches(
            ['openai_embeddings', 'openai_images_generations', 'openai_images_generations_stream', 'openai_decisions', 'systemone'],
            ['omni-moderation-latest', 'text-embedding-3-small'],
        ),
        [],
    );
    // 纯对话模型（含 reranker / chat / instruct 这类嵌入负例）不提示。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_chat'], ['gpt-6-luna', 'claude-sonnet-4-5', 'bge-reranker-v2-m3', 'gpt-4o-chat']),
        [],
    );
    // 空输入。
    assert.deepEqual(findChannelTestEndpointMismatches([], ['omni-moderation-latest']), []);
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_chat'], []), []);
    assert.deepEqual(findChannelTestEndpointMismatches([], []), []);
});

test('findChannelTestEndpointMismatches：同时选中 dialogue + 专用端点仍提示，且不改入参', () => {
    // 审查模型仍会被发到 responses 上（两条都会发），所以必须提示。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_responses', 'openai_moderations'], ['omni-moderation-latest']),
        [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }],
    );

    // 纯函数：入参（包括被 freeze 的数组）一律不改，返回的 models 是新数组。
    const endpoints = Object.freeze(['openai_chat']);
    const models = Object.freeze(['omni-moderation-latest', 'gpt-6-luna']);
    const mismatches = findChannelTestEndpointMismatches(endpoints, models);
    assert.deepEqual([...endpoints], ['openai_chat']);
    assert.deepEqual([...models], ['omni-moderation-latest', 'gpt-6-luna']);
    assert.deepEqual(mismatches, [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }]);
    assert.notEqual(mismatches[0].models, models);
    // 再调一次结果相同（没被上一次调用污染）。
    assert.deepEqual(findChannelTestEndpointMismatches(endpoints, models), mismatches);
});

/**
 * 空输入 / 纯函数约束：不改入参、不改模型字符串。
 *
 * 入参被 Object.freeze：模块是 strict 模式（TS 编译产物带 "use strict"），一旦往
 * 入参数组里写就会抛，而不是静默通过。
 */
test('空输入返回空计划；入参与模型字符串一律不改', () => {
    assert.deepEqual(planChannelTestJobs([], ['gpt-6-luna'], ChannelType.OpenAIChat), { jobs: [] });
    assert.deepEqual(planChannelTestJobs(['openai_chat'], [], ChannelType.OpenAIChat), { jobs: [] });
    assert.deepEqual(planChannelTestJobs([], [], ChannelType.OpenAIChat), { jobs: [] });

    const endpoints = Object.freeze(['openai_responses']);
    const models = Object.freeze(['  OpenAI/Text-Embedding-3-Small ', 'gpt-6-luna']);
    const plan = planChannelTestJobs(endpoints, models, ChannelType.OpenAIResponse);
    assert.deepEqual([...endpoints], ['openai_responses']);
    assert.deepEqual([...models], ['  OpenAI/Text-Embedding-3-Small ', 'gpt-6-luna']);
    // 模型字符串原样传出：不 trim、不改写；端点也不许被换成推断值。
    assert.deepEqual(plan.jobs, [
        { endpoint: 'openai_responses', model: '  OpenAI/Text-Embedding-3-Small ' },
        { endpoint: 'openai_responses', model: 'gpt-6-luna' },
    ]);
});

/**
 * 英文标签契约：这些是**选项文本**，一律英文、不随语言翻译（中文只留在选项外的说明里）。
 * 同时钉住「翻译表与选项表逐项一致」，避免两处漂移。
 */
test('endpoint options keep the English label contract', () => {
    for (const { value, label } of MODEL_TEST_ENDPOINTS) {
        assert.equal(MODEL_TEST_ENDPOINT_LABELS[value], label, `${value} 的标签必须与选项表一致`);
        assert.match(label, /^[\x20-\x7E]+$/, `${value} 的标签必须是英文（ASCII）`);
        assert.doesNotMatch(label, /[\u4e00-\u9fff]/, `${value} 的标签不许出现中文`);
    }
    // 关键端点名固定：审查 / 嵌入 / 决策各叫各的，不许混成同一个词。
    assert.equal(MODEL_TEST_ENDPOINT_LABELS.openai_moderations, 'OpenAI Moderation');
    assert.equal(MODEL_TEST_ENDPOINT_LABELS.openai_decisions, 'OpenAI Decisions');
    assert.equal(MODEL_TEST_ENDPOINT_LABELS.openai_embeddings, 'Embeddings');
});
