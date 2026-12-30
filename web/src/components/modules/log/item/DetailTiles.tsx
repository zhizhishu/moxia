import type { ReactNode } from 'react';
import { AlertCircle, ArrowRight, ArrowUpFromLine, Cpu, DollarSign, Hash, KeyRound, MapPin, MessageSquare, Percent, Pin, RotateCw, User, Zap } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { Badge } from '@/components/ui/badge';
import { MonoSafeText, SafeText } from '@/components/common/SafeText';
import { cn } from '@/lib/utils';
import { stripUrls } from '../humanize';
import { attemptRouteLabel, formatCacheRate, ipFamilyLabel, maskSensitive } from './format';
import type { CardTranslations, LogPresentation } from './presentation';

function DetailTile({ icon, label, children }: { icon: ReactNode; label: ReactNode; children: ReactNode }) {
    return (
        <div className="min-w-0 rounded-xl bg-surface-region p-3" data-slot="region">
            <div className="flex items-center gap-2 text-[11px] text-muted-foreground">{icon}{label}</div>
            <div className="mt-1 min-w-0">{children}</div>
        </div>
    );
}

export function DetailTiles({ log, directID, p, sensitiveVisible, t }: { log: RelayLog; directID?: string; p: LogPresentation; sensitiveVisible: boolean; t: CardTranslations }) {
    const { endpointLines, requestAPIKeyName, userName, channelKeyRemark, reasoningEffort, attempts, StatusIcon,
        statusLabel, statusTextClass, upstreamPaths, humanErrorCode, attemptCount, isModelTest, humanUsageSource, humanUsageReason } = p;
    return (
        <div className="grid min-w-0 grid-cols-2 gap-2 md:grid-cols-6">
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
                    <div className="flex items-center gap-2">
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
            <DetailTile icon={<StatusIcon className="size-3.5" />} label={t('auditStatus')}><SafeText mode="wrap" value={statusLabel} className={cn("block text-xs font-semibold", statusTextClass)} /></DetailTile>
            {upstreamPaths.length > 0 && (
                <DetailTile icon={<ArrowRight className="size-3.5" />} label="上游路径"><div className="flex min-w-0 flex-col gap-1">
                    {upstreamPaths.map((path) => <MonoSafeText key={path} mode="wrap" value={path} className="block text-xs text-foreground" />)}
                </div></DetailTile>
            )}
            {humanErrorCode && <DetailTile icon={<AlertCircle className="size-3.5" />} label="错误原因"><SafeText mode="wrap" value={humanErrorCode} className="block text-xs font-semibold text-destructive" /></DetailTile>}
            <DetailTile icon={<RotateCw className="size-3.5" />} label={t('channelAttempts')}><MonoSafeText mode="wrap" value={String(attemptCount)} className="block text-xs font-semibold text-foreground" /></DetailTile>
            <DetailTile icon={<Pin className="size-3.5" />} label="会话粘连"><SafeText mode="wrap" value={log.route_sticky_hit ? '命中（沿用上次渠道）' : '未命中'} className="block text-xs font-semibold text-foreground" /></DetailTile>
            {!isModelTest && humanUsageSource && <DetailTile icon={<Cpu className="size-3.5" />} label="用量来源"><SafeText mode="wrap" value={humanUsageSource} className="block text-xs font-semibold text-foreground" /></DetailTile>}
            {!isModelTest && humanUsageReason && <DetailTile icon={<AlertCircle className="size-3.5" />} label="无用量原因"><SafeText mode="wrap" value={humanUsageReason} className="block text-xs text-amber-700 dark:text-amber-300" /></DetailTile>}
            {!isModelTest && <DetailTile icon={<Percent className="size-3.5" />} label={t('cacheHit')}><MonoSafeText mode="wrap" value={formatCacheRate(log.cache_hit_rate)} className="block text-xs font-semibold text-cyan-600 dark:text-cyan-400" /></DetailTile>}
            {!isModelTest && <DetailTile icon={<DollarSign className="size-3.5" />} label={t('cost')}><MonoSafeText mode="wrap" value={Number(log.cost).toFixed(6)} className="block whitespace-nowrap text-xs font-semibold tabular-nums text-emerald-600 dark:text-emerald-400" /></DetailTile>}
            {!isModelTest && ((log.base_input_price !== undefined && log.base_input_price > 0) || (log.base_output_price !== undefined && log.base_output_price > 0)) && (
                <DetailTile icon={<DollarSign className="size-3.5" />} label={t('basePrice')}><MonoSafeText mode="wrap" value={`$${(log.base_input_price ?? 0).toFixed(2)} / $${(log.base_output_price ?? 0).toFixed(2)} / 1M`} className="block whitespace-nowrap text-xs font-semibold tabular-nums text-muted-foreground" /></DetailTile>
            )}
        </div>
    );
}
