'use client';

import { type ReactNode, useEffect, useRef, useState } from 'react';
import { ArrowUp, Check, ChevronRight, Flag, Loader2, Square, Trash2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { PET_DRAFT, petPreference, targetKey, type PetScope } from './assistant';
import type { usePetChat } from './use-pet-chat';

type Chat = ReturnType<typeof usePetChat>;
const scopes: Record<PetScope, string> = {
    overview: '站点概况', audit: '审查与费用', audit_record: '本条审查', channels: '渠道健康',
    prompts: '提示词规则', detection: '检测任务', logs: '请求统计', none: '不附站内资料',
};
const suggestions: Record<PetScope, string> = {
    overview: '今天站内有哪些异常值得先看？', audit: '最近的拦截主要在哪个环节？平台审查费用如何？',
    audit_record: '这次由哪一步处理？区分已记录的事实和还需要核实的地方。',
    channels: '哪些渠道最近需要检查？给出处理顺序。', prompts: '哪些规则的作用范围可能重叠？',
    detection: '最近有哪些检测任务没有完成？', logs: '帮我分析最近的失败率和异常趋势。',
    none: '在墨匣里，通用前置审查与决策复判有什么区别？',
};
const tiny = 'inline-flex min-h-8 items-center justify-center gap-1 rounded-lg px-2 text-xs hover:bg-muted max-md:min-h-11 disabled:opacity-50';

const pill = 'shrink-0 gap-1 rounded-full px-4 max-md:min-h-11 max-[360px]:px-2 max-[360px]:text-xs';
const softPill = pill + ' bg-foreground/5 text-foreground hover:bg-foreground/10 hover:text-foreground';
const draftPill = pill + ' bg-neutral-900 text-white hover:bg-neutral-800 dark:bg-neutral-100 dark:text-neutral-900 dark:hover:bg-neutral-200';

export function ModelChoice({ chat }: { chat: Chat }) {
    const options = (chat.targets ?? []).map(t => ({ value: targetKey(t), label: t.model + ' · ' + t.channel_name,
        keywords: t.protocol + ' ' + t.channel_id, group: t.channel_name }));
    return <div className="space-y-2 text-sm">
        <div className="flex items-center justify-between gap-2"><strong>对话模型</strong>
            <button type="button" onClick={chat.refresh} className={tiny + ' text-primary'} disabled={!!chat.pending}>刷新列表</button>
        </div>
        <SearchableSelect ariaLabel="选择小墨的渠道与模型" className="min-h-11 w-full" contentClassName="max-w-full"
            value={chat.target ? chat.selection : ''} options={options} onValueChange={chat.pickModel} disabled={!!chat.pending}
            placeholder="请选择站内渠道和模型" searchPlaceholder="搜索 DeepSeek、模型或渠道" emptyText="没有匹配的对话模型" />
        <p className="text-xs leading-5 text-muted-foreground">{chat.targetError ? '暂时无法读取渠道，请刷新。'
            : chat.targets?.length === 0 ? '请先在「渠道」启用对话渠道并选择可用模型。'
            : chat.selection && chat.targets && !chat.target ? '上次选择已不可用，请重新选择。'
            : '仅展示已启用的对话渠道。小墨负责解释和起草，原有 Decisions 规则评分不变。切换模型会清空对话。'}</p>
    </div>;
}

function Evidence({ chat }: { chat: Chat }) {
    const { scope, record_id, include_sample } = chat.context;
    return <section className="space-y-2">
        <SearchableSelect ariaLabel="允许小墨查看的站内资料" searchable={false} className="min-h-10 w-full" disabled={!!chat.pending}
            value={scope} onValueChange={s => { if (s !== scope) chat.pickContext({ scope: s as PetScope }); }}
            options={(Object.keys(scopes) as PetScope[]).filter(k => k !== 'audit_record' || record_id).map(k => ({
                value: k, label: k === 'audit_record' ? '审查记录 #' + record_id : scopes[k],
            }))} />
        {chat.sourceError ? <button type="button" className={tiny + ' text-destructive'} onClick={chat.refresh}>资料读取失败，点此重试</button>
            : scope !== 'none' && !chat.evidence ? <p className="text-xs text-muted-foreground">正在读取本站资料…</p> : null}
        {chat.evidence && <details className="min-w-0 rounded-xl bg-muted/50 p-3 text-sm" key={scope + String(record_id)}>
            <summary className="cursor-pointer break-words text-xs font-medium text-foreground">发送时附带 · {chat.evidence.title}</summary>
            <ul className="mt-2 space-y-1 break-words text-xs leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                {chat.evidence.lines?.map((line, i) => <li key={i}>{line}</li>)}
            </ul>
        </details>}
        {record_id && <label className="flex min-h-10 items-center gap-2 text-xs text-muted-foreground">
            <input type="checkbox" checked={!!include_sample} disabled={!!chat.pending} className="size-4 accent-primary"
                onChange={e => chat.pickContext({ ...chat.context, include_sample: e.target.checked })} />
            允许附上这条记录的样本片段
        </label>}
        {include_sample && chat.evidence?.sample && <blockquote className="max-w-full whitespace-pre-wrap rounded-xl border p-3 text-xs leading-5 [overflow-wrap:anywhere]">{chat.evidence.sample}</blockquote>}
    </section>;
}

function ReplyTools({ reply, audit, close, mark }: { reply: string; audit: boolean; close: () => void; mark?: ReactNode }) {
    const [hint, setHint] = useState('');
    const copy = async () => {
        try { await navigator.clipboard.writeText(reply); setHint('已复制'); }
        catch { setHint('请长按文字复制'); }
    };
    const draft = () => {
        // The risk editor must acknowledge the event. No data is written here.
        const event = new CustomEvent(PET_DRAFT, { cancelable: true, detail: reply });
        if (!window.dispatchEvent(event)) close();
        else setHint('请先关闭已有编辑框，或复制到规则编辑器');
    };
    return <div className="space-y-2 pt-2">
        <div role="group" aria-label="回复操作" className="flex flex-wrap items-center justify-end gap-2">
            <Button type="button" variant="ghost" className={softPill + ' text-muted-foreground'} onClick={copy}>复制</Button>
            {mark}
            {audit && <Button type="button" className={draftPill} onClick={draft}>带入规则草稿</Button>}
        </div>
        {hint && <p role="status" className="text-right text-xs text-muted-foreground">{hint}</p>}
    </div>;
}

function ReviewMark({ chat, userID, id }: { chat: Chat; userID: number; id: number }) {
    const [marked, setMarked] = useState(() => petPreference(userID, 'feedback').split(',').includes(String(id)));
    function toggle() {
        const prior = petPreference(userID, 'feedback').split(',').filter(x => x !== String(id) && /^\d+$/.test(x));
        petPreference(userID, 'feedback', (marked ? prior : [String(id), ...prior]).slice(0, 80).join(','));
        setMarked(!marked);
        if (!marked) chat.setInput('我认为这条判断有误。请先核实审查阶段，给出误判可能性、能区分的正反例和可验证的修正建议，证据不足时明确说明。');
        else chat.setInput('');
    }
    return <Button type="button" variant="ghost" aria-pressed={marked} className={softPill}
        aria-label={marked ? '撤销误判标记' : '标记疑似误判'} title={marked ? '点击撤销误判标记' : '仅本次会话，不改原判'}
        disabled={!!chat.pending} onClick={toggle}>
        {marked ? <Check aria-hidden /> : <Flag aria-hidden />}{marked ? '已标记' : '标记疑似误判'}
    </Button>;
}

export function PetChat({ chat, route, userID, close, settings }: {
    chat: Chat; route: string; userID: number; close: () => void; settings: () => void;
}) {
    const stream = useRef<HTMLDivElement>(null);
    const input = useRef<HTMLTextAreaElement>(null);
    const { context, messages, pending, target } = chat;
    useEffect(() => {
        const el = stream.current;
        if (el) el.scrollTop = messages.length || pending || chat.failure ? el.scrollHeight : 0;
    }, [messages, pending, chat.failure]);
    const mark = context.record_id ? <ReviewMark key={context.record_id} id={context.record_id} userID={userID} chat={chat} /> : null;
    const canSend = !!target && chat.input.trim() !== '' && (context.scope === 'none' || !!chat.evidence);
    const starter = (text: string) => { chat.setInput(text); input.current?.focus({ preventScroll: true }); };
    return <>
        <div ref={stream} className="min-h-0 min-w-0 flex-auto space-y-3 overflow-y-auto overscroll-y-contain px-4 pb-3">
            {!target && <ModelChoice chat={chat} />}
            <Evidence chat={chat} />
            {mark && !messages.length && <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                {mark}
                <span>仅本次会话，不改原判</span>
            </div>}
            {!messages.length && !pending && <div className="space-y-2">
                <p className="text-sm font-medium">想先看什么？</p>
                <button type="button" className="flex min-h-11 w-full items-center justify-between gap-2 rounded-xl border px-3 py-2 text-left text-sm hover:bg-muted"
                    onClick={() => starter(suggestions[context.scope])}>{suggestions[context.scope]}<ChevronRight className="size-4 shrink-0 text-muted-foreground" /></button>
                {route === 'risk-audit' && <button type="button" className={tiny + ' text-primary'} onClick={() => starter('请根据现有资料只起草一条自然语言复判规则，明确命中和不命中的边界，不修改任何配置。')}>帮我起草复判规则</button>}
            </div>}
            {messages.map((m, i) => m.role === 'user'
                ? <p key={i} className="ml-6 whitespace-pre-wrap rounded-2xl rounded-br-md bg-primary/10 px-3 py-2 text-sm [overflow-wrap:anywhere]">{m.content}</p>
                : <div key={i} className="space-y-1"><p className="whitespace-pre-wrap text-sm leading-6 [overflow-wrap:anywhere]">{m.content}</p>
                    <ReplyTools key={m.content.slice(0, 36)} reply={m.content} audit={route === 'risk-audit'} close={close}
                        mark={i === messages.length - 1 ? mark : null} /></div>)}
            {pending && <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground"><Loader2 className="size-4 motion-safe:animate-spin" />正在分析，未修改站内数据…</p>}
            {chat.failure && <p role="alert" className="text-sm text-destructive">{chat.failure}</p>}
        </div>
        <form className="min-w-0 shrink-0 space-y-2 border-t px-4 py-3" onSubmit={e => { e.preventDefault(); if (canSend) void chat.send(); }}>
            <div className="flex items-end gap-1 rounded-xl border bg-background p-1 focus-within:border-primary">
                <textarea aria-label="问小墨" ref={input} rows={2} disabled={!!pending} className="min-h-11 min-w-0 flex-1 resize-none bg-transparent px-2 py-1 text-base outline-none md:text-sm"
                    placeholder={target ? '问问这条记录或站内情况…' : '先选择对话模型'} value={chat.input} maxLength={4000}
                    onChange={e => chat.setInput(e.target.value)} onKeyDown={e => {
                        if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing && !window.matchMedia('(pointer: coarse)').matches) {
                            e.preventDefault(); if (canSend) void chat.send();
                        }
                    }} />
                {pending ? <button key="stop" type="button" aria-label="停止回答" onClick={chat.stop} className="grid size-11 shrink-0 place-items-center rounded-xl bg-muted"><Square className="size-4" /></button>
                    : <button key="submit" type="submit" aria-label="发送给所选模型" disabled={!canSend} className="grid size-11 shrink-0 place-items-center rounded-xl bg-primary text-primary-foreground disabled:opacity-40 md:size-9"><ArrowUp className="size-5" /></button>}
            </div>
            <div className="flex min-w-0 items-center justify-between gap-1 text-xs text-muted-foreground">
                <button type="button" className="min-w-0 truncate text-left hover:text-primary" onClick={settings} title="模型与权限">{target ? target.model + ' · ' + target.channel_name : '选择渠道模型'}</button>
                {messages.length ? <button type="button" aria-label="清空对话" onClick={chat.clear} className={tiny} disabled={!!pending}><Trash2 className="size-4" /></button> : <span className="shrink-0">发送才调用</span>}
            </div>
        </form>
    </>;
}
