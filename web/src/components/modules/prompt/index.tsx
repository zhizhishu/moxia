'use client';

import { type Dispatch, type SetStateAction, useEffect, useMemo, useRef, useState } from 'react';
import { ChevronLeft, KeyRound, Loader2, MessageSquareText, GitBranch, Radio } from 'lucide-react';
import type { LucideIcon } from 'lucide-react';
import type { ApiError } from '@/api/types';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { useChannelList } from '@/api/endpoints/channel';
import { useCreatePromptRule, useDeletePromptRule, usePromptRuleList, useReorderPromptRules,
    useTogglePromptRule, useUpdatePromptRule, type PromptRule } from '@/api/endpoints/prompt-rule';
import { useAuthStore } from '@/api/endpoints/user';
import { PageWrapper } from '@/components/common/PageWrapper';
import { toast } from '@/components/common/Toast';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useNavStore } from '../navbar/nav-store';
import { cn } from '@/lib/utils';
import { sortChannelsStable } from './prompt-rows';
import { PromptIdentityBuilder } from './PromptIdentityBuilder';
import { RedTeamLab } from './RedTeamLab';
import { buildIdentityPreset, upsertIdentityPreset, type IdentityPresetMode } from './prompt-identity';
import { RuleList } from './rule-list';
import { RuleEditor, type ChannelOption, type PlanOption } from './rule-editor';
import { MergePreview } from './merge-preview';
import {
    NEW_RULE_KEY,
    type PromptRuleDraftMap,
    acceptRuleDraftSave,
    blankPromptRuleDraft,
    dirtyRuleDraftKeys,
    dropRuleDraft,
    editRuleDraft,
    promptRuleCopyName,
    promptRuleDraftPayload,
    promptRuleFromSaved,
    promptRuleReorderIDs,
    promptRuleValuesEqual,
} from './rule-model';

// 管理员按规则管文字、范围与插入位置，普通用户只看说明；版式是壳标题 + 白卡 + tabs/搜索/新建 + 通栏规则表。

function apiErrorMessage(error: unknown): string | undefined {
    return (error as ApiError | undefined)?.message;
}

function LayerCard({
    icon: Icon,
    title,
    description,
    enabled,
    className,
}: {
    icon: LucideIcon;
    title: string;
    description: string;
    enabled: boolean;
    className?: string;
}) {
    return (
        <div className={cn('min-w-0 rounded-3xl border border-border bg-card p-4', className)}>
            <div className="flex items-start gap-3">
                <div className={cn(
                    'flex size-10 items-center justify-center rounded-2xl border',
                    enabled ? 'border-primary/30 bg-primary/10 text-primary' : 'border-border bg-muted/30 text-muted-foreground'
                )}>
                    <Icon className="size-5" />
                </div>
                <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                        <h3 className="text-sm font-semibold">{title}</h3>
                        <Badge variant={enabled ? 'default' : 'outline'}>{enabled ? '已启用' : '未启用'}</Badge>
                    </div>
                    <p className="mt-1 text-xs leading-5 text-muted-foreground">{description}</p>
                </div>
            </div>
        </div>
    );
}

