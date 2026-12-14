// 拦截记录里「原文」的可读化：只做结构识别，一个字都不改。
//
// 口径（Track 6 审查页重做）：
//   - 认识 OpenAI chat（messages + content blocks）、Responses（input 字符串或数组）、
//     Anthropic（system + messages）、Gemini（contents.parts）、纯 prompt 五种请求体；
//   - 每个角色、每段文字都**原样**返回：不 trim、不 mask、不替换敏感词、不截断；
//   - 不是 JSON / 认不出结构 → readable=false，界面按原始报文显示（仍然原样）。
//
// 纯函数，不依赖 React / i18n：npm test（tests/risk-audit-sample-view.test.cjs）直接测它。

/** 一段可读原文：role 是报文里的原值（缺省为空串），text 是那一段的完整原文。 */
export type SampleMessage = { role: string; text: string };

/** 提取结果：readable=false 时 messages 为空，调用方回退显示原始报文。 */
export type SampleExtract = { readable: boolean; messages: SampleMessage[] };

const isRecord = (value: unknown): value is Record<string, unknown> =>
    typeof value === 'object' && value !== null && !Array.isArray(value);

/**
 * content 里的纯文本段：字符串原样一段；块数组按顺序取 text 块（OpenAI text / Anthropic text /
 * Responses input_text|output_text 都带 text 字段）；tool_result 之类嵌套 content 递归进去。
 * 图片、音频、工具调用等没有 text 的块跳过——不编造文字。
 */
function textSegments(content: unknown): string[] {
    if (typeof content === 'string') return [content];
    if (!Array.isArray(content)) return [];
    return content.flatMap((block) => {
        if (typeof block === 'string') return [block];
        if (!isRecord(block)) return [];
        if (typeof block.text === 'string') return [block.text];
        if ('content' in block) return textSegments(block.content);
        return [];
    });
}

function pushRole(messages: SampleMessage[], role: unknown, content: unknown): void {
    const name = typeof role === 'string' ? role : '';
    for (const text of textSegments(content)) messages.push({ role: name, text });
}

function parseJSON(raw: string): unknown {
    try {
        return JSON.parse(raw);
    } catch {
        return undefined;
    }
}

export function extractReadableMessages(raw: string): SampleExtract {
    const body = parseJSON(raw);
    const messages: SampleMessage[] = [];
    if (!isRecord(body)) return { readable: false, messages };

    // Anthropic：system 是独立的顶层字段（字符串或 text 块数组），排在对话前面。
    if ('system' in body) pushRole(messages, 'system', body.system);

    // OpenAI chat（messages）与 Anthropic messages 同一形状：role + content（字符串或块数组）。
    if (Array.isArray(body.messages)) {
        for (const item of body.messages) {
            if (!isRecord(item)) continue;
            pushRole(messages, item.role, item.content);
        }
    }

    // OpenAI Responses：input 可以是字符串，也可以是 [{role, content}, {type:'message', ...}]。
    if (typeof body.input === 'string') {
        messages.push({ role: '', text: body.input });
    } else if (Array.isArray(body.input)) {
        for (const item of body.input) {
            if (typeof item === 'string') {
                messages.push({ role: '', text: item });
                continue;
            }
            if (!isRecord(item)) continue;
            pushRole(messages, item.role, item.content);
        }
    }

    // Gemini：contents[].parts[].text（role 原样保留，常见为 user / model）。
    if (Array.isArray(body.contents)) {
        for (const item of body.contents) {
            if (!isRecord(item) || !Array.isArray(item.parts)) continue;
            const role = typeof item.role === 'string' ? item.role : '';
            for (const part of item.parts) {
                if (isRecord(part) && typeof part.text === 'string') messages.push({ role, text: part.text });
            }
        }
    }

    // 纯 prompt：只有一段文字，没有角色。
    if (typeof body.prompt === 'string') messages.push({ role: '', text: body.prompt });

    return { readable: messages.length > 0, messages };
}

/** 人类原话优先（user / human），其次第一条；都没有（或第一段是空串）才回退整段原始报文。 */
const HUMAN_ROLE = /(?:^|[^a-z])(?:user|human)(?:[^a-z]|$)/i;

export function samplePreviewText(raw: string): string {
    const { messages } = extractReadableMessages(raw);
    const human = messages.find((message) => HUMAN_ROLE.test(message.role));
    const pick = human ?? messages[0];
    const preview = pick?.text || raw;
    const chars = Array.from(preview.slice(0, 194));
    return chars.length > 96 ? chars.slice(0, 96).join('') + '…' : preview;
}
