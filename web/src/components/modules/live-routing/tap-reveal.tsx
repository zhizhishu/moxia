'use client';

import { useCallback, useEffect, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';

export interface TapRevealProps {
    fullText: string;
    className?: string;
    contentClassName?: string;
    mono?: boolean;
    children: React.ReactNode;
}

/** 弹层正文限在视口内自滚：保留换行与任意断词，复制按钮留在右侧不随长正文滚出。 */
const TAP_TEXT_STYLE: React.CSSProperties = {
    maxHeight: 'min(65dvh, calc(var(--radix-popover-content-available-height, 100dvh) - 2rem))',
    overflowY: 'auto',
    whiteSpace: 'pre-wrap',
};

function cx(...parts: Array<string | false | null | undefined>): string {
    return parts.filter(Boolean).join(' ');
}

/** 成功次数递增重计时：异步写入落在卸载后时不再排定时器，也不留旧反馈。 */
function TapCopy({ text }: { text: string }) {
    const [okCount, setOkCount] = useState(0);
    const [copied, setCopied] = useState(false);

    useEffect(() => {
        if (okCount === 0) return;
        const timer = window.setTimeout(() => setCopied(false), 1500);
        return () => window.clearTimeout(timer);
    }, [okCount]);

    const copy = useCallback(async () => {
        try {
            const clipboard = navigator.clipboard;
            if (!clipboard?.writeText) return;
            await clipboard.writeText(text);
        } catch {
            return;
        }
        setCopied(true);
        setOkCount((n) => n + 1);
    }, [text]);

    return (
        <button type="button" data-compact="true" className="rt-tap-copy" aria-label="Copy" onClick={() => void copy()}>
            {copied ? <Check size={13} /> : <Copy size={13} />}
        </button>
    );
}

/**
 * 舞台上被 ellipsis 截断的文本：整行可点，弹出全量文本并允许复制。
 * fullText 为空时退化成纯 children，不额外产生可聚焦元素。
 */
export function TapReveal({ fullText, className, contentClassName, mono, children }: TapRevealProps) {
    if (!fullText) return <>{children}</>;

    return (
        <Popover>
            <PopoverTrigger asChild>
                <button type="button" data-compact="true" className={cx('rt-tap-trigger', className)} title={fullText}>
                    {children}
                </button>
            </PopoverTrigger>
            <PopoverContent
                align="start"
                sideOffset={6}
                aria-label={fullText}
                className={cx('rt-tap-popover', contentClassName)}
            >
                <p className={cx('rt-tap-text', mono && 'mono')} style={TAP_TEXT_STYLE}>{fullText}</p>
                <TapCopy key={fullText} text={fullText} />
            </PopoverContent>
        </Popover>
    );
}
