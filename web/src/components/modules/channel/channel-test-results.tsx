import { CheckCircle2, Loader2, XCircle } from 'lucide-react';
import { Button } from '@/components/ui/button';
import {
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
} from '@/components/ui/table';
import { cn } from '@/lib/utils';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import type { ModelTestResult } from '@/api/endpoints/model';
import { MODEL_TEST_ENDPOINT_LABELS, isAuditTestEndpoint, sanitizeChannelTestError, type ChannelTestEndpointMismatch, type ModelTestEndpoint } from '@/lib/channel-test';

export type CellStatus = 'testing' | 'success' | 'error';
export type CellResult = { status: CellStatus; ms?: number; error?: string; upstream_path?: string; response_preview?: string };
// 重复次数 > 1 时的逐格汇总（治日志刷屏：不逐条落库、对话框看统计）
export type CellSummary = {
    total: number;
    done: number;
    ok: number;
    capacity: number;
    timeout: number;
    other: number;
    msSum: number;
    capacityError?: string;
    timeoutError?: string;
    otherError?: string;
};

export type SummaryRowItem = { endpoint: ModelTestEndpoint; model: string; s: CellSummary };
export type ResultRowItem = { endpoint: ModelTestEndpoint; model: string; result: CellResult };

type FailureText = (key: 'log.mediaTasks.statusUnknown' | 'modelAudit.fingerprint.detail.reason.transport' |
    'liveRouting.timingGateway' | 'channel.form.testNoResult') => string;
type RedactionContext = {
    keys: { channel_key: string }[];
    base_urls: { url: string }[];
    custom_header?: { header_key: string; header_value: string }[];
    channel_proxy?: string | null;
};

// Only project safe display fields. Neither a proxy status nor a number in prose
// establishes which server returned an HTTP response.
export function channelTestFailureText(channel: RedactionContext, t: FailureText) {
    const clean = (value?: string) => {
        if (!value) return '';
        let text = value;
        const literals = channel.keys.map((key) => key.channel_key.trim());
        for (const h of channel.custom_header ?? []) {
            if (/auth|cookie|key|token|secret|password/i.test(h.header_key)) {
                literals.push(h.header_value.trim(), h.header_value.replace(/^(?:Basic|Bearer)\s+/i, '').trim());
            }
        }
        const hosts = new Set<string>();
        for (const url of [...channel.base_urls.map((base) => base.url), channel.channel_proxy]) {
            if (!url) continue;
            try {
                const parsed = new URL(url);
                hosts.add(parsed.hostname);
                literals.push(parsed.username, parsed.password);
            } catch { /* Unsaved drafts may contain partial URLs. */ }
        }
        for (const literal of literals.filter(Boolean).sort((a, b) => b.length - a.length)) {
            text = text.replaceAll(literal, '[…]');
        }
        text = sanitizeChannelTestError(text)
            .replace(/\b(Basic|Bearer)\s+[A-Za-z0-9+/_=.~%-]+/gi, '$1 […]')
            .replace(/\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\bAIza[\w-]{35}\b/g, '[…]')
            .replace(/\[[\da-f:.]*:[\da-f:.]+(?:%[\w.-]+)?\](?::\d+)?/gi, '[…]');
        // Catch a configured single-label host or uncommon TLD in a plain message.
        for (const host of hosts) {
            if (host) text = text.replace(new RegExp(host.replace(/[.*+?^$(){}|[\]\\]/g, '\\$&'), 'gi'), '[…]');
        }
        return text;
    };
    const statusText = (code: unknown, noResponse: boolean) => {
        if (typeof code === 'number' && Number.isInteger(code) && code >= 100 && code <= 599) return 'HTTP ' + code;
        return noResponse ? t('modelAudit.fingerprint.detail.reason.transport') : 'HTTP · ' + t('log.mediaTasks.statusUnknown');
    };
    return {
        clean,
        result(row?: ModelTestResult) {
            if (!row) return t('channel.form.testNoResult');
            const reason = clean(row.error);
            // The Go wire omits zero. Only the sender's explicit pre-response
            // transport failure is evidence; a bare timeout or skip is not.
            const sendFailed = row.status_code == null && /^send request: (?:\w+ "[^"]*": )?(?:dial (?:tcp|udp)\b|net\/http: timeout awaiting response headers\b)/i.test(row.error ?? '');
            const details = [statusText(row.status_code, row.status_code === 0 || sendFailed), reason].filter(Boolean).join(' · ');
            const lines = [details];
            for (const [index, attempt] of (row.attempts ?? []).entries()) {
                if (attempt.status === 'success') continue;
                const msg = clean(attempt.msg);
                if (msg && msg !== reason) {
                    const n = Number.isSafeInteger(attempt.attempt_num) && attempt.attempt_num > 0 ? attempt.attempt_num : index + 1;
                    lines.push('#' + n + ' · ' + msg);
                }
            }
            return lines.join('\n');
        },
        request(error: unknown) {
            const e = error as { name?: unknown; code?: unknown; message?: unknown } | null;
            const message = typeof e?.message === 'string' ? e.message : '';
            // Only ApiRequestError.code comes from response.status. A JSON parse
            // failure, for example, is not evidence that no response arrived.
            const code = e?.name === 'ApiRequestError' ? e.code : undefined;
            const noResponse = e?.name === 'TypeError' && /^(failed to fetch|load failed|networkerror when attempting to fetch resource\.?)$/i.test(message);
            return [t('liveRouting.timingGateway') + ' · ' + statusText(code, noResponse), clean(message)].filter(Boolean).join(' · ');
        },
    };
}

