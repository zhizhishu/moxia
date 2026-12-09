/**
 * 渠道粘贴导入的文本层：把一段粘贴内容切成 RawBlock（地址 / 密钥 / 模型 / 名字 / 显式类型）。
 *
 * 只读文本：不执行命令、不展开变量、不读 @文件、不访问网络。这里只管「认出格式」——RFC4180 CSV、
 * JSON 五字段、静态 curl、标签行、固定多列、自由文本；认不出来就不猜，绝不把散文当密钥或模型。
 * 文本怎么变成一条渠道（类型/地址/模型/名字的规则）在 import-parser.ts；本文件只用 import type 引它
 * 的类型（擦除，运行时不存在环），运行时依赖只往 import-parser.ts 单向导出。
 */
import type { ChannelType } from '@/api/endpoints/channel/hooks/types';
import type { PasteIssue, PasteIssueLevel } from './import-parser';

/** 类型编号 = 后端 OutboundType = channels.type；这里只写数字、不引枚举运行时，node 测试才能直接
 *  load 本文件。4 号（火山）永久退役，编号不复用。 */
export const TYPE_CHAT = 0 as ChannelType;
export const TYPE_RESPONSES = 1 as ChannelType;
export const TYPE_ANTHROPIC = 2 as ChannelType;
export const TYPE_GEMINI = 3 as ChannelType;
export const TYPE_EMBEDDING = 5 as ChannelType;
export const TYPE_CUSTOM = 6 as ChannelType;
export const TYPE_SYSTEMONE = 7 as ChannelType;
// OpenAI 原生决策 / 风控端点渠道（8/9）：与 7 号 SystemOne（/v1/systemone）是不同协议。
export const TYPE_OPENAI_DECISIONS = 8 as ChannelType;
export const TYPE_OPENAI_MODERATION = 9 as ChannelType;
export const KNOWN_TYPES = new Set<ChannelType>([TYPE_CHAT, TYPE_RESPONSES, TYPE_ANTHROPIC, TYPE_GEMINI, TYPE_EMBEDDING, TYPE_CUSTOM, TYPE_SYSTEMONE, TYPE_OPENAI_DECISIONS, TYPE_OPENAI_MODERATION]);

const RAW_TYPE_ALIASES: Record<string, ChannelType> = {
    openai: TYPE_CHAT, deepseek: TYPE_CHAT, '0': TYPE_CHAT,
    openai_response: TYPE_RESPONSES, responses: TYPE_RESPONSES, '1': TYPE_RESPONSES,
    anthropic: TYPE_ANTHROPIC, deepseek_anthropic: TYPE_ANTHROPIC, '2': TYPE_ANTHROPIC,
    gemini: TYPE_GEMINI, '3': TYPE_GEMINI,
    embedding: TYPE_EMBEDDING, embeddings: TYPE_EMBEDDING, '5': TYPE_EMBEDDING,
    custom: TYPE_CUSTOM, '6': TYPE_CUSTOM,
    systemone: TYPE_SYSTEMONE, system_one: TYPE_SYSTEMONE, '7': TYPE_SYSTEMONE,
    openai_decisions: TYPE_OPENAI_DECISIONS, decisions: TYPE_OPENAI_DECISIONS, '8': TYPE_OPENAI_DECISIONS,
    openai_moderations: TYPE_OPENAI_MODERATION, openai_moderation: TYPE_OPENAI_MODERATION,
    moderations: TYPE_OPENAI_MODERATION, moderation: TYPE_OPENAI_MODERATION, '9': TYPE_OPENAI_MODERATION,
};
const RETIRED_TYPES = new Set(['4', 'volcengine', 'volc']);

export type BlockField = 'url' | 'key' | 'models' | 'name' | 'type';
/** 各分支统一落到这个中间形态；notes 是只有解析这一行时才知道的持久 issue（如 CSV 缺名字）。 */
export type RawBlock = { line: number; url?: string; name?: string; keys: string[]; models: string[]; type?: ChannelType; defaultModel?: string; notes: PasteIssue[] };
type CsvRecord = { line: number; fields: string[] };

