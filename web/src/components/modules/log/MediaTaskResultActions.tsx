'use client';

import { useEffect, useState } from 'react';
import { AlertCircle, Download, Loader2, Play, RefreshCw } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { MediaTaskItem } from '@/api/endpoints/media-task';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';

// 只有站内原图走管理员鉴权。列表渲染和外链预览都不请求日志图片。
const IMAGE_EXT_BY_MIME: Record<string, string> = {
    'image/jpeg': 'jpg',
    'image/webp': 'webp',
    'image/gif': 'gif',
    'image/png': 'png',
};

async function readImage(hash: string, signal?: AbortSignal) {
    const { fetchLogImage } = await import('@/api/endpoints/log');
    return fetchLogImage(hash, signal);
}

function ResultPreviewDialog({ task, hash }: { task: MediaTaskItem; hash?: string }) {
    const t = useTranslations('log.mediaTasks');
    const [src, setSrc] = useState(hash ? '' : task.result_url);
    const [failed, setFailed] = useState(false);
    const [revision, setRevision] = useState(0);

    useEffect(() => {
        if (!hash) return;
        const controller = new AbortController();
        let url: string | undefined;
        readImage(hash, controller.signal).then((blob) => {
            if (controller.signal.aborted) return;
            url = URL.createObjectURL(blob);
            setSrc(url);
        }).catch(() => {
            if (!controller.signal.aborted) setFailed(true);
        });
        return () => {
            controller.abort();
            if (url) URL.revokeObjectURL(url);
        };
    }, [hash, revision]);

    function retry() {
        if (hash) setSrc('');
        setFailed(false);
        setRevision((value) => value + 1);
    }

    return (
        <DialogContent className="sm:max-w-3xl">
            <DialogHeader>
                <DialogTitle className="truncate font-mono text-sm">{task.task_id}</DialogTitle>
            </DialogHeader>
            {failed ? (
                <div className="flex flex-col items-start gap-2 rounded-lg border border-destructive/40 bg-destructive/5 p-3 text-sm">
                    <span className="flex items-center gap-2 text-destructive">
                        <AlertCircle className="size-4" /> {t('resultLoadFailed')}
                    </span>
                    <span className="text-xs text-muted-foreground">{t('resultLoadFailedHint')}</span>
                    <Button variant="outline" size="sm" onClick={retry}>
                        <RefreshCw className="size-3.5" />
                        {t('retry')}
                    </Button>
                </div>
            ) : !src ? (
                <Loader2 className="mx-auto size-5 animate-spin text-muted-foreground" />
            ) : task.kind === 'image' ? (
                // eslint-disable-next-line @next/next/no-img-element
                <img
                    src={src}
                    alt={task.task_id}
                    className="max-h-[60vh] w-full rounded-md bg-muted object-contain"
                    onError={() => setFailed(true)}
                />
            ) : (
                <video
                    src={src}
                    controls
                    preload="metadata"
                    className="max-h-[60vh] w-full rounded-md bg-muted"
                    onError={() => setFailed(true)}
                />
            )}
        </DialogContent>
    );
}

export function MediaTaskResultActions({ task }: { task: MediaTaskItem }) {
    const t = useTranslations('log.mediaTasks');
    const [open, setOpen] = useState(false);
    const [downloading, setDownloading] = useState(false);
    const [downloadFailed, setDownloadFailed] = useState(false);
    const hash = /^\/api\/v1\/log\/image\/([0-9a-f]{64})$/i.exec(task.result_url)?.[1];
    if (!hash && !/^https?:\/\//i.test(task.result_url)) return null;

    async function downloadImage(id: string) {
        setDownloading(true);
        setDownloadFailed(false);
        let url: string | undefined;
        try {
            const blob = await readImage(id);
            url = URL.createObjectURL(blob);
            const ext = IMAGE_EXT_BY_MIME[blob.type.split(';', 1)[0].trim().toLowerCase()] ?? 'png';
            const link = document.createElement('a');
            link.href = url;
            link.download = `moxia-image-${id.slice(0, 12)}.${ext}`;
            link.click();
        } catch {
            setDownloadFailed(true);
        } finally {
            if (url) URL.revokeObjectURL(url);
            setDownloading(false);
        }
    }

    const buttonClass = 'h-7 rounded-md px-2 text-xs';
    return (
        <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" className={buttonClass} onClick={() => setOpen(true)}>
                <Play className="size-3.5" />
                {t('preview')}
            </Button>
            {hash ? (
                <Button variant="outline" size="sm" className={buttonClass} disabled={downloading} onClick={() => downloadImage(hash)}>
                    {downloading ? <Loader2 className="size-3.5 animate-spin" /> : <Download className="size-3.5" />}
                    {t('download')}
                </Button>
            ) : (
                <Button variant="outline" size="sm" className={buttonClass} asChild>
                    <a href={task.result_url} download target="_blank" rel="noopener noreferrer">
                        <Download className="size-3.5" />
                        {t('download')}
                    </a>
                </Button>
            )}
            {downloadFailed && <span role="alert" className="text-xs text-destructive">{t('resultLoadFailed')}</span>}
            <Dialog open={open} onOpenChange={setOpen}>
                {open && <ResultPreviewDialog task={task} hash={hash} />}
            </Dialog>
        </div>
    );
}
