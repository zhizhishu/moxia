import { Download } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle,
} from '@/components/ui/dialog';
import type { CreativeItem } from '@/api/endpoints/model-audit';
import { creativeHasPNG } from './v6';
import { CreativeFrame } from './CreativeCard';
import { useCreativeMeta } from './CreativeItemControls';
export function CreativeDialogs({ zoom, source, setZoom, setSource, downloadPNG }: {
    zoom?: CreativeItem; source?: CreativeItem; setZoom: (i: null) => void; setSource: (i: null) => void;
    downloadPNG: (item: CreativeItem) => void;
}) {
    const t = useTranslations('modelAudit.pelican');
    const creativeMeta = useCreativeMeta();
    return (<>
            <Dialog open={!!zoom} onOpenChange={(open) => { if (!open) setZoom(null); }}>
                <DialogContent data-morphing-dialog-ignore-outside="" className="z-[var(--z-lightbox)] flex h-[90dvh] w-[95vw] max-w-[95vw] flex-col origin-center data-[state=open]:duration-[220ms] data-[state=closed]:duration-150 motion-reduce:duration-[140ms] max-sm:[&_button]:min-h-11 sm:max-w-[95vw] [&_[data-slot=dialog-close]]:size-11">
                    <DialogHeader>
                        <DialogTitle className="min-w-0 truncate pr-12">{zoom ? `${zoom.channel_name} · ${zoom.model}` : ''}</DialogTitle>
                        <DialogDescription>
                            {zoom ? creativeMeta(zoom) : ''}
                        </DialogDescription>
                        {zoom && zoom.status === 'done' && zoom.content !== '' && creativeHasPNG(zoom) && (
                            <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                data-compact="true"
                                className="h-8 w-fit rounded-lg text-xs max-sm:min-h-11 max-sm:min-w-11"
                                onClick={() => void downloadPNG(zoom)}
                            >
                                <Download className="size-3.5" />
                                {t('download')}
                            </Button>
                        )}
                    </DialogHeader>
                    <div className="min-h-0 flex-auto overflow-hidden rounded-2xl bg-muted/30">
                        {zoom && <CreativeFrame item={zoom} />}
                    </div>
                </DialogContent>
            </Dialog>
            <Dialog open={!!source} onOpenChange={(open) => { if (!open) setSource(null); }}>
                <DialogContent className="flex h-[90dvh] w-[95vw] max-w-3xl flex-col max-sm:[&_button]:min-h-11 sm:max-w-3xl">
                    <DialogHeader>
                        <DialogTitle className="min-w-0 truncate pr-12">{source ? `${source.channel_name} · ${source.model}` : ''}</DialogTitle>
                        <DialogDescription>
                            {source?.content ? t('sourceCode', { format: source.format.toUpperCase() }) : t('rawReply')}
                        </DialogDescription>
                    </DialogHeader>
                    <pre data-slot="code-region" className="min-h-0 flex-auto overflow-auto whitespace-pre-wrap break-all rounded-2xl p-4 font-mono text-xs leading-5">
                        {source ? (source.content || source.raw || source.error || t('empty')) : ''}
                    </pre>
                    {source?.content && source.raw && source.raw !== source.content && (
                        <details className="text-xs">
                            <summary className="cursor-pointer text-muted-foreground">{t('fullReply')}</summary>
                            <pre data-slot="code-region" className="mt-2 max-h-60 overflow-auto whitespace-pre-wrap break-all rounded-2xl p-4 font-mono leading-5">{source.raw}</pre>
                        </details>
                    )}
                </DialogContent>
            </Dialog>
    </>);
}
