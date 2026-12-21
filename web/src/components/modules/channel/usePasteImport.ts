'use client';

import { useEffect, useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { API_BASE_URL, apiCredentialsMode, authHeaders } from '@/api/client';
import { useChannelList } from '@/api/endpoints/channel/hooks/list';
import { useFetchModel } from '@/api/endpoints/channel/hooks/testing';
import type { Channel, FetchModelRequest } from '@/api/endpoints/channel/hooks/types';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { buildCreatePayloadFromDraft, buildKeyUpdatePayload } from './createPayload';
import { parseChannelText, resolveDraftTargets, validateDraft, type PasteDraft, type ParseChannelResult } from './import-parser';

export type PasteRowSubmitStatus = 'idle' | 'queued' | 'submitting' | 'done' | 'failed' | 'unknown';
export type PasteModelFetchStatus = 'idle' | 'loading' | 'loaded' | 'error';
export interface PasteRowRuntime {
    submitStatus: PasteRowSubmitStatus;
    fetchStatus: PasteModelFetchStatus;
    fetchError?: string;
    submitError?: string;
    submitAction?: 'created' | 'updated' | 'skipped';
    createdChannelId?: number;
}
export interface UsePasteImportOptions {
    existingChannels?: Channel[];
    debianProfileId?: number;
}
const idleRow = (): PasteRowRuntime => ({ submitStatus: 'idle', fetchStatus: 'idle' });
const cloneDraft = (draft: PasteDraft): PasteDraft => ({
    ...draft, keys: [...draft.keys], sourceLines: [...draft.sourceLines],
    selectedModels: [...draft.selectedModels], discoveredModels: [...draft.discoveredModels],
    issues: draft.issues.map((issue) => ({ ...issue })),
});
const hasError = (draft: PasteDraft, rows: PasteDraft[], channels: Channel[], fields?: string[]) =>
    validateDraft(draft, rows, channels).some((issue) => issue.level === 'error' && (!fields || fields.includes(issue.field)));
const updateFields = ['keys', 'name', 'targetChannelId'];
function httpStatus(error: unknown): boolean {
    if (!error || typeof error !== 'object') return false;
    const value = error as { code?: unknown; status?: unknown; response?: { status?: unknown } };
    return [value.status, value.response?.status, value.code]
        .some((status) => typeof status === 'number' && status >= 100 && status <= 599);
}
// Existing mutation hooks log returned channels, including keys. Keep the same authenticated
// endpoints without their logging callbacks; also preserve HTTP status if reading the body fails.
async function writeChannel(action: 'create' | 'update', payload: unknown): Promise<number | undefined> {
    const headers = authHeaders();
    headers.set('Content-Type', 'application/json');
    const response = await fetch(`${API_BASE_URL}/api/v1/channel/${action}`, {
        method: 'POST', headers, body: JSON.stringify(payload),
        credentials: typeof apiCredentialsMode === 'function' ? apiCredentialsMode() : 'same-origin',
    });
    if (!response.ok) throw { status: response.status };
    let body: unknown;
    try { body = await response.json(); } catch { throw { status: response.status }; }
    if (!body || typeof body !== 'object') throw { status: response.status };
    const result = body as { code?: unknown; success?: unknown; data?: unknown; id?: unknown };
    if ((typeof result.code === 'number' && result.code >= 400) || result.success === false) throw { status: response.status };
    const data = result.data ?? result;
    return data && typeof data === 'object' && 'id' in data && typeof data.id === 'number' ? data.id : undefined;
}

/** Explicit actions only: no list query, probe or submission runs on mount/text changes. */
export function usePasteImport(options: UsePasteImportOptions = {}) {
    const queryClient = useQueryClient();
    const channelList = useChannelList({ enabled: false });
    const fetchModel = useFetchModel();
    const [rawText, setTextState] = useState('');
    const textRef = useRef('');
    const parsedText = useRef<string | null>(null);
    const [textChangedSinceParse, setTextChangedSinceParse] = useState(false);
    const [hasEditedPreview, setHasEditedPreview] = useState(false);
    const [drafts, setDraftsState] = useState<PasteDraft[]>([]);
    const draftsRef = useRef<PasteDraft[]>([]);
    const [runtimeById, setRuntimeState] = useState<Record<string, PasteRowRuntime>>({});
    const runtimeRef = useRef<Record<string, PasteRowRuntime>>({});
    const [parseResult, setParseResult] = useState<ParseChannelResult | null>(null);
    const [error, setError] = useState<string | null>(null);
    const [replaceKey, setReplaceKey] = useState(false);
    const [isSubmitting, setIsSubmitting] = useState(false);
    const submitting = useRef(false);
    const fetching = useRef(new Map<string, number>());
    const fetchingMissing = useRef(false);
    const epoch = useRef(0);
    const alive = useRef(true);
    const [existingChannels, setExistingChannels] = useState<Channel[]>(options.existingChannels ?? []);
    const channels = useRef<Channel[]>(options.existingChannels ?? []);
    const locked = (id: string) => ['done', 'unknown'].includes(runtimeRef.current[id]?.submitStatus ?? 'idle');
    useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
    useEffect(() => {
        if (!options.existingChannels || submitting.current) return;
        channels.current = options.existingChannels;
        setExistingChannels(options.existingChannels);
        commitDrafts(resolveRows(draftsRef.current, options.existingChannels));
    }, [options.existingChannels]);

    function resolveRows(rows: PasteDraft[], existing: Channel[]) {
        const resolved = resolveDraftTargets(rows, existing);
        return resolved.map((draft) => {
            const old = rows.find((row) => row.id === draft.id) ?? draft;
            const row = locked(draft.id) ? old : draft;
            const issues = [...row.issues.filter((issue) => issue.level === 'warning'), ...validateDraft(row, resolved, existing)];
            return { ...row, issues: [...new Map(issues.map((issue) => [`${issue.field}:${issue.code}:${issue.message}`, issue])).values()] };
        });
    }
    function commitDrafts(next: PasteDraft[]) {
        draftsRef.current = next;
        if (alive.current) setDraftsState(next);
    }
    function setRow(id: string, patch: Partial<PasteRowRuntime>) {
        if (!alive.current || !draftsRef.current.some((draft) => draft.id === id)) return;
        const next = { ...runtimeRef.current, [id]: { ...(runtimeRef.current[id] ?? idleRow()), ...patch } };
        runtimeRef.current = next;
        setRuntimeState(next);
    }
    function setRawText(value: string) {
        if (submitting.current) return;
        textRef.current = value;
        setTextState(value);
        setTextChangedSinceParse(parsedText.current !== null && value !== parsedText.current);
    }
    function parseNow(value = textRef.current): ParseChannelResult | null {
        if (submitting.current) return null;
        setRawText(value);
        const result = parseChannelText(value);
        runtimeRef.current = {};
        const next = resolveRows(result.drafts.map((draft) => ({ ...draft, id: `${++epoch.current}:${draft.id}` })), channels.current);
        commitDrafts(next);
        runtimeRef.current = Object.fromEntries(next.map((draft) => [draft.id, idleRow()]));
        setRuntimeState(runtimeRef.current);
        parsedText.current = value;
        setTextChangedSinceParse(false);
        setHasEditedPreview(false);
        setParseResult({ ...result, drafts: [] });
        setError(null);
        return { ...result, drafts: next };
    }
    function clearUndo(id: string) {
        commitDrafts(draftsRef.current.map((draft) => draft.id === id && draft.originalKeys ? { ...draft, originalKeys: undefined } : draft));
    }
    function clearAll() {
        if (submitting.current) return;
        parseNow('');
        parsedText.current = null;
        setParseResult(null);
    }
    async function readFromClipboard(): Promise<{ ok: boolean; fallbackReason?: 'unavailable' | 'denied' | 'empty' | 'busy' }> {
        if (submitting.current) return { ok: false, fallbackReason: 'busy' };
        if (typeof navigator === 'undefined' || !navigator.clipboard?.readText) return { ok: false, fallbackReason: 'unavailable' };
        try {
            const value = await navigator.clipboard.readText();
            if (!alive.current || submitting.current) return { ok: false, fallbackReason: 'busy' };
            if (!value.trim()) return { ok: false, fallbackReason: 'empty' };
            parseNow(value);
            return { ok: true };
        } catch {
            return { ok: false, fallbackReason: 'denied' };
        }
    }
    function updateDraft(id: string, patch: Partial<Omit<PasteDraft, 'id' | 'revision'>>) {
        if (submitting.current || locked(id)) return;
        const next = draftsRef.current.map((draft) => draft.id === id ? {
            ...draft, ...patch, id, revision: draft.revision + 1,
            ...(patch.name !== undefined && patch.nameSource === undefined ? { nameSource: 'explicit' as const } : {}),
            ...((patch.baseUrl !== undefined || patch.type !== undefined || patch.keys !== undefined || patch.probeKeyIndex !== undefined) && patch.discoveredModels === undefined ? { discoveredModels: [] } : {}),
        } : draft);
        commitDrafts(resolveRows(next, channels.current));
        setHasEditedPreview(true);
        setRow(id, { ...idleRow(), submitError: undefined, fetchError: undefined, submitAction: undefined });
    }
    function removeDraft(id: string) {
        if (submitting.current || locked(id)) return;
        commitDrafts(resolveRows(draftsRef.current.filter((draft) => draft.id !== id), channels.current));
        setHasEditedPreview(true);
    }
    async function loadChannelList(acknowledgeUnknown: boolean): Promise<Channel[]> {
        const result = await channelList.refetch();
        if (result.error || !result.data) throw new Error('无法刷新渠道列表');
        const next = result.data.map((item) => item.raw);
        channels.current = next;
        if (alive.current) setExistingChannels(next);
        if (!submitting.current && alive.current) {
            // Refresh is an explicit checkpoint, not an automatic retry. A subsequent user action
            // may resubmit a checked row; retryFailed still never includes unknown rows.
            if (acknowledgeUnknown) Object.entries(runtimeRef.current).forEach(([id, row]) => {
                if (row.submitStatus === 'unknown') setRow(id, { submitStatus: 'idle', submitError: undefined });
            });
            commitDrafts(resolveRows(draftsRef.current, next));
        }
        return next;
    }
    const refreshChannelList = () => loadChannelList(true);
    async function fetchModelsForRow(id: string): Promise<boolean> {
        const draft = draftsRef.current.find((item) => item.id === id);
        if (!draft || submitting.current || locked(id) || fetching.current.get(id) === draft.revision) return false;
        if (hasError(draft, draftsRef.current, channels.current, ['baseUrl', 'keys', 'type']) || !draft.keys[draft.probeKeyIndex]?.trim()) {
            setRow(id, { fetchStatus: 'error', fetchError: '请检查地址、协议和探测 Key' });
            return false;
        }
        const revision = draft.revision;
        const current = () => alive.current && !submitting.current && !locked(id)
            && draftsRef.current.some((item) => item.id === id && item.revision === revision);
        const request: FetchModelRequest = {
            type: draft.type, base_urls: [{ url: draft.baseUrl, delay: 0 }],
            keys: [{ enabled: true, channel_key: draft.keys[draft.probeKeyIndex].trim() }],
        };
        fetching.current.set(id, revision);
        setRow(id, { fetchStatus: 'loading', fetchError: undefined });
        try {
            const models = await fetchModel.mutateAsync(request);
            if (!current()) return false;
            const discovered = [...new Set(models.map(cleanOneMillionModelName).filter((model) => model && !model.includes(',')))];
            commitDrafts(draftsRef.current.map((item) => item.id === id ? {
                ...item, discoveredModels: [...new Set([...item.discoveredModels, ...discovered])],
            } : item));
            setRow(id, { fetchStatus: 'loaded' });
            return true;
        } catch {
            if (current()) setRow(id, { fetchStatus: 'error', fetchError: '获取模型失败，请检查配置后重试' });
            return false;
        } finally {
            if (fetching.current.get(id) === revision) fetching.current.delete(id);
        }
    }
    async function fetchMissingModels() {
        if (fetchingMissing.current || submitting.current) return;
        fetchingMissing.current = true;
        const queue = draftsRef.current.filter((draft) => draft.targetChannelId === undefined && !draft.selectedModels.length
            && !locked(draft.id) && !hasError(draft, draftsRef.current, channels.current, ['baseUrl', 'keys', 'type']))
            .map((draft) => ({ id: draft.id, revision: draft.revision }));
        let cursor = 0;
        try {
            await Promise.all(Array.from({ length: Math.min(3, queue.length) }, async () => {
                while (cursor < queue.length && alive.current && !submitting.current) {
                    const item = queue[cursor++];
                    if (draftsRef.current.some((draft) => draft.id === item.id && draft.revision === item.revision)) await fetchModelsForRow(item.id);
                }
            }));
        } finally {
            fetchingMissing.current = false;
        }
    }
    function isRowReady(draft: PasteDraft) {
        return !locked(draft.id) && !hasError(draft, draftsRef.current, channels.current, draft.targetChannelId === undefined ? undefined : updateFields)
            && (draft.targetChannelId !== undefined || draft.selectedModels.some((model) => model.trim()));
    }
    async function submit(ids: string[]) {
        if (submitting.current) return;
        const frozen = draftsRef.current.filter((draft) => ids.includes(draft.id) && !locked(draft.id)).map(cloneDraft);
        if (!frozen.length) return;
        const replacing = replaceKey;
        const profile = options.debianProfileId ?? 0;
        submitting.current = true;
        setIsSubmitting(true);
        setError(null);
        let attempted = false;
        frozen.forEach((draft) => setRow(draft.id, { submitStatus: 'queued', submitError: undefined }));
        try {
            const existing = await loadChannelList(false);
            if (!alive.current) return;
            const resolved = resolveRows(draftsRef.current.map((draft) => frozen.find((row) => row.id === draft.id) ?? cloneDraft(draft)), existing);
            const snapshots = resolved.filter((draft) => frozen.some((row) => row.id === draft.id));
            commitDrafts(draftsRef.current.map((draft) => snapshots.find((row) => row.id === draft.id) ?? draft));
            for (const draft of snapshots) {
                if (!alive.current) break;
                const old = frozen.find((row) => row.id === draft.id);
                if ((replacing && old?.targetChannelId !== draft.targetChannelId)
                    || hasError(draft, resolved, existing, draft.targetChannelId === undefined ? undefined : updateFields)
                    || (draft.targetChannelId === undefined && !draft.selectedModels.some((model) => model.trim()))) {
                    setRow(draft.id, { submitStatus: 'failed', submitError: '校验或目标发生变化，请检查预览；新建需要选中模型' });
                    continue;
                }
                setRow(draft.id, { submitStatus: 'submitting' });
                let sent = false;
                try {
                    let createdChannelId: number | undefined;
                    if (draft.targetChannelId !== undefined) {
                        const target = existing.find((channel) => channel.id === draft.targetChannelId);
                        if (!target) throw { code: 409 };
                        const update = buildKeyUpdatePayload(target, draft, replacing);
                        if (replacing && !draft.keys.some((key) => key.trim())) throw { code: 422 };
                        if (!update.addedCount && !update.deletedCount) {
                            if (!update.skippedDuplicates) throw { code: 422 };
                            clearUndo(draft.id);
                            setRow(draft.id, { submitStatus: 'done', submitAction: 'skipped' });
                            continue;
                        }
                        attempted = sent = true;
                        createdChannelId = await writeChannel('update', update.payload);
                        existing.splice(existing.indexOf(target), 1, { ...target, keys: [
                            ...(replacing ? [] : target.keys), ...(update.payload.keys_to_add ?? []).map((key) => ({
                                ...key, id: 0, channel_id: target.id, status_code: 0, last_use_time_stamp: 0, total_cost: 0,
                            })),
                        ] });
                    } else {
                        const payload = buildCreatePayloadFromDraft(draft, profile);
                        if (!payload.keys.length || !payload.selected_models?.some((model) => model.trim())) throw { code: 422 };
                        attempted = sent = true;
                        createdChannelId = await writeChannel('create', payload);
                    }
                    clearUndo(draft.id);
                    setRow(draft.id, { submitStatus: 'done', submitAction: draft.targetChannelId === undefined ? 'created' : 'updated', createdChannelId });
                } catch (cause) {
                    const known = !sent || httpStatus(cause);
                    setRow(draft.id, {
                        submitStatus: known ? 'failed' : 'unknown',
                        submitError: known ? '服务器拒绝或本条配置无效，可检查后重试' : '提交结果未知，请先刷新渠道列表核对，勿直接重试',
                    });
                }
            }
        } catch {
            if (alive.current) setError('刷新渠道列表失败，本批次未开始提交');
            frozen.forEach((draft) => {
                if (runtimeRef.current[draft.id]?.submitStatus === 'queued') setRow(draft.id, { submitStatus: 'failed', submitError: '刷新渠道列表失败，未提交' });
            });
        } finally {
            if (attempted) await Promise.allSettled([
                queryClient.invalidateQueries({ queryKey: ['channels', 'list'] }),
                queryClient.invalidateQueries({ queryKey: ['models', 'list'] }),
                queryClient.invalidateQueries({ queryKey: ['models', 'channel'] }),
                queryClient.invalidateQueries({ queryKey: ['access-plans', 'list'] }),
            ]);
            submitting.current = false;
            if (alive.current) setIsSubmitting(false);
        }
    }
    const submitSingle = (id: string) => submit([id]);
    const submitReadyBatch = () => submit(draftsRef.current.filter(isRowReady).map((draft) => draft.id));
    const retryFailed = () => submit(draftsRef.current.filter((draft) => runtimeRef.current[draft.id]?.submitStatus === 'failed').map((draft) => draft.id));
    const selectAllDiscovered = (id: string) => {
        const draft = draftsRef.current.find((row) => row.id === id);
        if (draft) updateDraft(id, { selectedModels: [...new Set([...draft.selectedModels, ...draft.discoveredModels])] });
    };
    const toggleDiscoveredModel = (id: string, model: string) => {
        const draft = draftsRef.current.find((row) => row.id === id);
        if (draft) updateDraft(id, { selectedModels: draft.selectedModels.includes(model)
            ? draft.selectedModels.filter((value) => value !== model) : [...draft.selectedModels, model] });
    };
    const summary = {
        total: drafts.length,
        readyCreateCount: drafts.filter((draft) => draft.targetChannelId === undefined && isRowReady(draft)).length,
        readyUpdateCount: drafts.filter((draft) => draft.targetChannelId !== undefined && isRowReady(draft)).length,
        missingModelCount: drafts.filter((draft) => !locked(draft.id) && draft.targetChannelId === undefined && !draft.selectedModels.length).length,
        blockedCount: drafts.filter((draft) => !locked(draft.id) && hasError(draft, drafts, existingChannels, draft.targetChannelId === undefined ? undefined : updateFields)).length,
        failedCount: Object.values(runtimeById).filter((row) => row.submitStatus === 'failed').length,
        unknownCount: Object.values(runtimeById).filter((row) => row.submitStatus === 'unknown').length,
    };
    return {
        rawText, setRawText, drafts, runtimeById, existingChannels,
        existingById: Object.fromEntries(existingChannels.map((channel) => [channel.id, channel])),
        parseFormat: parseResult?.format, parseErrors: parseResult?.errors ?? [],
        duplicateKeysRemoved: parseResult?.duplicateKeysRemoved ?? 0,
        error, textChangedSinceParse, hasEditedPreview, summary, isRowReady,
        isFetchingAny: Object.values(runtimeById).some((row) => row.fetchStatus === 'loading'),
        replaceKey, setReplaceKey, isSubmitting, parseNow, readFromClipboard, clearAll,
        updateDraft, removeDraft, fetchModelsForRow, fetchMissingModels, selectAllDiscovered, toggleDiscoveredModel,
        submitSingle, submitReadyBatch, retryFailed, refreshChannelList,
    };
}
