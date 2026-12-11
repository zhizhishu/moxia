import { Loader2, Play, Plus, RefreshCw, X } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion';
import { isAuditTestEndpoint, isImageTestEndpoint, modelTestEndpointsForChannel, channelTestUpstreamPath, sanitizeChannelTestError, type ModelTestEndpoint } from '@/lib/channel-test';
import { IntentActions, INTENT_ROW } from '../../../ui/intent-actions';
import { AUDIT_PREVIEW_CARD_CLASS, renderChannelTestMismatchPanel } from '../channel-test-results';
import { isCustomOpenAIChat, isDedicatedAuditChannel, modelRefreshDisabled } from './helpers';
import type { ModelAuditComponents } from './ModelAudit';
import type { FormContext } from './types';
import type { ModelSelection } from './useModelSelection';
import type { ChannelTestState } from './useChannelTest';

export function renderModelsSection({ formData, t, idPrefix, channelId }: FormContext, models: ModelSelection, testing: ChannelTestState, audit: ModelAuditComponents) {
    const { EnabledModelsToolbar, EnabledModelsWithAudit } = audit;
    const { autoModels, inputValue, setInputValue, inputRef, fetchedModels, setFetchedModels,
        modelFilter, setModelFilter, auditChipQuery, setAuditChipQuery, auditChipFilter, setAuditChipFilter,
        auditChipsExpanded, setAuditChipsExpanded, mappingRows, updateMappingRows, fetchModel,
        effectiveKey, updateModels, handleRefreshModels, handleAddModel, selectedModelSet, visibleFetchedModels,
        visibleUnselectedFetchedModels, handleSelectFetchedModel, handleSelectAllFetchedModels,
        handleRemoveAutoModel, handleInputKeyDown, showAllFetched, setShowAllFetched, recommendedModels,
        smartFiltered, relevantFetchedCount, totalFetchedCount } = models;
    const { channelTest, channelTestResult, setChannelTestResult, testEndpoint, setTestEndpoint,
        testImageSize, setTestImageSize, testImageQuality, setTestImageQuality,
        testModel, handleTestCurrentChannel, testMismatches, applyTestMismatch, channelTestResultEndpoint } = testing;
    const modelsCore = (
        <fieldset disabled={channelTest.isPending} className="min-w-0 space-y-2">
            <div className={`flex items-center justify-between ${INTENT_ROW}`}>
                <label className="text-sm font-medium text-card-foreground">{t('model')}</label>
                <div className="flex items-center gap-1">
                    <span title={!channelId || channelId <= 0 ? '先保存再测试' : undefined} className="inline-flex">
                        <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            onClick={handleTestCurrentChannel}
                            disabled={!channelId || channelId <= 0 || !formData.base_urls?.[0]?.url || !effectiveKey || !testModel || channelTest.isPending}
                            data-compact="true"
                            className="h-6 px-2 text-xs text-muted-foreground/60 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {channelTest.isPending ? <Loader2 className="h-3 w-3 mr-1 animate-spin" /> : <Play className="h-3 w-3 mr-1" />}
                            {t('modelTest')}
                        </Button>
                    </span>
                    <IntentActions>
                        <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            onClick={handleRefreshModels}
                            disabled={modelRefreshDisabled(formData.type) || !formData.base_urls?.[0]?.url || !effectiveKey || fetchModel.isPending}
                            title={modelRefreshDisabled(formData.type) ? t('typeSystemOneHint') : undefined}
                            data-compact="true"
                            className="h-6 px-2 text-xs text-muted-foreground/50 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                        >
                            <RefreshCw className={`h-3 w-3 mr-1 ${fetchModel.isPending ? 'animate-spin' : ''}`} />
                            {t('modelRefresh')}
                        </Button>
                    </IntentActions>
                </div>
            </div>
            {isDedicatedAuditChannel(formData.type) && (
                <p className="text-xs text-muted-foreground">{t('typeSystemOneRefreshHint')}</p>
            )}
            <div className="flex flex-wrap items-center gap-2">
                <label htmlFor={`${idPrefix}-test-endpoint`} className="text-xs text-muted-foreground">测试接口</label>
                <Select value={testEndpoint} disabled={channelTest.isPending} onValueChange={(value) => {
                    setTestEndpoint(value as ModelTestEndpoint);
                    setChannelTestResult(null);
                }}>
                    <SelectTrigger id={`${idPrefix}-test-endpoint`} className="h-8 w-48 rounded-xl text-xs">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                        {modelTestEndpointsForChannel(formData.type).map((endpoint) => (
                            <SelectItem key={endpoint.value} value={endpoint.value}>{endpoint.label}</SelectItem>
                        ))}
                    </SelectContent>
                </Select>
            </div>
            {renderChannelTestMismatchPanel(testMismatches, applyTestMismatch, channelTest.isPending)}
            {isImageTestEndpoint(testEndpoint) && (
                <div className="space-y-2">
                    <p className="text-xs text-amber-700 dark:text-amber-400">会真实生成1张图片并消耗额度；当前只测生成，不测图片编辑。</p>
                    <div className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0">
                        <div className="space-y-1">
                            <label htmlFor={`${idPrefix}-test-image-size`} className="text-xs text-muted-foreground">图片尺寸</label>
                            <Select value={testImageSize} onValueChange={setTestImageSize} disabled={channelTest.isPending}>
                                <SelectTrigger id={`${idPrefix}-test-image-size`} className="h-8 rounded-xl text-xs"><SelectValue /></SelectTrigger>
                                <SelectContent>
                                    <SelectItem value="default">默认（1024 × 1024）</SelectItem>
                                    {['1024x1024', '1536x1024', '1024x1536', '1792x1024', '1024x1792'].map((value) => (
                                        <SelectItem key={value} value={value}>{value}</SelectItem>
                                    ))}
                                </SelectContent>
                            </Select>
                        </div>
                        <div className="space-y-1">
                            <label htmlFor={`${idPrefix}-test-image-quality`} className="text-xs text-muted-foreground">分辨率 / 质量</label>
                            <Select value={testImageQuality} onValueChange={setTestImageQuality} disabled={channelTest.isPending}>
                                <SelectTrigger id={`${idPrefix}-test-image-quality`} className="h-8 rounded-xl text-xs"><SelectValue /></SelectTrigger>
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
            {isCustomOpenAIChat(formData.type) && (
                <p className="text-xs text-muted-foreground">
                    Custom 用配置里的完整网址原样发送；选其它接口时走同源标准路径，不会改动渠道配置。
                    {isImageTestEndpoint(testEndpoint) && '图片测试使用同源 /v1/images/generations。'}
                </p>
            )}
            <input type="hidden" value={formData.model} required />
            <div className="space-y-4 rounded-2xl bg-surface-region p-4" data-slot="region">
                <div className="relative">
                    <Input
                        ref={inputRef}
                        id={`${idPrefix}-model-custom`}
                        type="text"
                        value={inputValue}
                        onChange={(e) => setInputValue(e.target.value)}
                        onKeyDown={handleInputKeyDown}
                        placeholder={t('modelInputPlaceholder')}
                        className="pr-10 rounded-xl"
                    />
                    {inputValue.trim() && !autoModels.includes(inputValue.trim()) && (
                        <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            onClick={() => handleAddModel(inputValue)}
                            data-compact="true"
                            className="absolute rounded-lg right-1 top-1/2 -translate-y-1/2 h-7 w-7 p-0 text-muted-foreground hover:bg-accent hover:text-accent-foreground transition-colors max-sm:min-h-0 max-sm:min-w-0"
                            title={t('modelAdd')}
                        >
                            <Plus className="size-4" />
                        </Button>
                    )}
                </div>
                {recommendedModels.length > 0 && (
                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
                        <span className="w-full text-xs text-muted-foreground">{t('modelRecommendedLabel')}</span>
                        {recommendedModels.map((model) => {
                            const selected = selectedModelSet.has(model);
                            return (
                                <button
                                    key={model}
                                    type="button"
                                    data-compact="true"
                                    data-recommended-model={model}
                                    onClick={() => handleSelectFetchedModel(model)}
                                    disabled={selected}
                                    title={selected ? t('modelAlreadySelected') : t('modelAdd')}
                                    className={`flex max-w-full min-w-0 items-center gap-1 rounded-full border px-2 py-1 text-xs transition-colors ${selected
                                        ? 'border-border bg-muted/40 text-muted-foreground opacity-70'
                                        : 'border-dashed border-primary/40 bg-raised text-foreground shadow-raised hover:border-primary hover:bg-accent hover:text-accent-foreground'
                                        }`}
                                >
                                    {!selected && <Plus className="size-3 shrink-0" />}
                                    <span className="min-w-0 truncate">{model}</span>
                                    {selected && <span className="shrink-0 text-[10px]">{t('modelAlreadySelected')}</span>}
                                </button>
                            );
                        })}
                    </div>
                )}
                {fetchedModels.length > 0 && (
                    <div className="border-t border-hairline pt-4">
                        <div className="mb-2 flex items-center justify-between gap-2">
                            <label className="text-xs font-medium text-card-foreground">
                                {t('modelFetchedCandidates', { count: fetchedModels.length })}
                            </label>
                            <div className="flex items-center gap-1">
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    onClick={handleSelectAllFetchedModels}
                                    disabled={visibleUnselectedFetchedModels.length === 0}
                                    data-compact="true"
                                    className="h-6 px-2 text-xs text-muted-foreground/60 hover:text-muted-foreground hover:bg-transparent disabled:opacity-40 max-sm:min-h-0 max-sm:min-w-0"
                                >
                                    {t('modelSelectAll')}
                                </Button>
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    onClick={() => setFetchedModels([])}
                                    data-compact="true"
                                    className="h-6 px-2 text-xs text-muted-foreground/50 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                                >
                                    {t('modelClearFetched')}
                                </Button>
                            </div>
                        </div>
                        <Input
                            type="text"
                            value={modelFilter}
                            onChange={(e) => setModelFilter(e.target.value)}
                            placeholder={t('modelFilterPlaceholder')}
                            className="mb-2 h-7 rounded-lg px-2 text-xs"
                        />
                        {smartFiltered && !modelFilter.trim() && (
                            <div className="mb-2 flex min-w-0 flex-wrap items-center justify-between gap-2">
                                <span className="min-w-0 text-xs text-muted-foreground">
                                    {showAllFetched ? t('modelFetchedAllHint', { total: totalFetchedCount }) : t('modelFetchedSmartHint', { relevant: relevantFetchedCount })}
                                </span>
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    data-compact="true"
                                    onClick={() => setShowAllFetched((v) => !v)}
                                    className="h-6 px-2 text-xs text-muted-foreground/70 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                                >
                                    {showAllFetched ? t('modelFetchedShowMatched', { relevant: relevantFetchedCount }) : t('modelFetchedShowAll', { total: totalFetchedCount })}
                                </Button>
                            </div>
                        )}
                        <div className="flex max-h-36 min-w-0 flex-wrap gap-1.5 overflow-y-auto pr-1 max-sm:max-h-56">
                            {visibleFetchedModels.map((model) => {
                                const selected = selectedModelSet.has(model);
                                return (
                                    <button
                                        key={model}
                                        type="button"
                                        data-compact="true"
                                        data-fetched-model={model}
                                        onClick={() => handleSelectFetchedModel(model)}
                                        disabled={selected}
                                        className={`flex max-w-full min-w-0 items-center rounded-full border px-2 py-1 text-xs transition-colors ${selected
                                            ? 'border-border bg-raised text-muted-foreground opacity-70 shadow-raised'
                                            : 'border-border/70 bg-raised text-foreground shadow-raised hover:border-primary/50 hover:bg-accent hover:text-accent-foreground'
                                            }`}
                                        title={selected ? t('modelAlreadySelected') : t('modelAdd')}
                                    >
                                        <span className="min-w-0 truncate">{model}</span>
                                        {selected && <span className="ml-1 shrink-0 text-[10px]">{t('modelAlreadySelected')}</span>}
                                    </button>
                                );
                            })}
                        </div>
                    </div>
                )}
                <div className="space-y-2 border-t border-hairline pt-4">
                    <div className={`flex items-center justify-between ${INTENT_ROW}`}>
                        <label className="text-xs font-medium text-card-foreground">
                            {t('modelEnabledList')} {autoModels.length > 0 && `(${autoModels.length})`}
                        </label>
                        {autoModels.length > 0 && (
                            <IntentActions>
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    onClick={() => { updateModels([]); }}
                                    data-compact="true"
                                    className="h-6 px-2 text-xs text-muted-foreground/50 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                                >
                                    {t('modelClearAll')}
                                </Button>
                            </IntentActions>
                        )}
                    </div>
                    <EnabledModelsToolbar
                        channelId={channelId}
                        models={autoModels}
                        query={auditChipQuery}
                        setQuery={setAuditChipQuery}
                        filter={auditChipFilter}
                        setFilter={setAuditChipFilter}
                    />
                    <div className="max-h-40 overflow-y-auto max-sm:max-h-56">
                        {autoModels.length > 0 ? (
                            <EnabledModelsWithAudit
                                channelId={channelId}
                                models={autoModels}
                                query={auditChipQuery}
                                filter={auditChipFilter}
                                expanded={auditChipsExpanded}
                                onToggleExpand={() => setAuditChipsExpanded((v) => !v)}
                                onRemove={handleRemoveAutoModel}
                            />
                        ) : (
                            <div className="text-xs text-muted-foreground">{t('modelNoSelected')}</div>
                        )}
                    </div>
                </div>
                <div className="border-t border-hairline pt-4">
                    <Accordion type="single" collapsible className="w-full">
                        <AccordionItem value="mapping" className="border-none">
                            <AccordionTrigger className="rounded-xl px-0 py-2 text-xs font-medium text-card-foreground transition-colors hover:bg-muted/30 hover:no-underline">
                                <span className="flex items-center gap-1.5">
                                    {t('modelMapping')}
                                    {Object.keys(formData.model_mapping ?? {}).length > 0 && (
                                        <span className="rounded-full bg-primary/10 px-1.5 py-0.5 text-[10px] text-primary">{Object.keys(formData.model_mapping ?? {}).length}</span>
                                    )}
                                </span>
                            </AccordionTrigger>
                            <AccordionContent className="pb-0 pt-2">
                                <div className="space-y-2">
                                    {mappingRows.map((row, idx) => (
                                        /* 窄屏（<sm）两轨：客户端名占满一行，第二行上游名伸缩 + 删除；箭头只在 sm+ 显示。 */
                                        <div key={idx} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 sm:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)_auto]">
                                            <Input
                                                type="text"
                                                value={row.client}
                                                onChange={(e) => {
                                                    const next = [...mappingRows];
                                                    next[idx] = { ...next[idx], client: e.target.value };
                                                    updateMappingRows(next);
                                                }}
                                                placeholder={t('modelMappingClientName')}
                                                className="col-span-2 h-8 min-w-0 rounded-lg px-2 text-xs sm:col-span-1 sm:h-7"
                                            />
                                            <span className="hidden shrink-0 text-xs text-muted-foreground sm:inline">→</span>
                                            <Input
                                                type="text"
                                                value={row.upstream}
                                                onChange={(e) => {
                                                    const next = [...mappingRows];
                                                    next[idx] = { ...next[idx], upstream: e.target.value };
                                                    updateMappingRows(next);
                                                }}
                                                placeholder={t('modelMappingUpstreamName')}
                                                className="h-8 min-w-0 rounded-lg px-2 text-xs sm:h-7"
                                            />
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="sm"
                                                data-compact="true"
                                                onClick={() => updateMappingRows(mappingRows.filter((_, i) => i !== idx))}
                                                className="h-8 w-8 shrink-0 p-0 rounded-lg text-muted-foreground hover:text-destructive hover:bg-transparent sm:h-7 sm:w-7 max-sm:min-h-0 max-sm:min-w-0"
                                                title="Remove"
                                            >
                                                <X className="h-3.5 w-3.5" />
                                            </Button>
                                        </div>
                                    ))}
                                    {mappingRows.length === 0 && <div className="py-1 text-xs text-muted-foreground">{t('modelMappingEmpty')}</div>}
                                </div>
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    onClick={() => updateMappingRows([...mappingRows, { client: '', upstream: '' }])}
                                    data-compact="true"
                                    className="mt-2 h-7 px-2 text-xs text-muted-foreground/70 hover:text-muted-foreground hover:bg-transparent max-sm:min-h-0 max-sm:min-w-0"
                                >
                                    <Plus className="h-3 w-3 mr-1" />
                                    {t('modelMappingAdd')}
                                </Button>
                            </AccordionContent>
                        </AccordionItem>
                    </Accordion>
                </div>
            </div>
        </fieldset>
    );
    // preview 在请求成功时已按实际端点脱敏/门禁；这里只显示，不重复脱敏。
    const testPreview = channelTestResult?.response_preview;
    const testResultBlock = (
        <>
            {channelTestResult && (
                <div className={`animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none rounded-xl border p-2 text-xs ${channelTestResult.success ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300' : 'border-destructive/30 bg-destructive/10 text-destructive'}`}>
                    <span className="font-medium">{channelTestResult.success ? t('testOk') : t('testFail')}</span>
                    {channelTestUpstreamPath(channelTestResult.upstream_path) && (
                        <p className="mt-1 break-all font-mono">实际路径：{channelTestUpstreamPath(channelTestResult.upstream_path)}</p>
                    )}
                    {channelTestResult.success && testPreview && (isAuditTestEndpoint(channelTestResultEndpoint ?? undefined) ? (
                        <div className={AUDIT_PREVIEW_CARD_CLASS}>{testPreview}</div>
                    ) : (
                        <p className="mt-1 break-words">{testPreview}</p>
                    ))}
                    {!channelTestResult.success && (
                        <p className="mt-1 break-words">{sanitizeChannelTestError(channelTestResult.error || t('testNoResult'))}</p>
                    )}
                </div>
            )}
        </>
    );
    return { modelsCore, testResultBlock };
}
