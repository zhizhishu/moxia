/**
 * 日志「人话」翻译字典
 *
 * 把网关日志里的工程取值（error_code / error_strategy / usage_source / usage_reason /
 * session_source 等）翻成不懂技术的管理员也能看懂的简体中文。
 *
 * 取值来源（只读参考，未改动）：
 *   - internal/model/log.go            error_code / usage_source / usage_missing_reason 常量
 *   - internal/relay/upstream_error.go upstreamErrorCode() / 各 localRelayError 的 code & strategy
 *   - internal/relay/relay.go          流式超时/错误的 code
 *   - internal/relay/images.go         图片流超时的 code
 *   - internal/relay/route_session_key.go  session_source
 *   - internal/model/setting.go        public_code 默认值 service_busy
 *
 * 注意：这里只做「展示层格式化」，不影响任何后端逻辑。
 */

import type { RelayLog } from '@/api/endpoints/log';

/** 错误码 -> 人话 */
const ERROR_CODE_LABELS: Record<string, string> = {
    // ---- 上游（你接的那个渠道/供应商）相关 ----
    // 新码是 moxia_*；历史行里的 octopus_* 由 canonicalBrandedCode() 归到同一支，不重写历史。
    moxia_upstream_unavailable: '服务暂不可用',
    moxia_upstream_rate_limited: '请求过于频繁，服务商已限流',
    moxia_upstream_auth_failed: '服务商拒绝认证，请检查渠道密钥和权限',
    moxia_upstream_bad_request: '服务商拒绝了这条请求',
    moxia_upstream_non_2xx: '服务商返回异常状态',
    moxia_upstream_stream_timeout: '回复中途超时',
    moxia_upstream_stream_error: '回复中途出错',
    moxia_first_token_timeout: '服务商首字响应超时',
    // public_code 默认值（对外脱敏后的码，仍属上游繁忙类）
    service_busy: '服务繁忙',

    // ---- 本网关侧（你的配置/调度）相关 ----
    moxia_no_available_channel: '没有可用渠道',
    moxia_route_unresolved: '没有可用渠道（请求没发出去）',
    moxia_channel_circuit_open: '渠道连续失败，已暂停使用',
    moxia_all_channels_failed: '所有渠道都失败了',
    channel_rate_limited: '渠道全部繁忙，本次未转发',

    // ---- 客户端（发请求那一方）相关 ----
    moxia_client_timeout: '客户端等待超时',
    moxia_client_canceled: '客户端取消了请求',

    // ---- 本地预校验（请求还没真正发出去）----
    client_empty_request: '客户端发来了空请求',
    cursor_empty_probe: 'Cursor 空请求检查',
    // 路由前置拒绝（上游未被触达）：网关侧给出的两个新码
    moxia_request_unparsable: '请求过大或格式有误',
    moxia_model_not_supported: '模型不在该 API Key 的允许清单里',
    // 用户×方案请求次数限制（next-1129b）：本地拦下、上游一次没打。
    // 这条必须能认出来，否则下面的 status===429 会把自家限流说成「被上游限流」（报告 R24）。
    request_limited: '请求次数已达上限，未转发',

    // ---- 上游供应商原样透出的码（上游 JSON 里的 code / type，开放集，只收高频）----
    // 后端 internal/relay/upstream_error.go 会把上游返回的 error.code/type 原样塞进 error_code，
    // 不在此表里的会走兜底美化，不再裸下划线糊脸。
    get_channel_failed: '上游无可用渠道',
    insufficient_quota: '上游额度不足',
    rate_limit_exceeded: '请求过于频繁',
    invalid_request_error: '请求格式有误',
    invalid_api_key: '上游密钥无效',
    authentication_error: '上游认证失败',
    permission_error: '上游无此权限',
    model_not_found: '上游没有这个模型',
    context_length_exceeded: '上下文过长',
    overloaded_error: '上游过载',
    server_error: '上游服务器出错',
    billing_hard_limit_reached: '服务商账户欠费或已达上限',
};

