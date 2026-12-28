'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { conversation, defaultScope, petAPI, petPreference, targetKey,
    type PetContext, type PetEvidence, type PetTarget, type PetTurn } from './assistant';

export function usePetChat(userID: number, route: string, open: boolean) {
    const [selection, setSelection] = useState(() => petPreference(userID, 'model'));
    const [targets, setTargets] = useState<PetTarget[]>();
    const [context, setContext] = useState<PetContext>(() => ({ scope: defaultScope(route) }));
    const [evidence, setEvidence] = useState<PetEvidence>();
    const [messages, setMessages] = useState<PetTurn[]>([]);
    const [input, setInput] = useState('');
    const [pending, setPending] = useState('');
    const [failure, setFailure] = useState('');
    const [sourceError, setSourceError] = useState(false);
    const [targetError, setTargetError] = useState(false);
    const [revision, setRevision] = useState(0);
    const sending = useRef<AbortController | null>(null);
    const target = targets?.find(t => targetKey(t) === selection);
    const stop = useCallback(() => {
        sending.current?.abort();
        sending.current = null;
        setPending('');
    }, []);
    const clear = useCallback(() => {
        stop();
        setMessages([]);
        setFailure('');
        setInput('');
    }, [stop]);
    const pickContext = useCallback((next: PetContext) => {
        clear();
        setEvidence(undefined);
        setSourceError(false);
        setContext(next);
    }, [clear]);
    const pickModel = (key: string) => {
        if (selection !== key) {
            clear();
            setSelection(key);
            petPreference(userID, 'model', key);
            if (context.include_sample) pickContext({ ...context, include_sample: false });
        }
    };
    useEffect(() => {
        pickContext({ scope: defaultScope(route) });
    }, [route, pickContext]);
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
            const result = await petAPI.chat(target, context, conversation(messages, text), request.signal);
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
    return { input, setInput, targets, selection, target, pickModel, context, pickContext, messages, clear,
        evidence, sourceError, targetError, failure, pending, stop, send, refresh: () => setRevision(n => n + 1) };
}
