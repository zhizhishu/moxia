import { inspectKey, MAX_KEY_BYTES, MAX_KEY_COUNT, overKeyBudget, type DecodeIssue } from './key-base64';

type CsvRecord = { line: number; fields: string[] };
export const CSV_HEADER = ['type', 'name', 'baseurl', 'apikey', 'supportedmodels', 'defaulttestmodel'];

/** RFC4180：引号包裹、"" 转义、引号内换行都认；行号记的是这条记录起始行。 */
export function scanCsv(text: string): { records: CsvRecord[]; error?: { line: number; message: string } } {
    const records: CsvRecord[] = [];
    let fields: string[] = [], field = '', quoted = false, afterQuote = false, started = false, line = 1, recordLine = 1;
    for (let index = 0; index < text.length; index += 1) {
        const char = text[index];
        if (quoted) {
            if (char !== '"') { if (char === '\n') line += 1; field += char; }
            else if (text[index + 1] === '"') { field += '"'; index += 1; }
            else { quoted = false; afterQuote = true; }
            continue;
        }
        if (afterQuote && char !== ',' && char !== '\n' && char !== '\r') return { records, error: { line, message: 'CSV 引号结束后只能是分隔符或换行' } };
        if (char === '"') {
            if (field) return { records, error: { line, message: 'CSV 双引号必须从字段开头开始' } };
            quoted = true; started = true; continue;
        }
        if (char === '\r' && text[index + 1] !== '\n') return { records, error: { line, message: 'CSV 换行格式错误' } };
        if (char === '\r') continue;
        if (char === '\n') {
            fields.push(field);
            if (started || fields.length > 1 || fields[0].trim() !== '') records.push({ line: recordLine, fields });
            fields = []; field = ''; afterQuote = false; started = false; line += 1; recordLine = line;
            continue;
        }
        if (char === ',') { fields.push(field); field = ''; afterQuote = false; started = true; continue; }
        if (char !== '\r') { field += char; started = true; }
    }
    if (quoted) return { records, error: { line: recordLine, message: 'CSV 里有没闭合的双引号' } };
    if (started) { fields.push(field); records.push({ line: recordLine, fields }); }
    return { records };
}

type CsvIssue = DecodeIssue | 'csvInvalid' | 'csvMulti';
export type PreparedCSV = { error: CsvIssue } | { count: number; text?: string };

export function preprocessCSV(text: string): PreparedCSV {
    if (overKeyBudget(text)) return { error: 'limit' };
    const { records, error } = scanCsv(text.replace(/^\uFEFF/, ''));
    const [header, ...rows] = records;
    if (error || !header || header.fields.length !== CSV_HEADER.length
        || !header.fields.every((x, i) => x.trim().toLowerCase() === CSV_HEADER[i])) return { error: 'csvInvalid' };
    if (rows.length > MAX_KEY_COUNT) return { error: 'limit' };
    let count = 0;
    for (const { fields } of rows) {
        if (fields.length !== CSV_HEADER.length) return { error: 'csvInvalid' };
        const raw = fields[3].trim();
        const result = inspectKey(raw);
        if (result.kind === 'blocked') return { error: result.issue };
        if (/[\r\n,]/.test(raw) || raw.startsWith('[')) return { error: 'csvMulti' };
        if (/^Basic\s/i.test(raw)) return { error: 'invalid' };
        if (result.kind === 'ignore') continue;
        if (result.keys.length !== 1) return { error: 'csvMulti' };
        fields[3] = result.keys[0];
        count += 1;
    }
    if (!count) return { count };
    const quote = (cell: string) => /[",\r\n]/.test(cell) ? '"' + cell.replace(/"/g, '""') + '"' : cell;
    const output = records.map(({ fields }) => fields.map(quote).join(',')).join('\r\n') + '\r\n';
    return overKeyBudget(output) ? { error: 'limit' } : { count, text: output };
}

export async function prepareCSVFile(file: File): Promise<PreparedCSV> {
    if (file.size > MAX_KEY_BYTES) return { error: 'limit' };
    try { return preprocessCSV(new TextDecoder('utf-8', { fatal: true }).decode(await file.arrayBuffer())); }
    catch { return { error: 'csvInvalid' }; }
}
