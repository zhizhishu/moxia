'use client';

import { useEffect, useMemo, useState } from 'react';
import { Loader2 } from 'lucide-react';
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
// Bound DOM layout work, not parsing: preview at most 128 KB until explicitly expanded.
// 实测 1.4MB 日志：换行排版 4768ms、不换行 1422ms，128KB 预览只要约 31ms。
// 慢的是塞满 DOM；默认限量，想看全再付代价，不能只换 JSON 解析/树形组件。
const DETAIL_PREVIEW_CHARS = 128 * 1024;

export function DeferredJsonContent({ content, fallbackText, imagePlaceholders = false, imageText: ImageText, imageString }: {
    content: string | undefined;
    fallbackText: string;
    imagePlaceholders?: boolean;
    imageText: typeof LogImagePlaceholderText;
    imageString: typeof renderLogImageJsonString;
}) {
    const { resolvedTheme } = useTheme();
    const { isOpen } = useMorphingDialog();
    const [shouldRender, setShouldRender] = useState(false);
    const [expandAll, setExpandAll] = useState(false);
    const [showingTail, setShowingTail] = useState(false);
    const totalChars = content?.length ?? 0;
    const isTruncated = !expandAll && totalChars > DETAIL_PREVIEW_CHARS;
    const shownContent = isTruncated && content
        ? (showingTail ? content.slice(-DETAIL_PREVIEW_CHARS) : content.slice(0, DETAIL_PREVIEW_CHARS))
        : content;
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
        <AnimatePresence>
            {!shouldRender ? (
                <motion.div key="loading" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}
                    transition={{ duration: 0.15 }} className="p-4 flex items-center justify-center h-full">
                    <Loader2 className="h-5 w-5 text-muted-foreground animate-spin" />
                </motion.div>
            ) : showTree ? (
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
                    {isTruncated || showingTail ? (
                        <div className="sticky top-0 z-10 flex flex-wrap items-center gap-2 border-b border-border bg-muted/60 px-3 py-2 text-[11px] text-muted-foreground backdrop-blur md:px-4">
                            <span>
                                {showingTail ? '显示最后' : '先显示前'} {(DETAIL_PREVIEW_CHARS / 1024).toLocaleString()} KB
                                （共 {totalChars.toLocaleString()} 字符）
                            </span>
                            {isTruncated ? (
                                <>
                                    <button type="button" onClick={() => { setShowingTail(true); setExpandAll(false); }}
                                        className="rounded border border-border px-2 py-1 text-foreground hover:bg-muted">
                                        看最后 {(DETAIL_PREVIEW_CHARS / 1024).toLocaleString()} KB
                                    </button>
                                    <button type="button" onClick={() => { setShowingTail(false); setExpandAll(true); }}
                                        className="rounded border border-border px-2 py-1 text-foreground hover:bg-muted">
                                        加载全部（较慢）
                                    </button>
                                </>
                            ) : (
                                <button type="button" onClick={() => { setShowingTail(false); setExpandAll(false); }}
                                    className="rounded border border-border px-2 py-1 text-foreground hover:bg-muted">
                                    回到开头
                                </button>
                            )}
                        </div>
                    ) : null}
                    <pre className={cn(
                        'max-w-full min-w-0 p-3 font-mono text-xs leading-relaxed text-muted-foreground md:p-4',
                        isTruncated || totalChars <= DETAIL_PREVIEW_CHARS ? 'whitespace-pre-wrap break-words [overflow-wrap:anywhere]' : 'whitespace-pre'
                    )}>
                        {showImagePlaceholders
                            ? <ImageText text={shownContent ?? ''} /> : shownContent}
                    </pre>
                </motion.div>
            )}
        </AnimatePresence>
    );
}
