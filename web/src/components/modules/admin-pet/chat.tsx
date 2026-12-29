'use client';

import { type RefObject, useEffect, useRef, useState } from 'react';
import { ArrowUp, ChevronRight, Loader2, Square, Trash2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Switch } from '@/components/ui/switch';
import { memoryScope, recordSuggestion, targetKey, type PetScope } from './assistant';
import { MemoryChoices } from './memory-choices';
import type { usePetChat } from './use-pet-chat';

type Chat = ReturnType<typeof usePetChat>;
const scopes: Record<PetScope, string> = {
    overview: '站点概况', audit: '审查与费用', audit_record: '本条审查', channels: '渠道健康',
    prompts: '提示词规则', detection: '检测任务', logs: '请求统计', none: '不附站内资料',
};
const suggestions: Record<Exclude<PetScope, 'audit_record'>, string> = {
    overview: '今天站内有哪些异常值得先看？', audit: '最近的拦截主要在哪个环节？平台审查费用如何？',
    channels: '哪些渠道最近需要检查？给出处理顺序。', prompts: '哪些规则的作用范围可能重叠？',
    detection: '最近有哪些检测任务没有完成？', logs: '帮我分析最近的失败率和异常趋势。',
    none: '在墨匣里，通用前置审查与决策复判有什么区别？',
};
const tiny = 'inline-flex min-h-8 items-center justify-center gap-2 rounded-lg px-2 text-xs hover:bg-muted max-md:min-h-11 max-md:min-w-11 disabled:opacity-50';

export function ModelChoice({ chat }: { chat: Chat }) {
    const options = (chat.targets ?? []).map(t => ({ value: targetKey(t), label: t.model + ' · ' + t.channel_name,
        keywords: t.protocol + ' ' + t.channel_id, group: t.channel_name }));
    return <div className="space-y-2 text-sm">
        <div className="flex items-center justify-between gap-2"><strong>对话模型</strong>
            <button type="button" onClick={chat.refresh} className={tiny + ' text-primary'} disabled={!!chat.pending}>刷新列表</button>
        </div>
        <SearchableSelect ariaLabel="选择小墨的渠道与模型" className="min-h-11 w-full" contentClassName="max-w-full"
            value={chat.target ? chat.selection : ''} options={options} onValueChange={chat.pickModel} disabled={!!chat.pending}
            placeholder="请选择站内渠道和模型" searchPlaceholder="搜索模型或渠道" emptyText="没有匹配的对话模型" />
        <p className="text-xs leading-5 text-muted-foreground">{chat.targetError ? '暂时无法读取渠道，请刷新。'
            : chat.targets?.length === 0 ? '请先在「渠道」启用对话渠道并选择可用模型。'
            : chat.selection && chat.targets && !chat.target ? '上次选择已不可用，请重新选择。'
            : '切换模型会清空对话。'}</p>
    </div>;
}

function Evidence({ chat }: { chat: Chat }) {
    const { scope, record_id, include_sample } = chat.context;
    return <section className="space-y-2">
        <SearchableSelect ariaLabel="允许小墨查看的站内资料" searchable={false} className="min-h-11 w-full" disabled={!!chat.pending}
            value={scope} onValueChange={s => {
                if (s === scope) return;
                if (s === 'audit_record') {
                    if (chat.recordID) chat.pickContext({ scope: s, record_id: chat.recordID });
                } else chat.pickContext({ scope: s as PetScope });
            }}
            options={(Object.keys(scopes) as PetScope[]).filter(k => k !== 'audit_record' || chat.recordID).map(k => ({
                value: k, label: k === 'audit_record' ? '审查记录 #' + chat.recordID : scopes[k],
            }))} />
        {chat.sourceError ? <button type="button" className={tiny + ' text-destructive'} onClick={chat.refresh}>资料读取失败，点此重试</button>
            : scope !== 'none' && !chat.evidence ? <p className="text-xs text-muted-foreground">正在读取本站资料…</p> : null}
        {chat.evidence && <details key={scope + String(record_id)}>
            <summary className="min-h-11 cursor-pointer py-3 text-sm [overflow-wrap:anywhere]">发送时附带 · {chat.evidence.title}</summary>
            <ul className="space-y-2 text-xs leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                {chat.evidence.lines?.map((line, i) => <li key={i}>{line}</li>)}
            </ul>
        </details>}
        {record_id && <label className="flex min-h-11 items-center justify-between gap-2 text-sm">
            附上本条记录的样本片段
            <Switch checked={!!include_sample} disabled={!!chat.pending}
                onCheckedChange={checked => chat.pickContext({ ...chat.context, include_sample: checked })} />
        </label>}
        {include_sample && chat.evidence?.sample && <blockquote className="whitespace-pre-wrap border-l-2 pl-4 text-xs leading-5 [overflow-wrap:anywhere]">{chat.evidence.sample}</blockquote>}
    </section>;
}

