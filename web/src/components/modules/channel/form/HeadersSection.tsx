import { useState } from 'react';
import type { Channel } from '@/api/endpoints/channel';
import { Plus, X } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Button } from '@/components/ui/button';
import { toast } from '@/components/common/Toast';
import type { FormContext } from './types';

export function useHeadersSection({ formData, onFormDataChange, t }: FormContext) {
    const [bulkHeaderText, setBulkHeaderText] = useState('');
    const handleAddHeader = () => onFormDataChange({
        ...formData, custom_header: [...(formData.custom_header ?? []), { header_key: '', header_value: '' }],
    });
    const handleUpdateHeader = (idx: number, patch: Partial<Channel['custom_header'][number]>) => {
        const next = (formData.custom_header ?? []).map((h, i) => (i === idx ? { ...h, ...patch } : h));
        onFormDataChange({ ...formData, custom_header: next });
    };
    const handleRemoveHeader = (idx: number) => {
        const curr = formData.custom_header ?? [];
        if (curr.length <= 1) return;
        onFormDataChange({ ...formData, custom_header: curr.filter((_, i) => i !== idx) });
    };
    const parseBulkHeaders = (value: string): Channel['custom_header'] => {
        const trimmed = value.trim();
        if (!trimmed) return [];
        try {
            const parsed = JSON.parse(trimmed) as unknown;
            if (Array.isArray(parsed)) {
                return parsed
                    .filter((item): item is { header_key?: unknown; header_value?: unknown } => typeof item === 'object' && item !== null)
                    .map((item) => ({ header_key: String(item.header_key ?? '').trim(), header_value: String(item.header_value ?? '') }))
                    .filter((item) => item.header_key);
            }
            if (typeof parsed !== 'object' || parsed === null) return [];
            const parsedRecord = parsed as Record<string, unknown>;
            const source = typeof parsedRecord.headers === 'object' && parsedRecord.headers !== null
                ? parsedRecord.headers as Record<string, unknown>
                : parsedRecord;
            return Object.entries(source)
                .map(([key, val]) => ({ header_key: key.trim(), header_value: String(val) }))
                .filter((item) => item.header_key);
        } catch {
            // Fall through to line-based YAML/curl parsing.
        }
        const headers: Channel['custom_header'] = [];
        for (const rawLine of value.split(/\r?\n/)) {
            let line = rawLine.trim();
            if (!line || line.startsWith('#') || line === 'headers:' || line === 'cloak:') continue;
            if (/^mode\s*:/i.test(line)) continue;
            line = line.replace(/^-\s*/, '').replace(/^-H\s+/i, '').trim();
            line = line.replace(/^['"]|['"]$/g, '');
            const idx = line.indexOf(':');
            if (idx <= 0) continue;
            const key = line.slice(0, idx).trim().replace(/^['"]|['"]$/g, '');
            const headerValue = line.slice(idx + 1).trim().replace(/^['"]|['"]$/g, '');
            if (key) headers.push({ header_key: key, header_value: headerValue });
        }
        return headers;
    };
    const handleImportHeaders = () => {
        const imported = parseBulkHeaders(bulkHeaderText);
        if (imported.length === 0) {
            toast.error(t('headerNoneParsed'));
            return;
        }
        const next = new Map<string, Channel['custom_header'][number]>();
        for (const header of formData.custom_header ?? []) {
            const key = header.header_key.trim();
            if (!key) continue;
            next.set(key.toLowerCase(), { ...header, header_key: key });
        }
        for (const header of imported) next.set(header.header_key.toLowerCase(), header);
        onFormDataChange({ ...formData, custom_header: Array.from(next.values()) });
        setBulkHeaderText('');
        toast.success(t('headerImported', { count: imported.length }));
    };
    return (
        <>
            <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <label className="text-sm font-medium text-card-foreground">
                        {t('customHeader')} {formData.custom_header.length > 0 ? `(${formData.custom_header.length})` : ''}
                    </label>
                    <div className="flex flex-wrap items-center gap-1.5">
                        <Button
                            type="button" variant="ghost" size="sm" onClick={handleAddHeader}
                            data-compact="true"
                            className="h-7 px-2 text-xs text-muted-foreground/70 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                        >
                            <Plus className="h-3 w-3 mr-1" />
                            {t('customHeaderAdd')}
                        </Button>
                    </div>
                </div>
                <div className="grid gap-2 rounded-xl border border-border/70 bg-muted/20 p-2">
                    <textarea
                        value={bulkHeaderText}
                        onChange={(event) => setBulkHeaderText(event.target.value)}
                        placeholder={'headers:\n  User-Agent: ${UA}\n  X-Codex-Beta-Features: terminal_resize_reflow\n-H "Originator: codex_cli_rs"'}
                        className="min-h-24 rounded-lg border border-input bg-background px-3 py-2 font-mono text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    />
                    <div className="flex justify-end">
                        <Button
                            type="button" variant="outline" size="sm" onClick={handleImportHeaders}
                            data-compact="true"
                            disabled={bulkHeaderText.trim().length === 0} className="h-8 rounded-xl px-3 text-xs max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {t('customHeaderBulkImport')}
                        </Button>
                    </div>
                </div>
                <div className="space-y-2">
                    {(formData.custom_header ?? []).map((h, idx) => (
                        <div key={`hdr-${idx}`} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
                            <Input
                                type="text" value={h.header_key}
                                onChange={(e) => handleUpdateHeader(idx, { header_key: e.target.value })}
                                placeholder={t('customHeaderKey')} className="min-w-0 rounded-xl"
                            />
                            <Input
                                type="text" value={h.header_value}
                                onChange={(e) => handleUpdateHeader(idx, { header_value: e.target.value })}
                                placeholder={t('customHeaderValue')} className="col-span-2 min-w-0 rounded-xl sm:col-span-1"
                            />
                            <Button
                                type="button" variant="ghost" size="sm" onClick={() => handleRemoveHeader(idx)}
                                disabled={(formData.custom_header ?? []).length <= 1}
                                data-compact="true"
                                className="col-start-2 row-start-1 h-8 w-8 p-0 rounded-xl text-muted-foreground hover:text-destructive hover:bg-transparent disabled:opacity-40 sm:col-start-auto sm:row-start-auto max-sm:min-h-0 max-sm:min-w-0"
                                title="Remove"
                            >
                                <X className="h-4 w-4" />
                            </Button>
                        </div>
                    ))}
                </div>
            </div>
        </>
    );
}
