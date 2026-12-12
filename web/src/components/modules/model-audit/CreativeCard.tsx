'use client';

import { useEffect, useState, type CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { Code2, Download, ImageIcon, Loader2, Maximize2, Star, Trash2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { IntentActions, INTENT_ROW } from '../../ui/intent-actions';
import { fetchCreativePNG, type CreativeItem } from '@/api/endpoints/model-audit';
import { creativeFailureText, creativeHasPNG, creativeMeta, creativeSrcDoc } from './v6';
export function CreativeFrame({ item, className, onLoad }: { item: CreativeItem; className?: string; onLoad?: () => void }) {
    return (
        <iframe
            title={`${item.channel_name} · ${item.model}`}
            // 只给 allow-scripts：动画能动，但没有同源权限，碰不到本站的登录态和接口。
            sandbox="allow-scripts"
            srcDoc={creativeSrcDoc(item)}
            loading="lazy"
            onLoad={onLoad}
            referrerPolicy="no-referrer"
            className={cn('block h-full w-full border-0 bg-white', className)}
        />
    );
}

export function CreativeCard({
    item,
    onZoom,
    onSource,
    onPin,
    onDelete,
    onDownloadPNG,
    busy,
}: {
    item: CreativeItem;
    onZoom: () => void;
    onSource: () => void;
    onPin: () => void;
    onDelete: () => void;
    onDownloadPNG: () => void;
    busy: boolean;
}) {
    const t = useTranslations('modelAudit.pelican');
    const [confirming, setConfirming] = useState(false);
    const ok = item.status === 'done' && item.content !== '';
    const active = item.status === 'pending' || item.status === 'running';
    const hasPNG = ok && creativeHasPNG(item);
    const [live, setLive] = useState(false);
    const [ready, setReady] = useState(false);
    // undefined：正在取已有 PNG；null：没有可用的静态图，直接看实时画面。
    const [still, setStill] = useState<string | null | undefined>(hasPNG ? undefined : null);
    useEffect(() => {
        if (!hasPNG) return;
        const controller = new AbortController();
        const { signal } = controller;
        let url: string | undefined;
        void fetchCreativePNG(item.id, signal).then(async (blob) => {
            if (signal.aborted) return;
            url = URL.createObjectURL(blob);
            const image = new Image();
            image.src = url;
            await image.decode();
            if (!signal.aborted) setStill(url);
        }).catch(() => {
            if (!signal.aborted) setStill(null);
        });
        return () => {
            controller.abort();
            if (url) URL.revokeObjectURL(url);
        };
    }, [hasPNG, item.id]);
    return (
        // 手机：本卡内的图标按钮统一 44×44 命中区（外观不变），桌面仍是小图标；
        // 规则只挂在本卡容器上，不影响其它路由。
        <article className={cn('flex min-w-0 flex-col overflow-hidden rounded-3xl border border-border bg-card max-sm:[&_button]:min-h-11 max-sm:[&_button]:min-w-11', INTENT_ROW)}>
            <div className="relative flex aspect-[4/3] w-full min-w-0 overflow-hidden bg-muted/30">
                {ok ? (
                    <>
                        {still && (
                            <img src={still} alt={`${item.channel_name} · ${item.model}`}
                                className="absolute inset-0 h-full w-full object-contain motion-safe:animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-in motion-reduce:fade-in-0 motion-reduce:duration-[180ms]" />
                        )}
                        {hasPNG && still === undefined && <ImageIcon aria-hidden="true" className="m-auto size-8 self-center text-muted-foreground/50" />}
                        {(!hasPNG || still === null || live) && (
                            <CreativeFrame item={item} onLoad={() => setReady(true)}
                                className={cn('relative min-w-0 transition-[opacity,filter,scale] duration-[240ms] ease-enter motion-reduce:transition-opacity motion-reduce:duration-[180ms]',
                                    still && !ready && 'opacity-0 motion-safe:scale-[1.03] motion-safe:blur-[8px]')} />
                        )}
                        {/* 透明遮罩接住点击：框里的脚本收不到这次点击，点哪都是放大。 */}
                        <button
                            type="button"
                            onClick={onZoom}
                            aria-label="放大看"
                            className="absolute inset-0 cursor-zoom-in bg-transparent"
                        />
                        {still && (
                            <div className="absolute right-2 top-2">
                                <div role="group" aria-label={t('preview')} data-slot="seg-glide"
                                    style={{ '--seg-i': live ? 1 : 0 } as CSSProperties}
                                    className="grid grid-cols-2 rounded-xl bg-muted p-1 text-xs shadow-sm">
                                    <span aria-hidden="true" data-seg-pill="" />
                                    {[t('still'), t('live')].map((label, index) => (
                                        <button key={label} type="button" aria-pressed={live === (index === 1)}
                                            className="relative min-h-11 rounded-lg px-3 text-muted-foreground aria-pressed:font-semibold aria-pressed:text-foreground md:min-h-8"
                                            onClick={() => {
                                                if (live !== (index === 1)) {
                                                    setReady(false);
                                                    setLive(index === 1);
                                                }
                                            }}>{label}</button>
                                    ))}
                                </div>
                            </div>
                        )}
                    </>
                ) : (
                    <div className="flex h-full w-full flex-col items-center justify-center gap-1 px-4 text-center text-sm text-muted-foreground">
                        {active && <Loader2 className="mb-1 size-5 animate-spin text-primary" />}
                        {/* 排队中那张卡的三种文案全出自 creativeFailureText → creativeQueueText（位置只认后端给的 queue_position），这里不自己编号。 */}
                        <p className="min-w-0 break-words">{creativeFailureText(item)}</p>
                        {!active && item.raw && (
                            <button type="button" onClick={onSource} className="text-xs font-medium text-primary hover:underline">
                                看原文 ›
                            </button>
                        )}
                    </div>
                )}
            </div>
            <div className="flex flex-1 flex-col gap-1 border-t border-border px-4 py-3">
                <p className="min-w-0 text-sm font-semibold [overflow-wrap:anywhere]">
                    {item.channel_name} · {item.model}
                </p>
                <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
                    <span className="tabular-nums">{creativeMeta(item) || (active ? '' : '—')}</span>
                    <span className="ml-auto flex min-w-0 flex-wrap items-center justify-end gap-1">
                        {ok && (
                            <>
                                <button type="button" onClick={onZoom} title="放大看" className="rounded-lg p-1 hover:bg-muted">
                                    <Maximize2 className="size-3.5" />
                                </button>
                                <button type="button" onClick={onSource} title="看源码" className="rounded-lg p-1 hover:bg-muted">
                                    <Code2 className="size-3.5" />
                                </button>
                                {creativeHasPNG(item) && (
                                    <button
                                        type="button"
                                        onClick={onDownloadPNG}
                                        title="下载 PNG"
                                        aria-label="下载 PNG"
                                        className="rounded-lg p-1 hover:bg-muted"
                                    >
                                        <Download className="size-3.5" />
                                    </button>
                                )}
                            </>
                        )}
                        {!active && (
                            <button
                                type="button"
                                onClick={onPin}
                                disabled={busy}
                                className={cn('flex items-center gap-0.5 rounded-lg px-1.5 py-1 font-medium hover:bg-muted', item.pinned ? 'text-primary' : 'text-primary/80')}
                            >
                                <Star className={cn('size-3.5', item.pinned && 'fill-current')} />
                                <span data-slot="state-stack">
                                    <span key={item.pinned ? 'pinned' : 'pin'} data-state-label="">{item.pinned ? '已收藏' : '收藏'}</span>
                                    <span aria-hidden="true" data-ghost="收藏" />
                                    <span aria-hidden="true" data-ghost="已收藏" />
                                </span>
                            </button>
                        )}
                        {item.status !== 'running' && (
                            <IntentActions>
                                <button
                                    type="button"
                                    onClick={() => setConfirming(true)}
                                    disabled={busy}
                                    title="删掉这张"
                                    aria-label="删掉这张"
                                    className="rounded-lg p-1 hover:bg-destructive/10 hover:text-destructive"
                                >
                                    <Trash2 className="size-3.5" />
                                </button>
                            </IntentActions>
                        )}
                    </span>
                </div>
                {confirming && (
                    <div role="alertdialog" className="mt-1 flex flex-wrap items-center gap-2 rounded-xl bg-destructive/10 px-2 py-1.5 text-xs text-destructive">
                        <span className="min-w-0 flex-1 break-words">{item.pinned ? '确定删除这张收藏的图？' : '删除这张图？'}</span>
                        <Button size="sm" variant="destructive" className="h-6 rounded-lg px-2 text-[11px] max-sm:min-h-11" onClick={() => { setConfirming(false); onDelete(); }}>
                            删除
                        </Button>
                        <Button size="sm" variant="ghost" className="h-6 rounded-lg px-2 text-[11px] max-sm:min-h-11" onClick={() => setConfirming(false)}>
                            取消
                        </Button>
                    </div>
                )}
            </div>
        </article>
    );
}
