/**
 * 把探针的原始证据翻成"人能自己复算"的样子。
 *
 * 设计约束（改之前先读）：
 *
 * 1. **只翻译，不判断**。这里不产出任何"正常/异常/通过"结论——判断已经在
 *    `internal/op/relay_probe.go` 做完了，前端再判一次就会出现两套阈值。
 *    这个文件的唯一职责是把数字摆成人能看懂的顺序。
 *
 * 2. **认不出的键必须原样露出**。后端的 evidence 是 `map[string]any`，加一个
 *    新检查就可能多一个新键。这里如果把认不出的键丢掉，用户会看到一个"缺了几
 *    个数"的证据面板却毫无提示——那比不显示更糟，因为它看起来是完整的。
 *
 * 3. **数字不加工**。不做四舍五入之外的格式化，不加单位后缀，不把 1500 写成
 *    "1.5k"。用户来这里是核对的，任何"顺手美化"都是给核对添乱。
 */

/** 一行证据：左边是名字，右边是值，第三行可选是"怎么算出来的"。 */
export interface ProbeEvidenceRow {
    /** 这一行说的是什么。认不出的键就用原始 key。 */
    label: string;
    /** 值。数字保持数字，交给渲染层决定要不要等宽。 */
    value: string;
    /** 可选：这一行的算术来源，例如 "1500 + 400 = 1900"。 */
    formula?: string;
}

/** 已知键的中文名。加新探针时在这里补一行，别在渲染层写 if。 */
const LABELS: Record<string, string> = {
    // token 加减法
    input: '输入 token',
    output: '输出 token',
    sum: '输入 + 输出',
    total: '日志记的总数',
    diff: '差额',
    // 缓存超输入
    cache_hit: '缓存命中',
    cache_write: '缓存写入',
    cache_total: '缓存合计',
    input_tokens: '输入 token',
    // 空正文
    // (output 已在上方覆盖)
    // 字符/token 比值
    chars: '正文字符数',
    output_tokens: '输出 token',
    ratio: '字符 / token',
    min: '合理下限',
    max: '合理上限',
    // 扣过推理的情况：分母换成可见输出，两边同源才好复算（见
    // internal/op/relay_probe.go buildCharTokenRatioFinding）。
    reasoning_tokens: '推理 token',
    visible_output_tokens: '可见输出 token',
    reasoning_chars_excluded: '已扣推理字符数',
    // 跳过核对时的机器可读原因，值另走 SKIP_REASON_LABELS 翻译。
    skip_reason: '未评估原因',
    // 分词器口径
    upstream_input: '上游自报输入',
    upstream_input_folded: '上游自报输入（含缓存）',
    upstream_input_raw: '上游自报输入（原始栏）',
    local_recount: '本地复算输入',
    relative_diff: '相对偏差',
    tolerance: '容差',
    min_tokens: '最少样本量',
    // 置信度附带的机器可读依据：数了哪些部分、哪些因素压了置信度。
    counted_parts: '复算覆盖的部分',
    confidence_factors: '置信度折减因素',
};

/**
 * 各探针码的"这一行怎么来的"。
 *
 * 键是 `${code}:${evidenceKey}`。只给真正能算的那几行加式子——给每个数字都
 * 编一个式子反而让人分不清哪个才是重点。
 */
const FORMULAS: Record<string, (ev: Record<string, unknown>) => string | undefined> = {
    'token_arithmetic:sum': (ev) => {
        const a = num(ev.input);
        const b = num(ev.output);
        return a === undefined || b === undefined ? undefined : `${a} + ${b} = ${a + b}`;
    },
    'token_arithmetic:diff': (ev) => {
        const t = num(ev.total);
        const s = num(ev.sum);
        return t === undefined || s === undefined ? undefined : `${t} - ${s} = ${t - s}`;
    },
    'cache_exceeds_prompt:cache_total': (ev) => {
        const h = num(ev.cache_hit);
        const w = num(ev.cache_write);
        return h === undefined || w === undefined ? undefined : `${h} + ${w} = ${h + w}`;
    },
    'char_token_ratio:ratio': (ev) => {
        const c = num(ev.chars);
        // chars 落库时已经是净字符数（推理文字扣掉了），分母要跟着同源：只要 evidence 里
        // 存在 visible_output_tokens 这一栏就用它（它的键在不在才决定口径），没有这一栏
        // 的旧数据才退回 output_tokens。
        // 选中的分母拿不到可用正数（null / 非数字 / 0 / 负数）就不给式子——拿另一个口径顶
        // 上去，除出来的比值跟面板上的 ratio 对不上，比没有式子更让人糊涂。
        const t = Object.hasOwn(ev, 'visible_output_tokens') ? num(ev.visible_output_tokens) : num(ev.output_tokens);
        if (c === undefined || t === undefined || t <= 0) return undefined;
        return `${c} / ${t} = ${(c / t).toFixed(2)}`;
    },
    'tokenizer_residual:relative_diff': (ev) => {
        const u = num(ev.upstream_input_folded);
        const l = num(ev.local_recount);
        if (u === undefined || l === undefined || u === 0) return undefined;
        return `|${u} - ${l}| / ${u} = ${(Math.abs(u - l) / u).toFixed(3)}`;
    },
};

