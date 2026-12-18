'use client';

import { useMemo, useState } from 'react';
import { ArrowRight, Check, ChevronDown, CircleAlert, Info, Loader2, RotateCcw, TriangleAlert, X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { getModelIcon } from '@/lib/model-icons';
import { cn } from '@/lib/utils';
import { FingerprintSampleCard } from './FingerprintSampleCard';
import { MicroBars } from '../../ui/micro-bars';
import { NumberTicker } from '../../ui/number-ticker';
import { describeDecision, formatProbability, type FingerprintCandidate, type FingerprintSummary } from './fingerprint';

/**
 * 模型指纹结论卡。
 *
 * 一眼要能看到四件事：声明的型号 → 实测最像谁、有多确定；三条回答是否都有效、
 * 像不像模型手写；声明的型号在库里排第几；最像的那个本来就和谁难分开。
 *
 * 边界照抄后端措辞，一个字都不放宽：这是**参考库内的相对排名**，库外模型也会得到
 * 一个"最像"的答案；"不像模型手写""取值异常""置信度低"都只算证据不足，不定罪。
 */

const VISIBLE_CANDIDATES = 5;

// 后端原话（fingerprint/analyze.go 的 thinkingBudgetSample / thinkingBudgetConclusion）：
// 总结原因与逐题原因都是固定句，后端还可能在这句后面追加一段补充解释。
// 前端只做「认得出就换成当前语言」这一步；认不出就照抄后端措辞，绝不吞掉信息。
const BUDGET_CONCLUSION = '上游开着思考，把输出额度吃光，指纹无法判断；请确认该渠道能关思考';
const BUDGET_SAMPLE = '思考吃光输出额度';
// 后端追加的两种补充解释（各对应一条本地化文案）。
const partialDetailOf = (used: number) => `；只有 ${used} 条有效回答，给出的是排名而非置信度`;
const SHAPE_DETAIL = '；回答不像模型手写：相邻数字的变化方式更像脚本生成、排序或打乱过的数字，未生成排名';

type Tone = 'pass' | 'warn' | 'fail' | 'muted';

function toneClass(tone: Tone) {
    return cn(
        tone === 'pass' && 'bg-primary/15 text-primary',
        tone === 'warn' && 'bg-amber-500/15 text-amber-800 dark:text-amber-300',
        tone === 'fail' && 'bg-destructive/10 text-destructive',
        tone === 'muted' && 'bg-muted text-muted-foreground',
    );
}

function RetestButton({ onRetest, retesting, prominent, label }: { onRetest?: () => void; retesting?: boolean; prominent?: boolean; label?: string }) {
    if (!onRetest) return null;
    return (
        <button
            type="button"
            onClick={onRetest}
            disabled={retesting}
            data-compact="true"
            className={cn(
                'inline-flex shrink-0 items-center gap-1 self-start rounded-full sm:self-auto px-2 py-1 text-[11px] font-medium transition-colors disabled:opacity-60',
                prominent
                    ? 'bg-amber-600 text-white hover:bg-amber-700 dark:bg-amber-500 dark:text-amber-950'
                    : 'border border-border text-foreground hover:bg-muted',
            )}
        >
            {retesting ? <Loader2 className="size-3 animate-spin" /> : <RotateCcw className="size-3" />}
            {label ?? '再测一轮'}
        </button>
    );
}

function CandidateRow({ candidate, rank, isDeclared, isTop }: { candidate: FingerprintCandidate; rank: number; isDeclared: boolean; isTop: boolean }) {
    const hasProbability = candidate.probability !== undefined;
    return (
        <li
            className={cn(
                'grid grid-cols-[22px_minmax(0,1fr)_auto] items-center gap-x-2 gap-y-1 rounded-xl px-2 py-2 text-xs',
                'sm:grid-cols-[22px_minmax(0,1.6fr)_52px_minmax(64px,1fr)_44px]',
                isDeclared && 'bg-raised shadow-raised',
            )}
        >
            <span className="text-muted-foreground tabular-nums">{rank}</span>
            <span className="flex min-w-0 items-center gap-1.5">
                <span className={cn('truncate', isTop && 'font-semibold')}>{candidate.displayName}</span>
                {isDeclared && <span className="shrink-0 rounded bg-primary/15 px-1 text-[10px] font-medium text-primary">声明</span>}
            </span>
            <span className="hidden truncate text-[11px] text-muted-foreground sm:block">{candidate.familyName}</span>
            {hasProbability ? (
                <span className="col-span-3 col-start-1 h-1.5 overflow-hidden rounded-full bg-muted sm:col-span-1 sm:col-start-auto">
                    <span
                        className={cn('block h-full rounded-full', isTop ? 'bg-primary' : 'bg-primary/45')}
                        style={{ width: `${Math.max(1.5, (candidate.probability ?? 0) * 100)}%` }}
                    />
                </span>
            ) : (
                <span className="hidden sm:block" />
            )}
            <span className="col-start-3 row-start-1 text-right tabular-nums text-muted-foreground sm:col-start-auto sm:row-start-auto">
                {formatProbability(candidate.probability) || '—'}
            </span>
        </li>
    );
}

export function FingerprintCard({
    summary,
    declared,
    onRetest,
    retesting,
}: {
    summary: FingerprintSummary;
    /** 用户检测时选的型号（声明）。 */
    declared: string;
    onRetest?: () => void;
    retesting?: boolean;
}) {
    const [showAll, setShowAll] = useState(false);
    const t = useTranslations('modelAudit');
    // 只有"上游开着思考把额度吃光"这一类原因才换成本地化文案；别的旧原因原样显示。
    // errorText 时 summary.reason 不是判定原因，不能当成耗尽提示。
    const budget =
        !summary.errorText && (summary.reason === BUDGET_CONCLUSION || summary.reason.startsWith(`${BUDGET_CONCLUSION}；`));
    const tail = budget ? summary.reason.slice(BUDGET_CONCLUSION.length) : '';
    // 尾部两种补充解释都要留在主卡：只够排一条名 → 说清还差几条；
    // 形态不像模型手写 → 连具体依据（相邻数字像排序 / 打乱）一起保留，并限定只针对那条回答。
    const detail =
        tail === partialDetailOf(summary.usedOutputs)
            ? t('fingerprint.partialDetail', { count: summary.usedOutputs })
            : tail === SHAPE_DETAIL
              ? t('fingerprint.shapeDetail')
              : tail;
    const reason = budget ? t('fingerprint.budget') + detail : summary.reason;
    const top = summary.candidates[0];
    const second = summary.candidates[1];
    const ranked = !summary.errorText && summary.decision !== 'not_model' && summary.decision !== 'unscorable' && !!top;
    const probability = summary.probability;
    const builtAt = summary.referenceBuiltAt.slice(0, 10);
    const modelCount = summary.modelCount || summary.candidates.length;

    const declaredCandidate = useMemo(
        () => (summary.declaredModel ? summary.candidates.find((c) => c.model === summary.declaredModel) : undefined),
        [summary.candidates, summary.declaredModel],
    );
    const declaredRank = summary.declaredRank;

    let verdict: { text: string; tone: Tone } | null = null;
    // 思考吃光额度时只有一条回答参与排名：这会儿说"和声明一致"和主卡那句"指纹无法判断"
    // 直接打架，说"不是一个家族"更是拿一条样本定罪。所以该场景不给任何声明匹配徽标，
    // 只保留参考排名（同"保留排名、不给置信度"的口径）。
    if (ranked && !budget && summary.decision === 'scorable') {
        if (!declaredCandidate) verdict = { text: '参考库中没有所选型号', tone: 'muted' };
        else if (declaredRank === 1) verdict = { text: '与声明的型号一致', tone: 'pass' };
        else if (summary.scoreMode === 'shortlist_0.3') verdict = { text: t('fingerprint.detail.review'), tone: 'muted' };
        else if (declaredCandidate.familyName && declaredCandidate.familyName === top.familyName)
            verdict = { text: '同系列、不同型号 · 待复核', tone: 'warn' };
        else verdict = { text: '模型系列不同 · 待复核', tone: 'fail' };
    }

    const lead =
        probability !== undefined && second?.probability !== undefined
            ? Math.round((probability - second.probability) * 100)
            : undefined;

    // 候选：默认前五；声明型号排在后面时单独补一行，免得要展开才看得到。
    const visible = showAll ? summary.candidates : summary.candidates.slice(0, VISIBLE_CANDIDATES);
    const declaredOutside =
        !showAll && declaredCandidate && declaredRank !== undefined && declaredRank > VISIBLE_CANDIDATES ? declaredCandidate : undefined;

    const anomalous = summary.anomalousSamples.length > 0;
    // 思考吃光额度也算"必须再测一轮"：一题有效两题耗尽时结论看着还行（有排名），
    // 但换一批题解决不了——只有先去关思考才有用，所以这块必须顶出来。
    const needsRetest =
        budget || !!summary.errorText || summary.decision === 'not_model' || summary.decision === 'unscorable' || summary.lowConfidence || anomalous;
    const { Avatar, color } = getModelIcon(top?.model ?? '');

    return (
        <div data-fp-card data-slot="region" className="overflow-hidden rounded-2xl bg-surface-region">
            {/* 1. 结论 */}
            <div className="px-4 pt-3 pb-4">
                <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                    <span className="font-medium tracking-[0.16em]">模型指纹 · 参考库比对</span>
                    {builtAt && (
                        <span className="hidden sm:inline">
                            参考库 {builtAt}
                            {modelCount > 0 && ` · ${modelCount} 个模型`}
                        </span>
                    )}
                </div>

                {ranked ? (
                    <>
                        <div className="mt-3 flex items-start justify-between gap-3">
                            <div className="min-w-0">
                                <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                    <span>声明</span>
                                    <span className="max-w-[60vw] truncate rounded-md bg-muted px-1.5 py-0.5 font-mono text-[11px] text-foreground sm:max-w-none">
                                        {declared || '—'}
                                    </span>
                                    <ArrowRight className="size-3.5" />
                                    <span>实测最像</span>
                                </div>
                                <div className="mt-1.5 flex items-center gap-2">
                                    <span className="grid size-9 shrink-0 place-items-center rounded-xl bg-muted/60">
                                        <Avatar size={22} style={{ color }} />
                                    </span>
                                    <div className="min-w-0">
                                        <p className="truncate text-lg font-semibold leading-tight sm:text-xl">{summary.predictionName}</p>
                                        {summary.familyName && <p className="text-xs text-muted-foreground">{summary.familyName} 家族</p>}
                                    </div>
                                </div>
                            </div>
                            {probability !== undefined ? (
                                <div className="shrink-0 text-right">
                                    <div className="text-2xl font-semibold tabular-nums leading-none sm:text-3xl"><NumberTicker value={formatProbability(probability)} /></div>
                                    <p className="mt-1 text-[11px] text-muted-foreground">库内置信度</p>
                                    {lead !== undefined && lead > 0 && (
                                        <p className="hidden text-[11px] text-muted-foreground sm:block">比第二名高 {lead} 个百分点</p>
                                    )}
                                </div>
                            ) : (
                                <div className="shrink-0 rounded-xl bg-muted/50 px-2 py-1.5 text-right text-[11px] text-muted-foreground">
                                    只给排名
                                    <br />
                                    不给置信度
                                </div>
                            )}
                        </div>
                        <div className="mt-3 flex flex-wrap items-center gap-1.5">
                            {verdict && (
                                <span className={cn('inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium', toneClass(verdict.tone))}>
                                    {verdict.tone === 'pass' ? <Check className="size-3" /> : verdict.tone === 'muted' ? <Info className="size-3" /> : <TriangleAlert className="size-3" />}
                                    {verdict.text}
                                </span>
                            )}
                            {declaredCandidate && declaredRank !== undefined && declaredRank > 1 && (
                                <span className="rounded-full bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                                    声明的型号排第 {declaredRank} 名
                                    {summary.declaredProbability !== undefined && ` · ${formatProbability(summary.declaredProbability)}`}
                                </span>
                            )}
                            {summary.decision === 'partial' && (
                                <p className="basis-full text-xs text-muted-foreground">{reason || t('fingerprint.partial')}</p>
                            )}
                        </div>
                    </>
                ) : (
                    <div className="mt-3 flex items-start gap-2">
                        <span className="grid size-9 shrink-0 place-items-center rounded-xl bg-amber-500/12 text-amber-700 dark:text-amber-300">
                            <CircleAlert className="size-5" />
                        </span>
                        <div className="min-w-0">
                            <p className="text-lg font-semibold leading-tight">
                                {summary.errorText ? '检测失败' : summary.decision === 'not_model' && !budget ? '回答像脚本生成' : '证据不足'}
                            </p>
                            {/* 非耗尽仍走 describeDecision：not_model 那句"这只是证据不足、不说明渠道有问题"
                                的限定不能丢；只有耗尽时才换成后端完整原因（本地化）。 */}
                            <p className="mt-1 text-xs leading-5 text-muted-foreground">{budget ? reason : describeDecision(summary)}</p>
                            <p className="mt-1 text-[11px] text-muted-foreground">本次不排名、不计风险分。</p>
                        </div>
                    </div>
                )}
            </div>

            {/* 2. 三条样本 + 像不像模型手写 */}
            {!summary.samples.length && <p className="mx-4 mt-2 text-xs text-muted-foreground">{t('fingerprint.detail.legacy')}</p>}
            {summary.samples.length > 0 && (
                <div className="mt-3 px-4">
                    <div className="flex items-end justify-between gap-3">
                        <p className="text-[11px] text-muted-foreground">每条回答取到的数字量</p>
                        {summary.samples.every(s => !s.attempts) && <MicroBars values={summary.samples.map((sample) => sample.parsed)} className="shrink-0" />}
                    </div>
                    <div className="mt-2 grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-4">
                        {summary.samples.map((sample) => {
                            if (sample.attempts) return <FingerprintSampleCard key={sample.index} sample={sample} />;
                            const ratio = sample.expected ? Math.min(100, (sample.parsed / sample.expected) * 100) : sample.accepted ? 100 : 30;
                            return (
                                <div
                                    key={sample.index}
                                    className={cn(
                                        'min-w-0 rounded-xl px-2 py-2',
                                        !sample.accepted ? 'bg-amber-500/10' : sample.anomalous ? 'bg-amber-500/5' : 'bg-raised shadow-raised',
                                    )}
                                >
                                    <div className="flex items-center justify-between gap-1">
                                        <span className="text-[11px] font-medium">回答 {sample.index + 1}</span>
                                        {!sample.accepted ? (
                                            <X className="size-3.5 text-amber-600" />
                                        ) : sample.anomalous ? (
                                            <TriangleAlert className="size-3.5 text-amber-600" />
                                        ) : (
                                            <Check className="size-3.5 text-primary" />
                                        )}
                                    </div>
                                    <p className="mt-0.5 flex flex-col text-[11px] tabular-nums text-muted-foreground sm:flex-row sm:gap-1">
                                        <span className="font-mono">
                                            {sample.parsed}
                                            {sample.expected !== undefined && <span className="opacity-60">/{sample.expected}</span>}
                                        </span>
                                        {sample.language && (
                                            <span className="truncate">
                                                <span className="hidden sm:inline">· </span>
                                                {sample.language}
                                            </span>
                                        )}
                                    </p>
                                    <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-muted">
                                        <div
                                            className={cn('h-full rounded-full', sample.accepted && !sample.anomalous ? 'bg-primary/70' : 'bg-amber-500/70')}
                                            style={{ width: `${ratio}%` }}
                                        />
                                    </div>
                                    <p className="mt-1 text-[10px] text-muted-foreground">{t('fingerprint.detail.legacy')}</p>
                                    {sample.anomalous && <p className="mt-1 truncate text-[10px] text-amber-700 dark:text-amber-300">取值偏大</p>}
                                    {(sample.reason || !sample.accepted) && (
                                        <p className="mt-1 break-words text-[10px] text-amber-700 dark:text-amber-300">
                                            {sample.reason === BUDGET_SAMPLE ? t('fingerprint.budgetSample') : sample.reason || t('fingerprint.rejected')}
                                        </p>
                                    )}
                                </div>
                            );
                        })}
                    </div>
                    {/* 耗尽时只剩一条回答参与形态判断：这句必须限定范围，否则会被读成"整个渠道在喂脚本"。 */}
                    {summary.modelLike !== undefined && (
                        <p className="mt-2 flex items-center gap-1.5 text-[11px]">
                            {summary.modelLike ? (
                                <>
                                    <Check className="size-3 text-primary" />
                                    <span className="text-foreground">
                                        {budget ? t('fingerprint.shapeModelLike') : '回答像模型手写'}
                                    </span>
                                </>
                            ) : (
                                <>
                                    <TriangleAlert className="size-3 text-amber-600" />
                                    <span className="text-amber-800 dark:text-amber-300">
                                        {budget ? t('fingerprint.shapeScripted') : '回答像脚本生成'}
                                    </span>
                                </>
                            )}
                        </p>
                    )}
                </div>
            )}

            {/* 3. 需要再测一轮的提示（思考吃光额度 / 低置信度 / 取值异常 / 证据不足） */}
            {needsRetest && (
                <div className="mx-4 mt-3 flex flex-col gap-2 rounded-xl bg-amber-500/10 px-3 py-2 text-xs text-amber-900 sm:flex-row sm:items-center dark:text-amber-200">
                    <div className="flex min-w-0 flex-1 gap-2">
                        <CircleAlert className="mt-0.5 size-3.5 shrink-0" />
                        <div className="min-w-0 space-y-0.5">
                            {summary.lowConfidence && <p>置信度低于 75%，可再测一轮。</p>}
                            {anomalous && (
                                <p>
                                    第 {summary.anomalousSamples.map((i) => i + 1).join('、')} 条回答的数字均不小于 200，可能影响判断。
                                </p>
                            )}
                            {/* 耗尽额度时这一行单独渲染，和上面的取值异常说明并列：
                                换一批题解决不了额度被思考吃光，不能让它被别的说明顶掉。 */}
                            {budget ? (
                                <p>{t('fingerprint.retest')}</p>
                            ) : (
                                !summary.lowConfidence && !anomalous && <p>证据不足，可换题重测。</p>
                            )}
                        </div>
                    </div>
                    {/* 耗尽额度时按钮文案换成"思考已关掉，再测一轮"：入口必须在（用户把渠道改好后
                        要能用旧报告一键重测），但点之前得先确认思考真的关了——否则同一渠道、
                        同一型号用新题重跑，结果必然一样。 */}
                    <RetestButton
                        onRetest={onRetest}
                        retesting={retesting}
                        prominent
                        label={budget ? t('fingerprint.ackBudget') : undefined}
                    />
                </div>
            )}

            {/* 4. 候选排名 */}
            {ranked && summary.candidates.length > 0 && (
                <div className="mt-3 px-4 pb-1">
                    <div className="flex items-center justify-between py-1 text-[11px] text-muted-foreground">
                        <span>候选排名</span>
                        {probability !== undefined && <span>只在参考库里比，合计 100%</span>}
                    </div>
                    <ol>
                        {visible.map((candidate, index) => (
                            <CandidateRow
                                key={candidate.model}
                                candidate={candidate}
                                rank={index + 1}
                                isTop={index === 0}
                                isDeclared={candidate.model === summary.declaredModel}
                            />
                        ))}
                    </ol>
                    {declaredOutside && declaredRank !== undefined && (
                        <ol className="border-t border-dashed border-border/80">
                            <CandidateRow candidate={declaredOutside} rank={declaredRank} isTop={false} isDeclared />
                        </ol>
                    )}
                    {summary.candidates.length > VISIBLE_CANDIDATES && (
                        <button
                            type="button"
                            onClick={() => setShowAll((value) => !value)}
                            className="flex items-center gap-1 py-2 text-[11px] font-medium text-primary"
                        >
                            <ChevronDown className={cn('size-3.5 transition-transform', showAll && 'rotate-180')} />
                            {showAll ? '收起' : `显示全部 ${summary.candidates.length} 项`}
                        </button>
                    )}
                </div>
            )}

            {/* 5. 本来就难分开的型号 */}
            {ranked && summary.neighbors.length > 0 && (
                <div className="mt-3 px-4">
                    <p className="text-[11px] text-muted-foreground">
                        <span className="text-foreground">{summary.predictionName}</span> 和这几个型号本来就难分开：
                    </p>
                    <div className="mt-1.5 flex flex-wrap gap-1.5">
                        {summary.neighbors.map((name) => (
                            <span key={name} className="rounded-lg bg-raised px-2 py-1 text-[11px] shadow-raised">
                                {name}
                            </span>
                        ))}
                    </div>
                </div>
            )}

            {/* 6. 怎么理解 + 这轮怎么测的 */}
            <details className="group mt-3 border-0 px-4 py-2 text-[11px] leading-5 text-muted-foreground">
                <summary className="flex cursor-pointer list-none items-center gap-1.5">
                    <Info className="size-3.5 shrink-0" />
                    <span className="min-w-0 flex-1">排名能说明什么</span>
                    <ChevronDown className="size-3.5 shrink-0 transition-transform group-open:rotate-180" />
                </summary>
                <div className="mt-1.5 space-y-1">
                    <p>排名只反映与参考库中模型的相似度，不能证明真伪。</p>
                    <p>
                        {summary.promptMode === 'fixed' ? '这轮用的是固定题（对照用）。' : '本轮使用随机题目。'}
                        {summary.usedOutputs > 0 && `用了 ${summary.usedOutputs} 条有效回答。`}
                        {builtAt && `参考库构建于 ${builtAt}${modelCount > 0 ? `，共 ${modelCount} 个模型` : ''}。`}
                    </p>
                </div>
            </details>
            {/* budget 已被 needsRetest 收口（耗尽场景走上面那块）；这里再挡一次，
                免得将来把 budget 从 needsRetest 挪走后，又把"换一批题"的错误建议放回来。 */}
            {!needsRetest && !budget && onRetest && (
                <div className="mx-4 mt-3 flex items-center justify-between gap-2 rounded-xl bg-raised px-3 py-2 text-[11px] text-muted-foreground shadow-raised">
                    <span>可换一批题再测。</span>
                    <RetestButton onRetest={onRetest} retesting={retesting} />
                </div>
            )}
        </div>
    );
}