// 测试沿用渠道 profile，身份族按本次测试的有效渠道类型显示。
export const SHAPE_LABEL: Record<'codex' | 'claude' | 'generic', string> = {
    codex: 'codex CLI', claude: 'claude CLI', generic: '通用 UA',
};
export const SHAPE_CLASS: Record<'codex' | 'claude' | 'generic', string> = {
    codex: 'bg-primary/15 text-primary',
    claude: 'bg-amber-500/15 text-amber-600 dark:text-amber-400',
    generic: 'bg-muted text-muted-foreground',
};

// 失败归类，供汇总模式统计（容量满是上游坏窗口特征，单列出来）
export function classifyError(err?: string): 'capacity' | 'timeout' | 'other' {
    const e = err || '';
    if (/负载已(经)?达到?上限|已达上限|capacity|rate.?limit|429|529/i.test(e)) return 'capacity';
    if (/超时|timed?\s?out|timeout|deadline/i.test(e)) return 'timeout';
    return 'other';
}

const STREAM_NOTICE_NAMES: Partial<Record<ModelTestEndpoint, string>> = {
    custom: 'custom',
    openai_chat: 'chat',
    openai_responses: 'responses',
    anthropic_messages: 'claude',
    gemini_generate_content: 'gemini',
    openai_embeddings: 'Embeddings',
    openai_images_generations: '图片',
    openai_images_generations_stream: '流式出图',
    openai_decisions: '决策',
    openai_moderations: '审查',
    systemone: 'Jev (SystemOne)',
};

/** 把一组端点折成可读简称（去重、保持传入顺序），供流式行说明使用。 */
export function streamNoticeNames(endpoints: readonly ModelTestEndpoint[]): string {
    const names: string[] = [];
    for (const endpoint of endpoints) {
        const name = STREAM_NOTICE_NAMES[endpoint] ?? endpoint;
        if (!names.includes(name)) names.push(name);
    }
    return names.join(' / ');
}

/** 审计预览卡片：等宽、可断词、无横向溢出（390px 也不顶破）。 */
export const AUDIT_PREVIEW_CARD_CLASS =
    'mt-1 min-w-0 max-w-full whitespace-pre-wrap break-all rounded-lg border border-border/60 bg-muted/30 px-2 py-1 font-mono text-[11px] leading-relaxed';

