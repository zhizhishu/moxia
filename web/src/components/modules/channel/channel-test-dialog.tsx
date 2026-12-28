'use client';

import { Fingerprint, Loader2, Lock, Play, RotateCw } from 'lucide-react';
import { ChannelType, type Channel } from '@/api/endpoints/channel';
import type { EndpointIdentity } from '@/api/endpoints/model';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { cn } from '@/lib/utils';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { MODEL_TEST_ENDPOINT_LABELS, modelTestEndpointsForChannel, type ModelTestEndpoint } from '@/lib/channel-test';
import {
    SHAPE_CLASS,
    SHAPE_LABEL,
    renderChannelTestMismatchPanel,
    renderChannelTestResultTable,
    renderChannelTestSummaryTable,
} from './channel-test-results';
import { ChannelAttemptHistory } from './channel-attempt-history';
import { MAX_REPEAT, useChannelTestDialogState } from './useChannelTestDialogState';

const pillClass = (selected: boolean) =>
    cn(
        'nodrag min-h-8 max-sm:min-h-9 rounded-full border px-2 py-1 text-xs font-medium transition-colors',
        selected
            ? 'border-primary/50 bg-primary/15 text-primary'
            : 'border-border/70 bg-background/60 text-muted-foreground hover:bg-muted',
    );

// 模型胶囊里是**长单 token**（vendor/verylongprefix…/omni-moderation-latest）：flex-wrap
// 只能把整颗按钮换行、断不了词，所以模型按钮单独补上宽度上限 + 可断词 + 左对齐，
// 保证 390px 下不溢出也不裁字；端点胶囊是短英文标签，保持原样。
const modelPillClass = (selected: boolean) =>
    cn(pillClass(selected), 'min-w-0 max-w-full whitespace-normal break-all text-left');

