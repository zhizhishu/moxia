// 渠道新建 / 粘贴导入的载荷构造：纯函数，不碰 React / 请求 / i18n。
// 新建载荷 = Create.tsx handleSubmit 的字段与顺序：model / custom_model / discovered_models /
// selected_models / model_mapping / anthropic_context_1m 一律原样发，这里不做任何模型清洗。
// key 增量载荷只发 id / keys_to_add / keys_to_delete；草稿合并只动 name / type / base_urls / keys /
// 模型三件套 / discoveredModels，指纹、代理、排队、自定义头、映射等高级字段原样保留。
// 1M 只在草稿路径处理：解析器把 [1m] 归一掉后留 code='model_context_1m' 的 issue，原始标记也算证据，
// 且只有 Anthropic 才开 anthropic_context_1m。
import { ChannelType } from '@/api/endpoints/channel/hooks/types';
import type { Channel, CreateChannelRequest, UpdateChannelRequest } from '@/api/endpoints/channel/hooks/types';
import { dedupeKeys, type PasteDraft } from './import-parser';
import { isPlaceholder, stripBearer } from './import-parser-formats';
import { normalizeBaseUrlForChannelType, modelListSyncDisabled } from './form/helpers';
import type { ChannelFormData } from './form/types';
import { normalizeAliasOnly } from './form/model-mapping';
import { normalizePlanIds } from './channel-plan-utils';
import { channelCapabilitiesPayload } from '@/lib/channel-capabilities';
import { cleanOneMillionModelName } from '@/lib/model-aliases';

const CLIPBOARD_KEY_REMARK = 'Clipboard import';
const CONTEXT_1M_ISSUE = 'model_context_1m';
const ONE_MILLION = /\[1m\]/i;

/** 模型名清洗去重（[1m] 归一）：只用于草稿填充与比较，不改表单/载荷语义。 */
function cleanModelList(models: readonly string[] | null | undefined): string[] {
    const out: string[] = [];
    for (const raw of models ?? []) {
        const name = cleanOneMillionModelName(typeof raw === 'string' ? raw : '');
        if (name && !out.includes(name)) out.push(name);
    }
    return out;
}

/** 表单里已填的模型名：selected_models 优先，否则认老的 model / custom_model。 */
function formModelNames(formData: ChannelFormData): string[] {
    const explicit = formData.selected_models ?? [];
    const legacy = [...(formData.model ?? '').split(','), ...(formData.custom_model ?? '').split(',')];
    return cleanModelList(explicit.length > 0 ? explicit : legacy);
}

/** 模型集合比较：清洗 + 小写，顺序无关（[1m] 差异不算冲突）。 */
function sameModels(a: readonly string[], b: readonly string[]): boolean {
    const left = cleanModelList(a).map((name) => name.toLowerCase());
    const right = cleanModelList(b).map((name) => name.toLowerCase());
    return left.length === right.length && left.every((name) => right.includes(name));
}

/** 草稿 key：剥 Bearer、挡占位符，再用解析器同一套精确去重（只按完全相等合并，不折叠大小写）。 */
function draftKeys(draft: PasteDraft): { keys: string[]; duplicates: number } {
    const usable = (draft.keys ?? []).map((key) => stripBearer(key ?? '')).filter((key) => !isPlaceholder(key));
    const deduped = dedupeKeys(usable);
    return { keys: deduped.keys, duplicates: deduped.removed };
}

/** 新建表单初始值：与 Create.tsx 的 useState 初值逐字段一致，只有指纹档案来自参数。 */
export function createInitialChannelFormData(debianProfileId = 0): ChannelFormData {
    return {
        name: '', type: ChannelType.OpenAIChat, priority: 0,
        max_concurrent: 0, rpm_limit: 0, tpm_limit: 0,
        queue_size: 0, queue_timeout_ms: 0, race_mode: false,
        race_key_concurrency: 2, race_delay_ms: 0, key_select_strategy: 0,
        disable_circuit_breaker: false, probe_enabled: false,
        probe_daily_cap: 0, probe_max_failures: 0, probe_model: '',
        base_urls: [{ url: '', delay: 0 }], custom_header: [],
        cloak_mode: 'auto', cloak_profile_id: debianProfileId, cloak_shape: '',
        channel_proxy: '', param_override: '',
        keys: [{ enabled: true, channel_key: '', remark: '' }],
        model: '', custom_model: '', discovered_models: [], selected_models: [],
        anthropic_context_1m: false, thinking_to_content: false, capabilities: [],
        access_plan_ids: [],
        auto_sync: false, enabled: true, proxy: false, match_regex: '',
        openai_chat_path: '', openai_models_path: '',
        openai_embeddings_path: '', openai_images_path: '',
    };
}

