import type { LLMInfo } from '@/api/endpoints/model';

/** String form of every editable price field, as held by the edit dialog. */
export type PriceEditValues = {
    input: string;
    output: string;
    cache_read: string;
    cache_write: string;
    per_call: string;
};

export function toPriceEditValues(model: LLMInfo): PriceEditValues {
    return {
        input: model.input.toString(),
        output: model.output.toString(),
        cache_read: model.cache_read.toString(),
        cache_write: model.cache_write.toString(),
        per_call: (model.per_call ?? 0).toString(),
    };
}

/** 五个价格字段：四项 token 价 + 每请求价，共用同一套非负校验。 */
export const PRICE_FIELDS = ['input', 'output', 'cache_read', 'cache_write', 'per_call'] as const;
export type PriceField = (typeof PRICE_FIELDS)[number];

/**
 * 解析单个价格输入框。空串 = 0（沿用旧行为：清空就不计费）；
 * 负数 / NaN / Infinity / 非数字一律 null——调用方必须自己报错，不能静默改成别的数。
 */
export function parsePriceInput(raw: string): number | null {
    const trimmed = raw.trim();
    if (trimmed === '') return 0;
    const value = Number(trimmed);
    if (!Number.isFinite(value) || value < 0) return null;
    return value;
}

/** 五格里第一个非法字段（全合法返回 null）。提交前与 payload 构造前都要过这一关。 */
export function firstInvalidPriceField(values: PriceEditValues): PriceField | null {
    for (const field of PRICE_FIELDS) {
        if (parsePriceInput(values[field]) === null) return field;
    }
    return null;
}

/**
 * Build the /model/update body. Always carries per_call: the backend merges
 * onto the stored row, but sending it keeps the dialog the source of truth and
 * lets an admin clear it.
 */
export function buildModelUpdatePayload(name: string, values: PriceEditValues): LLMInfo {
    // 非法值直接报错：不许把 -5 / NaN / Infinity 静默改成 0 或 5 再写出去。
    // 空白格仍按 0（= 不计费）处理，与旧行为一致。
    const invalid = firstInvalidPriceField(values);
    if (invalid) throw new Error(`invalid price value: ${invalid}`);
    const num = (value: string) => parsePriceInput(value) ?? 0;
    return {
        name,
        input: num(values.input),
        output: num(values.output),
        cache_read: num(values.cache_read),
        cache_write: num(values.cache_write),
        per_call: num(values.per_call),
    };
}
