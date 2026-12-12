// Runner only: node --test tests/copy-and-key-cleanup.test.cjs
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const read = (file) => fs.readFileSync(path.join(__dirname, '..', file), 'utf8');
const moduleFile = (file) => `src/components/modules/${file}`;
const source = (file) => read(moduleFile(file));
const locales = ['zh_hans', 'zh_hant', 'en'].map((name) => JSON.parse(read(`public/locale/${name}.json`)));
const at = (object, key) => key.split('.').reduce((value, part) => value?.[part], object);
const jsx = (type, props) => ({ type, props });
function nodes(tree, found = []) {
    if (Array.isArray(tree)) tree.forEach((child) => nodes(child, found));
    else if (tree && typeof tree === 'object') { found.push(tree); nodes(tree.props?.children, found); }
    return found;
}
function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' ? leafKeys(value, dotted) : [dotted];
    }).sort();
}
const removed = {
    'model/plan-pricing-bar.tsx': ['planHint'],
    'key/index.tsx': ['page.leadAdminMine', 'page.otherUsersHint'],
    'user/index.tsx': ['page.lead'],
    'setting/index.tsx': ['routeModeOverride.description', 'routeModeOverride.movedHint'],
    'channel/form/IdentitySection.tsx': ['cloakProfileHint'],
    'channel/Form.tsx': ['promptMovedLink'],
    'channel/form/ModelsSection.tsx': ['modelMappingHint'],
    'dashboard/index.tsx': ['subtitle'],
    'usage.tsx': ['subtitle'],
    'risk-audit/index.tsx': ['lead'],
    'risk-audit/rule-dialog.tsx': ['idHint'],
    'redact/index.tsx': ['global.subtitle'],
    'mcp/index.tsx': ['advancedHint'],
};
const changed = [...Object.keys(removed), 'setting/CircuitBreaker.tsx', 'log/AutoRefreshControl.tsx',
    'prompt/PromptIdentityBuilder.tsx', 'key/guest/index.tsx', 'key/components/bits.tsx',
    'migration/index.tsx', 'migration/localize.ts'];

test('named filler is not rendered; compact links and contextual help remain', () => {
    for (const [file, keys] of Object.entries(removed)) {
        for (const key of keys) assert.ok(!source(file).includes(`('${key}')`), `${file}: ${key}`);
    }
    assert.doesNotMatch(source('setting/index.tsx'), /SettingRouteModeMoved/);
    assert.match(source('channel/Form.tsx'), /t\('promptMovedHint'\)/);
    assert.match(source('channel/form/IdentitySection.tsx'), /t\('cloakModeHint'\)/);
    assert.match(source('risk-audit/rule-dialog.tsx'), /td\('idTip'\)/);
    assert.match(source('log/AutoRefreshControl.tsx'), /title=\{t\('hint'\)\}/);
    const circuit = source('setting/CircuitBreaker.tsx');
    assert.match(circuit, /<TooltipContent>\s*\{t\('circuitBreaker.audit.hint'\)\}\s*<\/TooltipContent>/);
    assert.doesNotMatch(circuit, /<p\b[^>]*>\s*\{t\('circuitBreaker.audit.hint'\)/);
    assert.match(circuit, /t\('circuitBreaker\.audit\.openPage'\)/);
    assert.doesNotMatch(circuit, /requestaudit\.Rule|enabled\+channel_id/);
    assert.match(source('prompt/PromptIdentityBuilder.tsx'), /<HelpTip content=\{t\('identityBuilder.isolationTip'\)\}/);
    assert.doesNotMatch(source('prompt/PromptIdentityBuilder.tsx'), /建议先在全局启用|这里只控制普通对话的品牌称呼/);
});

test('billing, redaction, audit fail-open and explicit-save safeguards remain', () => {
    assert.match(source('user/components/user-limits.tsx'), /t\('admissionNote'\)/);
    assert.match(source('redact/index.tsx'), /t\('global.masterHint'\)/);
    assert.match(source('setting/CircuitBreaker.tsx'), /t\('circuitBreaker.audit.summary'\)/);
    assert.match(source('prompt/PromptIdentityBuilder.tsx'), /onClick=\{onApplyGlobal\}/);
    for (const [index, dictionary] of locales.entries()) {
        assert.match(at(dictionary, 'userLimits.admissionNote'), /12/);
        assert.equal(at(dictionary, 'redact.global.masterHint'), ['关闭后所有渠道都不做脱敏。', '關閉後所有渠道都不做脫敏。', 'When off, no channel is redacted.'][index]);
        assert.match(at(dictionary, 'setting.circuitBreaker.audit.summary'), /2/);
        assert.doesNotMatch(at(dictionary, 'setting.circuitBreaker.audit.hint'), /instructions|requestaudit|enabled\+channel_id/);
        assert.match(at(dictionary, 'setting.circuitBreaker.audit.hint'), index === 2 ? /Audit page/ : /审查|審查/);
        assert.equal(at(dictionary, 'setting.circuitBreaker.audit.openPage'), ['前往审查配置', '前往審查設定', 'Open Audit'][index]);
        assert.match(at(dictionary, 'setting.circuitBreaker.audit.summary'), index === 2 ? /unaudited/ : /未[审審]查.*放行/);
        assert.match(at(dictionary, 'prompt.identityBuilder.summary'), index === 2 ? /keeps existing instructions/ : /保留原有指令/);
        assert.match(at(dictionary, 'prompt.identityBuilder.isolationTip'), index === 2 ? /[Ss]av/ : /保存|儲存/);
    }
});

test('last use distinguishes history, no use, explicit false, and a real timestamp', () => {
    let usage;
    const bits = load(moduleFile('key/components/bits.tsx'), {
        react: { createContext: () => ({ Provider: 'UsageProvider' }), useContext: () => usage },
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useTranslations: () => (key) => key },
        '@/components/common/CopyButton': { CopyIconButton: 'CopyIconButton' },
        '@/lib/utils': { cn: (...classes) => classes.filter(Boolean).join(' ') },
        '@/components/modules/user/lib/balance-preview': { formatUSD: (value) => `$${value}` },
        '@/components/modules/user/components/shared': { useRelTime: () => () => 'RECENT' },
        '@/components/modules/user/components/ui-bits': { Bar: 'Bar', Pill: 'Pill', Tip: 'Tip' },
    });
    const apiKey = { id: 7, last_used_at: 0 };
    const render = (extra = {}) => bits.LastUsedCell({ apiKey, nowSec: 1_800_000_000, ...extra });
    assert.equal(render({ hasUsage: true }).props.children, 'usedPreviously');
    assert.equal(render({ hasUsage: false }).props.children, 'neverUsed');
    assert.equal(render({ apiKey: { id: 7 } }).props.children, 'neverUsed');
    usage = (id) => id === 7;
    assert.equal(render().props.children, 'usedPreviously');
    assert.equal(render({ hasUsage: false }).props.children, 'neverUsed');
    const provider = bits.KeyUsageProvider({ hasUsageOf: usage, children: 'rows' });
    assert.equal(provider.props.value(7), true);
    assert.equal(provider.props.children, 'rows');
    const dated = render({ apiKey: { id: 7, last_used_at: 1_700_000_000, last_used_ip: '203.0.113.7' } });
    assert.ok(nodes(dated).some((node) => node.props?.children === 'RECENT'));
    assert.ok(nodes(dated).some((node) => node.props?.children === '203.0.113.7'));
    for (const cap of [0, 10]) {
        const cell = bits.SpendCell({ spent: 0, cap, unpriced: true });
        const badge = nodes(cell).find((node) => node.props?.children === 'unpricedNote');
        assert.equal(badge?.props.title, 'unpricedTip');
        assert.ok(!nodes(bits.SpendCell({ spent: 0, cap })).some((node) => node.props?.children === 'unpricedNote'));
    }
    for (const file of ['key/index.tsx', 'key/guest/index.tsx']) {
        const code = source(file);
        assert.match(code, /\(s\.input_token\.raw \+ s\.output_token\.raw\) > 0 \|\| \(s\.request_success\?\.raw \?\? 0\) > 0/);
    }
    const page = source('key/index.tsx');
    const providerBody = page.slice(page.indexOf('<KeyUsageProvider hasUsageOf={hasUsageOf}>'), page.indexOf('</KeyUsageProvider>'));
    assert.match(providerBody, /<KeysTable\b/);
    assert.match(providerBody, /<KeysMobileList\b/);
    assert.equal((source('key/guest/index.tsx').match(/hasUsage=\{hasUsageOf\(k\.id\)\}/g) || []).length, 2);
});

