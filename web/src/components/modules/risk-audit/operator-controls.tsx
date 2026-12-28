'use client';

import { useState } from 'react';
import { SearchableSelect } from '@/components/ui/searchable-select';
import type { APIKey } from '@/api/endpoints/apikey';
import type { RequestState } from '@/api/endpoints/log';
import { normalizePresetLocale } from './rule-presets';

interface Pause {
    id: number;
    user_id: number;
    scope: 'user' | 'session';
    session_key?: string;
    expires_at?: number;
    active: boolean;
    created_by_name: string;
}
interface Diagnostics { entries: { api_key_id: number; expires_at: number }[] }
interface Snapshot {
    users: { id: number; username: string }[];
    sessions: Pick<RequestState, 'user_id' | 'model' | 'client_session_key'>[];
    pauses: Pause[];
    debug: Diagnostics['entries'];
}

const copy = {
    zh_hans: {
        title: '暂停与定向诊断', reload: '刷新', user: '选择用户', session: '选择正在运行的会话', all: '该用户全部请求', pause: '暂停', resume: '恢复',
        time: '暂停时长', manual: '手动恢复', keep: '允许已发送的请求完成', empty: '当前没有暂停项',
        hint: '暂停只限制转发，跨重启有效。会话仅匹配所选标识；恢复不会重放请求。',
        debug: '临时诊断', key: '选择下游 Key', start: '开启诊断', stop: '停止', until: '截止', minute: '分钟',
        debugHint: '仅记录这把 Key 后续请求的协议诊断，重启即关闭。到期不删除已有日志。',
        confirm: '确认操作', cancel: '取消', failed: '操作未确认，请刷新核对后再试。', success: '操作成功', closed: '未启用诊断',
        stopping: '同时停止匹配的在途请求', delayed: '未生效', noScope: '选择范围',
    },
    zh_hant: {
        title: '暫停與定向診斷', reload: '重新整理', user: '選擇使用者', session: '選擇進行中的工作階段', all: '此使用者全部請求', pause: '暫停', resume: '恢復',
        time: '暫停時長', manual: '手動恢復', keep: '允許已送出的請求完成', empty: '目前沒有暫停項目',
        hint: '暫停只限制轉發，重新啟動後仍有效。僅比對所選工作階段，恢復時不重送。',
        debug: '暫時診斷', key: '選擇下游 Key', start: '啟用診斷', stop: '停止', until: '截止', minute: '分鐘',
        debugHint: '僅記錄此 Key 後續請求的協定診斷，重新啟動後關閉。到期不刪除既有記錄。',
        confirm: '確認操作', cancel: '取消', failed: '操作未確認，請重新整理後再試。', success: '操作成功', closed: '未啟用診斷',
        stopping: '同時停止相符的進行中請求', delayed: '未生效', noScope: '選擇範圍',
    },
    en: {
        title: 'Pauses and targeted diagnostics', reload: 'Refresh', user: 'Select user', session: 'Select a running session', all: 'All requests by this user', pause: 'Pause', resume: 'Resume',
        time: 'Pause duration', manual: 'Until resumed', keep: 'Allow requests already sent to finish', empty: 'No active pauses',
        hint: 'Pauses survive restarts and only stop forwarding. A session pause matches that ID only. Resuming never replays a request.',
        debug: 'Temporary diagnostics', key: 'Select API key', start: 'Enable diagnostics', stop: 'Stop', until: 'Until', minute: 'min',
        debugHint: 'Only future requests on this key are traced. Restarting stops collection. Existing logs are retained on expiry.',
        confirm: 'Confirm', cancel: 'Cancel', failed: 'Action not confirmed. Refresh to check before retrying.', success: 'Saved', closed: 'Diagnostics off',
        stopping: 'Also stop matching requests in flight', delayed: 'Not active yet', noScope: 'Select scope',
    },
};
const button = 'min-h-11 max-w-full rounded-xl px-3 text-sm font-medium text-primary hover:bg-muted disabled:opacity-50';
const grantPath = '/api/v1/log/scoped-debug';
const pausePath = '/api/v1/user/pause';
type Action = { path: string; message: string; body: Record<string, unknown> };

