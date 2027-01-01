'use client';

import { Fragment, useEffect, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { ArrowUp, Check, ChevronDown, ChevronRight, Copy, Loader2, Square, Undo2, X } from 'lucide-react';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { targetKey } from './assistant';
import { attached, targetLabel } from './session';
import { RuleChange } from './rule-change';
import type { PetChatState } from './use-pet-chat';

const readLabels: Record<string, string> = {
    inspect_request: '核对请求与关联阶段', inspect_record: '读取审查记录', inspect_page: '查看当前页面摘要',
    inspect_failures: '按用户核对失败请求', inspect_failure_sample: '核对代表请求与渠道尝试',
    inspect_mapping: '核对现有映射', inspect_rule: '核对当前规则说明', inspect_prompt_scope: '查看提示词生效范围',
};

type Props = { chat: PetChatState };

export function ModelChoice({ chat }: Props) {
    const options = (chat.targets ?? []).map(t => ({ value: targetKey(t), label: t.model + ' · ' + t.channel_name,
        keywords: t.protocol + ' ' + t.channel_id, group: t.channel_name }));
    return <div className="space-y-2 text-sm">
        <div className="flex items-center justify-between gap-2"><strong>对话模型</strong>
            <button type="button" onClick={chat.refresh} className="ink-link" disabled={!!chat.pending}>刷新列表</button>
        </div>
        <SearchableSelect ariaLabel="选择小墨的渠道与模型" className="min-h-11 w-full" contentClassName="max-w-full"
            value={chat.target ? chat.selection : ''} options={options} onValueChange={chat.pickModel} disabled={!!chat.pending}
            placeholder="请选择对话模型" searchPlaceholder="搜索模型或渠道" emptyText="没有匹配的对话模型" />
        <p className="ink-note">{chat.targetError ? '暂时无法读取渠道，请刷新。'
            : chat.targets?.length === 0 ? '请先在「渠道」启用对话渠道并选择可用模型。'
            : chat.selection && chat.targets && !chat.target ? '上次选择已不可用，请重新选择。'
            : '发送时才使用所选渠道的额度。更换模型会开启新对话。'}</p>
    </div>;
}

function Reads({ reads, latest, live = false }: { reads: string[]; latest: boolean; live?: boolean }) {
    const t = useTranslations('adminPet.stream');
    const [expanded, setExpanded] = useState(true);
    const [reopened, setReopened] = useState(false);
    return <details className="ink-rail" open={latest ? expanded : reopened}>
        <summary onClick={e => { e.preventDefault(); if (latest) setExpanded(!expanded); else setReopened(!reopened); }}>
            <span className="ink-check"><Check /></span>{t('reads', { count: reads.length })}<ChevronDown className="ml-auto size-4" />
        </summary>
        {reads.map((step, i) => <div key={i} className="ink-step"><span className="ink-check"><Check /></span>{live ? step : readLabels[step] ?? '读取站内资料'}</div>)}
    </details>;
}

function Answer({ content }: { content: string }) {
    // Render plain text and fenced code only. Model HTML and links never execute.
    return <div className="ink-answer">{content.split(/```[^\n`]*\n([\s\S]*?)```/g).map((part, i) => i % 2
        ? <pre key={i}><code>{part}</code></pre> : <Fragment key={i}>{part}</Fragment>)}</div>;
}

export function PetChat({ chat, busy, setBusy, remember, manage }: Props & {
    busy: boolean; setBusy: (busy: boolean) => void; remember: (s: string) => void; manage: () => void;
}) {
    const t = useTranslations('adminPet.stream');
    const log = useRef<HTMLDivElement>(null);
    const input = useRef<HTMLTextAreaElement>(null);
    const [copied, setCopied] = useState('');
    const { messages, draft, pending, progress, stopped, target, failure, context, temporary } = chat;
    const following = useRef(true);
    const label = chat.site && !temporary ? targetLabel(context) : '';
    const count = temporary ? 0 : attached(context, chat.pins, chat.memories).length;
    const question = chat.input.trim();
    const note = /^(?:请)?(?:帮我)?记住[：:,，\s]+([\s\S]+)$/u.exec(question)?.[1]?.trim();
    const canSend = !busy && !!question && !pending && (!!note && !temporary || !!target && (!context.include_sample || !!chat.evidence));
    const last = messages.at(-1);
    useEffect(() => {
        if (pending) following.current = true;
    }, [pending]);
    useEffect(() => {
        const el = log.current;
        if (el && following.current) el.scrollTop = el.scrollHeight;
    }, [messages, draft, pending, progress, stopped, failure, chat.receipt, chat.evidence]);
    const submit = () => {
        if (pending) { chat.stop(); return; }
        if (!canSend) return;
        if (note && !temporary) { remember(note); return; }
        setCopied(''); void chat.send();
    };
    const copy = async () => {
        if (!last) return;
        try { await navigator.clipboard.writeText(last.content); setCopied('已复制'); }
        catch { setCopied('请长按选择文字复制'); }
    };
    return <>
        <div ref={log} className="ink-scroll ink-dialog" aria-live="polite" role="log" aria-label="小墨对话"
            onScroll={event => {
                const el = event.currentTarget;
                following.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
            }}>
            {!target ? <ModelChoice chat={chat} /> : !messages.length && !pending && <div className="space-y-1 py-2">
                <p className="text-lg font-medium">{temporary ? '临时对话' : '想聊点什么？'}</p>
                {temporary && <p className="ink-note">不带个人记忆和站内资料，不保留到下一次对话。</p>}
            </div>}
            {chat.thread.omitted > 0 && <p className="ink-note">较早的 {chat.thread.omitted} 轮已移出窗口，仅保留简短话题。</p>}
            {messages.map((item, i) => item.role === 'user'
                ? <div className="ink-query" key={i}>{item.content}</div>
                : <Fragment key={i}>
                    {!!item.reads?.length && <Reads reads={item.reads} latest={i === messages.length - 1 && !pending} />}
                    <Answer content={item.content} />
                </Fragment>)}
            {pending && <><div className="ink-query">{pending}</div>
                {!!progress?.reads.length && <Reads reads={progress.reads} latest live />}
                {progress?.text ? <div aria-live="off" data-pet-stream><Answer content={progress.text} /></div>
                    : <div className="ink-note-line" role="status"><Loader2 className="size-4 motion-safe:animate-spin" />
                        {progress?.reads.length ? t('summarizing') : t('waiting')}</div>}
            </>}
            {stopped && <p className="ink-note-line" role="status">{t('stopped')}</p>}
            {failure && <p className="text-sm text-destructive" role="alert">{failure}</p>}
            {draft && <RuleChange draft={draft} onBusy={setBusy} apply={chat.applied} cancel={() => chat.applied('草稿已取消。')}
                recheck={() => {
                    chat.setDraft(undefined);
                    chat.setInput(draft.kind === 'mapping' ? `核对渠道 #${draft.channel_id}，把 ${draft.client} 改成 ${draft.after}`
                        : `重新核对规则「${draft.rule_id}」的最新说明，拟改为：${draft.after}`);
                    input.current?.focus();
                }} />}
            {chat.receipt && <div role="status" className="space-y-1"><p className="ink-note-line">{chat.receipt}</p>
                {chat.undo && <button type="button" className="ink-link" onClick={chat.restore}><Undo2 className="size-4" />准备还原</button>}
            </div>}
            {last && !pending && !stopped && !failure && !draft && !chat.receipt && <div className="ink-detail gap-x-3">
                <button type="button" onClick={copy}><Copy className="size-4" />{copied || '复制'}</button>
                {!temporary && <button type="button" onClick={() => remember(last.content)}>存为记忆<ChevronRight className="size-4" /></button>}
            </div>}
            {context.include_sample && chat.site && !temporary && <div className="space-y-1">
                <p className="ink-note">{chat.sourceError ? '片段读取失败，请取消后重试。' : !chat.evidence ? '正在读取片段…' : chat.evidence.sample ? '下次发送附带原文片段' : '没有可用片段'}</p>
                {chat.evidence?.sample && <blockquote className="whitespace-pre-wrap text-sm">{chat.evidence.sample}</blockquote>}
            </div>}
        </div>
        <div className="ink-footer">
            {(!temporary && (label || count > 0)) && <div className="ink-detail">
                {label && <button type="button" disabled={busy || !!pending} className="min-w-0 max-w-full" title="不再引用这个对象"
                    onClick={() => chat.pickContext({ scope: 'none' })}><span className="truncate">{label}{context.include_sample ? ' · 含片段' : ''}</span><X className="size-3.5 shrink-0" /></button>}
                {count > 0 && <button type="button" disabled={busy || !!pending} onClick={manage}>附带 {count} 条记忆</button>}
            </div>}
            <form className="ink-composer" onSubmit={e => { e.preventDefault(); submit(); }}>
                <textarea rows={1} aria-label="给小墨发消息" ref={input} autoComplete="off" disabled={busy || !!pending}
                    value={pending ? '' : chat.input} onChange={e => chat.setInput(e.currentTarget.value)}
                    placeholder={pending ? '' : !target ? '先选一个模型…' : draft ? '想怎么改，直接说…' : messages.length ? '继续聊…' : '给小墨发消息…'}
                    onKeyDown={e => {
                        if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing && !window.matchMedia('(pointer: coarse)').matches) {
                            e.preventDefault(); submit();
                        }
                    }} />
                <button className="ink-send" type="submit" aria-label={pending ? t('stop') : note && !temporary ? '核对记忆' : '发送给所选模型'} disabled={!pending && !canSend}>
                    <span>{pending ? <Square className="fill-current" /> : <ArrowUp />}</span>
                </button>
            </form>
        </div>
    </>;
}