/** usage_source -> 人话（用量数据从哪来的） */
const USAGE_SOURCE_LABELS: Record<string, string> = {
    upstream_usage: '服务商提供',
    no_usage: '无用量',
    local_validation: '本地校验',
    local_estimate: '本地估算',
};

/** usage_missing_reason -> 人话（为什么没有用量数据） */
const USAGE_REASON_LABELS: Record<string, string> = {
    client_aborted: '客户端中断',
    no_internal_response: '未返回内容',
    upstream_usage_missing: '未返回用量',
    zero_usage_reported: '用量为零',
    local_validation: '本地检查，未转发',
    opaque_response: '无法读取回复中的用量',
};

/** session_source -> 人话（会话粘连是怎么定的）；新旧来源都认，历史内容不重写。 */
const SESSION_SOURCE_LABELS: Record<string, string> = {
    'moxia:request_fingerprint': '按请求指纹自动识别',
    'octopus:request_fingerprint': '按请求指纹自动识别',
};

/** endpoint / 接口码 -> 人话（请求走的是哪类接口） */
const ENDPOINT_LABELS: Record<string, string> = {
    // ---- 正常业务接口 ----
    chat: '对话补全',
    chat_completions: '对话补全',
    responses: 'Responses 接口',
    messages: 'Messages 接口',
    gemini: 'Gemini 生成',
    gemini_generate_content: 'Gemini 生成',
    gemini_stream_generate_content: 'Gemini 流式生成',
    images: '图片生成',
    images_generations: '图片生成',
    images_edits: '图片编辑',
    images_generations_async: '异步图片生成',
    images_edits_async: '异步图片编辑',
    images_midjourney: 'Midjourney 图片生成',
    images_midjourney_task: 'Midjourney 任务查询',
    videos: '视频生成',
    videos_create: '视频生成',
    videos_poll: '视频进度查询',
    videos_content: '视频内容',
    embeddings: '向量嵌入',
    // ---- 连通性测试（model test）----
    model_test: '连通性测试',
    model_test_chat: '连通性测试（对话）',
    model_test_responses: '连通性测试（Responses）',
    model_test_anthropic_messages: '连通性测试（Messages）',
    model_test_gemini: '连通性测试（Gemini）',
    model_test_embeddings: '连通性测试（向量）',
};

function lookup(map: Record<string, string>, raw: string | undefined): string | undefined {
    const key = raw?.trim();
    if (!key) return undefined;
    return map[key];
}

/**
 * 新错误码是 moxia_*；历史日志行里还是 octopus_*。两者在展示层归到同一支：
 * 查字典、判类别都用它，但绝不回写任何一行历史内容。
 */
const BRANDED_CODE_PREFIXES = ['moxia_', 'octopus_'] as const;

export function canonicalBrandedCode(code: string | undefined): string {
    const key = code?.trim() ?? '';
    for (const prefix of BRANDED_CODE_PREFIXES) {
        if (key.startsWith(prefix)) return `moxia_${key.slice(prefix.length)}`;
    }
    return key;
}

/**
 * 英文机器码（snake_case / kebab-case）退化成稍微像人话的样子：下划线/连字符换空格。
 * 仅作兜底——查得到字典的永远优先用字典中文，不把生 `model_not_found` 直接糊脸。
 */
function prettifyRawCode(raw: string): string {
    return raw.replace(/[_-]+/g, ' ').trim();
}

/**
 * 从 error_strategy 里取 `reason=xxx`。后端把「选路为什么没成」编码在这个分号串里
 * （如 `local_route_selection;reason=no_candidates;upstream_forwarded=false`），
 * 只有 reason 的部分值对运维有意义，其余是内部标记。
 */
function strategyReason(strategy: string | undefined): string {
    const raw = strategy?.trim();
    if (!raw) return '';
    for (const part of raw.split(';')) {
        const [key, value] = part.split('=');
        if (key?.trim().toLowerCase() === 'reason') return value?.trim().toLowerCase() ?? '';
    }
    return '';
}

