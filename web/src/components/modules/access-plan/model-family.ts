import { cleanOneMillionModelName } from '@/lib/model-aliases';
import type { RouteTargetGroup } from './types';

// ── 模型家族分类：把 request_model 名归到一个厂商家族，用于画布泳道分组 ──
export type ModelFamilyKey =
    | 'claude' | 'openai' | 'gemini' | 'deepseek'
    | 'glm' | 'qwen' | 'kimi' | 'grok' | 'meta' | 'other';

// 完整静态 class 字符串——严禁改成模板拼接 `bg-${c}-500`，Tailwind 会 purge 掉动态类导致线上掉色。
export const FAMILY_STYLES: Record<ModelFamilyKey, { label: string; dot: string; ring: string; soft: string; text: string }> = {
    claude:   { label: 'Claude',      dot: 'bg-orange-500',  ring: 'border-orange-500/30',  soft: 'bg-orange-500/[0.07]',  text: 'text-orange-600 dark:text-orange-300' },
    openai:   { label: 'OpenAI',      dot: 'bg-teal-500',    ring: 'border-teal-500/30',    soft: 'bg-teal-500/[0.07]',    text: 'text-teal-600 dark:text-teal-300' },
    gemini:   { label: 'Gemini',      dot: 'bg-sky-500',     ring: 'border-sky-500/30',     soft: 'bg-sky-500/[0.07]',     text: 'text-sky-600 dark:text-sky-300' },
    deepseek: { label: 'DeepSeek',    dot: 'bg-indigo-500',  ring: 'border-indigo-500/30',  soft: 'bg-indigo-500/[0.07]',  text: 'text-indigo-600 dark:text-indigo-300' },
    glm:      { label: 'GLM · 智谱',  dot: 'bg-violet-500',  ring: 'border-violet-500/30',  soft: 'bg-violet-500/[0.07]',  text: 'text-violet-600 dark:text-violet-300' },
    qwen:     { label: 'Qwen · 通义', dot: 'bg-rose-500',    ring: 'border-rose-500/30',    soft: 'bg-rose-500/[0.07]',    text: 'text-rose-600 dark:text-rose-300' },
    kimi:     { label: 'Kimi',        dot: 'bg-fuchsia-500', ring: 'border-fuchsia-500/30', soft: 'bg-fuchsia-500/[0.07]', text: 'text-fuchsia-600 dark:text-fuchsia-300' },
    grok:     { label: 'Grok',        dot: 'bg-zinc-500',    ring: 'border-zinc-500/30',    soft: 'bg-zinc-500/[0.07]',    text: 'text-zinc-600 dark:text-zinc-300' },
    meta:     { label: 'Meta',        dot: 'bg-blue-500',    ring: 'border-blue-500/30',    soft: 'bg-blue-500/[0.07]',    text: 'text-blue-600 dark:text-blue-300' },
    other:    { label: '其他',        dot: 'bg-slate-500',   ring: 'border-slate-500/30',   soft: 'bg-slate-500/[0.07]',   text: 'text-slate-600 dark:text-slate-300' },
};

export function modelFamilyKey(rawName: string): ModelFamilyKey {
    const n = cleanOneMillionModelName(rawName).toLowerCase();
    if (/(^|[/:])muse(?:[-.]|$)/.test(n)) return 'meta';
    if (/^(claude|anthropic)/.test(n)) return 'claude';
    if (/^(gpt|o1|o3|o4|chatgpt|openai|text-|davinci)/.test(n)) return 'openai';
    if (/(^gemini|^google|palm|bison)/.test(n)) return 'gemini';
    if (/deepseek/.test(n)) return 'deepseek';
    if (/(glm|zhipu|zai|chatglm|z-ai)/.test(n)) return 'glm';
    if (/(qwen|qwq|tongyi|通义)/.test(n)) return 'qwen';
    if (/(kimi|moonshot)/.test(n)) return 'kimi';
    if (/grok/.test(n)) return 'grok';
    return 'other';
}

const FAMILY_ORDER: ModelFamilyKey[] = [
    'claude', 'openai', 'gemini', 'deepseek', 'glm', 'qwen', 'kimi', 'grok', 'meta', 'other',
];

// minimap 用家族色（与 FAMILY_STYLES 的 tailwind -500 对应；canvas 不吃 tailwind 类，必须给 hex）
export const FAMILY_HEX: Record<ModelFamilyKey, string> = {
    claude: '#f97316', openai: '#14b8a6', gemini: '#0ea5e9', deepseek: '#6366f1',
    glm: '#8b5cf6', qwen: '#f43f5e', kimi: '#d946ef', grok: '#71717a', meta: '#3b82f6', other: '#64748b',
};

type RouteFamilyGroup<T extends RouteTargetGroup> = { key: ModelFamilyKey; label: string; rows: T[]; targetTotal: number };

export function groupRowsByFamily<T extends RouteTargetGroup>(rows: T[]): RouteFamilyGroup<T>[] {
    const map = new Map<ModelFamilyKey, T[]>();
    for (const row of rows) {
        const key = modelFamilyKey(row.requestModel);
        const bucket = map.get(key) ?? [];
        bucket.push(row);
        map.set(key, bucket);
    }
    return FAMILY_ORDER
        .filter((key) => map.has(key))
        .map((key) => {
            const groupRows = map.get(key)!;
            return { key, label: FAMILY_STYLES[key].label, rows: groupRows, targetTotal: groupRows.reduce((sum, r) => sum + r.targets.length, 0) };
        });
}
