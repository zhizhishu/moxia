// 请求前拦截的「回给客户端的口径」字段（block_response_mode / block_message），外加一层
// 未知顶层键的保真：parse / serialize 只做形状转换，默认值与校验口径都在后端
// （internal/relay/requestaudit/block_response.go）。纯模块、零 import：node --test 直接跑它
// （原生类型剥离只认可擦除语法，别在这里引入运行时依赖）。

export type BlockResponseMode = 'friendly_refusal' | 'http_400';

/** 没配 block_message 时回给客户端的文案：与 requestaudit.DefaultBlockMessage 逐字一致。 */
export const DEFAULT_BLOCK_MESSAGE = '触发违规，无法生成内容';

/** 没配 block_response_mode 时的口径：HTTP 200 的助手拒答（旧口径是 http_400）。 */
export const DEFAULT_BLOCK_RESPONSE_MODE: BlockResponseMode = 'friendly_refusal';

/** 文案上限按码点算（与后端 utf8.RuneCountInString 同口径）：超了后端整份配置拒收，前端只挡不截断。 */
export const MAX_BLOCK_MESSAGE_LENGTH = 500;

/**
 * parseRequestAuditConfig 读的全部顶层键 ∪ serializeRequestAuditConfig 写的全部顶层键
 * ∪ 这两个 guard 字段。不在这张表里的顶层键一律原样带回去（别的车道新加的键也一样）：
 * 一次 UI 保存不能把它们静默抹掉。
 */
export const REQUEST_AUDIT_KNOWN_KEYS: readonly string[] = [
    'enabled', 'channel_id', 'model', 'threshold', 'scope',
    'channel_ids', 'plan_ids', 'plan_channels',
    'exclude_plan_ids', 'exclude_channel_ids', 'exclude_plan_channels',
    'openai', 'rules', 'text_retention_days', 'row_retention_days',
    'block_response_mode', 'block_message',
];

/** guard 字段 + 未识别的顶层键（passthrough）。两个字段缺省 = 后端默认：友好拒绝 + 默认文案。 */
export type RequestAuditGuardFields = {
    block_response_mode?: BlockResponseMode;
    block_message?: string;
    /** 不在 REQUEST_AUDIT_KNOWN_KEYS 里的顶层键，值原样保留（序列化时写在最前，core 永远盖过它）。 */
    passthrough?: Record<string, unknown>;
};

/** 方式去空白、大小写不敏感；空 / 非法 / 非字符串 → undefined（写错的值后端本来就拒收，前端不替它猜）。 */
export function normalizeBlockResponseMode(value: unknown): BlockResponseMode | undefined {
    const mode = typeof value === 'string' ? value.trim().toLowerCase() : '';
    if (mode === 'friendly_refusal' || mode === 'http_400') return mode;
    return undefined;
}

/** 文案只去空白、不截断（截断会把管理员写超的配置悄悄改成能存的样子）：空 → undefined。 */
export function normalizeBlockMessage(value: unknown): string | undefined {
    const message = typeof value === 'string' ? value.trim() : '';
    return message === '' ? undefined : message;
}

/** 界面显示用的生效方式：空 / 非法值都按默认友好拒绝，调用方不必先判空。 */
export function effectiveBlockResponseMode(fields: RequestAuditGuardFields): BlockResponseMode {
    return normalizeBlockResponseMode(fields.block_response_mode) ?? DEFAULT_BLOCK_RESPONSE_MODE;
}

/** 界面显示用的生效文案：空值按默认文案。 */
export function effectiveBlockMessage(fields: RequestAuditGuardFields): string {
    return normalizeBlockMessage(fields.block_message) ?? DEFAULT_BLOCK_MESSAGE;
}

/** 超长只挡提交，不自动截断。 */
export function blockMessageTooLong(message: string): boolean {
    return [...message].length > MAX_BLOCK_MESSAGE_LENGTH;
}

/** 从原始设置对象取 guard 字段与未知键：没值的键不出现，没有未知键就不出现 passthrough。 */
export function parseRequestAuditGuardFields(record: Record<string, unknown>): RequestAuditGuardFields {
    const fields: RequestAuditGuardFields = {};
    const mode = normalizeBlockResponseMode(record.block_response_mode);
    const message = normalizeBlockMessage(record.block_message);
    if (mode) fields.block_response_mode = mode;
    if (message) fields.block_message = message;
    const passthrough: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(record)) {
        if (!REQUEST_AUDIT_KNOWN_KEYS.includes(key)) passthrough[key] = value;
    }
    if (Object.keys(passthrough).length > 0) fields.passthrough = passthrough;
    return fields;
}

/** 序列化前合并：passthrough 最前（core 永远盖过它），guard 字段归一后写最后；空 / 非法就不写，交给后端默认。 */
export function withRequestAuditGuardFields(core: Record<string, unknown>, fields: RequestAuditGuardFields): Record<string, unknown> {
    const passthrough: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(fields.passthrough ?? {})) {
        if (!REQUEST_AUDIT_KNOWN_KEYS.includes(key)) passthrough[key] = value;
    }
    const mode = normalizeBlockResponseMode(fields.block_response_mode);
    const message = normalizeBlockMessage(fields.block_message);
    return {
        ...passthrough,
        ...core,
        ...(mode ? { block_response_mode: mode } : {}),
        ...(message ? { block_message: message } : {}),
    };
}
