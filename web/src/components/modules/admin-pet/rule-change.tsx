'use client';

import { useEffect, useRef, useState } from 'react';
import { apiClient } from '@/api/client';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { PET_BASE } from './assistant';

type Rule = {
    id: string; name: string; instructions: string; enabled: boolean; action: string;
    threshold: number; scope: string; previous_instructions?: string;
};
type RuleList = { revision: string; rules: Rule[] };
type Applied = { revision: string; change_id: number; rule_id: string };
const field = 'min-h-24 w-full rounded-lg border bg-background p-2 text-base md:text-sm [field-sizing:content]';

export function RuleChange({ reply }: { reply?: string }) {
    const [list, setList] = useState<RuleList>();
    const [version, reload] = useState(0);
    const [loading, setLoading] = useState(true);
    const [ruleID, select] = useState('');
    const [draft, setDraft] = useState('');
    const [confirmed, confirm] = useState(false);
    const [saving, setSaving] = useState(false);
    const [stale, setStale] = useState(false);
    const [notice, setNotice] = useState('');
    const excerpt = useRef<HTMLTextAreaElement>(null);
    const password = useRef<HTMLInputElement>(null);
    const rule = list?.rules.find(item => item.id === ruleID);
    const previous = rule?.previous_instructions;
    const invalid = Array.from(draft.trim()).length > 4000 || draft.includes('\0');
    const changed = !!rule && !invalid && !!draft.trim() && draft.trim() !== rule.instructions.trim();

    useEffect(() => {
        const request = new AbortController();
        setLoading(true);
        apiClient.get<RuleList>(PET_BASE + '/rules', undefined, { signal: request.signal }).then(data => {
            if (request.signal.aborted) return;
            setList({ revision: data.revision, rules: data.rules ?? [] });
            setStale(false);
        }).catch(() => {
            if (request.signal.aborted) return;
            setNotice('未能读取最新规则。');
            setStale(true);
        }).finally(() => {
            if (!request.signal.aborted) setLoading(false);
        });
        return () => request.abort();
    }, [version]);

    function revise(text: string) {
        setDraft(text);
        confirm(false);
        setNotice('');
        if (password.current) password.current.value = '';
    }
    function takeExcerpt() {
        const source = excerpt.current;
        if (!source) return;
        const text = source.value.slice(source.selectionStart, source.selectionEnd).trim();
        if (!text || text === source.value.trim()) {
            setNotice('请在答复里选中一部分作为草稿。');
            return;
        }
        revise(text);
    }
    async function apply() {
        const input = password.current;
        if (!list || !rule || !changed || !confirmed || !input || loading || stale || saving) return;
        if (!input.value) { input.reportValidity(); return; }
        const secret = input.value;
        input.value = '';
        confirm(false);
        setSaving(true);
        setNotice('');
        try {
            await apiClient.post<Applied>(PET_BASE + '/rule/apply', {
                revision: list.revision, rule_id: rule.id, instructions: draft.trim(), password: secret, confirm: true,
            });
            window.dispatchEvent(new Event('moxia:audit-saved'));
            select('');
            setDraft('');
            setNotice('规则说明已更新。');
            setList(undefined);
            reload(n => n + 1);
        } catch (error) {
            const { status, code } = error as { status?: number; code?: number };
            if ((status ?? code) === 409) {
                setStale(true);
                setNotice('规则已变化，草稿已保留。请重新加载，对照最新原文后再确认。');
            } else setNotice('未能确认保存结果，请核对权限、密码和规则内容。');
        } finally {
            setSaving(false);
        }
    }

    return <div className="min-w-0 shrink-0 space-y-2 px-4 pb-4 text-sm [overflow-wrap:anywhere]">
        {loading && <p role="status">正在读取规则…</p>}
        {!loading && !stale && list && <SearchableSelect ariaLabel="选择要修订的规则" className="min-h-11 w-full"
            disabled={saving || !list.rules.length} value={ruleID} placeholder={list.rules.length ? '选择要修订的规则' : '暂无规则'}
            options={list.rules.map(item => ({ value: item.id, label: item.name, keywords: item.id + ' ' + item.scope }))}
            onValueChange={id => {
                const next = list.rules.find(item => item.id === id);
                if (!next || id === ruleID) return;
                select(id); revise(next.instructions);
            }} />}
        {ruleID && <fieldset disabled={saving || loading || stale} className="min-w-0 space-y-2">
            {rule ? <>
                <p className="break-words font-medium">{rule.name} · 范围：{rule.scope}</p>
                <p className="text-muted-foreground">{rule.enabled ? '启用' : '停用'} · {rule.action === 'block' ? '拦截' : '告警'} · 阈值 {rule.threshold}</p>
                <h4 className="font-medium">原文</h4>
                <p className="whitespace-pre-wrap break-words">{rule.instructions}</p>
                {previous && <Button type="button" variant="link" className="px-0" onClick={() => revise(previous)}>用上次说明替换草稿</Button>}
                {reply && <details>
                    <summary className="min-h-11 cursor-pointer py-3 text-primary">从最近答复摘取建议</summary>
                    <textarea ref={excerpt} readOnly value={reply} rows={5} aria-label="选取部分答复" className={field} />
                    <Button type="button" variant="link" className="px-0" onClick={takeExcerpt}>用选中文字替换草稿</Button>
                </details>}
            </> : <p>该规则已不存在，请先复制保留的草稿。</p>}
            <label className="block space-y-2">拟更改的说明
                <textarea className={field} value={draft} rows={5} onChange={e => revise(e.target.value)} />
            </label>
            {invalid && <p role="alert" className="text-destructive">说明不得超过 4000 字或包含空字符。</p>}
            {rule && <>
                <label className="flex min-h-11 items-center gap-2">
                    <input type="checkbox" checked={confirmed} disabled={!changed} onChange={e => confirm(e.target.checked)} />
                    <span>确认只修改这条规则的说明<strong className="block">{rule.name || rule.id} · {rule.scope}</strong></span>
                </label>
                {confirmed && <label className="block space-y-2">当前密码
                    <Input ref={password} type="password" required autoComplete="off" className="min-h-11" />
                </label>}
                <Button type="button" disabled={!confirmed || !changed} onClick={apply}
                    className="min-h-11 w-full">{saving ? '正在保存…' : '保存规则说明'}</Button>
            </>}
        </fieldset>}
        {notice && <p role="status">{notice}</p>}
        {stale && !loading && <Button type="button" variant="outline" onClick={() => {
            setNotice(''); reload(n => n + 1);
        }}>重新加载规则</Button>}
    </div>;
}
