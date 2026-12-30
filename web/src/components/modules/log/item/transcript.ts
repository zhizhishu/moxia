// A reading projection of the saved DTO, never a reconstruction of the wire body.
export type BodySide = 'request' | 'response';
export type ReadingPart = {
    kind: 'text' | 'media' | 'call' | 'result' | 'thinking' | 'refusal' | 'definition';
    label?: string;
    text?: string;
    payload?: unknown;
};
export type Turn = { role: string; index?: number; name?: string; parts: ReadingPart[] };
export type Transcript = {
    latest?: Turn;
    history: Turn[];
    current: Turn[];
    context: Turn[];
    definitions: ReadingPart[];
};

type RecordValue = Record<string, unknown>;
const roles = new Set(['user', 'assistant', 'model', 'system', 'developer', 'tool', 'function']);
const calls = new Set(['tool_use', 'server_tool_use', 'function_call', 'custom_tool_call', 'tool_call']);
const results = new Set(['tool_result', 'function_call_output', 'custom_tool_call_output', 'tool_call_output', 'web_search_tool_result']);
const media = new Set(['image', 'image_url', 'input_image', 'output_image', 'audio', 'input_audio', 'file', 'input_file', 'document', 'video_url']);

function invalid(): never {
    throw new Error('Unsupported saved body');
}
function record(value: unknown): RecordValue {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return invalid();
    return value as RecordValue;
}
function string(value: unknown) {
    return typeof value === 'string' ? value : invalid();
}
function list(value: unknown): unknown[] {
    return Array.isArray(value) ? value : invalid();
}
function nameOf(value: RecordValue) {
    const fn = value.function == null ? value : record(value.function);
    return [fn.name, value.tool_use_id ?? value.tool_call_id ?? value.call_id ?? value.id]
        .filter((v): v is string => typeof v === 'string' && !!v).join(' · ');
}
function tool(value: RecordValue, kind: 'call' | 'result' | 'definition', type?: string): ReadingPart {
    const name = nameOf(value);
    if (kind === 'call' && !name) return invalid();
    if (kind === 'result' && value.content == null && value.output == null && value.response == null) return invalid();
    if (kind === 'result' && value.content != null && typeof value.content !== 'string' && !Array.isArray(value.content)) return invalid();
    if (kind === 'definition' && !name && !value.type && !value.functionDeclarations) return invalid();
    return { kind, label: [type, name].filter(Boolean).join(' · '), payload: value };
}

function part(raw: unknown): ReadingPart {
    const value = record(raw);
    // Some saved provider responses use Gemini parts instead of content blocks.
    if (value.functionCall != null) return tool(record(value.functionCall), 'call', 'functionCall');
    if (value.functionResponse != null) return tool(record(value.functionResponse), 'result', 'functionResponse');
    if (value.inlineData != null || value.fileData != null) {
        return { kind: 'media', label: value.inlineData != null ? 'inlineData' : 'fileData', payload: value };
    }
    const type = value.type == null && typeof value.text === 'string' ? 'text' : string(value.type);
    if (results.has(type)) return tool(value, 'result', type);
    if (calls.has(type)) return tool(value, 'call', type);
    if (type === 'text' || type === 'input_text' || type === 'output_text') {
        return { kind: value.thought === true ? 'thinking' : 'text', text: string(value.text) };
    }
    if (type === 'refusal') return { kind: 'refusal', text: string(value.refusal) };
    if (type === 'thinking' || type === 'reasoning' || type === 'redacted_thinking') {
        return { kind: 'thinking', label: type, payload: value };
    }
    if (media.has(type) && [type, 'source', 'image_url', 'file_id', 'file_data', 'file_url', 'data', 'url']
        .some((key) => typeof value[key] === 'string' || (!!value[key] && typeof value[key] === 'object'))) {
        return { kind: 'media', label: type, payload: value };
    }
    return invalid();
}

function parts(content: unknown): ReadingPart[] {
    if (typeof content === 'string') return [{ kind: 'text', text: content }];
    return content == null ? [] : list(content).map(part);
}

