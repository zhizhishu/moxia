import { useState } from 'react';
import { Plus, X } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import type { ChannelKeyFormItem, FormContext } from './types';

export function useKeysSection({ formData, onFormDataChange, t }: FormContext) {
    const [bulkKeyText, setBulkKeyText] = useState('');
    const [showBulkKey, setShowBulkKey] = useState(false);
    const parseBulkKeys = (value: string): { keys: string[]; invalid: boolean } => {
        const clean = (s: string) => s.replace(/[\u200B-\u200D\uFEFF]/g, '').trim();
        const trimmed = clean(value);
        if (!trimmed) return { keys: [], invalid: false };
        if (trimmed.startsWith('[')) {
            try {
                const arr = JSON.parse(trimmed) as unknown;
                if (Array.isArray(arr)) {
                    const keys = [...new Set(
                        (arr as unknown[]).filter((k): k is string => typeof k === 'string').map(clean).filter(Boolean),
                    )];
                    return { keys, invalid: false };
                }
                return { keys: [], invalid: true };
            } catch {
                return { keys: [], invalid: true };
            }
        }
        return { keys: [...new Set(trimmed.split(/[\r\n,]+/).map(clean).filter(Boolean))], invalid: false };
    };
    const handleKeyPaste = (idx: number, e: React.ClipboardEvent<HTMLInputElement>) => {
        const text = e.clipboardData.getData('text');
        const { keys: parsed, invalid } = parseBulkKeys(text);
        if (invalid) {
            e.preventDefault();
            toast.error(t('bulkAddKeyInvalid'));
            return;
        }
        if (parsed.length <= 1) return;
        e.preventDefault();
        const currentKeys = formData.keys;
        const existingSet = new Set(currentKeys.map((k) => k.channel_key.trim()).filter(Boolean));
        const additions = parsed.filter((k) => !existingSet.has(k));
        if (additions.length === 0) {
            toast.error(t('bulkAddKeyAllDup'));
            return;
        }
        const slotIsEmpty = !currentKeys[idx]?.channel_key.trim();
        const [first, ...rest] = additions;
        let nextKeys: ChannelKeyFormItem[];
        if (slotIsEmpty) {
            nextKeys = [
                ...currentKeys.slice(0, idx),
                { enabled: true, channel_key: first },
                ...currentKeys.slice(idx + 1),
                ...rest.map((k): ChannelKeyFormItem => ({ enabled: true, channel_key: k })),
            ];
        } else {
            nextKeys = [
                ...currentKeys.slice(0, idx + 1),
                ...additions.map((k): ChannelKeyFormItem => ({ enabled: true, channel_key: k })),
                ...currentKeys.slice(idx + 1),
            ];
        }
        onFormDataChange({ ...formData, keys: nextKeys });
        toast.success(t('bulkAddKeyAdded', { count: additions.length }));
    };
    const handleBulkAddKeys = () => {
        const { keys: parsed, invalid } = parseBulkKeys(bulkKeyText);
        if (invalid) {
            toast.error(t('bulkAddKeyInvalid'));
            return;
        }
        if (parsed.length === 0) return;
        const currentKeys = formData.keys ?? [];
        const existingSet = new Set(currentKeys.map((k) => k.channel_key.trim()).filter(Boolean));
        const additions = parsed.filter((k) => !existingSet.has(k));
        if (additions.length === 0) {
            toast.error(t('bulkAddKeyAllDup'));
            setBulkKeyText('');
            return;
        }
        const lastIdx = currentKeys.length - 1;
        const lastIsEmpty = lastIdx >= 0 && !currentKeys[lastIdx].channel_key.trim();
        const [first, ...rest] = additions;
        let nextKeys: ChannelKeyFormItem[];
        if (lastIsEmpty) {
            // A filled empty slot must not inherit its old id, remark, or disabled flag.
            nextKeys = [
                ...currentKeys.slice(0, lastIdx),
                { enabled: true, channel_key: first },
                ...rest.map((k): ChannelKeyFormItem => ({ enabled: true, channel_key: k })),
            ];
        } else {
            nextKeys = [
                ...currentKeys,
                ...additions.map((k): ChannelKeyFormItem => ({ enabled: true, channel_key: k })),
            ];
        }
        onFormDataChange({ ...formData, keys: nextKeys });
        setBulkKeyText('');
        toast.success(t('bulkAddKeyAdded', { count: additions.length }));
    };
    const handleAddKey = () => onFormDataChange({
        ...formData, keys: [...formData.keys, { enabled: true, channel_key: '' }],
    });
    const handleUpdateKey = (idx: number, patch: Partial<ChannelKeyFormItem>) => {
        const next = formData.keys.map((k, i) => (i === idx ? { ...k, ...patch } : k));
        onFormDataChange({ ...formData, keys: next });
    };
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
                    <div className="space-y-2 rounded-xl border border-border bg-background/40 p-2">
                        <textarea
                            value={bulkKeyText} onChange={(e) => setBulkKeyText(e.target.value)}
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
                            <Input
                                type="text" value={k.channel_key}
                                onChange={(e) => handleUpdateKey(idx, { channel_key: e.target.value })}
                                onPaste={(e) => handleKeyPaste(idx, e)} placeholder={t('apiKey')}
                                required={idx === 0} className="w-full min-w-0 rounded-xl"
                            />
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
                <p className="text-xs text-muted-foreground">{t('apiKeyBulkHint')}</p>
            </div>
        </>
    );
}
