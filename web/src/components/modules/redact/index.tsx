'use client';

/** 凭据脱敏管理页 (CosyRedactGateway)：全局设置、渠道定制、合成样本往返测试。
 *  脱敏只改应用层 body 文本，TLS/header 指纹、claude/codex CLI shape 与普通渠道 UA 保持原样。 */

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import { ShieldCheck, FlaskConical, Eye, EyeOff } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Switch } from '@/components/ui/switch';
import { Button } from '@/components/ui/button';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { apiClient } from '@/api/client';
import { getApiErrorMessage } from '@/api/error-message';
import { toast } from '@/components/common/Toast';
import { ChannelRedactCard } from './ChannelRedactCard';
import { DetectorPicker } from './DetectorPicker';
import { normalizeFlags, resolveFlags } from './flags';

/** 全局设置卡: 总闸 + 默认检测器 + 提示注入 */
function RedactGlobalCard() {
    const t = useTranslations('redact');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();

    const valueOf = (key: string, fallback: string) =>
        settings?.find((s) => s.key === key)?.value ?? fallback;

    const masterEnabled = valueOf(SettingKey.RedactEnabled, 'false') === 'true';
    const noticeEnabled = valueOf(SettingKey.RedactNoticeEnabled, 'true') === 'true';
    // 空串 = 全部七个（后端语义）：显示时先翻成七个字母，别让“全开”看起来像“全关”。
    const storedDefaultFlags = normalizeFlags(valueOf(SettingKey.RedactDefaultFlags, 'HPSIBEG'));
    const defaultFlags = resolveFlags(storedDefaultFlags);

    // 复用现有 setting mutation 钩子, 在调用点补保存反馈; 钩子自身只写日志, 不重复弹 toast。
    const update = (key: string, value: string) =>
        setSetting.mutate(
            { key, value },
            {
                onSuccess: () => toast.success(t('toast.saved')),
                onError: (e) =>
                    toast.error(t('toast.saveFailed'), {
                        description: getApiErrorMessage(e),
                    }),
            }
        );

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex items-center gap-3">
                <ShieldCheck className="h-5 w-5 shrink-0 text-muted-foreground" />
                <div className="min-w-0">
                    <p className="text-sm font-semibold text-foreground">{t('global.title')}</p>
                </div>
            </div>

            <div className="mt-4 rounded-xl border border-border bg-muted/40 p-3">
                <p className="text-xs font-semibold text-foreground">{t('global.scopeTitle')}</p>
                <ul className="mt-2 space-y-1 text-xs text-muted-foreground">
                    <li>{t('global.scopeProtected')}</li>
                    <li>{t('global.scopeUnprotected')}</li>
                    <li>{t('global.scopeBypass')}</li>
                </ul>
                {/* 为什么这些不接: 这两条不是"尚未实现", 是永久边界。写在这里, 免得
                    以后有人看到"未保护"就想顺手加上——embedding 加了会让检索错乱,
                    媒体加了等于装作保护却仍原样发出。 */}
                <ul className="mt-2 space-y-1 border-t border-border/60 pt-2 text-xs text-muted-foreground/80">
                    <li>{t('global.scopeWhyMedia')}</li>
                    <li>{t('global.scopeWhyEmbedding')}</li>
                </ul>
            </div>

            <div className="mt-5 space-y-4">
                <div className="flex items-center justify-between gap-4 rounded-xl border border-border bg-background px-4 py-3">
                    <div className="min-w-0">
                        <p className="text-sm font-medium text-foreground">{t('global.master')}</p>
                        <p className="mt-0.5 text-xs text-muted-foreground">{t('global.masterHint')}</p>
                    </div>
                    <Switch
                        checked={masterEnabled}
                        onCheckedChange={(v) => update(SettingKey.RedactEnabled, String(v))}
                        disabled={setSetting.isPending}
                    />
                </div>

                <div className="rounded-xl border border-border bg-background px-4 py-3">
                    <div className="flex items-center justify-between gap-4">
                        <div className="min-w-0">
                            <p className="text-sm font-medium text-foreground">{t('global.notice')}</p>
                            <p className="mt-0.5 text-xs text-muted-foreground">{t('global.noticeHint')}</p>
                        </div>
                        <Switch
                            checked={noticeEnabled}
                            onCheckedChange={(v) => update(SettingKey.RedactNoticeEnabled, String(v))}
                            disabled={setSetting.isPending}
                        />
                    </div>
                </div>

                <div className="rounded-xl border border-border bg-background px-4 py-3">
                    <p className="text-sm font-medium text-foreground">{t('global.defaultFlags')}</p>
                    <p className="mt-0.5 text-xs text-muted-foreground">{t('global.defaultFlagsHint')}</p>
                    <div className="mt-3">
                        <DetectorPicker
                            flags={defaultFlags}
                            scope="global"
                            disabled={setSetting.isPending}
                            onChange={(next) => update(SettingKey.RedactDefaultFlags, next)}
                        />
                    </div>
                    <p className="mt-2 text-xs text-muted-foreground">
                        {storedDefaultFlags === ''
                            ? t('global.allDetectors')
                            : t('global.selectedFlags', { flags: defaultFlags })}
                    </p>
                </div>
            </div>
        </div>
    );
}

