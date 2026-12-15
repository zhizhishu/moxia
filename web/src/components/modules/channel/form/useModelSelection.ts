import { useEffect, useRef, useState } from 'react';
import { useFetchModel } from '@/api/endpoints/channel';
import { toast } from '@/components/common/Toast';
import { cleanOneMillionModelName, expandOneMillionModelAliases } from '@/lib/model-aliases';
import { normalizeBaseUrlForChannelType, partitionFetchedModelsForChannelType, recommendedModelsForChannelType } from './helpers';
import type { ChipFilter } from '../audit/types';
import type { FormContext } from './types';
import { mappingStamp, packRows, rowsOf, type MappingRow } from './model-mapping';

export function useModelSelection({ formData, onFormDataChange, channelId, t }: FormContext) {
    const legacySelectedModels = `${formData.model || ''},${formData.custom_model || ''}`
        .split(',').map(cleanOneMillionModelName).filter(Boolean);
    const selectedModels = (formData.selected_models?.length ? formData.selected_models : legacySelectedModels)
        .map(cleanOneMillionModelName).filter(Boolean);
    const autoModels = selectedModels;
    const [inputValue, setInputValue] = useState('');
    const [fetchedModels, setFetchedModels] = useState<string[]>(() => expandOneMillionModelAliases(formData.discovered_models ?? []));
    const inputRef = useRef<HTMLInputElement>(null);
    const [modelFilter, setModelFilter] = useState('');
    const [showAllFetched, setShowAllFetched] = useState(false);
    const [auditChipQuery, setAuditChipQuery] = useState('');
    const [auditChipFilter, setAuditChipFilter] = useState<ChipFilter>('all');
    const [auditChipsExpanded, setAuditChipsExpanded] = useState(false);
    // 只在外部替换时重建行。本地改动的签名与表单同步提交，半行及焦点得以保留。
    const stamp = mappingStamp(channelId, formData);
    const [mapping, setMapping] = useState(() => ({ stamp, rows: rowsOf(formData), next: 1 }));
    if (mapping.stamp !== stamp) setMapping({ stamp, rows: rowsOf(formData), next: 1 });
    // Pasted/imported prefill (or any other external writer) can replace the candidate
    // list while the form stays mounted. Merge the expanded names in place: a pending
    // refresh result is never thrown away, and the user's own input/draft state
    // (inputValue, modelFilter) is untouched because nothing remounts.
    useEffect(() => {
        const incoming = expandOneMillionModelAliases(formData.discovered_models ?? []);
        setFetchedModels((prev) => {
            const known = new Set(prev);
            const missing = incoming.filter((model) => !known.has(model));
            return missing.length === 0 ? prev : [...prev, ...missing];
        });
    }, [formData.discovered_models]);
    // 换渠道类型就回到「只看匹配项」的默认视图；展开状态不跨类型继承。
    useEffect(() => {
        setShowAllFetched(false);
    }, [formData.type]);
    const fetchModel = useFetchModel();
    const effectiveKey = formData.keys.find((k) => k.enabled && k.channel_key.trim())?.channel_key.trim() || '';
    const updateModels = (nextModels: string[]) => {
        const selected_models = nextModels.map(cleanOneMillionModelName).filter(Boolean);
        const model = selected_models.join(',');
        const custom_model = '';
        if (formData.model === model && formData.custom_model === custom_model && JSON.stringify(formData.selected_models ?? []) === JSON.stringify(selected_models)) return;
        onFormDataChange({ ...formData, model, custom_model, selected_models });
    };
    const handleRefreshModels = async () => {
        if (!formData.base_urls?.[0]?.url || !effectiveKey) return;
        fetchModel.mutate(
            {
                type: formData.type,
                base_urls: formData.base_urls.map((item) => ({
                    ...item,
                    url: normalizeBaseUrlForChannelType(formData.type, item.url),
                })),
                keys: formData.keys.filter((k) => k.channel_key.trim())
                    .map((k) => ({ enabled: k.enabled, channel_key: k.channel_key.trim() })),
                proxy: formData.proxy,
                channel_proxy: formData.channel_proxy?.trim() || null,
                match_regex: formData.match_regex.trim() || null,
                custom_header: formData.custom_header?.filter((h) => h.header_key.trim()) || [],
                openai_chat_path: formData.openai_chat_path.trim(),
                openai_models_path: formData.openai_models_path.trim(),
            },
            {
                onSuccess: (data) => {
                    if (data && data.length > 0) {
                        const nextFetched = expandOneMillionModelAliases(data.map((m) => m.trim()).filter(Boolean));
                        setFetchedModels(nextFetched);
                        setShowAllFetched(false);
                        // Merge into the latest state so pending requests never erase concurrent edits.
                        onFormDataChange((prev) => ({ ...prev, discovered_models: nextFetched }));
                        toast.success(t('modelRefreshSuccess'));
                    } else {
                        setFetchedModels([]);
                        setShowAllFetched(false);
                        onFormDataChange((prev) => ({ ...prev, discovered_models: [] }));
                        toast.warning(t('modelRefreshEmpty'));
                    }
                },
                onError: (error) => {
                    const errorMessage = error instanceof Error ? error.message : String(error);
                    toast.error(t('modelRefreshFailed'), { description: errorMessage });
                },
            }
        );
    };
    const handleAddModel = (model: string) => {
        const trimmedModel = cleanOneMillionModelName(model);
        if (trimmedModel && !autoModels.includes(trimmedModel)) updateModels([...autoModels, trimmedModel]);
        setInputValue('');
    };
    const selectedModelSet = new Set(autoModels);
    const recommendedModels = recommendedModelsForChannelType(formData.type);
    const { relevant, other, smartFiltered } = partitionFetchedModelsForChannelType(formData.type, fetchedModels);
    const filterText = modelFilter.trim().toLowerCase();
    // 搜索时在全量里找（相关项在前）；不搜索时，智能过滤且未展开 → 只显相关项。
    const visibleFetchedModels = filterText
        ? [...relevant, ...other].filter((m) => m.toLowerCase().includes(filterText))
        : smartFiltered && !showAllFetched ? relevant : [...relevant, ...other];
    const relevantFetchedCount = relevant.length;
    const totalFetchedCount = fetchedModels.length;
    const visibleUnselectedFetchedModels = visibleFetchedModels.filter((m) => !selectedModelSet.has(m));
    const handleSelectFetchedModel = (model: string) => {
        if (selectedModelSet.has(model)) return;
        updateModels([...autoModels, model]);
    };
    const handleSelectAllFetchedModels = () => {
        if (visibleUnselectedFetchedModels.length === 0) return;
        updateModels([...autoModels, ...visibleUnselectedFetchedModels]);
    };
    const handleRemoveAutoModel = (model: string) => updateModels(autoModels.filter(m => m !== model));
    const handleInputKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
        if (e.key === 'Enter') {
            e.preventDefault();
            if (inputValue.trim()) handleAddModel(inputValue);
        }
    };
    const updateMappingRows = (rows: MappingRow[]) => {
        let next = Math.max(mapping.next, mapping.rows.length + 1);
        const completeRows = rows.map((row) => row.id ? row : { ...row, id: next++ });
        const packed = packRows(completeRows);
        setMapping({ stamp: mappingStamp(channelId, packed), rows: completeRows, next });
        onFormDataChange((prev) => ({ ...prev, ...packed }));
    };
    return {
        autoModels, inputValue, setInputValue, inputRef, fetchedModels, setFetchedModels,
        modelFilter, setModelFilter, auditChipQuery, setAuditChipQuery,
        auditChipFilter, setAuditChipFilter, auditChipsExpanded, setAuditChipsExpanded,
        mappingRows: mapping.rows, updateMappingRows, fetchModel, effectiveKey, updateModels,
        handleRefreshModels, handleAddModel, selectedModelSet, visibleFetchedModels,
        visibleUnselectedFetchedModels, handleSelectFetchedModel, handleSelectAllFetchedModels,
        handleRemoveAutoModel, handleInputKeyDown,
        showAllFetched, setShowAllFetched, recommendedModels, smartFiltered, relevantFetchedCount, totalFetchedCount,
    };
}

export type ModelSelection = ReturnType<typeof useModelSelection>;
