'use client';

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import type { ChatProgress } from './chat-stream';
import { defaultScope, memoryScope, petAPI, petPreference, targetKey,
    type PetContext, type PetDraft, type PetEvidence, type PetMemory, type PetTarget, type Pin } from './assistant';
import { addPair, attached, detachMemory, forModel, freshThread, loadPins, mentioned, ordinaryOnly, pageObject, pinKey, savePins } from './session';

function sameObject(a: PetContext, b: PetContext) {
    return a.scope === b.scope && a.record_id === b.record_id && JSON.stringify(a.selection) === JSON.stringify(b.selection);
}

export function usePetChat(userID: number, route: string, open: boolean) {
    const t = useTranslations('adminPet.stream');
    const [selection, setSelection] = useState(() => petPreference(userID, 'model'));
    const [targets, setTargets] = useState<PetTarget[]>();
    const [context, setContext] = useState<PetContext>(() => ({ scope: defaultScope(route) }));
    const [pins, setPins] = useState<Pin[]>(() => loadPins(userID, selection));
    const [memories, setMemories] = useState<PetMemory[]>([]);
    const [temporary, setTemporary] = useState(false);
    const [site, setSite] = useState(true);
    const [evidence, setEvidence] = useState<PetEvidence>();
    const [thread, setThread] = useState(freshThread);
    const [input, setInput] = useState('');
    const [pending, setPending] = useState('');
    const [progress, setProgress] = useState<ChatProgress>();
    const [stopped, setStopped] = useState(false);
    const [failure, setFailure] = useState('');
    const [sourceError, setSourceError] = useState(false);
    const [targetError, setTargetError] = useState(false);
    const [revision, setRevision] = useState(0);
    const [draft, setDraft] = useState<PetDraft>();
    const [receipt, setReceipt] = useState('');
    const [undo, setUndo] = useState<PetDraft>();
    const sending = useRef<AbortController | null>(null);
    const reading = useRef<AbortController | null>(null);
    const target = targets?.find(t => targetKey(t) === selection);
    const stop = useCallback((announce = true) => {
        // A context change silently revokes this turn. A manual stop keeps the question editable.
        setStopped(announce && sending.current !== null);
        sending.current?.abort();
        sending.current = null;
        setProgress(undefined);
        setPending('');
    }, []);
    const discard = useCallback(() => {
        stop(false);
        reading.current?.abort();
        setEvidence(undefined);
        setSourceError(false);
        setFailure('');
        setDraft(undefined);
        setReceipt('');
        setUndo(undefined);
    }, [stop]);
    const selected = useRef<PetContext | undefined>(undefined);
    const clear = useCallback(() => {
        selected.current = undefined;
        discard();
        setInput('');
        setMemories([]);
        setThread(freshThread());
        setContext({ scope: defaultScope(route) });
    }, [discard, route]);
    const changeMemory = useCallback(() => {
        stop(false);
        setDraft(undefined); setUndo(undefined); setReceipt(''); setFailure('');
        setThread(detachMemory);
    }, [stop]);
    const pickMemories = useCallback((next: PetMemory[]) => {
        changeMemory();
        setMemories(next.filter(item => item.scope === 'personal' || item.scope === memoryScope(context.scope)).slice(0, 3));
    }, [changeMemory, context.scope]);
    const pin = useCallback((next: Pin[]) => {
        if (!savePins(userID, selection, next)) return false;
        changeMemory();
        setPins(loadPins(userID, selection));
        return true;
    }, [changeMemory, selection, userID]);
    const pickContext = useCallback((next: PetContext) => {
        selected.current = next;
        // Switching the page or selected object revokes its references, not the
        // administrator's unsent text. Don't carry a sent request to a new target.
        if (sending.current) setInput('');
        discard();
        setMemories(previous => previous.filter(m => m.scope === 'personal'));
        setThread(previous => ordinaryOnly(previous, true));
        setContext(next);
    }, [discard]);
    const pickModel = (key: string) => {
        if (selection === key) return;
        const keep = context.record_id && !selection;
        const unsent = !selection && !sending.current ? input : '';
        clear();
        if (unsent) setInput(unsent);
        selected.current = undefined;
        if (keep) setContext({ ...context, include_sample: false });
        setSelection(key);
        setPins(loadPins(userID, key));
        petPreference(userID, 'model', key);
    };
    const dismiss = useCallback(() => {
        clear();
        selected.current = undefined;
        setTemporary(false);
    }, [clear]);
    const newChat = (privateMode = false) => {
        dismiss();
        setTemporary(privateMode);
    };
    const toggleSite = () => {
        selected.current = undefined;
        pickContext({ scope: defaultScope(route) });
        setSite(!site);
    };
    useLayoutEffect(() => {
        selected.current = undefined;
        pickContext({ scope: defaultScope(route) });
        if (!site || temporary) return;
        const choose = (value: PetContext) => {
            if (selected.current && sameObject(selected.current, value)) return;
            selected.current = value;
            pickContext(value);
        };
        const onObject = (event: Event) => {
            const node = event.target;
            if (typeof Element === 'undefined' || !(node instanceof Element)) return;
            const found = pageObject(route, node);
            if (found) choose(found);
        };
        const onAudit = (event: Event) => {
            if (route !== 'risk-audit') return;
            const id: unknown = (event as CustomEvent<number | null>).detail;
            if (id === null) choose({ scope: 'audit' });
            else if (typeof id === 'number' && Number.isSafeInteger(id) && id > 0) choose({ scope: 'audit_record', record_id: id });
        };
        window.addEventListener('click', onObject, true);
        window.addEventListener('moxia:audit-selection', onAudit);
        return () => {
            window.removeEventListener('click', onObject, true);
            window.removeEventListener('moxia:audit-selection', onAudit);
        };
    }, [route, userID, pickContext, site, temporary]);
    useEffect(() => () => { sending.current?.abort(); reading.current?.abort(); }, []);
    useEffect(() => {
        const reload = (event: StorageEvent) => {
            if (event.key && event.key !== pinKey(userID, selection)) return;
            changeMemory();
            setPins(loadPins(userID, selection));
            setMemories([]);
        };
        window.addEventListener('storage', reload);
        return () => window.removeEventListener('storage', reload);
    }, [userID, selection, changeMemory]);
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
        if (!open || !context.include_sample || !site || temporary) return;
        const c = new AbortController();
        reading.current = c;
        setSourceError(false);
        petAPI.evidence(context, c.signal).then(next => {
            if (!c.signal.aborted) setEvidence(next);
        }).catch(() => {
            if (!c.signal.aborted) { setSourceError(true); setEvidence(undefined); }
        });
        return () => c.abort();
    }, [open, context, revision, site, temporary]);
    const send = async () => {
        const text = input.trim();
        if (!target || !text || sending.current || (context.include_sample && !evidence)) return;
        setStopped(false);
        if (Array.from(text).length > 4000) { setFailure('单条消息最多 4000 字。'); return; }
        const mentions = text.match(/(?:审查记录|请求日志|请求|渠道|提示词规则|提示词)\s*[#＃]\s*\d+/g);
        const named = site && !temporary ? (mentions && mentions.length > 1 ? { scope: 'none' as const } : mentioned(text)) : undefined;
        const moved = named !== undefined && !sameObject(named, context);
        const effective: PetContext = temporary || !site ? { scope: 'none' } : moved && named ? named : context;
        if (moved) {
            pickContext(effective);
            selected.current = effective;
            setInput(text);
        }
        const request = new AbortController();
        sending.current = request;
        // Sample sharing is a one-send grant, including cancellation and failure.
        if (effective.include_sample) {
            setEvidence(undefined);
            setContext({ ...effective, include_sample: false });
        }
        setProgress(undefined);
        setPending(text);
        setFailure('');
        setReceipt('');
        setUndo(undefined);
        setDraft(undefined);
        const prev = moved ? ordinaryOnly(thread, true) : thread;
        const { messages, earlier, carried } = forModel(prev, text);
        // A draft isn't a user instruction or evidence of a write. Include the
        // proposal only during the same object's follow-up, never its password.
        if (!moved && draft && messages.length > 1) {
            const last = messages[messages.length - 2];
            const proposed = '上一份待核对草稿，未执行：' + draft.after;
            const size = messages.reduce((n, m) => n + Array.from(m.content).length, 0);
            if (Array.from(proposed).length <= 4000 && size + Array.from(proposed).length <= 12000) last.content = proposed;
        }
        const used = temporary ? [] : attached(effective, pins, moved ? memories.filter(m => m.scope === 'personal') : memories);
        const versions = Object.fromEntries(used.filter(m => m.updated_at).map(m => [m.id, m.updated_at]));
        const refs = effective.scope === 'audit_record' && !effective.selection ? { ...effective, selection: {} } : effective;
        try {
            const result = await petAPI.chat(target, refs, messages, request.signal, used.map(m => m.id), {
                ...(!temporary && site ? { on_demand: true } : {}),
                ...(used.length && Object.keys(versions).length === used.length ? { memory_versions: versions } : {}),
                ...(earlier.length ? { earlier } : {}),
            }, next => {
                if (!request.signal.aborted && sending.current === request) setProgress(next);
            });
            if (request.signal.aborted) return;
            if (!result.reply?.trim()) throw new Error('empty');
            const hasSite = !!(result.reads?.length || result.draft || effective.include_sample || carried.some(t => t.private && !t.personal));
            const sensitive = hasSite || !!used.length;
            const personal = sensitive && !hasSite && used.every(m => m.scope === 'personal');
            // Only ordinary questions (no site object / sample / read) can become
            // topics. Pinned notes themselves and the replies stay out of them.
            const topicOnly = personal && !effective.selection && !effective.record_id && !effective.include_sample;
            const saved = addPair(prev, text, { role: 'assistant', content: result.reply, reads: result.reads, personal }, sensitive, topicOnly);
            if (effective.include_sample) for (const turn of saved.visible.slice(-2)) turn.detached = true;
            setThread(saved);
            setDraft(result.draft);
            setInput('');
        } catch (error) {
            if (!request.signal.aborted) {
                const e = error as { status?: number; code?: number; error_code?: string; message?: string };
                const status = e.status ?? e.code;
                if (status === 409 && (e.error_code === 'assistant_memory_changed' || e.message?.includes('记忆'))) {
                    pin([]); setMemories([]); setFailure('记忆已变化，请重新勾选后再发送。');
                } else setFailure(status === 429 ? '小墨正在忙，请稍后再发。' : status === 504 ? t('timeout')
                    : status === 403 ? '需要管理员权限。' : status === 404 ? '找不到这条记录，可能已过期。'
                    : status === 400 && e.message?.includes('凭据') ? '消息或上下文里可能含有凭据。请去掉实际密钥或密码再发。'
                    : status === 400 ? '请检查本次查询条件或所选模型。' : status === 409 ? '配置已发生变化，请重新核对。'
                    : t('interrupted'));
            }
        } finally {
            if (sending.current === request) { sending.current = null; setPending(''); setProgress(undefined); }
        }
    };
    function applied(message: string, reverse?: PetDraft) {
        setDraft(undefined); setReceipt(message); setUndo(reverse);
    }
    function restore() {
        setDraft(undo); setReceipt(''); setUndo(undefined);
    }
    return { input, setInput, targets, selection, target, pickModel, context, pickContext, recordID: context.record_id,
        messages: thread.visible, thread, clear, dismiss, newChat, temporary, site, toggleSite, pins, pin, draft, setDraft,
        receipt, undo, restore, applied, memories, pickMemories, evidence, sourceError, targetError, failure, pending, progress, stopped, stop, send,
        refresh: () => setRevision(n => n + 1) };
}

export type PetChatState = ReturnType<typeof usePetChat>;