function UserPromptView() {
    const setActiveItem = useNavStore((state) => state.setActiveItem);

    return (
        <PageWrapper className="h-full min-h-0 min-w-0 max-w-full overflow-hidden overflow-y-auto overscroll-contain space-y-5 rounded-t-3xl pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
            <section className="rounded-3xl border border-border bg-card p-6">
                <div className="flex flex-wrap items-start justify-between gap-4">
                    <div className="max-w-2xl">
                        <div className="mb-3 inline-flex items-center gap-2 rounded-full border border-border bg-muted/30 px-3 py-1 text-xs text-muted-foreground">
                            <MessageSquareText className="size-3.5" />
                            个人侧提示词
                        </div>
                        <h2 className="text-2xl font-bold">提示词由管理员统一管理</h2>
                        <p className="mt-2 text-sm leading-6 text-muted-foreground">
                            你的请求仍然可以自带 system / developer 提示词；管理员用规则决定哪些请求要在前面或后面加提示词，你自带的不会被删。为避免泄露管理策略，普通用户不展示完整覆盖内容。
                        </p>
                    </div>
                    <Button type="button" className="rounded-xl" onClick={() => setActiveItem('key')}>
                        <KeyRound className="size-4" />
                        查看 API Key
                    </Button>
                </div>
            </section>

            <div className="grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                <LayerCard
                    className="col-span-4 md:col-span-4 lg:col-span-4"
                    icon={KeyRound}
                    title="管理员策略"
                    description="管理员按方案、渠道、模型配置规则，命中请求会按位置加系统提示词，不会删掉你自带的。"
                    enabled
                />
                <LayerCard
                    className="col-span-4 md:col-span-4 lg:col-span-4"
                    icon={GitBranch}
                    title="模型路由"
                    description="如果你的 API Key 绑定了不同方案，同一个请求模型可能应用不同的提示词策略。"
                    enabled
                />
                <LayerCard
                    className="col-span-4 md:col-span-4 lg:col-span-4"
                    icon={Radio}
                    title="渠道约束"
                    description="最终转发到不同上游渠道时，渠道级规则排在最外面。"
                    enabled
                />
            </div>
        </PageWrapper>
    );
}

// 全页唯一纵向滚动容器的安全底距：底栏高度（Track A 维护的变量）+ 16px，桌面 md:pb-4。
const BOTTOM_PAD = 'pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4';

type WorkspaceTab = 'rules' | 'preview' | 'redteam';

function PanelBar({ title, hint, onBack }: { title: string; hint: string; onBack: () => void }) {
    return (
        <div className="flex flex-wrap items-center gap-2 px-1">
            <Button type="button" variant="outline" size="sm" className="h-9 shrink-0 rounded-xl px-2 max-sm:min-h-0 max-sm:min-w-0" onClick={onBack}>
                <ChevronLeft className="size-4" />
                返回规则
            </Button>
            <span className="text-sm font-semibold">{title}</span>
            <span className="min-w-0 truncate text-xs text-muted-foreground">{hint}</span>
        </div>
    );
}

