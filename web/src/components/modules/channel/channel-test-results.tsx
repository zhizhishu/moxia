import { CheckCircle2, Loader2, XCircle } from 'lucide-react';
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
import { MODEL_TEST_ENDPOINT_LABELS, type ModelTestEndpoint } from '@/lib/channel-test';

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
    systemone: '决策（SystemOne）',
};

/** 把一组端点折成可读简称（去重、保持计划顺序），供流式行说明使用。 */
export function streamNoticeNames(endpoints: readonly ModelTestEndpoint[]): string {
    const names: string[] = [];
    for (const endpoint of endpoints) {
        const name = STREAM_NOTICE_NAMES[endpoint] ?? endpoint;
        if (!names.includes(name)) names.push(name);
    }
    return names.join(' / ');
}

/** 专用端点真实打到的上游路径：自动匹配条里如实标出来，别让人猜。 */
export const DEDICATED_ENDPOINT_PATHS: Partial<Record<ModelTestEndpoint, string>> = {
    openai_embeddings: '/v1/embeddings',
    openai_decisions: '/v1/decisions',
    openai_moderations: '/v1/moderations',
};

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
                            <TableCell className="whitespace-pre-wrap break-words align-top text-xs text-muted-foreground" title={result.error}>
                                {result.status === 'success' ? (result.ms != null ? `${(result.ms / 1000).toFixed(2)}s` : '-') : (result.error || '-')}
                                {result.upstream_path && <div className="mt-1 break-all font-mono">实际路径：{result.upstream_path}</div>}
                                {result.response_preview && <div className="mt-1">{result.response_preview}</div>}
                            </TableCell>
                        </TableRow>
                    ))}
                </TableBody>
            </Table>
        </div>
    );
}
