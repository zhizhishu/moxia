import { ChannelType } from '@/api/endpoints/channel';

/**
 * 渠道测试可选的上游接口。
 *
 * 🔴 label 一律英文：这些是**选项文本**，不随语言翻译（中文只留在选项之外的说明里）。
 *
 * 'custom' = 渠道自己配置的完整网址，原样发送。只有自定义渠道(type 6)有这条语义，
 * 其它渠道不渲染它（见 modelTestEndpointsForChannel），否则选出来就是一个后端不认的端点。
 */
export const MODEL_TEST_ENDPOINTS = [
    { value: 'custom', label: 'Custom (full URL)' },
    { value: 'openai_chat', label: 'Chat' },
    { value: 'openai_responses', label: 'Responses' },
    { value: 'anthropic_messages', label: 'Claude Messages' },
    { value: 'gemini_generate_content', label: 'Gemini' },
    { value: 'openai_embeddings', label: 'Embeddings' },
    { value: 'openai_images_generations', label: 'Image Generation' },
    // next-1129 第 10 件：流式出图是**独立端点**，不是上一个端点的 stream 开关。
    // 判定口径不同（SSE 帧累积判图 vs 整份 JSON 的 data[]），后端也把它当成另一个
    // 端点在跑（internal/modeltest/image_stream_channel.go）。
    { value: 'openai_images_generations_stream', label: 'Streaming Image Generation' },
    // OpenAI 原生决策 / 审查两个端点：都是 OpenAI 协议里**独立于 chat** 的端点
    // （/v1/decisions、/v1/moderations），与 SystemOne 是两条不同的上游协议。
    // label 用端点全名，避免和 SystemOne 混成同一个词。
    { value: 'openai_decisions', label: 'OpenAI Decisions' },
    { value: 'openai_moderations', label: 'OpenAI Moderation' },
    // SystemOne 是 Jev 的决策协议（/v1/systemone），不是 OpenAI 的 /v1/decisions。
    { value: 'systemone', label: 'SystemOne' },
] as const;

export type ModelTestEndpoint = (typeof MODEL_TEST_ENDPOINTS)[number]['value'];

export const MODEL_TEST_ENDPOINT_LABELS: Record<ModelTestEndpoint, string> = {
    custom: 'Custom (full URL)',
    openai_chat: 'Chat',
    openai_responses: 'Responses',
    anthropic_messages: 'Claude Messages',
    gemini_generate_content: 'Gemini',
    openai_embeddings: 'Embeddings',
    openai_images_generations: 'Image Generation',
    openai_images_generations_stream: 'Streaming Image Generation',
    openai_decisions: 'OpenAI Decisions',
    openai_moderations: 'OpenAI Moderation',
    systemone: 'SystemOne',
};

/**
 * 该渠道类型能选的接口选项。
 *
 * 'custom'（完整网址）只属于自定义渠道(type 6)：别的渠道拿它去测，后端只认
 * 各自协议的地址，选出来必然报错。这里直接不渲染，而不是让人选了再撞墙。
 */
export function modelTestEndpointsForChannel(type: ChannelType) {
    return MODEL_TEST_ENDPOINTS.filter(
        (endpoint) => endpoint.value !== 'custom' || type === ChannelType.CustomOpenAIChat,
    );
}

/**
 * 图片端点名（含后端 normalizeEndpoint 接受的别名）。
 *
 * 归一化逐条镜像 internal/modeltest/runner.go:499-506 的 normalizeEndpoint：
 * 小写、去首尾空白、`-` 与 `/` 一律换成 `_`。少了这一步，`OpenAI-Images`、
 * `images_generations` 这类写法会被判成"不是图片端点"，界面又开始按 codex 身份显示。
 */
const IMAGE_TEST_ENDPOINT_NAMES = new Set([
    'openai_images_generations', // runner.go:73 的端点名，UI 里 Images 那颗胶囊
    'images', // runner.go:535 的别名
    'images_generations',
    'openai_images',
    // next-1129 第 10 件：流式出图（另一个端点名，但同一个图片转发路径与同一套
    // 图片专属 UI：尺寸/质量/张数提示、不锁流式、预览打码都按图片走）。
    'openai_images_generations_stream',
    'images_stream',
    'images_generations_stream',
    'openai_images_stream',
]);

/** 流式出图端点名（含后端 normalizeEndpoint 接受的别名）。 */
const STREAM_IMAGE_TEST_ENDPOINT_NAMES = new Set([
    'openai_images_generations_stream',
    'images_stream',
    'images_generations_stream',
    'openai_images_stream',
]);

