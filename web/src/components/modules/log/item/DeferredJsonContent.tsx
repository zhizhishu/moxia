'use client';

import { memo, useEffect, useMemo, useState } from 'react';
import { Loader2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import JsonView from '@uiw/react-json-view';
import { githubDarkTheme } from '@uiw/react-json-view/githubDark';
import { githubLightTheme } from '@uiw/react-json-view/githubLight';
import { useTheme } from 'next-themes';
import { useMorphingDialog } from '@/components/ui/morphing-dialog';
import { CopyIconButton } from '@/components/common/CopyButton';
import { splitSavedImagePlaceholders } from '../log-image';
import type { LogImagePlaceholderText, renderLogImageJsonString } from '../LogImagePlaceholder';
import { ConversationView } from './ConversationView';
import { useReaderText } from './reader-copy';
import { readTranscript, type BodySide } from './transcript';

// UTF-16 units, not a byte limit. A preview must never be used as a transcript or copy source.
const AUTO_READ_CHARS = 128 * 1024;
const DETAIL_PREVIEW_CHARS = 2048;
const tab = 'min-h-11 rounded-lg px-2 text-xs font-medium text-muted-foreground hover:bg-muted aria-pressed:bg-muted aria-pressed:text-foreground md:min-h-8';

type BodyProps = {
    content: string | undefined;
    fallbackText: string;
    heading?: string;
    side?: BodySide;
    incomplete?: boolean;
    imagePlaceholders?: boolean;
    imageText: typeof LogImagePlaceholderText;
    imageString: typeof renderLogImageJsonString;
};

export function savedPreview(text: string, tail: boolean): string {
    if (text.length <= DETAIL_PREVIEW_CHARS) return text;
    const cut = tail ? text.length - DETAIL_PREVIEW_CHARS : DETAIL_PREVIEW_CHARS;
    const inset = (text.codePointAt(cut - 1) ?? 0) > 0xffff ? 1 : 0;
    return tail ? text.slice(cut + inset) : text.slice(0, cut - inset);
}

function StoredText({ content, imagePlaceholders, imageString, onInspect }: BodyProps & { content: string; onInspect: () => void }) {
    const t = useTranslations('log.card');
    const [expandAll, setExpandAll] = useState(false);
    const [showingTail, setShowingTail] = useState(false);
    const preview = !expandAll && content.length > DETAIL_PREVIEW_CHARS;
    const shown = preview ? savedPreview(content, showingTail) : content;
    // Keep the placeholder itself selectable in the exact saved text, even for invalid JSON.
    const images = useMemo(() => imagePlaceholders ? splitSavedImagePlaceholders(shown).flatMap((segment) =>
        segment.type === 'image' ? [segment.placeholder.raw] : []) : [], [shown, imagePlaceholders]);
    return <>
        {preview && (
            <div className="flex min-w-0 flex-wrap items-center gap-1 py-1 font-sans text-xs text-muted-foreground">
                <span className="mr-auto tabular-nums">{t(showingTail ? 'previewTail' : 'previewHead')}</span>
                <button type="button" className={tab} onClick={() => { onInspect(); setShowingTail(!showingTail); }}>
                    {t(showingTail ? 'showHead' : 'showTail')}
                </button>
                <button type="button" className={tab} onClick={() => { onInspect(); setExpandAll(true); }}>{t('showAll')}</button>
            </div>
        )}
        {images.length > 0 && <div className="flex flex-wrap gap-2 py-2">
            {images.map((value, i) => <span key={i}>{imageString({}, { type: 'value', value })}</span>)}
        </div>}
        <pre data-slot="code-region" className={`min-w-0 max-w-full rounded-xl p-3 font-mono text-xs leading-relaxed text-foreground ${
            shown.length > AUTO_READ_CHARS ? 'overflow-x-auto whitespace-pre' : 'whitespace-pre-wrap [overflow-wrap:anywhere]'
        }`}>{shown}</pre>
    </>;
}

function BodyReader(props: BodyProps & { content: string }) {
    const { content, side, incomplete, imageText, imageString, imagePlaceholders } = props;
    const labels = useReaderText();
    const t = useTranslations('log.card');
    const { resolvedTheme } = useTheme();
    const [mode, setMode] = useState<'read' | 'raw' | 'json'>('read');
    const [requested, setRequested] = useState(false);
    const large = content.length > AUTO_READ_CHARS;
    const canRead = side && !incomplete && !/\[truncated[^\]]*\]\s*$/i.test(content.slice(-160));
    // Keep the first frame cheap, then open the latest input on a normal
    // retained transcript. A manual choice of raw text always wins.
    useEffect(() => {
        if (!canRead || !large || requested || mode !== 'read' || content.length > 1024 * 1024) return;
        const timer = window.setTimeout(() => setRequested(true), 180);
        return () => window.clearTimeout(timer);
    }, [canRead, content, large, mode, requested]);
    const view = useMemo(() => canRead && side && (!large || requested) ? readTranscript(content, side) : null,
        [content, canRead, side, large, requested]);
    const reading = view && mode === 'read';
    // The optional JSON explorer is secondary to the literal text. Don't parse a huge
    // body or a truncated head/tail to decide whether to offer it.
    const tree = useMemo(() => {
        if (reading || large || incomplete) return null;
        try {
            const data: unknown = JSON.parse(content);
            return data && typeof data === 'object' ? data : null;
        } catch { return null; }
    }, [content, reading, large, incomplete]);
    const showTree = tree && mode === 'json';
    return <>
        <div className="flex min-w-0 flex-wrap items-center gap-1 bg-card py-1 font-sans md:sticky md:top-0 md:z-10">
            {props.heading && <h3 className="mr-auto text-sm font-medium">{props.heading}</h3>}
            {view && side && <button type="button" aria-pressed={!!reading} className={tab} onClick={() => setMode('read')}>{labels[side]}</button>}
            {canRead && large && !requested && <button type="button" className={tab} onClick={() => {
                setRequested(true);
                setMode('read');
            }}>{labels.read}</button>}
            {requested && !view && <span role="status" className="text-xs text-muted-foreground">{labels.unavailable}</span>}
            {view || tree || (canRead && large && !requested) ? (
                <button type="button" aria-pressed={!reading && !showTree} title={t('storedText')} className={tab} onClick={() => setMode('raw')}>{labels.raw}</button>
            ) : <span className="text-xs text-muted-foreground">{labels.raw}</span>}
            {tree && <button type="button" aria-pressed={!!showTree} className={tab} onClick={() => setMode('json')}>JSON</button>}
            <span role="group" aria-label={labels.copy} title={labels.copy}>
                <CopyIconButton text={content} className="grid size-11 place-items-center rounded-lg text-muted-foreground hover:bg-muted md:size-8" copyIconClassName="size-4" checkIconClassName="size-4" />
            </span>
        </div>
        {view && reading ? <ConversationView view={view} imageText={imageText} /> : tree && showTree ? (
            <div className="min-w-0 max-w-full overflow-x-auto py-3 [&_*]:max-w-full">
                <JsonView value={tree} style={{ ...(resolvedTheme === 'dark' ? githubDarkTheme : githubLightTheme),
                    fontSize: '12px', backgroundColor: 'transparent' }}
                    displayDataTypes={false} displayObjectSize={false} collapsed={2}>
                    {imagePlaceholders ? <JsonView.String render={imageString} /> : null}
                </JsonView>
            </div>
        ) : <StoredText {...props} onInspect={() => setMode('raw')} />}
    </>;
}

export const DeferredJsonContent = memo(function DeferredJsonContent(props: BodyProps) {
    const { isOpen } = useMorphingDialog();
    const [ready, setReady] = useState(false);
    useEffect(() => {
        if (!isOpen) return;
        const frame = requestAnimationFrame(() => setReady(true));
        return () => cancelAnimationFrame(frame);
    }, [isOpen]);
    if (!isOpen) return null;
    if (!props.content) return <>
        <h3 className="py-3 text-sm font-medium">{props.heading}</h3>
        <pre className="whitespace-pre-wrap py-2 text-xs text-muted-foreground">{props.fallbackText}</pre>
    </>;
    if (!ready) return <Loader2 aria-label={props.heading} className="my-4 size-4 animate-spin text-muted-foreground" />;
    return <BodyReader {...props} content={props.content} />;
});
