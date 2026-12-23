'use client';
import type { RequestState } from '@/api/endpoints/log';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { ChevronRight, Loader2, X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { SyntheticEvent } from 'react';
import { ClientBadge } from '../../../lib/client-icons';
import { humanizeClient } from './humanize';
import { liveOutputView } from '../../../api/endpoints/log/hooks/request-state-feed';

export function renderLiveStateRow(state: RequestState, { abortingIDs, rescuingIDs, isAdmin, t, tLog, onToggle, abortRunning, rescueRunning }: {
    abortingIDs: Set<number>; rescuingIDs: Set<number>; isAdmin: boolean;
    t: ReturnType<typeof useTranslations>;
    tLog: ReturnType<typeof useTranslations>;
    /** 虚拟列表用：原生 details 的展开/收起（平铺不传——自然流不需要重测高度）。 */
    onToggle?: (event: SyntheticEvent<HTMLDetailsElement>) => void;
    abortRunning: (state: RequestState) => Promise<void>; rescueRunning: (state: RequestState) => Promise<void>;
}) {
const stopping = abortingIDs.has(state.id);
                    const startedTimestamp = new Date(state.started_at).getTime();
                    const elapsedSeconds = Number.isFinite(startedTimestamp)
                        ? Math.max(0, Math.round(((state.finished_at ? new Date(state.finished_at).getTime() : Date.now()) - startedTimestamp) / 1000))
                        : null;
                    // round/sending/渠道都是调度事实：普通用户拿到的 DTO 里根本没有这些键（字段白名单），
                    // 所以徽标/副标题/详情格子也一律只看公开状态，否则不仅会露出“第几轮”，还会把
                    // “多次尝试”当自动救援去解释。
                    const isRescue = isAdmin && (Boolean(state.intervention_id) || (state.round ?? 0) > 1);
                    const totalAttempts = Math.max(state.round ?? 0, state.attempts?.length ?? 1);
                    const retries = Math.max(0, totalAttempts - 1);
                    // 身份：summary 优先裸可读名，没名字才走已有翻译回退「用户 #N」/「Key #N」；
                    // 详情格子用不带前缀的完整值（格子标题已经说明是谁）。两样都没有就整段不渲染。
                    const userName = (state.user_name ?? '').trim();
                    const apiKeyName = (state.api_key_name ?? '').trim();
                    const userValue = userName || (state.user_id ? `#${state.user_id}` : '');
                    const keyValue = apiKeyName || (state.api_key_id ? `#${state.api_key_id}` : '');
                    const userText = userName || (state.user_id ? tLog('list.chips.user', { name: `#${state.user_id}` }) : '');
                    const keyText = apiKeyName || (state.api_key_id ? tLog('list.chips.key', { name: `#${state.api_key_id}` }) : '');
                    const clientLabel = humanizeClient(state.request_user_agent);
                    // 实时进度三态：未知（等待首字）/ 估算 / 上游流内自报累计。
                    // 心跳与开场帧既不算首字也不算 token（后端只数真实业务输出）。
                    const output = liveOutputView(state);
                    const outputLabel = output.tokens === null
                        ? t('outputTokensUnknown')
                        : output.source === 'estimated'
                            ? t('outputTokensEstimated', { tokens: output.tokens })
                            : t('outputTokens', { tokens: output.tokens });
                    const firstOutputLabel = output.firstOutputMs === null
                        ? t('firstOutputPending')
                        : t('firstOutput', { ms: output.firstOutputMs });
                    const rescueRounds = state.rescue_rounds ?? 0;
                    return (
                        // 每条在途请求是一张米纸卡：亮色 bg-background / 暗色 bg-muted，左侧 3px 状态线
                        // （普通鼠尾草 / 救援琥珀）；details 与中止按钮共享同一圈边界与底色。
                        // 不做位移/缩放/闪烁动画（虚拟行测量不等动画，文字也不该忽明忽暗）。
                        <div
                            key={state.id}
                            className={cn(
                                'flex min-w-0 max-w-full items-start gap-2 rounded-xl border border-border border-l-[3px] bg-background dark:bg-muted p-1',
                                isRescue ? 'border-l-amber-500' : 'border-l-primary'
                            )}
                        >
                            <details className="group min-w-0 flex-1" onToggle={onToggle}>
                                {/* 主行（模型 / 时间）高度就是中止按钮的目标高度：手机 44px、桌面 32px。
                                    summary 不加纵向内距，主行从卡片顶部起算，于是 details 外的 stop 与主行
                                    同高同顶 → 中线自然对齐，不用绝对定位也不用任何位移魔数。
                                    身份/状态在下一行自然流，手机两栏、sm 起三栏的栅格保持不变。 */}
                                <summary className="grid min-w-0 max-w-full cursor-pointer list-none grid-cols-[minmax(0,1fr)_auto] select-none items-center gap-x-2 gap-y-1 rounded-lg px-2 pb-1 outline-none [-webkit-tap-highlight-color:transparent] hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
                                    <span className="col-start-1 row-start-1 flex h-11 min-w-0 items-center gap-2 sm:h-8">
                                        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground transition-transform duration-200 ease-out group-open:rotate-90 group-hover:text-foreground" />
                                        {isRescue ? (
                                            <Badge className="shrink-0 bg-amber-500 text-[10px] text-amber-950">
                                                {t('autoRescue')}
                                            </Badge>
                                        ) : (
                                            <Badge className="shrink-0 bg-sky-600 text-[10px] text-white">
                                                {t('running')}
                                            </Badge>
                                        )}
                                        <span className="min-w-0 truncate font-mono text-xs" title={state.model}>
                                            {state.model || 'unknown'}
                                        </span>
                                        {clientLabel && <ClientBadge ua={state.request_user_agent} label={clientLabel} className="shrink-0 max-w-[140px]" />}
                                    </span>
                                    <span className={cn('col-span-2 row-start-2 min-w-0 truncate text-xs sm:col-span-1 sm:col-start-2 sm:row-start-1', isRescue ? 'text-amber-600 dark:text-amber-300' : 'text-sky-600 dark:text-sky-300')}>
                                        {isAdmin && state.sending && state.target_channel
                                            ? state.target_channel
                                            : isAdmin && (state.round ?? 0) > 1
                                                ? t('retryRound', { count: state.round ?? 0 })
                                                : t('requesting')}
                                    </span>
                                    <time dateTime={state.started_at} className="col-start-2 row-start-1 flex h-11 shrink-0 items-center justify-end whitespace-nowrap text-xs tabular-nums text-muted-foreground sm:col-start-3 sm:h-8">
                                        {new Date(state.started_at).toLocaleTimeString()}
                                    </time>
                                    {/* 身份段：用户名 / Key 名各占一个可收缩 + truncate 的槽，各带自己的完整 title；
                                        两者都有才有「·」并为对方留宽（用户名封顶 65% 且 shrink-0）：短名紧凑不被超长 Key
                                        反向挤压，超长用户名也吃不到 Key 的位置；只有一个时独占整行，都没有时整段不渲染。 */}
                                    {(userText || keyText) ? (
                                        <span className="col-span-2 col-start-1 row-start-3 flex min-w-0 max-w-full items-center gap-1 text-[11px] text-muted-foreground sm:col-span-3 sm:row-start-2">
                                            {userText ? (
                                                <span className={cn('min-w-0 truncate', keyText && 'max-w-[65%] shrink-0')} title={userText}>{userText}</span>
                                            ) : null}
                                            {userText && keyText ? <span aria-hidden className="shrink-0">·</span> : null}
                                            {keyText ? (
                                                <span className="min-w-0 truncate" title={keyText}>{keyText}</span>
                                            ) : null}
                                        </span>
                                    ) : null}
                                </summary>
                                <div className="details-content min-w-0 max-w-full space-y-2 px-2 pb-2 pt-1 text-xs">
                                    {isAdmin && (
                                        <Button variant="outline" size="sm" className="h-9 text-xs sm:h-7"
                                            disabled={!state.rescuable || stopping || rescuingIDs.has(state.id)}
                                            onClick={(event) => { event.stopPropagation(); rescueRunning(state); }}
                                            title={state.rescuable ? '停止当前尝试，保留请求并交给自动救援' : '仅未开始返回内容的运行请求可转救援'}
                                            aria-busy={rescuingIDs.has(state.id)}>
                                            {rescuingIDs.has(state.id) ? (<><Loader2 className="size-3.5 animate-spin" />正在转入…</>) : '转自动救援'}
                                        </Button>
                                    )}
                                    <div className="grid min-w-0 max-w-full grid-cols-2 gap-2 rounded-md border border-border bg-secondary dark:bg-background p-2 sm:grid-cols-4">
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">端点</span>
                                            <p className="break-all font-mono text-foreground" title={state.endpoint}>{state.endpoint || '-'}</p>
                                        </div>
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">模型</span>
                                            <p className="break-all font-mono text-foreground" title={state.model}>{state.model || '-'}</p>
                                        </div>
                                        {clientLabel ? (
                                            <div className="min-w-0">
                                                <span className="text-[10px] text-muted-foreground">客户端</span>
                                                <p className="break-words text-foreground" title={clientLabel}>{clientLabel}</p>
                                            </div>
                                        ) : null}
                                        {/* 用户/Key 的详情格子与 summary 分层：这里给完整值、可换行，不截断。 */}
                                        {userValue ? (
                                            <div className="min-w-0">
                                                <span className="text-[10px] text-muted-foreground">{tLog('liveTab.userPrefix')}</span>
                                                <p className="break-words text-foreground" title={userValue}>{userValue}</p>
                                            </div>
                                        ) : null}
                                        {keyValue ? (
                                            <div className="min-w-0">
                                                <span className="text-[10px] text-muted-foreground">Key</span>
                                                <p className="break-words text-foreground" title={keyValue}>{keyValue}</p>
                                            </div>
                                        ) : null}
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">开始时间</span>
                                            <p className="truncate tabular-nums text-foreground">{new Date(state.started_at).toLocaleTimeString()}</p>
                                        </div>
                                        {/* 实时进度：只有真正到达下游的业务输出才算（心跳不算首字、不算 token）。 */}
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">{t('outputTokensLabel')}</span>
                                            <p className="truncate tabular-nums text-foreground" title={outputLabel}>{outputLabel}</p>
                                        </div>
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">{t('firstOutputLabel')}</span>
                                            <p className="truncate tabular-nums text-foreground">{firstOutputLabel}</p>
                                        </div>
                                        {isAdmin && (
                                            <div className="min-w-0">
                                                <span className="text-[10px] text-muted-foreground">{t('roundLabel')}</span>
                                                <p className="truncate tabular-nums text-foreground">
                                                    {t('round', { count: state.round ?? 0 })}
                                                    {rescueRounds > 0 && (
                                                        <span className="text-amber-600 dark:text-amber-400">
                                                            {' · '}{t('rescueRounds', { count: rescueRounds })}
                                                        </span>
                                                    )}
                                                </p>
                                            </div>
                                        )}
                                        {state.request_id ? (
                                            <div className="min-w-0">
                                                <span className="text-[10px] text-muted-foreground">请求 ID</span>
                                                <p className="truncate font-mono text-foreground" data-live-request-id title={state.request_id}>{state.request_id}</p>
                                            </div>
                                        ) : null}
                                        <div className="min-w-0">
                                            <span className="text-[10px] text-muted-foreground">状态 / 耗时</span>
                                            <p className="truncate tabular-nums text-foreground">
                                                <span className={state.status === 'running' ? 'font-medium text-sky-600 dark:text-sky-400' : 'text-muted-foreground'}>
                                                    {state.status}
                                                </span>
                                                {elapsedSeconds !== null && (
                                                    <span className={elapsedSeconds > 30 ? 'font-bold text-amber-600 dark:text-amber-400' : 'text-muted-foreground'}>
                                                        {' · '}{elapsedSeconds}s
                                                    </span>
                                                )}
                                            </p>
                                        </div>
                                        {isAdmin && state.intervention_id && (
                                            <div className="col-span-2 min-w-0 sm:col-span-4">
                                                <span className="text-[10px] text-muted-foreground">救援 ID</span>
                                                <p className="truncate font-mono text-amber-600 dark:text-amber-400" title={state.intervention_id}>
                                                    {state.intervention_id}
                                                </p>
                                            </div>
                                        )}
                                    </div>
                                    {isAdmin && state.error && <p className="break-words text-destructive">{state.error}</p>}

                                    {isAdmin && (
                                        <div className="divide-y divide-border rounded border border-border bg-secondary dark:bg-background px-2 py-1">
                                            <div className="flex items-center justify-between py-1 text-[11px] font-medium text-muted-foreground tabular-nums">
                                                <span>渠道尝试 ({state.attempts?.length ?? 0})</span>
                                                <span className="tabular-nums">总调用 {totalAttempts} 次 · 重试 {retries} 次</span>
                                            </div>
                                            {(state.attempts ?? []).map((attempt, index) => (
                                                <div key={`${attempt.round}-${index}`} className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 py-1 text-xs">
                                                    <span className="min-w-0 break-all">
                                                        #{attempt.round} {attempt.channel_name || 'Channel'}
                                                        {attempt.upstream_model && (
                                                            <span className="ml-1 font-mono text-[11px] text-muted-foreground">
                                                                ({attempt.upstream_model})
                                                            </span>
                                                        )}
                                                    </span>
                                                    <span className="shrink-0 tabular-nums text-muted-foreground">
                                                        {attempt.status} {attempt.latency_ms !== undefined ? `${attempt.latency_ms}ms` : ''}
                                                    </span>
                                                    {attempt.error_msg && (
                                                        <p className="w-full break-words text-[11px] text-destructive">{attempt.error_msg}</p>
                                                    )}
                                                </div>
                                            ))}
                                        </div>
                                    )}
                                </div>
                            </details>
                            {isAdmin && (
                                // 中止 × 留在 details 之外独立可点（不会顺手展开），与主行同高同顶：手机 44px、桌面 32px。
                                <Button
                                    variant="ghost"
                                    size="icon"
                                    className="size-11 shrink-0 self-start text-destructive hover:text-destructive sm:size-8"
                                    disabled={stopping}
                                    onClick={(event) => { event.stopPropagation(); abortRunning(state); }}
                                    title={t('stop')}
                                    aria-label={t('stop')}
                                    aria-busy={stopping}
                                >
                                    {stopping ? <Loader2 className="size-4 animate-spin sm:size-3.5" /> : <X className="size-4 sm:size-3.5" />}
                                </Button>
                            )}
                        </div>
                    );
}
