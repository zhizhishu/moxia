'use client';

import { useRef, useState } from 'react';
import { apiClient, getSharedQueryClient } from '@/api/client';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { PET_BASE, type PetDraft } from './assistant';

// UI-only capability. Neither the password nor the receipt is a chat message.
export async function commitDraft(draft: PetDraft, password: string) {
    if (!password || !draft.after.trim() || draft.before === draft.after) throw new Error('invalid confirmation');
    if (draft.kind === 'rule') {
        const result = await apiClient.post<{ revision: string; change_id: number; rule_id: string }>(PET_BASE + '/rule/apply', {
            revision: draft.revision, rule_id: draft.rule_id, instructions: draft.after, password, confirm: true,
        });
        if (result.rule_id !== draft.rule_id || !result.revision || !result.change_id) throw new Error('missing receipt');
        window.dispatchEvent(new Event('moxia:audit-saved'));
        const client = getSharedQueryClient();
        void client?.invalidateQueries({ queryKey: ['audit-changes'] });
        void client?.invalidateQueries({ queryKey: ['settings', 'list'] });
        return { text: `已更新「${draft.rule_id}」的说明，回执 #${result.change_id}。`,
            undo: { ...draft, before: draft.after, after: draft.before, revision: result.revision } };
    }
    const result = await apiClient.post<{
        channel_id: number; revision: number; client: string; before: string; after: string; sync_pending: boolean;
    }>(PET_BASE + '/mapping/apply', {
        channel_id: draft.channel_id, expected_revision: draft.expected_revision,
        client: draft.client, before: draft.before, after: draft.after, alias_only: !!draft.alias_only,
        password, confirm: true,
    });
    if (result.channel_id !== draft.channel_id || result.client !== draft.client || result.before !== draft.before
        || result.after !== draft.after || !(result.revision > draft.expected_revision)) throw new Error('missing receipt');
    void getSharedQueryClient()?.invalidateQueries({ queryKey: ['channels'] });
    return { text: result.sync_pending ? '已保存映射，等待同步。请勿重复提交。' : `渠道 #${draft.channel_id} 的 ${draft.client} 已指向 ${draft.after}。`,
        undo: result.sync_pending ? undefined : { ...draft, before: draft.after, after: draft.before, expected_revision: result.revision } };
}

type Props = {
    draft: PetDraft;
    apply: (text: string, undo?: PetDraft) => void;
    cancel: () => void;
    onBusy: (busy: boolean) => void;
    recheck: () => void;
};
export function RuleChange({ draft, apply, cancel, onBusy, recheck }: Props) {
    const [confirm, setConfirm] = useState(false);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState('');
    const [stale, setStale] = useState(false);
    const password = useRef<HTMLInputElement>(null);
    const saving = useRef(false);
    async function save() {
        const field = password.current;
        if (!confirm || !field || stale || saving.current) return;
        if (!field.value) { field.reportValidity(); return; }
        saving.current = true;
        const secret = field.value;
        field.value = '';
        setConfirm(false); setError(''); setBusy(true); onBusy(true);
        try {
            const result = await commitDraft(draft, secret);
            apply(result.text, result.undo);
        } catch (err) {
            const { status, code } = err as { status?: number; code?: number };
            const reason = status ?? code;
            if (reason === 409) {
                setStale(true); setError('有人先改了配置。我没有覆盖，草稿仍在这里。');
            } else setError(reason === 403 ? '请检查当前管理员身份和密码。' : reason === 429 ? '操作太频繁，请稍后再试。'
                : '没有收到完整回执，请检查当前配置后再操作。');
        } finally { saving.current = false; setBusy(false); onBusy(false); }
    }
    return <div className="space-y-2" data-pet-proposal>
        <strong>{draft.kind === 'rule' ? `规则 ${draft.rule_id} · 仅改说明` : `渠道 #${draft.channel_id} · ${draft.client}`}</strong>
        <dl className="grid grid-cols-[2.5rem_minmax(0,1fr)] gap-x-2 gap-y-3 text-sm leading-relaxed">
            <dt className="ink-note">原来</dt><dd className="whitespace-pre-wrap">{draft.before}</dd>
            <dt className="ink-note">改为</dt><dd className="whitespace-pre-wrap text-primary">{draft.after}</dd>
        </dl>
        {draft.kind === 'rule' && <p className="ink-note">{draft.scope}，阈值与动作不变。</p>}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        {confirm && <label className="block space-y-2 text-sm">当前管理员密码
            <Input type="password" ref={password} autoComplete="off" className="min-h-11" required />
        </label>}
        <div className="flex flex-wrap gap-2">
            {stale ? <Button variant="outline" onClick={recheck}>取回草稿重新核对</Button> : confirm
                ? <Button type="button" onClick={save}>确认保存</Button>
                : <Button type="button" disabled={busy} onClick={() => setConfirm(true)}>{busy ? '正在保存…' : '核对并应用'}</Button>}
            <Button type="button" disabled={busy} variant="ghost" onClick={() => confirm ? setConfirm(false) : cancel()}>{confirm ? '返回' : '先不改'}</Button>
        </div>
    </div>;
}