/** 是不是「连通性测试」类日志（model_test / model_test_xxx）。 */
export function isModelTestEndpoint(endpoint: string | undefined): boolean {
    return (endpoint?.trim() ?? '').startsWith('model_test');
}

/**
 * 断路器主动探测（P3）在 Relay Logs 里的固定标记。
 *
 * 取值来自后端 internal/modeltest/circuit_probe.go 的 `CircuitProbeMarker`：探测行把
 * request_endpoint 写成它，error_strategy 的第一段也是它。它是稳定对外字符串。
 *
 * 只在这里认字符串，文案由调用方用 i18n 给（`log.card.probeMarker`）：
 * 探测行该不该被当成普通请求看是逻辑，叫什么名字是翻译。
 */
export const CIRCUIT_PROBE_MARKER = 'circuit_probe';

/** 这一行是不是断路器探测：先看 request_endpoint，再看 error_strategy 的首段。 */
export function isCircuitProbeLog(log: {
    request_endpoint?: string;
    request_path?: string;
    error_strategy?: string;
} | null | undefined): boolean {
    if (!log) return false;
    if ((log.request_endpoint?.trim() ?? '') === CIRCUIT_PROBE_MARKER) return true;
    if ((log.request_path?.trim() ?? '') === CIRCUIT_PROBE_MARKER) return true;
    const strategy = log.error_strategy?.trim() ?? '';
    return strategy === CIRCUIT_PROBE_MARKER || strategy.startsWith(`${CIRCUIT_PROBE_MARKER};`);
}

/** endpoint 码翻人话；model_test 前缀统一归「连通性测试」，查不到就轻量美化。 */
export function humanizeEndpoint(endpoint: string | undefined): string | undefined {
    const key = endpoint?.trim();
    if (!key) return undefined;
    if (ENDPOINT_LABELS[key]) return ENDPOINT_LABELS[key];
    if (key.startsWith('model_test')) return '连通性测试';
    return prettifyRawCode(key);
}

/** 错误码翻人话；查不到就轻量美化（下划线换空格），不裸糊机器码。 */
export function humanizeErrorCode(code: string | undefined): string | undefined {
    const key = code?.trim();
    if (!key) return undefined;
    return ERROR_CODE_LABELS[key] ?? ERROR_CODE_LABELS[canonicalBrandedCode(key)] ?? prettifyRawCode(key);
}

export function humanizeUsageSource(source: string | undefined): string | undefined {
    const raw = source?.trim();
    if (!raw) return undefined;
    return lookup(USAGE_SOURCE_LABELS, raw) ?? prettifyRawCode(raw);
}

export function humanizeUsageReason(reason: string | undefined): string | undefined {
    const raw = reason?.trim();
    if (!raw) return undefined;
    return lookup(USAGE_REASON_LABELS, raw) ?? prettifyRawCode(raw);
}

export function humanizeSessionSource(source: string | undefined): string | undefined {
    const raw = source?.trim();
    if (!raw) return undefined;
    return lookup(SESSION_SOURCE_LABELS, raw) ?? prettifyRawCode(raw);
}

/**
 * 客户端识别: 把调用端 User-Agent 解析成人类可读的客户端名。
 *
 * 服务端只存原始 UA(对齐 new-api/axonhub 的做法), 映射在前端做——客户端生态
 * 漂移时改这里即可, 不动库表。识别不出的 UA 完整展示原样字符串, 不猜；换行交给卡片。
 * 顺序按「最具体的在前」: claude-cli 必须先于泛 claude, codex_cli_rs 先于 codex。
 *
 * 关于「不猜」的一个例外（必须说明，否则看起来像自相矛盾）：识别不出时仍展示原文，
 * 但**先剥掉其中的网址**。理由：不少 CLI 的 UA 形如
 * `SomeClient/1.0.0 (https://github.com/org/repo)`，原文照搬会让一个内部客户端的
 * 名字在日志里变成一个指向外部仓库的链接——既误导（它并不是可点的资源链接），
 * 也把第三方身份带进了自己的面板。所以保留「哪个客户端」，只切掉「它的主页在哪」。
 *
 * 注意：**已知 UA 不重命名、不缩短**。用户要求识别不出的完整展示，就是为了能一眼
 * 看出是哪个客户端、哪个版本；把它折叠成 `DSH` 反而丢了信息，也让排障变难。
 */
