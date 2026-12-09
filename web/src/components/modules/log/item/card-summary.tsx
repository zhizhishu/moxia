import type { ReactNode } from 'react';
import { Brain, Clock, KeyRound, User, Zap } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { cn } from '@/lib/utils';
import { MonoSafeText } from '@/components/common/SafeText';
import { formatDuration, formatFirstToken, formatTime, formatTokensSummary, latencyTextColor, maskSensitive } from './format';
import type { CardTranslations, LogPresentation } from './presentation';

/**
 * 卡片信息带的四条语义带（band）：
 *   1 状态/端点/请求模型 → 渠道/实际模型            （item/LogRouteHeader.tsx）
 *   2 API Key/用户/客户端/Stream·Fast/审计·回显·被动（本文件 renderCardIdentity
 *     + item/LogRouteHeader.tsx）
 *   3 时间 · IP · Tokens · 思考档                  （本文件）
 *   4 首字/总耗时 · TPS · 费用（高亮）              （本文件）
 *
 * 手机端每条带是一个 `flex flex-wrap items-center gap-x-3 gap-y-1`，所以同一类
 * 信息横排在一条线上换行，而不是“一个徽标占一行”。桌面（md+）把 3/4 两条带并到
 * 同一行，仍是一眼能扫的密排行。
 */

/** 桌面用分隔点串联信息；手机隐藏分隔点，避免换行后出现行首孤点。 */
function Dot({ children, className }: { children: ReactNode; className?: string }) {
    return (
        <span className={cn('inline-flex min-w-0 items-center gap-1', className)}>
            <span aria-hidden className="hidden shrink-0 text-muted-foreground/50 md:inline">·</span>
            {children}
        </span>
    );
}

/** 第 2 条带的前半段：API Key + 用户（用户只给管理员看）。 */
export function renderCardIdentity(
    _log: RelayLog,
    p: LogPresentation,
    canViewDetails: boolean,
    sensitiveVisible: boolean,
    _t?: CardTranslations,
): ReactNode {
    const { requestAPIKeyName, userName } = p;
    if (!requestAPIKeyName && !(canViewDetails && userName)) return null;
    return (
        <>
            {requestAPIKeyName && (
                <span className="inline-flex shrink-0 items-center gap-2 whitespace-nowrap">
                    <KeyRound className="size-4 shrink-0 text-muted-foreground" />
                    <MonoSafeText value={maskSensitive(requestAPIKeyName, sensitiveVisible)} className="max-w-[9rem] truncate" />
                </span>
            )}
            {canViewDetails && userName && (
                <span className="inline-flex min-w-0 items-center gap-2">
                    <User className="size-4 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 max-w-[8rem] truncate" title={userName}>{userName}</span>
                </span>
            )}
        </>
    );
}

export function renderCardSummary(
    log: RelayLog,
    p: LogPresentation,
    _canViewDetails: boolean,
    _sensitiveVisible: boolean,
    tpsSlot: ReactNode,
    t: CardTranslations,
) {
    const { isModelTest, reasoningEffort } = p;
    const requestIp = log.request_ip?.trim() ?? '';
    // 首字只有「有限正数」才算测到；摘要与详情面板共用同一条规则（formatFirstToken）。
    const ftutText = formatFirstToken(log.ftut);
    const costText = Number(log.cost) > 0 ? `$${Number(log.cost).toFixed(6)}` : '$0.000000';
    return (
        <div className="flex min-w-0 flex-col gap-2 text-xs tabular-nums text-muted-foreground md:flex-row md:flex-wrap md:items-center md:gap-x-4 md:gap-y-1">
            {/* 第 3 条带：时间 · IP · Tokens · 思考档 */}
            <div data-log-band="3" className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                <span className="inline-flex shrink-0 items-center gap-2 whitespace-nowrap">
                    <Clock className="size-4 shrink-0 text-muted-foreground" />
                    <span>{formatTime(log.time)}</span>
                </span>
                {requestIp && (
                    <Dot>
                        <span className="min-w-0 break-all font-mono" title={requestIp}>{requestIp}</span>
                    </Dot>
                )}
                {!isModelTest && (
                    <Dot>
                        <span className="min-w-0 break-words" title={formatTokensSummary(log)}>{formatTokensSummary(log)}</span>
                    </Dot>
                )}
                {reasoningEffort && (
                    <Dot>
                        <Brain className="size-4 shrink-0 text-muted-foreground" />
                        <span className="whitespace-nowrap">{t('thinking')} {reasoningEffort}</span>
                    </Dot>
                )}
            </div>
            {/* 第 4 条带：首字 / 总耗时 · TPS · 费用（高亮） */}
            <div data-log-band="4" className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                <span className={cn('inline-flex shrink-0 items-center gap-2 whitespace-nowrap font-medium', latencyTextColor(log.ftut, 1500, 4000))}
                    title={`${t('firstToken')} ${ftutText}`}>
                    <Zap className="size-4 shrink-0" />
                    <span>{t('firstToken')} {ftutText}</span>
                </span>
                <Dot>
                    <span className={cn('inline-flex items-center gap-2 font-medium', latencyTextColor(log.use_time, 5000, 15000))}
                        title={`${t('totalTime')} ${formatDuration(log.use_time)}`}>
                        <Clock className="size-4 shrink-0 text-muted-foreground" />
                        <span className="whitespace-nowrap">{t('totalTime')} {formatDuration(log.use_time)}</span>
                    </span>
                </Dot>
                {tpsSlot}
                {!isModelTest && (
                    <Dot>
                        <span className="inline-flex items-center gap-2 whitespace-nowrap rounded-md bg-emerald-500/10 px-2 py-0 font-semibold tabular-nums text-emerald-600 dark:text-emerald-400"
                            title={`$${Number(log.cost || 0).toFixed(6)}`}>
                            <span>{costText}</span>
                        </span>
                    </Dot>
                )}
            </div>
        </div>
    );
}
