'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');

// Model → dedicated endpoint inference, Scheme A planning, unified mismatch helper,
// and endpoint label contract. Split from channel-test-endpoint.test.cjs to stay
// under the physical-line cap; endpoint/identity assertions stay in that suite.
const ChannelType = {
    OpenAIChat: 0,
    OpenAIResponse: 1,
    Anthropic: 2,
    Gemini: 3,
    OpenAIEmbedding: 5,
    CustomOpenAIChat: 6,
    SystemOne: 7,
    OpenAIDecisions: 8,
    OpenAIModeration: 9,
};

const {
    inferredDedicatedEndpointForModel,
    planChannelTestJobs,
    findChannelTestEndpointMismatches,
    MODEL_TEST_ENDPOINTS,
    MODEL_TEST_ENDPOINT_LABELS,
} = load('src/lib/channel-test.ts', {
    '@/api/endpoints/channel': { ChannelType },
    './model-aliases': { isStreamRequiredModel: () => false },
});

/**
 * 专用模型推断（#93）：只认 decisions（精确 gpt-6-luna）/ moderations / embeddings
 * 这几个模型名自身能确定的端点；只用于提示，不改变模型字符串。
 */
test('inferredDedicatedEndpointForModel：Decisions / 审查 / 嵌入 / 负例（大小写、空白、多重厂商前缀）', () => {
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
        // 多级厂商前缀：仍按「取最后一个基础名」判；gpt-6-luna 是 Decisions。
        ['vendor/embedding-provider/gpt-6-luna', 'openai_decisions'],
        ['vendor:embedding-provider:gpt-6-luna', 'openai_decisions'],
        // 负例：普通对话 / 指令 / 重排模型；gpt-6-luna 精确命中 Decisions。
        ['gpt-6-luna', 'openai_decisions'],
        [' GPT-6-LUNA ', 'openai_decisions'],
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
        ['embedding-provider/gpt-6-luna', 'openai_decisions'],
        ['', null],
        ['   ', null],
    ];
    for (const [model, want] of cases) {
        assert.equal(inferredDedicatedEndpointForModel(model), want, JSON.stringify(model));
    }
    // Decisions 只认精确基础名 gpt-6-luna；SystemOne / 普通 gpt 不推断。
    const allowed = [null, 'openai_decisions', 'openai_moderations', 'openai_embeddings'];
    for (const model of ['gpt-6-luna', 'decisions', 'systemone', 'gpt-5.5', 'text-embedding-3-small', 'omni-moderation-latest']) {
        assert.ok(allowed.includes(inferredDedicatedEndpointForModel(model)), `${model} 的推断必须在白名单内`);
    }
    assert.equal(inferredDedicatedEndpointForModel('gpt-6-luna'), 'openai_decisions');
    assert.equal(inferredDedicatedEndpointForModel('decisions'), null);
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
            ['gpt-5.5', 'omni-moderation-latest', 'text-embedding-3-small', 'openai/omni-moderation-latest'],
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
    // 嵌入 / 图片端点不触发对话或审查互选提示；决策端点配嵌入模型同样不提示（配审查模型会提示改用 moderations）。
    assert.deepEqual(
        findChannelTestEndpointMismatches(
            ['openai_embeddings', 'openai_images_generations', 'openai_images_generations_stream'],
            ['omni-moderation-latest', 'text-embedding-3-small'],
        ),
        [],
    );
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_decisions'], ['text-embedding-3-small']),
        [],
    );
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_decisions'], ['omni-moderation-latest']),
        [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }],
    );
    // 普通对话模型（含 reranker / chat / instruct 这类嵌入负例）不提示。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_chat'], ['gpt-5.5', 'claude-sonnet-4-5', 'bge-reranker-v2-m3', 'gpt-4o-chat']),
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
    const models = Object.freeze(['omni-moderation-latest', 'gpt-5.5']);
    const mismatches = findChannelTestEndpointMismatches(endpoints, models);
    assert.deepEqual([...endpoints], ['openai_chat']);
    assert.deepEqual([...models], ['omni-moderation-latest', 'gpt-5.5']);
    assert.deepEqual(mismatches, [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }]);
    assert.notEqual(mismatches[0].models, models);
    // 再调一次结果相同（没被上一次调用污染）。
    assert.deepEqual(findChannelTestEndpointMismatches(endpoints, models), mismatches);
});

test('findChannelTestEndpointMismatches：Decisions / SystemOne / 普通 OpenAI 的窄门', () => {
    for (const endpoint of ['openai_chat', 'openai_responses', 'systemone']) {
        assert.deepEqual(
            findChannelTestEndpointMismatches([endpoint], ['gpt-6-luna'], ChannelType.SystemOne),
            [{ endpoint: 'openai_decisions', path: '/v1/decisions', models: ['gpt-6-luna'], ...(endpoint === 'systemone' ? { caveat: 'SystemOne（Jev）走 /v1/systemone，不是 OpenAI 的 /v1/decisions。' } : {}) }],
            endpoint,
        );
    }
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_decisions'], ['gpt-6-luna'], ChannelType.SystemOne), []);
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_images_generations'], ['gpt-6-luna'], ChannelType.SystemOne), []);
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_chat'], ['gpt-6-luna-alias', 'gpt-5.6-luna'], ChannelType.OpenAIChat), []);

    // 审查提示覆盖 SystemOne；正确端点独选不提示。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['systemone'], ['omni-moderation-latest'], ChannelType.SystemOne),
        [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }],
    );
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_moderations'], ['omni-moderation-latest'], ChannelType.SystemOne), []);

    // 普通 OpenAI chat 落到 SystemOne：Chat/Responses；type 7 附渠道类型 caveat。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['systemone'], ['gpt-5.5'], ChannelType.OpenAIChat),
        [{ endpoint: 'openai_chat', path: '/v1/chat/completions', models: ['gpt-5.5'] }],
    );
    assert.deepEqual(
        findChannelTestEndpointMismatches(['systemone'], ['gpt-5.5'], ChannelType.OpenAIResponse),
        [{ endpoint: 'openai_responses', path: '/v1/responses', models: ['gpt-5.5'] }],
    );
    const [type7] = findChannelTestEndpointMismatches(['systemone'], ['gpt-5.5'], ChannelType.SystemOne);
    assert.equal(type7.endpoint, 'openai_chat');
    assert.match(type7.caveat, /不会启用聊天适配器.*channel_endpoint\.go:47-53/);
    assert.deepEqual(findChannelTestEndpointMismatches(['openai_chat'], ['gpt-5.5'], ChannelType.OpenAIChat), []);
    assert.equal(findChannelTestEndpointMismatches(['systemone'], ['gpt-5.5'], ChannelType.Anthropic)[0].endpoint, 'openai_chat');
    assert.deepEqual(findChannelTestEndpointMismatches(['systemone'], ['claude-sonnet-4-5'], ChannelType.OpenAIChat), []);

    // 正确 + 错误端点同时选中：错误那组仍提示。
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_responses', 'openai_moderations'], ['omni-moderation-latest'], ChannelType.OpenAIResponse),
        [{ endpoint: 'openai_moderations', path: '/v1/moderations', models: ['omni-moderation-latest'] }],
    );
    assert.deepEqual(
        findChannelTestEndpointMismatches(['openai_chat', 'openai_decisions'], ['gpt-6-luna'], ChannelType.OpenAIChat),
        [{ endpoint: 'openai_decisions', path: '/v1/decisions', models: ['gpt-6-luna'] }],
    );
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
