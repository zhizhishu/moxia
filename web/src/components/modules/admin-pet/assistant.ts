import { apiClient } from '@/api/client';
import { consumeChat, type OnProgress } from './chat-stream';

export type PetTarget = { channel_id: number; channel_name: string; model: string; protocol: string };
export type PetEvidence = { title: string; lines: string[]; sample?: string };
export type PetTurn = { role: 'user' | 'assistant'; content: string; reads?: string[]; private?: boolean; detached?: boolean; personal?: boolean; topicOnly?: boolean };
export type PetDraft = { before: string; after: string } & (
    | { kind: 'rule'; revision: string; rule_id: string; scope: string }
    | { kind: 'mapping'; channel_id: number; expected_revision: number; client: string; alias_only?: boolean }
);
export type PetReply = { reply: string; input_tokens: number; output_tokens: number; reads?: string[]; draft?: PetDraft };
export type PetScope = 'none' | 'overview' | 'audit' | 'audit_record' | 'channels' | 'prompts' | 'detection' | 'logs';
export type PetContext = {
    scope: PetScope; record_id?: number; include_sample?: boolean;
    selection?: { log_id?: string; prompt_id?: number; channel_id?: number; rule_id?: string };
};
export const PET_BASE = '/api/v1/assistant';
export type MemoryScope = 'personal' | Exclude<PetScope, 'audit_record' | 'none'>;
export type PetMemory = { id: number; scope: MemoryScope; text: string; updated_at: string };
export type Pin = Pick<PetMemory, 'id' | 'scope' | 'updated_at'>;

export function memoryScope(scope: PetScope): MemoryScope | undefined {
    if (scope === 'none') return undefined;
    return scope === 'audit_record' ? 'audit' : scope;
}

