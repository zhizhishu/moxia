'use client';

import { useEffect, useRef, useState } from 'react';
import { Check, Pencil, Pin, PinOff, Trash2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { memoryIssue, memoryScope, petAPI, type MemoryScope, type PetMemory } from './assistant';
import { attached } from './session';
import type { PetChatState } from './use-pet-chat';

const sections: Record<MemoryScope, string> = {
    personal: '个人记忆', audit: '审查与风控', channels: '渠道', logs: '请求日志',
    prompts: '提示词', detection: '检测', overview: '站点概况',
};
const options = Object.entries(sections).map(([value, label]) => ({ value, label }));

type Props = { chat: PetChatState; initialText: string; done: () => void };
export function MemoryChoices({ chat, initialText, done }: Props) {
    const [scope, setScope] = useState<MemoryScope>('personal');
    const [items, setItems] = useState<PetMemory[]>();
    const [revision, reload] = useState(0);
    const [busy, setBusy] = useState(false);
    const [editing, setEditing] = useState<PetMemory>();
    const [forgetting, setForgetting] = useState<number>();
    const [text, setText] = useState(initialText);
    const [error, setError] = useState('');
    const [notice, setNotice] = useState('');
    const editor = useRef<HTMLTextAreaElement>(null);
    const issue = memoryIssue(text);
    const allowed = !chat.temporary && (scope === 'personal' || (chat.site && scope === memoryScope(chat.context.scope)));
    const active = attached(chat.context, chat.pins, chat.memories);
    const full = (items?.length ?? 0) >= 24 && !editing;

    useEffect(() => {
        const c = new AbortController();
        setItems(undefined); setError('');
        petAPI.memories(scope, c.signal).then(result => {
            if (!c.signal.aborted) setItems((result.items ?? []).filter(m => m.scope === scope && m.id > 0));
        }).catch(() => { if (!c.signal.aborted) setError('读取记忆失败，请重试。'); });
        return () => c.abort();
    }, [scope, revision]);

    function edit(item?: PetMemory) {
        setEditing(item); setText(item?.text ?? ''); setError(''); setForgetting(undefined); setNotice('');
        if (item) editor.current?.focus();
    }
    function detach(id: number) {
        if (chat.pins.some(m => m.id === id)) chat.pin(chat.pins.filter(m => m.id !== id));
        if (chat.memories.some(m => m.id === id)) chat.pickMemories(chat.memories.filter(m => m.id !== id));
    }
    function pin(item: PetMemory) {
        const included = chat.pins.some(m => m.id === item.id);
        const next = chat.pins.filter(m => m.id !== item.id);
        if (!included) next.push(item);
        if (!chat.pin(next)) { setError('无法保存常用选择，请检查浏览器存储权限。'); return; }
        chat.pickMemories(chat.memories.filter(m => m.id !== item.id));
        setNotice(included ? '已取消常用。' : '今后这个模型的新对话也会带上这条记忆。');
    }
    async function save() {
        if (issue || busy || !items || full) return;
        if (items.some(m => m.text === text.trim() && m.id !== editing?.id)) { setError('这条已经记住了。'); return; }
        setBusy(true); setError('');
        try {
            const saved = await petAPI.saveMemory(scope, text, editing?.id);
            if (saved.scope !== scope || !saved.id || (editing && saved.id !== editing.id)) throw new Error();
            if (editing) detach(saved.id);
            setItems([saved, ...items.filter(item => item.id !== saved.id)]);
            edit(); setNotice('已保存。勾选用于本次对话，图钉可设为常用。');
        } catch { setError('未能保存，请检查内容与长度。'); }
        finally { setBusy(false); }
    }
    async function forget(id: number) {
        if (busy || !items || forgetting !== id) return;
        setBusy(true); setError('');
        try {
            if (!(await petAPI.forgetMemory(id)).deleted) throw new Error();
            detach(id); setItems(items.filter(m => m.id !== id)); setForgetting(undefined);
            if (editing?.id === id) edit();
            setNotice('已忘记。之后的消息不再附带它。');
        } catch { setError('未能删除，请重试。'); }
        finally { setBusy(false); }
    }
    return <div className="space-y-4 text-sm" data-pet-memory>
        <div className="flex min-w-0 items-center gap-3">
            <SearchableSelect ariaLabel="记忆范围" className="min-h-11 min-w-0 flex-1" disabled={busy} searchable={false}
                value={scope} options={options} onValueChange={next => { edit(); setItems(undefined); setScope(next as MemoryScope); }} />
            <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{items?.length ?? '–'} / 24</span>
        </div>
        <p className="text-xs leading-5 text-muted-foreground">{chat.temporary ? '临时对话不会使用记忆。'
            : !allowed ? '本页不使用该范围的记忆，仍可管理。' : !chat.target ? '选择对话模型后可以使用记忆。'
            : `勾选后发给 ${chat.target.model}，最多 3 条。${scope === 'personal' ? '常用记忆在本机沿用到这个模型的新对话。' : ''}`}</p>
        {error && <p role="alert" className="text-destructive">{error}</p>}
        {notice && <p role="status" className="text-primary">{notice}</p>}
        {!items ? error ? <Button variant="outline" onClick={() => reload(n => n + 1)}>重新加载</Button> : <p role="status">正在读取…</p>
            : <fieldset disabled={busy || !!chat.pending} className="min-w-0 space-y-4">
                <div className="space-y-2">
                    <textarea aria-label={editing ? '编辑记忆' : '新增记忆'} ref={editor} value={text} rows={2} autoComplete="off"
                        placeholder="例如：回答时先给结论" onChange={e => { setText(e.target.value); setError(''); setNotice(''); }}
                        className="block min-h-11 w-full rounded-xl border border-input bg-background px-3 py-2 text-base md:text-sm" />
                    <div className="flex items-center gap-2">
                        <span className="mr-auto text-xs tabular-nums text-muted-foreground">{Array.from(text.trim()).length}/240</span>
                        {editing && <Button type="button" variant="ghost" onClick={() => edit()}>取消</Button>}
                        <Button type="button" disabled={!!issue || editing?.text === text.trim() || full} onClick={save}>{editing ? '保存修改' : '记住这条'}</Button>
                    </div>
                    {full ? <p>记忆已满，请先整理旧条目。</p> : text && issue && <p className="text-destructive">{issue}</p>}
                </div>
                {items.map((item, index) => {
                    const pinned = chat.pins.some(m => m.id === item.id);
                    const checked = active.some(m => m.id === item.id);
                    const use = allowed && !!chat.target && (checked || active.length < 3);
                    return <div key={item.id} className="flex min-w-0 flex-wrap items-center gap-y-1">
                        <button type="button" role="checkbox" aria-checked={checked} disabled={!use}
                            className="flex min-h-11 min-w-24 flex-1 items-center gap-2 pr-1 text-left [overflow-wrap:anywhere]"
                            onClick={() => checked ? detach(item.id) : chat.pickMemories([...chat.memories, item])}>
                            {allowed && <span className="grid size-4 shrink-0 place-items-center rounded border border-input bg-card">{checked && <Check className="size-4 text-primary" />}</span>}
                            <span>{item.text}</span>
                        </button>
                        {forgetting === item.id ? <div className="flex gap-1">
                            <Button type="button" variant="ghost" onClick={() => setForgetting(undefined)}>取消</Button>
                            <Button type="button" variant="destructive" onClick={() => forget(item.id)}>确认忘记</Button>
                        </div> : <div className="flex shrink-0">
                            {scope === 'personal' && <button type="button" className="ink-icon" disabled={!use} aria-pressed={pinned}
                                aria-label={`${pinned ? '取消常用' : '设为常用'}第 ${index + 1} 条记忆`} onClick={() => pin(item)}>
                                {pinned ? <PinOff className="size-4 text-primary" /> : <Pin className="size-4" />}</button>}
                            <button type="button" className="ink-icon" aria-label={`编辑第 ${index + 1} 条记忆`} onClick={() => edit(item)}><Pencil /></button>
                            <button type="button" className="ink-icon" aria-label={`忘记第 ${index + 1} 条记忆`} onClick={() => setForgetting(item.id)}><Trash2 /></button>
                        </div>}
                    </div>;
                })}
            </fieldset>}
        <Button className="w-full" type="button" variant="outline" disabled={busy} onClick={done}>回到对话</Button>
    </div>;
}