/** 新建渠道的提交体：字段与顺序照抄 Create.tsx handleSubmit。 */
export function buildCreateChannelPayload(formData: ChannelFormData): CreateChannelRequest {
    const baseUrls = (formData.base_urls ?? []).filter((u) => (u?.url ?? '').trim())
        .map((u) => ({ url: normalizeBaseUrlForChannelType(formData.type, u.url), delay: Number(u.delay || 0) }));
    const keys = (formData.keys ?? []).filter((k) => (k?.channel_key ?? '').trim())
        .map((k) => ({ enabled: k.enabled, channel_key: k.channel_key, remark: k.remark ?? '' }));
    const headers = (formData.custom_header ?? [])
        .map((h) => ({ header_key: (h?.header_key ?? '').trim(), header_value: h?.header_value ?? '' }))
        .filter((h) => h.header_key && h.header_value !== '');
    const planIds = normalizePlanIds(formData.access_plan_ids);
    const aliasOnly = normalizeAliasOnly(formData.model_mapping_alias_only, formData.model_mapping ?? {});
    return {
        name: formData.name, type: formData.type,
        priority: formData.priority, max_concurrent: formData.max_concurrent,
        rpm_limit: formData.rpm_limit, tpm_limit: formData.tpm_limit,
        queue_size: formData.queue_size ?? 0, queue_timeout_ms: formData.queue_timeout_ms ?? 0,
        race_mode: formData.race_mode, race_key_concurrency: formData.race_key_concurrency,
        race_delay_ms: formData.race_delay_ms, key_select_strategy: formData.key_select_strategy,
        disable_circuit_breaker: formData.disable_circuit_breaker, probe_enabled: formData.probe_enabled,
        ...(formData.circuit_mode ? { circuit_mode: formData.circuit_mode } : {}),
        ...(formData.max_rest_seconds != null ? { max_rest_seconds: formData.max_rest_seconds } : {}),
        probe_daily_cap: formData.probe_daily_cap ?? 0, probe_max_failures: formData.probe_max_failures ?? 0,
        probe_model: (formData.probe_model ?? '').trim(), enabled: formData.enabled,
        base_urls: baseUrls, keys,
        model: formData.model, custom_model: formData.custom_model,
        discovered_models: formData.discovered_models, selected_models: formData.selected_models,
        anthropic_context_1m: formData.anthropic_context_1m,
        thinking_to_content: formData.thinking_to_content,
        ...channelCapabilitiesPayload(formData.capabilities),
        proxy: formData.proxy,
        auto_sync: modelListSyncDisabled(formData.type) ? false : formData.auto_sync,
        custom_header: headers,
        cloak: { mode: formData.cloak_mode || 'auto', profile_id: formData.cloak_profile_id ?? 0, shape: formData.cloak_shape || '' },
        channel_proxy: (formData.channel_proxy ?? '').trim(),
        openai_chat_path: (formData.openai_chat_path ?? '').trim(), openai_models_path: (formData.openai_models_path ?? '').trim(),
        openai_embeddings_path: (formData.openai_embeddings_path ?? '').trim(), openai_images_path: (formData.openai_images_path ?? '').trim(),
        param_override: (formData.param_override ?? '').trim(), match_regex: (formData.match_regex ?? '').trim(),
        model_mapping: formData.model_mapping,
        ...(aliasOnly.length ? { model_mapping_alias_only: aliasOnly } : {}),
        // 只有真绑了方案才发这个键：空数组不发，现有「空表单载荷」的逐键断言保持不变。
        ...(planIds.length > 0 ? { access_plan_ids: planIds } : {}),
    };
}

/** 粘贴导入的新建提交体：初始表单 + 草稿合并（指纹档案原样带过去），1M 开关只在这里推导。 */
export function buildCreatePayloadFromDraft(draft: PasteDraft, debianProfileId: number): CreateChannelRequest {
    const payload = buildCreateChannelPayload(mergeDraftIntoFormData(createInitialChannelFormData(debianProfileId), draft, true));
    const marked = draft.issues.some((issue) => issue.code === CONTEXT_1M_ISSUE)
        || (draft.selectedModels ?? []).some((model) => ONE_MILLION.test(model ?? ''));
    // [1m] 只有 Anthropic 出站认；别的类型就算带标记也不动这个开关。
    if (marked && payload.type === ChannelType.Anthropic) payload.anthropic_context_1m = true;
    return payload;
}

/** 有没有「用户手填过、且和草稿不一致」的字段：手填过才叫冲突，空值不算；草稿没给模型则跳过模型。 */
export function hasFormPrefillConflicts(prev: ChannelFormData, draft: PasteDraft): boolean {
    const draftName = (draft.name ?? '').trim(), prevName = (prev.name ?? '').trim();
    if (draftName && prevName && draftName !== prevName) return true;
    const prevUrls = (prev.base_urls ?? []).map((u) => (u?.url ?? '').trim()).filter(Boolean);
    const prevKeys = (prev.keys ?? []).map((k) => (k?.channel_key ?? '').trim()).filter(Boolean);
    if (prev.type !== draft.type && (prev.type !== ChannelType.OpenAIChat || prevUrls.length > 0)) return true;
    const draftUrl = (draft.baseUrl ?? '').trim();
    if (draftUrl && prevUrls.length > 0) {
        const normDraft = normalizeBaseUrlForChannelType(draft.type, draftUrl);
        if (prevUrls.length > 1 || normalizeBaseUrlForChannelType(prev.type, prevUrls[0]) !== normDraft) return true;
    }
    const dKeys = draftKeys(draft).keys;
    if (dKeys.length > 0 && prevKeys.length > 0) {
        if (prevKeys.length !== dKeys.length || prevKeys.some((k, i) => k !== dKeys[i])) return true;
    }
    const draftModels = draft.selectedModels ?? [];
    if (draftModels.length === 0) return false;
    const prevModels = formModelNames(prev);
    return prevModels.length > 0 && !sameModels(prevModels, draftModels);
}

