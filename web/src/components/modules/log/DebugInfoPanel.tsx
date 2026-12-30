'use client';

import { useState, type ReactNode } from 'react';
import { Bug, ChevronDown, ChevronUp } from 'lucide-react';
import { CopyIconButton } from '@/components/common/CopyButton';
import { cn } from '@/lib/utils';
import type { RelayLogDebugCall, RelayLogDebugHeader, RelayLogDebugInfo } from '@/api/endpoints/log';
import {
    debugCallTone,
    debugMs,
    debugRouteModeLabel,
    debugRouteStageLabel,
    debugTimingRows,
    hasDebugInfo,
    splitRouteTrace,
} from './debug-info';

/**
 * 管理员详情：普通模式也可带 HTTP 失败文档，协议头和选路信息则按调试模式附加。
 * 列表和实时流不带这些字段。正文按收到的文本展示和复制，不解析、不重排。
 * 默认折叠：多数时候看的是请求/响应正文，调试详情点开才看。
 */
export function DebugInfoPanel({ info, defaultOpen = false }: { info?: RelayLogDebugInfo | null; defaultOpen?: boolean }) {
    const [open, setOpen] = useState(defaultOpen);
    if (!hasDebugInfo(info)) return null;
    const calls = info.calls ?? [];
    const timing = debugTimingRows(info);

    return (
        <div className="shrink-0 overflow-hidden rounded-lg border border-amber-500/30 bg-amber-500/[0.04]">
            <button
                type="button"
                onClick={() => setOpen(!open)}
                aria-expanded={open}
                className="flex w-full min-w-0 items-center gap-2 px-4 py-3 text-left transition-colors hover:bg-amber-500/10"
            >
                <Bug className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
                <span className="text-sm font-medium text-foreground">调试详情</span>
                <span className="min-w-0 truncate text-xs text-muted-foreground">
                    已记录 {calls.length} 次转发 · 总耗时 {debugMs(info.timing?.total_ms)}
                </span>
                <span className="ml-auto shrink-0">
                    {open ? <ChevronUp className="size-4 text-muted-foreground" /> : <ChevronDown className="size-4 text-muted-foreground" />}
                </span>
            </button>
            {open && (
                <div className="flex min-w-0 flex-col gap-4 border-t border-amber-500/20 p-3">
                    <section className="min-w-0">
                        <SectionTitle>耗时</SectionTitle>
                        <div className="grid grid-cols-3 gap-2 md:grid-cols-6">
                            {timing.map((row) => (
                                <div key={row.key} className="min-w-0 rounded-md border border-border/60 bg-card/60 px-2 py-2">
                                    <div className="truncate text-[10px] text-muted-foreground">{row.key === 'calls' ? '已记录转发' : row.label}</div>
                                    <div className="truncate font-mono text-xs tabular-nums text-foreground">{row.value}</div>
                                </div>
                            ))}
                        </div>
                    </section>

                    {(info.routes?.length ?? 0) > 0 && (
                        <section className="min-w-0">
                            <SectionTitle>渠道选择</SectionTitle>
                            <div className="flex flex-col gap-2">
                                {info.routes!.map((route, i) => (
                                    <RouteBlock key={`${route.stage}-${i}`} route={route} />
                                ))}
                            </div>
                        </section>
                    )}

                    {calls.length > 0 && (
                        <section className="min-w-0">
                            <SectionTitle>转发记录（按发送顺序）</SectionTitle>
                            <ol className="flex flex-col gap-2">
                                {calls.map((call, i) => (
                                    <CallCard key={i} index={i} call={call} />
                                ))}
                            </ol>
                        </section>
                    )}

                    {(info.inbound_headers?.length ?? 0) > 0 && (
                        <HeaderToggle label="客户端请求头" headers={info.inbound_headers!} />
                    )}

                    <p className="text-[11px] leading-5 text-muted-foreground">
                        调试详情仅管理员可见，保留 3 天。
                        {info.truncated ? ' 部分调试信息不完整。' : ''}
                        {info.dropped_calls ? ` 有 ${info.dropped_calls} 次转发未记录。` : ''}
                    </p>
                </div>
            )}
        </div>
    );
}

