'use client';

import { useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { ArrowLeft, Minus, Settings2, Sparkles, X } from 'lucide-react';
import { petPreference } from './assistant';
import { usePetChat } from './use-pet-chat';
import { usePetPosition } from './use-pet-position';
import { ThemeSettings, usePetTheme } from './theme';
import { ModelChoice, PetChat } from './chat';
import { RuleChange } from './rule-change';

const iconButton = 'grid size-11 shrink-0 place-items-center rounded-xl text-muted-foreground hover:bg-muted hover:text-foreground md:size-9';
const titles = { chat: '小墨', settings: '小墨设置', rules: '修订规则说明' };
type View = keyof typeof titles;
type Props = { userID: number; route: string };

export function AdminPet({ userID, route }: Props) {
    return <PetWindow key={userID} userID={userID} route={route} />;
}

function PetWindow({ userID, route }: Props) {
    const [hidden, setHidden] = useState(() => petPreference(userID, 'hidden') === '1');
    const [open, setOpen] = useState(false);
    const [view, setView] = useState<View>('chat');
    const [idle, setIdle] = useState(false);
    const chat = usePetChat(userID, route, open);
    const { stop } = chat;
    const move = usePetPosition({ userID, open, onToggle: () => {
        if (hidden) {
            petPreference(userID, 'hidden', '0');
            setHidden(false);
        }
        if (open) stop();
        setIdle(false);
        setView('chat');
        setOpen(!open);
    } });
    const { triggerProps, panelProps, dragging } = move;
    useEffect(() => {
        if (open || hidden || dragging) return;
        const timer = window.setTimeout(() => setIdle(true), 90_000);
        return () => window.clearTimeout(timer);
    }, [open, hidden, dragging, route]);
    const pose = dragging ? 'drag.svg' : chat.pending ? 'thinking.apng' : chat.failure ? 'error.apng'
        : open && view !== 'chat' ? 'plan.apng' : open && chat.messages.length ? 'passed_long.apng'
        : open ? 'coffee.apng' : idle ? 'sleep.apng' : 'idle.svg';
    const theme = usePetTheme(userID, !hidden, pose);
    useEffect(() => {
        if (!open) return;
        const escape = (e: KeyboardEvent) => {
            if (e.key !== 'Escape' || e.defaultPrevented || document.querySelector('[role=dialog][data-state=open],[role=listbox]')) return;
            stop();
            setOpen(false);
            triggerProps.ref.current?.focus({ preventScroll: true });
        };
        window.addEventListener('keydown', escape);
        return () => window.removeEventListener('keydown', escape);
    }, [open, stop, triggerProps.ref]);
    const hide = () => {
        chat.pickContext({ ...chat.context, include_sample: false });
        setOpen(false);
        setHidden(true);
        petPreference(userID, 'hidden', '1');
    };
    const show = (next: View) => {
        if (panelProps.ref.current) panelProps.ref.current.scrollTop = 0;
        setView(next);
    };
    if (hidden) return createPortal(<button {...triggerProps} data-pet-restore aria-label="唤回小墨" title="唤回小墨"
        className="z-[var(--z-overlay)] grid cursor-grab place-items-center rounded-full text-primary active:cursor-grabbing">
        <span className="grid size-11 place-items-center rounded-full border bg-card shadow-md"><Sparkles className="size-5" /></span>
    </button>, document.body);
    const compact = Number(panelProps.style.maxHeight) < 275;
    const scrollPadding = compact ? '' : view === 'chat' ? 'scroll-pt-16 scroll-pb-36' : 'scroll-pt-16';
    const last = chat.messages.at(-1);
    return createPortal(<>
        <button {...triggerProps} data-admin-pet aria-label={open ? '收起小墨' : '打开小墨'} title="小墨 · 点击打开，拖动换位置"
            onPointerEnter={() => setIdle(false)}
            className="group z-[var(--z-overlay)] grid cursor-grab place-items-center rounded-2xl outline-none focus-visible:ring-2 focus-visible:ring-primary active:cursor-grabbing">
            {theme.url ? (
                // The image is an authenticated local blob, not a public or remotely hosted asset.
                // eslint-disable-next-line @next/next/no-img-element
                <img src={theme.url} alt="" draggable={false} className="pointer-events-none size-full select-none object-contain drop-shadow-md" />
            ) : <span aria-hidden className="pointer-events-none relative grid size-12 place-items-center rounded-2xl rounded-br-md border border-border bg-card text-primary shadow-md transition-transform group-hover:-translate-y-1 motion-reduce:transform-none">
                <span className="flex gap-2 rounded-xl bg-primary/15 px-2 py-3"><i className="h-2 w-1 rounded-full bg-primary" /><i className="h-2 w-1 rounded-full bg-primary" /></span>
                <Sparkles className="absolute -right-1 -top-1 size-4 fill-card" />
            </span>}
        </button>
        {open && <div {...panelProps} role="region" aria-label="小墨站内助手" data-pet-panel
            className={`${scrollPadding} z-[var(--z-overlay)] flex min-h-0 min-w-0 flex-col overflow-y-auto overscroll-contain rounded-3xl border border-border bg-card text-card-foreground shadow-xl motion-safe:animate-in motion-safe:fade-in`}>
            <div className={`${compact ? '' : 'sticky top-0 z-10'} flex shrink-0 items-center gap-2 bg-card p-2`}>
                {view !== 'chat' && <button type="button" aria-label="返回对话" className={iconButton} onClick={() => show('chat')}><ArrowLeft className="size-4" /></button>}
                <strong className="ml-2 min-w-0 flex-1 truncate text-base">{titles[view]}</strong>
                {view === 'chat' && <>
                    <button type="button" className="min-h-11 shrink-0 text-sm text-primary disabled:opacity-50" disabled={!!chat.pending} onClick={() => show('rules')}>修订规则</button>
                    <button type="button" aria-label="模型与桌宠设置" title="模型与桌宠设置" className={iconButton} onClick={() => show('settings')}><Settings2 className="size-4" /></button>
                </>}
                <button type="button" aria-label="收起对话" title="收起对话" className={iconButton} onClick={() => { stop(); setOpen(false); }}><Minus className="size-4" /></button>
                <button type="button" aria-label="暂时关闭小墨" title="暂时关闭并清空对话" className={iconButton} onClick={hide}><X className="size-4" /></button>
            </div>
            {view === 'settings' ? <div className="shrink-0 space-y-4 px-4 pb-4">
                <ModelChoice chat={chat} />
                <p className="text-xs leading-5 text-muted-foreground">发送时，所选模型会处理对话和附带资料，并消耗渠道额度。</p>
                <ThemeSettings theme={theme} reset={move.reset} />
            </div> : view === 'rules' ? <RuleChange key={`${route}:${chat.recordID ?? ''}`} reply={last?.role === 'assistant' ? last.content : undefined} />
                : <PetChat chat={chat} panel={panelProps.ref} compact={compact} settings={() => show('settings')} revise={() => show('rules')} />}
        </div>}
    </>, document.body);
}
