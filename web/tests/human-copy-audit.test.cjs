// Run from web/: node --test tests/human-copy-audit.test.cjs
//
// Track 8 human-copy audit. This is intentionally a dictionary/source audit,
// not a UI snapshot: every locale must carry the same leaves/placeholders, the
// twelve exact Track 8 keys must match byte-for-byte, and each copy family must
// keep its factual/legal red lines (rolling RPM, admission-not-hard-cap, fail
// open, uncomputed decision cost, dollar-denominated check-in).
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const read = (file) => fs.readFileSync(path.join(__dirname, '..', file), 'utf8');
const raw = Object.fromEntries(LOCALES.map((name) => [name, read(`public/locale/${name}.json`)]));
const parsed = Object.fromEntries(LOCALES.map((name) => [name, JSON.parse(raw[name])]));
const at = (dictionary, key) => key.split('.').reduce((value, part) => value?.[part], dictionary);

function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' && !Array.isArray(value) ? leafKeys(value, dotted) : [dotted];
    }).sort();
}
function placeholders(value) {
    return [...new Set([...String(value).matchAll(/\{([A-Za-z][\w]*)\s*[,}]/g)].map((match) => match[1]))].sort();
}

const NEW_KEYS = {
    'setting.circuitBreaker.audit.openPage': ['前往风控审查配置', '前往風控審查設定', 'Open Risk Audit'],
    'setting.backup.confirmImportTitle': ['确认导入备份', '確認匯入備份', 'Confirm Backup Import'],
    'setting.backup.confirmImportDesc': [
        '导入会覆盖匹配到的设置、价格和访问方案，已有用户、渠道与 Key 仅补缺不覆盖。确认继续？',
        '匯入會覆蓋匹配到的設定、價格與存取方案，既有使用者、渠道與 Key 僅補缺不覆蓋。確認繼續？',
        'Import overwrites matching settings, model prices, and access plans; existing users, channels, and keys are preserved. Continue?',
    ],
    'setting.accessToken.confirmRegenerateTitle': ['确认重新生成令牌', '確認重新產生權杖', 'Confirm Token Regeneration'],
    'setting.accessToken.confirmRegenerateDesc': [
        '生成新令牌后，当前管理员令牌会立刻失效。确认继续？',
        '產生新權杖後，目前管理員權杖會立刻失效。確認繼續？',
        'Generating a new token immediately invalidates the current admin token. Continue?',
    ],
    'setting.accessToken.confirmClearTitle': ['确认清除令牌', '確認清除權杖', 'Confirm Clear Token'],
    'setting.accessToken.confirmClearDesc': [
        '清除后当前管理员令牌将立刻失效。确认继续？',
        '清除後目前管理員權杖將立刻失效。確認繼續？',
        'Clearing immediately invalidates the current admin token. Continue?',
    ],
    'mcp.statsUnavailableApiKey': [
        '当前为 API Key 登录，用量统计仅在账号登录后展示。',
        '目前為 API Key 登入，用量統計僅在帳號登入後顯示。',
        'Usage statistics are only available when signed in with an account.',
    ],
    'mcp.tabs.byChannel': ['按渠道', '按渠道', 'By Channel'],
    'mcp.tabs.byUser': ['按用户', '按使用者', 'By User'],
    'riskAudit.cost.loadFailed': ['审查费用加载失败', '審查費用載入失敗', 'Failed to load audit cost'],
    'riskAudit.cost.retry': ['重试', '重試', 'Retry'],
};

