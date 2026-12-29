'use client';

import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ArrowLeft, BookOpen, ChevronRight, Minus, Settings2, SquarePen, X } from 'lucide-react';
import { Switch } from '@/components/ui/switch';
import { petPreference } from './assistant';
import { usePetChat } from './use-pet-chat';
import { useInkDock } from './ink-dock';
import { ThemeSettings, usePetTheme } from './theme';
import { ModelChoice, PetChat } from './chat';
import { MemoryChoices } from './memory-choices';
import { forModel } from './session';
import './ink.css';

type Props = { userID: number; route: string };
type View = 'chat' | 'settings' | 'memory';
const titles = { chat: '小墨', settings: '小墨设置', memory: '私人记忆' };

// No third-party artwork is bundled. A small original line glyph is also
// available before the owner installs the private pack and in reduced motion.
function Crab({ url, pose }: { url: string; pose?: boolean }) {
    if (!url) return <svg viewBox="0 0 44 36" width={pose ? 44 : 30} height={pose ? 36 : 25} fill="none" aria-hidden="true">
        <g stroke="#cc704e" strokeWidth="2.6" strokeLinecap="round" strokeLinejoin="round">
            <path d="M10 17 Q5 17 4 11 M34 17 Q39 17 40 11 M12 22 L5 24 3 28 M16 25 L12 31 M28 25 L32 31 M32 22 L39 24 41 28" />
            <path fill="#df8966" d="M10 17 Q11 10 22 10 Q33 10 34 17 C36 31 8 31 10 17Z" />
            <path d="M4 12 Q1 10 2 6 L5 8 8 5 Q10 10 4 12 M40 12 Q43 10 42 6 L39 8 36 5 Q34 10 40 12" />
        </g>
        <g fill="#312920"><circle cx="17" cy="17" r="1.6" /><circle cx="27" cy="17" r="1.6" /></g>
    </svg>;
    return <span className="ink-crab">
        {/* Authenticated local blob, never sent to an image optimizer. */}
        {/* eslint-disable-next-line @next/next/no-img-element */}
        <img src={url} alt="" draggable={false} className={pose ? 'ink-pose' : undefined} />
    </span>;
}

export function AdminPet({ userID, route }: Props) {
    return <PetWindow key={userID} userID={userID} route={route} />;
}