function SectionTitle({ children }: { children: ReactNode }) {
    return <div className="mb-2 text-xs font-medium text-muted-foreground">{children}</div>;
}

function RouteBlock({ route }: { route: NonNullable<RelayLogDebugInfo['routes']>[number] }) {
    const [showTrace, setShowTrace] = useState(false);
    const lines = splitRouteTrace(route.trace);
    return (
        <div className="min-w-0 rounded-md border border-border/60 bg-card/60 px-3 py-2 text-xs">
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                <span className="font-medium text-foreground">{debugRouteStageLabel(route.stage)}</span>
                {route.group_name && <span className="min-w-0 break-all text-muted-foreground">分组 {route.group_name}</span>}
                <span className="rounded bg-primary/10 px-2 py-1 text-[11px] font-medium text-primary">{debugRouteModeLabel(route.mode)}</span>
                <span className="text-muted-foreground">候选 {route.candidates} 个</span>
                {route.sticky && <span className="text-muted-foreground">沿用上次渠道</span>}
            </div>
            {lines.length > 0 && (
                <>
                    <button
                        type="button"
                        onClick={() => setShowTrace(!showTrace)}
                        className="mt-2 text-[11px] text-primary hover:underline max-md:-ml-1 max-md:inline-flex max-md:h-11 max-md:items-center max-md:px-1"
                    >
                        {showTrace ? '收起排序原因' : '查看排序原因'}
                    </button>
                    {showTrace && (
                        <ul className="mt-1 space-y-1 font-mono text-[11px] leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                            {lines.map((line, i) => (
                                <li key={i}>{line}</li>
                            ))}
                        </ul>
                    )}
                </>
            )}
        </div>
    );
}

function failureBodyStatus({ error_body_state: state, error_body: body, status }: RelayLogDebugCall) {
    const retained = body ? '，仅保留片段' : '，未保留正文';
    switch (state) {
        case 'complete': return body ? '完整' : '已读完，正文为空';
        case 'not_read': return '未读取正文';
        case 'incomplete': return `读取未完成${retained}`;
        case 'size_limit': return `超过单份正文大小上限${retained}`;
        case 'row_limit': return `达到本条日志的正文总量上限${retained}`;
        case 'read_error': return '读取正文失败';
        case 'unsupported_encoding': return '不支持此响应编码';
        case 'non_text': return '正文不是可展示的文本';
        default:
            if (state) return `未知采集状态：${state}`;
            if (body) return '未记录完整性';
            return status && (status < 200 || status >= 300) ? '未记录正文和读取状态' : null;
    }
}

function FailureText({ label, status, text }: { label: string; status?: string; text?: string }) {
    return (
        <section aria-label={label} className="mt-2 min-w-0">
            <div className="flex flex-wrap items-center gap-x-2 text-[11px] text-muted-foreground">
                <span className="font-medium text-foreground">{label}</span>
                {status && <span>{status}</span>}
                {text && (
                    <CopyIconButton
                        text={text}
                        className="ml-auto inline-flex size-8 items-center justify-center rounded-md hover:bg-muted hover:text-foreground max-md:size-11"
                        copyIconClassName="size-4"
                        checkIconClassName="size-4"
                    />
                )}
            </div>
            {text && (
                <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap rounded-lg p-2 font-mono text-[11px] leading-5 text-foreground/90 [overflow-wrap:anywhere]" data-slot="code-region">
                    {text}
                </pre>
            )}
        </section>
    );
}

