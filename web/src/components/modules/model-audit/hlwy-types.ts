import type { HlwyCounts } from '@/api/endpoints/model-audit';

/**
 * hlwy「1–355 单数字」基准对照的纯读模型。
 *
 * 这个文件没有 React、没有 fetch、没有 i18n：所有判断都是「从一份已存的报告
 * 里读得出什么」。这样测试可以直接跑真实实现，而 UI 只负责把这些结论画出来。
 *
 * 三条硬规矩贯穿全文件：
 *  1. 读不出来就说读不出来。缺字段、类型不对、数组长度不对，一律不补默认值、
 *     不补今天的日期、不补 0 —— 界面上「0 个有效样本」和「不知道有几个有效
 *     样本」是完全不同的两句话。
 *  2. 分数只在报告自己说可评分时展示。不兼容（incompatible）或样本不足一律
 *     不出百分比：一个四位小数的相似度看上去比它实际的含义精确得多。
 *  3. 导出走显式白名单。报告里可能混进来 endpoint、header、备注之类的字段，
 *     「整份 spread 出去」等于把渠道信息抄进一个即将被到处转发的文件。
 */

/** 展示用的分箱数：355 个数字压成 36 段（前 35 段各 10 个，最后 5 个一段）。 */
export const HLWY_BIN_COUNT = 36;
/** 1–355 的取值上界（协议约定，不是经验值）。 */
export const HLWY_MAX_DIGIT = 355;
/** 采样槽位总数上限之一：存成基准要求至少 100 个有效样本（服务端会再核一遍）。 */
export const HLWY_MIN_CAPTURE_VALID = 100;
/** 导入文件大小上限（与服务端 MaxBytes 一致，先在本地挡一次）。 */
export const HLWY_IMPORT_MAX_BYTES = 1 << 20;
/** 报告里 raw_numbers / distribution 的固定长度。 */
export const DIST_LENGTH = 355;

export type HlwyBaselineSourceKind = 'builtin_hlwy' | 'imported_hlwy' | 'local_capture';

export type HlwyMatchView = {
    baselineId: string;
    rank: number;
    /** 综合相似度 0..1（原始值，不四舍五入）。 */
    overall: number | null;
    /** 展示用百分比文本；不可评分时为 null。 */
    percent: string | null;
    cosine: number | null;
    jsd: number | null;
    modeScore: number | null;
    /** 与上一名的差距（百分点）；第一名没有。 */
    gapPoints: number | null;
    gapText: string | null;
    label: string;
    sourceKind: string;
    sourceText: string;
    collectedAt: string | null;
    validCount: number | null;
    /** 基准快照自身的 sha256；从快照表查，查不到就是空串（不编）。 */
    payloadSha256: string;
};

export type HlwySnapshotView = {
    id: string;
    label: string;
    sourceKind: string;
    sourceText: string;
    declaredModel: string;
    apiType: string;
    collectedAt: string | null;
    validCount: number | null;
    payloadSha256: string;
    distribution: number[] | null;
    conditions: Record<string, unknown> | null;
};

export type HlwyBin = {
    /** 覆盖的数字区间（含两端）。 */
    from: number;
    to: number;
    /** 本次采样落在该段的占比 0..1。 */
    run: number;
    /** 主对照基准落在该段的占比；没有可用基准分布时为 null。 */
    baseline: number | null;
};

export type HlwyStatView = {
    mean: number | null;
    stdDev: number | null;
    median: number | null;
    min: number | null;
    max: number | null;
    mode: number | null;
    modeCount: number | null;
    unique: number | null;
};

export type HlwyQualityView = {
    strictInteger: number | null;
    permissive: number | null;
    truncated: number | null;
};

export type HlwyComparisonView = {
    execution: string;
    sufficiency: string;
    comparability: string;
    reasonCodes: string[];
    /** 采样账目。报告没写或写坏了就是 null —— 界面此时不许报 0。 */
    counts: HlwyCounts | null;
    stopReason: string;
    selfCompare: boolean;
    algorithmVersion: string;
    schemaVersion: number | null;
    chosenBaselineId: string;
    chosen: HlwyMatchView | null;
    matches: HlwyMatchView[];
    top: HlwyMatchView[];
    snapshots: HlwySnapshotView[];
    conditions: Record<string, unknown> | null;
    rawNumbers: number[] | null;
    stats: HlwyStatView | null;
    quality: HlwyQualityView | null;
    distribution: number[] | null;
    bins: HlwyBin[];
    /** 报告自带的可评分判定（缺失时为 null，不做本地推断）。 */
    scorable: boolean | null;
    /** 是否允许展示相似度百分比。 */
    hasScore: boolean;
    /** 是否只有部分样本（失败/取消/中断后仍保留了能描述的结果）。 */
    partial: boolean;
    /** 由已解析的状态、名称与计数生成的展示文案，不透传后端摘要。 */
    headline: string;
    summary: string;
    /** 解析中遇到的问题；非空表示「只能展示能确认的部分」。 */
    problem: string;
};

/* ------------------------------------------------------------------ *
 * 基础类型守卫
 * ------------------------------------------------------------------ */
