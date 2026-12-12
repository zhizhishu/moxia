'use client';

import type { CreativeItem } from '@/api/endpoints/model-audit';
import { creativePNGRasterSize, creativePNGMessageParse, creativePNGToken, creativeRasterSrcDoc, creativeSVGIntrinsicSize } from './v6';

/** 栅格化超时：框里脚本崩溃/CSP 拦截时不能让用户一直等，放弃这张不阻塞看图。 */
const RASTER_TIMEOUT_MS = 15000;

/** 两种格式都在沙箱里转码。截图失败时保留实时画面。 */
export function rasterizeCreative(item: Pick<CreativeItem, 'format' | 'content'>): Promise<Blob | null> {
    if (typeof document === 'undefined' || !document.body) return Promise.resolve(null);
    const size = creativePNGRasterSize(item.format === 'svg' ? creativeSVGIntrinsicSize(item.content) : null);
    const token = creativePNGToken();
    return new Promise<Blob | null>((resolve) => {
        const iframe = document.createElement('iframe');
        iframe.setAttribute('sandbox', 'allow-scripts');
        iframe.referrerPolicy = 'no-referrer';
        iframe.inert = true;
        // display:none 会让 HTML 拿不到视口尺寸，也会暂停部分动画。
        iframe.style.cssText = `position:fixed;top:0;left:0;width:${size.width}px;height:${size.height}px;opacity:0;pointer-events:none;border:0`;
        iframe.srcdoc = creativeRasterSrcDoc(item.content, token, size.width, size.height, item.format);
        let settled = false;
        const finish = (blob: Blob | null) => {
            if (settled) return;
            settled = true;
            window.clearTimeout(timer);
            window.removeEventListener('message', onMessage);
            iframe.remove();
            resolve(blob);
        };
        const onMessage = (event: MessageEvent) => {
            // 来源校验：srcdoc 沙箱框是 opaque origin（event.origin === "null"），
            // 且事件 source 必须就是我们挂的这个框——两条都满足才看内容。
            if (event.source !== iframe.contentWindow || event.origin !== 'null') return;
            const png = creativePNGMessageParse(event.data, token);
            if (png === undefined) return;
            finish(png ? new Blob([png], { type: 'image/png' }) : null);
        };
        const timer = window.setTimeout(() => finish(null), RASTER_TIMEOUT_MS);
        window.addEventListener('message', onMessage);
        document.body.appendChild(iframe);
    });
}