/** 审计端点名（含后端 normalizeEndpoint 接受的别名，SystemOne + OpenAI Decisions/Moderations）。 */
const AUDIT_TEST_ENDPOINT_NAMES = new Set([
    'openai_decisions',
    'decisions',
    'openai_moderations',
    'moderations',
    'moderation',
    'systemone',
    'system_one',
]);

/**
 * 嵌入端点名（含后端 normalizeEndpoint 接受的别名，runner_route.go:47 的
 * `case embeddingTestEndpointName, "embeddings"`）。
 */
const EMBEDDING_TEST_ENDPOINT_NAMES = new Set([
    'openai_embeddings',
    'embeddings',
]);

/**
 * 端点名归一化：逐条镜像 internal/modeltest/runner_route.go:15-17 的 normalizeEndpoint。
 * 小写、去首尾空白、`-` 与 `/` 一律换成 `_`。所有端点判据共用这一句，避免各判据
 * 各写一遍再各自漂移（`OpenAI-Images`、`openai/embeddings` 这类写法后端都认）。
 */
function normalizeTestEndpointName(endpoint?: string): string {
    return (endpoint ?? '').toLowerCase().trim().replace(/[-/]/g, '_');
}

/**
 * 本次测试是不是走图片端点（/v1/images/generations，直通 relay.ImagesHandler）。
 *
 * 图片端点是渠道测试里唯一"自己的转发路径"的端点：后端 runner.go:674 在能力位 /
 * 形状逻辑**之前**就把它交给 tryImageChannel，此后所有关于流的判断都失效。
 * 所以凡是"是否锁流式 / 什么身份"的判断，都要先问这一句。
 */
