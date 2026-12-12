'use client';

/** 手动词 + 自定义正则是同一个检测器 M 的两份清单：草稿从服务端值起步，保存时整串写回 redact_custom_rules（"" = 无规则）。
 *  校验口径对齐后端 ParseRedactCustomRules，但服务端仍是唯一裁决，这里只挡住注定被拒的提交。 */

import { useMemo, useState } from 'react';
import { useLocale, useTranslations } from 'next-intl';
import { ListChecks, Plus, Trash2, X } from 'lucide-react';
import { INTENT_ROW, IntentActions } from '../../ui/intent-actions';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Surface } from '@/components/ui/surface';
import { Switch } from '@/components/ui/switch';
import { useSetSetting, useSettingList, SettingKey } from '@/api/endpoints/setting';
import { getApiErrorMessage } from '@/api/error-message';
import { toast } from '@/components/common/Toast';
import { ALL_REDACT_FLAGS, resolveFlags } from './flags';

type CustomRule = { id: string; name: string; pattern: string; enabled: boolean };
type CustomRulesDraft = { words: string[]; rules: CustomRule[] };

/** 后端上限（ParseRedactCustomRules 的客户端镜像，只做提示）。 */
const WORD_MAX = 200;
const WORD_MIN_CHARS = 2, WORD_MAX_CHARS = 256, WORD_RESERVED = '{{Redact:';
const RULE_MAX = 50, RULE_NAME_MAX = 64, PATTERN_MAX_BYTES = 512;
const MIN_MATCH_CHARS = 3, RULE_ID = /^[A-Za-z0-9_-]{1,64}$/;

const ZH = {
    title: '自定义脱敏', wordsLabel: '手动词', wordsAdd: '添加', wordsPlaceholder: '输入后回车，或粘贴多行',
    wordsRemove: (word: string) => `移除 ${word}`, wordsFull: `手动词最多 ${WORD_MAX} 条`,
    wordBadLength: (min: number, max: number) => `每个词 ${min}–${max} 个字符`, wordReserved: `词语里不能出现 ${WORD_RESERVED}`,
    rulesLabel: '自定义正则', ruleAdd: '添加规则', ruleName: '规则名', ruleEnabled: '启用这条规则', ruleDelete: '删除这条规则',
    ruleNameTooLong: (max: number) => `规则名最多 ${max} 个字符`,
    rulePattern: '正则模式', rulePatternPlaceholder: '例如：token[_-][A-Za-z0-9]{8,}',
    ruleEmpty: '模式为空', ruleTooLong: (bytes: number) => `模式 ${bytes} 字节，超过 ${PATTERN_MAX_BYTES} 字节上限`,
    ruleSyntax: '正则语法错误', ruleUnsupported: (token: string) => `不支持 ${token}，请换一种写法`,
    ruleEmptyMatch: '正则不能匹配空文本',
    ruleShortMatch: (min: number) => `最短只匹配 ${min} 个字符，至少要 ${MIN_MATCH_CHARS} 个`,
    ruleNested: '请把重复的量词改成一层', rulesFull: `自定义正则最多 ${RULE_MAX} 条`,
    save: '保存', discard: '撤销修改', broken: '原规则读取失败，保存将覆盖原规则。',
    manualOff: '默认未开启 M，跟随默认设置的渠道不会使用这些规则。',
};

type Copy = typeof ZH;

const HANT: Copy = {
    title: '自訂脫敏', wordsLabel: '手動詞', wordsAdd: '新增', wordsPlaceholder: '輸入後按 Enter，或貼上多行',
    wordsRemove: (word) => `移除 ${word}`, wordsFull: `手動詞最多 ${WORD_MAX} 條`,
    wordBadLength: (min, max) => `每個詞 ${min}–${max} 個字元`, wordReserved: `詞語裡不可出現 ${WORD_RESERVED}`,
    rulesLabel: '自訂正則', ruleAdd: '新增規則', ruleName: '規則名稱', ruleEnabled: '啟用這條規則', ruleDelete: '刪除這條規則',
    ruleNameTooLong: (max) => `規則名稱最多 ${max} 個字元`,
    rulePattern: '正則模式', rulePatternPlaceholder: '例如：token[_-][A-Za-z0-9]{8,}',
    ruleEmpty: '模式為空', ruleTooLong: (bytes) => `模式 ${bytes} 位元組，超過 ${PATTERN_MAX_BYTES} 位元組上限`,
    ruleSyntax: '正則語法錯誤', ruleUnsupported: (token) => `不支援 ${token}，請換一種寫法`,
    ruleEmptyMatch: '正則不能匹配空文字',
    ruleShortMatch: (min) => `最短只匹配 ${min} 個字元，至少要 ${MIN_MATCH_CHARS} 個`,
    ruleNested: '請把重複的量詞改成一層', rulesFull: `自訂正則最多 ${RULE_MAX} 條`,
    save: '儲存', discard: '放棄修改', broken: '原規則讀取失敗，儲存將覆蓋原規則。',
    manualOff: '預設未開啟 M，沿用預設設定的渠道不會使用這些規則。',
};

