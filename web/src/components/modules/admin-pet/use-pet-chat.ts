'use client';

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { conversation, defaultScope, memoryScope, petAPI, petPreference, targetKey,
    type PetContext, type PetEvidence, type PetMemory, type PetTarget, type PetTurn } from './assistant';

export function usePetChat(userID: number, route: string, open: boolean) {
    const [selection, setSelection] = useState(() => petPreference(userID, 'model'));
    const [targets, setTargets] = useState<PetTarget[]>();
    const [context, setContext] = useState<PetContext>(() => ({ scope: defaultScope(route) }));
    const [recordID, setRecordID] = useState<number>();
    const [memories, setMemories] = useState<PetMemory[]>([]);
    const [evidence, setEvidence] = useState<PetEvidence>();
    const [messages, setMessages] = useState<PetTurn[]>([]);
    const [input, setInput] = useState('');
    const [pending, setPending] = useState('');
    const [failure, setFailure] = useState('');
    const [sourceError, setSourceError] = useState(false);
    const [targetError, setTargetError] = useState(false);
    const [revision, setRevision] = useState(0);
    const sending = useRef<AbortController | null>(null);
    const reading = useRef<AbortController | null>(null);
    const target = targets?.find(t => targetKey(t) === selection);
    const stop = useCallback(() => {
        sending.current?.abort();
        sending.current = null;
        setPending('');
    }, []);
    const clearHistory = useCallback(() => {
        stop();
        setMessages([]);
        setFailure('');
    }, [stop]);
    const clear = useCallback(() => {
        clearHistory();
        setInput('');
        setMemories([]);
    }, [clearHistory]);
    const pickMemories = useCallback((next: PetMemory[]) => {
        clearHistory();
        setMemories(next.filter(item => item.scope === memoryScope(context.scope)).slice(0, 3));
    }, [clearHistory, context.scope]);
    const pickContext = useCallback((next: PetContext) => {
        reading.current?.abort();
        clear();
        setEvidence(undefined);
        setSourceError(false);
        setContext(next);
    }, [clear]);
    const pickModel = (key: string) => {
        if (selection !== key) {
            pickContext({ ...context, include_sample: false });
            setSelection(key);
            petPreference(userID, 'model', key);
        }
    };
    const selected = useRef<number | null>(null);
    const dismiss = useCallback(() => {
        selected.current = null;
        setRecordID(undefined);
        pickContext({ scope: defaultScope(route) });
    }, [pickContext, route]);
    useLayoutEffect(() => {
        dismiss();
        if (route !== 'risk-audit') return;
        const onSelection = (event: Event) => {
            const id: unknown = (event as CustomEvent<number | null>).detail;
            if (id !== null && (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0)) return;
            if (id === selected.current) return;
            selected.current = id;
            setRecordID(id ?? undefined);
            pickContext(id === null ? { scope: 'audit' } : { scope: 'audit_record', record_id: id });
        };
        window.addEventListener('moxia:audit-selection', onSelection);
        return () => window.removeEventListener('moxia:audit-selection', onSelection);
    }, [route, userID, pickContext, dismiss]);
    useEffect(() => () => { sending.current?.abort(); }, []);
    useEffect(() => {
        if (!open) return;
        const c = new AbortController();
        setTargetError(false);
        petAPI.targets(c.signal).then(items => {
            if (!c.signal.aborted) setTargets(items ?? []);
        }).catch(() => {
            if (!c.signal.aborted) { setTargetError(true); setTargets(undefined); }
        });
        return () => c.abort();
    }, [open, revision]);
    useEffect(() => {
        if (!open || context.scope === 'none') return;
        const c = new AbortController();
        reading.current = c;
        setSourceError(false);
        petAPI.evidence(context, c.signal).then(next => {
            if (!c.signal.aborted) setEvidence(next);
        }).catch(() => {
            if (!c.signal.aborted) { setSourceError(true); setEvidence(undefined); }
        });
        return () => c.abort();
    }, [open, context, revision]);
    const send = async () => {
        const text = input.trim();
        if (!target || !text || sending.current || (context.scope !== 'none' && !evidence)) return;
        const request = new AbortController();
        sending.current = request;
        setPending(text);
        setFailure('');
        try {
            const result = await petAPI.chat(target, context, conversation(messages, text), request.signal, memories.map(item => item.id));
            if (request.signal.aborted) return;
            if (!result.reply?.trim()) throw new Error('empty');
            setMessages([...messages.slice(-14), { role: 'user', content: text }, { role: 'assistant', content: result.reply }]);
            setInput('');
        } catch (error) {
            if (!request.signal.aborted) {
                const status = (error as { status?: number; code?: number }).status ?? (error as { code?: number }).code;
                setFailure(status === 429 ? '小墨正在忙，请稍后再发。' : status === 504 ? '模型等待超时，没有自动重发。'
                    : status === 403 ? '需要管理员权限。' : '没有收到完整回复，请检查渠道和模型。');
            }
        } finally {
            if (sending.current === request) { sending.current = null; setPending(''); }
        }
    };
    return { input, setInput, targets, selection, target, pickModel, context, pickContext, recordID, messages, clear, dismiss,
        memories, pickMemories, evidence, sourceError, targetError, failure, pending, stop, send,
        refresh: () => setRevision(n => n + 1) };
}