export function isImageTestEndpoint(endpoint?: string): boolean {
    return IMAGE_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 该端点是不是 next-1129 第 10 件新增的「流式出图」端点（含别名）。
 *
 * 与后端 `isStreamImageTestEndpoint` 同一口径：它**仍然是**图片端点（走同一个
 * relay.ImagesHandler、同一套尺寸/质量控件），只是后端对它固定发 stream:true 并按
 * SSE 帧累积判图，所以界面要说“逐步出图”，不能继续写“图片会一次返回”。
 */
export function isStreamImageTestEndpoint(endpoint?: string): boolean {
    return STREAM_IMAGE_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 该端点是不是专有审计/决策探针（SystemOne / OpenAI Decisions / OpenAI Moderations，含别名）。
 * 与图片端点同理，后端恒以非流式 + DefaultGenericUA 直出，绝不锁流式或套 CLI 指纹。
 */
export function isAuditTestEndpoint(endpoint?: string): boolean {
    return AUDIT_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 该端点是不是嵌入端点（/v1/embeddings，含别名）。
 *
 * 嵌入是**第三种出站形状**：只有 model + input，没有 messages / stream / 指纹
 * （runner_request.go:269-278 提前返回 EmbeddingInput，EmbeddingOutbound 只认它）。
 * 所以它和图片 / 审计端点一样，既不该锁流式，也不该按 CLI 身份显示。
 */
export function isEmbeddingTestEndpoint(endpoint?: string): boolean {
    return EMBEDDING_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 该端点是不是**只可能非流式**跑的那一类：嵌入 / 审计（含别名）/ 非流式出图。
 *
 * 这三类端点的 stream 开关都不是「用户能关」而是「根本没有意义」：
 *   - 嵌入：EmbeddingOutbound 不发流，`TransformStream` 直接报错；
 *   - 审计（Decisions / Moderations / SystemOne）：后端恒非流式直出；
 *   - 图片：image_channel.go:112 写死 `stream := false`。
 *
 * 流式出图（openai_images_generations_stream）**不**在此列：它的 stream 恒为 true，
 * 属于另一端点的固定口径，不是「非流式」。两种口径混在一起会把界面文案弄拧。
 */
export function isNonStreamOnlyTestEndpoint(endpoint?: string): boolean {
    if (isEmbeddingTestEndpoint(endpoint)) return true;
    if (isAuditTestEndpoint(endpoint)) return true;
    return isImageTestEndpoint(endpoint) && !isStreamImageTestEndpoint(endpoint);
}

export const DEFAULT_MODEL_TEST_TIMEOUT_SECONDS = 180;

const SANITIZE_FILE_EXTENSIONS = new Set(
    'js|mjs|cjs|jsx|ts|tsx|go|py|rs|rb|php|java|kt|c|h|cc|cpp|hpp|cs|swift|json|yml|yaml|toml|ini|env|md|txt|csv|log|htm|html|css|scss|sh|bash|zsh|sql|proto|lock|png|jpg|jpeg|gif|svg|webp|ico|pdf|zip|tar|gz|exe|dll|so|dylib|bin|db|sqlite'.split('|'),
);

/**
 * 真实主机名才会出现的顶级域。错误文本里的「点分词」绝大多数是字段路径
 * （thinking.type、output_config.effort、messages.0.content），它们的最后一段
 * 是英文单词而不是 TLD。只有 TLD 命中这张表（或带 :port / 位于 URL 里）才当主机隐藏，
 * 否则会把上游的提示改坏：曾把 "use thinking.type=adaptive" 显示成 "use 上游=adaptive"。
 */
const SANITIZE_HOST_TLDS = new Set(
    // 刻意不收 id / is / in / to / it / me / one / link / test 等常见英文字段词，否则
    // request.id、content.link 这类路径又会被当成主机吞掉。
    ('com|net|org|edu|gov|io|ai|dev|app|co|cn|uk|us|de|jp|kr|hk|tw|sg|ru|fr|eu|nl|ca|au|nz|br|mx|ch|se|es|pl|vn|th|my|ph|' +
        'tr|ua|za|ae|sa|cc|tv|xyz|top|info|biz|cloud|site|online|tech|pro|vip|club|shop|ltd|wang|ink|gg|im|ly|vc|ws|' +
        'asia|global|icu|cyou|bond|buzz|xin|art|website|local|localhost|internal|lan|example|invalid|onion')
        .split('|'),
);

// 点分候选（可带 :port）。左右不得紧贴字母数字、`_`、`.`：output_config.effort 里的
// config.effort 不算独立候选，否则字段路径会被半截吞掉。
const SANITIZE_DOTTED_CANDIDATE =
    /(?<![A-Za-z0-9_.-])((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]*[a-z][a-z0-9-]*)(:\d{2,5})?(?![A-Za-z0-9_])/gi;

// 不带点但带端口的主机（relay-host:443、localhost:8080）。必须含字母，排除 12:30 这类时间；
// status:400 / line:42 这类「键:数字」不是主机，见 SANITIZE_BARE_PORT_KEYS。
const SANITIZE_BARE_HOST_PORT = /(?<![A-Za-z0-9_.:-])((?=[a-z0-9-]*[a-z])[a-z0-9](?:[a-z0-9-]*[a-z0-9])?):\d{2,5}(?![A-Za-z0-9_.:])/gi;
const SANITIZE_BARE_PORT_KEYS = new Set(['status', 'code', 'line', 'col', 'column', 'error', 'err', 'retry', 'timeout', 'attempt', 'http', 'https']);

function sanitizeDottedCandidate(match: string, name: string, port: string | undefined, offset: number, whole: string): string {
    const labels = name.toLowerCase().split('.');
    const last = labels[labels.length - 1];
    // 文件名（runner.go、channel-test.ts:12）保持可读。
    if (SANITIZE_FILE_EXTENSIONS.has(last)) return match;
    // 有端口就是 host:port。
    if (port) return '上游';
    // 纯数字段（messages.0.content）是数组下标，不是主机名；IPv4 交给后面的规则。
    if (labels.some((label) => /^\d+$/.test(label))) return match;
    // 紧跟 = 或 ( 的是参数/调用（thinking.type=adaptive、json.Marshal(...)）。
    const next = whole.charAt(offset + match.length);
    if (next === '=' || next === '(') return match;
    return SANITIZE_HOST_TLDS.has(last) ? '上游' : match;
}

/**
 * Sanitize provider error text before channel/model-test UI exposure.
 * Keep code-like filenames and field paths readable while redacting upstream identity and credentials.
 */
export function sanitizeChannelTestError(text: string): string {
    return text
        .replace(/https?:\/\/[^\s"'）)\]]+/gi, '上游')
        .replace(/\b\d{1,3}(?:\.\d{1,3}){3}(?::\d{2,5})?\b/g, '上游')
        .replace(SANITIZE_DOTTED_CANDIDATE, sanitizeDottedCandidate)
        .replace(SANITIZE_BARE_HOST_PORT, (match: string, name: string) => (SANITIZE_BARE_PORT_KEYS.has(name.toLowerCase()) ? match : '上游'))
        .replace(/(authorization\s*:\s*bearer|x-api-key|api[_-]?key|token|secret)\s*[=:]?\s*[^\s,;]+/gi, '$1 [已隐藏]')
        .replace(/\bsk-[a-z0-9_-]+\b/gi, '[已隐藏]')
        .replace(/\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b/g, '[已隐藏]')
        .replace(/\b[A-Fa-f0-9]{32,}\b/g, '[已隐藏]')
        .trim();
}

export function channelTestUpstreamPath(value?: string): string {
    if (!value) return '';
    try {
        const url = new URL(value, 'https://upstream.invalid');
        return /^https?:$/.test(url.protocol) ? sanitizeChannelTestError(url.pathname) : '';
    } catch {
        return '';
    }
}

export function channelTypeForTestEndpoint(type: ChannelType, endpoint: ModelTestEndpoint): ChannelType {
    // 自定义渠道(type 6)只有 'custom' 是原样发送；选其它接口时一律走同源标准路径
    // （后端已支持 endpoint='custom'，并把其余接口按各自协议拼标准地址）。所以除
    // 'custom' 外，身份/流式都要按那条接口对应的协议类型显示。
    if (type === ChannelType.CustomOpenAIChat) {
        switch (endpoint) {
            case 'openai_chat': return ChannelType.OpenAIChat;
            case 'openai_responses': return ChannelType.OpenAIResponse;
            case 'anthropic_messages': return ChannelType.Anthropic;
            case 'gemini_generate_content': return ChannelType.Gemini;
            case 'openai_embeddings': return ChannelType.OpenAIEmbedding;
            case 'systemone': return ChannelType.SystemOne;
            // OpenAI 决策 / 审查在 type 6 上也走同源标准路径（/v1/decisions、
            // /v1/moderations），和图片一样用同源 chat 形状的出站，所以按 OpenAIChat 算。
            case 'openai_decisions': return ChannelType.OpenAIChat;
            case 'openai_moderations': return ChannelType.OpenAIChat;
            // 图片走 relay 的同源标准路径（不经渠道自定义地址），按 chat 形状算。
            // 图片端点本身固定非流式 + 通用 UA，两个判据都不看渠道类型，这里只是让
            // 「同源标准路径」这个口径在身份/流式判据里保持一致。
            // 流式出图同理：上游地址还是 /v1/images/generations，身份也还是通用 UA。
            case 'openai_images_generations': return ChannelType.OpenAIChat;
            case 'openai_images_generations_stream': return ChannelType.OpenAIChat;
            default: return type;
        }
    }
    if (![ChannelType.OpenAIChat, ChannelType.OpenAIResponse, ChannelType.Anthropic, ChannelType.Gemini].includes(type)) return type;
    switch (endpoint) {
        case 'openai_chat': return ChannelType.OpenAIChat;
        case 'openai_responses': return ChannelType.OpenAIResponse;
        case 'anthropic_messages': return ChannelType.Anthropic;
        case 'gemini_generate_content': return ChannelType.Gemini;
        // 普通渠道上的嵌入 / 图片 / SystemOne / OpenAI 决策 / OpenAI 审查**一律保留
        // 存储的类型**（后端 channel_endpoint.go 的 baseline 同口径）：这些端点没有
        // 「按端点换协议」的语义，能不能测由后端各自的闸门判定；推导同源地址是
        // 自定义渠道(type 6)才有的特权。
        default: return type;
    }
}

export function defaultModelTestEndpointForChannel(type: ChannelType): ModelTestEndpoint {
    switch (type) {
        case ChannelType.OpenAIResponse:
            return 'openai_responses';
        case ChannelType.Anthropic:
            return 'anthropic_messages';
        case ChannelType.Gemini:
            return 'gemini_generate_content';
        case ChannelType.OpenAIEmbedding:
            // 嵌入渠道只有 /v1/embeddings 一个可用端点：chat 形状会被出站适配器
            // 直接拒收（EmbeddingOutbound 只认 EmbeddingInput）。
            return 'openai_embeddings';
        case ChannelType.SystemOne:
            // 决策渠道发的是 {model, state, questions}，不能拿聊天报文去测。
            return 'systemone';
        case ChannelType.CustomOpenAIChat:
            // 自定义渠道发的是配置里的完整网址：只有 'custom' 这一项如实描述它，
            // 选 'openai_chat' 等于宣称要走一条它并不具备的标准聊天地址。
            return 'custom';
        default:
            // OpenAI Chat 是标准 chat 形状。
            return 'openai_chat';
    }
}

/**
 * 非嵌入信号：**子串**匹配（不是词元匹配），口径就是用户那句「嵌入模型名不含
 * chat / instruct / rerank」。
 *
 * bge-reranker-v2-m3（重排）、bge-instruct（指令微调对话）、bge-chat（对话）都带
 * `bge-` 前缀，但它们不是嵌入模型：嵌入报文（只有 model+input，无 messages）发过去
 * 必被上游拒。
 *
 * 🔴 只对**嵌入候选**生效。审查前缀规则（omni-moderation-* / text-moderation-* /
 * moderation-*）里没有这层排除，`omni-moderation-chat`、`text-moderation-instruct`、
 * `moderation-rerank` 仍然是审查模型。
 */
const NON_EMBEDDING_MODEL_MARKER = /rerank|chat|instruct/;

/**
 * 模型名 → 它自己的专用测试端点（只可能是 openai_moderations / openai_embeddings / null）。
 *
 * 事故面（#93）：一条 Responses 渠道（type 1）默认端点 openai_responses，模型多选里
 * 既有 gpt-6-luna 又有 omni-moderation-latest。旧行为把整个「端点 × 模型」乘积原样
 * 发出去，于是**审查模型被发到了 /v1/responses**：上游回 400，界面把“我们发错了
 * 端点”报成“这条渠道坏了”——假红。嵌入模型发到 chat 端点同理。
 *
 * 所以这里只认两个**模型名本身就能确定**的专用端点：moderations / embeddings。
 *
 * 🔴 用途**仅限提示**（findChannelTestEndpointMismatches）：绝不拿它改投人选的端点。
 * 对齐 reference/repos/new-api-learning/controller/channel-test.go:150-181——人给了
 * endpointType 就只发那个端点，按模型名改写被测对象是我们自己发明的假动作。
 *
 * 🔴 刻意**不**推断 Decisions（openai_decisions）与 SystemOne：gpt-6-luna 这类模型在
 * 真实风控里走 /v1/decisions，但模型名里没有任何协议标记（同一个名字也能在普通 chat
 * 上跑），按名字猜只会又造出一批假红。这两个端点必须由人显式选。
 *
 * 归一化口径：trim + 小写；按**最后一个** `/` 或 `:` 剥掉厂商前缀，取最后那段当基础
 * 模型名（多重前缀/空段一并吃掉）。所有判据只看基础名——绝不回扫前面的厂商段：
 * `vendor/embedding-provider/gpt-6-luna` 的基础名是 `gpt-6-luna`，不是嵌入模型。
 *
 * 参数是 string 而不是有限枚举：模型名来自渠道声明/发现的自由文本。
 */
export function inferredDedicatedEndpointForModel(model: string): ModelTestEndpoint | null {
    const original = (model ?? '').trim().toLowerCase();
    if (original === '') return null;
    const slashIndex = original.lastIndexOf('/');
    const colonIndex = original.lastIndexOf(':');
    const separatorIndex = Math.max(slashIndex, colonIndex);
    const base = separatorIndex >= 0 ? original.slice(separatorIndex + 1) : original;
    if (base === '') return null;
    // 基础名是不是由 slash 引进来的：`/embedding` 那条兼容只认这种。
    const slashIntroduced = slashIndex >= 0 && slashIndex > colonIndex;
    // 审查**优先**：审查前缀规则没有 chat / instruct / rerank 排除（见上面注释）。
    if (base.startsWith('omni-moderation') || base.startsWith('text-moderation') || base.startsWith('moderation-')) {
        return 'openai_moderations';
    }
    // 嵌入候选：基础名含 chat / instruct / rerank（子串）的一律不是嵌入模型。
    if (NON_EMBEDDING_MODEL_MARKER.test(base)) return null;
    if (
        base.startsWith('text-embedding') ||
        base.startsWith('bge-') ||
        // 含 `-embedding` 或 `embedding-`（不限开头：`qwenembedding-v1` 这种嵌在词中间也算）。
        base.includes('-embedding') ||
        base.includes('embedding-') ||
        // 基础名本身就是 `embedding`（`foo/embedding`、`vendor:embedding` 归一化后都是它），
        // 或基础名由 slash 引入且以 embedding 开头——两种分隔符口径一致，且都只看基础名，
        // 绝不回扫厂商段（`vendor/embedding-provider/gpt-6-luna` 的基础名是 gpt-6-luna）。
        base === 'embedding' ||
        (slashIntroduced && base.startsWith('embedding'))
    ) {
        return 'openai_embeddings';
    }
    // 其它（gpt-6-luna、gpt-5.5、claude-*、gemini-* …）一律不猜。
    return null;
}

/**
 * 一次渠道测试里的一条「端点 × 模型」任务。
 *
 * Scheme A：人选的端点就是被测对象。这里没有 autoMatched / originalEndpoint——
 * 那种「模型名看起来像审查/嵌入，所以偷偷改投」的元数据已经被删掉了。
 */
export interface ChannelTestJob {
    endpoint: ModelTestEndpoint;
    model: string;
}

export interface ChannelTestPlan {
    jobs: ChannelTestJob[];
}

/**
 * 只有这四种是**对话**端点：专用模型发到这些端点上会被上游按对话协议解析。
 * `custom` 不在此列：它是渠道自己配置的完整网址，后端原样发送，不做任何协议假设。
 */
const DIALOGUE_TEST_ENDPOINTS = new Set<ModelTestEndpoint>([
    'openai_chat',
    'openai_responses',
    'anthropic_messages',
    'gemini_generate_content',
]);

/**
 * 把「多选的端点 × 多选的模型」展开成**真正要发的**任务：就是一个诚实的乘积。
 *
 * 🔴 Scheme A：绝不替换任何被人选中的端点。reference 的 testChannel 里
 * `if endpointType != "" { 用指定的 } else { 自动检测 }`（channel-test.go:150-181）——
 * 只要人给了端点，后端就照那个端点发。按模型名改投是我们自己发明的行为，等于
 * 偷偷把「被测对象」换掉，还让界面上的勾选变成一句谎。
 *
 * 专用模型（审查 / 嵌入）与对话端点不匹配时**只提示、不改路由**：提示由
 * findChannelTestEndpointMismatches 给出，人可以用那颗按钮一次性改成专用端点。
 *
 * 纯函数：不改入参、不改模型字符串、顺序即「端点外循环 × 模型内循环」。
 * channelType 只是签名兼容：路由不看渠道类型（渠道类型只影响身份/流式，见
 * channelTestIdentityFor / shouldForceChannelTestStream）。
 */
export function planChannelTestJobs(
    endpoints: ModelTestEndpoint[],
    models: string[],
    channelType: ChannelType,
): ChannelTestPlan {
    void channelType;
    const jobs: ChannelTestJob[] = [];
    for (const endpoint of endpoints ?? []) {
        for (const model of models ?? []) {
            jobs.push({ endpoint, model });
        }
    }
    return { jobs };
}

/** 专用端点真实打到的上游路径（只在提示里如实标出来，不参与路由）。 */
export const DEDICATED_ENDPOINT_PATHS: Partial<Record<ModelTestEndpoint, string>> = {
    openai_embeddings: '/v1/embeddings',
    openai_moderations: '/v1/moderations',
    openai_decisions: '/v1/decisions',
};

/** 一处「专用模型与所选对话端点不匹配」的提示分组。 */
export interface ChannelTestEndpointMismatch {
    endpoint: ModelTestEndpoint;
    path: string;
    models: string[];
}

/**
 * 找出「模型名自带专用端点、却又和对话端点一起选中」的组合，**只用于提示**。
 *
 * 判定口径（三条都要满足）：
 *   - 至少选中一个**对话**端点（chat / responses / claude / gemini）；`custom` 不算：
 *     完整网址原样发送，我们不知道它会落到哪条协议上，不该替人断言“会被拒”；
 *   - 模型名能推断出专用端点（只可能是 openai_moderations / openai_embeddings）；
 *   - 于是这个模型**真的**会被发到对话端点上——这才是要提醒的事。
 *
 * 分组：按专用端点聚合，组顺序 = 第一次出现的顺序，组内保留入参原字符串与原顺序。
 * 同时选中 Responses + Moderation 时**照样**提示（审查模型仍会被发到 responses 上，
 * 这是真实风险；发什么仍由人决定，两个端点都会照发）；只选专用端点则没有提示。
 * 空输入 / 没有对话端点 / 只有 custom → 无提示。纯函数：不读不写入参。
 */
export function findChannelTestEndpointMismatches(
    endpoints: ModelTestEndpoint[],
    models: string[],
): ChannelTestEndpointMismatch[] {
    const selected = endpoints ?? [];
    if (!selected.some((endpoint) => DIALOGUE_TEST_ENDPOINTS.has(endpoint))) return [];
    const ordered: ChannelTestEndpointMismatch[] = [];
    const byEndpoint = new Map<ModelTestEndpoint, ChannelTestEndpointMismatch>();
    for (const model of models ?? []) {
        const dedicated = inferredDedicatedEndpointForModel(model);
        if (dedicated === null) continue;
        const group = byEndpoint.get(dedicated);
        if (group) {
            group.models.push(model);
            continue;
        }
        const created: ChannelTestEndpointMismatch = {
            endpoint: dedicated,
            path: DEDICATED_ENDPOINT_PATHS[dedicated] ?? '',
            models: [model],
        };
        byEndpoint.set(dedicated, created);
        ordered.push(created);
    }
    return ordered;
}

/**
 * Mirror backend shouldApplyChannelCloak: cloak applies unless explicitly turned off.
 */
export function channelCloakApplies(mode?: string): boolean {
    const m = (mode ?? 'auto').toLowerCase().trim();
    return !(m === 'never' || m === 'off' || m === 'false' || m === 'disabled');
}

/**
 * 统一「测试是否强制流式」判断。当前只有**两条**真正的锁流式规则，外加一条专用端点豁免：
 * 0) endpoint 是图片 / 审计 / 嵌入端点 → **永不**强制流式（它们有自己的出站形状，
 *    豁免排在渠道类型判据**之前**，否则第 1 条会把它重新锁死）
 * 1) channelType = OpenAIResponse → 恒流式（后端 runner.go:763-772 无条件 `stream := true`）
 * 2) channelType = Anthropic 且 cloak 生效 → 恒流式（runner.go:1241-1254）
 *
 * 🔴 不再按端点名 / 模型名 / cloak.shape 锁流式：那三条都没有后端对应，理由见函数体内
 * 逐条注释（模型名锁流式会把后端允许的选项藏起来；shape 只换身份头，不改流式）。
 */
export function shouldForceChannelTestStream(args: {
    models?: string | string[];
    endpoint?: string;
    channelType?: ChannelType;
    cloakMode?: string;
    cloakShape?: string;
    anthropicContext1M?: boolean;
}): boolean {
    // 🔴 这里只返回"用户无权关闭流式"的情形，必须逐条对应 runner 里**真正覆盖
    // 显式 Stream=false** 的分支。审计三轮把这里越修越窄，最后收敛成两条：
    //
    //   1. Responses 渠道（OutboundTypeOpenAIResponse）—— runner.go:763-772
    //      无条件 `stream := true`，不看端点、不看 shape。
    //   2. cloak 生效的 Anthropic 渠道 —— runner.go:1241-1254
    //      forceClaudeModelTestBodyShape 里无条件 `stream := true`，其调用点是
    //      `if shouldApplyChannelCloak(channel.Cloak)`。
    //
    // **不再包含**的两类，都是没有后端对应的：
    //   - 模型名（`isStreamRequiredModel`：gpt-5.5 / [1m] / context-1m）：
    //     runner.go:911-914 明确"显式给了 stream 就听它的"，:959 的
    //     `if !streamExplicit { stream = true }` 只是**未指定时默认流式**，
    //     客户端仍可传 false。原来在这里锁死，等于把一个后端允许的选项藏起来。
    //   - `anthropic_messages && anthropicContext1M`：1M helper
    //     (runner.go:1240-1254) 的流式来自上面的 cloak 门，不来自 1M 本身。
    //
    // 🔴 第 0 条必须排在渠道类型判据**之前**，否则第 1 / 2 条会把图片 / 嵌入端点重新锁死。
    //
    // 嵌入端点同理（runner_request.go:269-278）：出站只有 model+input，没 messages、
    // 没 stream；EmbeddingOutbound 的 TransformStream 直接报错。界面若锁死流式开关，
    // 用户看到的是“无权选择”而实际上那个值根本不存在。所以嵌入必须和图片、审计一样
    // 在渠道类型判据之前就返回 false。
    //
    // 图片探针根本不进这条判据链：后端 runner.go:674 在能力位/形状逻辑之前就把
    // 图片端点转给 tryImageChannel，而 image_channel.go:112 的 `stream := false`
    // 是写死的、**不读 request.Stream**（Images 的流式响应没有统一判定口径，宁可
    // 少测一种模式，也不许把好渠道报成"上游没给图片数据"的假红）。请求里就算带了
    // stream=true，图片分支也不看。所以界面对图片端点宣称"强制流式"是纯撒谎。
    if (isImageTestEndpoint(args.endpoint) || isAuditTestEndpoint(args.endpoint) || isEmbeddingTestEndpoint(args.endpoint)) return false;
    if (args.channelType === ChannelType.OpenAIResponse) return true;
    if (args.channelType === ChannelType.Anthropic && channelCloakApplies(args.cloakMode)) return true;
    // 渠道类型未知（老调用方）：沿用旧行为，避免行为突变。
    if ((args.channelType === undefined || args.channelType === null) &&
        args.endpoint === 'openai_responses') return true;
    return false;
}

/**
 * 该渠道的真实出站身份族：'claude' | 'codex' | 'generic'。
 *
 * 必须镜像后端 `header_defaults.go:78-247` 的实际判据，而不是"端点名 + 渠道类型"
 * 这种想当然的对应。逐条对照：
 *
 *   0. endpoint 是图片 / 审计 / 嵌入端点 → 通用 UA（relay/images.go:1012 只套 genericUAForChannel，
 *      不走 applyHeaderDefaults，也没有任何 CLI 指纹分支）。
 *   1. cloak 关了（`!shouldApplyChannelCloak`，见 header_defaults.go:81-90）：
 *      → 强制通用 UA，并剥掉 codex 头。**和渠道类型无关。**
 *   2. Anthropic 渠道 → claude CLI。
 *   3. Responses 渠道 → codex CLI（协议本身就是 codex 的）。
 *   4. 其它渠道（含普通 Chat）→ 看 `cloak.shape`：
 *      - 'claude' → claude CLI
 *      - 'codex'  → codex CLI
 *      - 其它/空 → 通用 UA（header_defaults.go:240-246 的 default 分支）
 *
 * 注意非 Chat 族渠道落在最后一条：Gemini / Embedding 的出站身份都是通用 UA。
 * 早先版本只看端点名，把它们标成 codex —— 界面撒谎。
 */
export function channelTestIdentityFor(
    // 收 string 而不是 ModelTestEndpoint：后端 normalizeEndpoint 还认 'images' /
    // 'images_generations' / 'openai_images' 这些别名，别名进来也要能被认出来。
    endpoint: string,
    channelType?: ChannelType,
    cloak?: { mode?: string; shape?: string },
): 'codex' | 'claude' | 'generic' {
    // 0. 图片 / 审计 / 嵌入端点：出站身份**固定通用 UA**，与渠道类型 / cloak.shape 无关。
    //
    // 图片转发走 relay.ImagesHandler，它的发请求路径没有 applyHeaderDefaults，
    // UA 只有一句 relay/images.go:1012
    //   setHeaderIfMissing(req.Header, "User-Agent", genericUAForChannel(channel))
    // —— genericUAForChannel 取指纹 profile 的 GenericUA，没有任何 codex / claude
    // 分支（images.go 全文只有一处提到 "codex"，且是 :1011 那句注释，说明
    // /responses/compact 子路径之后会覆盖 UA，不是图片路径分支）。所以一条 Responses 渠道测图片
    // 端点，实际发的是通用 UA：界面显示 codex CLI 是撒谎。这条同样排在渠道类型判据之前。
    if (isImageTestEndpoint(endpoint) || isAuditTestEndpoint(endpoint) || isEmbeddingTestEndpoint(endpoint)) return 'generic';

    // 1. cloak 关掉：后端明确强制通用身份，优先于一切。
    if (cloak && !channelCloakApplies(cloak.mode)) return 'generic';

    // 2./3. 渠道协议本身就是某个 CLI 的，身份不可选。（Gemini 无 CLI 身份）
    if (channelType === ChannelType.Anthropic) return 'claude';
    if (channelType === ChannelType.OpenAIResponse) return 'codex';

    // 4. **只有 OpenAI Chat / Custom OpenAI Chat 两类**读 cloak.shape。
    //
    // header_defaults.go:210 的 `case OutboundTypeOpenAIChat,
    // OutboundTypeCustomOpenAIChat` 才进 `switch chatChannelShape(channel)`；
    // Gemini / Embedding 全部落到 :239 的 default，直接走
    // applyGenericHeaderDefaultsForChannel，根本不看 shape。
    // channelTLSFace（:279-291）同样只让这两类读 shape。
    //
    // 所以不能"对剩下的渠道一律读 shape"：Form.tsx:766 切渠道类型时保留原
    // cloak_shape，一个配过 codex 的 Chat 渠道改成 Gemini 后，shape 还留在配置里，
    // 前端会显示 codex 而实际发的是通用 UA —— 又一次界面撒谎。
    const isChatFamily = channelType === ChannelType.OpenAIChat ||
        channelType === ChannelType.CustomOpenAIChat;
    if (isChatFamily) {
        const shape = (cloak?.shape ?? '').toLowerCase().trim();
        if (shape === 'claude') return 'claude';
        if (shape === 'codex') return 'codex';
    }

    // 端点只影响"测的是什么协议"，不影响身份族——除非渠道类型未知
    // （老调用方），此时沿用旧的按端点推断，避免行为突变。
    if (channelType === undefined || channelType === null) {
        if (endpoint === 'openai_responses') return 'codex';
        if (endpoint === 'anthropic_messages') return 'claude';
    }
    return 'generic';
}

/**
 * 该渠道的出站身份是不是 codex 形状。
 * 供流式判断与显示复用，避免两处各推一遍。
 */
export function channelUsesCodexIdentity(
    channelType?: ChannelType,
    cloak?: { mode?: string; shape?: string },
): boolean {
    return channelTestIdentityFor('openai_chat', channelType, cloak) === 'codex';
}

/** 图片测试生成一只猫；其它端点沿用随机算术题，避免上游缓存命中。 */
export function makeModelTestPrompt(endpoint?: string): string {
    if (isImageTestEndpoint(endpoint)) return 'a cute cat';
    const left = 1000 + Math.floor(Math.random() * 9000);
    const right = 1000 + Math.floor(Math.random() * 9000);
    return `请只回答算式结果，不要解释：${left} + ${right} = ?`;
}