const EN: Copy = {
    title: 'Custom redaction', wordsLabel: 'Keywords', wordsAdd: 'Add',
    wordsPlaceholder: 'Type a word and press Enter; multi-line paste works', wordsRemove: (word) => `Remove ${word}`,
    wordsFull: `At most ${WORD_MAX} manual words`, wordBadLength: (min, max) => `Each word needs ${min}–${max} characters`,
    wordReserved: `Words cannot contain ${WORD_RESERVED}`,
    rulesLabel: 'Custom regex', ruleAdd: 'Add rule', ruleName: 'Rule name', ruleEnabled: 'Enable this rule', ruleDelete: 'Delete this rule',
    ruleNameTooLong: (max) => `Rule name is limited to ${max} characters`,
    rulePattern: 'Pattern', rulePatternPlaceholder: 'e.g. token[_-][A-Za-z0-9]{8,}',
    ruleEmpty: 'Pattern is empty', ruleTooLong: (bytes) => `Pattern is ${bytes} bytes, over the ${PATTERN_MAX_BYTES}-byte limit`,
    ruleSyntax: 'Regex syntax error', ruleUnsupported: (token) => `Rewrite the unsupported expression: ${token}`,
    ruleEmptyMatch: 'The pattern must not match empty text',
    ruleShortMatch: (min) => `Shortest match is ${min} characters; at least ${MIN_MATCH_CHARS} required`,
    ruleNested: 'Avoid nested repetition', rulesFull: `At most ${RULE_MAX} rules`,
    save: 'Save', discard: 'Discard', broken: 'Could not load the rules. Saving will replace them.',
    manualOff: 'M is off. Channels using the defaults won’t apply these rules.',
};

/** provider 给的是 zh-Hans / zh-Hant / en（见 provider/locale.tsx）；未知标签按简中，不空屏。 */
function copyFor(locale: string): Copy {
    const tag = (locale ?? '').toLowerCase();
    if (tag === 'en') return EN;
    return tag.startsWith('zh-hant') || tag === 'zh_hant' || tag === 'zh-tw' || tag === 'zh-hk' ? HANT : ZH;
}

const runeLength = (value: string): number => Array.from(value).length;
const utf8Bytes = (value: string): number => new TextEncoder().encode(value).length;
const isRecord = (value: unknown): value is Record<string, unknown> =>
    typeof value === 'object' && value !== null && !Array.isArray(value);

/** 规则 id 只在本机生成（后端只认 ^[A-Za-z0-9_-]{1,64}$；改名改 name，不改 id）。 */
function newRuleId(taken: ReadonlySet<string>): string {
    let id = '';
    do { id = `rule-${Math.random().toString(36).slice(2, 10)}`; } while (taken.has(id));
    return id;
}

/** 存储值 → 草稿。坏 JSON / 坏形状一律「空草稿 + broken」：不猜、不自动保存。 */
function parseCustomRules(raw: string): { draft: CustomRulesDraft; broken: boolean } {
    const text = (raw ?? '').trim();
    const empty = { draft: { words: [], rules: [] } as CustomRulesDraft, broken: false };
    if (text === '') return empty;
    const broken = { draft: empty.draft, broken: true };
    let parsed: unknown;
    try { parsed = JSON.parse(text); } catch { return broken; }
    if (!isRecord(parsed)) return broken;
    const list = (value: unknown) => (value === undefined ? [] : Array.isArray(value) ? value : null);
    const words = list(parsed.manual_words), entries = list(parsed.regex_rules);
    if (words === null || entries === null || words.some((word) => typeof word !== 'string' || word.trim() === '')) return broken;
    const taken = new Set<string>();
    const rules: CustomRule[] = [];
    for (const entry of entries) {
        if (!isRecord(entry) || typeof entry.pattern !== 'string') return broken;
        // 空 id / 重复 id 在库里就是脏数据：这里只保证 React key 唯一，保存时才落库。
        const ok = typeof entry.id === 'string' && RULE_ID.test(entry.id) && !taken.has(entry.id);
        const id = ok ? (entry.id as string) : newRuleId(taken);
        taken.add(id);
        rules.push({ id, name: typeof entry.name === 'string' ? entry.name : '', pattern: entry.pattern, enabled: entry.enabled === true });
    }
    return { draft: { words: words as string[], rules }, broken: false };
}