/** 管理员工作区：规则表 / 合并预览 / 破甲实验。三个面板都保持挂载，切走不卸载、不丢草稿。 */
function AdminPromptWorkspace() {
    const [tab, setTab] = useState<WorkspaceTab>('rules');
    const [drafts, setDrafts] = useState<PromptRuleDraftMap>({});
    const [selectedKey, setSelectedKey] = useState<string | null>(null);
    const { data: plans = [], isLoading: plansLoading } = useAccessPlanList();
    const { data: channelItems = [], isLoading: channelsLoading } = useChannelList();
    const { data: rules = [], isLoading: rulesLoading } = usePromptRuleList();
    const channels = useMemo(() => sortChannelsStable(channelItems.map((item) => item.raw)), [channelItems]);
    const dirtyCount = dirtyRuleDraftKeys(drafts).length;
    // 规则的任何保存/开关/调顺序都会改变这个串，合并预览靠它重算。
    const rulesVersion = useMemo(
        () => rules.map((rule) => `${rule.id}:${rule.sort}:${rule.enabled}:${rule.text.length}:${rule.updated_at}`).join('|'),
        [rules],
    );
    // 离开页面/关页面前要用的最新脏草稿数：事件回调和卸载清理只认这个 ref。
    const dirtyCountRef = useRef(dirtyCount);
    useEffect(() => {
        dirtyCountRef.current = dirtyCount;
    });

    useEffect(() => {
        const warnBeforeUnload = (event: BeforeUnloadEvent) => {
            if (dirtyCountRef.current <= 0) return;
            event.preventDefault();
            // 兼容旧浏览器：有返回值才会弹确认框。
            event.returnValue = '';
        };
        window.addEventListener('beforeunload', warnBeforeUnload);
        return () => {
            window.removeEventListener('beforeunload', warnBeforeUnload);
            // 切到别的页 / 退出登录会直接卸载本页，草稿没地方存：至少提醒一句。
            if (dirtyCountRef.current > 0) {
                toast.warning(`有 ${dirtyCountRef.current} 条规则的改动没保存，已经随离开丢掉了`);
            }
        };
    }, []);

    const switchTab = (next: WorkspaceTab) => {
        if (next === tab) return;
        if (tab === 'rules' && dirtyCount > 0) {
            toast.warning(`规则页有 ${dirtyCount} 条没保存，改动留在草稿里，回「规则」页保存才生效。`);
        }
        // 切面板时先把编辑弹窗关掉：弹窗盖在面板上，留着会挡住要看的预览/实验。
        setSelectedKey(null);
        setTab(next);
    };

    const tabs: Array<{ value: WorkspaceTab; label: string }> = [
        { value: 'rules', label: '规则' },
        { value: 'preview', label: '合并预览' },
        { value: 'redteam', label: '破甲实验' },
    ];
    // 面板顶上那行用同一个标签表，不另写一份文案。
    const tabLabel = (value: WorkspaceTab) => tabs.find((item) => item.value === value)?.label ?? '';

    const dataLoading = plansLoading || channelsLoading || rulesLoading;

    return (
        <div className="flex h-full min-h-0 min-w-0 max-w-full flex-col overflow-hidden">
            {/* 三个面板常驻挂载：切面板、切条目都不丢未保存草稿。 */}
            <div className="min-h-0 flex-1" hidden={tab !== 'rules'}>
                <AdminRulesView
                    rules={rules}
                    rulesLoading={rulesLoading}
                    dataLoading={dataLoading}
                    drafts={drafts}
                    setDrafts={setDrafts}
                    selectedKey={selectedKey}
                    setSelectedKey={setSelectedKey}
                    onPreview={() => switchTab('preview')}
                    onRedteam={() => switchTab('redteam')}
                />
            </div>
            <div className="min-h-0 flex-1" hidden={tab !== 'preview'}>
                <div className={cn('h-full min-h-0 min-w-0 max-w-full space-y-4 overflow-hidden overflow-y-auto overscroll-contain px-1', BOTTOM_PAD)}>
                    <PanelBar title={tabLabel('preview')} hint="只在本地算：不发上游请求，也不会调用模型。" onBack={() => switchTab('rules')} />
                    <MergePreview plans={plans} channels={channels} loading={dataLoading} rulesVersion={rulesVersion} />
                </div>
            </div>
            <div className="min-h-0 flex-1" hidden={tab !== 'redteam'}>
                <div className={cn('h-full min-h-0 min-w-0 max-w-full space-y-4 overflow-hidden overflow-y-auto overscroll-contain px-1', BOTTOM_PAD)}>
                    <PanelBar title={tabLabel('redteam')} hint="用自己的 Key 打一次真实请求，看管理员提示词有没有守住。" onBack={() => switchTab('rules')} />
                    <RedTeamLab />
                </div>
            </div>
        </div>
    );
}