const RPM_VALUES = {
    'channel.card.currentRpm': ['近 60 秒：{n} 次', '近 60 秒：{n} 次', 'Last 60s: {n}'],
    'channel.card.currentRpmOfLimit': ['近 60 秒：{n}/{limit} 次', '近 60 秒：{n}/{limit} 次', 'Last 60s: {n}/{limit}'],
    'channel.form.gateCurrentRpm': ['近 60 秒：{n} 次', '近 60 秒：{n} 次', 'Last 60s: {n}'],
    'channel.form.gateCurrentRpmOfLimit': ['近 60 秒：{n}/{limit} 次', '近 60 秒：{n}/{limit} 次', 'Last 60s: {n}/{limit}'],
    'channel.form.gateRpmPhrase': ['近 60 秒最多 {n} 次尝试（滑动窗口）', '近 60 秒最多 {n} 次嘗試（滑動視窗）', 'at most {n} attempts per rolling 60s'],
};
const RPM_TIPS = {
    hans: '滑动 60 秒内发往上游的尝试次数（含失败、重试和探测）；被限流拦下、未发出的请求不计。',
    hant: '滑動 60 秒內發往上游的嘗試次數（含失敗、重試和探測）；被限流攔下、未發出的請求不計。',
    en: 'Upstream attempts in the rolling 60-second window, including failures, retries and probes. Requests stopped by the rate limit before they were sent do not count.',
};

