import { useEffect, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { toast } from '@/components/common/Toast';
import { inspectKey } from './key-base64';
import { prepareCSVFile } from './csv-key-preprocess';

export function KeyDecodeActions({ onUndo, onDecode, disabled = false }: {
    onUndo?: () => void; onDecode?: () => void; disabled?: boolean;
}) {
    const t = useTranslations('channel.keyDecode');
    if (!onUndo && !onDecode) return null;
    return <div className="flex min-w-0 flex-wrap items-center gap-1 text-xs text-muted-foreground">
        {onUndo && <><span role="status">{t('decoded')}</span> · <Button type="button" variant="ghost" size="sm" disabled={disabled} onClick={onUndo}>{t('undo')}</Button></>}
        {onDecode && <Button type="button" variant="ghost" size="sm" disabled={disabled} onClick={onDecode}>{t('decode')}</Button>}
    </div>;
}

export function PreviewKeyActions({ keys, index, originalKeys, disabled, onPatch }: {
    keys: string[]; index: number; originalKeys?: string[]; disabled: boolean;
    onPatch: (patch: { keys: string[]; originalKeys?: string[]; probeKeyIndex: number }) => void;
}) {
    const result = inspectKey(keys[index] ?? '');
    const onDecode = result.kind === 'confirm' || (!originalKeys && result.kind === 'auto') ? () => {
        const next = [...new Set([...keys.slice(0, index), ...result.keys, ...keys.slice(index + 1)])];
        if (next.length <= 1000) onPatch({ keys: next, originalKeys: keys, probeKeyIndex: next.indexOf(result.keys[0]) });
    } : undefined;
    return <KeyDecodeActions disabled={disabled} onDecode={onDecode} onUndo={originalKeys
        ? () => onPatch({ keys: originalKeys, originalKeys: undefined, probeKeyIndex: 0 }) : undefined} />;
}

// No upload during file inspection. The two explicit actions use the very same CSV endpoint.
export function CSVKeyImportButton({ file, replaceKey, disabled, label, upload }: {
    file: File | null; replaceKey: boolean; disabled: boolean; label: string; upload: (file: File) => Promise<void>;
}) {
    const t = useTranslations('channel.keyDecode');
    const ti = useTranslations('channel.importCSV');
    const latest = useRef({ file, replaceKey });
    latest.current = { file, replaceKey };
    const mounted = useRef(true);
    useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
    const lock = useRef(false);
    const [reading, setReading] = useState(false);
    const [pending, setPending] = useState<{ file: File; replaceKey: boolean; text: string; count: number }>();
    useEffect(() => { setPending(undefined); }, [file, replaceKey]);
    const review = pending?.file === file && pending?.replaceKey === replaceKey ? pending : undefined;
    async function start(convert?: boolean) {
        if (lock.current || disabled) return;
        if (!file) { toast.warning(ti('needFile')); return; }
        lock.current = true; setReading(true);
        try {
            if (review && convert !== undefined) {
                await upload(convert ? new File([review.text], file.name, { type: 'text/csv' }) : file);
                return;
            }
            const prepared = await prepareCSVFile(file);
            if (!mounted.current || latest.current.file !== file || latest.current.replaceKey !== replaceKey) return;
            if ('error' in prepared) { toast.error(t(prepared.error)); return; }
            if (prepared.text !== undefined) { setPending({ file, replaceKey, text: prepared.text, count: prepared.count }); return; }
            await upload(file);
        } finally { lock.current = false; if (mounted.current) setReading(false); }
    }
    const locked = disabled || reading;
    return review ? <div className="flex flex-wrap items-center gap-2 text-xs">
        <span role="status">{t('csvCount', { count: review.count })}</span>
        <Button type="button" size="sm" disabled={locked} onClick={() => void start(true)}>{t('csvConvert')}</Button>
        <Button type="button" variant="outline" size="sm" disabled={locked} onClick={() => void start(false)}>{t('csvOriginal')}</Button>
    </div> : <Button type="button" disabled={locked} onClick={() => void start()}>{label}</Button>;
}
