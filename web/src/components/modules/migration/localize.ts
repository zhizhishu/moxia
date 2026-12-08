/**
 * 迁移页展示的后台文案（进度 message 和报告 warnings）可能来自旧快照或当前快照，
 * 其中仍带内置英文。这里只做纯展示映射：中文界面把已识别的内置英文句子换成
 * 中文，英文界面、中文原句和未知句子（后端/用户/数据库诊断）一律原样返回。
 *
 * 约束：只做整句精确匹配，不截断、不做子串替换、不改写数字/ID/DSN 等动态值；
 * 不发起请求、不参与任务轮询或数据写入，迁移语义仍然完全来自后台快照。
 */

export type MigrationLocale = 'zh-hans' | 'zh-hant' | 'en';

type LocalizedPhrase = { hans: string; hant: string };

// key 是 internal/migration/newapi 里 job.go 状态文案，以及报告侧英文版原文
// （旧任务/旧版本会原样带出，含标点）；漏掉的句子会原样保留，不会报错。
const KNOWN_PHRASES: Record<string, LocalizedPhrase> = {
    // job.go: 任务状态与阶段进度
    'waiting to start': { hans: '等待开始', hant: '等待開始' },
    'opening New API source database': { hans: '正在连接 New API 源数据库', hant: '正在連線 New API 來源資料庫' },
    // migration.go: Run 的进度
    'checking source users and quota settings': { hans: '正在核对源用户与额度设置', hant: '正在核對來源使用者與額度設定' },
    'scanning New API usage logs for active users': { hans: '正在扫描 New API 用量日志，识别活跃用户', hant: '正在掃描 New API 用量日誌，找出活躍使用者' },
    'building dry-run report': { hans: '正在生成试运行报告', hant: '正在產生試運行報告' },
    'dry-run report completed': { hans: '试运行报告已完成', hant: '試運行報告已完成' },
    'importing users, balances, and usage summaries': { hans: '正在导入用户、余额与用量摘要', hant: '正在匯入使用者、餘額與用量摘要' },
    'migration completed': { hans: '迁移已完成', hant: '遷移已完成' },
    // job.go: fail / succeed / cancel 写入的终态 message
    completed: { hans: '已完成', hant: '已完成' },
    failed: { hans: '失败', hant: '失敗' },
    canceled: { hans: '已取消', hant: '已取消' },
    // migration.go: 试运行与摘要迁移的 warnings
    'dry-run only; target database was not modified': { hans: '仅试运行：目标数据库未被修改', hant: '僅試運行：目標資料庫未被修改' },
    'summary-only migration: imported users keep balance and usage summary notes; detailed New API logs are not copied into Moxia relay logs': {
        hans: '仅摘要迁移：导入的用户保留余额与用量摘要记录；New API 的详细日志不会复制到 Moxia 的转发日志',
        hant: '僅摘要遷移：匯入的使用者保留餘額與用量摘要記錄；New API 的詳細日誌不會複製到 Moxia 的轉發日誌',
    },
    'summary-only migration: New API tokens/API keys are not imported; migrated users must create fresh Moxia API keys': {
        hans: '仅摘要迁移：不会导入 New API 的令牌/API 密钥；迁移后的用户需要重新创建 Moxia API 密钥',
        hant: '僅摘要遷移：不會匯入 New API 的權杖/API 金鑰；遷移後的使用者需要重新建立 Moxia API 金鑰',
    },
    'include_logs was requested but ignored by the summary-only migration policy': {
        hans: '已选择导入详细日志，但本次迁移仅保留用量摘要，不导入详细日志。',
        hant: '已選擇匯入詳細日誌，但本次遷移僅保留用量摘要，不匯入詳細日誌。',
    },
    'include_api_keys was requested but ignored by the summary-only migration policy': {
        hans: '已选择导入旧密钥，但本次迁移不导入旧密钥；迁移后的用户需重新创建 API Key。',
        hant: '已選擇匯入舊金鑰，但本次遷移不匯入舊金鑰；遷移後的使用者需重新建立 API 金鑰。',
    },
};

/**
 * 把 next-intl 的 locale（zh-Hans / zh-Hant / en，测试里可能是 zh_hans）归一化成
 * 映射用的三档。空值按项目默认的简体中文处理；无法识别的其他语言按英文处理，
 * 即保留后台原句（宁可不翻译，也不误翻）。
 */
export function normalizeMigrationLocale(locale: unknown): MigrationLocale {
    if (typeof locale !== 'string') return 'zh-hans';
    const tag = locale.trim().toLowerCase().replace(/_/g, '-');
    if (!tag) return 'zh-hans';
    if (/^en(?:-|$)/.test(tag)) return 'en';
    if (/^zh(?:-|$)/.test(tag)) {
        if (/^zh-(?:hant|tw|hk|mo)(?:-|$)/.test(tag)) return 'zh-hant';
        return 'zh-hans';
    }
    return 'en';
}

/**
 * 纯映射：`localizeMigrationMessage('building dry-run report', 'zh-Hans')`
 * => '正在生成试运行报告'；英文界面或未收录的句子（含后台异常、用户数据）原样返回。
 */
export function localizeMigrationMessage(message: string, locale: unknown): string {
    const target = normalizeMigrationLocale(locale);
    if (target === 'en' || !message) return message;
    const key = message.trim();
    if (!Object.hasOwn(KNOWN_PHRASES, key)) return message;
    const phrase = KNOWN_PHRASES[key];
    return target === 'zh-hant' ? phrase.hant : phrase.hans;
}
