'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import type { IdentityPresetMode } from './prompt-identity';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';
import { HelpTip } from '@/components/modules/user/components/ui-bits';
import { ArrowDownToLine, ChevronDown, Sparkles } from 'lucide-react';
import { Collapse } from './motion-bits';

/** 品牌模板设置卡：默认收成一行，展开才是完整表单。仅生成本地文本草稿，管理员必须选择作用层并显式保存，绝不自动修改运行策略。 */
export function PromptIdentityBuilder({
    mode,
    onModeChange,
    displayName,
    onDisplayNameChange,
    style,
    onStyleChange,
    preview,
    onApplyGlobal,
}: {
    mode: IdentityPresetMode;
    onModeChange: (mode: IdentityPresetMode) => void;
    displayName: string;
    onDisplayNameChange: (value: string) => void;
    style: string;
    onStyleChange: (value: string) => void;
    preview: string;
    /** Only fills a local draft; a separate explicit save is mandatory. */
    onApplyGlobal: () => void;
}) {
    // 默认折叠成一行，不把下面的规则区挤到首屏之外；展开才显示完整设置。
    const [open, setOpen] = useState(false);
    const t = useTranslations('prompt');
    // 折叠行摘要：style 优先，其次 displayName，都空给缺省名。
    const summary = style.trim() || displayName.trim() || 'Moxia 助手';

    return (
        <section data-slot="region" className={cn('rounded-2xl bg-surface-region', open ? 'p-4' : 'p-2')}>
            <div className="flex min-w-0 items-start gap-2">
                <button
                    type="button"
                    onClick={() => setOpen(!open)}
                    aria-expanded={open}
                    aria-controls="prompt-identity-body"
                    className="flex min-h-11 min-w-0 flex-1 items-start gap-3 rounded-xl px-1 py-1 text-left sm:min-h-9"
                >
                    <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-raised text-foreground shadow-raised">
                        <Sparkles className="size-4.5" />
                    </span>
                    <span className="min-w-0">
                        <span className="block truncate text-sm font-semibold">{open ? '品牌助手设置' : `快速模板：${summary}`}</span>
                        {/* 安全红线：中性模式不会删除原有 system/developer 指令；隔离说明走 ?tooltip。 */}
                        {open ? <span className="mt-1 block text-xs leading-5 text-muted-foreground">{t('identityBuilder.summary')}</span> : null}
                    </span>
                </button>
                <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="shrink-0 rounded-xl text-muted-foreground"
                    onClick={() => setOpen(!open)}
                    aria-expanded={open}
                    aria-controls="prompt-identity-body"
                >
                    {open ? '收起' : '展开'}
                    <ChevronDown
                        className={cn(
                            'size-4 transition-transform motion-reduce:transition-none',
                            open ? 'rotate-180 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                        )}
                    />
                </Button>
            </div>
            <Collapse open={open}>
                <div id="prompt-identity-body" className="mt-4 grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                    <div className="col-span-4 grid min-w-0 content-start gap-3 md:col-span-4 lg:col-span-6">
                        <div className="flex flex-wrap gap-1 rounded-xl bg-muted p-0.5" role="radiogroup" aria-label="助手模板类型">
                            {([
                                { value: 'brand' as const, label: '品牌助手' },
                                { value: 'neutral' as const, label: '中性助手' },
                            ]).map((option) => (
                                <button
                                    type="button"
                                    role="radio"
                                    aria-checked={mode === option.value}
                                    key={option.value}
                                    onClick={() => onModeChange(option.value)}
                                    className={cn(
                                        'min-h-9 flex-1 rounded-lg px-3 text-sm transition-colors max-md:min-h-11',
                                        mode === option.value ? 'bg-raised font-medium text-foreground shadow-raised' : 'text-muted-foreground hover:text-foreground'
                                    )}
                                >
                                    {option.label}
                                </button>
                            ))}
                        </div>
                        <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                            助手显示名称
                            <input
                                value={displayName}
                                maxLength={80}
                                disabled={mode === 'neutral'}
                                onChange={(event) => onDisplayNameChange(event.target.value)}
                                placeholder="Moxia 助手"
                                aria-label="助手显示名称"
                                className="h-10 w-full rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none disabled:opacity-50 focus-visible:ring-2 focus-visible:ring-ring"
                            />
                        </label>
                        <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                            回答风格
                            <input
                                value={style}
                                maxLength={160}
                                onChange={(event) => onStyleChange(event.target.value)}
                                placeholder="专业、清楚、简洁"
                                aria-label="回答风格"
                                className="h-10 w-full rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
                            />
                        </label>
                    </div>
                    <div className="col-span-4 min-w-0 md:col-span-4 lg:col-span-6">
                        <p className="mb-2 flex items-center gap-1 text-xs font-medium text-muted-foreground">
                            模板草稿预览
                            <HelpTip content={t('identityBuilder.isolationTip')} />
                        </p>
                        <div aria-label="助手模板预览" data-slot="code-region" className="whitespace-pre-wrap break-words rounded-2xl p-4 font-mono text-xs leading-5 [overflow-wrap:anywhere]">
                            {preview || '填写助手名称后会显示可插入的文字模板。'}
                        </div>
                    </div>
                </div>
                <div className="mt-4 flex flex-wrap items-center justify-end gap-2">
                    <Button type="button" className="min-w-0 rounded-xl max-sm:flex-1" disabled={!preview.trim()} onClick={onApplyGlobal} aria-label="填入全局品牌草稿">
                        <ArrowDownToLine className="size-4" />
                        填入全局草稿
                    </Button>
                </div>
            </Collapse>
        </section>
    );
}
