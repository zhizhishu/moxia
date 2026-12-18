/**
 * 渠道「粘贴导入」解析器（对外契约层）：纯函数，无 React、无网络、不执行命令。
 *
 * 管道：预处理 → 文本层（import-parser-formats.ts 认格式，产出 RawBlock）→ finalize（类型、地址、
 * 密钥、模型、名字）→ 跨块合并。分支顺序即优先级：CSV 与 JSON 一旦认出就只走那一支，报错也不回落到
 * 下一支（否则用户看到「格式错」却拿到别的格式硬解出来的假草稿）。
 *
 * issues 分工（同一件事只有一个出处）：
 *   parseChannelText：只有原文才有的持久事实（模型被丢弃、[1m] 标记、curl @文件、CSV 默认模型不在
 *     列表、块内密钥去重、CSV 缺名字改生成）。这类结论不进 result.errors，草稿仍然可编辑。
 *   validateDraft：会随编辑变化的动态字段检查（field 用契约名 baseUrl / keys / selectedModels / name /
 *     type），外加 draft.issues 里 validate 自己不重算的 error（调用方忘了拼 draft.issues 也挡得住提交）。
 *   resolveDraftTargets：名字与绑定（显式名唯一命中存量才绑；生成名撞车加 -2/-3，绝不绑旧渠道）。
 *   result.errors：这一截文本根本成不了草稿（没地址、地址非法、CSV/JSON 语法错、超限）时才有。
 * 安全：message 里出现密钥一律走 maskChannelKey，地址去掉查询串。
 */
import type { Channel, ChannelType } from '@/api/endpoints/channel/hooks/types';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import {
    KNOWN_TYPES, KEY_PREFIXES, TYPE_ANTHROPIC, TYPE_CHAT, TYPE_CUSTOM, TYPE_EMBEDDING, TYPE_GEMINI, TYPE_OPENAI_DECISIONS, TYPE_OPENAI_MODERATION, TYPE_RESPONSES, TYPE_SYSTEMONE,
    hostOf, isHttpUrl, isPlaceholder, keyShapeOk, looksLikeKey, push, readCsvBranch, readCurlBranch, readJsonBranch, readLineBranch, shorten, stripBearer,
    type RawBlock,
} from './import-parser-formats';
import { importKeyFields } from './form/key-import';
import { credentialIssue, overKeyBudget, type DecodeIssue } from './form/key-base64';
import { normalizeBaseUrlForChannelType } from './form/helpers';

export type PasteIssueLevel = 'warning' | 'error';
export interface PasteIssue { field: string; level: PasteIssueLevel; code: string; message: string }
export type PasteNameSource = 'explicit' | 'generated';

/** 一条待导入渠道。id 按解析顺序生成、可当 React key；revision 解析时恒为 0，编辑时由调用方自增。 */
export interface PasteDraft {
    id: string; revision: number; sourceLines: number[];
    name: string; nameSource: PasteNameSource;
    type: ChannelType; protocolInferred: boolean;
    baseUrl: string; keys: string[]; probeKeyIndex: number;
    originalKeys?: string[];
    selectedModels: string[]; discoveredModels: string[];
    defaultTestModel?: string; targetChannelId?: number;
    issues: PasteIssue[];
};

export interface ParseChannelResult {
    format: 'csv' | 'json' | 'text';
    drafts: PasteDraft[];
    errors: Array<{ line: number; message: string; keyIssue?: DecodeIssue }>;
    duplicateKeysRemoved: number;
};

/** 1 MiB / 1000 条：超过就不解析（后端 CSV 导入同样限 1000 行），先分批，别让浏览器卡死。 */
const MAX_ENTRIES = 1000;

/** validateDraft 自己重算的 code：draft.issues 里的同名旧结论不再搬运，免得改好了还挡着提交。 */
const RECOMPUTED_CODES = new Set([
    'model_comma', 'csv_default_model_missing', 'default_model_missing', 'models_missing', 'model_duplicate',
    'key_missing', 'key_placeholder', 'key_suspicious', 'key_duplicate', 'probe_key_index',
    'url_missing', 'url_invalid', 'url_endpoint_suffix', 'type_unknown',
    'name_missing', 'name_ambiguous_existing', 'name_duplicate_in_batch', 'target_missing', 'target_name_mismatch', 'target_unbound',
]);