export function blockAt(line: number): RawBlock {
    return { line, keys: [], models: [], notes: [] };
}

export function push(issues: PasteIssue[], field: string, level: PasteIssueLevel, code: string, message: string) {
    issues.push({ field, level, code, message });
}

/** 报错里引用用户原文时截短；地址先去掉查询串（?key=… 也是密钥）。 */
export function shorten(value: string, stripQuery = false): string {
    const text = String(value ?? '').replace(/\s+/g, ' ').trim();
    const safe = stripQuery ? text.replace(/\?[^\s]*/, '?…') : text;
    return safe.length > 60 ? `${safe.slice(0, 60)}…` : safe;
}

/** 只剥前缀的 Bearer；单独一个 Bearer 不是密钥（占位符表里另外拦）。 */
export function stripBearer(value: string): string {
    return String(value ?? '').trim().replace(/^bearer\s+/i, '').trim();
}

/** 裸 key 只认这些「明摆着是密钥」的前缀（掩码也按同一张表留前缀）；随便一个长单词绝不当密钥。 */
export const KEY_PREFIXES = ['sk-ant-', 'sk-proj-', 'sk-or-', 'sk-', 'sk_', 'aiza', 'key-', 'cr_', 'gsk_', 'xai-', 'hf_', 'pplx-', 'r8_', 'nvapi-', 'glsk_'];
export const PLACEHOLDERS = [/\$\{/, /^\$[A-Za-z_]\w*$/, /^<[^>]*>$/, /^bearer$/i, /^\{\{.*\}\}$/, /^(?:changeme|todo|tbd|none|null|undefined)$/i, /^(?:x{3,}|\.{3,}|\*{3,})$/i, /x{3,}$/i, /your[-_ ]?(?:api[-_ ]?)?key/i, /^(?:api[-_]?key|token|key)$/i];

export function isPlaceholder(value: string): boolean {
    const text = value.trim();
    return !text || PLACEHOLDERS.some((pattern) => pattern.test(text));
}

export function keyShapeOk(value: string): boolean {
    return value.length >= 8 && value.length <= 512 && /^[A-Za-z0-9._\-+/=:]+$/.test(value);
}

/** 裸 token 是否像密钥：先看明确前缀，再用长度与字符集兜一层。 */
export function looksLikeKey(token: string): boolean {
    const value = stripBearer(token);
    if (value.length < 12 || value.length > 512 || !/^[A-Za-z0-9._\-+/=]+$/.test(value)) return false;
    const lower = value.toLowerCase();
    return KEY_PREFIXES.some((prefix) => lower.startsWith(prefix));
}

export function hostOf(value: string): string {
    try { return new URL(value.trim()).hostname.toLowerCase(); } catch { return ''; }
}

export function isHttpUrl(value: string): boolean {
    try {
        const parsed = new URL(value);
        return (parsed.protocol === 'http:' || parsed.protocol === 'https:') && Boolean(parsed.hostname);
    } catch { return false; }
}

/** 类型名（CSV / JSON / 标签都走这张表）。空值、未知、退役 4 号都是明确的错，不猜。 */
export function typeFromAlias(raw: string): { type?: ChannelType; error?: string } {
    const value = raw.trim().toLowerCase();
    if (!value) return { error: '渠道类型为空' };
    if (RETIRED_TYPES.has(value)) return { error: `类型 ${raw.trim()} 已退役（4 号位置永久空着，不复用）` };
    const type = RAW_TYPE_ALIASES[value];
    return type === undefined ? { error: `不认识的渠道类型 ${raw.trim()}（可用 openai/anthropic/gemini/openai_response/embedding/custom/systemone/openai_decisions/openai_moderations）` } : { type };
}

/** 标签表：中英文都认，OPENAI_ / ANTHROPIC_ / GEMINI_ 前缀算「用户写下的协议」。 */
const LABEL_TABLE: Array<[BlockField, string[]]> = [
    ['url', ['地址', '网址', '接口地址', '接口', '域名', '基址', 'BASE_URL', 'API_URL', 'BASEURL', 'URL', 'ENDPOINT']],
    ['key', ['密钥', '秘钥', '令牌', 'API_KEY', 'AUTH_TOKEN', 'KEY', 'TOKEN']],
    ['models', ['模型列表', '模型', 'SUPPORTED_MODELS', 'MODEL_LIST', 'MODELS', 'MODEL']],
    ['name', ['渠道名称', '渠道名', '名称', '备注', 'CHANNEL_NAME', 'NAME']],
    ['type', ['协议', '类型', 'PROTOCOL', 'TYPE']],
];
const labelKey = (label: string) => label.toLowerCase().replace(/[_\-\s]/g, '');
const LABEL_FIELD = new Map<string, BlockField>(LABEL_TABLE.flatMap(([field, labels]) => labels.map((label) => [labelKey(label), field] as [string, BlockField])));
const LABEL_RE = new RegExp(`^\\s*(?:[-*•]\\s*)?(?:(openai|anthropic|gemini)[_-])?(${LABEL_TABLE.flatMap(([, labels]) => labels).sort((a, b) => b.length - a.length).join('|')})\\s*[:=：]\\s*(.+)$`, 'i');
const PROTOCOL_PREFIX: Record<string, ChannelType> = { openai: TYPE_CHAT, anthropic: TYPE_ANTHROPIC, gemini: TYPE_GEMINI };

/** JSON 分支只认这五类字段（大小写、下划线写法归一到同一个名字）；别的字段名忽略，不当成错。 */
const JSON_FIELDS: Array<[BlockField, string[]]> = [
    ['url', ['baseURL', 'base_url', 'url']],
    ['key', ['apiKey', 'api_key', 'key', 'keys']],
    ['models', ['model', 'models', 'supportedModels', 'supported_models']],
    ['name', ['name']],
    ['type', ['type']],
];
const JSON_FIELD = new Map<string, BlockField>(JSON_FIELDS.flatMap(([field, aliases]) => aliases.map((alias) => [labelKey(alias), field] as [string, BlockField])));
const jsonFieldOf = (key: string) => JSON_FIELD.get(labelKey(key));

const CSV_HEADER = ['type', 'name', 'baseurl', 'apikey', 'supportedmodels', 'defaulttestmodel'];
const CURL_START = /^\s*(?:\$\s*)?(?:sudo\s+)?curl(?:\.exe)?\b/i;
const CURL_VALUE_FLAGS = new Set(['-H', '--header', '-d', '--data', '--data-raw', '--data-binary', '--data-ascii', '--json', '--url', '-X', '--request', '-u', '--user', '-A', '--user-agent', '-b', '--cookie', '-e', '--referer', '-o', '--output']);
/** 引号没闭合就把下一行算作续行（多行 body 常见）；转义不区分，只当续行判据用。 */
const oddQuotes = (value: string) => value.split("'").length % 2 === 0 || value.split('"').length % 2 === 0;

function textValue(value: unknown): string {
    return typeof value === 'string' ? value.trim() : typeof value === 'number' ? String(value) : '';
}

/** 真守卫：只把「非 null 的非数组对象」当记录，不靠 as 断言把 anything 当 JSON 对象用。 */
function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function listValue(value: unknown): string[] {
    if (Array.isArray(value)) return value.map(textValue).filter(Boolean);
    return textValue(value).split(/[|\n]/).map((item) => item.trim()).filter(Boolean);
}

function lineOfText(text: string, needle: string): number {
    const index = needle.trim() ? text.indexOf(needle.trim()) : -1;
    return index < 0 ? 1 : text.slice(0, index).split('\n').length;
}

/** RFC4180：引号包裹、"" 转义、引号内换行都认；行号记的是这条记录起始行。 */
function scanCsv(text: string): { records: CsvRecord[]; error?: { line: number; message: string } } {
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

/** 第一支：认表头（大小写不敏感、整行六列）。认出来就只按 CSV 走，后面再错也只报错。 */
export function readCsvBranch(text: string, result: { errors: Array<{ line: number; message: string }> }): RawBlock[] | null {
    const scanned = scanCsv(text);
    const header = scanned.records[0];
    if (!header || header.fields.length !== CSV_HEADER.length || !header.fields.every((field, index) => field.trim().toLowerCase() === CSV_HEADER[index])) return null;
    if (scanned.error) { result.errors.push(scanned.error); return []; }
    const blocks: RawBlock[] = [];
    for (const record of scanned.records.slice(1)) {
        if (record.fields.length !== CSV_HEADER.length) { result.errors.push({ line: record.line, message: `CSV 这一行该有 6 列，实际 ${record.fields.length} 列` }); continue; }
        const [rawType, rawName, rawUrl, rawKey, rawModels, rawDefault] = record.fields.map((field) => field.trim());
        const resolved = typeFromAlias(rawType);
        if (resolved.error) { result.errors.push({ line: record.line, message: resolved.error }); continue; }
        const block = blockAt(record.line);
        block.type = resolved.type;
        block.url = rawUrl;
        block.name = rawName;
        block.defaultModel = rawDefault;
        if (rawKey) block.keys.push(rawKey);
        if (rawModels) block.models = rawModels.split('|');
        if (!rawName) push(block.notes, 'name', 'warning', 'name_missing_generated', 'CSV 这一行没写渠道名，先按域名生成，保存前可改');
        blocks.push(block);
    }
    return blocks;
}

/** 第二支：以 { 或 [ 开头就是 JSON，解析失败也只报错，不回落到其它支。 */
export function readJsonBranch(text: string, result: { errors: Array<{ line: number; message: string }> }): RawBlock[] {
    let parsed: unknown;
    try { parsed = JSON.parse(text); } catch {
        result.errors.push({ line: 1, message: 'JSON 解析失败，请检查括号、引号与逗号' });
        return [];
    }
    const blocks: RawBlock[] = [];
    for (const item of Array.isArray(parsed) ? parsed : [parsed]) {
        if (!isRecord(item)) { result.errors.push({ line: 1, message: 'JSON 每一项都必须是对象' }); continue; }
        const record = item;
        const pick = (field: BlockField) => Object.entries(record).find(([key]) => jsonFieldOf(key) === field)?.[1];
        const line = lineOfText(text, textValue(pick('url')));
        const rawType = textValue(pick('type'));
        const resolved = typeFromAlias(rawType);
        if (rawType && resolved.error) { result.errors.push({ line, message: resolved.error }); continue; }
        const block = blockAt(line);
        block.url = textValue(pick('url'));
        block.name = textValue(pick('name'));
        block.keys = listValue(pick('key'));
        block.models = listValue(pick('models'));
        block.type = resolved.type;
        blocks.push(block);
    }
    return blocks;
}

/** 只分词：单引号内原样，双引号内只认 \" \\ \$ 转义；不执行、不展开变量、不读 @文件。 */
function tokenizeShell(command: string): string[] {
    const tokens: string[] = [];
    let token = '', open = false, quote = '', escaped = false;
    for (const char of command) {
        if (escaped) { token += char; open = true; escaped = false; }
        else if (quote) {
            if (char === quote) quote = '';
            else if (quote === '"' && char === '\\') escaped = true;
            else { token += char; open = true; }
        } else if (char === '\\') { escaped = true; open = true; }
        else if (char === '"' || char === "'") { quote = char; open = true; }
        else if (/\s/.test(char)) { if (open) { tokens.push(token); token = ''; open = false; } }
        else { token += char; open = true; }
    }
    if (open) tokens.push(token);
    return tokens;
}

/** 只认 Authorization: Bearer / x-api-key / x-goog-api-key 三种头里的 key，其它头一律忽略。 */
function takeCurlHeader(value: string, block: RawBlock) {
    const match = /^\s*([A-Za-z0-9-]+)\s*:\s*(.+)$/.exec(value);
    const name = (match?.[1] ?? '').toLowerCase();
    if (name !== 'authorization' && name !== 'x-api-key' && name !== 'x-goog-api-key') return;
    const key = stripBearer(match?.[2] ?? '');
    if (key) block.keys.push(key);
}

/** body 只当数据读：能 JSON 解析就取 model/models；@文件与 @- 不读，只留一条提示。 */
function takeCurlBody(value: string, block: RawBlock) {
    if (value.trim().startsWith('@')) {
        push(block.notes, 'selectedModels', 'warning', 'curl_data_file_skipped', '不读取 @文件/@- 里的 body，模型请自己补或导入后拉取');
        return;
    }
    let parsed: unknown;
    try { parsed = JSON.parse(value); } catch { return; }
    if (!isRecord(parsed)) return;
    block.models = [...block.models, ...listValue(parsed.model ?? parsed.models ?? parsed.supported_models)];
}

/** 第三支：静态 curl，只看文本。一条 curl 一个块：URL、三种头里的 key、body 里的 model。 */
export function readCurlBranch(text: string, result: { errors: Array<{ line: number; message: string }> }): RawBlock[] | null {
    const lines = text.split('\n');
    const blocks: RawBlock[] = [];
    let found = false;
    for (let index = 0; index < lines.length; index += 1) {
        if (!CURL_START.test(lines[index])) continue;
        found = true;
        const line = index + 1;
        let command = lines[index].trim();
        while (index + 1 < lines.length && (command.endsWith('\\') || oddQuotes(command))) command = `${command.replace(/\\+$/, ' ')} ${lines[++index].trim()}`;
        const tokens = tokenizeShell(command);
        const block = blockAt(line);
        for (let cursor = tokens.findIndex((token) => /^curl(?:\.exe)?$/i.test(token)) + 1; cursor > 0 && cursor < tokens.length; cursor += 1) {
            const token = tokens[cursor];
            if (!CURL_VALUE_FLAGS.has(token)) {
                if (!token.startsWith('-') && /^https?:\/\//i.test(token)) block.url = block.url ?? token;
                continue;
            }
            const value = tokens[cursor + 1] ?? '';
            cursor += 1;
            if (token === '--url') block.url = value;
            else if (token === '-H' || token === '--header') takeCurlHeader(value, block);
            else if (token.startsWith('-d') || token.startsWith('--data') || token === '--json') takeCurlBody(value, block);
        }
        if (block.url) blocks.push(block);
        else result.errors.push({ line, message: '这条 curl 没解析出 URL' });
    }
    return found ? blocks : null;
}

/** 一行里只捞地址与明确前缀的密钥：Bearer 后面跟什么都当密钥，裸单词只认前缀，模型不猜。 */
function parseLooseLine(raw: string): { url?: string; keys: string[] } {
    const keys: string[] = [];
    const url = /https?:\/\/[^\s"'<>()|,;]+/i.exec(raw)?.[0].replace(/[.,;:]+$/, '');
    const bearer = /bearer\s+([A-Za-z0-9._\-]+)/i.exec(raw);
    if (bearer && looksLikeKey(bearer[1])) keys.push(bearer[1]);
    for (const token of raw.split(/[\s,，;；"'|]+/)) {
        const value = stripBearer(token.replace(/[.,:]+$/, ''));
        if (value && looksLikeKey(value) && !keys.includes(value)) keys.push(value);
    }
    return url ? { url, keys } : { keys };
}

/** 固定多列的分隔符：取「最先出现」的那个。逗号行的模型列里可能带 |，先按 | 切会把地址和密钥粘
 *  成一段、密钥被当成模型，等于毁掉这一行。 */
function columnSeparator(line: string): string | undefined {
    let best = '';
    let bestAt = -1;
    for (const item of ['|', '\t', ',']) {
        const at = line.indexOf(item);
        if (at >= 0 && (bestAt < 0 || at < bestAt)) { best = item; bestAt = at; }
    }
    return best || undefined;
}

/** 标签值落到块上：地址与密钥去掉包裹引号（.env 里到处是引号），密钥行可用空白/逗号/竖线分多条。
 *  「Bearer xxx」整行先剥前缀再切，否则 Bearer 会被当成第二把密钥。 */
function assignField(block: RawBlock, field: BlockField, value: string, line: number, result: { errors: Array<{ line: number; message: string }> }) {
    const unquote = value.replace(/^["'`]+|["'`]+$/g, '');
    if (field === 'url') block.url = unquote;
    else if (field === 'key') block.keys.push(...stripBearer(unquote).split(/[\s,，;；|]+/).filter(Boolean));
    else if (field === 'models') block.models.push(...unquote.split(/[|、\s]+/).filter(Boolean));
    else if (field === 'name') block.name = value;
    else {
        const resolved = typeFromAlias(unquote);
        if (resolved.error) { result.errors.push({ line, message: resolved.error }); return; }
        block.type = resolved.type;
    }
}

/** 第四~六支：逐行。行内优先级 标签行 → 固定多列（2-3 列，| / Tab / 逗号，第三列是模型表）→ 自由文本。
 *  空行分块；上一段已经 URL+Key 了再来个 URL 就开新条目；一行/一段里两个 URL 又配不成对 → 报歧义，
 *  绝不把密钥和地址两两配对（不做笛卡尔积）。 */
export function readLineBranch(text: string, result: { errors: Array<{ line: number; message: string }> }): RawBlock[] {
    const lines = text.split('\n');
    const blocks: RawBlock[] = [];
    let current: RawBlock | null = null;
    const close = () => {
        if (current && (current.url || current.keys.length > 0 || current.models.length > 0)) blocks.push(current);
        current = null;
    };
    for (let index = 0; index < lines.length; index += 1) {
        const raw = lines[index];
        if (!raw.trim()) { close(); continue; }
        const label = LABEL_RE.exec(raw);
        if (label) {
            const field = LABEL_FIELD.get(labelKey(label[2]));
            const value = label[3].trim();
            if (!field || !value) continue;
            if (field === 'url' && current?.url) {
                if (current.keys.length > 0 || current.models.length > 0) close();
                else if (current.url !== value.replace(/^["'`]+|["'`]+$/g, '')) {
                    result.errors.push({ line: index + 1, message: '同一段里有两个地址，分不清密钥归属；请用空行分开' });
                    current = null;
                    continue;
                }
            }
            const block: RawBlock = current ?? blockAt(index + 1);
            current = block;
            if (label[1]) block.type = PROTOCOL_PREFIX[label[1].toLowerCase()];
            assignField(block, field, value, index + 1, result);
            continue;
        }
        const trimmed = raw.trim();
        const separator = /^https?:\/\//i.test(trimmed) ? columnSeparator(trimmed) : undefined;
        const parts = separator ? trimmed.split(separator).map((part) => part.trim()) : [];
        if (separator && parts.length >= 2) {
            if (/^https?:\/\//i.test(parts[1])) { result.errors.push({ line: index + 1, message: '这一行有两列都是地址，分不清哪个配哪把密钥；请用空行或标签分开' }); close(); continue; }
            close();
            const block: RawBlock = blockAt(index + 1);
            current = block;
            block.url = parts[0];
            block.keys = [parts[1]];
            if (parts.length > 2) block.models = parts.slice(2).join('|').split(/[|\s]+/).filter(Boolean);
            continue;
        }
        const urls = raw.match(/https?:\/\/[^\s"'<>()|,;]+/gi) ?? [];
        if (urls.length > 1) { result.errors.push({ line: index + 1, message: '这一行有两个地址，分不清哪个配哪把密钥；请用空行或标签分开' }); close(); continue; }
        const loose = parseLooseLine(raw);
        if (!loose.url && loose.keys.length === 0) continue;
        if (loose.url && current?.url && (current.keys.length > 0 || current.models.length > 0)) close();
        if (loose.url && current?.url && current.url !== loose.url) {
            result.errors.push({ line: index + 1, message: '同一段里有两个地址，分不清哪个配哪把密钥；请用空行或标签分开' });
            current = null;
            continue;
        }
        const block: RawBlock = current ?? blockAt(index + 1);
        current = block;
        if (loose.url && !block.url) block.url = loose.url;
        block.keys.push(...loose.keys);
    }
    close();
    return blocks;
}
