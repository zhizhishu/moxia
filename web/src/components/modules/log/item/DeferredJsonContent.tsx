'use client';

import { useEffect, useMemo, useState } from 'react';
import { Loader2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { motion, AnimatePresence } from 'motion/react';
import JsonView from '@uiw/react-json-view';
import { githubDarkTheme } from '@uiw/react-json-view/githubDark';
import { githubLightTheme } from '@uiw/react-json-view/githubLight';
import { useTheme } from 'next-themes';
import { useMorphingDialog } from '@/components/ui/morphing-dialog';
import { cn } from '@/lib/utils';
import { containsSavedImagePlaceholder } from '../log-image';
import type { LogImagePlaceholderText, renderLogImageJsonString } from '../LogImagePlaceholder';

const LARGE_JSON_CHAR_LIMIT = 20000;
const LARGE_JSON_COLLAPSE_DEPTH = 2;
// Limit DOM layout work in UTF-16 code units, not bytes.
const DETAIL_PREVIEW_CHARS = 128 * 1024;

export function DeferredJsonContent({ content, fallbackText, imagePlaceholders = false, imageText: ImageText, imageString }: {
    content: string | undefined;
    fallbackText: string;
    imagePlaceholders?: boolean;
    imageText: typeof LogImagePlaceholderText;
    imageString: typeof renderLogImageJsonString;
}) {
    const t = useTranslations('log.card');
    const { resolvedTheme } = useTheme();
    const { isOpen } = useMorphingDialog();
    const [shouldRender, setShouldRender] = useState(false);
    const [rawView, setRawView] = useState(false);
    const [expandAll, setExpandAll] = useState(false);
    const [showingTail, setShowingTail] = useState(false);
    const totalChars = content?.length ?? 0;
    const isTruncated = !expandAll && totalChars > DETAIL_PREVIEW_CHARS;
    let shownContent = content;
    if (isTruncated && content) {
        const cut = showingTail ? totalChars - DETAIL_PREVIEW_CHARS : DETAIL_PREVIEW_CHARS;
        const inset = (content.codePointAt(cut - 1) ?? 0) > 0xffff ? 1 : 0;
        shownContent = showingTail ? content.slice(cut + inset) : content.slice(0, cut - inset);
    }
    const parsed = useMemo(() => {
        if (!shownContent) return { isJson: false, data: null };
        if (!isOpen || !shouldRender) return { isJson: false, data: null };
        try {
            const data = JSON.parse(shownContent);
            return data !== null && typeof data === 'object'
                ? { isJson: true, data }
                : { isJson: false, data: shownContent };
        } catch {
            return { isJson: false, data: shownContent };
        }
    }, [shownContent, isOpen, shouldRender]);
    const isLargeJson = totalChars > LARGE_JSON_CHAR_LIMIT;
    const showTree = parsed.isJson && !isTruncated;
    useEffect(() => {
        setShowingTail(false);
        setExpandAll(false);
        setRawView(false);
    }, [content]);
    useEffect(() => {
        if (!isOpen) {
            const resetTimer = setTimeout(() => setShouldRender(false), 0);
            return () => clearTimeout(resetTimer);
        }
        const raf = requestAnimationFrame(() => setShouldRender(true));
        return () => cancelAnimationFrame(raf);
    }, [isOpen]);
    if (!isOpen) return null;
    if (!content) {
        return <pre className="max-w-full min-w-0 whitespace-pre-wrap break-words [overflow-wrap:anywhere] p-3 text-xs leading-relaxed text-muted-foreground md:p-4">{fallbackText}</pre>;
    }
    // 先探测再交给 ImageText 切分；log-image 的探测/切分都不共享 lastIndex，重复渲染也稳定。
    const showImagePlaceholders = Boolean(imagePlaceholders && shownContent && containsSavedImagePlaceholder(shownContent));
    return (
        <>
            {shouldRender && showTree && (
                <button type="button" aria-pressed={rawView} onClick={() => setRawView(!rawView)}
                    className="rounded px-3 py-2 text-xs font-medium text-foreground hover:bg-muted">
                    {t('storedText')}
                </button>
            )}
        <AnimatePresence>
            {!shouldRender ? (
                <motion.div key="loading" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}
                    transition={{ duration: 0.15 }} className="p-4 flex items-center justify-center h-full">
                    <Loader2 className="h-5 w-5 text-muted-foreground animate-spin" />
                </motion.div>
            ) : showTree && !rawView ? (
                <motion.div key="json" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}
                    transition={{ duration: 0.2 }} className="max-w-full min-w-0 overflow-x-auto p-3 md:p-4 [&_*]:max-w-full">
                    <JsonView value={parsed.data as object}
                        style={{
                            ...(resolvedTheme === 'dark' ? githubDarkTheme : githubLightTheme),
                            fontSize: '12px',
                            fontFamily: 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace',
                            backgroundColor: 'transparent',
                        }}
                        displayDataTypes={false} displayObjectSize={false}
                        collapsed={isLargeJson ? LARGE_JSON_COLLAPSE_DEPTH : false}>
                        {imagePlaceholders ? <JsonView.String render={imageString} /> : null}
                    </JsonView>
                </motion.div>
            ) : (
                <motion.div key="text" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}
                    transition={{ duration: 0.2 }} className="min-w-0">
                    {isTruncated ? (
                        <div className="flex min-w-0 items-center gap-1 border-b border-hairline bg-muted px-2 font-sans text-[11px] text-muted-foreground md:sticky md:top-0 md:z-10 md:-mx-4 md:px-4">
                            <span className="min-w-0 flex-1 tabular-nums">
                                {t(showingTail ? 'previewTail' : 'previewHead')}
                            </span>
                            <button type="button" onClick={() => setShowingTail(!showingTail)}
                                className="h-11 shrink-0 rounded px-2 font-medium text-foreground hover:bg-card md:h-8">
                                {t(showingTail ? 'showHead' : 'showTail')}
                            </button>
                            <button type="button" onClick={() => setExpandAll(true)}
                                className="h-11 shrink-0 rounded px-2 font-medium text-foreground hover:bg-card md:h-8">
                                {t('showAll')}
                            </button>
                        </div>
                    ) : null}
                    <pre className={cn(
                        'max-w-full min-w-0 p-3 font-mono text-xs leading-relaxed text-muted-foreground md:p-4',
                        isTruncated || totalChars <= DETAIL_PREVIEW_CHARS ? 'whitespace-pre-wrap break-words [overflow-wrap:anywhere]' : 'whitespace-pre max-md:overflow-x-auto'
                    )}>
                        {showImagePlaceholders && !rawView
                            ? <ImageText text={shownContent ?? ''} /> : shownContent}
                    </pre>
                </motion.div>
            )}
        </AnimatePresence>
        </>
    );
}