test('three locales retain identical keys, placeholders, formatting and factual key copy', () => {
    const expected = leafKeys(locales[0]);
    for (const [index, dictionary] of locales.entries()) {
        assert.deepEqual(leafKeys(dictionary), expected);
        for (const key of expected) {
            const placeholders = (value) => [...new Set([...String(value).matchAll(/\{(\w+)\s*[,}]/g)].map((m) => m[1]))].sort();
            assert.deepEqual(placeholders(at(dictionary, key)), placeholders(at(locales[0], key)), key);
        }
        assert.equal(at(dictionary, 'keys.table.unpricedNote'), ['费用 $0', '費用 $0', '$0 cost'][index]);
        assert.equal(at(dictionary, 'keys.table.usedPreviously'), ['历史曾用', '歷史曾用', 'Used previously'][index]);
        assert.match(at(dictionary, 'keys.table.unpricedTip'), /token.*\$0/);
        assert.doesNotMatch(at(dictionary, 'keys.table.unpricedTip'), /未定[价價]|unpriced|not billed|不[计計][费費]|no pric/i);
        const name = ['zh_hans', 'zh_hant', 'en'][index];
        const text = read(`public/locale/${name}.json`);
        assert.ok(text.endsWith('\n'));
        assert.ok(!text.endsWith('\n\n'));
        assert.ok(!text.includes('\r'));
        assert.equal(text, `${JSON.stringify(dictionary, null, 2)}\n`);
        assert.ok(!text.startsWith('\uFEFF'));
        assert.doesNotMatch(text, /[\t ]+\r?$/m);
    }
});

test('changed TSX stays within 500 lines, native-select-free and zero design-system debt', () => {
    assert.deepEqual(JSON.parse(read('tests/fixtures/design-system-baseline.json')), { entries: {} });
    for (const file of changed) {
        const code = source(file);
        const lines = code.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n').length;
        assert.ok(lines <= 500, `${file}: ${lines} lines`);
        assert.ok(!code.startsWith('\uFEFF'), file);
        assert.doesNotMatch(code, /[\t ]+\r?$/m, file);
        assert.doesNotMatch(code, /<select\b/, file);
        assert.doesNotMatch(code, /(?<![\w-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)(?![\w-])/, file);
        assert.doesNotMatch(code, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])|(?<![\w-])z-\[\d+\]/, file);
    }
});