/** 模型/接口不匹配的唯一提示面板（对话框与表单共用；点按钮才改选择，不自动发请求）。 */
export function renderChannelTestMismatchPanel(
    mismatches: ChannelTestEndpointMismatch[],
    onSwitch: (mismatch: ChannelTestEndpointMismatch) => void,
    disabled = false,
) {
    if (mismatches.length === 0) return null;
    return (
        <div className="min-w-0 max-w-full break-words space-y-1.5 rounded-xl border border-amber-500/40 bg-amber-500/10 p-2 text-[11px] leading-snug text-amber-800 dark:text-amber-300">
            <p className="min-w-0 max-w-full break-words font-semibold">以下模型与部分所选接口可能不匹配，可能被上游拒绝（仅提示，不会自动改发）</p>
            {mismatches.map((mismatch) => (
                <div key={mismatch.endpoint} className="min-w-0 max-w-full space-y-1">
                    <ul className="min-w-0 max-w-full list-disc pl-4">
                        {mismatch.models.map((model) => <li key={model} className="min-w-0 max-w-full break-all font-mono">{cleanOneMillionModelName(model)}</li>)}
                    </ul>
                    <p className="min-w-0 max-w-full break-words">推荐接口：{MODEL_TEST_ENDPOINT_LABELS[mismatch.endpoint]}（<span className="break-all font-mono">{mismatch.path}</span>）。</p>
                    {mismatch.caveat && <p className="min-w-0 max-w-full break-words">{mismatch.caveat}</p>}
                    <Button type="button" variant="outline" size="sm" data-compact="true" disabled={disabled}
                        className="h-auto min-w-0 max-w-full whitespace-normal break-words rounded-lg px-2 py-1 text-left text-[11px] leading-snug"
                        onClick={() => onSwitch(mismatch)}>
                        改用 {MODEL_TEST_ENDPOINT_LABELS[mismatch.endpoint]} 测这 {mismatch.models.length} 个模型
                    </Button>
                </div>
            ))}
        </div>
    );
}

const TABLE_WRAP_CLASS =
    'overflow-hidden rounded-xl border border-border/60 [&_thead]:max-sm:hidden [&_tbody]:max-sm:block [&_tr]:max-sm:grid [&_tr]:max-sm:grid-cols-2 [&_td]:max-sm:block [&_td]:max-sm:min-w-0 [&_td:nth-child(3)]:max-sm:col-span-2 [&_td:last-child]:max-sm:col-span-2';

export function renderChannelTestSummaryTable(summaryRows: SummaryRowItem[]) {
    if (summaryRows.length === 0) return null;
    return (
        <div className={TABLE_WRAP_CLASS}>
            <Table>
                <TableHeader>
                    <TableRow>
                        <TableHead className="w-24">端点</TableHead>
                        <TableHead>模型</TableHead>
                        <TableHead className="w-28">成功率</TableHead>
                        <TableHead>失败分类</TableHead>
                    </TableRow>
                </TableHeader>
                <TableBody>
                    {summaryRows.map(({ endpoint, model, s }) => {
                        const rate = s.total > 0 ? Math.round((s.ok / s.total) * 100) : 0;
                        const avg = s.ok > 0 ? (s.msSum / s.ok / 1000).toFixed(2) : null;
                        const rateColor = rate >= 90 ? 'text-emerald-600 dark:text-emerald-400' : rate >= 50 ? 'text-amber-600 dark:text-amber-400' : 'text-destructive';
                        const barColor = rate >= 90 ? 'bg-emerald-500' : rate >= 50 ? 'bg-amber-500' : 'bg-destructive';
                        return (
                            <TableRow key={`sum|${endpoint}|${model}`}>
                                <TableCell className="text-xs break-words text-muted-foreground">{MODEL_TEST_ENDPOINT_LABELS[endpoint]}</TableCell>
                                <TableCell className="max-w-[15rem] break-all align-top font-mono text-xs max-sm:max-w-none max-sm:whitespace-normal">{cleanOneMillionModelName(model)}</TableCell>
                                <TableCell>
                                    <div className="flex items-center gap-1.5">
                                        <span className={cn('text-xs font-semibold', rateColor)}>{s.ok}/{s.total}</span>
                                        {avg && <span className="text-[10px] text-muted-foreground">·{avg}s</span>}
                                    </div>
                                    <div className="mt-1 h-1 w-full overflow-hidden rounded-full bg-muted">
                                        <div className={cn('h-full transition-all', barColor)} style={{ width: `${rate}%` }} />
                                    </div>
                                </TableCell>
                                <TableCell className="align-top text-xs text-muted-foreground">
                                    {s.done < s.total ? (
                                        <span className="inline-flex items-center gap-1"><Loader2 className="size-3 animate-spin" />{s.done}/{s.total}</span>
                                    ) : (s.capacity + s.timeout + s.other) === 0 ? (
                                        <span className="font-semibold text-emerald-600 dark:text-emerald-400">全通过</span>
                                    ) : (
                                        <div className="space-y-1.5">
                                            {s.capacity > 0 && (
                                                <div>
                                                    <span className="text-amber-600 dark:text-amber-400">容量满 {s.capacity}</span>
                                                    {s.capacityError && (
                                                        <div className="mt-0.5 whitespace-pre-wrap break-words text-[10.5px] leading-snug text-muted-foreground/80" title={s.capacityError}>{s.capacityError}</div>
                                                    )}
                                                </div>
                                            )}
                                            {s.timeout > 0 && (
                                                <div>
                                                    <span className="text-destructive">超时 {s.timeout}</span>
                                                    {s.timeoutError && (
                                                        <div className="mt-0.5 whitespace-pre-wrap break-words text-[10.5px] leading-snug text-muted-foreground/80" title={s.timeoutError}>{s.timeoutError}</div>
                                                    )}
                                                </div>
                                            )}
                                            {s.other > 0 && (
                                                <div>
                                                    <span>其它 {s.other}</span>
                                                    {s.otherError && (
                                                        <div className="mt-0.5 whitespace-pre-wrap break-words text-[10.5px] leading-snug text-muted-foreground/80" title={s.otherError}>{s.otherError}</div>
                                                    )}
                                                </div>
                                            )}
                                        </div>
                                    )}
                                </TableCell>
                            </TableRow>
                        );
                    })}
                </TableBody>
            </Table>
            {summaryRows.some((r) => r.s.capacity > 0) && (
                <div className="border-t border-border/50 px-3 py-2 text-[10.5px] leading-relaxed text-muted-foreground">
                    「容量满」= 上游满载拒绝（上游坏窗口）。<b className="text-foreground">这是真实的失败次数、非假数据、也不是渠道故障</b>，稍后重试即可。
                </div>
            )}
        </div>
    );
}