function AdminRulesView({
    rules,
    rulesLoading,
    dataLoading,
    drafts,
    setDrafts,
    selectedKey,
    setSelectedKey,
    onPreview,
    onRedteam,
}: {
    rules: PromptRule[];
    rulesLoading: boolean;
    dataLoading: boolean;
    drafts: PromptRuleDraftMap;
    setDrafts: Dispatch<SetStateAction<PromptRuleDraftMap>>;
    selectedKey: string | null;
    setSelectedKey: Dispatch<SetStateAction<string | null>>;
    onPreview: () => void;
    onRedteam: () => void;
}) {
    const { data: plans = [] } = useAccessPlanList();
    const { data: channelItems = [] } = useChannelList();
    const create = useCreatePromptRule();
    const update = useUpdatePromptRule();
    const remove = useDeletePromptRule();
    const toggle = useTogglePromptRule();
    const reorder = useReorderPromptRules();
    const channels = useMemo(() => sortChannelsStable(channelItems.map((item) => item.raw)), [channelItems]);

    const [identityMode, setIdentityMode] = useState<IdentityPresetMode>('brand');
    const [identityName, setIdentityName] = useState('Moxia 助手');
    const [identityStyle, setIdentityStyle] = useState('专业、清晰、简洁');
    const identityPreset = useMemo(
        () => buildIdentityPreset({ mode: identityMode, displayName: identityName, style: identityStyle }),
        [identityMode, identityName, identityStyle],
    );

    const planOptions = useMemo<PlanOption[]>(() => plans.map((plan) => ({ id: plan.id, name: plan.display_name || plan.slug })), [plans]);
    const channelOptions = useMemo<ChannelOption[]>(() => channels.map((channel) => ({ id: channel.id, name: channel.name })), [channels]);
    const planNames = useMemo(() => new Map(planOptions.map((plan) => [plan.id, plan.name])), [planOptions]);
    const channelNames = useMemo(() => new Map(channelOptions.map((channel) => [channel.id, channel.name])), [channelOptions]);

    const savedRule = selectedKey && selectedKey !== NEW_RULE_KEY ? rules.find((rule) => String(rule.id) === selectedKey) ?? null : null;
    const draft = selectedKey ? drafts[selectedKey] ?? null : null;
    const dirtyKeys = useMemo(() => new Set(dirtyRuleDraftKeys(drafts)), [drafts]);
    const dirtyCount = dirtyKeys.size;
    const enabledCount = rules.filter((rule) => rule.enabled).length;

    const select = (key: string) => {
        if (key === selectedKey) return;
        const previous = selectedKey ? drafts[selectedKey] : undefined;
        if (previous && !promptRuleValuesEqual(previous.value, previous.baseline)) {
            const name = savedRule?.name ?? '新建规则';
            toast.warning(`「${name}」改了还没保存，改动留在草稿里`);
        }
        setSelectedKey(key);
    };

    const startNew = () => {
        if (selectedKey === NEW_RULE_KEY) return;
        setDrafts((map) => map[NEW_RULE_KEY] ? map : { ...map, [NEW_RULE_KEY]: { value: blankPromptRuleDraft(), baseline: blankPromptRuleDraft() } });
        select(NEW_RULE_KEY);
    };

    const submit = async () => {
        const key = selectedKey;
        if (!key || !draft) return;
        // sort 用服务端当前值：草稿里的 sort 可能已经被上移下移调旧了。
        const serverSort = draft.value.id ? rules.find((rule) => rule.id === draft.value.id)?.sort : undefined;
        const payload = promptRuleDraftPayload(draft.value, serverSort);
        try {
            if (payload.id) {
                await update.mutateAsync({ ...payload, id: payload.id });
                setDrafts((map) => acceptRuleDraftSave(map, key, { ...payload }));
                toast.success(`「${payload.name}」已保存`);
            } else {
                const created = await create.mutateAsync(payload);
                const createdKey = created.id ? String(created.id) : null;
                // 新 id 的草稿一律种上（列表可能还没刷新）：有后改就沿用后改值，否则用这次提交值。
                const saved = { ...payload, id: created.id };
                setDrafts((map) => (map[key] && createdKey && !promptRuleValuesEqual(map[key].value, payload)
                    ? { ...dropRuleDraft(map, key), [createdKey]: { value: { ...map[key].value, id: created.id }, baseline: saved } }
                    : createdKey ? acceptRuleDraftSave(dropRuleDraft(map, key), createdKey, saved) : dropRuleDraft(map, key)));
                // 期间关掉弹窗或切到别的条目就不抢回选择；只有还停在新建草稿上才跟到新 id。
                setSelectedKey((current) => (current === key ? createdKey : current));
                toast.success(`「${created.name || payload.name}」已创建`);
            }
        } catch (error) {
            toast.error('保存失败', { description: apiErrorMessage(error) });
        }
    };

    const removeCurrent = async () => {
        if (!savedRule) return;
        try {
            await remove.mutateAsync(savedRule.id);
            setDrafts((map) => dropRuleDraft(map, String(savedRule.id)));
            setSelectedKey(null);
            toast.success(`「${savedRule.name}」已删除`);
        } catch (error) {
            toast.error('删除失败', { description: apiErrorMessage(error) });
        }
    };

    const copyCurrent = async () => {
        if (!savedRule) return;
        const source = promptRuleFromSaved(savedRule);
        const copy = { ...source, id: undefined, name: promptRuleCopyName(source.name) };
        try {
            const created = await create.mutateAsync(promptRuleDraftPayload(copy));
            toast.success(`已复制为「${copy.name}」，可以继续改`);
            setSelectedKey(created.id ? String(created.id) : null);
        } catch (error) {
            toast.error('复制失败', { description: apiErrorMessage(error) });
        }
    };

    const toggleRule = (rule: PromptRule, enabled: boolean) => {
        const key = String(rule.id);
        const state = drafts[key];
        if (state && !promptRuleValuesEqual(state.value, state.baseline)) {
            toast.warning(`「${rule.name}」有未保存的草稿，先保存再开关`);
            return;
        }
        toggle.mutateAsync({ id: rule.id, enabled })
            .then(() => {
                // 服务端已经改过了：草稿里的 enabled 要跟上，否则弹窗里再保存会把开关开/关回去。
                // 只动 enabled，其它字段（包括保存后又打的字）原样保留。
                setDrafts((map) => {
                    const entry = map[key];
                    if (!entry) return map;
                    return {
                        ...map,
                        [key]: { value: { ...entry.value, enabled }, baseline: { ...entry.baseline, enabled } },
                    };
                });
                toast.success(enabled ? `「${rule.name}」已启用` : `「${rule.name}」已关闭`);
            })
            .catch((error) => toast.error('开关失败', { description: apiErrorMessage(error) }));
    };

    /** 同一类规则里上移/下移一条：提交全量顺序，换完把已保存的草稿基线刷成新顺序。 */
    const moveRule = (rule: PromptRule, direction: 'up' | 'down') => {
        const ids = promptRuleReorderIDs(rules, rule.id, direction);
        if (!ids) return;
        reorder.mutateAsync({ ids })
            .then(() => {
                // 只丢掉「没改动」的草稿，让它们的基线重新取服务端的新 sort；脏草稿留着不动。
                setDrafts((map) => {
                    const next: PromptRuleDraftMap = {};
                    for (const [key, state] of Object.entries(map)) {
                        if (key === NEW_RULE_KEY || !promptRuleValuesEqual(state.value, state.baseline)) next[key] = state;
                    }
                    return next;
                });
                toast.success(`「${rule.name}」已${direction === 'up' ? '往前' : '往后'}挪`);
            })
            .catch((error) => toast.error('调顺序失败', { description: apiErrorMessage(error) }));
    };

    /** 品牌模板落到「全局那条」：范围全开的那条规则；一条都没有就落进新建草稿。 */
    const applyIdentityToGlobalRule = () => {
        if (!identityPreset.trim()) {
            toast.warning('先填助手名称，才会生成可插入的模板');
            return;
        }
        const globalish = rules.find((rule) => rule.plan_mode === 'all' && rule.channel_mode === 'all' && rule.model_mode === 'all');
        const key = globalish ? String(globalish.id) : NEW_RULE_KEY;
        const baseText = globalish
            ? (drafts[key]?.value.text ?? globalish.text)
            : (drafts[NEW_RULE_KEY]?.value.text ?? '');
        let nextText: string;
        try {
            nextText = upsertIdentityPreset(baseText, identityPreset);
        } catch (error) {
            toast.error('未修改草稿', { description: apiErrorMessage(error) ?? String(error) });
            return;
        }
        setDrafts((map) => {
            const baselineDraft = globalish ? promptRuleFromSaved(globalish) : (map[NEW_RULE_KEY]?.baseline ?? blankPromptRuleDraft());
            return editRuleDraft(map, key, baselineDraft, (value) => ({ ...value, text: nextText, enabled: true }));
        });
        setSelectedKey(key);
        toast.success(globalish ? `已填入「${globalish.name}」草稿，核对范围后点保存` : '已填入新建规则草稿，起个名字再保存');
    };

    return (
        <PageWrapper className={cn('h-full min-h-0 min-w-0 max-w-full space-y-3 overflow-hidden overflow-y-auto overscroll-contain rounded-t-3xl px-1', BOTTOM_PAD)}>
            {/* ① 一句话：这一页在干什么 + 现在有多少条 */}
            <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
                <p className="min-w-0 flex-1 px-1 text-sm text-muted-foreground">
                    按方案、渠道、模型给请求加系统提示词。命中后按「放在前面 / 后面」拼进 system 消息，请求自带的提示词不会被删。点任意一行改这一条。
                </p>
                <span className="shrink-0 text-xs text-muted-foreground">{rules.length} 条规则 · {enabledCount} 条启用</span>
            </div>

            {dirtyCount > 0 ? (
                <p className="rounded-xl border border-amber-500/30 bg-amber-500/5 px-3 py-2 text-sm">
                    有 {dirtyCount} 条规则的改动还没保存；在页内切面板、换条不会丢，离开这个页面前记得先点「保存」。
                </p>
            ) : null}

            {/* ②③④ 一张白卡：顶行（tabs｜搜索｜按钮）+ 通栏表格 + 底部一句话 */}
            {dataLoading && !rulesLoading ? (
                <section className="flex justify-center rounded-3xl border border-border bg-card py-16 text-muted-foreground">
                    <Loader2 className="size-5 animate-spin" />
                </section>
            ) : (
                <RuleList
                    rules={rules}
                    loading={rulesLoading}
                    selectedKey={selectedKey}
                    togglePendingId={toggle.isPending ? toggle.variables?.id ?? null : null}
                    dirtyKeys={dirtyKeys}
                    onSelect={select}
                    onNew={startNew}
                    onToggle={toggleRule}
                    onMove={moveRule}
                    reorderPending={reorder.isPending}
                    onPreview={onPreview}
                    onRedteam={onRedteam}
                    planNames={planNames}
                    channelNames={channelNames}
                />
            )}

            {/* 编辑弹窗：只有选中某一条（或新建）时才挂载，关掉即丢草稿态之外的临时输入。 */}
            {selectedKey ? (
                <RuleEditor
                    key={selectedKey}
                    saved={savedRule}
                    draft={draft}
                    saving={update.isPending || create.isPending}
                    copying={create.isPending && Boolean(savedRule)}
                    deleting={remove.isPending}
                    plans={planOptions}
                    channels={channelOptions}
                    planNames={planNames}
                    channelNames={channelNames}
                    savedRules={rules}
                    identityPreset={identityPreset}
                    identitySlot={!savedRule ? (
                        <div className="mb-4">
                            {/* 快速模板（原页顶那块「品牌助手设置」）只在新建时出现，编辑已有规则时不再一键覆盖。 */}
                            <PromptIdentityBuilder
                                mode={identityMode}
                                onModeChange={setIdentityMode}
                                displayName={identityName}
                                onDisplayNameChange={setIdentityName}
                                style={identityStyle}
                                onStyleChange={setIdentityStyle}
                                preview={identityPreset}
                                onApplyGlobal={applyIdentityToGlobalRule}
                            />
                        </div>
                    ) : null}
                    onChange={(mutate) => {
                        if (!selectedKey) return;
                        setDrafts((map) => editRuleDraft(map, selectedKey, savedRule ?? blankPromptRuleDraft(), mutate));
                    }}
                    onSave={() => void submit()}
                    onDelete={() => void removeCurrent()}
                    onCopy={() => void copyCurrent()}
                    onClose={() => setSelectedKey(null)}
                    onJumpToPreview={onPreview}
                />
            ) : null}
        </PageWrapper>
    );
}

export function PromptManagement() {
    const role = useAuthStore((state) => state.user?.role);
    return role === 'admin' ? <AdminPromptWorkspace /> : <UserPromptView />;
}