interface RedactTestResult {
    redacted: string;
    restored: string;
    count: number;
}

/** 测试卡: 合成样本往返验证 */
function RedactTestCard() {
    const t = useTranslations('redact');
    const [text, setText] = useState('我的邮箱是 a@example.com，手机 13812345678，密钥 sk-proj-abc123def456ghi789');
    const [flags, setFlags] = useState('');
    const [result, setResult] = useState<RedactTestResult | null>(null);
    const [error, setError] = useState<string | null>(null);
    const [testing, setTesting] = useState(false);

    const runTest = async () => {
        setTesting(true);
        setError(null);
        setResult(null);
        try {
            const res = await apiClient.post<RedactTestResult>('/api/v1/redact/test', {
                text,
                flags,
            });
            setResult(res);
        } catch (e) {
            setError(getApiErrorMessage(e));
        } finally {
            setTesting(false);
        }
    };

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex items-center gap-3">
                <FlaskConical className="h-5 w-5 shrink-0 text-muted-foreground" />
                <div className="min-w-0">
                    <p className="text-sm font-semibold text-foreground">{t('test.title')}</p>
                    <p className="mt-0.5 text-xs text-muted-foreground">{t('test.subtitle')}</p>
                </div>
            </div>

            <div className="mt-5 space-y-3">
                <textarea
                    value={text}
                    onChange={(e) => setText(e.target.value)}
                    rows={3}
                    className="w-full resize-none rounded-xl border border-input bg-background px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground"
                    placeholder={t('test.placeholder')}
                />
                <div className="flex items-center gap-2">
                    <input
                        value={flags}
                        onChange={(e) => setFlags(normalizeFlags(e.target.value))}
                        className="h-9 w-32 rounded-xl border border-input bg-background px-3 text-sm text-foreground"
                        placeholder={t('test.flagsPlaceholder')}
                    />
                    <span className="text-xs text-muted-foreground">{t('test.flagsHint')}</span>
                </div>
                <Button onClick={runTest} disabled={testing || text.trim() === ''}>
                    {testing ? t('test.running') : t('test.run')}
                </Button>

                {error && (
                    <p className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                        {error}
                    </p>
                )}
                {result && (
                    <div className="space-y-2">
                        <div className="rounded-xl border border-border bg-background px-3 py-2">
                            <p className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                                <EyeOff className="h-3.5 w-3.5" />
                                {t('test.upstreamSees')} ({t('test.count', { count: result.count })})
                            </p>
                            <p className="mt-1 break-all font-mono text-xs text-foreground">{result.redacted}</p>
                        </div>
                        <div className="rounded-xl border border-border bg-background px-3 py-2">
                            <p className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                                <Eye className="h-3.5 w-3.5" />
                                {t('test.clientSees')}
                            </p>
                            <p className="mt-1 break-all font-mono text-xs text-foreground">{result.restored}</p>
                        </div>
                    </div>
                )}
            </div>
        </div>
    );
}

export function Redact() {
    return (
        <div className="h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl">
            <div className="space-y-4 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
                <PageWrapper className="grid grid-cols-4 items-start gap-4 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <RedactGlobalCard />
                    <RedactTestCard />
                </PageWrapper>
                <div className="px-4 md:px-0">
                    <ChannelRedactCard />
                </div>
            </div>
        </div>
    );
}
