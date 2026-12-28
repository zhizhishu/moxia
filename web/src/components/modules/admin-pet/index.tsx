'use client';

import { useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { ArrowLeft, Minus, Settings2, Sparkles, X } from 'lucide-react';
import { PET_RECORD, petPreference } from './assistant';
import { usePetChat } from './use-pet-chat';
import { usePetPosition } from './use-pet-position';
import { ThemeSettings, usePetTheme } from './theme';
import { ModelChoice, PetChat } from './chat';

const iconButton = 'grid size-11 shrink-0 place-items-center rounded-xl text-muted-foreground hover:bg-muted hover:text-foreground md:size-9';

export function AdminPet({ userID, route }: { userID: number; route: string }) {
    const [hidden, setHidden] = useState(() => petPreference(userID, 'hidden') === '1');
    const [open, setOpen] = useState(false);
    const [settings, showSettings] = useState(false);
    const chat = usePetChat(userID, route, open);
    const move = usePetPosition({ userID, open, onToggle: () => { showSettings(false); setOpen(!open); } });
    const { triggerProps, panelProps, dragging } = move;
    const [idle, setIdle] = useState(false);
    useEffect(() => {
        if (open || hidden || dragging) return;
        const timer = window.setTimeout(() => setIdle(true), 90_000);
        return () => window.clearTimeout(timer);
    }, [open, hidden, dragging, route]);
    const pose = dragging ? 'drag.svg' : chat.pending ? 'thinking.apng' : chat.failure ? 'error.apng'
        : settings ? 'plan.apng' : open && chat.messages.length ? 'passed_long.apng'
        : open ? 'coffee.apng' : idle ? 'sleep.apng' : 'idle.svg';
    const theme = usePetTheme(userID, !hidden, pose);
    const { pickContext } = chat;
    useEffect(() => {
        if (route !== 'risk-audit') return;
        const onRecord = (event: Event) => {
            const id: unknown = (event as CustomEvent).detail;
            if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) return;
            pickContext({ scope: 'audit_record', record_id: id });
            petPreference(userID, 'hidden', '0');
            setHidden(false);
            showSettings(false);
            setOpen(true);
        };
        window.addEventListener(PET_RECORD, onRecord);
        return () => window.removeEventListener(PET_RECORD, onRecord);
    }, [pickContext, route, userID]);
    useEffect(() => {
        if (!open) return;
        const escape = (e: KeyboardEvent) => {
            if (e.key !== 'Escape' || e.defaultPrevented || document.querySelector('[role=dialog][data-state=open],[role=listbox]')) return;
            setOpen(false);
            triggerProps.ref.current?.focus({ preventScroll: true });
        };
        window.addEventListener('keydown', escape);
        return () => window.removeEventListener('keydown', escape);
    }, [open, triggerProps.ref]);
    const hide = () => {
        chat.clear();
        if (chat.context.include_sample) pickContext({ ...chat.context, include_sample: false });
        setOpen(false);
        setHidden(true);
        petPreference(userID, 'hidden', '1');
    };
    if (hidden) return <button type="button" data-pet-restore aria-label="唤回小墨" title="唤回小墨"
        className={iconButton} onClick={() => {
            petPreference(userID, 'hidden', '0'); setHidden(false); showSettings(false); setOpen(true); setIdle(false);
        }}><Sparkles className="size-5 text-primary" /></button>;
    const compact = Number(panelProps.style.maxHeight) < 275;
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
            className="z-[var(--z-overlay)] flex min-h-0 min-w-0 flex-col overflow-y-auto overscroll-contain rounded-3xl border border-border bg-card text-card-foreground shadow-xl motion-safe:animate-in motion-safe:fade-in">
            <div className="flex shrink-0 items-center gap-1 px-3 py-2">
                {settings ? <button type="button" aria-label="返回对话" className={iconButton} onClick={() => showSettings(false)}><ArrowLeft className="size-4" /></button>
                    : <span className="grid size-8 shrink-0 place-items-center rounded-full bg-primary/10 text-primary"><Sparkles className="size-4" /></span>}
                <strong className="ml-1 min-w-0 flex-1 truncate text-base">{settings ? '小墨设置' : '小墨'}</strong>
                {!settings && <button type="button" aria-label="模型与桌宠设置" title="模型与桌宠设置" className={iconButton} onClick={() => showSettings(true)}><Settings2 className="size-4" /></button>}
                <button type="button" aria-label="收起对话" title="收起对话" className={iconButton} onClick={() => setOpen(false)}><Minus className="size-4" /></button>
                <button type="button" aria-label="暂时关闭小墨" title="暂时关闭并清空对话，右上角可唤回" className={iconButton} onClick={hide}><X className="size-4" /></button>
            </div>
            {settings ? <div className="min-h-0 flex-auto space-y-3 overflow-y-auto overscroll-contain px-4 pb-4">
                <ModelChoice chat={chat} />
                <div className="border-y py-3 text-xs leading-5 text-muted-foreground">助手只能读取所选站内资料并给出建议。对话经你选择的模型处理，会消耗渠道额度。创建草稿不会自动保存或启用。</div>
                <ThemeSettings theme={theme} reset={move.reset} />
            </div> : <div className={compact ? 'shrink-0' : 'flex min-h-0 flex-auto flex-col'}>
                <PetChat chat={chat} route={route} userID={userID} close={() => setOpen(false)} settings={() => showSettings(true)} />
            </div>}
        </div>}
    </>, document.body);
}
