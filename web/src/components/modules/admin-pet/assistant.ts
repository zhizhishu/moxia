import { apiClient } from '@/api/client';

export type PetTarget = { channel_id: number; channel_name: string; model: string; protocol: string };
export type PetEvidence = { title: string; lines: string[]; sample?: string };
export type PetTurn = { role: 'user' | 'assistant'; content: string };
export type PetReply = { reply: string; input_tokens: number; output_tokens: number };
export type PetScope = 'none' | 'overview' | 'audit' | 'audit_record' | 'channels' | 'prompts' | 'detection' | 'logs';
export type PetContext = { scope: PetScope; record_id?: number; include_sample?: boolean };
export const PET_BASE = '/api/v1/assistant';
export const PET_RECORD = 'moxia:assistant:record';
export const PET_DRAFT = 'moxia:assistant:draft';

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

export function petPreference(userID: number, key: string, value?: string): string {
    const name = 'moxia.admin-pet.' + key + '.' + userID;
    try {
        const store = key === 'hidden' || key === 'feedback' ? sessionStorage : localStorage;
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
        messages.unshift(user, answer);
    }
    return messages;
}

export const petAPI = {
    targets: (signal: AbortSignal) => apiClient.get<PetTarget[]>(PET_BASE + '/targets', undefined, { signal }),
    evidence: (scope: PetContext, signal: AbortSignal) =>
        apiClient.post<PetEvidence>(PET_BASE + '/context', scope, undefined, { signal }),
    chat: (target: PetTarget, scope: PetContext, messages: PetTurn[], signal: AbortSignal) =>
        apiClient.post<PetReply>(PET_BASE + '/chat', {
            ...scope, channel_id: target.channel_id, model: target.model, messages,
        }, undefined, { signal }),
};