export function memoryIssue(value: string) {
    const text = value.trim();
    if (!text) return '请输入一条偏好。';
    if (Array.from(text).length > 240) return '偏好最多 240 字。';
    if (/\s{2}|[\r\n]|:\/\//.test(text)) return '请使用不含网址、换行或连续空格的短句。';
    const secret = /\b(?:sk[-_]|gh[pousr]_|github_pat_|AKIA|AIza|xox[baprs]-|Bearer\s+|Basic\s+)[\w.+=/-]+|-----BEGIN [\w ]*PRIVATE KEY|eyJ[\w-]+\.[\w-]+\.|:\/\/[^\s/]+:[^\s/]+@/i;
    const field = /(?:(?:api|private|access|secret)[ _-]?key|authorization|password|passwd|secret|token|cookie|密钥|私钥|秘钥|口令|密码|令牌)["' ]*([=:：是为])\s*/gi;
    const assigned = Array.from(text.matchAll(field)).some(match => {
        if (/[=:：]/.test(match[1])) return true;
        const tail = text.slice((match.index ?? 0) + match[0].length);
        return !!tail && !/^(?:什么|怎么|怎样|如何|哪个|哪些|哪种|多少|何时|何处|否|不是|啥|何|一种|一个|一段|一串|用来|指|由|用作|模型|衡量|文本|表示|身份|用户|必要|可选)/.test(tail);
    });
    const opaque = text.match(/[A-Za-z\d_+/=-]{32,}/g)?.some(word => /[a-z]/i.test(word) && /\d/.test(word));
    if (secret.test(text) || assigned || opaque) return '偏好中不能包含密钥或密码。';
    return '';
}

// Use known labels only. Never turn a sample or a rule name into an instruction.
export function recordSuggestion({ lines = [] }: PetEvidence) {
    const has = (prefix: string) => lines.some(line => line.startsWith(prefix));
    if (has('政策事件：')) return '核查这次政策事件：哪些是上游拒绝，哪些是站内处理？';
    if (has('结论：未审')) return '这条记录显示未审。请核对放行原因和缺失的审查步骤。';
    if (has('方法：reply_local')) return '核对回复拦截的依据，区分回复命中与请求命中。';
    if (has('结论：拦截') && has('命中规则：无')) return '没有记录命中规则，拦截依据是什么？请列出仍需核实的证据。';
    if (has('方法：decisions（决策模型）')) return '核对决策模型的分数、命中规则和结论是否一致，指出可能的误判。';
    if (has('方法：local')) return '核对本地规则的命中依据和最终结论，哪些情况可能误判？';
    if (has('方法：openai')) return '核对 OpenAI 审核的分数和处理结果，有哪些依据还不能确定？';
    return '核对本条记录的处理经过和结论，区分已知事实与待查项。';
}

export function defaultScope(route: string): PetScope {
    switch (route) {
        case 'risk-audit': return 'audit';
        case 'log': return 'logs';
        case 'channel': return 'channels';
        case 'prompt': return 'prompts';
        case 'audit': return 'detection';
        case 'dashboard': case 'home': case 'usage': return 'overview';
        default: return 'none';
    }
}

export function targetKey(t: PetTarget) {
    return JSON.stringify([t.channel_id, t.model]);
}

export function petPreference(userID: number, key: 'hidden' | 'model' | 'skin', value?: string): string {
    const name = 'moxia.admin-pet.' + key + '.' + userID;
    try {
        const store = key === 'hidden' ? sessionStorage : localStorage;
        if (value !== undefined) store.setItem(name, value);
        return store.getItem(name) ?? '';
    } catch { return ''; }
}

// Only whole pairs can enter a follow-up; never replay a failed send or a clipped answer.
export function conversation(history: readonly PetTurn[], input: string): PetTurn[] {
    const messages: PetTurn[] = [{ role: 'user', content: input.trim() }];
    let size = Array.from(messages[0].content).length;
    for (let i = history.length - 2; i >= 0 && messages.length < 9; i -= 2) {
        const user = history[i], answer = history[i + 1];
        if (user.role !== 'user' || answer.role !== 'assistant') break;
        const a = Array.from(answer.content).length, u = Array.from(user.content).length;
        if (a > 4000 || u > 4000 || size + a + u > 12000) break;
        size += a + u;
        messages.unshift({ role: 'user', content: user.content }, { role: 'assistant', content: answer.content });
    }
    return messages;
}

export const petAPI = {
    targets: (signal: AbortSignal) => apiClient.get<PetTarget[]>(PET_BASE + '/targets', undefined, { signal }),
    evidence: ({ scope, record_id, include_sample }: PetContext, signal: AbortSignal) =>
        apiClient.post<PetEvidence>(PET_BASE + '/context', { scope,
            ...(record_id ? { record_id } : {}), ...(include_sample ? { include_sample } : {}),
        }, undefined, { signal }),
    memories: (scope: MemoryScope, signal: AbortSignal) =>
        apiClient.get<{ items: PetMemory[] }>(PET_BASE + '/memories', { scope }, { signal }),
    saveMemory: (scope: MemoryScope, value: string, id?: number) => {
        const issue = memoryIssue(value);
        if (issue) throw new Error(issue);
        return apiClient.post<PetMemory>(PET_BASE + '/memories', {
            scope, text: value.trim(), ...(id === undefined ? {} : { id }),
        });
    },
    forgetMemory: (id: number) => apiClient.delete<{ deleted: true }>(PET_BASE + '/memories/' + id),
    chat: (target: PetTarget, scope: PetContext, messages: PetTurn[], signal: AbortSignal, memoryIDs: readonly number[] = [],
        extra?: { earlier?: string[]; on_demand?: boolean; memory_versions?: Record<string, string> }, progress?: OnProgress) => {
        // Choose the wire protocol before dispatch. A stream error must never trigger a second paid request.
        const live = target.protocol === 'anthropic-messages' ? undefined : progress;
        const ids = [...new Set(memoryIDs)].filter(id => Number.isSafeInteger(id) && id > 0).slice(0, 3);
        return apiClient.post<PetReply>(PET_BASE + '/chat', {
            ...scope, channel_id: target.channel_id, model: target.model, messages,
            ...(live ? { stream: true } : {}),
            ...extra,
            ...((memoryScope(scope.scope) || extra?.memory_versions) && ids.length ? { memory_ids: ids } : {}),
        }, undefined, live ? { signal, readSuccess: response => consumeChat(response, signal, live) } : { signal });
    },
};
