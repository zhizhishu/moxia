import { useEffect, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Plus, X } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { toast } from '@/components/common/Toast';
import { KeyDecodeActions } from './KeyDecodeActions';
import { inspectKey } from './key-base64';
import { parseKeyInput } from './key-import';
import { cn } from '@/lib/utils';
import type { ChannelKeyFormItem, FormContext } from './types';

export function useKeysSection({ formData, onFormDataChange, t }: FormContext) {
    const [bulkKeyText, setBulkKeyText] = useState('');
    const [showBulkKey, setShowBulkKey] = useState(false);
    const td = useTranslations('channel.keyDecode');
    const [focused, setFocused] = useState<number | null>(null);
    const [entryError, setEntryError] = useState<{ index: number; rows: ChannelKeyFormItem[]; raw: string }>();
    const [undo, setUndo] = useState<{ before: ChannelKeyFormItem[]; after: ChannelKeyFormItem[]; index: number; text?: string }>();
    useEffect(() => { if (undo && undo.after !== formData.keys) setUndo(undefined); }, [formData.keys, undo]);

    function apply(keys: string[], index: number, replaceSlot: boolean, decoded: boolean, text?: string) {
        const before = formData.keys;
        const existing = new Set(before.filter((_, i) => !replaceSlot || i !== index).map((k) => k.channel_key.trim()));
        const additions = keys.filter((key) => !existing.has(key));
        if (!additions.length) { toast.error(t('bulkAddKeyAllDup')); return; }
        const next = before.slice();
        const item = (channel_key: string): ChannelKeyFormItem => ({ enabled: true, channel_key });
        let actionIndex = index;
        if (replaceSlot) {
            next.splice(index, 1, { ...next[index], channel_key: additions[0] }, ...additions.slice(1).map(item));
        }
        else if (index >= 0 && !before[index].channel_key.trim()) {
            next[index] = item(additions[0]); next.push(...additions.slice(1).map(item));
        } else {
            actionIndex = index + 1; next.splice(actionIndex, 0, ...additions.map(item));
        }
        if (next.length > 1000) { toast.error(td('limit')); return false; }
        setUndo(decoded ? { before, after: next, index: actionIndex, text } : undefined);
        onFormDataChange({ ...formData, keys: next });
        if (additions.length > 1 || text !== undefined) toast.success(t('bulkAddKeyAdded', { count: additions.length }));
        return true;
    }
    const handleKeyPaste = (idx: number, e: React.ClipboardEvent<HTMLInputElement>) => {
        const raw = e.clipboardData.getData('text');
        const input = e.currentTarget;
        if (input.value && (input.selectionStart !== 0 || input.selectionEnd !== input.value.length)) {
            // Never overwrite a partial selection; still keep private credential files out of a live form.
            if (inspectKey(raw).kind === 'blocked') { e.preventDefault(); toast.error(td('invalid')); }
            return;
        }
        const parsed = parseKeyInput(raw);
        if (parsed.issue) { e.preventDefault(); toast.error(td(parsed.issue)); return; }
        if (!parsed.keys.length || (parsed.keys.length === 1 && parsed.keys[0] === raw)) return;
        e.preventDefault();
        apply(parsed.keys, idx, parsed.keys.length === 1, parsed.decoded > 0);
    };
    const handleBulkAddKeys = () => {
        const parsed = parseKeyInput(bulkKeyText);
        if (parsed.issue) { toast.error(td(parsed.issue)); return; }
        if (!parsed.keys.length) return;
        if (apply(parsed.keys, formData.keys.length - 1, false, parsed.decoded > 0, bulkKeyText)) setBulkKeyText('');
    };
    function decodeActions(index: number) {
        const result = focused === index ? inspectKey(formData.keys[index].channel_key) : undefined;
        const active = undo && undo.after === formData.keys && undo.index === index;
        return <KeyDecodeActions onDecode={!active && (result?.kind === 'auto' || result?.kind === 'confirm')
            ? () => apply(result.keys, index, true, true) : undefined}
            onUndo={active ? () => {
                onFormDataChange({ ...formData, keys: undo.before });
                if (undo.text !== undefined) setBulkKeyText(undo.text);
                setUndo(undefined);
            } : undefined} />;
    }
    const handleAddKey = () => onFormDataChange({
        ...formData, keys: [...formData.keys, { enabled: true, channel_key: '' }],
    });
    const handleUpdateKey = (idx: number, patch: Partial<ChannelKeyFormItem>) => {
        const next = formData.keys.map((k, i) => (i === idx ? { ...k, ...patch } : k));
        onFormDataChange({ ...formData, keys: next });
    };
    function editValue(idx: number, raw: string) {
        const result = inspectKey(raw);
        if (result.kind !== 'blocked') { setEntryError(undefined); handleUpdateKey(idx, { channel_key: raw }); return; }
        // Keep an incomplete explicit marker editable without exposing it to a probe or save.
        if (result.issue === 'invalid' && /^(?:b64|base64):/i.test(raw.trim())) {
            const rows = formData.keys.map((item, i) => i === idx ? { ...item, channel_key: '' } : item);
            setEntryError({ index: idx, rows, raw }); onFormDataChange({ ...formData, keys: rows });
        } else toast.error(td(result.issue));
    }
    const handleRemoveKey = (idx: number) => {
        const curr = formData.keys ?? [];
        if (curr.length <= 1) return;
        const next = curr.filter((_, i) => i !== idx);
        onFormDataChange({ ...formData, keys: next });
    };
    return (
        <>
            <div className={cn("space-y-2")}>
                <div className="flex items-center justify-between">
                    <label className="text-sm font-medium text-card-foreground">
                        {t('apiKey')} {formData.keys.length > 0 ? `(${formData.keys.length})` : ''}
                    </label>
                    <div className="flex items-center gap-1">
                        <Button
                            type="button" variant="ghost" size="sm"
                            data-compact="true"
                            onClick={() => setShowBulkKey((v) => !v)}
                            className="h-6 px-2 text-xs text-muted-foreground/70 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {t('bulkAddKey')}
                        </Button>
                        <Button
                            type="button" variant="ghost" size="sm" onClick={handleAddKey}
                            data-compact="true"
                            className="h-6 px-2 text-xs text-muted-foreground/70 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                        >
                            <Plus className="h-3 w-3 mr-1" />
                            {t('add')}
                        </Button>
                    </div>
                </div>
                {showBulkKey && (
                    <div className="space-y-2 rounded-2xl bg-background p-2">
                        <textarea
                            value={bulkKeyText} onChange={(e) => { setUndo(undefined); setBulkKeyText(e.target.value); }}
                            placeholder={t('bulkAddKeyPlaceholder')} spellCheck={false}
                            className="min-h-20 w-full rounded-xl border border-border bg-background px-3 py-2 font-mono text-xs leading-relaxed text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        />
                        <div className="flex justify-end">
                            <Button
                                type="button" variant="secondary" size="sm" onClick={handleBulkAddKeys}
                                data-compact="true"
                                disabled={!bulkKeyText.trim()} className="h-7 rounded-xl px-3 text-xs max-sm:min-h-0 max-sm:min-w-0"
                            >
                                {t('bulkAddKeySubmit')}
                            </Button>
                        </div>
                    </div>
                )}
                <div className="space-y-2">
                    {/* 窄屏（<sm）改竖排：Key 独占一行，第二行 remark 伸缩 + 开关 + 删除；sm+ 回到四轨网格。 */}
                    {(formData.keys ?? []).map((k, idx) => (
                        <div key={k.id ?? `new-${idx}`} className="flex min-w-0 flex-col gap-2 sm:grid sm:grid-cols-[minmax(0,1fr)_minmax(8rem,1fr)_auto_auto] sm:items-center">
                            <div className="min-w-0" onFocus={() => setFocused(idx)}>
                                <Input
                                    type="text" value={entryError?.rows === formData.keys && entryError.index === idx ? entryError.raw : k.channel_key}
                                    ref={(input) => { input?.setCustomValidity(entryError?.rows === formData.keys && entryError.index === idx ? td('invalid') : ''); }}
                                    onChange={(e) => editValue(idx, e.target.value)}
                                    onPaste={(e) => handleKeyPaste(idx, e)} placeholder={t('apiKey')}
                                    required={idx === 0} className="w-full min-w-0 rounded-xl"
                                />
                                {decodeActions(idx)}
                            </div>
                            {/* sm:contents 把 remark / 开关 / 删除提升为四轨网格的直接子项，remark 落在第 2 轨（minmax(8rem,1fr)），不再被挤成一窄条。 */}
                            <div className="flex min-w-0 items-center gap-2 sm:contents">
                                <Input
                                    type="text" value={k.remark ?? ''}
                                    onChange={(e) => handleUpdateKey(idx, { remark: e.target.value })}
                                    placeholder={t('remark')} className="min-w-0 flex-1 rounded-xl sm:w-full"
                                />
                                <Switch
                                    checked={k.enabled} onCheckedChange={(checked) => handleUpdateKey(idx, { enabled: checked })}
                                    aria-label={t('enabled')}
                                />
                                <Button
                                    type="button" variant="ghost" size="sm" onClick={() => handleRemoveKey(idx)}
                                    data-compact="true"
                                    disabled={(formData.keys ?? []).length <= 1}
                                    className="h-8 w-8 shrink-0 p-0 rounded-xl text-muted-foreground hover:text-destructive hover:bg-transparent disabled:opacity-40 max-sm:min-h-0 max-sm:min-w-0"
                                    title="Remove"
                                >
                                    <X className="h-4 w-4" />
                                </Button>
                            </div>
                        </div>
                    ))}
                </div>
            </div>
        </>
    );
}