/** 草稿 → 存储值：两个列表都空就存 ""（后端语义 = 无规则）。 */
function serializeCustomRules(draft: CustomRulesDraft): string {
    if (draft.words.length === 0 && draft.rules.length === 0) return '';
    const regexRules = draft.rules.map(({ id, name, pattern, enabled }) => ({ id, name, pattern, enabled }));
    return JSON.stringify({ manual_words: draft.words, regex_rules: regexRules });
}

/** 追加词语：先 trim 再判长度/占位符；重复的静默去重（重复词已经在芯片里看得见）。 */
function addWords(words: readonly string[], tokens: readonly string[]): { words: string[]; reject: 'wordsFull' | 'wordBadLength' | 'wordReserved' | null } {
    const next = [...words];
    for (const token of tokens) {
        const size = runeLength(token);
        if (next.length >= WORD_MAX) return { words: next, reject: 'wordsFull' };
        if (size < WORD_MIN_CHARS || size > WORD_MAX_CHARS) return { words: next, reject: 'wordBadLength' };
        if (token.includes(WORD_RESERVED)) return { words: next, reject: 'wordReserved' };
        if (!next.includes(token)) next.push(token);
    }
    return { words: next, reject: null };
}

/** 后端只接受 JS/RE2 公共子集：把越界写法挑出来做本地提示（服务端仍会再验一次）。 */
function firstUnsupportedToken(pattern: string): string | null {
    if (pattern.includes('\u0000')) return '\\0';
    const posix = /\[:[a-z]+:\]/.exec(pattern);
    if (posix) return posix[0];
    for (let i = 0; i < pattern.length; i += 1) {
        const ch = pattern[i];
        if (ch === '\\') {
            const next = pattern[i + 1] ?? '';
            if (/[0-9]/.test(next) || (next !== '' && 'AzZQEpPC'.includes(next))) return `\\${next}`;
            if (next === 'x' && pattern[i + 2] === '{') return '\\x{';
            i += 1;
        } else if (ch === '[') {
            while (i < pattern.length && pattern[i] !== ']') i += pattern[i] === '\\' ? 2 : 1;
        } else if (ch === '(' && pattern[i + 1] === '?' && pattern[i + 2] !== ':') {
            // (?i) / (?<name>) / 环视：( 后只允许 (?: 这一种分组。
            return pattern.slice(i, i + 3);
        }
    }
    return null;
}

/**
 * 最小可能匹配长度：星号/问号/^ $/空宽断言计 0，{n,m} 计 n 次，交替取最短分支。
 * 与后端 regexp/syntax 口径同向（够用即可，服务端才是最终裁决）。
 */
function minimumMatchLength(pattern: string): number {
    let i = 0;
    function atom(): number {
        const ch = pattern[i];
        let base = 1;
        if (ch === '(') {
            i += pattern[i + 1] === '?' ? 3 : 1; // 只可能是 (?:，其余已在上面的语法扫描里挑掉
            base = alt();
            if (pattern[i] === ')') i += 1;
        } else if (ch === '[') {
            i += pattern[i + 1] === '^' ? 2 : 1;
            while (i < pattern.length && pattern[i] !== ']') i += pattern[i] === '\\' ? 2 : 1;
            i += 1;
        } else if (ch === '\\') {
            base = pattern[i + 1] === 'b' || pattern[i + 1] === 'B' ? 0 : 1;
            i += 2;
        } else {
            base = ch === '^' || ch === '$' ? 0 : 1;
            i += 1;
        }
        const q = pattern[i];
        if (q === '*' || q === '?' || q === '+') {
            i += pattern[i + 1] === '?' ? 2 : 1;
            return q === '+' ? base : 0;
        }
        const repeat = q === '{' ? /^\{(\d+)(?:,\d*)?\}(\?)?/.exec(pattern.slice(i)) : null;
        if (repeat === null) return base;
        i += repeat[0].length;
        return base * Number(repeat[1]);
    }
    function alt(): number {
        let min = Number.POSITIVE_INFINITY, sum = 0;
        while (i < pattern.length && pattern[i] !== ')') {
            if (pattern[i] === '|') {
                i += 1;
                min = Math.min(min, sum);
                sum = 0;
                continue;
            }
            sum += atom();
        }
        return Math.min(min, sum);
    }
    return alt();
}