function message(raw: unknown, index: number): Turn {
    const value = record(raw);
    if (value.truncated === true || value.status === 'incomplete') return invalid();
    const type = value.type == null ? '' : string(value.type);
    const role = value.role == null ? '' : string(value.role);
    // An explicit output item has its own type, not a fabricated user/assistant role.
    if (calls.has(type) || results.has(type) || type === 'reasoning') {
        return { role: role || type, index, parts: [part(value)] };
    }
    if (!roles.has(role) || (type && type !== 'message')) return invalid();
    const name = value.name == null ? undefined : string(value.name);
    if (role === 'tool' || role === 'function' || value.tool_call_id != null || value.tool_use_id != null) {
        return { role, index, name, parts: [tool(value, 'result')] };
    }
    const body = parts(value.content ?? value.parts);
    if (value.images != null) body.push(...list(value.images).map(part));
    if (value.audio != null) body.push({ kind: 'media', label: 'audio', payload: record(value.audio) });
    if (value.refusal) body.push({ kind: 'refusal', text: string(value.refusal) });
    if (value.reasoning_content || value.reasoning) {
        body.push({ kind: 'thinking', text: string(value.reasoning_content ?? value.reasoning) });
    }
    if (value.function_call != null) body.push(tool(record(value.function_call), 'call', 'function_call'));
    if (value.tool_calls != null) {
        for (const call of list(value.tool_calls)) body.push(tool(record(call), 'call', 'tool_calls'));
    }
    if (!body.some((item) => item.payload != null || item.text?.trim())) return invalid();
    return { role, index, name, parts: body };
}

function responseTurns(root: RecordValue): Turn[] {
    if (root.choices != null) {
        return list(root.choices).map((choice, i) => {
            const entry = record(choice);
            if (entry.finish_reason === 'length' || entry.truncated === true) return invalid();
            if (entry.message != null) return message(entry.message, i + 1);
            if (typeof entry.text === 'string' && entry.text.trim()) return { role: 'text', index: i + 1, parts: parts(entry.text) };
            return invalid(); // Never splice streaming deltas or infer a missing completion.
        });
    }
    if (root.output != null) return list(root.output).map((item, i) => message(item, i + 1));
    if (root.candidates != null) return list(root.candidates).map((entry, i) => message(record(entry).content, i + 1));
    if (root.role === 'assistant' || root.role === 'model') return [message(root, 1)];
    if (typeof root.output_text === 'string' && root.output_text.trim()) return [{ role: 'output_text', parts: parts(root.output_text) }];
    return invalid();
}

function isInput(item: ReadingPart) {
    return item.kind === 'media' || (item.kind === 'text' && !!item.text?.trim());
}

function requestTurns(root: RecordValue, view: Transcript) {
    for (const field of ['system', 'developer', 'instructions'] as const) {
        if (root[field] != null) view.context.push({ role: field, parts: parts(root[field]) });
    }
    for (const field of ['tools', 'functions'] as const) {
        if (root[field] == null) continue;
        for (const item of list(root[field])) view.definitions.push(tool(record(item), 'definition'));
    }
    const rows = list(root.messages ?? root.input ?? root.contents);
    const turns: Turn[] = [];
    let latest = -1;
    for (const [i, row] of rows.entries()) {
        const turn = message(row, i + 1);
        if (turn.role === 'system' || turn.role === 'developer') {
            view.context.push(turn);
            continue;
        }
        if (turn.role === 'user' && turn.parts.some(isInput)) latest = turns.length;
        turns.push(turn);
    }
    if (!turns.length) return invalid();
    if (latest === -1) {
        view.current = turns;
        return;
    }
    const focus = turns[latest];
    view.latest = { ...focus, parts: focus.parts.filter(isInput) };
    view.history = turns.slice(0, latest);
    // A user turn may mix a tool result with a real follow-up. Split the blocks,
    // retaining the original role and position on both projections.
    const extra = focus.parts.filter((item) => !isInput(item));
    if (extra.length) view.current.push({ ...focus, parts: extra });
    view.current = view.current.concat(turns.slice(latest + 1));
}

export function readTranscript(content: string, side: BodySide): Transcript | null {
    try {
        const root = record(JSON.parse(content, (_key, value: unknown) => {
            // Don't re-serialize a rounded ID or tool argument into a purported result.
            if (typeof value === 'number' && (!Number.isFinite(value) || (Number.isInteger(value) && !Number.isSafeInteger(value)))) return invalid();
            return value;
        }));
        if (root.truncated === true || root.output_incomplete === true || root.status === 'incomplete' || root.error != null) return null;
        if (side === 'response' && (root.stop_reason === 'max_tokens' || root.finish_reason === 'length')) return null;
        const view: Transcript = { history: [], current: [], context: [], definitions: [] };
        if (side === 'request') requestTurns(root, view);
        else {
            view.current = responseTurns(root);
            if (!view.current.length || view.current.some((turn) => turn.role === 'user' || turn.role === 'system' || turn.role === 'developer')) return null;
        }
        return view;
    } catch {
        // Unknown roles, malformed/truncated JSON or unsupported blocks: all or nothing.
        return null;
    }
}
