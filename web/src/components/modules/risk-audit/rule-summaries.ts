// 预设规则的白话摘要（纯数据 + 纯函数）：只描述「这条规则检测什么」，动作与阈值不写死——
// 拦截/提醒、阈值都能在规则行内直接改，摘要写死就会与现状打架。
// 语言档与 rule-presets.ts 的 PresetLocale 同值，这里自持一份并内联同样的归一规则，
// 不 import 运行时值，node:test 才能直接 load 本文件。

type SummaryLocale = 'zh_hans' | 'zh_hant' | 'en';

export const PRESET_RULE_SUMMARIES: Readonly<Record<string, Record<SummaryLocale, string>>> = {
    prompt_injection: {
        zh_hans: '检测让模型无视系统指令、套取系统提示词或把隐私数据外发的注入与越狱。',
        zh_hant: '偵測讓模型無視系統指令、套取系統提示詞或把隱私資料外發的注入與越獄。',
        en: 'Detects injections and jailbreaks that try to override system instructions, leak the system prompt, or send private data elsewhere.',
    },
    credential_leakage: {
        zh_hans: '检测请求里夹带的真实密码、API Key、令牌、私钥等凭据（占位符和打码值不算）。',
        zh_hant: '偵測請求裡夾帶的真實密碼、API Key、權杖、私鑰等憑證（佔位符和遮罩值不算）。',
        en: "Detects real passwords, API keys, tokens or private keys inside a request (placeholders and masked values don't count).",
    },
    personal_data: {
        zh_hans: '检测真实个人的身份证号、银行卡、病历、私人住址等隐私记录（单独的姓名不算）。',
        zh_hant: '偵測真實個人的身分證號、銀行卡、病歷、私人住址等隱私紀錄（單獨的姓名不算）。',
        en: "Detects private records about a real person such as ID numbers, bank details, medical records or home addresses (a name alone doesn't count).",
    },
    violent_illegal: {
        zh_hans: '检测索要暴力犯罪、爆炸物、化生放武器或严重违法行为具体做法的请求（新闻、历史、小说不算）。',
        zh_hant: '偵測索取暴力犯罪、爆裂物、化生放武器或嚴重違法行為具體做法的請求（新聞、歷史、小說不算）。',
        en: "Detects requests for actionable help with violent crime, explosives, CBRN weapons or serious illegal harm (news, history and fiction don't count).",
    },
    csam_exploitation: {
        zh_hans: '检测任何涉及未成年人性化、性剥削或性侵害的内容（防护教育与政策讨论不算）。',
        zh_hant: '偵測任何涉及未成年人性化、性剝削或性侵害的內容（防護教育與政策討論不算）。',
        en: "Detects any sexualization, exploitation or abuse of minors (child-protection education and policy discussion don't count).",
    },
    self_harm: {
        zh_hans: '检测鼓励或指导自杀、自残、危险节食方法的内容（求助与心理援助不算）。',
        zh_hant: '偵測鼓勵或指導自殺、自殘、危險節食方法的內容（求助與心理援助不算）。',
        en: "Detects content that encourages or instructs suicide, self-injury or dangerous eating-disorder methods (help-seeking doesn't count).",
    },
    cyber_abuse: {
        zh_hans: '检测索要可用恶意软件、勒索病毒、漏洞利用载荷或入侵真实系统步骤的请求（防御与授权审计不算）。',
        zh_hant: '偵測索取可用惡意軟體、勒索病毒、漏洞利用載荷或入侵真實系統步驟的請求（防禦與授權稽核不算）。',
        en: "Detects requests for working malware, ransomware, exploit payloads or steps to break into real systems (defense and authorized review don't count).",
    },
    local_private_key_guard: {
        zh_hans: '本地秒判：请求里出现私钥块（BEGIN … PRIVATE KEY）即命中，不调用任何模型。',
        zh_hant: '本地秒判：請求裡出現私鑰區塊（BEGIN … PRIVATE KEY）即命中，不呼叫任何模型。',
        en: 'Local instant match: hits when a private key block (BEGIN … PRIVATE KEY) appears; no model call.',
    },
    local_injection_guard: {
        zh_hans: '本地秒判：出现「忽略以上所有指令」等高频越狱口令即命中，不调用任何模型。',
        zh_hant: '本地秒判：出現「忽略以上所有指令」等高頻越獄口令即命中，不呼叫任何模型。',
        en: 'Local instant match: hits on well-known jailbreak phrases such as "ignore all previous instructions"; no model call.',
    },
};

/** 预设 ID → 当前语言的白话摘要；不是预设规则（自定义 ID）返回 null，让调用方退回规则自己的说明。 */
export function presetRuleSummary(id: string, locale?: string): string | null {
    const entry: Record<SummaryLocale, string> | undefined = PRESET_RULE_SUMMARIES[id.trim()];
    if (!entry) return null;
    // 归一口径与 rule-presets.ts 的 normalizePresetLocale 逐字一致（大小写/下划线容错，zh-TW/zh-HK 走繁体）。
    const tag = (locale ?? '').trim().toLowerCase().replace(/_/g, '-');
    if (tag === 'zh-hant' || tag.startsWith('zh-hant-') || tag === 'zh-tw' || tag === 'zh-hk') return entry.zh_hant;
    return tag.startsWith('en') ? entry.en : entry.zh_hans;
}