// All reads start on disclosure. Avoid retaining a copy of any key material in state.
export function OperatorControls({ keys, locale }: { keys: Pick<APIKey, 'id' | 'name' | 'enabled'>[]; locale: string }) {
    const t = copy[normalizePresetLocale(locale)];
    const [snapshot, setSnapshot] = useState<Snapshot>();
    const [user, setUser] = useState(0);
    const [scope, setScope] = useState('');
    const [keep, setKeep] = useState(true);
    const [minutes, setMinutes] = useState(5);
    const [key, setKey] = useState(0);
    const [ttl, setTTL] = useState(5);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState(false);
    const [saved, setSaved] = useState(false);
    const [confirm, setConfirm] = useState<Action>();
    const change = async (action?: Action) => {
        if (busy) return;
        setBusy(true);
        setError(false);
        setSaved(false);
        setConfirm(undefined);
        try {
            const { apiClient } = await import('@/api/client');
            if (action) {
                const body = { ...action.body };
                if (action.path === pausePath) body.expires_at = minutes ? Math.floor(Date.now() / 1000) + minutes * 60 : 0;
                await apiClient.post(action.path, body);
                setSaved(true);
                setScope('');
            }
            const [users, states, pauses, debug] = await Promise.all([
                apiClient.get<Snapshot['users']>('/api/v1/user/list'),
                apiClient.get<RequestState[]>('/api/v1/log/state-snapshot'),
                apiClient.get<Pause[]>(pausePath + '/list'),
                apiClient.get<Diagnostics>(grantPath),
            ]);
            setSnapshot({
                users: (users ?? []).map(({ id, username }) => ({ id, username })),
                sessions: (states ?? []).filter(row => row.status === 'running' && row.client_session_key)
                    .map(({ user_id, model, client_session_key }) => ({ user_id, model, client_session_key })),
                pauses: pauses ?? [], debug: debug.entries ?? [],
            });
        } catch {
            setError(true);
            setSnapshot(undefined);
        } finally { setBusy(false); }
    };
    const sessions = new Map(snapshot?.sessions.filter(s => s.user_id === user).map(s => [s.client_session_key!, s.model]));
    const name = (id: number) => '#' + id + ' ' + (snapshot?.users.find(u => u.id === id)?.username ?? '');
    const duration = (n: number) => n ? n + ' ' + t.minute : t.manual;
    const scopeLabel = (session?: string) => !session || session === 'user' ? t.all : t.session.replace(/^选择|^選擇|^Select a /, '') + ' · …' + session.slice(-8);
    const expires = (stamp?: number) => stamp ? t.until + ' ' + new Date(stamp * 1000).toLocaleString() : t.manual;
    const choosePause = () => {
        if (!user || (scope !== 'user' && !sessions.has(scope))) return;
        setConfirm({ path: pausePath,
            message: [t.pause, name(user), scopeLabel(scope), duration(minutes), keep ? t.keep : t.stopping].join(' · '),
            body: { user_id: user, scope: scope === 'user' ? 'user' : 'session', session_key: scope === 'user' ? undefined : scope, keep_inflight: keep } });
    };
    return <details className="min-w-0 rounded-3xl border border-border bg-card px-4 sm:px-6" onToggle={e => {
        if (e.currentTarget.open) void change(); else setConfirm(undefined);
    }}>
        <summary className="cursor-pointer py-4 text-sm font-semibold">{t.title}</summary>
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 border-t border-hairline">
            <span role="status" className={error ? 'text-xs text-destructive' : 'text-xs text-muted-foreground'}>{busy ? '…' : error ? t.failed : saved ? t.success : ''}</span>
            <button className={button} type="button" disabled={busy || !!confirm} onClick={() => void change()}>{t.reload}</button>
        </div>
        {snapshot && <fieldset disabled={busy || !!confirm} className="grid min-w-0 gap-5 divide-y divide-hairline pb-4 md:grid-cols-2 md:gap-0 md:divide-x md:divide-y-0 [&_[role=combobox]]:w-full">
            <div className="min-w-0 space-y-2 md:pr-6">
                <h3 className="text-sm font-semibold">{t.pause}</h3>
                <p className="text-xs leading-5 text-muted-foreground">{t.hint}</p>
                <SearchableSelect ariaLabel={t.user} placeholder={t.user} value={user ? String(user) : ''}
                    onValueChange={id => { setUser(Number(id)); setScope(''); }}
                    options={snapshot.users.map(u => ({ value: String(u.id), label: name(u.id) }))} />
                <SearchableSelect ariaLabel={t.session} placeholder={t.noScope} value={scope} disabled={!user}
                    onValueChange={setScope} options={[
                        ...Array.from(sessions, ([id, model]) => ({ value: id, label: model + ' · …' + id.slice(-8) })),
                        { value: 'user', label: t.all },
                    ]} />
                <SearchableSelect ariaLabel={t.time} value={String(minutes)} onValueChange={v => setMinutes(Number(v))}
                    options={[5, 30, 60, 1440, 0].map(n => ({ value: String(n), label: duration(n) }))} />
                <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2">
                    <label className="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" className="size-4 accent-primary" checked={keep} onChange={e => setKeep(e.target.checked)} />{t.keep}</label>
                    <button type="button" className={button + ' bg-primary/10'} onClick={choosePause} disabled={!scope || !snapshot.users.some(u => u.id === user) || !(scope === 'user' || sessions.has(scope))}>{t.pause}</button>
                </div>
                {!snapshot.pauses.length && <p className="text-xs text-muted-foreground">{t.empty}</p>}
                {snapshot.pauses.map(row => <div key={row.id} className="flex items-center justify-between gap-2 border-t border-hairline py-1 text-xs">
                    <span className="min-w-0 leading-5 [overflow-wrap:anywhere]">{name(row.user_id)} · {scopeLabel(row.session_key)}<br />{!row.active && t.delayed + ' · '}{expires(row.expires_at)} · {row.created_by_name}</span>
                    <button type="button" className={button + ' shrink-0'} onClick={() => setConfirm({ path: pausePath + '/resume', message: t.resume + ' · ' + name(row.user_id) + ' · ' + scopeLabel(row.session_key), body: { id: row.id } })}>{t.resume}</button>
                </div>)}
            </div>
            <div className="min-w-0 space-y-2 pt-4 md:pl-6 md:pt-0">
                <h3 className="text-sm font-semibold">{t.debug}</h3>
                <p className="text-xs leading-5 text-muted-foreground">{t.debugHint}</p>
                <SearchableSelect ariaLabel={t.key} placeholder={t.key} value={key ? String(key) : ''} onValueChange={v => setKey(Number(v))}
                    options={keys.filter(k => k.enabled).map(k => ({ value: String(k.id), label: '#' + k.id + ' · ' + k.name }))} />
                <SearchableSelect ariaLabel={t.debug} value={String(ttl)} onValueChange={v => setTTL(Number(v))}
                    options={[5, 15, 30].map(n => ({ value: String(n), label: duration(n) }))} />
                <button type="button" className={button + ' bg-primary/10'} disabled={!keys.some(k => k.enabled && k.id === key)}
                    onClick={() => setConfirm({ path: grantPath + '/enable', message: t.start + ' · Key #' + key + ' · ' + duration(ttl), body: { api_key_id: key, ttl_seconds: ttl * 60 } })}>{t.start}</button>
                {!snapshot.debug.length && <p className="text-xs text-muted-foreground">{t.closed}</p>}
                {snapshot.debug.map(entry => <div key={entry.api_key_id} className="flex items-center justify-between gap-2 border-t border-hairline py-1 text-xs">
                    <span className="min-w-0 leading-5">Key #{entry.api_key_id} · {expires(entry.expires_at)}</span>
                    <button type="button" className={button} onClick={() => setConfirm({ path: grantPath + '/disable', message: t.stop + ' · Key #' + entry.api_key_id, body: { api_key_id: entry.api_key_id } })}>{t.stop}</button>
                </div>)}
            </div>
        </fieldset>}
        {confirm && <div role="group" aria-label={t.confirm} className="flex min-w-0 flex-wrap items-center justify-end gap-2 border-t border-hairline py-3">
            <p className="mr-auto min-w-0 text-sm [overflow-wrap:anywhere]">{confirm.message}</p>
            <button autoFocus className={button} type="button" onClick={() => setConfirm(undefined)}>{t.cancel}</button>
            <button className="min-h-11 rounded-xl bg-primary px-4 text-sm font-medium text-primary-foreground" type="button" onClick={() => void change(confirm)}>{t.confirm}</button>
        </div>}
    </details>;
}