function AdvancedChannelTestDialog({
    channel,
    open,
    onOpenChange,
}: {
    channel: Channel;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}) {
    const {
        defaultEndpoint, endpoints, setEndpoints, selectedEndpoints, toggleEndpoint,
        allModels, models, setModels, filteredModels, allFilteredSelected, toggleModel, toggleAllModels,
        filter, setFilter, streamLock, streamTest, setStreamTest,
        imageSize, setImageSize, imageQuality, setImageQuality,
        identityQuery, identity, selectedShapes, repeatInput, setRepeatInput, repeat,
        mismatches, plan, testing, runTest, summaryRows, resultRows,
        enabledKeys, keyChoice, setKeyChoice, keysValid, testKeys,
    } = useChannelTestDialogState(channel, open);

    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <DialogContent className="flex max-h-[92dvh] w-[calc(100vw-1rem)] max-w-4xl flex-col gap-0 overflow-hidden rounded-3xl p-0 sm:max-w-4xl">
                <DialogHeader className="border-b border-border/70 px-5 py-4">
                    <DialogTitle className="flex min-w-0 items-center gap-2">
                        <span className="shrink-0">测试渠道</span>
                        <span className="min-w-0 truncate font-mono text-sm text-muted-foreground">#{channel.id} · {channel.name}</span>
                    </DialogTitle>
                </DialogHeader>

                <div className="min-h-0 min-w-0 space-y-4 overflow-y-auto overscroll-contain px-4 py-4 sm:px-6 sm:py-5">
                    {/* 端点多选 */}
                    <div className="space-y-1.5">
                        <div className="text-xs font-bold tracking-[0.14em] text-muted-foreground">测试接口（多选）</div>
                        <p className="text-xs text-muted-foreground">选择这次要访问的上游接口，不会修改渠道配置。</p>
                        <p className="text-xs text-muted-foreground">当前渠道类型：{MODEL_TEST_ENDPOINT_LABELS[defaultEndpoint]}</p>
                        <div className="flex flex-wrap gap-2">
                            {modelTestEndpointsForChannel(channel.type).map((e) => (
                                <button key={e.value} type="button" data-compact="true" className={pillClass(endpoints.has(e.value))} aria-pressed={endpoints.has(e.value)} disabled={testing} onClick={() => toggleEndpoint(e.value)}>
                                    {e.label}
                                </button>
                            ))}
                        </div>
                        {streamLock.includesImage && (
                            <p className="text-xs text-amber-700 dark:text-amber-400">会真实生成1张图片并消耗额度；当前只测生成，不测图片编辑。多模型或重复测试会按请求次数生成。</p>
                        )}
                        {channel.type === ChannelType.CustomOpenAIChat && (
                            <p className="text-xs text-muted-foreground">
                                Custom 用配置里的完整网址原样发送；选其它接口时走同源标准路径，不会改动渠道配置。
                                {streamLock.includesImage && '图片测试使用同源 /v1/images/generations。'}
                            </p>
                        )}
                        {/* 一句话说清该勾哪个接口：审查 / 决策 / 向量各有自己的端点。勾错只会在
                            上游被拒（运行键上方的提示会点名模型并提供一键改选），路由本身不改。 */}
                        <p className="min-w-0 break-words text-xs leading-snug text-muted-foreground">
                            提示：审查模型（omni-moderation-*）请选 OpenAI Moderation（/v1/moderations），决策模型请选 OpenAI Decisions（/v1/decisions），向量模型请选 Embeddings（/v1/embeddings）；测哪个接口由你勾选决定。
                        </p>
                    </div>

                    {/* 只读身份：使用渠道配置的 profile（按实际会发请求的端点算） */}
                    {selectedEndpoints.length > 0 && (
                        <div className="space-y-1.5">
                            <div className="flex flex-wrap items-center gap-2 text-xs font-bold tracking-[0.14em] text-muted-foreground">
                                <Fingerprint className="size-3.5" />身份 / SHAPE
                                <span className="inline-flex items-center gap-1 rounded-full bg-muted px-1.5 py-0.5 text-[10px] font-medium tracking-normal text-muted-foreground">
                                    <Lock className="size-2.5" />渠道真实 profile · 不可覆盖
                                </span>
                            </div>
                            <div className="space-y-1 rounded-xl border border-border/60 bg-muted/10 p-2">
                                {identityQuery.isLoading ? (
                                    <span className="text-xs text-muted-foreground">解析身份中…</span>
                                ) : identity ? (
                                    <>
                                        {(['codex', 'claude', 'generic'] as const)
                                            .filter((k) => selectedShapes.has(k))
                                            .map((k) => {
                                                const ep: EndpointIdentity = identity[k];
                                                return (
                                                    <div key={k} className="flex min-w-0 items-center gap-2">
                                                        <span className={cn('shrink-0 rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold', SHAPE_CLASS[k])}>{SHAPE_LABEL[k]}</span>
                                                        <span className="min-w-0 flex-1 truncate font-mono text-[10.5px] text-muted-foreground" title={ep.detail ? `${ep.user_agent}\n${ep.detail}` : ep.user_agent}>
                                                            {ep.user_agent || '(默认)'}
                                                        </span>
                                                    </div>
                                                );
                                            })}
                                        <div className="pt-0.5 text-[10.5px] text-muted-foreground">
                                            使用渠道配置的上游身份{identity.profile_name && <> · profile <span className="font-mono text-foreground">{identity.profile_name}</span></>}；CLI 身份随所选接口变化
                                        </div>
                                    </>
                                ) : (
                                    <span className="text-xs text-muted-foreground">身份解析失败，测试仍按渠道真实 profile 进行</span>
                                )}
                            </div>
                        </div>
                    )}

                    {streamLock.includesImage && (
                        <div className="space-y-2">
                            <div className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0">
                            <div className="space-y-1">
                                <label htmlFor={`channel-test-size-${channel.id}`} className="text-xs text-muted-foreground">图片尺寸</label>
                                <Select value={imageSize} onValueChange={setImageSize} disabled={testing}>
                                    <SelectTrigger id={`channel-test-size-${channel.id}`} className="h-8 rounded-xl text-xs"><SelectValue /></SelectTrigger>
                                    <SelectContent>
                                        <SelectItem value="default">默认（1024 × 1024）</SelectItem>
                                        {['1024x1024', '1536x1024', '1024x1536', '1792x1024', '1024x1792'].map((value) => (
                                            <SelectItem key={value} value={value}>{value}</SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                            </div>
                            <div className="space-y-1">
                                <label htmlFor={`channel-test-quality-${channel.id}`} className="text-xs text-muted-foreground">分辨率 / 质量</label>
                                <Select value={imageQuality} onValueChange={setImageQuality} disabled={testing}>
                                    <SelectTrigger id={`channel-test-quality-${channel.id}`} className="h-8 rounded-xl text-xs"><SelectValue /></SelectTrigger>
                                    <SelectContent>
                                        <SelectItem value="default">上游默认（不指定）</SelectItem>
                                        {['1K', '2K', '4K', 'low', 'medium', 'high', 'standard', 'hd'].map((value) => (
                                            <SelectItem key={value} value={value}>{value}</SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                            </div>
                        </div>
                            <p className="text-xs text-muted-foreground">仅用于本次图片测试；不同模型支持的尺寸和质量可能不同。</p>
                        </div>
                    )}

                    {/* 流/非流 */}
                    <label className={cn('flex flex-wrap items-center gap-2 text-sm', streamLock.switchLocked ? 'cursor-not-allowed' : 'cursor-pointer')}>
                        <Switch
                            checked={streamLock.switchLocked ? streamLock.checkedWhenLocked : streamTest}
                            onCheckedChange={setStreamTest}
                            disabled={testing || streamLock.switchLocked}
                            className="sm:scale-90"
                        />
                        <span className="shrink-0 whitespace-nowrap">流式优先</span>
                        <span className="flex min-w-0 flex-1 items-start gap-1 text-xs text-muted-foreground">
                            {streamLock.switchLocked && <Lock className="mt-0.5 size-3 shrink-0" />}
                            <span className="min-w-0 break-words leading-snug">{streamLock.notice}</span>
                        </span>
                    </label>

                    {/* 模型多选 */}
                    <div className="space-y-1.5">
                        <div className="flex items-center justify-between gap-2">
                            <span className="text-xs font-bold tracking-[0.14em] text-muted-foreground">模型（{models.size}/{allModels.length}）</span>
                            <Button type="button" variant="outline" size="sm" data-compact="true" className="h-6 rounded-lg px-2 text-xs max-sm:min-h-0 max-sm:min-w-0" onClick={toggleAllModels} disabled={testing || filteredModels.length === 0}>
                                {allFilteredSelected ? '全不选' : '全选'}
                            </Button>
                        </div>
                        <Input value={filter} onChange={(event) => setFilter(event.target.value)} placeholder="过滤模型…" className="h-9 text-sm max-sm:h-11 max-sm:text-base" />
                        <div className="flex max-h-40 flex-wrap gap-1.5 overflow-y-auto rounded-xl border border-border/60 bg-muted/10 p-2 max-sm:max-h-56">
                            {filteredModels.length === 0 ? (
                                <span className="p-2 text-xs text-muted-foreground">该渠道没有可测模型</span>
                            ) : (
                                filteredModels.map((m) => (
                                    <button key={m} type="button" data-compact="true" className={modelPillClass(models.has(m))} aria-pressed={models.has(m)} disabled={testing} onClick={() => toggleModel(m)}>
                                        {cleanOneMillionModelName(m)}
                                    </button>
                                ))
                            )}
                        </div>
                    </div>

                    {(enabledKeys.length > 0 || keyChoice !== 'auto') && (
                        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5">
                            <label htmlFor={`probe-key-${channel.id}`} className="text-xs font-medium">渠道 Key</label>
                            <Select disabled={testing} value={keyChoice} onValueChange={setKeyChoice}>
                                <SelectTrigger id={`probe-key-${channel.id}`} className="min-h-10 min-w-0 max-w-full rounded-xl text-sm max-sm:min-h-11">
                                    <SelectValue />
                                </SelectTrigger>
                                <SelectContent>
                                    <SelectItem value="auto">按渠道策略选择</SelectItem>
                                    {enabledKeys.map(id => <SelectItem key={id} value={String(id)}>Key #{id}</SelectItem>)}
                                    {enabledKeys.length > 1 && <SelectItem value="all">逐一测试全部启用 Key（{enabledKeys.length}）</SelectItem>}
                                    {!keysValid && <SelectItem value={keyChoice} disabled>所选 Key 已不可用</SelectItem>}
                                </SelectContent>
                            </Select>
                            {keyChoice !== 'auto' && <span className="text-xs leading-5 text-muted-foreground">仅测所选 Key，不换用其他 Key</span>}
                        </div>
                    )}
                {/* 重复次数 */}
                    <div className="flex flex-wrap items-center gap-2 text-sm">
                        <RotateCw className="size-4 shrink-0 text-muted-foreground" />
                        <span className="shrink-0 text-xs font-medium">重复次数</span>
                        <Input
                            type="number"
                            min={1}
                            max={MAX_REPEAT}
                            disabled={testing}
                            value={repeatInput}
                            onChange={(event) => setRepeatInput(event.target.value)}
                            onBlur={() => setRepeatInput(String(repeat))}
                            className="h-9 w-20 text-center text-sm max-sm:h-11 max-sm:text-base"
                        />
                        <span className="text-xs text-muted-foreground">
                            {repeat > 1
                                ? `汇总模式：跑 ${repeat} 轮 · 共 ${plan.jobs.length * repeat * testKeys.length} 次请求 · 不逐条写日志 · 看成功率`
                                : `默认 1 次（照常写日志）· 填 99 做容量/稳定性压测`}
                        </span>
                    </div>

                    {/* 唯一的模型/接口不匹配提示：只提示、不改路由；点按钮才改选择。 */}
                    {renderChannelTestMismatchPanel(mismatches, (mismatch) => {
                        setEndpoints(new Set<ModelTestEndpoint>([mismatch.endpoint]));
                        setModels(new Set<string>(mismatch.models));
                    }, testing)}

                    {/* 运行 */}
                    <Button type="button" className="h-auto min-h-11 w-full whitespace-normal rounded-xl py-2" onClick={runTest} disabled={testing || !keysValid || plan.jobs.length === 0}>
                        {testing ? <Loader2 className="size-4 animate-spin" /> : <Play className="size-4" />}
                        {/* 计数 = 勾选端点 × 模型的真实组数（无自动匹配/去重）；轮次单独标。 */}
                        测试选中（{plan.jobs.length} 组端点×模型{testKeys.length > 1 ? ` × ${testKeys.length} 把 Key` : ''}{repeat > 1 ? ` × ${repeat} 轮` : ''}）
                    </Button>

                    {/* 汇总结果（重复次数 > 1）与单次结果 */}
                    {renderChannelTestSummaryTable(summaryRows)}
                    {renderChannelTestResultTable(resultRows)}
                {open && <ChannelAttemptHistory channelID={channel.id} keyID={Number(keyChoice) || 0} />}
                </div>
            </DialogContent>
        </Dialog>
    );
}

export function ChannelTestDialog({
    channel,
    open,
    onOpenChange,
}: {
    channel: Channel;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}) {
    // 渠道卡片「测试」直接打开完整高级模型测试界面（保留原有全部能力、默认选择与渠道绑定），
    // 不再显示自动测试当前渠道的简化中转层，也不再显示「高级模型测试」二次入口按钮。
    return (
        <AdvancedChannelTestDialog key={`${channel.id}:${channel.type}`} channel={channel} open={open} onOpenChange={onOpenChange} />
    );
}
