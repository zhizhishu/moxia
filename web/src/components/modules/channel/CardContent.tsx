import { useEffect, useRef, useState } from 'react';
import { Trash2, Clock, Key } from 'lucide-react';
import { useUpdateChannel, useDeleteChannel, type Channel, type UpdateChannelRequest } from '@/api/endpoints/channel';
import { getApiErrorMessage } from '@/api/error-message';
import {
    MorphingDialogTitle,
    MorphingDialogDescription,
    MorphingDialogClose,
    useMorphingDialog,
} from '@/components/ui/morphing-dialog';
import { ChannelDetailBaseUrls } from './ChannelDetailBaseUrls';
import { ChannelDetailMetrics } from './ChannelDetailMetrics';
import { type StatsMetricsFormatted } from '@/api/endpoints/stats';
import { channelCapabilitiesUpdate } from '@/lib/channel-capabilities';
import { useTranslations } from 'next-intl';
import { useIsMobile } from '@/hooks/useIsMobile';
import { Button } from '@/components/ui/button';
import { SlideConfirm } from '../../ui/slide-confirm';
import { NumberTicker } from '../../ui/number-ticker';
import { ChannelForm, normalizeBaseUrlForChannelType, type ChannelFormData } from './Form';
import { cn, formatMoney } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { MonoSafeText, SafeText } from '@/components/common/SafeText';
import { ModelAuditList } from './audit/ModelAuditList';
import { CircuitList } from './CircuitList';
import { ChannelProbeToggle } from './ChannelProbeToggle';
import { ProbeHistoryList } from './ProbeHistoryList';
import { channelProtectionFields, getSelectedChannelModels } from './channel-utils';
import { normalizePlanIds, samePlanIds } from './channel-plan-utils';
import { mappingPatch, readMappingFields } from './form/model-mapping';
import { buildChannelCloakPayload, normalizeCloakFastMode } from './form/helpers';
import { captureKeyEditBase, keyEditBaseChanged, keyEditRows, keyEditPatch } from './key-edit-snapshot';

function channelCloakSnapshot(channel: Channel) {
    return {
        cloak_mode: channel.cloak?.mode || 'auto',
        cloak_profile_id: channel.cloak?.profile_id ?? 0,
        cloak_shape: channel.cloak?.shape ?? '',
        cloak_fast_mode: normalizeCloakFastMode(channel.cloak?.fast_mode),
    };
}

// Build a COMPLETE edit baseline from the current channel snapshot. Reopening
// after a 409 must reset every field (not merge a few fields onto the old
// draft), otherwise the new revision gets pinned to stale form data and the
// next save silently overwrites another administrator's changes.
function channelEditFormData(channel: Channel, keyBase: ReturnType<typeof captureKeyEditBase>): ChannelFormData {
    const mapping = readMappingFields(channel);
    return {
        name: channel.name,
        type: channel.type,
        priority: channel.priority ?? 0,
        max_concurrent: channel.max_concurrent ?? 0,
        rpm_limit: channel.rpm_limit ?? 0,
        tpm_limit: channel.tpm_limit ?? 0,
        queue_size: channel.queue_size ?? 0,
        queue_timeout_ms: channel.queue_timeout_ms ?? 0,
        race_mode: channel.race_mode ?? false,
        race_key_concurrency: channel.race_key_concurrency ?? 2,
        race_delay_ms: channel.race_delay_ms ?? 0,
        key_select_strategy: channel.key_select_strategy ?? 0,
        ...channelProtectionFields(channel),
        probe_enabled: channel.probe_enabled ?? false,
        probe_daily_cap: channel.probe_daily_cap ?? 0,
        probe_max_failures: channel.probe_max_failures ?? 0,
        probe_model: channel.probe_model ?? '',
        enabled: channel.enabled,
        base_urls: channel.base_urls?.length ? channel.base_urls : [{ url: '', delay: 0 }],
        custom_header: channel.custom_header ?? [],
        ...channelCloakSnapshot(channel),
        channel_proxy: channel.channel_proxy ?? '',
        param_override: channel.param_override ?? '',
        keys: keyEditRows(keyBase),
        model: channel.model,
        custom_model: channel.custom_model,
        discovered_models: channel.discovered_models ?? [],
        selected_models: channel.selected_models ?? [],
        anthropic_context_1m: channel.anthropic_context_1m ?? false,
        thinking_to_content: channel.thinking_to_content ?? false,
        capabilities: channel.capabilities ?? [],
        proxy: channel.proxy,
        match_regex: channel.match_regex ?? '',
        openai_chat_path: channel.openai_chat_path ?? '',
        openai_models_path: channel.openai_models_path ?? '',
        openai_embeddings_path: channel.openai_embeddings_path ?? '',
        openai_images_path: channel.openai_images_path ?? '',
        ...mapping,
        access_plan_ids: normalizePlanIds(channel.access_plan_ids),
    };
}

