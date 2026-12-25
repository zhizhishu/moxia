'use client';

import { useTranslations } from 'next-intl';
import type { RelayLogAttachment, RelayLogAttachmentView } from '@/api/endpoints/log';
import { LogImageChip } from './LogImageChip';
import { attachmentReasonKey, attachmentToSavedPlaceholder, formatLogAttachmentSize } from './log-image';

function AttachmentMeta({ row }: { row: RelayLogAttachment }) {
    const mime = row.mime && row.mime.length > 0 ? row.mime : 'image/unknown';
    return <span className="font-mono text-[10px] text-muted-foreground">{mime} · {formatLogAttachmentSize(row.size)}</span>;
}

/**
 * Log detail attachments sidecar: saved rows render the same authenticated chip as
 * inline placeholders; pending/omitted/unavailable stay honest about their state.
 */
export function LogAttachmentPanel({ attachments }: { attachments?: RelayLogAttachmentView }) {
    const t = useTranslations('log.card.logImage');
    if (!attachments) return null;
    const saved = attachments.saved ?? [];
    const pending = attachments.pending ?? [];
    const omitted = attachments.omitted ?? [];
    const unavailable = attachments.unavailable ?? [];
    const total = saved.length + pending.length + omitted.length + unavailable.length;
    if (total === 0) return null;
    return (
        <section data-slot="log-attachments" aria-label="Attachments" className="flex flex-col gap-2 rounded-xl border border-hairline bg-muted/30 p-3">
            <div className="flex flex-wrap items-center gap-2">
                {saved.map((row) => {
                    const placeholder = attachmentToSavedPlaceholder(row);
                    return placeholder
                        ? <LogImageChip key={`saved-${row.id}`} placeholder={placeholder} />
                        : <span key={`saved-${row.id}`} className="inline-flex items-center gap-2 rounded-md border border-dashed border-border px-2 py-1 text-[11px] text-muted-foreground"><AttachmentMeta row={row} /></span>;
                })}
                {pending.map((row) => (
                    <span key={`pending-${row.id}`} data-attachment-state="pending" className="inline-flex items-center gap-2 rounded-md border border-border bg-card px-2 py-1 text-[11px] text-muted-foreground">
                        <span>{t('thumbAlt')}</span><AttachmentMeta row={row} />
                    </span>
                ))}
                {[...omitted, ...unavailable].map((row) => (
                    <span key={`${row.state}-${row.id}`} data-attachment-state={row.state} className="inline-flex items-center gap-2 rounded-md border border-dashed border-border bg-muted/60 px-2 py-1 text-[11px] text-muted-foreground">
                        <span>{t(attachmentReasonKey(row.reason))}</span><AttachmentMeta row={row} />
                    </span>
                ))}
            </div>
        </section>
    );
}
