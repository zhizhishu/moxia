import { ChannelType, KeySelectStrategy, type Channel } from '@/api/endpoints/channel';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Input } from '@/components/ui/input';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { Plus, X } from 'lucide-react';
import { cn } from '@/lib/utils';
import { isCustomOpenAIChat, isOpenAIDecisionsChannel, isOpenAIModerationChannel, isSystemOneChannel, modelListSyncDisabled, normalizeBaseUrlForChannelType } from './helpers';
import type { FormContext, ChannelFormProps } from './types';

export function renderBasicSections({ formData, onFormDataChange, t, idPrefix }: FormContext, testing: boolean) {
    const nameField = (
        <>
            <div className="space-y-2">
                <label htmlFor={`${idPrefix}-name`} className="text-sm font-medium text-card-foreground">{t('name')}</label>
                <Input
                    className='rounded-xl'
                    id={`${idPrefix}-name`}
                    type="text"
                    value={formData.name}
                    onChange={(event) => onFormDataChange({ ...formData, name: event.target.value })}
                    required
                />
            </div>
        </>
    );
    const typeField = (
        <>
            <div className="space-y-2">
                <label htmlFor={`${idPrefix}-type`} className="text-sm font-medium text-card-foreground">{t('type')}</label>
                <Select
                    value={String(formData.type)}
                    disabled={testing}
                    onValueChange={(value) => {
                        const type = Number(value) as ChannelType;
                        onFormDataChange({ ...formData, type, auto_sync: modelListSyncDisabled(type) ? false : formData.auto_sync });
                    }}
                >
                    <SelectTrigger id={`${idPrefix}-type`} className="rounded-xl w-full border border-border px-4 py-2 text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent className='rounded-xl'>
                        <SelectItem className='rounded-xl' value={String(ChannelType.OpenAIChat)}>{t('typeOpenAIChat')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.OpenAIResponse)}>{t('typeOpenAIResponse')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.Anthropic)}>{t('typeAnthropic')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.Gemini)}>{t('typeGemini')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.OpenAIEmbedding)}>{t('typeOpenAIEmbedding')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.CustomOpenAIChat)}>{t('typeCustomOpenAIChat')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.SystemOne)}>{t('typeSystemOne')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.OpenAIDecisions)}>{t('typeOpenAIDecisions')}</SelectItem>
                        <SelectItem className='rounded-xl' value={String(ChannelType.OpenAIModeration)}>{t('typeOpenAIModeration')}</SelectItem>
                    </SelectContent>
                </Select>
            </div>
        </>
    );
    const priorityField = (
        <>
            <div className="space-y-2">
                <label htmlFor={`${idPrefix}-priority`} className="text-sm font-medium text-card-foreground">{t('priority')}</label>
                <Input
                    className='rounded-xl'
                    id={`${idPrefix}-priority`}
                    type="number"
                    inputMode="numeric"
                    step={1}
                    value={String(formData.priority ?? 0)}
                    onChange={(event) => {
                        const n = Number.parseInt(event.target.value, 10);
                        onFormDataChange({ ...formData, priority: Number.isFinite(n) ? n : 0 });
                    }}
                />
                <p className="text-xs text-muted-foreground">{t('priorityHint')}</p>
            </div>
        </>
    );
    const keyStrategyField = (
        <>
            <div className="space-y-2">
                <label htmlFor={`${idPrefix}-key-select-strategy`} className="text-sm font-medium text-card-foreground">{t('keySelectStrategy')}</label>
                <Select
                    value={String(formData.key_select_strategy ?? 0)}
                    onValueChange={(value) => onFormDataChange({ ...formData, key_select_strategy: Number(value) as KeySelectStrategy })}
                >
                    <SelectTrigger id={`${idPrefix}-key-select-strategy`} className="rounded-xl w-full border border-border px-4 py-2 text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent className='rounded-xl'>
                        <SelectItem className='rounded-xl' value="0">{t('keySelectStrategyCostBalanced')}</SelectItem>
                        <SelectItem className='rounded-xl' value="1">{t('keySelectStrategySticky')}</SelectItem>
                    </SelectContent>
                </Select>
            </div>
        </>
    );
    const handleAddBaseUrl = () => onFormDataChange({
        ...formData, base_urls: [...(formData.base_urls ?? []), { url: '', delay: 0 }],
    });
    const handleUpdateBaseUrl = (idx: number, patch: Partial<Channel['base_urls'][number]>) => {
        const next = (formData.base_urls ?? []).map((u, i) => (i === idx ? { ...u, ...patch } : u));
        onFormDataChange({ ...formData, base_urls: next });
    };
    const handleRemoveBaseUrl = (idx: number) => {
        const curr = formData.base_urls ?? [];
        if (curr.length <= 1) return;
        onFormDataChange({ ...formData, base_urls: curr.filter((_, i) => i !== idx) });
    };
    // 自动同步被类型关掉时，说明必须点名当前类型：8/9 有自己的审计端点，不能借用 6/7 的文案。
    const syncDisabledHint = () => {
        if (isOpenAIDecisionsChannel(formData.type)) return t('typeOpenAIDecisionsHint');
        if (isOpenAIModerationChannel(formData.type)) return t('typeOpenAIModerationHint');
        return t(isSystemOneChannel(formData.type) ? 'typeSystemOneHint' : 'typeCustomOpenAIChatHint');
    };
    const baseUrlsBlock = (
        <>
            <div className={cn("space-y-2")}>
                <div className="flex items-center justify-between">
                    <label className="text-sm font-medium text-card-foreground">
                        {t('baseUrls')} {formData.base_urls.length > 0 ? `(${formData.base_urls.length})` : ''}
                    </label>
                    <Button type="button" variant="ghost" size="sm" data-compact="true" onClick={handleAddBaseUrl} className="h-6 px-2 text-xs text-muted-foreground/70 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0">
                        <Plus className="h-3 w-3 mr-1" />
                        {t('add')}
                    </Button>
                </div>
                <div className="space-y-2">
                    {(formData.base_urls ?? []).map((u, idx) => (
                        <div key={`baseurl-${idx}`} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2">
                            <Input
                                id={`${idPrefix}-base-${idx}`}
                                type="url"
                                value={u.url}
                                onChange={(e) => handleUpdateBaseUrl(idx, { url: e.target.value })}
                                onBlur={(e) => {
                                    const normalized = normalizeBaseUrlForChannelType(formData.type, e.target.value);
                                    if (normalized !== e.target.value) handleUpdateBaseUrl(idx, { url: normalized });
                                }}
                                placeholder={t('baseUrlUrl')}
                                required={idx === 0}
                                className="min-w-0 rounded-xl"
                            />
                            <Button
                                type="button" variant="ghost" size="sm" onClick={() => handleRemoveBaseUrl(idx)}
                                disabled={(formData.base_urls ?? []).length <= 1}
                                data-compact="true"
                                className="h-8 w-8 p-0 rounded-xl text-muted-foreground hover:text-destructive disabled:opacity-40 hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                                title="Remove"
                            >
                                <X className="h-4 w-4" />
                            </Button>
                        </div>
                    ))}
                </div>
                {isCustomOpenAIChat(formData.type) && <p className="text-xs leading-relaxed text-muted-foreground">{t('typeCustomOpenAIChatHint')}</p>}
                {isSystemOneChannel(formData.type) && <p className="text-xs leading-relaxed text-muted-foreground">{t('typeSystemOneHint')}</p>}
                {isOpenAIDecisionsChannel(formData.type) && <p className="text-xs leading-relaxed text-muted-foreground">{t('typeOpenAIDecisionsHint')}</p>}
                {isOpenAIModerationChannel(formData.type) && <p className="text-xs leading-relaxed text-muted-foreground">{t('typeOpenAIModerationHint')}</p>}
            </div>
        </>
    );
    const enabledRow = (
        <>
            <div className={cn("flex flex-wrap items-center justify-between gap-4 p-4 rounded-xl bg-muted/20 border border-border/50")}>
                <label className="flex items-center gap-2 cursor-pointer">
                    <Switch checked={formData.enabled} onCheckedChange={(checked) => onFormDataChange({ ...formData, enabled: checked })} />
                    <span className="text-sm font-medium text-card-foreground">{t('enabled')}</span>
                </label>
                <div className="flex min-w-0 flex-wrap items-center gap-3 sm:gap-6">
                    <label className="flex min-w-0 items-center gap-2 cursor-pointer">
                        <Switch
                            checked={modelListSyncDisabled(formData.type) ? false : formData.auto_sync}
                            disabled={modelListSyncDisabled(formData.type)}
                            onCheckedChange={(checked) => onFormDataChange({ ...formData, auto_sync: checked })}
                        />
                        <span className="min-w-0">
                            <span className="block text-sm text-card-foreground">{t('autoSync')}</span>
                            <span className="block max-w-[18rem] text-xs text-muted-foreground">
                                {modelListSyncDisabled(formData.type) ? syncDisabledHint() : t('autoSyncHint')}
                            </span>
                        </span>
                    </label>
                </div>
            </div>
        </>
    );
    return { nameField, typeField, priorityField, keyStrategyField, baseUrlsBlock, enabledRow };
}

export function renderActions({ onCancel, cancelText, isPending, pendingText, submitText }: ChannelFormProps) {
    return (
        <>
            <div className={cn(`flex flex-col gap-3 pt-2 ${onCancel ? 'sm:flex-row' : ''}`)}>
                {onCancel && cancelText && (
                    <Button type="button" variant="secondary" onClick={onCancel} className="w-full sm:flex-1 rounded-2xl h-12">{cancelText}</Button>
                )}
                <Button type="submit" disabled={isPending} className="w-full sm:flex-1 rounded-2xl h-12">
                    {isPending ? pendingText : submitText}
                </Button>
            </div>
        </>
    );
}