export function CardContent({ channel, stats }: { channel: Channel; stats: StatsMetricsFormatted }) {
    const { setIsOpen } = useMorphingDialog();
    const updateChannel = useUpdateChannel();
    const deleteChannel = useDeleteChannel();
    const [isEditing, setIsEditing] = useState(false);
    const [isConfirmingDelete, setIsConfirmingDelete] = useState(false);
    // Pin the revision when editing opens; background polling must not move the
    // base revision under the operator's draft.
    const [revisionAtEdit, setRevisionAtEdit] = useState(channel.config_revision ?? 0);
    const [revisionConflict, setRevisionConflict] = useState<string | null>(null);
    const cloakSnapshot = channelCloakSnapshot(channel);
    const mappingSnapshot = readMappingFields(channel);
    const mappingBase = useRef(mappingSnapshot);
    const keyBase = useRef(captureKeyEditBase(channel));
    const [keyConflictSeen, setKeyConflictSeen] = useState(false);
    const keyConflict = keyConflictSeen || (isEditing && keyEditBaseChanged(keyBase.current, channel));
    const [formData, setFormData] = useState<ChannelFormData>(() => channelEditFormData(channel, keyBase.current));
    const t = useTranslations('channel.detail');
    const conflictT = useTranslations('modelAudit.wave1.match');
    const isMobile = useIsMobile();
    const titleRef = useRef<HTMLDivElement>(null);
    const keyConflictRef = useRef<HTMLParagraphElement>(null);
    // 从详情点「编辑」时，弹窗可能还停在详情页底部；切到编辑后回到顶部，先看到名称等常用字段。
    useEffect(() => {
        if (!isEditing) return;
        let el: HTMLElement | null = titleRef.current?.parentElement ?? null;
        while (el && !/(auto|scroll)/.test(getComputedStyle(el).overflowY)) el = el.parentElement;
        el?.scrollTo({ top: 0 });
    }, [isEditing]);
    useEffect(() => {
        if (!isEditing || !keyConflict) return;
        setKeyConflictSeen(true);
        keyConflictRef.current?.scrollIntoView({ block: 'nearest' });
    }, [isEditing, keyConflict]);


    const baseUrlsEqual = (a: Channel['base_urls'] | undefined, b: Channel['base_urls'] | undefined) =>
        JSON.stringify(a ?? []) === JSON.stringify(b ?? []);
    const headersEqual = (a: Channel['custom_header'] | undefined, b: Channel['custom_header'] | undefined) =>
        JSON.stringify(a ?? []) === JSON.stringify(b ?? []);

    const handleUpdate = (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (keyConflict) { setKeyConflictSeen(true); return; }
        const keyEdit = keyEditPatch(keyBase.current, formData.keys ?? [], channel);
        if (keyEdit.conflict) { setKeyConflictSeen(true); return; }
        const req: UpdateChannelRequest = { id: channel.id, expected_revision: revisionAtEdit, ...keyEdit.patch };

        // only send changed fields to avoid accidental clears
        if (formData.name !== channel.name) req.name = formData.name;
        if (formData.type !== channel.type) req.type = formData.type;
        if ((formData.priority ?? 0) !== (channel.priority ?? 0)) req.priority = formData.priority ?? 0;
        if ((formData.max_concurrent ?? 0) !== (channel.max_concurrent ?? 0)) req.max_concurrent = formData.max_concurrent ?? 0;
        if ((formData.rpm_limit ?? 0) !== (channel.rpm_limit ?? 0)) req.rpm_limit = formData.rpm_limit ?? 0;
        if ((formData.tpm_limit ?? 0) !== (channel.tpm_limit ?? 0)) req.tpm_limit = formData.tpm_limit ?? 0;
        // 显式 0 也是有效配置（关掉排队 / 用默认等待），只在和现值不同时才发。
        if ((formData.queue_size ?? 0) !== (channel.queue_size ?? 0)) req.queue_size = formData.queue_size ?? 0;
        if ((formData.queue_timeout_ms ?? 0) !== (channel.queue_timeout_ms ?? 0)) req.queue_timeout_ms = formData.queue_timeout_ms ?? 0;
        if ((formData.race_mode ?? false) !== (channel.race_mode ?? false)) req.race_mode = formData.race_mode ?? false;
        if ((formData.race_key_concurrency ?? 2) !== (channel.race_key_concurrency ?? 2)) req.race_key_concurrency = formData.race_key_concurrency ?? 2;
        if ((formData.race_delay_ms ?? 0) !== (channel.race_delay_ms ?? 0)) req.race_delay_ms = formData.race_delay_ms ?? 0;
        if ((formData.key_select_strategy ?? 0) !== (channel.key_select_strategy ?? 0)) req.key_select_strategy = formData.key_select_strategy ?? 0;
        const before = channelProtectionFields(channel), after = channelProtectionFields(formData);
        if (before.circuit_mode !== after.circuit_mode) req.circuit_mode = after.circuit_mode;
        if (before.max_rest_seconds !== after.max_rest_seconds) req.max_rest_seconds = after.max_rest_seconds;
        if ((formData.probe_enabled ?? false) !== (channel.probe_enabled ?? false)) req.probe_enabled = formData.probe_enabled ?? false;
        if ((formData.probe_daily_cap ?? 0) !== (channel.probe_daily_cap ?? 0)) req.probe_daily_cap = formData.probe_daily_cap ?? 0;
        if ((formData.probe_max_failures ?? 0) !== (channel.probe_max_failures ?? 0)) req.probe_max_failures = formData.probe_max_failures ?? 0;
        const nextProbeModel = formData.probe_model.trim();
        if (nextProbeModel !== (channel.probe_model ?? '')) req.probe_model = nextProbeModel;
        if (formData.enabled !== channel.enabled) req.enabled = formData.enabled;
        const normalizedBaseUrls = (formData.base_urls ?? []).filter((u) => u.url.trim()).map((u) => ({
            url: normalizeBaseUrlForChannelType(formData.type, u.url),
            delay: Number(u.delay || 0),
        }));
        if (formData.type !== channel.type || !baseUrlsEqual(normalizedBaseUrls, channel.base_urls)) {
            req.base_urls = normalizedBaseUrls;
        }
        if (formData.model !== channel.model) req.model = formData.model;
        if (formData.custom_model !== channel.custom_model) req.custom_model = formData.custom_model;
        if (JSON.stringify(formData.selected_models ?? []) !== JSON.stringify(channel.selected_models ?? [])) req.selected_models = formData.selected_models;
        if (JSON.stringify(formData.discovered_models ?? []) !== JSON.stringify(channel.discovered_models ?? [])) req.discovered_models = formData.discovered_models;
        if (formData.anthropic_context_1m !== (channel.anthropic_context_1m ?? false)) req.anthropic_context_1m = formData.anthropic_context_1m;
        if (formData.thinking_to_content !== (channel.thinking_to_content ?? false)) req.thinking_to_content = formData.thinking_to_content;
        if (formData.proxy !== channel.proxy) req.proxy = formData.proxy;

        if (!headersEqual(formData.custom_header, channel.custom_header)) {
            req.custom_header = (formData.custom_header ?? [])
                .map((h) => ({ header_key: h.header_key.trim(), header_value: h.header_value }))
                .filter((h) => h.header_key && h.header_value !== '');
        }

        const nextCloak = buildChannelCloakPayload(formData);
        if (nextCloak.mode !== cloakSnapshot.cloak_mode || nextCloak.profile_id !== cloakSnapshot.cloak_profile_id ||
            nextCloak.shape !== cloakSnapshot.cloak_shape || (nextCloak.fast_mode ?? '') !== cloakSnapshot.cloak_fast_mode) {
            req.cloak = nextCloak;
        }

        const nextChannelProxy = formData.channel_proxy.trim();
        const curChannelProxy = channel.channel_proxy ?? '';
        if (nextChannelProxy !== curChannelProxy) {
            // Empty string means "clear" for patch semantics; backend maps it to NULL.
            req.channel_proxy = nextChannelProxy;
        }

        const nextParamOverride = formData.param_override.trim();
        const curParamOverride = channel.param_override ?? '';
        if (nextParamOverride !== curParamOverride) {
            // Empty string means "clear" for patch semantics; backend maps it to NULL.
            req.param_override = nextParamOverride;
        }

        // 系统提示词只在「提示词」页改：渠道表单不发这些字段，后端按部分更新保留原值。

        const nextMatchRegex = formData.match_regex.trim();
        const curMatchRegex = channel.match_regex ?? '';
        if (nextMatchRegex !== curMatchRegex) {
            // Empty string means "clear" for patch semantics; backend maps it to NULL.
            req.match_regex = nextMatchRegex;
        }

        const nextOpenAIChatPath = formData.openai_chat_path.trim();
        const curOpenAIChatPath = channel.openai_chat_path ?? '';
        if (nextOpenAIChatPath !== curOpenAIChatPath) {
            req.openai_chat_path = nextOpenAIChatPath;
        }

        const nextOpenAIModelsPath = formData.openai_models_path.trim();
        const curOpenAIModelsPath = channel.openai_models_path ?? '';
        if (nextOpenAIModelsPath !== curOpenAIModelsPath) {
            req.openai_models_path = nextOpenAIModelsPath;
        }

        const nextOpenAIEmbeddingsPath = formData.openai_embeddings_path.trim();
        const curOpenAIEmbeddingsPath = channel.openai_embeddings_path ?? '';
        if (nextOpenAIEmbeddingsPath !== curOpenAIEmbeddingsPath) {
            req.openai_embeddings_path = nextOpenAIEmbeddingsPath;
        }

        const nextOpenAIImagesPath = formData.openai_images_path.trim();
        if (nextOpenAIImagesPath !== (channel.openai_images_path ?? '')) {
            req.openai_images_path = nextOpenAIImagesPath;
        }

        // 能力位走 patch 语义：没改不发（存量请求形状不变），取消勾选发 [] 才算清空。
        Object.assign(req, channelCapabilitiesUpdate(channel.capabilities, formData.capabilities));

        Object.assign(req, mappingPatch(mappingBase.current, formData));

        // 方案绑定是整集合替换：空数组也是有效意图（清空绑定），所以按列表比差异、有差异就整个发。
        if (!samePlanIds(formData.access_plan_ids, channel.access_plan_ids)) req.access_plan_ids = normalizePlanIds(formData.access_plan_ids);


        updateChannel.mutate(req, {
            onSuccess: () => {
                setRevisionConflict(null);
                setIsEditing(false);
                setIsOpen(false);
            },
            onError: (error) => {
                const err = error as { code?: number; details?: { error_code?: string } };
                if (err?.code === 409 || err?.code === 428 || err?.details?.error_code === 'channel_revision_conflict') {
                    // Keep the draft and the pinned revision; never auto-retry.
                    setRevisionConflict(getApiErrorMessage(error, '渠道已被其他操作修改，请取消后重新打开编辑'));
                }
            },
        });
    };

    const handleDeleteClick = () => {
        if (!isConfirmingDelete) {
            setIsConfirmingDelete(true);
            return;
        }

        // 只在真正删成功后才收起弹窗；失败时保留确认态，用户原地点一次就能重试。
        deleteChannel.mutate(channel.id, {
            onSuccess: () => setIsOpen(false),
            onError: () => setIsConfirmingDelete(true),
        });
    };

    return (
        <>
            <div ref={titleRef} aria-hidden className="h-0" />
            <MorphingDialogTitle className="max-md:sticky max-md:top-0 max-md:z-30 max-md:-mx-4 max-md:mb-4 max-md:border-b max-md:border-border/60 max-md:bg-card max-md:px-4 max-md:pt-[env(safe-area-inset-top)]">
                <header className="mb-6 flex items-center justify-between max-md:mb-0 max-md:min-h-14">
                    <div className="flex min-w-0 items-baseline gap-2">
                        <h2 className="shrink-0 whitespace-nowrap text-2xl font-bold tabular-nums text-card-foreground">
                            {isEditing ? t('title.edit') : t('title.view')}
                        </h2>
                        {isEditing && <span className="flex min-w-0 items-baseline gap-1 text-sm text-muted-foreground">
                            <span className="truncate" title={channel.name}>{channel.name}</span>
                            <span className="shrink-0 tabular-nums">#{channel.id}</span>
                        </span>}
                    </div>
                    <MorphingDialogClose
                        className="relative top-0 right-0"
                        variants={{
                            initial: { opacity: 0, scale: 0.8 },
                            animate: { opacity: 1, scale: 1 },
                            exit: { opacity: 0, scale: 0.8 }
                        }}
                    />
                </header>
            </MorphingDialogTitle>

            <MorphingDialogDescription>
                <div hidden={isEditing}>
                    {/* 单一滚动源：外层弹窗（Card.tsx max-h-[92vh] overflow-y-auto）负责滚，
                        这里不再嵌套 max-h-[60vh] 滚动区——旧版里外两条滚动条叠着滚，
                        内层还会把底部的模型列表/操作按钮裁在看不见的地方。 */}
                    <div className="space-y-4 sm:space-y-5">
                        <ChannelDetailMetrics stats={stats} />

                        <ModelAuditList channelId={channel.id} models={getSelectedChannelModels(channel)} />

                        {/* 主动探测（P3）：开关在上、熔断明细在中、最近探测在下，和设计稿同序。 */}
                        <ChannelProbeToggle channel={channel} />

                        <CircuitList
                            channelId={channel.id}
                            keyLabel={(keyId) => {
                                const index = channel.keys.findIndex((k) => k.id === keyId);
                                if (index < 0) return `key #${keyId}`;
                                const remark = channel.keys[index].remark?.trim();
                                return remark ? remark : `key ${index + 1}`;
                            }}
                        />

                        <ProbeHistoryList channelId={channel.id} />

                        <ChannelDetailBaseUrls baseUrls={channel.base_urls} />

                        {/* Keys */}
                        <section className="space-y-3">
                            <h4 className="flex items-center gap-2 text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                                <Key className="size-3.5" />
                                {t('sections.keys')}
                            </h4>
                            <div className="rounded-2xl bg-surface-region overflow-hidden" data-slot="region">
                                {channel.keys?.map((key) => (
                                    <div key={key.id} className="flex items-center gap-3 p-3 sm:p-4 hover:bg-accent/5 transition-colors">
                                        <div className={cn("size-2 shrink-0 rounded-full", key.enabled ? "bg-emerald-500" : "bg-destructive")} />

                                        <MonoSafeText
                                            value={key.channel_key.length > 10
                                                ? `${key.channel_key.slice(0, 4)}...${key.channel_key.slice(-4)}`
                                                : key.channel_key}
                                            title={key.channel_key}
                                            className="text-sm flex-1"
                                        />

                                        {key.remark && (
                                            <SafeText value={key.remark} className="text-xs text-muted-foreground max-w-24" />
                                        )}

                                        <div className="flex items-center gap-2 shrink-0">
                                            {key.last_use_time_stamp > 0 && (
                                                <span className="text-xs text-muted-foreground whitespace-nowrap hidden sm:inline-block">
                                                    {new Date(key.last_use_time_stamp * 1000).toLocaleString()}
                                                </span>
                                            )}

                                            {key.status_code !== 0 && (
                                                <Badge
                                                    variant="secondary"
                                                    className={cn(
                                                        "h-5 px-1.5 text-[10px]",
                                                        key.status_code === 200
                                                            ? "bg-green-500/15 text-green-700 dark:text-green-400"
                                                            : key.status_code === 401 ||
                                                                key.status_code === 403 ||
                                                                key.status_code === 429 ||
                                                                key.status_code >= 500
                                                                ? "bg-red-500/15 text-red-700 dark:text-red-400"
                                                                : "bg-orange-500/15 text-orange-700 dark:text-orange-400"
                                                    )}
                                                >
                                                    {key.status_code}
                                                </Badge>
                                            )}

                                            <Badge variant="secondary" className="h-5 whitespace-nowrap px-1.5 text-[10px] tabular-nums">
                                                {formatMoney(key.total_cost).formatted.value}
                                                {formatMoney(key.total_cost).formatted.unit}
                                            </Badge>
                                        </div>
                                    </div>
                                ))}
                                {(!channel.keys || channel.keys.length === 0) && (
                                    <div className="p-4 text-sm text-muted-foreground text-center">{t('noKeys')}</div>
                                )}
                            </div>
                        </section>

                        {/* 等待时间 */}
                        <dl className="rounded-2xl bg-surface-region p-4" data-slot="region">
                            <dt className="flex items-center gap-2 mb-2 text-xs text-muted-foreground">
                                <Clock className="size-4 text-primary" />
                                {t('metrics.avgWaitTime')}
                            </dt>
                            <dd className="text-2xl font-bold text-primary">
                                <NumberTicker value={stats.wait_time.formatted.value} />
                                <span className="text-sm font-normal ml-1 text-muted-foreground">{stats.wait_time.formatted.unit}</span>
                            </dd>
                        </dl>
                    </div>

                    {/* 操作按钮 */}
                    <div className="grid grid-cols-4 gap-3 pt-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6 max-md:pb-4">
                        <Button
                            onClick={() => {
                                if (isConfirmingDelete) {
                                    setIsConfirmingDelete(false);
                                    return;
                                }
                                // 进入编辑时用当前渠道快照重建完整基线（取消后重开同样走这里）：
                                // 新 revision 只能配新基线，不能钉在旧草稿上。
                                mappingBase.current = mappingSnapshot;
                                const snapshot = captureKeyEditBase(channel);
                                keyBase.current = snapshot;
                                setKeyConflictSeen(false);
                                setRevisionAtEdit(channel.config_revision ?? 0);
                                setRevisionConflict(null);
                                setFormData(channelEditFormData(channel, snapshot));
                                setIsEditing(true);
                            }}
                            variant={isConfirmingDelete ? 'secondary' : 'default'}
                            className="w-full rounded-2xl h-12"
                        >
                            {isConfirmingDelete ? t('actions.cancel') : t('actions.edit')}
                        </Button>
                        {isConfirmingDelete ? (
                            <SlideConfirm
                                label={deleteChannel.isPending ? t('actions.deleting') : t('actions.confirmDelete')}
                                onConfirm={handleDeleteClick}
                                disabled={deleteChannel.isPending} key={deleteChannel.isPending ? 'pending' : 'idle'}
                                className="w-full"
                            />
                        ) : (
                            <Button onClick={handleDeleteClick} disabled={deleteChannel.isPending} variant="destructive" className="w-full rounded-2xl h-12">
                                <Trash2 className="size-4" />
                                {t('actions.delete')}
                            </Button>
                        )}
                    </div>
                </div>
                <div hidden={!isEditing}>
                    {keyConflict && <p ref={keyConflictRef} role="alert" className="mb-4 text-sm text-destructive">
                        {t('sections.keys')} · {conflictT('version_conflict')} · {t('actions.cancel')} → {t('actions.edit')}
                    </p>}
                    {revisionConflict && <p role="alert" className="mb-4 text-sm text-destructive">
                        {revisionConflict}
                    </p>}
                    <ChannelForm
                        formData={formData}
                        onFormDataChange={setFormData}
                        onSubmit={handleUpdate}
                        isPending={updateChannel.isPending || keyConflict}
                        submitText={t('actions.save')}
                        pendingText={keyConflict ? conflictT('version_conflict') : t('actions.saving')}
                        onCancel={() => {
                            setRevisionConflict(null);
                            setIsEditing(false);
                        }}
                        cancelText={t('actions.cancel')}
                        idPrefix="channel"
                        channelId={channel.id}
                        formId={`channel-edit-form-${channel.id}`}
                        hideMobileActions
                    />
                </div>
            </MorphingDialogDescription>

            {/* 手机端编辑：保存/取消吸在屏幕底部，长表单滚到哪都能直接保存。桌面端仍用表单底部的按钮。 */}
            {isEditing && isMobile && (
                <div className="sticky bottom-0 z-30 -mx-4 mt-4 flex gap-3 border-t border-border/60 bg-card px-4 pt-3 pb-[calc(0.75rem+env(safe-area-inset-bottom))]">
                    <Button
                        type="button"
                        variant="secondary"
                        onClick={() => {
                            setRevisionConflict(null);
                            setIsEditing(false);
                        }}
                        className="h-12 flex-1 rounded-2xl"
                    >
                        {t('actions.cancel')}
                    </Button>
                    <Button
                        type="submit"
                        form={`channel-edit-form-${channel.id}`}
                        disabled={updateChannel.isPending || keyConflict}
                        className="h-12 flex-1 rounded-2xl"
                    >
                        {keyConflict ? conflictT('version_conflict') : updateChannel.isPending ? t('actions.saving') : t('actions.save')}
                    </Button>
                </div>
            )}
        </>
    );
}
