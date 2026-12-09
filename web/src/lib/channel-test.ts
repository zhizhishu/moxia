import { ChannelType } from '@/api/endpoints/channel';

/** 🔴 label 一律英文（选项文本不翻译）；'custom' 只属于 type 6（完整网址原样发送）。 */
export const MODEL_TEST_ENDPOINTS = [
    { value: 'custom', label: 'Custom (full URL)' },
    { value: 'openai_chat', label: 'Chat' },
    { value: 'openai_responses', label: 'Responses' },
    { value: 'anthropic_messages', label: 'Claude Messages' },
    { value: 'gemini_generate_content', label: 'Gemini' },
    { value: 'openai_embeddings', label: 'Embeddings' },
    { value: 'openai_images_generations', label: 'Image Generation' },
    // 流式出图是独立端点（SSE 帧累积判图，internal/modeltest/image_stream_channel.go），
    // 不是上一个端点的 stream 开关。
    { value: 'openai_images_generations_stream', label: 'Streaming Image Generation' },
    // OpenAI Decisions / Moderations 是独立于 chat 的 OpenAI 端点（/v1/decisions、
    // /v1/moderations），与 SystemOne 是两条不同的上游协议；label 用端点全名。
    { value: 'openai_decisions', label: 'OpenAI Decisions' },
    { value: 'openai_moderations', label: 'OpenAI Moderation' },
    // Jev 的决策协议是 /v1/systemone，不是 OpenAI 的 /v1/decisions。
    { value: 'systemone', label: 'Jev (SystemOne)' },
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
    systemone: 'Jev (SystemOne)',
};

/**
 * 只属于自定义渠道(type 6)的 'custom' 不在这里渲染：别的渠道选它必然撞后端不认的地址。
 */
export function modelTestEndpointsForChannel(type: ChannelType) {
    return MODEL_TEST_ENDPOINTS.filter(
        (endpoint) => endpoint.value !== 'custom' || type === ChannelType.CustomOpenAIChat,
    );
}

/**
 * 图片端点名（含 normalizeEndpoint 别名）；归一化镜像 runner.go:499-506，否则 `OpenAI-Images`
 * 这类写法会被误判成非图片端点。
 */
