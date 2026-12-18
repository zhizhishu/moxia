import { useEffect, useRef } from 'react';
import { useTranslations } from 'next-intl';
import { toast } from '@/components/common/Toast';
import { fetchCreativePNG, uploadCreativePNG, type CreativeItem } from '@/api/endpoints/model-audit';
import { rasterizeCreative } from './creative-png';
import { creativePNGCandidate, creativePNGFileName } from './v6';
import { artifactKey, generationOf } from './creative-control-model';
export function useCreativeArtifacts(items: CreativeItem[], activeRoundId: string, refetchItems: () => unknown, captureAllowed: boolean) {
    const t = useTranslations('modelAudit.pelican');
    // 每张图只尝试一次，失败时继续显示实时预览。
    const pngInFlight = useRef<Set<string>>(new Set());
    const pngDone = useRef<Set<string>>(new Set());
    const pngFailed = useRef<Set<string>>(new Set());
    const downloads = useRef(new Set<string>());
    const latest = useRef(new Set<string>());
    const capture = useRef(captureAllowed);
    capture.current = captureAllowed;
    latest.current = new Set(items.filter(i => i.status === 'done').map(artifactKey));
    useEffect(() => {
        latest.current = new Set(items.filter(i => i.status === 'done').map(artifactKey));
        return () => latest.current.clear();
    }, [items]);
    useEffect(() => {
        if (!captureAllowed) return;
        for (const item of items) {
            if (!creativePNGCandidate(item)) continue;
            const key = artifactKey(item);
            if (pngDone.current.has(key) || pngInFlight.current.has(key) || pngFailed.current.has(key)) continue;
            pngInFlight.current.add(key);
            void (async () => {
                try {
                    const blob = await rasterizeCreative(item);
                    if (!blob) {
                        pngFailed.current.add(key);
                        return;
                    }
                    if (!capture.current || !latest.current.has(key)) return;
                    const res = await uploadCreativePNG(item.id, blob, generationOf(item));
                    pngDone.current.add(key);
                    if (res.stored && latest.current.has(key)) {
                        // 存上了就刷新这一轮：png_size 更新后下载按钮出现，也不会再传。
                        void refetchItems();
                    }
                } catch {
                    pngFailed.current.add(key);
                } finally {
                    pngInFlight.current.delete(key);
                }
            })();
        }
    }, [items, activeRoundId, refetchItems, captureAllowed]);

    // 下载自动存的 PNG：带鉴权拉字节再转 object URL（套路同日志另存图），
    // 文件名跟后端 Content-Disposition 一致。
    const downloadPNG = async (item: CreativeItem) => {
        const key = artifactKey(item);
        if (!latest.current.has(key) || downloads.current.has(key)) return;
        downloads.current.add(key);
        try {
            const blob = await fetchCreativePNG(item.id);
            if (!latest.current.has(key)) return;
            const url = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = url;
            a.download = creativePNGFileName(item);
            document.body.appendChild(a);
            a.click();
            a.remove();
            URL.revokeObjectURL(url);
        } catch (error) {
            toast.error(t('pngError'), { description: error instanceof Error ? error.message : String(error) });
        } finally { downloads.current.delete(key); }
    };
    return downloadPNG;
}
