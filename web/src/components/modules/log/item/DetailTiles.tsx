import { useState, type ReactNode } from 'react';
import { AlertCircle, ArrowRight, ArrowUpFromLine, Cpu, DollarSign, Hash, KeyRound, MapPin, MessageSquare, Percent, Pin, RotateCw, User, Zap } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { Badge } from '@/components/ui/badge';
import { MonoSafeText, SafeText } from '@/components/common/SafeText';
import { cn } from '@/lib/utils';
import { stripUrls } from '../humanize';
import { attemptRouteLabel, formatCacheRate, formatDuration, formatFirstToken, ipFamilyLabel, maskSensitive } from './format';
import { useReaderText } from './reader-copy';
import type { CardTranslations, LogPresentation } from './presentation';

function DetailTile({ icon, label, children }: { icon: ReactNode; label: ReactNode; children: ReactNode }) {
    return (
        <div className="min-w-0 [overflow-wrap:anywhere]">
            <div className="flex items-center gap-2 text-[11px] text-muted-foreground">{icon}{label}</div>
            <div className="mt-1 min-w-0">{children}</div>
        </div>
    );
}

type DetailProps = { log: RelayLog; directID?: string; p: LogPresentation; sensitiveVisible: boolean; t: CardTranslations };

export function DetailTiles(props: DetailProps) {
    const { log, directID, p, t } = props;
    const labels = useReaderText();
    const [open, setOpen] = useState(false);
    const metrics = [
        [t('totalTime'), formatDuration(log.use_time)],
        [t('firstToken'), formatFirstToken(log.ftut)],
        ...(p.isModelTest ? [] : [
            [`${t('input')} Token`, log.input_tokens?.toLocaleString() ?? '—'],
            [`${t('output')} Token`, log.output_tokens?.toLocaleString() ?? '—'],
            [t('cacheHit'), [log.cache_hit_tokens?.toLocaleString(), Number.isFinite(log.cache_hit_rate) && formatCacheRate(log.cache_hit_rate)].filter(Boolean).join(' · ') || '—'],
            [t('cost'), Number.isFinite(log.cost) ? `$${log.cost.toFixed(6)}` : '—'],
        ]),
    ];
    return (
        <div className="min-w-0 shrink-0 space-y-2">
            <dl className="grid min-w-0 grid-cols-3 gap-x-3 gap-y-2 sm:flex sm:flex-wrap sm:gap-x-6">
                {metrics.map(([label, value]) => (
                    <div key={label} className="min-w-0">
                        <dt className="text-xs text-muted-foreground">{label}</dt>
                        <dd className="mt-1 text-sm font-medium tabular-nums [overflow-wrap:anywhere]">{value}</dd>
                    </div>
                ))}
            </dl>
            <details onToggle={(event) => setOpen(event.currentTarget.open)}>
                <summary className="min-h-11 cursor-pointer content-center py-2 text-xs font-medium text-muted-foreground [overflow-wrap:anywhere] hover:text-foreground md:min-h-8">
                    {labels.fields}
                    {p.userName && <span className="ml-2 inline-block max-w-[12rem] truncate align-bottom text-foreground" title={p.userName}>{p.userName}</span>}
                    <span className="ml-2 hidden font-mono md:inline">#{directID ?? log.id}</span>
                </summary>
                {open && <DetailFields {...props} />}
            </details>
        </div>
    );
}

