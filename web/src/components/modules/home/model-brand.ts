import type { ModelHealthModel, ModelHealthProvider } from '@/api/endpoints/stats';

/**
 * Model health rows arrive grouped by the channel's adapter type (OpenAI-compatible,
 * Anthropic, Gemini). That is a transport fact, not the model's brand: a DeepSeek model
 * served through an OpenAI-compatible channel is still DeepSeek. Home regroups the same
 * rows by request-model brand before rendering.
 */
export type ModelBrandKey = 'openai' | 'claude' | 'gemini' | 'deepseek' | 'qwen' | 'glm' | 'meta' | 'other';

export const MODEL_BRAND_ORDER: readonly ModelBrandKey[] = [
    'openai', 'claude', 'gemini', 'deepseek', 'qwen', 'glm', 'meta', 'other',
];

export const MODEL_BRAND_LABELS: Record<ModelBrandKey, string> = {
    openai: 'OpenAI',
    claude: 'Claude',
    gemini: 'Gemini',
    deepseek: 'DeepSeek',
    qwen: 'Qwen',
    glm: 'GLM',
    meta: 'Meta',
    other: '其他',
};

// Brand checks that can collide with an adapter are resolved first: deepseek / qwen / glm
// before the OpenAI fallback, so a model name can never be classified by its channel type.
const BRAND_PATTERNS: ReadonlyArray<[ModelBrandKey, RegExp]> = [
    ['meta', /(^|[/:])muse(?:[-.]|$)/],
    ['claude', /claude|anthropic/],
    ['deepseek', /deepseek|deep-seek/],
    ['qwen', /qwen|qwq|tongyi|通义/],
    ['glm', /(^|[^a-z0-9])glm([^a-z0-9]|$)|zhipu|chatglm|智谱|(^|[^a-z0-9])z-ai([^a-z0-9]|$)/],
    ['gemini', /gemini|palm|bison|imagen|veo|google/],
    ['openai', /gpt|chatgpt|openai|codex|davinci|whisper|dall-e|tts-|(^|[^a-z0-9])o[1-9]([^a-z0-9]|$)/],
];

export function modelBrandKey(rawName: string): ModelBrandKey {
    const name = String(rawName ?? '').trim().toLowerCase();
    if (!name) return 'other';
    const match = BRAND_PATTERNS.find(([, pattern]) => pattern.test(name));
    return match ? match[0] : 'other';
}

export type BrandedModelHealthModel = ModelHealthModel & { sourceProvider: string };

export type ModelBrandGroup = {
    key: ModelBrandKey;
    label: string;
    models: BrandedModelHealthModel[];
};

function requestTotal(model: ModelHealthModel) {
    return model.summary.request_success + model.summary.request_failed;
}

/**
 * Flatten the adapter buckets and regroup every model under its brand. Model rows, hourly
 * buckets and summaries are carried over untouched (only the source adapter is remembered
 * for a stable React key); a model seen through two adapters stays visible twice rather
 * than having its samples merged or dropped.
 */
export function modelHealthBrandGroups(providers: readonly ModelHealthProvider[]): ModelBrandGroup[] {
    const buckets = new Map<ModelBrandKey, BrandedModelHealthModel[]>();
    providers.forEach((provider) => {
        provider.models.forEach((model) => {
            const key = modelBrandKey(model.model);
            const bucket = buckets.get(key) ?? [];
            bucket.push({ ...model, sourceProvider: provider.provider });
            buckets.set(key, bucket);
        });
    });
    return MODEL_BRAND_ORDER.flatMap<ModelBrandGroup>((key) => {
        const models = buckets.get(key);
        if (!models || models.length === 0) return [];
        models.sort((a, b) => (
            requestTotal(b) - requestTotal(a)
            || a.model.localeCompare(b.model)
            || a.sourceProvider.localeCompare(b.sourceProvider)
        ));
        return [{ key, label: MODEL_BRAND_LABELS[key], models }];
    });
}