/** 模型名清洗的黑名单：表头、版本号、日期、中文散文、一行多句、URL 与路径都不是模型。 */
const MODEL_REJECTS = [/^(?:authorization|bearer|content-type|accept|x-api-key|x-goog-api-key|anthropic-version)$/i, /^(?:model|models|model_name|模型|模型列表)$/i, /^v\d+(?:\.\d+)*$/i, /^\d{4}[-/.]\d{1,2}[-/.]\d{1,2}$/, /[\u4e00-\u9fff]/, /\s/, /^https?:\/\//i, /^[./]/, /[：]|:\s/, /\/(?:v1|v1beta|chat|completions|responses|messages|models|embeddings)(?:\/|$)/i];

function cleanModel(raw: string): string {
    const value = raw.trim().replace(/^["'`]+|["'`,;]+$/g, '').trim();
    if (!value || value.length > 120 || MODEL_REJECTS.some((pattern) => pattern.test(value))) return '';
    return value;
}

/** 拆模型表 + 清洗 + 去重（保留用户顺序）。逗号名留在表里当错（改了就该消失）；[1m] 被归一掉时留
 *  warning，让载荷层去补 anthropic_context_1m。 */
function cleanModels(raw: string, issues: PasteIssue[]): string[] {
    const out: string[] = [];
    const seen = new Set<string>();
    for (const token of raw.split(/[|\n]/)) {
        const trimmed = token.trim();
        if (!trimmed) continue;
        if (looksLikeKey(trimmed)) { push(issues, 'selectedModels', 'error', 'model_is_key', '模型列中出现密钥，请移到 Key 字段'); continue; }
        const name = cleanModel(trimmed);
        if (!name) { push(issues, 'selectedModels', 'warning', 'model_rejected', `丢掉一个不像模型名的片段：${shorten(trimmed)}`); continue; }
        if (name.includes(',')) push(issues, 'selectedModels', 'error', 'model_comma', `模型名里不能有逗号：${shorten(name)}（多条用 | 分隔）`);
        const cleaned = cleanOneMillionModelName(name);
        if (cleaned !== name) push(issues, 'selectedModels', 'warning', 'model_context_1m', `${name} 带 [1m] 标记，已归一为 ${cleaned}；提交时请打开 anthropic_context_1m`);
        if (seen.has(cleaned.toLowerCase())) continue;
        seen.add(cleaned.toLowerCase());
        out.push(cleaned);
    }
    return out;
}

/** 协议只从显式类型 → 端点路径 → 官方域名 → 默认 0 推断；绝不看模型名（claude-* 不代表 Anthropic 端点）。 */
function inferTypeFromUrl(url: string): ChannelType | undefined {
    const lower = url.toLowerCase();
    // 决策 / 风控只看路径段：?next=/decisions 这类 query、主机名里的 decisions 都不算。
    const pathOnly = lower.split(/[?#]/)[0];
    if (/\/decisions(?:\/|$)/.test(pathOnly)) return TYPE_OPENAI_DECISIONS;
    if (/\/moderations(?:\/|$)/.test(pathOnly)) return TYPE_OPENAI_MODERATION;
    if (/\/responses(?:[/?#]|$)/.test(lower)) return TYPE_RESPONSES;
    if (/\/messages(?:[/?#]|$)/.test(lower)) return TYPE_ANTHROPIC;
    if (/:generatecontent/.test(lower)) return TYPE_GEMINI;
    if (/\/embeddings(?:[/?#]|$)/.test(lower)) return TYPE_EMBEDDING;
    if (/\/systemone(?:[/?#]|$)/.test(lower)) return TYPE_SYSTEMONE;
    if (/\/chat\/completions(?:[/?#]|$)/.test(lower)) return TYPE_CHAT;
    const host = hostOf(lower);
    if (host === 'api.anthropic.com') return TYPE_ANTHROPIC;
    return host === 'generativelanguage.googleapis.com' || host === 'aiplatform.googleapis.com' ? TYPE_GEMINI : undefined;
}

/** 新行地址：http(s) 必须合法；6/7 保留整条 URL（自定义端点就是完整请求网址），其它类型走表单同一套
 *  normalizeBaseUrlForChannelType——只剥已知端点后缀，业务前缀（/anthropic 之类）留着。 */
function normalizeUrl(type: ChannelType, raw: string): string {
    const trimmed = raw.trim().replace(/^["'`]+|["'`]+$/g, '').replace(/[.,;]+$/, '');
    if (!isHttpUrl(trimmed)) return '';
    return type === TYPE_CUSTOM || type === TYPE_SYSTEMONE ? trimmed : normalizeBaseUrlForChannelType(type, trimmed);
}

/** 生成名 = 主机名去掉一个 api. 前缀（api.openai.com → openai.com）。 */
function generatedName(baseUrl: string): string {
    const host = hostOf(baseUrl);
    return (host.startsWith('api.') ? host.slice(4) : host) || 'channel';
}

/** 预处理：去 BOM、CRLF/CR → LF、剥掉整段包裹的 ``` 围栏（围栏行留空，行号不乱）。
 *  返回 null = 超体积/超条数，直接拒收。 */
function preprocess(text: string): string | null {
    if (overKeyBudget(text)) return null;
    const raw = String(text ?? '').replace(/^\uFEFF/, '').replace(/\r\n?/g, '\n');
    const lines = raw.split('\n');
    const first = lines.findIndex((line) => line.trim() !== '');
    if (first < 0 || !lines[first].trim().startsWith('```')) return lines.join('\n');
    let last = -1;
    for (let index = lines.length - 1; index > first; index -= 1) {
        if (!lines[index].trim()) continue;
        if (/^```\s*$/.test(lines[index].trim())) last = index;
        break;
    }
    return (last < 0 ? lines : lines.map((line, index) => (index === first || index === last ? '' : line))).join('\n');
}

/** 一块原文 → 一条草稿。连地址都没有/地址非法/超限才彻底丢掉（进 result.errors），其它毛病都留在
 *  issues 里可修。CSV 的默认测试模型必须在模型表里，命中了就排到表头（与后端 CSV 导入一致）。 */
function draftFromBlock(block: RawBlock, index: number, result: ParseChannelResult): PasteDraft | null {
    const issues = [...block.notes];
    const urlText = (block.url ?? '').trim();
    if (!urlText) { result.errors.push({ line: block.line, message: '这一段没有地址，成不了渠道' }); return null; }
    const type = block.type ?? inferTypeFromUrl(urlText) ?? TYPE_CHAT;
    const baseUrl = normalizeUrl(type, urlText);
    if (!baseUrl) { result.errors.push({ line: block.line, message: `地址不是合法的 http(s) 网址：${shorten(urlText, true)}` }); return null; }
    const deduped = dedupeKeys(block.keys);
    result.duplicateKeysRemoved += deduped.removed;
    let models = cleanModels(block.models.join('|'), issues);
    let defaultTestModel: string | undefined;
    if (block.defaultModel) {
        const wanted = cleanOneMillionModelName(cleanModel(block.defaultModel));
        const hit = models.find((model) => model.toLowerCase() === wanted.toLowerCase());
        if (!hit) {
            defaultTestModel = wanted;
            push(issues, 'defaultTestModel', 'error', 'csv_default_model_missing', `默认测试模型 ${shorten(block.defaultModel)} 不在 supportedModels 里`);
        } else {
            defaultTestModel = hit;
            models = [hit, ...models.filter((model) => model !== hit)];
        }
    }
    const name = (block.name ?? '').trim();
    return {
        id: `draft-${index + 1}`, revision: 0, sourceLines: [block.line], name: name || generatedName(baseUrl),
        nameSource: name ? 'explicit' : 'generated', type, protocolInferred: block.type === undefined,
        baseUrl, keys: deduped.keys, probeKeyIndex: 0, selectedModels: models, discoveredModels: [],
        defaultTestModel: defaultTestModel || undefined, issues,
    };
}

/** 跨块合并：归一化地址 + 类型 + 一模一样（含顺序）的模型表，且两边没写互相打架的显式名。
 *  合并只并密钥与出处；名字优先保留显式的那个，绝不悄悄改掉用户写的名字。 */
function sameEntry(left: PasteDraft, right: PasteDraft): boolean {
    const sameModels = left.selectedModels.length === right.selectedModels.length && left.selectedModels.every((model, index) => model === right.selectedModels[index]);
    const nameClash = left.nameSource === 'explicit' && right.nameSource === 'explicit' && normalizeChannelNameKey(left.name) !== normalizeChannelNameKey(right.name);
    return left.type === right.type && left.baseUrl === right.baseUrl && sameModels && !nameClash;
}

function finalizeDrafts(blocks: RawBlock[], result: ParseChannelResult): PasteDraft[] {
    const merged: PasteDraft[] = [];
    for (const block of blocks) {
        const draft = draftFromBlock(block, merged.length, result);
        if (!draft) continue;
        const same = merged.find((item) => sameEntry(item, draft));
        if (!same) { merged.push(draft); continue; }
        const keys = dedupeKeys([...same.keys, ...draft.keys]);
        result.duplicateKeysRemoved += keys.removed;
        same.keys = keys.keys;
        same.sourceLines = [...same.sourceLines, ...draft.sourceLines];
        same.issues = [...same.issues, ...draft.issues];
        if (same.nameSource === 'generated' && draft.nameSource === 'explicit') { same.name = draft.name; same.nameSource = 'explicit'; }
        same.defaultTestModel = same.defaultTestModel ?? draft.defaultTestModel;
    }
    let total = 0;
    const out: PasteDraft[] = [];
    for (const draft of merged) {
        const parsed = importKeyFields(draft.keys);
        if (parsed.issue) {
            result.errors.push({ line: draft.sourceLines[0], message: '密钥未导入', keyIssue: parsed.issue });
            if (parsed.issue === 'limit') return [];
            continue;
        }
        if ((total += parsed.keys.length) > MAX_ENTRIES) {
            result.errors.push({ line: draft.sourceLines[0], message: '密钥超过 1000 条，请分批导入' }); return [];
        }
        result.duplicateKeysRemoved += parsed.removed;
        out.push({ ...draft, keys: parsed.keys, ...(parsed.decoded ? { originalKeys: draft.keys } : {}) });
    }
    return out;
}

/** 名字比较键：去首尾空白、连续空白压成一个、小写（和后端按名字匹配的口径一致，大小写不敏感）。 */
export function normalizeChannelNameKey(name: string): string {
    return String(name ?? '').trim().replace(/\s+/g, ' ').toLowerCase();
}

/** 精确去重：key 是密码，差一个字符就是另一把，绝不折叠大小写、绝不做模糊匹配。
 *  removed 只数「因为完全重复被丢掉」的条数，空串不算重复。 */
export function dedupeKeys(keys: string[]): { keys: string[]; removed: number } {
    const seen = new Set<string>();
    const out: string[] = [];
    let removed = 0;
    for (const key of keys) {
        const value = stripBearer(key);
        if (!value) continue;
        if (seen.has(value)) { removed += 1; continue; }
        seen.add(value);
        out.push(value);
    }
    return { keys: out, removed };
}

/** 只用于显示的掩码：留明确前缀 + 末四位，中间一律盖住；短 key 连末四位都不给。 */
export function maskChannelKey(key: string): string {
    const value = stripBearer(key);
    if (!value) return '';
    const prefix = KEY_PREFIXES.find((item) => value.toLowerCase().startsWith(item)) ?? '';
    const head = prefix ? value.slice(0, prefix.length) : '';
    return value.length < 12 || value.length <= head.length + 4 ? `${head}…` : `${head}…${value.slice(-4)}`;
}

/** 六个分支按优先级试；CSV / JSON 认出来就只用那一支的结果。 */
export function parseChannelText(text: string): ParseChannelResult {
    const result: ParseChannelResult = { format: 'text', drafts: [], errors: [], duplicateKeysRemoved: 0 };
    const prepared = preprocess(text);
    if (prepared === null) return { ...result, errors: [{ line: 1, message: `粘贴内容超过 1 MiB 或超过 ${MAX_ENTRIES} 条，请分批导入` }] };
    const body = prepared.trim();
    if (!body) return result;
    if (body.startsWith('{') && /"(?:private_key|client_email)"\s*:/.test(body) && credentialIssue(body) !== 'invalid') {
        result.errors.push({ line: 1, message: '请使用服务账号专用入口', keyIssue: credentialIssue(body) }); return result;
    }
    let blocks = readCsvBranch(prepared, result);
    if (blocks) result.format = 'csv';
    else if (body.startsWith('{') || body.startsWith('[')) { result.format = 'json'; blocks = readJsonBranch(body, result); }
    else blocks = readCurlBranch(prepared, result) ?? readLineBranch(prepared, result);
    if (!blocks) return result;
    if (blocks.length > MAX_ENTRIES) {
        result.errors.push({ line: 1, message: `条目超过 ${MAX_ENTRIES} 条上限，请分批导入` });
        return result;
    }
    result.drafts = finalizeDrafts(blocks, result);
    return result;
}

/** 名字落定 + 绑定：显式名在存量里唯一命中才绑 targetChannelId；生成名绝不绑旧渠道，
 *  撞存量或撞批内一律加 -2/-3 后缀（批内的显式名先占位，生成名不会把它抢走；已在用的名字不加）。 */
export function resolveDraftTargets(drafts: PasteDraft[], existingChannels: Channel[]): PasteDraft[] {
    const byName = new Map<string, Channel[]>();
    for (const channel of existingChannels) {
        const key = normalizeChannelNameKey(channel?.name ?? '');
        if (key) byName.set(key, [...(byName.get(key) ?? []), channel]);
    }
    const taken = new Set<string>(byName.keys());
    const next = drafts.map((draft) => ({ ...draft, issues: [...draft.issues] }));
    for (const draft of next) {
        if (draft.nameSource !== 'explicit') continue;
        const key = normalizeChannelNameKey(draft.name);
        if (!key) continue;
        taken.add(key);
        const matches = byName.get(key) ?? [];
        draft.targetChannelId = matches.length === 1 ? matches[0].id : undefined;
    }
    for (const draft of next) {
        if (draft.nameSource === 'explicit') continue;
        const base = draft.name.trim() || 'channel';
        if (taken.has(normalizeChannelNameKey(base))) {
            let suffix = 2;
            let candidate = `${base}-${suffix}`;
            while (taken.has(normalizeChannelNameKey(candidate)) && suffix < 1000) { suffix += 1; candidate = `${base}-${suffix}`; }
            draft.name = candidate;
            push(draft.issues, 'name', 'warning', 'name_generated_renamed', `生成的渠道名 ${base} 已被占用，改用 ${candidate}`);
        }
        taken.add(normalizeChannelNameKey(draft.name));
        draft.targetChannelId = undefined;
    }
    return next;
}

/** 动态字段检查：草稿一改就得重算，所以和 parse 期那些一次性事实分开。
 *  缺模型只是 warning（可以导入后再拉模型）；提交前的模型非空由调用方把关。 */
export function validateDraft(draft: PasteDraft, allDrafts: PasteDraft[], existingChannels: Channel[]): PasteIssue[] {
    const issues: PasteIssue[] = [];
    if (!KNOWN_TYPES.has(draft.type)) push(issues, 'type', 'error', 'type_unknown', `渠道类型 ${String(draft.type)} 不认识`);
    const url = (draft.baseUrl ?? '').trim();
    if (!url) push(issues, 'baseUrl', 'error', 'url_missing', '缺少渠道地址');
    else if (!isHttpUrl(url)) push(issues, 'baseUrl', 'error', 'url_invalid', `地址不是合法的 http(s) 网址：${shorten(url, true)}`);
    else if (draft.type !== TYPE_CUSTOM && draft.type !== TYPE_SYSTEMONE && normalizeBaseUrlForChannelType(draft.type, url) !== url) push(issues, 'baseUrl', 'warning', 'url_endpoint_suffix', '地址带着端点后缀，导入时会去掉（例如 /v1/chat/completions）');
    const keys = draft.keys ?? [];
    if (keys.length === 0) push(issues, 'keys', 'error', 'key_missing', '至少需要一把密钥');
    const seenKeys = new Set<string>();
    for (const key of keys) {
        const value = stripBearer(key);
        if (isPlaceholder(value)) { push(issues, 'keys', 'error', 'key_placeholder', `密钥还是占位符：${maskChannelKey(value) || '（空）'}`); continue; }
        if (!keyShapeOk(value)) push(issues, 'keys', 'warning', 'key_suspicious', `密钥形状可疑：${maskChannelKey(value)}`);
        if (seenKeys.has(value)) push(issues, 'keys', 'warning', 'key_duplicate', `密钥重复：${maskChannelKey(value)}`);
        seenKeys.add(value);
    }
    if (keys.length > 0 && (draft.probeKeyIndex < 0 || draft.probeKeyIndex >= keys.length)) push(issues, 'keys', 'warning', 'probe_key_index', '探测用的密钥序号越界，按第一把算');
    const models = draft.selectedModels ?? [];
    if (models.length === 0) push(issues, 'selectedModels', 'warning', 'models_missing', '没有模型：可以先导入再拉取模型，提交前仍需选择');
    const seenModels = new Set<string>();
    for (const model of models) {
        const value = (model ?? '').trim();
        if (!value) continue;
        if (value.includes(',')) push(issues, 'selectedModels', 'error', 'model_comma', `模型名里不能有逗号：${shorten(value)}`);
        if (seenModels.has(value.toLowerCase())) push(issues, 'selectedModels', 'warning', 'model_duplicate', `模型重复：${shorten(value)}`);
        seenModels.add(value.toLowerCase());
    }
    const defaultModel = (draft.defaultTestModel ?? '').trim();
    if (defaultModel && !models.some((model) => model.trim().toLowerCase() === defaultModel.toLowerCase())) push(issues, 'defaultTestModel', 'error', 'default_model_missing', `默认测试模型 ${shorten(defaultModel)} 不在模型列表里`);
    const nameKey = normalizeChannelNameKey(draft.name);
    if (!nameKey) push(issues, 'name', 'error', 'name_missing', '渠道名不能为空');
    else {
        const sameName = existingChannels.filter((channel) => normalizeChannelNameKey(channel?.name ?? '') === nameKey);
        if (draft.targetChannelId !== undefined) {
            const target = existingChannels.find((channel) => channel?.id === draft.targetChannelId);
            if (!target) push(issues, 'name', 'error', 'target_missing', '要更新的那条渠道已经不在了');
            else if (normalizeChannelNameKey(target.name) !== nameKey) push(issues, 'name', 'error', 'target_name_mismatch', '名字改过了，和目标渠道对不上，请重新选择要更新哪条');
        } else if (draft.nameSource === 'explicit' && sameName.length > 1) push(issues, 'name', 'error', 'name_ambiguous_existing', `存量有 ${sameName.length} 条同名渠道，分不清要更新哪条`);
        else if (draft.nameSource === 'explicit' && sameName.length === 1) push(issues, 'name', 'warning', 'target_unbound', '同名渠道存在但没绑定，会按新建处理');
        if (draft.nameSource === 'explicit' && allDrafts.some((other) => other.id !== draft.id && normalizeChannelNameKey(other.name) === nameKey)) push(issues, 'name', 'error', 'name_duplicate_in_batch', `批内有两个同名渠道：${shorten(draft.name)}`);
    }
    // 解析期就定死的错误也一起返回：调用方只拿 validateDraft 当提交闸门时同样挡得住；
    // 可随编辑变好的 code 不搬（RECOMPUTED_CODES），否则改好了还挡着。
    for (const issue of draft.issues ?? []) if (issue.level === 'error' && !RECOMPUTED_CODES.has(issue.code)) issues.push(issue);
    return issues;
}
