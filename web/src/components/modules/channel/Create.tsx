import { useEffect, useRef, useState } from 'react';
import {
    MorphingDialogClose,
    MorphingDialogTitle,
    MorphingDialogDescription,
    useMorphingDialog,
} from '@/components/ui/morphing-dialog';
import { useCreateChannel } from '@/api/endpoints/channel';
import { getApiErrorMessage } from '@/api/error-message';
import { useFingerprintProfileList } from '@/api/endpoints/fingerprint-profile';
import { useTranslations } from 'next-intl';
import { TriangleAlert } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { toast } from '@/components/common/Toast';
import { ChannelForm, type ChannelFormData } from './Form';
import { ChannelImportCSV } from './ImportCSV';
import {
    buildCreateChannelPayload,
    createInitialChannelFormData,
    hasFormPrefillConflicts,
    mergeDraftIntoFormData,
} from './createPayload';
import type { PasteDraft } from './import-parser';

export function CreateDialogContent() {
    const { setIsOpen } = useMorphingDialog();
    const createChannel = useCreateChannel();
    const { data: fingerprintProfiles } = useFingerprintProfileList();
    // NEW channels default their client-fingerprint profile to the built-in
    // "Linux · Debian" preset. Resolve it by NAME (not a hard-coded id) so it stays
    // correct across backend id migrations; fall back to 0 (跟随全局) whenever the
    // preset isn't loaded/found yet, so we never point the form at a non-existent id.
    const debianProfileId = fingerprintProfiles?.find((p) => p.name === 'Linux · Debian')?.id ?? 0;
    const appliedDebianDefault = useRef(false);
    // 用户在档案列表回来之前就显式选过（含选「全局」0）：那就不再套 Debian 默认。
    const profileTouchedByUser = useRef(false);
    const [formData, setFormData] = useState<ChannelFormData>(() => createInitialChannelFormData());
    const [importOpen, setImportOpen] = useState(false);
    const [pendingDraft, setPendingDraft] = useState<PasteDraft | null>(null);
    // 创建失败要把后端那句话留在表单里：`toast` 会被划过，弹窗还要开着给用户改。
    const [createError, setCreateError] = useState<string | null>(null);
    const formTopRef = useRef<HTMLDivElement | null>(null);
    const t = useTranslations('channel.create');
    const tq = useTranslations('channel.quickImport');

    // Once the profile list resolves, upgrade the create form from 跟随全局 (0) to the
    // Debian preset — but only while the field is still pristine (0), so we never
    // clobber a selection the user already made in-progress. Runs once per mount
    // (ref-guarded), and the create dialog remounts on every open. Edit forms live in
    // CardContent.tsx and are unaffected by this.
    useEffect(() => {
        if (appliedDebianDefault.current) return;
        if (debianProfileId === 0) return;
        if (profileTouchedByUser.current) return;
        appliedDebianDefault.current = true;
        setFormData((prev) => (prev.cloak_profile_id === 0 ? { ...prev, cloak_profile_id: debianProfileId } : prev));
    }, [debianProfileId]);

    // Prefill owns recognised request fields only (see mergeDraftIntoFormData); it never
    // touches the client fingerprint, so the once-guarded effect above stays the sole
    // owner of the Linux · Debian default and a profile picked here is never overwritten.
    const applyDraft = (draft: PasteDraft, overwrite: boolean) => {
        setFormData((prev) => mergeDraftIntoFormData(prev, draft, overwrite));
        setPendingDraft(null);
        setImportOpen(false);
        toast.success(overwrite ? tq('applied') : tq('filledEmpty'));
        // The body is the single scroll owner; bring the freshly filled form top into view.
        requestAnimationFrame(() => formTopRef.current?.scrollIntoView({ block: 'start' }));
    };

    // No conflict: the draft is all the form has, so merge it straight in. With conflicts
    // we park the draft and ask under the import card instead of silently rewriting.
    const handlePrefillDraft = (draft: PasteDraft) => {
        if (!hasFormPrefillConflicts(formData, draft)) {
            applyDraft(draft, true);
            return;
        }
        setPendingDraft(draft);
    };

    // 包一层：ChannelForm 的 onFormDataChange 既可能给下一份数据，也可能给函数式更新（如 useModelSelection）。
    // 先按 React 的语义在 prev 上求出真正的新值，再判断“身份套件”是否真的被用户改过。
    const handleFormDataChange = (
        next: ChannelFormData | ((prev: ChannelFormData) => ChannelFormData)
    ) => {
        setFormData((prev) => {
            const resolved = typeof next === 'function' ? next(prev) : next;
            if ((resolved.cloak_profile_id ?? 0) !== (prev.cloak_profile_id ?? 0)) {
                // 只写 ref（幂等），不在这里另开 state；不影响脏检查。
                profileTouchedByUser.current = true;
            }
            return resolved;
        });
    };

    const handleSubmit = (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        setCreateError(null);
        createChannel.mutate(buildCreateChannelPayload(formData), {
            onSuccess: () => {
                // Back to the factory state (one pristine row everywhere); the dialog
                // remounts on the next open, so the Debian default re-applies itself.
                setFormData(createInitialChannelFormData());
                setPendingDraft(null);
                setIsOpen(false);
            },
            onError: (error) => setCreateError(getApiErrorMessage(error)),
        });
    };

    return (
        <div className="flex min-h-0 min-w-0 flex-auto flex-col w-[calc(100vw-1rem)] max-w-full md:max-w-6xl">
            <MorphingDialogTitle className="shrink-0 px-4 pt-4 md:px-6 md:pt-5">
                <header className="mb-4 flex items-center gap-2">
                    <h2 className="mr-auto min-w-0 text-2xl font-bold text-card-foreground">{t('dialogTitle')}</h2>
                    <Button type="button" variant="outline" size="sm" aria-expanded={importOpen}
                        aria-controls="new-channel-import" onClick={() => setImportOpen((open) => !open)}>
                        {importOpen ? tq('backToForm') : tq('openImport')}
                    </Button>
                    <MorphingDialogClose
                        className="relative right-0 top-0"
                        variants={{
                            initial: { opacity: 0, scale: 0.8 },
                            animate: { opacity: 1, scale: 1 },
                            exit: { opacity: 0, scale: 0.8 }
                        }}
                    />
                </header>
            </MorphingDialogTitle>
            <MorphingDialogDescription disableLayoutAnimation className="flex-auto min-h-0 overflow-y-auto px-4 pb-6 md:px-6">
                <div id="new-channel-import" hidden={!importOpen}>
                    <ChannelImportCSV onPrefillDraft={handlePrefillDraft} debianProfileId={debianProfileId} />
                    {pendingDraft !== null && (
                        <div role="status" className="mb-5 rounded-2xl border border-amber-500/30 bg-amber-500/8 px-4 py-3 text-sm">
                            <div className="flex items-start gap-2">
                                <TriangleAlert className="mt-0.5 size-4 shrink-0 text-amber-600 dark:text-amber-400" />
                                <div className="min-w-0 flex-auto">
                                    <p className="font-medium text-card-foreground">{tq('conflictTitle')}</p>
                                    <p className="mt-1 text-xs leading-relaxed text-muted-foreground">{tq('conflictHint')}</p>
                                    <div className="mt-3 flex flex-wrap items-center gap-2">
                                        <Button type="button" size="sm" onClick={() => applyDraft(pendingDraft, true)}>{tq('overwrite')}</Button>
                                        <Button type="button" size="sm" variant="outline" onClick={() => applyDraft(pendingDraft, false)}>{tq('fillEmpty')}</Button>
                                        <Button type="button" size="sm" variant="ghost" onClick={() => setPendingDraft(null)}>{tq('cancel')}</Button>
                                    </div>
                                </div>
                            </div>
                        </div>
                    )}
                </div>
                <div ref={formTopRef} hidden={importOpen}>
                    {createError && (
                        <div role="alert" className="mb-4 rounded-2xl border border-destructive/30 bg-destructive/5 px-4 py-3 text-sm text-destructive">
                            {createError}
                        </div>
                    )}
                    <ChannelForm
                        formData={formData}
                        onFormDataChange={handleFormDataChange}
                        onSubmit={handleSubmit}
                        isPending={createChannel.isPending}
                        submitText={t('submit')}
                        pendingText={t('submitting')}
                        idPrefix="new-channel"
                    />
                </div>
            </MorphingDialogDescription>
        </div>
    );
}