function DetailFields({ log, directID, p, sensitiveVisible, t }: DetailProps) {
    const { endpointLines, requestAPIKeyName, userName, channelKeyRemark, reasoningEffort, attempts,
        upstreamPaths, humanErrorCode, attemptCount, isModelTest, humanUsageSource, humanUsageReason } = p;
    return (
        <div className="grid min-w-0 grid-cols-2 gap-x-4 gap-y-4 py-3 md:grid-cols-3 lg:grid-cols-4">
            <DetailTile icon={<Hash className="size-3.5" />} label={t('logId')}>
                <MonoSafeText mode="wrap" value={directID ?? String(log.id)} className="block text-xs text-foreground" />
            </DetailTile>
            {endpointLines.length > 0 && (
                <DetailTile icon={<MessageSquare className="size-3.5" />} label={t('endpoint')}>
                    <div className="flex min-w-0 flex-col gap-1">{endpointLines.map((line) => (
                        <MonoSafeText key={line.label} mode="wrap" value={`${line.label}：${line.value}`} className="block text-xs text-foreground" />
                    ))}</div>
                </DetailTile>
            )}
            {requestAPIKeyName && (
                <DetailTile icon={<KeyRound className="size-3.5" />} label="API Key">
                    <MonoSafeText mode="wrap" value={maskSensitive(requestAPIKeyName, sensitiveVisible)} className="block text-xs text-foreground" />
                </DetailTile>
            )}
            {log.request_user_agent && (
                <DetailTile icon={<User className="size-3.5" />} label={t('client')}>
                    <MonoSafeText mode="wrap" value={stripUrls(log.request_user_agent)} className="block text-xs text-foreground" />
                </DetailTile>
            )}
            {userName && <DetailTile icon={<User className="size-3.5" />} label={t('userName')}><SafeText mode="wrap" value={userName} className="block text-xs text-foreground" /></DetailTile>}
            {channelKeyRemark && (
                <DetailTile icon={<KeyRound className="size-3.5" />} label={t('channelKey')}>
                    <MonoSafeText mode="wrap" value={maskSensitive(channelKeyRemark, sensitiveVisible)} className="block text-xs text-foreground" />
                </DetailTile>
            )}
            {reasoningEffort && <DetailTile icon={<Zap className="size-3.5" />} label={t('reasoningEffort')}><SafeText mode="wrap" value={reasoningEffort} className="block text-xs font-semibold text-foreground" /></DetailTile>}
            {log.upstream_response_model?.trim() && (
                <DetailTile icon={<Cpu className="size-3.5" />} label={t('upstreamEcho')}>
                    <SafeText mode="wrap" value={log.upstream_response_model.trim()} className={cn(
                        "block text-xs font-semibold", log.upstream_model_mismatch === true ? "text-amber-800 dark:text-amber-200" : "text-foreground"
                    )} />
                </DetailTile>
            )}
            {log.request_ip && (
                <DetailTile icon={<MapPin className="size-3.5" />} label={t('requestIP')}>
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <MonoSafeText mode="wrap" value={log.request_ip} className="block text-xs text-foreground" />
                        <Badge variant="outline" className="shrink-0 border-border/60 px-1 py-0 text-[10px] text-muted-foreground">{ipFamilyLabel(log.request_ip)}</Badge>
                    </div>
                </DetailTile>
            )}
            {(() => {
                if (attempts.length === 0) return null;
                let finalIdx = attempts.length - 1;
                for (let i = attempts.length - 1; i >= 0; i--) {
                    if (attempts[i].status === 'success') { finalIdx = i; break; }
                }
                return <DetailTile icon={<ArrowUpFromLine className="size-3.5" />} label="出站路由"><MonoSafeText mode="wrap" value={attemptRouteLabel(attempts[finalIdx])} className="block text-xs text-foreground" /></DetailTile>;
            })()}
            {upstreamPaths.length > 0 && (
                <DetailTile icon={<ArrowRight className="size-3.5" />} label="上游路径"><div className="flex min-w-0 flex-col gap-1">
                    {upstreamPaths.map((path) => <MonoSafeText key={path} mode="wrap" value={path} className="block text-xs text-foreground" />)}
                </div></DetailTile>
            )}
            {humanErrorCode && <DetailTile icon={<AlertCircle className="size-3.5" />} label="错误原因"><SafeText mode="wrap" value={humanErrorCode} className="block text-xs font-semibold text-destructive" /></DetailTile>}
            <DetailTile icon={<RotateCw className="size-3.5" />} label={t('channelAttempts')}><MonoSafeText mode="wrap" value={String(attemptCount)} className="block text-xs font-semibold text-foreground" /></DetailTile>
            {typeof log.route_sticky_hit === 'boolean' && <DetailTile icon={<Pin className="size-3.5" />} label="会话粘连"><SafeText mode="wrap" value={log.route_sticky_hit ? '命中（沿用上次渠道）' : '未命中'} className="block text-xs font-semibold text-foreground" /></DetailTile>}
            {!isModelTest && humanUsageSource && <DetailTile icon={<Cpu className="size-3.5" />} label="用量来源"><SafeText mode="wrap" value={humanUsageSource} className="block text-xs font-semibold text-foreground" /></DetailTile>}
            {!isModelTest && humanUsageReason && <DetailTile icon={<AlertCircle className="size-3.5" />} label="无用量原因"><SafeText mode="wrap" value={humanUsageReason} className="block text-xs text-amber-700 dark:text-amber-300" /></DetailTile>}
            {!isModelTest && log.cache_write_tokens > 0 && <DetailTile icon={<Percent className="size-3.5" />} label={t('cacheWrite')}>{log.cache_write_tokens.toLocaleString()}</DetailTile>}
            {!isModelTest && log.cache_input_tokens > 0 && <DetailTile icon={<Percent className="size-3.5" />} label={t('cacheInput')}>{log.cache_input_tokens.toLocaleString()}</DetailTile>}
            {!isModelTest && ((log.base_input_price !== undefined && log.base_input_price > 0) || (log.base_output_price !== undefined && log.base_output_price > 0)) && (
                <DetailTile icon={<DollarSign className="size-3.5" />} label={t('basePrice')}><MonoSafeText mode="wrap" value={`$${(log.base_input_price ?? 0).toFixed(2)} / $${(log.base_output_price ?? 0).toFixed(2)} / 1M`} className="block text-xs font-semibold tabular-nums text-muted-foreground" /></DetailTile>
            )}
        </div>
    );
}