test('locale files are raw UTF-8 LF JSON.stringify(dict, null, 2) with one final newline', () => {
    for (const name of LOCALES) {
        const source = raw[name];
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${name}: BOM is forbidden`);
        assert.ok(source.endsWith('\n'), `${name}: missing final LF`);
        assert.ok(!source.endsWith('\n\n'), `${name}: more than one final newline`);
        assert.doesNotMatch(source, /[\t ]+\r?$/m, `${name}: trailing whitespace`);
        assert.ok(!source.includes('\r'), `${name}: LF only, no CR bytes`);
        assert.equal(source, `${JSON.stringify(parsed[name], null, 2)}\n`,
            `${name}: must be raw JSON.stringify with two spaces and one final LF`);
    }
});

test('all locales carry identical leaf keys and identical placeholder sets', () => {
    const expected = leafKeys(parsed.zh_hans);
    for (const name of LOCALES.slice(1)) {
        assert.deepEqual(leafKeys(parsed[name]), expected, `${name}: leaf key set differs`);
    }
    for (const key of expected) {
        const base = placeholders(at(parsed.zh_hans, key));
        for (const name of LOCALES.slice(1)) {
            assert.deepEqual(placeholders(at(parsed[name], key)), base, `${name}: ${key} placeholders differ`);
        }
    }
});

test('the twelve Track 8 new-key contracts are exact in every locale', () => {
    assert.equal(Object.keys(NEW_KEYS).length, 12);
    for (const [key, expected] of Object.entries(NEW_KEYS)) {
        for (const [index, name] of LOCALES.entries()) {
            const value = at(parsed[name], key);
            assert.equal(typeof value, 'string', `${name}: ${key} must be a string`);
            assert.equal(value, expected[index], `${name}: ${key}`);
            assert.ok(value.trim(), `${name}: ${key} must not be blank`);
        }
    }
});

test('RPM copy is rolling 60 seconds, all upstream attempts, never whole-minute successes', () => {
    for (const [key, expected] of Object.entries(RPM_VALUES)) {
        for (const [index, name] of LOCALES.entries()) {
            assert.equal(at(parsed[name], key), expected[index], `${name}: ${key}`);
        }
    }
    assert.equal(at(parsed.zh_hans, 'channel.card.currentRpmTip'), RPM_TIPS.hans);
    assert.equal(at(parsed.zh_hant, 'channel.card.currentRpmTip'), RPM_TIPS.hant);
    assert.equal(at(parsed.en, 'channel.card.currentRpmTip'), RPM_TIPS.en);
    for (const name of LOCALES) {
        assert.equal(at(parsed[name], 'channel.form.gateCurrentRpmTip'), at(parsed[name], 'channel.card.currentRpmTip'),
            `${name}: both RPM explanations must agree`);
        assert.match(at(parsed[name], 'channel.form.gateRpm'), name === 'en' ? /last 60s/i : /近 60 秒/);
        assert.doesNotMatch(at(parsed[name], 'channel.form.gateRpm'), /每分钟|每分鐘|per minute/i);
        assert.doesNotMatch(at(parsed[name], 'channel.card.currentRpmTip'), /只数成功|只數成功|only successes|Successful requests forwarded/);
        assert.doesNotMatch(at(parsed[name], 'channel.card.currentRpm'), /本分钟|本分鐘|This min/);
    }
    const card = read('src/components/modules/channel/Card.tsx');
    assert.match(card, /t\('currentRpmOfLimit', \{ n: currentRpm, limit: channel\.rpm_limit \}\)/);
    assert.match(card, /t\('currentRpm', \{ n: currentRpm \}\)/);
    const scheduling = read('src/components/modules/channel/form/SchedulingSections.tsx');
    assert.match(scheduling, /t\('gateCurrentRpmOfLimit', \{ n: channelCurrentRpm, limit: gateRpmLimit \}\)/);
    assert.match(scheduling, /t\('gateCurrentRpm', \{ n: channelCurrentRpm \}\)/);
});

test('client identity and client-responsible retry copy are factual in all locales', () => {
    assert.equal(at(parsed.zh_hans, 'channel.form.cloakShapeHint'),
        '仅 Chat 渠道生效：使用 Claude/Codex 官方客户端的请求头和连接特征，内容格式不变。通用即保持现状。');
    assert.match(at(parsed.zh_hant, 'channel.form.cloakShapeHint'), /官方客戶端的請求標頭與連線特徵/);
    assert.match(at(parsed.en, 'channel.form.cloakShapeHint'), /official Claude\/Codex clients/);
    for (const name of LOCALES) {
        assert.doesNotMatch(at(parsed[name], 'channel.form.cloakShapeHint'), /TLS 指纹|TLS 指紋|TLS fingerprint/);
        assert.doesNotMatch(at(parsed[name], 'channel.form.disableCircuitBreakerHint'), /挤进容量|擠進容量|capacity retry control/);
    }
    assert.match(at(parsed.zh_hans, 'channel.form.disableCircuitBreakerHint'), /由客户端自行决定/);
    assert.match(at(parsed.zh_hant, 'channel.form.disableCircuitBreakerHint'), /由用戶端自行決定/);
    assert.match(at(parsed.en, 'channel.form.disableCircuitBreakerHint'), /the client decides whether and when to retry/);
});

test('risk-audit dialogs/records/cost expose no dev internals and never claim decision cost is $0', () => {
    assert.equal(at(parsed.zh_hans, 'riskAudit.ruleDialog.createHint'), '填写审查条件，并选择命中后的处理方式。');
    assert.equal(at(parsed.zh_hant, 'riskAudit.ruleDialog.createHint'), '填寫審查條件，並選擇命中後的處理方式。');
    assert.equal(at(parsed.en, 'riskAudit.ruleDialog.createHint'), 'Describe the audit criteria, then choose what a hit should do.');
    assert.equal(at(parsed.zh_hans, 'riskAudit.cost.title'), '近 7 天审查费用');
    assert.equal(at(parsed.zh_hant, 'riskAudit.cost.title'), '近 7 天審查費用');
    assert.equal(at(parsed.en, 'riskAudit.cost.title'), 'Audit cost (last 7 days)');
    assert.equal(at(parsed.zh_hans, 'riskAudit.cost.unestimated'), '暂未计算');
    assert.equal(at(parsed.zh_hant, 'riskAudit.cost.unestimated'), '暫未計算');
    assert.equal(at(parsed.en, 'riskAudit.cost.unestimated'), 'Not calculated');
    for (const name of LOCALES) {
        const audit = at(parsed[name], 'riskAudit');
        const serialized = JSON.stringify(audit);
        assert.doesNotMatch(serialized, /requestaudit|request_audit/);
        assert.doesNotMatch(serialized, /backend has no|后端还没有|後端還沒有|not implemented|未实现|未實現|daily aggregation|等接口|等介面/);
        assert.match(at(audit, 'records.retention'), /\{text\}/);
        assert.match(at(audit, 'records.retention'), /\{row\}/);
        assert.doesNotMatch(at(audit, 'records.hint'), /request_audit_records/);
        assert.equal(at(audit, 'cost.decisionsCallsSub'),
            name === 'en' ? 'Cost not calculated yet' : name === 'zh_hant' ? '費用暫未計算' : '费用暂未计算');
        assert.doesNotMatch(at(audit, 'cost.costZeroTip'), name === 'en' ? /decision-model cost.*\$0/ : /决策模型费用.*\$0|決策模型費用.*\$0/);
        assert.doesNotMatch(at(audit, 'cost.hint'), /backend|后端|後端|daily aggregation/);
    }
});

test('user-quota copy is plain while keeping admission, period, zero and model-scope red lines', () => {
    assert.equal(at(parsed.zh_hans, 'userLimits.summary'), '达到上限后不再接收新请求。正在处理的请求仍按实际用量结算，可能超出上限。');
    assert.equal(at(parsed.zh_hant, 'userLimits.summary'), '達到上限後不再接收新請求。正在處理的請求仍按實際用量結算，可能超出上限。');
    assert.equal(at(parsed.en, 'userLimits.summary'),
        'Once the limit is reached, new requests are no longer accepted. Requests already in progress still settle at their actual usage and may exceed the limit.');
    assert.equal(at(parsed.zh_hans, 'userLimits.accepted'), '已接收次数');
    assert.equal(at(parsed.zh_hant, 'userLimits.accepted'), '已接收次數');
    assert.equal(at(parsed.en, 'userLimits.accepted'), 'Accepted count');
    assert.equal(at(parsed.zh_hans, 'userLimits.timezone'), '时区（例如 Asia/Shanghai）');
    assert.equal(at(parsed.zh_hant, 'userLimits.timezone'), '時區（例如 Asia/Shanghai）');
    assert.equal(at(parsed.en, 'userLimits.timezone'), 'Time zone (e.g. Asia/Shanghai)');
    assert.equal(at(parsed.zh_hans, 'userLimits.requestLimit'), '接收次数上限');
    assert.equal(at(parsed.zh_hant, 'userLimits.requestLimit'), '接收次數上限');
    assert.equal(at(parsed.en, 'userLimits.requestLimit'), 'Accepted-count limit');
    const expectedTitle = {
        zh_hans: '金额上限是受理门槛，不是账单硬上限',
        zh_hant: '金額上限是受理門檻，不是帳單硬上限',
        en: 'A cost limit is an admission threshold, not a hard cap',
    };
    const expectedSliding = { zh_hans: /不是滚动/, zh_hant: /不是滾動/, en: /not a sliding last-5-hours window/ };
    for (const name of LOCALES) {
        assert.match(at(parsed[name], 'userLimits.admissionNote'), /12/);
        assert.equal(at(parsed[name], 'userLimits.admissionTitle'), expectedTitle[name]);
        assert.match(at(parsed[name], 'userLimits.fiveHourNote'), expectedSliding[name]);
        assert.match(at(parsed[name], 'userLimits.calendarNote'), /\{timezone\}/);
        assert.ok(at(parsed[name], 'userLimits.zeroMeansUnlimited'));
        assert.ok(at(parsed[name], 'userLimits.modelScope'));
        assert.ok(at(parsed[name], 'userLimits.realtimeNote'));
        assert.doesNotMatch(JSON.stringify(at(parsed[name], 'userLimits')),
            /已受理单元|已受理單元|Accepted units|策略时区|策略時區|Policy time zone \(IANA\)/);
    }
});

test('check-in rewards are dollar amounts and keep the original {amount} placeholders', () => {
    const expected = {
        reward: ['奖励 ${amount}', '獎勵 ${amount}', 'Reward ${amount}'],
        checked: ['已到账 ${amount}', '已到帳 ${amount}', 'Received ${amount}'],
        balance: ['余额 ${amount}', '餘額 ${amount}', 'Balance ${amount}'],
        successDescription: ['已到账 ${amount}', '已到帳 ${amount}', 'Received ${amount}'],
    };
    for (const [key, values] of Object.entries(expected)) {
        for (const [index, name] of LOCALES.entries()) {
            assert.equal(at(parsed[name], `home.checkIn.${key}`), values[index], `${name}: home.checkIn.${key}`);
            assert.deepEqual(placeholders(values[index]), ['amount']);
        }
    }
    for (const name of LOCALES) {
        assert.doesNotMatch(JSON.stringify(at(parsed[name], 'home.checkIn')), /点|點|points/);
        const admin = at(parsed[name], 'setting.checkIn');
        assert.equal(typeof admin, 'object', `${name}: setting.checkIn namespace missing`);
        assert.ok(admin && !Array.isArray(admin), `${name}: setting.checkIn must be an object`);
        assert.doesNotMatch(JSON.stringify(admin), name === 'en' ? /points/ : /点数|點數/);
    }
});

test('circuit-breaker audit summary keeps 2-second fail-open and hint points at the risk-audit page', () => {
    const expectedSummary = {
        zh_hans: '默认关闭；Key 抽屉单独开启；失败/超时 2 秒按未审查放行。',
        zh_hant: '預設關閉；Key 抽屜單獨開啟；失敗/逾時 2 秒按未審查放行。',
        en: 'Off by default; enable per key in its drawer; failure or a 2-second timeout allows traffic as unaudited.',
    };
    for (const name of LOCALES) {
        assert.equal(at(parsed[name], 'setting.circuitBreaker.audit.summary'), expectedSummary[name]);
        assert.match(at(parsed[name], 'setting.circuitBreaker.audit.summary'), /2/);
        assert.match(at(parsed[name], 'setting.circuitBreaker.audit.hint'),
            name === 'en' ? /Risk Audit page/ : /风控审查|風控審查/);
        assert.doesNotMatch(at(parsed[name], 'setting.circuitBreaker.audit.hint'),
            /instructions|requestaudit|enabled\+channel_id/);
    }
});

test('historical keys with external/rollback contracts remain present and unchanged in shape', () => {
    const retained = [
        'channel.form.gateNoQueueHint', 'channel.form.gateQueueNeedsLimit', 'channel.form.gateUnlimited',
        'channel.form.gateMaxPhrase', 'channel.form.gateRpmPhrase', 'channel.form.gateSummaryLine',
        'channel.form.gateSummaryQueue', 'channel.form.gateSummaryReject',
    ];
    for (const key of retained) {
        for (const name of LOCALES) {
            assert.equal(typeof at(parsed[name], key), 'string', `${name}: ${key} must stay`);
            assert.ok(at(parsed[name], key).trim(), `${name}: ${key} must not be blank`);
        }
    }
    for (const name of LOCALES) {
        assert.deepEqual(placeholders(at(parsed[name], 'channel.form.gateSummaryLine')), ['full', 'max', 'rpm']);
    }
    assert.equal(at(parsed.zh_hans, 'keys.table.unpricedNote'), '0 元用量');
    assert.equal(at(parsed.en, 'keys.table.unpricedNote'), '$0 usage');
    assert.equal(at(parsed.zh_hans, 'keys.table.usedPreviously'), '历史曾用');
    assert.match(at(parsed.en, 'keys.table.unpricedTip'), /token.*\$0/);
});

test('migration localize helper maps known built-in phrase fixtures and preserves unknown/raw text', () => {
    const { normalizeMigrationLocale, localizeMigrationMessage } = load('src/components/modules/migration/localize.ts');
    const cases = [
        ['waiting to start', '等待开始', '等待開始'],
        ['opening New API source database', '正在连接 New API 源数据库', '正在連線 New API 來源資料庫'],
        ['checking source users and quota settings', '正在核对源用户与额度设置', '正在核對來源使用者與額度設定'],
        ['scanning New API usage logs for active users', '正在扫描 New API 用量日志，识别活跃用户', '正在掃描 New API 用量日誌，找出活躍使用者'],
        ['building dry-run report', '正在生成试运行报告', '正在產生試運行報告'],
        ['dry-run report completed', '试运行报告已完成', '試運行報告已完成'],
        ['importing users, balances, and usage summaries', '正在导入用户、余额与用量摘要', '正在匯入使用者、餘額與用量摘要'],
        ['migration completed', '迁移已完成', '遷移已完成'],
        ['completed', '已完成', '已完成'],
        ['failed', '失败', '失敗'],
        ['canceled', '已取消', '已取消'],
        ['dry-run only; target database was not modified', '仅试运行：目标数据库未被修改', '僅試運行：目標資料庫未被修改'],
        ['summary-only migration: imported users keep balance and usage summary notes; detailed New API logs are not copied into Moxia relay logs',
            '仅摘要迁移：导入的用户保留余额与用量摘要记录；New API 的详细日志不会复制到 Moxia 的转发日志',
            '僅摘要遷移：匯入的使用者保留餘額與用量摘要記錄；New API 的詳細日誌不會複製到 Moxia 的轉發日誌'],
        ['summary-only migration: New API tokens/API keys are not imported; migrated users must create fresh Moxia API keys',
            '仅摘要迁移：不会导入 New API 的令牌/API 密钥；迁移后的用户需要重新创建 Moxia API 密钥',
            '僅摘要遷移：不會匯入 New API 的權杖/API 金鑰；遷移後的使用者需要重新建立 Moxia API 金鑰'],
        ['include_logs was requested but ignored by the summary-only migration policy',
            '已选择导入详细日志，但本次迁移仅保留用量摘要，不导入详细日志。',
            '已選擇匯入詳細日誌，但本次遷移僅保留用量摘要，不匯入詳細日誌。'],
        ['include_api_keys was requested but ignored by the summary-only migration policy',
            '已选择导入旧密钥，但本次迁移不导入旧密钥；迁移后的用户需重新创建 API Key。',
            '已選擇匯入舊金鑰，但本次遷移不匯入舊金鑰；遷移後的使用者需重新建立 API 金鑰。'],
    ];
    assert.equal(cases.length, 16);
    for (const [english, hans, hant] of cases) {
        assert.equal(localizeMigrationMessage(english, 'zh-Hans'), hans);
        assert.equal(localizeMigrationMessage(english, 'zh_hans'), hans);
        assert.equal(localizeMigrationMessage(english, 'zh-Hant'), hant);
        assert.equal(localizeMigrationMessage(english, 'zh_hant'), hant);
        assert.equal(localizeMigrationMessage(english, 'en'), english);
        assert.equal(localizeMigrationMessage(english, 'en-US'), english);
        assert.equal(localizeMigrationMessage(english, 'fr'), english);
        assert.equal(localizeMigrationMessage(english, ''), hans);
    }
    const unknown = 'driver diagnostic: duplicate key on row 7';
    assert.equal(localizeMigrationMessage(unknown, 'zh-Hans'), unknown);
    assert.equal(localizeMigrationMessage(unknown, 'zh-Hant'), unknown);
    assert.equal(localizeMigrationMessage('  unknown diagnostic  ', 'zh-Hans'), '  unknown diagnostic  ');
    assert.equal(localizeMigrationMessage('prefix building dry-run report', 'zh-Hans'), 'prefix building dry-run report');
    assert.equal(localizeMigrationMessage('building dry-run report suffix', 'zh-Hant'), 'building dry-run report suffix');
    assert.equal(localizeMigrationMessage('  building dry-run report  ', 'zh-Hans'), '正在生成试运行报告');
    assert.equal(normalizeMigrationLocale('zh-Hans'), 'zh-hans');
    assert.equal(normalizeMigrationLocale('zh_hans'), 'zh-hans');
    assert.equal(normalizeMigrationLocale('zh'), 'zh-hans');
    assert.equal(normalizeMigrationLocale('zh-Hant'), 'zh-hant');
    assert.equal(normalizeMigrationLocale('zh_hant'), 'zh-hant');
    assert.equal(normalizeMigrationLocale('zh-TW'), 'zh-hant');
    assert.equal(normalizeMigrationLocale('zh-HK'), 'zh-hant');
    assert.equal(normalizeMigrationLocale('en'), 'en');
    assert.equal(normalizeMigrationLocale('en-US'), 'en');
    assert.equal(normalizeMigrationLocale('fr'), 'en');
    assert.equal(normalizeMigrationLocale(null), 'zh-hans');
    for (const [english, hans, hant] of cases.slice(14)) {
        assert.doesNotMatch(hans, /include_logs|include_api_keys/);
        assert.doesNotMatch(hant, /include_logs|include_api_keys/);
        assert.ok(hans && hant && english);
    }
});