function ReplyTools({ reply, revise }: { reply: string; revise?: () => void }) {
    const [hint, setHint] = useState('');
    const copy = async () => {
        try { await navigator.clipboard.writeText(reply); setHint('已复制'); }
        catch { setHint('请长按文字复制'); }
    };
    return <div className="flex flex-wrap items-center justify-end gap-2 pt-2">
        {hint && <span role="status" className="text-xs text-muted-foreground">{hint}</span>}
        <Button type="button" size="sm" variant="ghost" onClick={copy}>复制</Button>
        {revise && <Button type="button" size="sm" variant="link" onClick={revise}>摘取建议修订规则</Button>}
    </div>;
}

export function PetChat({ chat, panel, compact, settings, revise }: {
    chat: Chat; panel: RefObject<HTMLDivElement | null>; compact: boolean; settings: () => void; revise: () => void;
}) {
    const input = useRef<HTMLTextAreaElement>(null);
    const { context, messages, pending, target } = chat;
    useEffect(() => {
        const el = panel.current;
        if (el && (messages.length || pending || chat.failure)) el.scrollTop = el.scrollHeight;
    }, [panel, messages, pending, chat.failure]);
    const canSend = !!target && !pending && chat.input.trim() !== '' && (context.scope === 'none' || !!chat.evidence);
    const scope = memoryScope(context.scope);
    const suggestion = context.scope === 'audit_record'
        ? chat.evidence && recordSuggestion(chat.evidence) : suggestions[context.scope];
    return <>
        <div className="min-w-0 shrink-0 space-y-2 px-4 pb-4">
            {!target && <ModelChoice chat={chat} />}
            <Evidence chat={chat} />
            {scope && <MemoryChoices key={`${chat.selection}:${context.scope}:${context.record_id ?? ''}`}
                scope={scope} selected={chat.memories} onChange={chat.pickMemories} pending={!!pending} />}
            {!messages.length && !pending && suggestion && <button type="button"
                className="flex min-h-11 w-full items-center justify-between gap-2 py-2 text-left text-sm hover:text-primary"
                onClick={() => { chat.setInput(suggestion); input.current?.focus(); }}>
                {suggestion}<ChevronRight className="size-4 shrink-0 text-muted-foreground" />
            </button>}
            {messages.map((m, i) => m.role === 'user'
                ? <p key={i} className="ml-6 whitespace-pre-wrap rounded-2xl rounded-br-md bg-primary/10 px-4 py-2 text-sm [overflow-wrap:anywhere]">{m.content}</p>
                : <div key={i}><p className="whitespace-pre-wrap text-sm leading-6 [overflow-wrap:anywhere]">{m.content}</p>
                    <ReplyTools key={m.content.slice(0, 36)} reply={m.content} revise={!pending && i === messages.length - 1 ? revise : undefined} /></div>)}
            {pending && <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground"><Loader2 className="size-4 motion-safe:animate-spin" />正在回答…</p>}
            {chat.failure && <p role="alert" className="text-sm text-destructive">{chat.failure}</p>}
        </div>
        <form className={`${compact ? '' : 'sticky bottom-0'} min-w-0 shrink-0 border-t bg-card px-4 py-2`}
            onSubmit={e => { e.preventDefault(); if (canSend) void chat.send(); }}>
            <div className="flex items-end gap-2 rounded-xl border bg-background p-2 focus-within:border-primary">
                <textarea aria-label="问小墨" ref={input} rows={2} disabled={!!pending} className="min-h-11 min-w-0 flex-1 resize-none bg-transparent text-base outline-none md:text-sm"
                    placeholder={target ? '问问小墨…' : '先选择对话模型'} value={chat.input} maxLength={4000}
                    onChange={e => chat.setInput(e.target.value)} onKeyDown={e => {
                        if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing && !window.matchMedia('(pointer: coarse)').matches) {
                            e.preventDefault(); if (canSend) void chat.send();
                        }
                    }} />
                {pending ? <button key="stop" type="button" aria-label="停止回答" onClick={chat.stop} className="grid size-11 shrink-0 place-items-center rounded-xl bg-muted"><Square className="size-4" /></button>
                    : <button key="submit" type="submit" aria-label="发送给所选模型" disabled={!canSend} className="grid size-11 shrink-0 place-items-center rounded-xl bg-primary text-primary-foreground disabled:opacity-40 md:size-9"><ArrowUp className="size-5" /></button>}
            </div>
            <div className="flex min-w-0 items-center justify-between gap-2 text-xs text-muted-foreground">
                <button type="button" className="min-h-11 min-w-0 truncate text-left hover:text-primary" onClick={settings} title="模型与权限">{target ? target.model + ' · ' + target.channel_name : '选择渠道模型'}</button>
                {!!messages.length && <button type="button" aria-label="清空对话" onClick={chat.clear} className={tiny} disabled={!!pending}><Trash2 className="size-4" /></button>}
            </div>
        </form>
    </>;
}