/** 展示顺序：把"结论性"的数放前面，把阈值放最后，别让阈值跟观测值混着看。 */
const ORDER: Record<string, string[]> = {
    token_arithmetic: ['input', 'output', 'sum', 'total', 'diff'],
    cache_exceeds_prompt: ['cache_hit', 'cache_write', 'cache_total', 'input_tokens'],
    empty_output_with_tokens: ['output'],
    // 推理明细参与时，可见输出与已扣推理字符数要排在比值前面：先看分母怎么来的，
    // 再看结论，否则用户会拿 output_tokens 去验一个用它除不出来的比值。
    char_token_ratio: [
        'chars',
        'output_tokens',
        'reasoning_tokens',
        'visible_output_tokens',
        'reasoning_chars_excluded',
        'ratio',
        'min',
        'max',
        'counted_parts',
        'confidence_factors',
    ],
    char_token_ratio_unavailable: ['chars', 'output_tokens', 'reasoning_tokens', 'ratio', 'min', 'max', 'skip_reason'],
    tokenizer_residual: ['upstream_input_folded', 'local_recount', 'relative_diff', 'tolerance', 'min_tokens', 'counted_parts', 'confidence_factors', 'upstream_input_raw'],
};

function num(v: unknown): number | undefined {
    if (typeof v === 'number' && Number.isFinite(v)) return v;
    if (typeof v === 'string' && v.trim() !== '') {
        const n = Number(v);
        if (Number.isFinite(n)) return n;
    }
    return undefined;
}

/**
 * 把一个探针的 evidence 摊成有序、带中文名、带算式的行。
 *
 * 顺序规则：先按该探针码的 ORDER 排，再按原对象里剩下的键的插入顺序 append。
 * 不排序剩下的键——`Object.keys` 对字符串键保留插入顺序，后端写入顺序本身
 * 就是有意义的（先观测值后阈值），重排等于毁掉一层信息。
 */
export function describeProbeEvidence(
    code: string,
    evidence: Record<string, unknown> | undefined
): ProbeEvidenceRow[] {
    if (!evidence) return [];
    const keys = Object.keys(evidence);
    if (keys.length === 0) return [];

    const preferred = ORDER[code] ?? [];
    const ordered = [
        ...preferred.filter((k) => k in evidence),
        // 认不出的键（包括后端新加、前端还没跟上翻译的）原样保留在最后。
        ...keys.filter((k) => !preferred.includes(k)),
    ];

    return ordered.map((key) => {
        const raw = evidence[key];
        const formula = FORMULAS[`${code}:${key}`]?.(evidence);
        return {
            label: LABELS[key] ?? key,
            // skip_reason 是机器码，单独翻；其它字符串值原样露出。
            value: key === 'skip_reason' ? formatSkipReason(raw) : formatValue(raw),
            formula,
        };
    });
}

/**
 * 跳过比值核对的三种原因（internal/op/relay_probe.go 的 ratioSkip* 常量：
 * no_visible_text / reasoning_detail_missing / reasoning_detail_not_subtractable）。
 * 只翻这三个已知值：后端以后多一种原因时原样露出裸码，比编一句可能不对的中文
 * 更安全——用户至少能把码贴回去搜源码。
 */
const SKIP_REASON_LABELS: Record<string, string> = {
    no_visible_text: '没有可数正文',
    reasoning_detail_missing: '上游未给思考明细（报文缺 reasoning_tokens）',
    reasoning_detail_not_subtractable: '思考明细扣不出可见 token',
};

/** skip_reason 值转人话；认不出的原因码原样返回。 */
function formatSkipReason(v: unknown): string {
    if (typeof v === 'string') return SKIP_REASON_LABELS[v] ?? v;
    return formatValue(v);
}

/** 值转字符串。数字不加千分位——核对时不希望 1200 和 1,200 混着看。 */
/** counted_parts / confidence_factors 里的机器码翻译成人话。认不出的码原样露出。 */
const CODE_LABELS: Record<string, string> = {
    // counted_parts
    content: '消息正文',
    system: '系统提示',
    tool_arguments: '工具调用参数',
    tools_schema: '工具声明',
    reasoning: '推理内容',
    // confidence_factors
    upstream_templated_tools: '上游模板包装不可算',
    tool_arguments_counted: '工具参数已计入',
    replayed_reasoning: '含重放推理',
    tokenizer_family_mismatch: '分词器不同族',
    multi_choice: '多候选回复',
    near_threshold: '偏差贴阈值',
    folded_input_fallback: '分母回退自折',
    log_filter_stripped_media: '日志已剥媒体',
};

function formatValue(v: unknown): string {
    if (v === null || v === undefined) return '—';
    if (typeof v === 'number') return String(v);
    if (typeof v === 'boolean') return v ? '是' : '否';
    if (typeof v === 'string') return v;
    if (Array.isArray(v) && v.every((x) => typeof x === 'string')) {
        return (v as string[]).map((x) => CODE_LABELS[x] ?? x).join('、');
    }
    try {
        return JSON.stringify(v);
    } catch {
        return String(v);
    }
}
