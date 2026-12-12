/** 检测器字母 → 名称（与后端 model.RedactFlagLetters = "HPSIBEGM" 一致，顺序也一致）。 */
export const DETECTORS: Array<{ letter: string; name: string; hint: string }> = [
    { letter: 'H', name: '高熵密钥', hint: 'High-entropy secrets (API keys, tokens)' },
    { letter: 'P', name: '手机号', hint: 'Phone numbers' },
    { letter: 'S', name: 'sk- 密钥', hint: 'OpenAI-style sk- keys' },
    { letter: 'I', name: '身份证', hint: 'ID card numbers' },
    { letter: 'B', name: '银行卡', hint: 'Bank card numbers' },
    { letter: 'E', name: '邮箱', hint: 'Email addresses' },
    { letter: 'G', name: 'Git 泄漏', hint: 'Gitleaks patterns' },
    { letter: 'M', name: '手动词/正则', hint: 'Manual words & custom regex rules' },
];

/** 后端语义：空检测器串 = 全部八个（不是“一个都不开”）。 */
export const ALL_REDACT_FLAGS = 'HPSIBEGM';

export function normalizeFlags(raw: string): string {
    const seen = new Set<string>();
    for (const ch of raw.toUpperCase()) {
        if (DETECTORS.some((d) => d.letter === ch)) seen.add(ch);
    }
    return DETECTORS.filter((d) => seen.has(d.letter)).map((d) => d.letter).join('');
}

/**
 * 把「可能为空」的检测器串翻成显式字母表：空串 → 八个全开。
 * 显示与实际生效都必须先过这一层，否则空串会被误读成“一个检测器都没开”。
 */
export function resolveFlags(raw: string): string {
    const normalized = normalizeFlags(raw);
    return normalized === '' ? ALL_REDACT_FLAGS : normalized;
}