const IMAGE_TEST_ENDPOINT_NAMES = new Set([
    'openai_images_generations', // runner.go:73 的端点名，UI 里 Images 那颗胶囊
    'images', // runner.go:535 的别名
    'images_generations',
    'openai_images',
    // 流式出图：另一端点名，但同一条图片转发路径与同一套图片 UI（尺寸/质量/不锁流式）。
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
 * 嵌入端点名（含 runner_route.go:47 `case embeddingTestEndpointName, "embeddings"` 的别名）。
 */
const EMBEDDING_TEST_ENDPOINT_NAMES = new Set([
    'openai_embeddings',
    'embeddings',
]);

/**
 * 端点名归一化：镜像 internal/modeltest/runner_route.go:15-17（小写、去空白、`-` `/` 换 `_`）。
 * 所有端点判据共用这一句，避免各写一遍再各自漂移。
 */
function normalizeTestEndpointName(endpoint?: string): string {
    return (endpoint ?? '').toLowerCase().trim().replace(/[-/]/g, '_');
}

/**
 * 图片端点（直通 relay.ImagesHandler）：runner.go:674 在能力位/形状逻辑之前交给 tryImageChannel。
 */
export function isImageTestEndpoint(endpoint?: string): boolean {
    return IMAGE_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 「流式出图」端点：仍是图片端点，但后端固定 stream:true 并按 SSE 帧累积判图。
 */
export function isStreamImageTestEndpoint(endpoint?: string): boolean {
    return STREAM_IMAGE_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/** 审计/决策探针（SystemOne / OpenAI Decisions / Moderations，含别名）：恒非流式 + 通用 UA。 */
export function isAuditTestEndpoint(endpoint?: string): boolean {
    return AUDIT_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 嵌入端点：只有 model+input（runner_request.go:269-278），不锁流式、不按 CLI 身份显示。
 */
export function isEmbeddingTestEndpoint(endpoint?: string): boolean {
    return EMBEDDING_TEST_ENDPOINT_NAMES.has(normalizeTestEndpointName(endpoint));
}

/**
 * 只可能非流式：嵌入（EmbeddingOutbound 不发流）、审计（恒非流式直出）、非流式图片
 * （image_channel.go:112 写死 `stream := false`）。流式出图恒 true，不在此列。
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
 * 真实主机 TLD。点分词多是字段路径（thinking.type、messages.0.content）；只有命中 TLD
 * （或带 :port / URL）才隐藏，否则会把 "use thinking.type=adaptive" 改成 "use 上游=adaptive"。
 */
const SANITIZE_HOST_TLDS = new Set(
    // 刻意不收 id / is / in / to / it / me / one / link / test 等字段词，避免吞掉 request.id、content.link。
    ('com|net|org|edu|gov|io|ai|dev|app|co|cn|uk|us|de|jp|kr|hk|tw|sg|ru|fr|eu|nl|ca|au|nz|br|mx|ch|se|es|pl|vn|th|my|ph|' +
        'tr|ua|za|ae|sa|cc|tv|xyz|top|info|biz|cloud|site|online|tech|pro|vip|club|shop|ltd|wang|ink|gg|im|ly|vc|ws|' +
        'asia|global|icu|cyou|bond|buzz|xin|art|website|local|localhost|internal|lan|example|invalid|onion')
        .split('|'),
);

// 点分候选（可带 :port）。左右不得紧贴字母数字、`_`、`.`，否则 output_config.effort 会被半截吞掉。
const SANITIZE_DOTTED_CANDIDATE =
    /(?<![A-Za-z0-9_.-])((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]*[a-z][a-z0-9-]*)(:\d{2,5})?(?![A-Za-z0-9_])/gi;

// 不带点但带端口的主机（relay-host:443、localhost:8080）。必须含字母以排除 12:30；
// status:400 / line:42 这类「键:数字」不是主机，见 SANITIZE_BARE_PORT_KEYS。
const SANITIZE_BARE_HOST_PORT = /(?<![A-Za-z0-9_.:-])((?=[a-z0-9-]*[a-z])[a-z0-9](?:[a-z0-9-]*[a-z0-9])?):\d{2,5}(?![A-Za-z0-9_.:])/gi;
const SANITIZE_BARE_PORT_KEYS = new Set(['status', 'code', 'line', 'col', 'column', 'error', 'err', 'retry', 'timeout', 'attempt', 'http', 'https']);

function sanitizeDottedCandidate(match: string, name: string, port: string | undefined, offset: number, whole: string): string {
    const labels = name.toLowerCase().split('.');
    const last = labels[labels.length - 1];
    // 文件名保持可读；有端口就是 host:port。
    if (SANITIZE_FILE_EXTENSIONS.has(last)) return match;
    if (port) return '上游';
    // 纯数字段是数组下标（IPv4 交给后面的规则）；紧跟 = 或 ( 的是参数/调用。
    if (labels.some((label) => /^\d+$/.test(label))) return match;
    const next = whole.charAt(offset + match.length);
    if (next === '=' || next === '(') return match;
    return SANITIZE_HOST_TLDS.has(last) ? '上游' : match;
}

const CREDENTIAL_KEY = '(?:authorization|x-api-key|api[_-]?key|token|secret)';
// Quoted key + quoted value; allows whitespace/escapes and a truncated final value without closing quote.
const QUOTED_CREDENTIAL = new RegExp(
    `((["'])${CREDENTIAL_KEY}\\2\\s*:\\s*)(["'])(?:\\\\.|(?!\\3)[^\\\\]|\\\\$)*(?:\\3|$)`,
    'gi',
);
const UNQUOTED_BEARER = /(?<![\w-])(authorization\s*:\s*bearer)\s+([^\s,;]+)/gi;
const UNQUOTED_CREDENTIAL = /(?<![\w-])(x-api-key|api[_-]?key|token|secret)(?![\w-])\s*[=:]\s*(?!["'])([^\s,;]+)/gi;
const QUOTED_CREDENTIAL_VALUE = (_match: string, prefix: string, _keyQuote: string, valueQuote: string) =>
    `${prefix}${valueQuote}[已隐藏]${valueQuote}`;

/** 脱敏上游错误 / 预置 JSON 预览：保留文件名与 answer/risk/usage 字段，隐藏主机与凭据。 */
export function sanitizeChannelTestError(text: string): string {
    return text
        .replace(/https?:\/\/[^\s"'）)\]]+/gi, '上游')
        .replace(/\b\d{1,3}(?:\.\d{1,3}){3}(?::\d{2,5})?\b/g, '上游')
        .replace(SANITIZE_DOTTED_CANDIDATE, sanitizeDottedCandidate)
        .replace(SANITIZE_BARE_HOST_PORT, (match: string, name: string) => (SANITIZE_BARE_PORT_KEYS.has(name.toLowerCase()) ? match : '上游'))
        .replace(QUOTED_CREDENTIAL, QUOTED_CREDENTIAL_VALUE)
        .replace(UNQUOTED_BEARER, '$1 [已隐藏]')
        .replace(UNQUOTED_CREDENTIAL, '$1 [已隐藏]')
        .replace(/\bsk-[a-z0-9_-]+\b/gi, '[已隐藏]')
        .replace(/\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b/g, '[已隐藏]')
        .replace(/\b[A-Fa-f0-9]{32,}\b/g, '[已隐藏]')
        .trim();
}

/** 图片 / 全部审计端点（Decisions/Moderations/SystemOne）才展示预览；只脱敏一次。 */
export function channelTestResponsePreview(endpoint?: string, preview?: string): string | undefined {
    const value = (preview ?? '').trim();
    if (!value) return undefined;
    if (!isImageTestEndpoint(endpoint) && !isAuditTestEndpoint(endpoint)) return undefined;
    return sanitizeChannelTestError(value);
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
    // type 6 只有 'custom' 原样发送；选其它接口时走同源标准路径，身份/流式按该协议算。
    if (type === ChannelType.CustomOpenAIChat) {
        switch (endpoint) {
            case 'openai_chat': return ChannelType.OpenAIChat;
            case 'openai_responses': return ChannelType.OpenAIResponse;
            case 'anthropic_messages': return ChannelType.Anthropic;
            case 'gemini_generate_content': return ChannelType.Gemini;
            case 'openai_embeddings': return ChannelType.OpenAIEmbedding;
            case 'systemone': return ChannelType.SystemOne;
            // Decisions / Moderations 在 type 6 上也走同源标准路径，按 chat 形状算。
            case 'openai_decisions': return ChannelType.OpenAIChat;
            case 'openai_moderations': return ChannelType.OpenAIChat;
            // 图片 / 流式出图走同源标准路径（不经渠道自定义地址），按 chat 形状算。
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
        // 普通渠道上的嵌入 / 图片 / 审计端点**保留存储类型**（channel_endpoint.go 同口径）：
        // 它们没有「按端点换协议」的语义，能否测由后端闸门判定。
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
            return 'openai_embeddings';
        case ChannelType.SystemOne:
            // Jev 决策协议，不能拿聊天报文测。
            return 'systemone';
        case ChannelType.OpenAIDecisions:
            return 'openai_decisions';
        case ChannelType.OpenAIModeration:
            return 'openai_moderations';
        case ChannelType.CustomOpenAIChat:
            return 'custom';
        default:
            return 'openai_chat';
    }
}

/**
 * 非嵌入信号：子串 chat / instruct / rerank（bge-reranker 等不是嵌入模型）。只对嵌入候选生效。
 */
const NON_EMBEDDING_MODEL_MARKER = /rerank|chat|instruct/;

/** 基础名归一化：trim+小写，取最后一个 / 或 : 后的段。 */
function normalizeTestModel(model: string): { base: string; slashIntroduced: boolean } {
    const value = (model ?? '').trim().toLowerCase();
    const slash = value.lastIndexOf('/');
    const colon = value.lastIndexOf(':');
    const separator = Math.max(slash, colon);
    return { base: separator >= 0 ? value.slice(separator + 1) : value, slashIntroduced: slash >= 0 && slash > colon };
}

/**
 * 模型名 → 专用端点（decisions/moderations/embeddings/null）。只认项目证据（gpt-6-luna 见
 * raw_protocol.go:74；#93 假红说明不能靠模糊名）；仅提示，绝不改投（channel-test.go:150-181）。
 */
export function inferredDedicatedEndpointForModel(model: string): ModelTestEndpoint | null {
    const { base, slashIntroduced } = normalizeTestModel(model);
    if (base === '') return null;
    if (base === 'gpt-6-luna') return 'openai_decisions';
    if (base.startsWith('omni-moderation') || base.startsWith('text-moderation') || base.startsWith('moderation-')) return 'openai_moderations';
    if (NON_EMBEDDING_MODEL_MARKER.test(base)) return null;
    if (
        base.startsWith('text-embedding') || base.startsWith('bge-') ||
        base.includes('-embedding') || base.includes('embedding-') ||
        base === 'embedding' || (slashIntroduced && base.startsWith('embedding'))
    ) return 'openai_embeddings';
    return null;
}

/** 一条「端点 × 模型」任务；Scheme A：人选的端点就是被测对象，无 autoMatched 元数据。 */
export interface ChannelTestJob {
    endpoint: ModelTestEndpoint;
    model: string;
}

export interface ChannelTestPlan {
    jobs: ChannelTestJob[];
}

/** 只有这四种是**对话**端点；`custom` 是渠道自己的完整网址，不替人假设协议。 */
const DIALOGUE_TEST_ENDPOINTS = new Set<ModelTestEndpoint>([
    'openai_chat',
    'openai_responses',
    'anthropic_messages',
    'gemini_generate_content',
]);

/**
 * 端点 × 模型展开成真正要发的任务：诚实乘积。🔴 Scheme A：绝不替换人选端点
 * （channel-test.go:150-181）；不匹配只由 findChannelTestEndpointMismatches 提示。
 * 纯函数，顺序 = 端点外循环 × 模型内循环；channelType 仅签名兼容。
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

/** 推荐端点真实打到的上游标准路径（只在提示里如实标出来，不参与路由）。 */
export const DEDICATED_ENDPOINT_PATHS: Partial<Record<ModelTestEndpoint, string>> = {
    openai_chat: '/v1/chat/completions',
    openai_responses: '/v1/responses',
    openai_embeddings: '/v1/embeddings',
    openai_moderations: '/v1/moderations',
    openai_decisions: '/v1/decisions',
};

/** 一处「模型与部分所选接口不匹配」的提示分组。 */
export interface ChannelTestEndpointMismatch {
    endpoint: ModelTestEndpoint;
    path: string;
    models: string[];
    caveat?: string;
}

const DIALOGUE_OR_SYSTEMONE = new Set<ModelTestEndpoint>([...DIALOGUE_TEST_ENDPOINTS, 'systemone']);
// 互选也提示：对话/SystemOne 上的决策模型会被发到错协议，反方向（Decisions 选审查模型）同理。
const MODERATION_MISMATCH_ENDPOINTS = new Set<ModelTestEndpoint>([...DIALOGUE_OR_SYSTEMONE, 'openai_decisions']);
const DECISIONS_MISMATCH_ENDPOINTS = new Set<ModelTestEndpoint>([...DIALOGUE_OR_SYSTEMONE, 'openai_moderations']);
/** 已确认的普通 OpenAI 对话模型（models.json）；gpt-6-luna 专供 Decisions，不在其中。 */
const ORDINARY_OPENAI_CHAT_MODEL = /^gpt-(?:4o|5\.[4-6](?:-(?:sol|terra|luna))?|6(?:\.\d+)?-(?:sol|astra|terra))$/;
const CHAT_ADAPTER_CHANNEL_TYPES = new Set<ChannelType>([
    ChannelType.OpenAIChat, ChannelType.OpenAIResponse, ChannelType.Anthropic, ChannelType.Gemini, ChannelType.CustomOpenAIChat,
]);

/**
 * 模型与所选接口不匹配：只提示、不改路由。gpt-6-luna → Decisions（chat/Responses/SystemOne/Moderations）；
 * 审查 → Moderations（对话 + SystemOne + Decisions）；嵌入 → 对话端点；普通 OpenAI chat 落到 SystemOne
 * → Chat/Responses。已选正确端点但同时选了错误端点仍提示错误那组；纯 custom / 全正确不提示。
 */
export function findChannelTestEndpointMismatches(
    endpoints: ModelTestEndpoint[],
    models: string[],
    channelType?: ChannelType,
): ChannelTestEndpointMismatch[] {
    const selected = endpoints ?? [];
    if (selected.length === 0) return [];
    const has = (wrong: Set<ModelTestEndpoint>) => selected.some((endpoint) => wrong.has(endpoint));
    const ordered: ChannelTestEndpointMismatch[] = [];
    const byEndpoint = new Map<ModelTestEndpoint, ChannelTestEndpointMismatch>();
    for (const model of models ?? []) {
        let endpoint: ModelTestEndpoint | null = inferredDedicatedEndpointForModel(model);
        let caveat: string | undefined;
        if (endpoint === 'openai_decisions') {
            if (!has(DECISIONS_MISMATCH_ENDPOINTS)) continue;
            if (selected.includes('systemone')) caveat = 'SystemOne（Jev）走 /v1/systemone，不是 OpenAI 的 /v1/decisions。';
        } else if (endpoint === 'openai_moderations') {
            if (!has(MODERATION_MISMATCH_ENDPOINTS)) continue;
        } else if (endpoint === 'openai_embeddings') {
            if (!has(DIALOGUE_TEST_ENDPOINTS)) continue;
        } else if (selected.includes('systemone') && ORDINARY_OPENAI_CHAT_MODEL.test(normalizeTestModel(model).base)) {
            endpoint = channelType === ChannelType.OpenAIResponse ? 'openai_responses' : 'openai_chat';
            if (channelType === undefined || !CHAT_ADAPTER_CHANNEL_TYPES.has(channelType)) {
                caveat = '当前保存的渠道类型不是 OpenAI Chat/Responses，切换测试接口不会改渠道类型，也不会启用聊天适配器（channel_endpoint.go:47-53）。';
            }
        } else {
            continue;
        }
        if (!endpoint) continue;
        const group = byEndpoint.get(endpoint);
        if (group) { group.models.push(model); if (caveat && !group.caveat) group.caveat = caveat; continue; }
        const created: ChannelTestEndpointMismatch = { endpoint, path: DEDICATED_ENDPOINT_PATHS[endpoint] ?? '', models: [model], ...(caveat ? { caveat } : {}) };
        byEndpoint.set(endpoint, created);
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
 * 是否强制流式：① Responses 渠道（runner.go:763-772 无条件 true）② cloak 生效的 Anthropic
 * 渠道（runner.go:1241-1254）。图片/审计/嵌入先豁免。🔴 不再按端点名/模型名/shape 锁流式。
 */
export function shouldForceChannelTestStream(args: {
    models?: string | string[];
    endpoint?: string;
    channelType?: ChannelType;
    cloakMode?: string;
    cloakShape?: string;
    anthropicContext1M?: boolean;
}): boolean {
    // 🔴 只返回「用户无权关闭流式」的情形。模型名锁流式（runner.go:911-914 显式 stream 优先）
    // 与 1M（流式来自 cloak 门）不在此列；嵌入/图片后端本来就不读 stream。
    if (isImageTestEndpoint(args.endpoint) || isAuditTestEndpoint(args.endpoint) || isEmbeddingTestEndpoint(args.endpoint)) return false;
    if (args.channelType === ChannelType.OpenAIResponse) return true;
    if (args.channelType === ChannelType.Anthropic && channelCloakApplies(args.cloakMode)) return true;
    // 渠道类型未知（老调用方）：沿用旧行为，避免行为突变。
    if ((args.channelType === undefined || args.channelType === null) &&
        args.endpoint === 'openai_responses') return true;
    return false;
}

/**
 * 真实出站身份族：'claude' | 'codex' | 'generic'。镜像 header_defaults.go:78-247：
 * 图片/审计/嵌入 → 通用 UA（relay/images.go:1012）；cloak 关 → 通用 UA（:81-90）；
 * Anthropic → claude；Responses → codex；其它（含 Chat）看 shape，Gemini/Embedding 通用 UA。
 */
export function channelTestIdentityFor(
    // 收 string 而不是 ModelTestEndpoint：后端 normalizeEndpoint 还认 'images' /
    // 'images_generations' / 'openai_images' 这些别名，别名进来也要能被认出来。
    endpoint: string,
    channelType?: ChannelType,
    cloak?: { mode?: string; shape?: string },
): 'codex' | 'claude' | 'generic' {
    // 0. 图片/审计/嵌入固定通用 UA：relay/images.go:1012 的 genericUAForChannel，无 CLI 分支。
    if (isImageTestEndpoint(endpoint) || isAuditTestEndpoint(endpoint) || isEmbeddingTestEndpoint(endpoint)) return 'generic';

    // 1. cloak 关掉：后端明确强制通用身份，优先于一切。
    if (cloak && !channelCloakApplies(cloak.mode)) return 'generic';
    // 2./3. 协议本身就是某个 CLI 的，身份不可选（Gemini 无 CLI 身份）。
    if (channelType === ChannelType.Anthropic) return 'claude';
    if (channelType === ChannelType.OpenAIResponse) return 'codex';

    // 4. 只有 Chat / Custom Chat 读 cloak.shape（header_defaults.go:210）；残留 shape 不能套到
    // 非 Chat 族（Form.tsx:766 换类型会保留 cloak_shape）。
    const isChatFamily = channelType === ChannelType.OpenAIChat ||
        channelType === ChannelType.CustomOpenAIChat;
    if (isChatFamily) {
        const shape = (cloak?.shape ?? '').toLowerCase().trim();
        if (shape === 'claude') return 'claude';
        if (shape === 'codex') return 'codex';
    }

    // 端点只决定"测什么协议"；渠道类型未知（老调用方）才沿用旧的按端点推断。
    if (channelType === undefined || channelType === null) {
        if (endpoint === 'openai_responses') return 'codex';
        if (endpoint === 'anthropic_messages') return 'claude';
    }
    return 'generic';
}

/** 该渠道出站身份是不是 codex 形状（复用上面的 SSOT）。 */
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
