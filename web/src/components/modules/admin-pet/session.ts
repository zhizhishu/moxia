import { conversation, memoryIssue, memoryScope, type PetContext, type PetTurn, type Pin } from './assistant';

// The transcript is tab memory only. The model sees a smaller, bounded window;
// older topics are verbatim excerpts of ordinary user questions, never answers,
// model tools, private evidence, credentials, or durable preferences.
export const MAX_PAIRS = 32;
export type Thread = { visible: PetTurn[]; earlier: string[]; omitted: number };
export const freshThread = (): Thread => ({ visible: [], earlier: [], omitted: 0 });

function topics(previous: string[], lost: readonly PetTurn[]) {
    const result = previous.slice();
    for (let i = 0; i < lost.length; i += 2) {
        const user = lost[i], answer = lost[i + 1];
        if (user?.role !== 'user' || answer?.role !== 'assistant' || user.detached || (user.private && !user.topicOnly) || answer.reads?.length) continue;
        const text = user.content.trim().replace(/\s+/g, ' ');
        if (!text || text.includes('://') || memoryIssue(Array.from(text).slice(0, 120).join(''))) continue; // Never reattach credentials.
        const chars = Array.from(text);
        const entry = chars.length > 120 ? chars.slice(0, 119).join('') + '…' : text;
        if (!result.includes(entry)) result.push(entry);
    }
    // Preserve the original subject and four recent pivots, not an ever-growing summary of summaries.
    return result.length <= 5 ? result : [result[0], ...result.slice(-4)];
}

export function addPair(thread: Thread, question: string, answer: PetTurn, sensitive: boolean, topicOnly = false): Thread {
    const visible: PetTurn[] = [...thread.visible,
        { role: 'user', content: question, private: sensitive, personal: answer.personal, topicOnly }, { ...answer, private: sensitive }];
    let chars = 0, start = visible.length;
    while (start >= 2 && visible.length - start < MAX_PAIRS * 2) {
        chars += visible[start - 2].content.length + visible[start - 1].content.length;
        if (chars > 64000 && start < visible.length) break;
        start -= 2;
    }
    return { visible: visible.slice(start), earlier: topics(thread.earlier, visible.slice(0, start)), omitted: thread.omitted + start / 2 };
}

export function forModel(thread: Thread, question: string) {
    const available = thread.visible.filter(t => !t.detached);
    const messages = conversation(available, question);
    const outside = available.length - messages.length + 1;
    return { messages, earlier: topics(thread.earlier, available.slice(0, outside)), carried: available.slice(outside) };
}

// Forgetting or changing a preference never wipes the on-screen chat. Its
// earlier responses are not eligible for future model inputs after revocation.
export function detachMemory(thread: Thread): Thread {
    return { ...thread, earlier: [], visible: thread.visible.map(t => t.private ? { ...t, detached: true } : t) };
}

export function ordinaryOnly(thread: Thread, keepPersonal = false): Thread {
    return { ...thread, visible: thread.visible.filter(t => !t.private || (keepPersonal && t.personal)) };
}

// Cross-session opt-in is per administrator AND model/channel. Storage holds
// references, not chat text or memory values. The server rechecks each send.
export const pinKey = (user: number, model: string) => `moxia.admin-pet.pins.1.${user}.${model}`;
export function loadPins(user: number, model: string): Pin[] {
    if (!model) return [];
    try {
        const raw = JSON.parse(localStorage.getItem(pinKey(user, model)) || '[]');
        if (!Array.isArray(raw)) return [];
        return raw.filter((p): p is Pin => p?.scope === 'personal' && Number.isSafeInteger(p.id) && p.id > 0
            && typeof p.updated_at === 'string' && Number.isFinite(Date.parse(p.updated_at))).slice(0, 3)
            .map(({ id, scope, updated_at }) => ({ id, scope, updated_at }));
    } catch { return []; }
}

export function savePins(user: number, model: string, next: Pin[]) {
    if (!model || next.length > 3 || next.some(p => p.scope !== 'personal')) return false;
    try {
        localStorage.setItem(pinKey(user, model), JSON.stringify(next.map(({ id, scope, updated_at }) => ({ id, scope, updated_at }))));
        return true;
    } catch { return false; }
}

export function attached(context: PetContext, pins: Pin[], chosen: Pin[]) {
    const scope = memoryScope(context.scope);
    const allowed = [...pins, ...chosen].filter(m => m.scope === 'personal' || m.scope === scope);
    return Array.from(new Map(allowed.map(item => [item.id, item])).values()).slice(0, 3);
}

export function pageObject(route: string, node: Element): PetContext | undefined {
    const row = node.closest<HTMLElement>('[data-audit-record-id],[data-log-id],[data-channel-id],[data-rule-row],[data-rule-card],[data-rule-id]');
    if (!row) return;
    const { auditRecordId, logId, channelId, ruleId, ruleCard, ruleRow } = row.dataset;
    const promptId = ruleRow || ruleCard;
    const id = (s?: string) => !!s && /^[1-9]\d*$/.test(s) && Number.isSafeInteger(Number(s));
    if (route === 'risk-audit' && id(auditRecordId)) return { scope: 'audit_record', record_id: Number(auditRecordId), selection: {} };
    if (route === 'risk-audit' && ruleId) return { scope: 'audit', selection: { rule_id: ruleId } };
    if (route === 'log' && logId && /^[1-9]\d{0,18}$/.test(logId)) return { scope: 'logs', selection: { log_id: logId } };
    if (route === 'channel' && id(channelId)) return { scope: 'channels', selection: { channel_id: Number(channelId) } };
    if (route === 'prompt' && id(promptId)) return { scope: 'prompts', selection: { prompt_id: Number(promptId) } };
}

// Explicit IDs in chat are an alternative to clicking an object. Never guess
// from a bare number, from a model response, or from multiple possible targets.
export function mentioned(text: string): PetContext | undefined {
    const hits = Array.from(text.matchAll(/(审查记录|请求日志|请求|渠道|提示词规则|提示词)\s*[#＃]\s*([1-9]\d{0,18})(?!\d)/g));
    if (hits.length !== 1) return;
    const [, kind, raw] = hits[0];
    if (kind.startsWith('请求')) return { scope: 'logs', selection: { log_id: raw } };
    const id = Number(raw);
    if (!Number.isSafeInteger(id)) return;
    if (kind === '审查记录') return { scope: 'audit_record', record_id: id, selection: {} };
    if (kind === '渠道') return { scope: 'channels', selection: { channel_id: id } };
    return { scope: 'prompts', selection: { prompt_id: id } };
}

export function targetLabel(ctx: PetContext) {
    const ref = ctx.selection;
    if (ctx.record_id) return `审查记录 #${ctx.record_id}`;
    if (ref?.log_id) return `请求 #${ref.log_id}`;
    if (ref?.rule_id) return `规则 ${ref.rule_id}`;
    if (ref?.channel_id) return `渠道 #${ref.channel_id}`;
    if (ref?.prompt_id) return `提示词 #${ref.prompt_id}`;
    return '';
}