/** 形如 (a+)+ / (?:\w+\s?)+ / (.*)* 的嵌套无界量词：后端星高 > 1 即拒。 */
function hasNestedQuantifier(pattern: string): boolean {
    const plain = pattern.replace(/\\./g, '');
    for (let at = plain.indexOf('('); at >= 0; at = plain.indexOf('(', at + 1)) {
        const close = plain.indexOf(')', at), body = close < 0 ? '' : plain.slice(at + 1, close);
        if (/[*+]|\{\d+,/.test(body) && /^(?:[*+]|\{\d+,)/.test(plain.slice(close + 1).replace(/^\)+/, ''))) return true;
    }
    return false;
}

/** 一条规则的模式能不能保存：返回 null 才算合格。 */
function patternIssue(pattern: string, copy: Copy): string | null {
    if (pattern.trim() === '') return copy.ruleEmpty;
    const bytes = utf8Bytes(pattern);
    if (bytes > PATTERN_MAX_BYTES) return copy.ruleTooLong(bytes);
    const token = firstUnsupportedToken(pattern);
    if (token !== null) return copy.ruleUnsupported(token);
    let re: RegExp;
    try { re = new RegExp(pattern, 'g'); } catch { return copy.ruleSyntax; }
    if (re.test('')) return copy.ruleEmptyMatch;
    const min = minimumMatchLength(pattern);
    if (min < MIN_MATCH_CHARS) return copy.ruleShortMatch(min);
    return hasNestedQuantifier(pattern) ? copy.ruleNested : null;
}

/** 保存前的整体校验：任一条不合格就拦住保存（别把注定被服务端 400 的内容发出去）。 */
function draftIsValid(draft: CustomRulesDraft, copy: Copy): boolean {
    const unique = (ids: readonly string[]) => new Set(ids).size === ids.length;
    if (draft.words.length > WORD_MAX || draft.rules.length > RULE_MAX || !unique(draft.words) || !unique(draft.rules.map((r) => r.id))) return false;
    for (const word of draft.words) {
        const size = runeLength(word);
        if (size < WORD_MIN_CHARS || size > WORD_MAX_CHARS) return false;
        if (word.includes(WORD_RESERVED) || word.trim() !== word) return false;
    }
    return draft.rules.every((rule) => runeLength(rule.name) <= RULE_NAME_MAX && patternIssue(rule.pattern, copy) === null);
}

function RuleRow({ rule, copy, onPatch, onRemove }: {
    rule: CustomRule; copy: Copy; onPatch: (patch: Partial<CustomRule>) => void; onRemove: () => void;
}) {
    const issue = patternIssue(rule.pattern, copy);
    const nameTooLong = runeLength(rule.name) > RULE_NAME_MAX;
    return (
        <li className={`${INTENT_ROW} min-w-0`}>
            <div className="flex min-w-0 items-center gap-2">
                <Input value={rule.name} onChange={(event) => onPatch({ name: event.target.value })} maxLength={RULE_NAME_MAX}
                    className="min-w-0 flex-1" placeholder={copy.ruleName} aria-label={copy.ruleName} aria-invalid={nameTooLong} />
                <Switch checked={rule.enabled} onCheckedChange={(enabled) => onPatch({ enabled })} aria-label={copy.ruleEnabled} />
                <IntentActions>
                    <Button type="button" variant="ghost" size="icon" onClick={onRemove} aria-label={copy.ruleDelete}>
                        <Trash2 className="size-4" aria-hidden="true" />
                    </Button>
                </IntentActions>
            </div>
            <Input value={rule.pattern} onChange={(event) => onPatch({ pattern: event.target.value })} className="mt-2 font-mono"
                placeholder={copy.rulePatternPlaceholder} aria-label={copy.rulePattern} aria-invalid={issue !== null}
                spellCheck={false} autoComplete="off" />
            {nameTooLong || issue !== null ? <p role="alert" className="mt-2 text-xs leading-5 text-amber-600 dark:text-amber-400">{nameTooLong ? copy.ruleNameTooLong(RULE_NAME_MAX) : issue}</p> : null}
        </li>
    );
}

export function CustomRulesCard() {
    const t = useTranslations('redact');
    const copy = copyFor(useLocale());
    const { data: settings, isSuccess: settingsLoaded } = useSettingList();
    const setSetting = useSetSetting();

    const valueOf = (key: string, fallback: string) => settings?.find((s) => s.key === key)?.value ?? fallback;
    const storedRaw = valueOf(SettingKey.RedactCustomRules, '');
    const parsed = useMemo(() => parseCustomRules(storedRaw), [storedRaw]);
    const baselineValue = serializeCustomRules(parsed.draft);

    // 草稿从服务端值起步：服务端变了（首帧、后台刷新、保存回写）而草稿没被动过就跟着同步；
    // 已经改过的草稿留着不动——后台刷新不许悄悄盖掉用户的编辑。
    const [draft, setDraft] = useState<CustomRulesDraft>(parsed.draft);
    const [baseline, setBaseline] = useState(baselineValue);
    if (baseline !== baselineValue) {
        const pristine = serializeCustomRules(draft) === baseline;
        setBaseline(baselineValue);
        if (pristine) setDraft(parsed.draft);
    }
    const [wordInput, setWordInput] = useState('');
    const [wordMessage, setWordMessage] = useState<string | null>(null);

    const draftValue = serializeCustomRules(draft);
    // 存储值解析不了（broken）也算 dirty：显式保存一次才能用当前内容把它覆盖掉。
    const dirty = draftValue !== baseline || parsed.broken;
    const valid = draftIsValid(draft, copy);
    const saving = setSetting.isPending || !settingsLoaded;
    const saveLabel = setSetting.isPending ? t('toast.saving') : setSetting.isError ? t('toast.retrySave') : copy.save;
    const manualEnabled = resolveFlags(valueOf(SettingKey.RedactDefaultFlags, ALL_REDACT_FLAGS)).includes('M');

    const commitWords = (raw: string) => {
        const tokens = raw.split(/\r?\n/).map((line) => line.trim()).filter((line) => line !== '');
        if (tokens.length === 0) return;
        const { words, reject } = addWords(draft.words, tokens);
        setDraft((current) => ({ ...current, words }));
        setWordInput('');
        setWordMessage(reject === null ? null : reject === 'wordsFull' ? copy.wordsFull
            : reject === 'wordReserved' ? copy.wordReserved : copy.wordBadLength(WORD_MIN_CHARS, WORD_MAX_CHARS));
    };
    const removeWord = (word: string) => setDraft((current) => ({ ...current, words: current.words.filter((item) => item !== word) }));
    const patchRule = (id: string, patch: Partial<CustomRule>) =>
        setDraft((current) => ({ ...current, rules: current.rules.map((rule) => (rule.id === id ? { ...rule, ...patch } : rule)) }));
    const addRule = () => setDraft((current) => current.rules.length >= RULE_MAX ? current
        : { ...current, rules: [...current.rules, { id: newRuleId(new Set(current.rules.map((rule) => rule.id))), name: '', pattern: '', enabled: true }] });
    const removeRule = (id: string) => setDraft((current) => ({ ...current, rules: current.rules.filter((rule) => rule.id !== id) }));

    const save = () => {
        if (!dirty || !valid || !settingsLoaded) return;
        const onError = (error: unknown) => toast.error(t('toast.saveFailed'), { description: getApiErrorMessage(error) });
        setSetting.mutate({ key: SettingKey.RedactCustomRules, value: draftValue }, { onSuccess: () => toast.success(t('toast.saved')), onError });
    };

    return (
        <Surface>
            <div className="flex min-w-0 items-center gap-3">
                <ListChecks className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{copy.title}</h2>
            </div>
            {parsed.broken ? <p role="alert" className="mt-6 min-w-0 text-xs leading-5 break-words text-amber-700 dark:text-amber-400">{copy.broken}</p> : null}

            <div className="mt-6 min-w-0">
                <p className="text-xs font-medium text-muted-foreground">{copy.wordsLabel} <span className="ml-1 tabular-nums">{draft.words.length}/{WORD_MAX}</span></p>
                {draft.words.length > 0 ? (
                    <ul className="mt-2 flex min-w-0 flex-wrap gap-2">
                        {draft.words.map((word) => (
                            <li key={word} className="max-w-full min-w-0">
                                <span className="inline-flex max-w-full min-w-0 items-center gap-1 rounded-full bg-muted pr-1 pl-3 text-xs text-foreground">
                                    <span className="min-w-0 truncate" title={word}>{word}</span>
                                    <button type="button" aria-label={copy.wordsRemove(word)} onClick={() => removeWord(word)}
                                        className="inline-flex size-8 shrink-0 items-center justify-center rounded-full text-muted-foreground outline-none transition-colors hover:bg-background hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50">
                                        <X className="size-3.5" aria-hidden="true" />
                                    </button>
                                </span>
                            </li>
                        ))}
                    </ul>
                ) : null}
                <div className="mt-2 flex min-w-0 flex-col gap-2 sm:flex-row">
                    <Input value={wordInput} className="min-w-0 flex-1" placeholder={copy.wordsPlaceholder}
                        aria-label={copy.wordsLabel} aria-invalid={wordMessage !== null}
                        onChange={(event) => { setWordInput(event.target.value); setWordMessage(null); }}
                        onKeyDown={(event) => { if (event.key === 'Enter') { event.preventDefault(); commitWords(wordInput); } }}
                        onPaste={(event) => {
                            const text = event.clipboardData.getData('text');
                            if (/[\r\n]/.test(text)) { event.preventDefault(); commitWords(text); } // 多行粘贴直接拆词
                        }} />
                    <Button type="button" variant="outline" className="shrink-0" onClick={() => commitWords(wordInput)}
                        disabled={wordInput.trim() === ''}>
                        <Plus className="size-4" aria-hidden="true" />
                        {copy.wordsAdd}
                    </Button>
                </div>
                {wordMessage ? <p role="alert" className="mt-2 text-xs leading-5 text-amber-600 dark:text-amber-400">{wordMessage}</p> : null}
            </div>

            <div className="mt-6 min-w-0">
                <p className="text-xs font-medium text-muted-foreground">{copy.rulesLabel} <span className="ml-1 tabular-nums">{draft.rules.length}/{RULE_MAX}</span></p>
                {draft.rules.length > 0 ? (
                    <ul className="mt-2 space-y-4">
                        {draft.rules.map((rule) => (
                            <RuleRow key={rule.id} rule={rule} copy={copy} onPatch={(patch) => patchRule(rule.id, patch)}
                                onRemove={() => removeRule(rule.id)} />
                        ))}
                    </ul>
                ) : null}
                <div className="mt-4 flex min-w-0 flex-wrap items-center gap-2">
                    <Button type="button" variant="outline" size="sm" onClick={addRule} disabled={draft.rules.length >= RULE_MAX}>
                        <Plus className="size-4" aria-hidden="true" />
                        {copy.ruleAdd}
                    </Button>
                    {draft.rules.length >= RULE_MAX ? <span className="text-xs leading-5 text-amber-600 dark:text-amber-400">{copy.rulesFull}</span> : null}
                </div>
            </div>

            {dirty ? (
                <div className="mt-6 flex min-w-0 flex-wrap items-center gap-2">
                    <Button type="button" onClick={save} disabled={!valid || saving} aria-busy={setSetting.isPending}>
                        <span data-slot="state-stack">
                            <span key={saveLabel} data-state-label="">{saveLabel}</span>
                            <span aria-hidden="true" data-ghost={copy.save} />
                            <span aria-hidden="true" data-ghost={t('toast.saving')} />
                            <span aria-hidden="true" data-ghost={t('toast.retrySave')} />
                        </span>
                    </Button>
                    <Button type="button" variant="outline" onClick={() => setDraft(parsed.draft)} disabled={saving}>{copy.discard}</Button>
                </div>
            ) : null}
            {manualEnabled ? null : <p className="mt-4 min-w-0 max-w-full break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">{copy.manualOff}</p>}
        </Surface>
    );
}