function PetWindow({ userID, route }: Props) {
    const [open, setOpen] = useState(false);
    const [view, setView] = useState<View>('chat');
    const [busy, setBusy] = useState(false);
    const [prefill, setPrefill] = useState('');
    const [hidden, hide] = useState(() => petPreference(userID, 'hidden') === '1');
    const launcher = useRef<HTMLButtonElement>(null);
    const chat = usePetChat(userID, route, open);
    const { stop } = chat;
    const dock = useInkDock(route);
    const [idle, setIdle] = useState(false);
    useEffect(() => {
        setIdle(false);
        if (open) return;
        const timer = window.setTimeout(() => setIdle(true), 90_000);
        return () => window.clearTimeout(timer);
    }, [open, route]);
    const activity = !open ? idle ? 'sleep.apng' : 'idle.svg' : chat.pending ? 'thinking.apng'
        : chat.failure ? 'error.apng' : chat.draft ? 'plan.apng' : chat.receipt ? 'passed_long.apng' : 'idle.svg';
    const theme = usePetTheme(userID, !hidden, activity);
    useEffect(() => {
        if (!open || busy) return;
        const escape = (event: KeyboardEvent) => {
            if (event.key !== 'Escape' || event.defaultPrevented || document.querySelector('[role=dialog][data-state=open],[role=listbox]')) return;
            if (view !== 'chat') { setView('chat'); setPrefill(''); return; }
            stop(); setOpen(false); launcher.current?.focus({ preventScroll: true });
        };
        window.addEventListener('keydown', escape);
        return () => window.removeEventListener('keydown', escape);
    }, [open, stop, busy, view]);
    const toggle = () => {
        if (busy) return;
        if (hidden) { hide(false); petPreference(userID, 'hidden', '0'); }
        if (open) { stop(); launcher.current?.focus({ preventScroll: true }); }
        setPrefill(''); setView('chat'); setOpen(!open);
    };
    const close = () => {
        chat.dismiss(); setOpen(false); hide(true); setPrefill(''); setView('chat');
        petPreference(userID, 'hidden', '1');
    };
    const remember = (text: string) => { setPrefill(text); setView('memory'); };
    const done = () => { setView('chat'); if (prefill && /^\s*(?:请)?(?:帮我)?记住[：:,，\s]/u.test(chat.input)) chat.setInput(''); setPrefill(''); };
    const temporary = chat.temporary;
    const snippets = view === 'settings' ? forModel(chat.thread, '').earlier : [];
    const newChat = (temp = false) => { chat.newChat(temp); setPrefill(''); setView('chat'); };
    return createPortal(<div className="ink-dock" ref={dock}>
        {open && <div role="region" aria-label="小墨站内助手" data-pet-panel className="ink-window">
            <div className="ink-head">
                {view !== 'chat' && <button className="ink-icon" type="button" aria-label="返回对话" onClick={done}><ArrowLeft /></button>}
                <div className="ink-title">
                    {view === 'chat' && <Crab url={theme.idleURL} />}
                    <span className="truncate">{titles[view]}</span>
                    {temporary && view === 'chat' && <small>临时</small>}
                </div>
                <span className="flex-1" />
                {view === 'chat' && <>
                    <button type="button" className="ink-icon" title="新对话" aria-label="新对话" disabled={busy} onClick={() => newChat()}><SquarePen /></button>
                    <button type="button" className="ink-icon" title="私人记忆和设置" aria-label="私人记忆和设置" disabled={busy || !!chat.pending} onClick={() => setView('settings')}><Settings2 /></button>
                </>}
                <button type="button" className="ink-icon" aria-label="收起小墨" title="收起" disabled={busy} onClick={toggle}><Minus /></button>
            </div>
            {view === 'chat' ? <PetChat chat={chat} busy={busy} setBusy={setBusy} remember={remember} manage={() => remember('')} />
                : <div className="ink-scroll ink-settings" key={view}>
                    {view === 'memory' ? <MemoryChoices chat={chat} initialText={prefill} done={done} /> : <div className="space-y-4">
                        {!temporary && <button className="ink-setup" type="button" onClick={() => remember('')}>
                            <span className="flex items-center gap-2"><BookOpen className="size-4" />私人记忆</span><ChevronRight className="size-4" />
                        </button>}
                        <div>
                            <button className="ink-setup" type="button" onClick={() => newChat(!temporary)}>
                                {temporary ? '回到普通对话' : '新建临时对话'}<ChevronRight className="size-4" />
                            </button>
                            <p className="ink-note">新对话清空当前聊天，不删除已保存的记忆。临时对话不带记忆和站内资料。</p>
                        </div>
                        <details>
                            <summary className="min-h-11 cursor-pointer py-2 text-sm">这次对话记住了什么？</summary>
                            <p className="ink-note">只保留最近 32 轮供回看。回复时最多带 4 轮完整对话和 5 条较早的问题摘录，不额外调用模型。刷新后聊天消失。</p>
                            {snippets.length > 0 && <ol className="space-y-2 pt-2 text-sm">{snippets.map((text, i) => <li key={i}>{text}</li>)}</ol>}
                        </details>
                        <ModelChoice chat={chat} />
                        {!temporary && <div>
                            <label className="ink-setup">按需使用站内工具<Switch checked={chat.site} onCheckedChange={chat.toggleSite} /></label>
                            <p className="ink-note">仅在发送后可查当前页面摘要或对象。不开启时仅聊天。</p>
                            {chat.site && chat.recordID && <label className="ink-setup">附带记录 #{chat.recordID} 的原文片段
                                <Switch checked={!!chat.context.include_sample} onCheckedChange={checked => chat.pickContext({ ...chat.context, include_sample: checked })} />
                            </label>}
                        </div>}
                        <ThemeSettings theme={theme} />
                        <button className="ink-setup text-sm text-muted-foreground" type="button" onClick={close}>关闭小墨并清空对话<X className="size-4" /></button>
                    </div>}
                </div>}
        </div>}
        <button ref={launcher} type="button" data-admin-pet={hidden ? undefined : ''} data-pet-restore={hidden ? '' : undefined}
            aria-label={hidden ? '唤回小墨' : open ? '收起小墨窗口' : '打开小墨'} aria-expanded={open} disabled={busy} className="ink-launch" onClick={toggle}>
            {hidden ? <BookOpen className="size-5 text-muted-foreground" /> : <Crab url={theme.url} pose={theme.file !== 'idle.svg'} />}
        </button>
    </div>, document.body);
}