/** 草稿合进表单：只动 name / type / base_urls / keys / 模型三件套 / discovered_models。overwriteConflicts
 * =true 覆盖手填值；false 则逐字段判断（手填的保住、空的才补），类型与 base_urls 一起进退保持自洽。
 * 手填过的 key 列表冲突时**不追加**草稿 key（拼接两份列表不是用户想要的结果）；高级字段一律不动。 */
export function mergeDraftIntoFormData(prev: ChannelFormData, draft: PasteDraft, overwriteConflicts = true): ChannelFormData {
    const next: ChannelFormData = { ...prev };

    const draftName = (draft.name ?? '').trim();
    if (draftName && (overwriteConflicts || !(prev.name ?? '').trim())) next.name = draftName;

    const prevUrlsFilled = (prev.base_urls ?? []).some((u) => (u?.url ?? '').trim());
    const prevTypeCustomized = prev.type !== ChannelType.OpenAIChat;
    const draftUrl = (draft.baseUrl ?? '').trim();
    if (overwriteConflicts || (!prevUrlsFilled && !prevTypeCustomized)) {
        next.type = draft.type;
        if (draftUrl) next.base_urls = [{ url: normalizeBaseUrlForChannelType(draft.type, draftUrl), delay: 0 }];
    } else if (!prevUrlsFilled && draftUrl) {
        next.base_urls = [{ url: normalizeBaseUrlForChannelType(prev.type, draftUrl), delay: 0 }];
    }

    const draftKeyTexts = draftKeys(draft).keys;
    const prevKeysFilled = (prev.keys ?? []).some((k) => (k?.channel_key ?? '').trim());
    if (draftKeyTexts.length > 0 && (overwriteConflicts || !prevKeysFilled)) {
        next.keys = draftKeyTexts.map((channel_key) => ({ enabled: true, channel_key, remark: '' }));
    }

    // 草稿没给模型 → 一个模型字段都不碰；给了才写（selected_models 与老字段 model/custom_model 一起）。
    const draftModels = cleanModelList(draft.selectedModels);
    if (draftModels.length > 0 && (overwriteConflicts || formModelNames(prev).length === 0)) {
        next.selected_models = draftModels; next.model = draftModels.join(','); next.custom_model = '';
    }

    const discovered = (draft.discoveredModels ?? []).map((m) => (typeof m === 'string' ? m.trim() : '')).filter(Boolean);
    if (discovered.length > 0) {
        const merged = [...(prev.discovered_models ?? [])];
        for (const name of discovered) if (!merged.includes(name)) merged.push(name);
        next.discovered_models = merged;
    }
    return next;
}

/** key 增量载荷：严格 keys-only（只发 id / keys_to_add / keys_to_delete）。追加时已存在（精确比）或草稿
 * 内部重复的都跳过，跳过数落在 skippedDuplicates；替换时删掉所有 id>0 的存量 key 再加草稿里全部唯一
 * 有效 key，一把可用 key 都没有时抛通用错误（不含任何 key 文本）——绝不先删后补地清空存量 key。 */
export function buildKeyUpdatePayload(existing: Channel, draft: PasteDraft, replaceKey: boolean):
    { payload: UpdateChannelRequest; addedCount: number; deletedCount: number; skippedDuplicates: number } {
    const { keys: draftKeyTexts, duplicates } = draftKeys(draft);
    const existingKeys = existing.keys ?? [];
    const existingTexts = new Set(existingKeys.map((k) => stripBearer(k.channel_key ?? '')).filter(Boolean));
    const payload: UpdateChannelRequest = { id: existing.id };
    const asItems = (texts: readonly string[]) => texts.map((channel_key) => ({ enabled: true, channel_key, remark: CLIPBOARD_KEY_REMARK }));
    if (!replaceKey) {
        const toAdd = draftKeyTexts.filter((key) => !existingTexts.has(key));
        if (toAdd.length > 0) payload.keys_to_add = asItems(toAdd);
        return { payload, addedCount: toAdd.length, deletedCount: 0, skippedDuplicates: duplicates + (draftKeyTexts.length - toAdd.length) };
    }
    if (draftKeyTexts.length === 0) throw new Error('No usable API key in the pasted content; existing keys were left untouched.');
    const deletableIds = Array.from(new Set(existingKeys.map((k) => Number(k.id) || 0).filter((id) => id > 0)));
    payload.keys_to_add = asItems(draftKeyTexts);
    if (deletableIds.length > 0) payload.keys_to_delete = deletableIds;
    return { payload, addedCount: draftKeyTexts.length, deletedCount: deletableIds.length, skippedDuplicates: duplicates };
}
