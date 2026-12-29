'use client';

import { useEffect, useRef, useState } from 'react';
import { ChevronDown, Pencil, Trash2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { memoryIssue, petAPI, type MemoryScope, type PetMemory } from './assistant';

type Props = {
    scope: MemoryScope;
    selected: PetMemory[];
    onChange: (items: PetMemory[]) => void;
    pending: boolean;
};

export function MemoryChoices({ scope, selected, onChange, pending }: Props) {
    const [expanded, setExpanded] = useState(false);
    const [items, setItems] = useState<PetMemory[]>();
    const [revision, reload] = useState(0);
    const [failed, setFailed] = useState(false);
    const [busy, setBusy] = useState(false);
    const [editing, setEditing] = useState<PetMemory>();
    const [forgetting, setForgetting] = useState<number>();
    const [text, setText] = useState('');
    const [error, setError] = useState('');
    const editor = useRef<HTMLTextAreaElement>(null);
    const issue = memoryIssue(text);
    const active = expanded || selected.length > 0;
    useEffect(() => {
        if (!active) return;
        const request = new AbortController();
        setFailed(false);
        setItems(undefined);
        petAPI.memories(scope, request.signal).then(data => {
            if (!request.signal.aborted) setItems((data.items ?? []).filter(item =>
                item.scope === scope && Number.isSafeInteger(item.id) && item.id > 0));
        }).catch(() => {
            if (!request.signal.aborted) setFailed(true);
        });
        return () => request.abort();
    }, [active, scope, revision]);

    // A changed preference is not the one the admin checked. Don't silently substitute it.
    useEffect(() => {
        if (!selected.length || (!items && !failed)) return;
        const valid = selected.filter(old => items?.some(item => item.id === old.id && item.text === old.text));
        if (valid.length !== selected.length) onChange(valid);
    }, [items, failed, selected, onChange]);

    function edit(item?: PetMemory) {
        setEditing(item);
        if (item) editor.current?.focus();
        setText(item?.text ?? '');
        setForgetting(undefined);
        setError('');
    }
    async function save() {
        if (issue || busy || !items || pending) return;
        if (editing && selected.some(item => item.id === editing.id)) {
            onChange(selected.filter(item => item.id !== editing.id));
        }
        setBusy(true);
        setError('');
        try {
            const saved = await petAPI.saveMemory(scope, text, editing?.id);
            if (saved.scope !== scope || (editing && saved.id !== editing.id)) throw new Error();
            setItems(editing ? items.map(item => item.id === saved.id ? saved : item) : [...items, saved]);
            edit();
        } catch {
            setError('偏好未保存，请检查内容后再试。');
        } finally {
            setBusy(false);
        }
    }
    async function forget(id: number) {
        if (busy || !items || pending || forgetting !== id) return;
        onChange(selected.filter(item => item.id !== id));
        setBusy(true);
        setError('');
        try {
            const result = await petAPI.forgetMemory(id);
            if (!result.deleted) throw new Error();
            setItems(items.filter(item => item.id !== id));
            setForgetting(undefined);
            if (editing?.id === id) edit();
        } catch {
            setError('未能删除这条偏好，请重试。');
        } finally {
            setBusy(false);
        }
    }

    return <section className="min-w-0 border-b text-sm">
        <button type="button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}
            className="flex min-h-11 w-full items-center justify-between gap-2 text-left">
            <span>{selected.length ? `发送时附带 ${selected.length} 条偏好` : '个人偏好'}</span>
            <ChevronDown className={`size-4 ${expanded ? 'rotate-180' : ''}`} />
        </button>
        {expanded && (failed ? <Button type="button" variant="link" onClick={() => reload(n => n + 1)}>读取失败，重新加载</Button>
            : !items ? <p className="pb-2 text-muted-foreground" role="status">正在读取偏好…</p>
            : <fieldset disabled={pending || busy} className="min-w-0 space-y-2 pb-4">
                {!!items.length && <legend className="text-xs text-muted-foreground">勾选后发送，最多 3 条。改选会清空对话。</legend>}
                {items.map((item, index) => {
                    const checked = selected.some(m => m.id === item.id);
                    return <div key={item.id} className="flex min-w-0 flex-wrap items-center gap-2 border-b">
                        <label className="flex min-h-11 min-w-0 flex-1 items-center gap-2 [overflow-wrap:anywhere]">
                            <input type="checkbox" checked={checked} disabled={!checked && selected.length >= 3}
                                className="size-4 shrink-0 accent-primary" onChange={() => onChange(checked
                                    ? selected.filter(m => m.id !== item.id) : [...selected, item])} />
                            {item.text}
                        </label>
                        {forgetting === item.id ? <div className="flex gap-2">
                            <Button type="button" size="sm" variant="ghost" onClick={() => setForgetting(undefined)}>取消</Button>
                            <Button type="button" size="sm" variant="destructive" onClick={() => forget(item.id)}>确认忘记</Button>
                        </div> : <div className="flex gap-2">
                            <Button type="button" size="icon" variant="ghost" aria-label={`编辑第 ${index + 1} 条偏好`} onClick={() => edit(item)}><Pencil /></Button>
                            <Button type="button" size="icon" variant="ghost" aria-label={`忘记第 ${index + 1} 条偏好`} onClick={() => setForgetting(item.id)}><Trash2 /></Button>
                        </div>}
                    </div>;
                })}
                <label className="block space-y-2">{editing ? '编辑偏好' : '新增偏好'}
                    <textarea ref={editor} value={text} rows={2} autoComplete="off"
                        onChange={event => { setText(event.target.value); setError(''); }}
                        className="min-h-11 w-full rounded-lg border bg-background p-2 text-base md:text-sm [field-sizing:content]" />
                </label>
                <div className="flex items-center justify-end gap-2">
                    <span className="mr-auto text-xs text-muted-foreground">{Array.from(text.trim()).length}/240</span>
                    {editing && <Button type="button" variant="ghost" onClick={() => edit()}>取消</Button>}
                    <Button type="button" disabled={!!issue || editing?.text === text.trim()} onClick={save}>{editing ? '保存修改' : '保存偏好'}</Button>
                </div>
                {(error || (text && issue)) && <p role="alert" className="text-xs text-destructive">{error || issue}</p>}
            </fieldset>)}
    </section>;
}