const CLIENT_LABELS: Array<[pattern: RegExp, label: string]> = [
    [/^claude-cli\//i, 'Claude CLI'],
    [/^codex_cli_rs|^codex_cli|^codex-tui|^codex_exec|^codex\//i, 'Codex CLI'],
    [/^codex/i, 'Codex'],
    [/^claude/i, 'Claude'],
    [/cursor/i, 'Cursor'],
    [/cherrystudio|^cherry/i, 'Cherry Studio'],
    [/continue\//i, 'Continue'],
    [/^cline/i, 'Cline'],
    [/^roo/i, 'Roo Code'],
    [/windsurf/i, 'Windsurf'],
    [/^dsh\//i, 'DSH'],
    [/^pi\//i, 'Pi'],
    // 更具体的客户端名先于 vscode / 浏览器等通用匹配；短名一律加边界，避免 token 子串误判。
    [/^gemini[-_ ]?cli\b/i, 'Gemini CLI'],
    [/^kilo[-_ ]?code\b/i, 'Kilo Code'],
    [/^open[-_ ]?code\b/i, 'OpenCode'],
    [/^open[-_ ]?claw\b/i, 'OpenClaw'],
    [/lobechat|^lobehub/i, 'LobeChat'],
    [/^zed\b/i, 'Zed'],
    [/^github[-_ ]?copilot|^copilot/i, 'GitHub Copilot'],
    [/^trae\b/i, 'Trae'],
    [/^antigravity\b/i, 'Antigravity'],
    [/^kiro\b/i, 'Kiro'],
    [/^amp\b/i, 'Amp'],
    [/^goose\b/i, 'Goose'],
    [/^qoder\b/i, 'Qoder'],
    [/^chatbox\b/i, 'ChatBox'],
    [/^(?:nextchat|chatgpt[-_ ]?next[-_ ]?web)\b/i, 'NextChat'],
    [/^postman/i, 'Postman'],
    [/^apifox/i, 'Apifox'],
    [/vscode|^code\//i, 'VS Code'],
    [/^mozilla\//i, '浏览器'],
    [/python-requests|^python\//i, 'Python'],
    [/^node|^axios|^undici/i, 'Node.js'],
    [/^go-http-client/i, 'Go'],
    [/^okhttp|^java\//i, 'Java'],
    [/^curl\//i, 'curl'],
    [/^wget/i, 'wget'],
];

/**
 * 匹配 UA / 备注里夹带的网址：http(s)://... 或裸露的 github.com/... 等。
 *
 * `\+?` 不是可有可无的：RFC 9110 的注释语法里，括号内以 `+` 开头表示"附加信息"，
 * 真实 UA 大量写成 `Client/1.0 (+https://github.com/org/repo)`。少了这一个字符，
 * 剥完网址会留下一个孤零零的 `(+`，客户端名变成 `deepseek-harness/0.1.5-rc.2 (+`。
 */
const UA_URL_PATTERN = /\s*\(?\s*\+?\s*(?:https?:\/\/|www\.)[^\s)]+\s*\)?|\s*\(?\s*\+?\s*(?:github|gitlab|gitee)\.com\/[^\s)]+\s*\)?/gi;

/**
 * 切掉字符串里的网址，并收干净残留的空括号和多余空格。
 * 只用于展示，不参与任何判定，也不回写数据库。
 */
export function stripUrls(value: string | undefined): string | undefined {
    const raw = value?.trim();
    if (!raw || !UA_URL_PATTERN.test(raw)) {
        // 必须重置 lastIndex：上面用了 /g 的正则，test 会推进它。
        UA_URL_PATTERN.lastIndex = 0;
        return raw || undefined;
    }
    UA_URL_PATTERN.lastIndex = 0;
    const cleaned = raw
        .replace(UA_URL_PATTERN, ' ')
        .replace(/\(\s*\)/g, ' ')   // 网址被挖走后留下的空括号
        .replace(/\s+/g, ' ')
        .replace(/\s*([,;:])\s*$/g, '')  // 剥完后尾随的分隔符
        .trim();
    // 整串只有网址（如备注里只填了个链接）时，宁可显示空也不要露出外部地址。
    return cleaned || undefined;
}

export function humanizeClient(ua: string | undefined): string | undefined {
    const raw = ua?.trim();
    if (!raw) return undefined;
    for (const [pattern, label] of CLIENT_LABELS) {
        if (pattern.test(raw)) return label;
    }
    // 认不出来就照实展示，但先剥掉网址，避免客户端名变成一个外部链接。
    return stripUrls(raw);
}

/**
 * 一句话「锅在谁」结论。
 *
 * 判定优先级（从最明确到兜底）：
 *   1. 成功 / 部分成功
 *   2. 客户端自己的问题（取消 / 超时 / 空请求）
 *   3. 本网关配置或调度问题（没渠道 / 熔断 / 全失败）
 *   4. 上游问题（认证失败 / 限流 / 5xx / 繁忙等）
 *   5. 上游说请求本身有问题（400）
 *   6. 实在判不出来的兜底
 */
export interface LogVerdict {
    /** 'success' | 'warn' | 'client' | 'config' | 'upstream' | 'request' | 'unknown' */
    kind: 'success' | 'warn' | 'client' | 'config' | 'upstream' | 'request' | 'unknown';
    /** 给小白看的一句话结论（已含 emoji 前缀）。 */
    text: string;
}

export function getLogVerdict(
    log: RelayLog,
    severity: 'success' | 'warn' | 'error',
): LogVerdict {
    if (severity === 'success') {
        return { kind: 'success', text: '✅ 成功' };
    }
    if (severity === 'warn') {
        // Pinpoint which channels failed and which rescued the request.
        const attempts = log.attempts ?? [];
        const failedNames = new Set<string>();
        let rescueName = '';
        for (const a of attempts) {
            const name = a.channel_name ?? '';
            if (!name) continue;
            if (a.status === 'failed' && a.msg !== 'raced_out') failedNames.add(name);
            else if (a.status === 'success') rescueName = name;
        }
        if (failedNames.size > 0 && rescueName) {
            const failedList = [...failedNames].join('、');
            if (attempts.some(a => a.msg === 'raced_out' || ('dispatch_mode' in a && a.dispatch_mode === 'race'))) {
                return { kind: 'warn', text: '⚠️ 有并发竞速。失败渠道：' + failedList + '；最终成功：' + rescueName + '。' };
            }
            return {
                kind: 'warn',
                text: `⚠️ 渠道「${failedList}」失败 → 自动切换到「${rescueName}」成功`,
            };
        }
        return {
            kind: 'warn',
            text: attempts.some(a => a.msg === 'raced_out') ? '⚠️ 存在并发竞速，取消的候选不计失败。' : '⚠️ 部分渠道失败，重试成功',
        };
    }

    // 连通性测试（model test）失败：直给一句直白结论，不套上游/客户端那套话术。
    if (isModelTestEndpoint(log.request_endpoint) || isModelTestEndpoint(log.request_path)) {
        return {
            kind: 'config',
            text: '❌ 连接失败，请检查渠道密钥、模型名和服务状态。',
        };
    }
    const code = canonicalBrandedCode(log.error_code);
    const status = log.error_status ?? 0;

    // 2. 客户端侧
    if (code === 'moxia_request_canceled') return { kind: 'config', text: '管理员已终止请求。' };
    if (code === 'moxia_client_canceled') {
        return { kind: 'client', text: '❌ 客户端已取消请求。' };
    }
    if (code === 'moxia_client_timeout') {
        return { kind: 'client', text: '❌ 客户端等待超时，已断开连接。' };
    }
    if (code === 'client_empty_request') {
        return { kind: 'client', text: '❌ 客户端发送了空请求。' };
    }

    // 3. 本网关配置 / 调度侧
    if (code === 'moxia_route_unresolved') {
        const reason = strategyReason(log.error_strategy);
        if (reason === 'no_candidates') {
            return {
                kind: 'config',
                text: '❌ 此模型所在分组没有可用渠道。请在「渠道」中为它启用一个渠道。',
            };
        }
        if (reason === 'route_unconfigured') {
            return {
                kind: 'config',
                text: '❌ 模型未匹配到分组，请检查模型名和方案中的渠道设置。',
            };
        }
        return {
            kind: 'config',
            text: '❌ 没有可用渠道，请求未发出。',
        };
    }
    if (code === 'moxia_model_not_supported') {
        return {
            kind: 'config',
            text: '❌ 当前 API Key 不允许使用此模型。请修改允许的模型或更换 Key。',
        };
    }
    if (code === 'moxia_request_unparsable') {
        return {
            kind: 'client',
            text: '❌ 请求过大或格式有误，未转发。',
        };
    }
    // 用户×方案请求次数限制（next-1129b）：也是「上游一次没打」的本地拒绝，
    // 不归到上游；必须排在下面的 status===429（上游限流）之前，否则会被误读成渠道故障（报告 R24）。
    if (code === 'request_limited') {
        return {
            kind: 'config',
            text: '❌ 当前方案的请求次数已达上限（429）。本次未转发、不扣额度，请稍后重试。',
        };
    }
    if (code === 'moxia_no_available_channel') {
        return { kind: 'config', text: '❌ 没有可用渠道，请检查此模型是否已绑定启用中的渠道。' };
    }
    if (code === 'moxia_channel_circuit_open') {
        return { kind: 'config', text: '❌ 渠道连续出错，已暂停使用。请稍后重试或检查渠道密钥和服务状态。' };
    }
    if (code === 'moxia_all_channels_failed') {
        return { kind: 'config', text: '❌ 所有渠道均失败。展开查看各渠道的错误。' };
    }
    if (code === 'channel_rate_limited') {
        return { kind: 'config', text: '❌ 所有渠道当前繁忙（并发/RPM 已满），本次请求未转发，请稍后重试。' };
    }

    // 4. 上游侧
    if (code === 'moxia_first_token_timeout') {
        return { kind: 'upstream', text: '❌ 服务商首字响应超时。' };
    }
    if (code === 'moxia_upstream_auth_failed' || status === 401 || status === 403) {
        return { kind: 'upstream', text: '❌ 认证失败，请检查渠道密钥是否有效、权限是否足够。' };
    }
    if (code === 'moxia_upstream_rate_limited' || status === 429) {
        return { kind: 'upstream', text: '❌ 服务商已限流，请稍后重试。' };
    }
    if (code === 'moxia_upstream_stream_timeout' || code === 'moxia_upstream_stream_error') {
        return { kind: 'upstream', text: '❌ 服务商回复中断或超时。' };
    }
    if (
        code === 'moxia_upstream_unavailable' ||
        code === 'service_busy' ||
        code === 'moxia_upstream_non_2xx' ||
        status >= 500
    ) {
        return { kind: 'upstream', text: '❌ 服务繁忙或暂无可用账号，请稍后重试。' };
    }

    // 5. 上游说请求本身有问题
    if (code === 'moxia_upstream_bad_request' || status === 400) {
        return { kind: 'request', text: '❌ 服务商拒绝了请求，请检查模型名和请求参数。' };
    }

    // 6. 兜底
    return {
        kind: 'unknown',
        text: '❌ 请求失败，展开「技术详情」查看原因。',
    };
}
export * from './echo-comparison';
