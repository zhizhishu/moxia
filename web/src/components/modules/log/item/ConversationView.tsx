'use client';

import { useMemo, useState, type ReactNode } from 'react';
import type { LogImagePlaceholderText } from '../LogImagePlaceholder';
import { containsSavedImagePlaceholder } from '../log-image';
import { CopyIconButton } from '@/components/common/CopyButton';
import { useReaderText } from './reader-copy';
import type { ReadingPart, Transcript, Turn } from './transcript';

type ReaderProps = { imageText: typeof LogImagePlaceholderText; labels: ReturnType<typeof useReaderText> };
const pageSize = 24;
const textPreview = 6000;
const action = 'min-h-11 rounded-lg text-xs font-medium text-primary hover:underline md:min-h-8';

// Native disclosure keyboard behavior, without mounting or serializing the hidden payload.
function Fold({ title, children }: { title: ReactNode; children: ReactNode }) {
    const [open, setOpen] = useState(false);
    return (
        <details className="min-w-0" onToggle={(event) => setOpen(event.currentTarget.open)}>
            <summary className="min-h-11 cursor-pointer content-center py-2 text-xs font-medium leading-5 text-muted-foreground [overflow-wrap:anywhere] hover:text-foreground md:min-h-8">{title}</summary>
            {open && <div className="min-w-0 space-y-3 pb-3 pl-3">{children}</div>}
        </details>
    );
}

function Batch<T>({ items, render, more }: { items: T[]; render: (item: T) => ReactNode; more: string }) {
    const [limit, setLimit] = useState(pageSize);
    return <>
        {items.slice(0, limit).map((item, index) => <div key={index} className="min-w-0">{render(item)}</div>)}
        {limit < items.length && <button type="button" className={action} onClick={() => setLimit(limit + pageSize)}>
            {more} · {items.length - limit}
        </button>}
    </>;
}

function Text({ text, code, imageText: ImageText, labels }: ReaderProps & { text: string; code?: boolean }) {
    const [full, setFull] = useState(false);
    const shortened = !full && text.length > textPreview;
    const shown = shortened ? text.slice(0, textPreview - Number((text.codePointAt(textPreview - 1) ?? 0) > 0xffff)) : text;
    return <>
        <div className="group/part flex min-w-0 items-start gap-1">
            <div dir="auto" className={`min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:anywhere] ${code ? 'font-mono text-xs leading-5' : 'text-sm leading-6'}`}>
                {containsSavedImagePlaceholder(shown) ? <ImageText text={shown} /> : shown}
            </div>
            {text && <span role="group" aria-label={labels.copyPart} title={labels.copyPart} className="shrink-0">
                <CopyIconButton text={text} className="grid size-11 place-items-center rounded-lg text-muted-foreground hover:bg-muted md:size-7 md:opacity-60 md:group-hover/part:opacity-100 md:focus-visible:opacity-100" copyIconClassName="size-3.5" checkIconClassName="size-3.5" />
            </span>}
        </div>
        {shortened && <button type="button" className={action} onClick={() => setFull(true)}>{labels.moreItems}…</button>}
    </>;
}

function Payload({ item, ...reader }: ReaderProps & { item: ReadingPart }) {
    const text = useMemo(() => item.text ?? JSON.stringify(item.payload, null, 2), [item]);
    return <Text {...reader} text={text} code={item.payload !== undefined} />;
}

function Part({ item, ...reader }: ReaderProps & { item: ReadingPart }) {
    if (item.kind === 'text') return <Text {...reader} text={item.text ?? ''} />;
    if (item.kind === 'refusal') return <>
        <span className="text-xs text-muted-foreground">{reader.labels.refusal}</span>
        <Text {...reader} text={item.text ?? ''} />
    </>;
    return (
        <Fold title={<>{reader.labels[item.kind]}{item.label && <span className="ml-2 font-mono font-normal">{item.label}</span>}</>}>
            <Payload item={item} {...reader} />
        </Fold>
    );
}

function Message({ turn, latest, ...reader }: ReaderProps & { turn: Turn; latest?: boolean }) {
    return (
        <section className="min-w-0 space-y-1" data-role={turn.role}>
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs leading-5 [overflow-wrap:anywhere]">
                {latest && <span className="font-medium text-primary">{reader.labels.latest}</span>}
                <span className="font-mono text-muted-foreground">{turn.role}{turn.name && ` · ${turn.name}`}</span>
                {turn.index !== undefined && <span className="text-muted-foreground">#{turn.index}</span>}
            </div>
            <Batch items={turn.parts} more={reader.labels.moreItems} render={(item) => <Part item={item} {...reader} />} />
        </section>
    );
}

export function ConversationView({ view, imageText }: { view: Transcript; imageText: typeof LogImagePlaceholderText }) {
    const labels = useReaderText();
    const reader = { labels, imageText };
    const messages = (turns: Turn[]) => (
        <Batch items={turns} more={labels.moreItems} render={(turn) => <Message turn={turn} {...reader} />} />
    );
    return (
        <div className="min-w-0 space-y-3 py-3 font-sans text-foreground">
            {view.latest && <Message turn={view.latest} latest {...reader} />}
            {messages(view.current)}
            <div className="min-w-0">
                {view.history.length > 0 && <Fold title={`${labels.history} · ${view.history.length}`}>{messages(view.history)}</Fold>}
                {view.context.length > 0 && <Fold title={`${labels.context} · ${view.context.length}`}>{messages(view.context)}</Fold>}
                {view.definitions.length > 0 && <Fold title={`${labels.definitions} · ${view.definitions.length}`}>
                    <Batch items={view.definitions} more={labels.moreItems} render={(item) => <Part item={item} {...reader} />} />
                </Fold>}
            </div>
        </div>
    );
}