export function renderChannelTestResultTable(resultRows: ResultRowItem[]) {
    if (resultRows.length === 0) return null;
    return (
        <div className={TABLE_WRAP_CLASS}>
            <Table>
                <TableHeader>
                    <TableRow>
                        <TableHead className="w-24">端点</TableHead>
                        <TableHead>模型</TableHead>
                        <TableHead className="w-20">状态</TableHead>
                        <TableHead>结果</TableHead>
                    </TableRow>
                </TableHeader>
                <TableBody>
                    {resultRows.map(({ endpoint, model, result }) => (
                        <TableRow key={`${endpoint}|${model}`}>
                            <TableCell className="text-xs break-words text-muted-foreground">{MODEL_TEST_ENDPOINT_LABELS[endpoint]}</TableCell>
                            <TableCell className="max-w-[15rem] break-all align-top font-mono text-xs max-sm:max-w-none max-sm:whitespace-normal">{cleanOneMillionModelName(model)}</TableCell>
                            <TableCell>
                                {result.status === 'testing' ? (
                                    <span className="inline-flex items-center gap-1 text-xs text-muted-foreground"><Loader2 className="size-3 animate-spin" />测试中</span>
                                ) : result.status === 'success' ? (
                                    <span className="inline-flex items-center gap-1 text-xs font-semibold text-emerald-600 dark:text-emerald-400"><CheckCircle2 className="size-3" />成功</span>
                                ) : (
                                    <span className="inline-flex items-center gap-1 text-xs font-semibold text-destructive"><XCircle className="size-3" />失败</span>
                                )}
                            </TableCell>
                            <TableCell className="min-w-0 whitespace-pre-wrap break-words align-top text-xs text-muted-foreground" title={result.error}>
                                {result.status === 'success' ? (result.ms != null ? `${(result.ms / 1000).toFixed(2)}s` : '-') : (result.error || '-')}
                                {result.upstream_path && <div className="mt-1 break-all font-mono">实际路径：{result.upstream_path}</div>}
                                {result.response_preview && (isAuditTestEndpoint(endpoint) ? (
                                    <div className={AUDIT_PREVIEW_CARD_CLASS}>{result.response_preview}</div>
                                ) : (
                                    <div className="mt-1 min-w-0 break-words">{result.response_preview}</div>
                                ))}
                            </TableCell>
                        </TableRow>
                    ))}
                </TableBody>
            </Table>
        </div>
    );
}
