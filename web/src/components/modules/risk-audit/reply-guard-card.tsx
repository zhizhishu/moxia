'use client';

import { useState, type ReactNode } from 'react';
import { useLocale } from 'next-intl';
import { Check, Pencil, Plus, Sparkles, Trash2, X } from 'lucide-react';
import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import type { ReplyGuardConfig, ReplyGuardRule } from '@/api/endpoints/request-audit-reply-guard';
import { Switch } from '@/components/ui/switch';
import { HelpTip, btn, btnDanger, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { INTENT_ROW, IntentActions } from '../../ui/intent-actions';
import { Card, CardBody, Field, inputCls } from './risk-fields';
import {
    DEFAULT_REPLY_GUARD_MESSAGE,
    REPLY_GUARD_LIMITS,
    addVipBrandMoatRule,
    blankReplyGuardRule,
    formatPatternLines,
    hasVipBrandMoatRule,
    parsePatternLines,
    replyGuardOf,
    replyGuardProblem,
    replyGuardRuleProblem,
    removeReplyGuardRule,
    upsertReplyGuardRule,
    withReplyGuard,
    type ReplyGuardProblem,
} from './reply-guard-draft';

// 生成中途实时刹停（reply guard）的独立配置卡：自包含（三语文案写在本文件，不动语言包），
// 只依赖页面草稿 config + onUpdate 两个入口，主线程在 index.tsx 里一行 JSX 挂上去即可。
// 数据通路：读 config.reply_guard（replyGuardOf 兜脏值），写回时 withReplyGuard 保留其他键；
// 开关类立即 onUpdate，文本类失焦/点保存才写。前端只做早失败提示，最终判官是后端 ParseConfig。

type Locale = 'zh-hans' | 'zh-hant' | 'en';

/** next-intl 给的是 zh-Hans / zh-Hant / en：未知语言回英文（页面语言包没有这组键，卡片自带三语）。 */
function localeOf(raw: string): Locale {
    const tag = (raw ?? '').trim().toLowerCase().replace(/_/g, '-');
    if (tag.startsWith('zh-hant') || tag === 'zh-tw' || tag === 'zh-hk') return 'zh-hant';
    if (tag.startsWith('zh')) return 'zh-hans';
    return 'en';
}

type Copy = {
    title: string;
    tip: string;
    master: string;
    reasoning: string;
    message: string;
    messageOverflow: string;
    addVip: string;
    vipAdded: string;
    newRule: string;
    empty: string;
    summary: (keywords: number, regexes: number) => string;
    caseSensitiveTag: string;
    reasoningTag: string;
    switchRule: (name: string, enabled: boolean) => string;
    editRule: (name: string) => string;
    deleteRule: (name: string) => string;
    deleteConfirm: string;
    name: string;
    namePlaceholder: string;
    ruleId: string;
    ruleIdPlaceholder: string;
    keywords: string;
    keywordsPlaceholder: string;
    regexes: string;
    regexesPlaceholder: string;
    caseSensitive: string;
    ruleReasoning: string;
    save: string;
    cancel: string;
    problems: Record<ReplyGuardProblem, string>;
};

const COPY: Record<Locale, Copy> = {
    'zh-hans': {
        title: '生成中途实时刹停',
        tip: '本地词条 / 正则零卡顿扫描输出，命中即断流并提示，只扣留最后十几个字；与发送前审查共用总开关与范围。',
        master: '生成中途实时刹停（零卡顿本地词条/正则）',
        reasoning: '同时检测思考链（thinking / reasoning）',
        message: '刹停提示文案', messageOverflow: '提示文案最多 500 字，未保存',
        addVip: '加入 VIP 底模防漏词兜底预设', vipAdded: '已加入 VIP 底模防漏词兜底', newRule: '新建规则',
        empty: '还没有规则：先新建一条，或加入 VIP 底模防漏词兜底。',
        summary: (keywords, regexes) => `${keywords} 个关键词 · ${regexes} 条正则`,
        caseSensitiveTag: '区分大小写', reasoningTag: '扫思考链',
        switchRule: (name, enabled) => `${enabled ? '停用' : '启用'}规则：${name}`,
        editRule: (name) => `编辑规则：${name}`, deleteRule: (name) => `删除规则：${name}`, deleteConfirm: '确认删除',
        name: '名称', namePlaceholder: '例如：竞品自述', ruleId: '规则 ID', ruleIdPlaceholder: '唯一 ID，例如 rg1',
        keywords: '关键词（一行一个）', keywordsPlaceholder: '每行一个关键词',
        regexes: '正则（一行一个）', regexesPlaceholder: '每行一条正则（Go RE2）',
        caseSensitive: '区分大小写', ruleReasoning: '扫思考链', save: '保存', cancel: '取消',
        problems: {
            needId: '规则 ID 不能为空', dupId: '规则 ID 与其他规则重复', tooManyRules: '最多 100 条规则',
            tooManyPatterns: '单条规则最多 200 个关键词 + 正则', keywordTooLong: '单个关键词最多 128 个字',
            regexTooLong: '单条正则最多 1024 字节', badRegex: '正则写法有误（括号 / 字符类没闭合，或重复次数超过 1000）',
            unsupportedRegex: '正则用了 RE2 不支持的语法（前瞻、反向引用、原子组、条件组）',
            messageTooLong: '提示文案最多 500 个字',
        },
    },
    'zh-hant': {
        title: '生成中途即時剎停',
        tip: '本地詞條 / 正則零卡頓掃描輸出，命中即斷流並提示，只扣留最後十幾個字；與傳送前審查共用總開關與範圍。',
        master: '生成中途即時剎停（零卡頓本地詞條/正則）',
        reasoning: '同時檢測思考鏈（thinking / reasoning）',
        message: '剎停提示文案', messageOverflow: '提示文案最多 500 字，未儲存',
        addVip: '加入 VIP 底模防漏詞兜底預設', vipAdded: '已加入 VIP 底模防漏詞兜底', newRule: '新建規則',
        empty: '還沒有規則：先新建一條，或加入 VIP 底模防漏詞兜底。',
        summary: (keywords, regexes) => `${keywords} 個關鍵詞 · ${regexes} 條正則`,
        caseSensitiveTag: '區分大小寫', reasoningTag: '掃思考鏈',
        switchRule: (name, enabled) => `${enabled ? '停用' : '啟用'}規則：${name}`,
        editRule: (name) => `編輯規則：${name}`, deleteRule: (name) => `刪除規則：${name}`, deleteConfirm: '確認刪除',
        name: '名稱', namePlaceholder: '例如：競品自述', ruleId: '規則 ID', ruleIdPlaceholder: '唯一 ID，例如 rg1',
        keywords: '關鍵詞（一行一個）', keywordsPlaceholder: '每行一個關鍵詞',
        regexes: '正則（一行一個）', regexesPlaceholder: '每行一條正則（Go RE2）',
        caseSensitive: '區分大小寫', ruleReasoning: '掃思考鏈', save: '儲存', cancel: '取消',
        problems: {
            needId: '規則 ID 不能為空', dupId: '規則 ID 與其他規則重複', tooManyRules: '最多 100 條規則',
            tooManyPatterns: '單條規則最多 200 個關鍵詞 + 正則', keywordTooLong: '單個關鍵詞最多 128 個字',
            regexTooLong: '單條正則最多 1024 位元組', badRegex: '正則寫法有誤（括號 / 字元類沒閉合，或重複次數超過 1000）',
            unsupportedRegex: '正則用了 RE2 不支援的語法（前瞻、反向參照、原子組、條件組）',
            messageTooLong: '提示文案最多 500 個字',
        },
    },
    en: {
        title: 'Stop generation mid-stream',
        tip: 'Scans streamed output with local keywords / regexes, no latency: a hit cuts the stream and shows the notice, holding back only the last few characters. Shares the master switch and scope with pre-send review.',
        master: 'Stop generation mid-stream (local keywords / regexes, no latency)',
        reasoning: 'Also check the thinking stream (thinking / reasoning)',
        message: 'Stop notice', messageOverflow: 'The notice is over 500 characters; not saved',
        addVip: 'Add the VIP base-model leak guard preset', vipAdded: 'VIP base-model leak guard added', newRule: 'New rule',
        empty: 'No rules yet — create one, or add the VIP base-model leak guard.',
        summary: (keywords, regexes) => `${keywords} keywords · ${regexes} regexes`,
        caseSensitiveTag: 'case-sensitive', reasoningTag: 'thinking',
        switchRule: (name, enabled) => `${enabled ? 'Disable' : 'Enable'} rule: ${name}`,
        editRule: (name) => `Edit rule: ${name}`, deleteRule: (name) => `Delete rule: ${name}`, deleteConfirm: 'Confirm delete',
        name: 'Name', namePlaceholder: 'e.g. competitor self-claim', ruleId: 'Rule ID', ruleIdPlaceholder: 'Unique ID, e.g. rg1',
        keywords: 'Keywords (one per line)', keywordsPlaceholder: 'One keyword per line',
        regexes: 'Regexes (one per line)', regexesPlaceholder: 'One Go RE2 regex per line',
        caseSensitive: 'Case-sensitive', ruleReasoning: 'Check thinking', save: 'Save', cancel: 'Cancel',
        problems: {
            needId: 'Rule ID is required', dupId: 'Rule ID duplicates another rule', tooManyRules: 'At most 100 rules',
            tooManyPatterns: 'At most 200 keywords + regexes per rule', keywordTooLong: 'A keyword may be at most 128 characters',
            regexTooLong: 'A regex may be at most 1024 bytes', badRegex: 'Invalid regex (unclosed group / class, or repeat count over 1000)',
            unsupportedRegex: 'Unsupported RE2 syntax (lookaround, backreference, atomic or conditional group)',
            messageTooLong: 'The notice may be at most 500 characters',
        },
    },
};

const textareaCls = 'w-full min-w-0 rounded-xl border border-border bg-background px-4 py-2 text-sm leading-6 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-60';

/** 行内编辑的暂存：ID / 名称 / 两个文本域存原文（边打边拆分会吞掉换行），保存时才拆成词条。 */
type RuleDraft = {
    /** 打开编辑时那条规则的原 ID（新建为 null）：换 ID 也算改同一条，查重只看别人。 */
    originalId: string | null;
    id: string;
    name: string;
    keywords: string;
    regexes: string;
    caseSensitive: boolean;
    checkReasoning: boolean;
    enabled: boolean;
};

/** 行摘要：n 个关键词 · n 条正则（+ 区分大小写 / 扫思考链）。 */
function summaryOf(rule: ReplyGuardRule, copy: Copy): string {
    const parts = [copy.summary(rule.keywords.length, rule.regexes.length)];
    if (rule.case_sensitive) parts.push(copy.caseSensitiveTag);
    if (rule.check_reasoning) parts.push(copy.reasoningTag);
    return parts.join(' · ');
}

export type ReplyGuardCardProps = {
    /** 页面草稿 state.draft。 */
    config: RequestAuditConfig;
    /** 直接传 state.saveConfig（保存 + toast）。 */
    onUpdate: (next: RequestAuditConfig) => unknown;
    /** 保存中 state.setSetting.isPending。 */
    disabled?: boolean;
};

export function ReplyGuardCard({ config, onUpdate, disabled = false }: ReplyGuardCardProps) {
    const copy = COPY[localeOf(useLocale())];
    const guard = replyGuardOf(config);
    const [editing, setEditing] = useState<RuleDraft | null>(null);
    const [confirmId, setConfirmId] = useState<string | null>(null);
    // 提示文案存原文：失焦且有变化才保存，超长只提示不写（与 risk-fields 的 NumberField 同一套写法）。
    const [messageText, setMessageText] = useState(guard.message);
    const [seenMessage, setSeenMessage] = useState(guard.message);
    if (guard.message !== seenMessage) {
        setSeenMessage(guard.message);
        setMessageText(guard.message);
    }
    // 已存配置的整体问题：坏了就说清原因（后端 ParseConfig 会整份拒，前端不假装存成功）。
    const guardProblem = replyGuardProblem(guard);
    const vipAdded = hasVipBrandMoatRule(guard);

    const commit = (next: ReplyGuardConfig): boolean => {
        if (replyGuardProblem(next)) return false;
        // onUpdate 就是页面的 saveConfig：它被自己的保存闸门拦下时返回 false，这里如实转达（别关编辑器假装存好了）。
        return onUpdate(withReplyGuard(config, next)) !== false;
    };
    // 到上限就不再让加：新建/加预设都会把规则数顶到 101，后端会整份拒（这里先说清，别让人点了没反应）。
    const ruleLimitReached = guard.rules.length >= REPLY_GUARD_LIMITS.rules;
    const messageTooLong = Array.from(messageText.trim()).length > REPLY_GUARD_LIMITS.messageRunes;
    const commitMessage = () => {
        const text = messageText.trim();
        if (Array.from(text).length > REPLY_GUARD_LIMITS.messageRunes) return;
        if (text === guard.message.trim()) {
            setMessageText(guard.message);
            return;
        }
        commit({ ...guard, message: text });
    };
    const startEdit = (rule: ReplyGuardRule, originalId: string | null) => {
        setEditing({
            originalId, id: rule.id, name: rule.name, keywords: formatPatternLines(rule.keywords), regexes: formatPatternLines(rule.regexes),
            caseSensitive: rule.case_sensitive, checkReasoning: rule.check_reasoning, enabled: rule.enabled,
        });
        setConfirmId(null);
    };
    const toggleRule = (rule: ReplyGuardRule, enabled: boolean) => {
        const key = rule.id.trim();
        commit({ ...guard, rules: guard.rules.map((item) => (item.id.trim() === key ? { ...item, enabled } : item)) });
    };
    const deleteRule = (rule: ReplyGuardRule) => {
        const key = rule.id.trim();
        if (confirmId !== key) {
            setConfirmId(key);
            return;
        }
        setConfirmId(null);
        commit(removeReplyGuardRule(guard, key));
    };
    // 编辑中这条规则的体检：拿其他规则做 ID 查重（换 ID 也算同一条，排除原 ID 那条）。
    const originalId = editing ? editing.originalId : null;
    const editingOthers = guard.rules.filter((item) => originalId === null || item.id.trim() !== originalId.trim());
    const draftRule: ReplyGuardRule | null = editing === null ? null : {
        id: editing.id.trim(), name: editing.name.trim(), enabled: editing.enabled,
        keywords: parsePatternLines(editing.keywords), regexes: parsePatternLines(editing.regexes),
        case_sensitive: editing.caseSensitive, check_reasoning: editing.checkReasoning,
    };
    const editingProblem = draftRule ? replyGuardRuleProblem(draftRule, editingOthers) : null;
    const saveEdit = () => {
        if (!editing || !draftRule || editingProblem) return;
        const latestExisting = editing.originalId !== null
            ? guard.rules.find((item) => item.id.trim() === editing.originalId?.trim())
            : undefined;
        const toSave = latestExisting ? { ...draftRule, enabled: latestExisting.enabled } : draftRule;
        if (commit(upsertReplyGuardRule(guard, toSave, editing.originalId ?? undefined))) setEditing(null);
    };

    const renderEditor = (draft: RuleDraft): ReactNode => (
        <div className="min-w-0 max-w-full">
            <div className="grid min-w-0 max-w-full grid-cols-1 gap-4 md:grid-cols-2">
                <Field label={copy.name}>
                    <input value={draft.name} onChange={(event) => setEditing({ ...draft, name: event.target.value })}
                        placeholder={copy.namePlaceholder} aria-label={copy.name} disabled={disabled}
                        className={cn(inputCls, 'disabled:opacity-60')} />
                </Field>
                <Field label={copy.ruleId}>
                    <input value={draft.id} onChange={(event) => setEditing({ ...draft, id: event.target.value })}
                        placeholder={copy.ruleIdPlaceholder} aria-label={copy.ruleId} disabled={disabled}
                        className={cn(inputCls, 'font-mono disabled:opacity-60')} />
                </Field>
            </div>
            <div className="mt-4 grid min-w-0 max-w-full grid-cols-1 gap-4 md:grid-cols-2">
                <Field label={copy.keywords}>
                    <textarea value={draft.keywords} onChange={(event) => setEditing({ ...draft, keywords: event.target.value })}
                        placeholder={copy.keywordsPlaceholder} aria-label={copy.keywords} disabled={disabled}
                        className={cn(textareaCls, 'min-h-24')} />
                </Field>
                <Field label={copy.regexes}>
                    <textarea value={draft.regexes} onChange={(event) => setEditing({ ...draft, regexes: event.target.value })}
                        placeholder={copy.regexesPlaceholder} aria-label={copy.regexes} disabled={disabled}
                        className={cn(textareaCls, 'min-h-24 font-mono')} />
                </Field>
            </div>
            <div className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-6">
                <span className="flex min-w-0 items-center gap-2">
                    <span className="min-w-0 break-words text-xs leading-5 text-muted-foreground">{copy.caseSensitive}</span>
                    <Switch checked={draft.caseSensitive} onCheckedChange={(caseSensitive) => setEditing({ ...draft, caseSensitive })}
                        disabled={disabled} aria-label={copy.caseSensitive} />
                </span>
                <span className="flex min-w-0 items-center gap-2">
                    <span className="min-w-0 break-words text-xs leading-5 text-muted-foreground">{copy.ruleReasoning}</span>
                    <Switch checked={draft.checkReasoning} onCheckedChange={(checkReasoning) => setEditing({ ...draft, checkReasoning })}
                        disabled={disabled} aria-label={copy.ruleReasoning} />
                </span>
            </div>
            {editingProblem ? (
                <p role="status" className="mt-4 min-w-0 max-w-full break-words text-xs leading-5 text-destructive">{copy.problems[editingProblem]}</p>
            ) : null}
            <div className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                <button type="button" className={cn(btnPrimary, 'h-9 max-sm:min-h-11')} disabled={disabled || editingProblem !== null} onClick={saveEdit}>
                    <Check className="size-4 shrink-0" aria-hidden="true" />
                    <span className="min-w-0 truncate">{copy.save}</span>
                </button>
                <button type="button" className={cn(btn, 'h-9 max-sm:min-h-11')} disabled={disabled} onClick={() => setEditing(null)}>
                    <X className="size-4 shrink-0" aria-hidden="true" />
                    <span className="min-w-0 truncate">{copy.cancel}</span>
                </button>
            </div>
        </div>
    );

    return (
        <div className="min-w-0 max-w-full">
            <Card title={copy.title} actions={<HelpTip content={copy.tip} />}>
                <CardBody>
                    <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-4">
                        <span className="min-w-0 break-words text-sm font-medium leading-5">{copy.master}</span>
                        <Switch checked={guard.enabled} onCheckedChange={(enabled) => commit({ ...guard, enabled })}
                            disabled={disabled} aria-label={copy.master} />
                    </div>
                    <div className="mt-4 flex min-w-0 max-w-full flex-wrap items-center justify-between gap-4">
                        <span className="min-w-0 break-words text-sm leading-5 text-muted-foreground">{copy.reasoning}</span>
                        <Switch checked={guard.check_reasoning} onCheckedChange={(check_reasoning) => commit({ ...guard, check_reasoning })}
                            disabled={disabled} aria-label={copy.reasoning} />
                    </div>
                    <div className="mt-6">
                        <Field label={copy.message}>
                            <input value={messageText} onChange={(event) => setMessageText(event.target.value)} onBlur={commitMessage}
                                onKeyDown={(event) => { if (event.key === 'Enter') event.currentTarget.blur(); }}
                                placeholder={DEFAULT_REPLY_GUARD_MESSAGE} aria-label={copy.message} disabled={disabled}
                                className={cn(inputCls, 'disabled:opacity-60')} />
                        </Field>
                        {messageTooLong ? (
                            <p role="status" className="mt-2 min-w-0 max-w-full break-words text-xs leading-5 text-destructive">{copy.messageOverflow}</p>
                        ) : null}
                    </div>
                    <div className="mt-6 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                        <button type="button" className={cn(btn, 'h-9 max-sm:min-h-11')} disabled={disabled || vipAdded || ruleLimitReached}
                            onClick={() => commit(addVipBrandMoatRule(guard))}>
                            <Sparkles className="size-4 shrink-0" aria-hidden="true" />
                            <span className="min-w-0 truncate">{vipAdded ? copy.vipAdded : copy.addVip}</span>
                        </button>
                        <button type="button" className={cn(btnPrimary, 'h-9 max-sm:min-h-11')} disabled={disabled || ruleLimitReached}
                            onClick={() => startEdit(blankReplyGuardRule(guard.rules), null)}>
                            <Plus className="size-4 shrink-0" aria-hidden="true" />
                            <span className="min-w-0 truncate">{copy.newRule}</span>
                        </button>
                    </div>
                    {ruleLimitReached && !guardProblem ? (
                        <p role="status" className="mt-2 min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground">{copy.problems.tooManyRules}</p>
                    ) : null}
                    {guardProblem ? (
                        <p role="alert" className="mt-4 min-w-0 max-w-full break-words text-xs leading-5 text-destructive">
                            {guardProblem.ruleId ? `${guardProblem.ruleId} · ${copy.problems[guardProblem.problem]}` : copy.problems[guardProblem.problem]}
                        </p>
                    ) : null}
                    <ul className="mt-6 min-w-0 max-w-full divide-y divide-hairline">
                        {guard.rules.length === 0 && !editing ? <li className="py-4 text-sm text-muted-foreground">{copy.empty}</li> : null}
                        {guard.rules.map((rule) => {
                            const name = rule.name || rule.id;
                            return (
                                <li key={rule.id} className={cn(INTENT_ROW, 'flex min-w-0 max-w-full flex-col gap-4 py-4')}>
                                    <div className="flex min-w-0 max-w-full items-start gap-4">
                                        <div className="min-w-0 flex-1">
                                            <div className="min-w-0 break-words text-sm font-semibold leading-5" title={name}>{name}</div>
                                            <div className="min-w-0 break-words text-xs leading-5 text-muted-foreground">{summaryOf(rule, copy)}</div>
                                        </div>
                                        <Switch checked={rule.enabled} onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                            disabled={disabled} aria-label={copy.switchRule(name, rule.enabled)} />
                                        <IntentActions>
                                            <button type="button" className={cn(btn, 'size-8 justify-center px-0 max-sm:size-11')} disabled={disabled}
                                                aria-label={copy.editRule(name)} title={copy.editRule(name)} onClick={() => startEdit(rule, rule.id)}>
                                                <Pencil className="size-4 shrink-0" aria-hidden="true" />
                                            </button>
                                            {confirmId === rule.id.trim() ? (
                                                <button type="button" className={cn(btnDanger, 'h-8 px-2 text-xs max-sm:min-h-11')}
                                                    disabled={disabled} aria-label={copy.deleteRule(name)} onClick={() => deleteRule(rule)}>
                                                    <span className="min-w-0 truncate">{copy.deleteConfirm}</span>
                                                </button>
                                            ) : (
                                                <button type="button" className={cn(btn, 'size-8 justify-center px-0 max-sm:size-11')} disabled={disabled}
                                                    aria-label={copy.deleteRule(name)} title={copy.deleteRule(name)} onClick={() => deleteRule(rule)}>
                                                    <Trash2 className="size-4 shrink-0" aria-hidden="true" />
                                                </button>
                                            )}
                                        </IntentActions>
                                    </div>
                                    {editing && editing.originalId === rule.id ? renderEditor(editing) : null}
                                </li>
                            );
                        })}
                        {editing && editing.originalId === null ? <li className="min-w-0 max-w-full py-4">{renderEditor(editing)}</li> : null}
                    </ul>
                </CardBody>
            </Card>
        </div>
    );
}
