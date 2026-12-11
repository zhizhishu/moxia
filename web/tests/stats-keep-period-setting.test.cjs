// Run from web/: node --test tests/stats-keep-period-setting.test.cjs
// 用量与总览数据保留天数（stats_keep_period，0 = 永久）：
//   - 设置键接进 SettingKey，统计卡读/存都走这个键，0..36500 之外不落库
//   - 日志卡的保存天数旁边写明「只清请求日志」，日志卡改用 D3 区域面
//   - 仪表盘/用量页的截断提示指向「用量与总览数据保留期」，三语齐全
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '../..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');
const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const locale = (name) => JSON.parse(read(`web/public/locale/${name}.json`));

test('stats_keep_period is a SettingKey next to the relay log keys', () => {
    const source = read('web/src/api/endpoints/setting.ts');
    assert.match(source, /RelayLogKeepPeriod: 'relay_log_keep_period',\r?\n\s*StatsKeepPeriod: 'stats_keep_period',/);
});

test('the stats card reads the confirmed value and saves only 0..36500 integers', () => {
    const hook = read('web/src/components/modules/setting/system/useNetworkSettings.ts');
    assert.match(hook, /useSettingList/);
    assert.match(hook, /s\.key === SettingKey\.StatsKeepPeriod/);
    assert.match(hook, /DEFAULT_STATS_KEEP_PERIOD = '0'/, 'missing key renders as the backend default 0');
    assert.match(hook, /initialStatsKeepPeriod\.current = value/, 'poll sync updates the saved baseline');
    assert.match(hook, /statsKeepPeriod, setStatsKeepPeriod, initialStatsKeepPeriod,/, 'state/ref pair is exposed to the section');

    const section = read('web/src/components/modules/setting/system/NetworkSection.tsx');
    assert.match(section, /STATS_KEEP_PERIOD_MAX_DAYS = 36500/);
    assert.match(section, /Number\.isInteger\(numericValue\) \|\| numericValue < 0 \|\| numericValue > STATS_KEEP_PERIOD_MAX_DAYS/);
    assert.match(section, /toast\.error\(t\('statsKeepPeriod\.invalid'\)\)/);
    assert.match(section, /setSetting\.mutate\(\{ key: SettingKey\.StatsKeepPeriod, value: normalizedValue \}/);
    assert.match(section, /max=\{STATS_KEEP_PERIOD_MAX_DAYS\}/);
    assert.match(section, /onBlur=\{saveStatsKeepPeriod\}/);
    for (const key of ['label', 'description', 'placeholder', 'invalid']) {
        assert.match(section, new RegExp(`t\\('statsKeepPeriod\\.${key}'\\)`), `setting.statsKeepPeriod.${key} is rendered`);
    }
});

test('log card: request-log retention says it leaves usage/overview stats alone', () => {
    const source = read('web/src/components/modules/setting/Log.tsx');
    assert.match(source, /t\('log\.keepPeriod\.hint'\)/);
    assert.match(source, /className="space-y-4 rounded-2xl bg-surface-region p-4" data-slot="region"/);
    assert.doesNotMatch(source, /bg-background/);
});

test('dashboard truncation notice points at the usage & overview retention period', () => {
    const page = read('web/src/components/modules/dashboard/index.tsx');
    assert.match(page, /t\('cleaned', \{ date: oldestLabel \}\)/);
    for (const name of LOCALES) {
        const { cleaned } = locale(name).dashboard;
        assert.match(cleaned, /\{date\}/, `${name}: dashboard.cleaned keeps the {date} placeholder`);
        assert.doesNotMatch(cleaned, /日志已清理|日誌已清理|were cleaned/, `${name}: dashboard.cleaned no longer blames log cleanup`);
        assert.doesNotMatch(JSON.stringify(locale(name).dashboard), /日志被清理|日誌被清理|logs were cleaned/, `${name}: dashboard tips no longer blame log cleanup`);
    }
});

test('the three locales carry the exact stats retention copy and the log retention hint', () => {
    const expected = {
        zh_hans: {
            label: '用量与总览数据保留天数',
            description: '与请求日志独立清理；日志循环清理时自动压缩归档用量与总览数据。0 = 永久保留。',
            hint: '只清请求日志，不影响用量与总览统计。',
        },
        zh_hant: {
            label: '用量與總覽資料保留天數',
            description: '與請求日誌獨立清理；日誌循環清理時自動壓縮歸檔用量與總覽資料。0 = 永久保留。',
            hint: '只清請求日誌，不影響用量與總覽統計。',
        },
        en: {
            label: 'Usage & overview data retention (days)',
            description: 'Cleaned up independently of request logs; when logs rotate, usage and overview data is compacted and archived automatically. 0 = keep forever.',
            hint: 'Only request logs are cleaned; usage and overview stats are kept.',
        },
    };
    for (const name of LOCALES) {
        const setting = locale(name).setting;
        const row = setting.statsKeepPeriod;
        assert.ok(row, `${name}: setting.statsKeepPeriod missing`);
        assert.equal(row.label, expected[name].label, `${name}: setting.statsKeepPeriod.label`);
        assert.equal(row.description, expected[name].description, `${name}: setting.statsKeepPeriod.description`);
        assert.equal(setting.log.keepPeriod.hint, expected[name].hint, `${name}: setting.log.keepPeriod.hint`);
        for (const key of ['placeholder', 'invalid']) {
            assert.ok(row[key]?.trim(), `${name}: setting.statsKeepPeriod.${key} must not be blank`);
        }
        assert.match(row.invalid, /36500/, `${name}: the invalid hint states the upper bound`);
    }
});
