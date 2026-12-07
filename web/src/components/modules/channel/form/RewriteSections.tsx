import { Input } from '@/components/ui/input';
import { toast } from '@/components/common/Toast';
import { inspectParamOverride, isCustomOpenAIChat, tidyParamOverride } from './helpers';
import type { FormContext } from './types';

export function renderRewriteSections({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const pathsBlock = (
        <>
            {isCustomOpenAIChat(formData.type) && (
                <div className="grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <div className="space-y-2">
                        <label htmlFor={`${idPrefix}-openai-chat-path`} className="text-sm font-medium text-card-foreground">{t('openaiChatPath')}</label>
                        <Input
                            id={`${idPrefix}-openai-chat-path`} type="text" value={formData.openai_chat_path}
                            onChange={(e) => onFormDataChange({ ...formData, openai_chat_path: e.target.value })}
                            placeholder="/chat/completions" className="rounded-xl"
                        />
                    </div>
                    <div className="space-y-2">
                        <label htmlFor={`${idPrefix}-openai-models-path`} className="text-sm font-medium text-card-foreground">{t('openaiModelsPath')}</label>
                        <Input
                            id={`${idPrefix}-openai-models-path`} type="text" value={formData.openai_models_path}
                            onChange={(e) => onFormDataChange({ ...formData, openai_models_path: e.target.value })}
                            placeholder="/models" className="rounded-xl"
                        />
                    </div>
                    <div className="space-y-2 md:col-span-8 lg:col-span-12">
                        <label htmlFor={`${idPrefix}-openai-images-path`} className="text-sm font-medium text-card-foreground">图片接口前缀</label>
                        <Input
                            id={`${idPrefix}-openai-images-path`} type="text" value={formData.openai_images_path}
                            onChange={(e) => onFormDataChange({ ...formData, openai_images_path: e.target.value })}
                            placeholder="https://upstream.example/v1/images" className="rounded-xl"
                        />
                        <p className="text-xs leading-relaxed text-muted-foreground">自动追加 /generations；自定义渠道需填完整网址。留空使用默认图片接口（自定义渠道除外）。</p>
                    </div>
                </div>
            )}
        </>
    );
    const regexBlock = (
        <>
            <div className="space-y-2">
                <label htmlFor={`${idPrefix}-match-regex`} className="text-sm font-medium text-card-foreground">{t('matchRegex')}</label>
                <Input
                    id={`${idPrefix}-match-regex`} type="text" value={formData.match_regex}
                    onChange={(e) => onFormDataChange({ ...formData, match_regex: e.target.value })}
                    placeholder={t('matchRegexPlaceholder')} className="rounded-xl"
                />
            </div>
        </>
    );
    const paramBlock = (
        <>
            <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <label htmlFor={`${idPrefix}-param-override`} className="text-sm font-medium text-card-foreground">{t('paramOverride')}</label>
                    <div className="flex items-center gap-2">
                        <span className="text-xs text-muted-foreground">{t('paramOverrideHint')}</span>
                        <button
                            type="button"
                            onClick={() => {
                                const tidied = tidyParamOverride(formData.param_override);
                                if (tidied === null) {
                                    toast.error(t('paramOverrideTidyFail'));
                                    return;
                                }
                                if (tidied !== formData.param_override) onFormDataChange({ ...formData, param_override: tidied });
                            }}
                            disabled={!formData.param_override.trim()}
                            className="rounded-lg border border-border px-2 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-muted disabled:cursor-not-allowed disabled:opacity-40"
                        >
                            {t('paramOverrideTidy')}
                        </button>
                    </div>
                </div>
                <textarea
                    id={`${idPrefix}-param-override`}
                    value={formData.param_override}
                    onChange={(e) => onFormDataChange({ ...formData, param_override: e.target.value })}
                    onBlur={(e) => {
                        const raw = e.target.value.trim();
                        if (!raw) return;
                        try {
                            const formatted = JSON.stringify(JSON.parse(raw), null, 2);
                            if (formatted !== formData.param_override) onFormDataChange({ ...formData, param_override: formatted });
                        } catch {
                            /* Invalid JSON stays untouched for further editing. */
                        }
                    }}
                    placeholder={t('paramOverridePlaceholder')}
                    spellCheck={false}
                    className="min-h-28 w-full rounded-xl border border-border bg-background px-3 py-2 font-mono text-xs leading-relaxed text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                />
                {(() => {
                    const st = inspectParamOverride(formData.param_override);
                    if (st.kind === 'empty') return <p className="text-xs text-muted-foreground">{t('paramOverrideStateEmpty')}</p>;
                    if (st.kind === 'valid') return <p className="text-xs text-emerald-600 dark:text-emerald-400">{t('paramOverrideStateValid', { count: st.count, keys: st.keys })}</p>;
                    if (st.kind === 'notObject') return <p className="text-xs text-red-600 dark:text-red-400">{t('paramOverrideStateNotObject')}</p>;
                    return (
                        <div className="space-y-0.5">
                            <p className="text-xs text-red-600 dark:text-red-400">{t('paramOverrideStateInvalid', { reason: st.reason })}</p>
                            <p className="text-xs text-muted-foreground">{t('paramOverrideStateInvalidTip')}</p>
                        </div>
                    );
                })()}
            </div>
        </>
    );
    return { pathsBlock, regexBlock, paramBlock };
}
