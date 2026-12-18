import { credentialIssue, inspectKey, MAX_KEY_BYTES, MAX_KEY_COUNT, looksLikeKey, overKeyBudget, stripBearer, type DecodeIssue } from './key-base64';

type ImportResult = { keys: string[]; decoded: number; removed: number; issue?: DecodeIssue };
const bad = (issue: DecodeIssue): ImportResult => ({ keys: [], decoded: 0, removed: 0, issue });

// Each field is inspected exactly once; never feed decoded values back into the detector.
export function importKeyFields(fields: string[], confirm = false): ImportResult {
    if (fields.length > MAX_KEY_COUNT) return bad('limit');
    const entries: string[] = [];
    let bytes = 0;
    for (const field of fields) {
        if (field.length + bytes > MAX_KEY_BYTES) return bad('limit');
        bytes += new TextEncoder().encode(field).length;
        if (bytes > MAX_KEY_BYTES) return bad('limit');
        if (!field.trimStart().startsWith('[')) { entries.push(field); continue; }
        let list: unknown;
        try { list = JSON.parse(field); } catch { return bad('invalid'); }
        if (!Array.isArray(list) || !list.length || !list.every((s) => typeof s === 'string' && s.trim() && !/[\r\n]/.test(s) && !s.trimStart().startsWith('['))) return bad('invalid');
        if (list.length + entries.length > MAX_KEY_COUNT) return bad('limit');
        entries.push(...list);
    }
    if (entries.length > MAX_KEY_COUNT) return bad('limit');
    const seen = new Set<string>();
    let decoded = 0, removed = 0, expanded = 0;
    for (const field of entries) {
        const raw = stripBearer(field);
        if (!raw) continue;
        const result = inspectKey(raw);
        if (result.kind === 'blocked') return bad(result.issue);
        if (/^Basic\s/i.test(raw)) return bad('invalid');
        const convert = result.kind === 'auto' || (confirm && result.kind === 'confirm');
        const values = convert ? result.keys : [raw];
        if (convert) decoded += 1;
        expanded += values.length;
        if (expanded > MAX_KEY_COUNT) return bad('limit');
        for (const value of values) {
            if (seen.has(value)) removed += 1;
            else seen.add(value);
        }
    }
    return { keys: [...seen], removed, decoded };
}

export function parseKeyInput(input: string): ImportResult {
    if (overKeyBudget(input)) return bad('limit');
    const raw = input.trim();
    if (!raw) return importKeyFields([]);
    const issue = credentialIssue(raw);
    if (issue) return bad(issue);
    // Embedded object/PEM in a mixed list must not be split into key fragments.
    if (raw.startsWith('[')) return importKeyFields([raw]);
    if (/[{}]/.test(raw) && !/^\$\{\w+\}$/.test(raw)) return bad('invalid');
    return importKeyFields(raw.split(/[\r\n,]+/).map((x) => {
        const clean = x.replace(/[\u200B-\u200D\uFEFF]/g, '');
        return x !== clean && looksLikeKey(clean) ? clean : x;
    }));
}