function CallCard({ call, index }: { call: RelayLogDebugCall; index: number }) {
    const tone = debugCallTone(call.status, call.error);
    const bodyStatus = failureBodyStatus(call);
    return (
        <li
            className={cn(
                'min-w-0 rounded-md border px-3 py-2 text-xs',
                tone === 'ok' && 'border-primary/20 bg-primary/5',
                tone === 'warn' && 'border-amber-500/30 bg-amber-500/5',
                tone === 'error' && 'border-destructive/30 bg-destructive/5',
            )}
        >
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                <span className="font-mono text-muted-foreground">#{index + 1}</span>
                <span className="min-w-0 break-all font-medium text-foreground">{call.channel_name || `渠道 ${call.channel_id}`}</span>
                {call.channel_key_id ? <span className="text-muted-foreground">Key #{call.channel_key_id}</span> : null}
                <span
                    className={cn(
                        'rounded px-2 py-1 font-mono text-[11px] font-medium',
                        tone === 'ok' && 'bg-primary/10 text-primary',
                        tone === 'warn' && 'bg-amber-500/15 text-amber-700 dark:text-amber-300',
                        tone === 'error' && 'bg-destructive/10 text-destructive',
                    )}
                >
                    {call.status ? call.status : '无响应'}
                </span>
                <span className="ml-auto shrink-0 font-mono text-[11px] tabular-nums text-muted-foreground">
                    +{debugMs(call.start_ms)} 发出 · 等待响应 {debugMs(call.header_ms)}
                </span>
            </div>
            {call.url && (
                <div className="mt-1 font-mono text-[11px] text-muted-foreground [overflow-wrap:anywhere]">
                    {call.method ? `${call.method} ` : ''}{call.url}
                </div>
            )}
            {call.error && <FailureText label="传输错误" text={call.error} />}
            {bodyStatus && <FailureText label="上游失败原文" status={bodyStatus} text={call.error_body} />}
            {(call.notes?.length ?? 0) > 0 && (
                <ul className="mt-2 space-y-1 text-[11px] text-amber-700 dark:text-amber-300">
                    {call.notes!.map((note, i) => (
                        <li key={i}>→ {note}</li>
                    ))}
                </ul>
            )}
            <div className="mt-2 flex flex-wrap gap-2">
                {(call.request_headers?.length ?? 0) > 0 && <HeaderToggle label="发出的请求头" headers={call.request_headers!} compact />}
                {(call.response_headers?.length ?? 0) > 0 && <HeaderToggle label="收到的响应头" headers={call.response_headers!} compact />}
            </div>
        </li>
    );
}

function HeaderToggle({ label, headers, compact = false }: { label: string; headers: RelayLogDebugHeader[]; compact?: boolean }) {
    const [open, setOpen] = useState(false);
    return (
        <div className={cn('min-w-0', open && 'basis-full')}>
            <button
                type="button"
                onClick={() => setOpen(!open)}
                aria-expanded={open}
                className={cn(
                    'inline-flex items-center gap-1 rounded-md border border-border/70 bg-background/60 px-2 text-[11px] text-muted-foreground transition-colors hover:text-foreground',
                    // 手机上至少 44px 高，拇指好点。
                    compact ? 'h-7 max-md:h-11' : 'h-8 max-md:h-11',
                )}
            >
                {label}（{headers.length}）
                {open ? <ChevronUp className="size-3" /> : <ChevronDown className="size-3" />}
            </button>
            {open && (
                <dl className="mt-2 grid min-w-0 grid-cols-1 gap-x-3 gap-y-1 rounded-lg p-2 font-mono text-[11px] leading-5 md:grid-cols-[minmax(8rem,max-content)_1fr]" data-slot="code-region">
                    {headers.map((h, i) => (
                        <div key={`${h.name}-${i}`} className="contents">
                            <dt className="text-muted-foreground [overflow-wrap:anywhere]">{h.name}</dt>
                            <dd
                                className={cn(
                                    'mb-1 min-w-0 [overflow-wrap:anywhere] md:mb-0',
                                    h.value === '[已隐藏]' ? 'italic text-muted-foreground' : 'text-foreground/90',
                                )}
                            >
                                {h.value}
                            </dd>
                        </div>
                    ))}
                </dl>
            )}
        </div>
    );
}
