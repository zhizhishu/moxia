// Run from web/: node --test tests/moxia-branding.test.cjs
// 前端运行期品牌迁移（非存储部分）：
//   - 接入说明：X-Moxia-Plan / MOXIA_API_KEY / moxia provider；Key 原文照抄
//   - Key 列表：旧 sk-octopus- 只加「旧版」徽标，值不改名、复制仍是原文
//   - 提示词身份模板：默认 Moxia，新旧两套标记都认，边界不全时拒绝保存
//   - 日志人话：moxia_* 与历史 octopus_* 同义，指纹来源新旧都认
//   - 红队案例 schema、创意 PNG postMessage：新值写出，旧值可读
/* eslint-disable @typescript-eslint/no-require-imports -- CommonJS test harness, same as the other tests/*.test.cjs */
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const src = (...parts) => readFileSync(path.join(__dirname, '..', 'src', ...parts), 'utf8');

// ---- setup guides -------------------------------------------------------------

test('setup guide: plan header, provider and env var use the Moxia names, key is copied verbatim', () => {
    const guide = load('src/components/modules/key/lib/key-guide.ts');
    const input = { baseUrl: 'https://app.example', apiKey: 'sk-octopus-RAWKEY-Hm4q', models: [], shell: 'unix', plan: 'svip' };

    const curl = guide.buildCurl('openai-compatible', input);
    assert.match(curl, /-H "X-Moxia-Plan: svip"/);
    assert.doesNotMatch(curl, /X-Octopus-Plan/);
    assert.match(curl, /Bearer sk-octopus-RAWKEY-Hm4q/, 'legacy key value is used exactly as stored');

    const claude = guide.buildGuide('claude', input);
    assert.match(claude[0].code, /ANTHROPIC_CUSTOM_HEADERS="X-Moxia-Plan: svip"/);
    assert.match(JSON.parse(claude[1].code).env.ANTHROPIC_AUTH_TOKEN, /^sk-octopus-RAWKEY-Hm4q$/);

    const codex = guide.buildGuide('codex', { ...input, models: ['gpt-5-codex'] });
    assert.match(codex[0].code, /^model_provider = "moxia"$/m);
    assert.match(codex[0].code, /^\[model_providers\.moxia\]$/m);
    assert.match(codex[0].code, /^name = "Moxia"$/m);
    assert.match(codex[0].code, /^env_key = "MOXIA_API_KEY"$/m);
    assert.match(codex[0].code, /http_headers = \{ "X-Moxia-Plan" = "svip" \}/);
    assert.match(codex[1].code, /MOXIA_API_KEY="sk-octopus-RAWKEY-Hm4q"/);
    assert.doesNotMatch(codex[0].code + codex[1].code, /OCTOPUS_API_KEY|X-Octopus-Plan|"Octopus"/);

    const noPlan = guide.buildCurl('anthropic', { ...input, plan: undefined });
    assert.doesNotMatch(noPlan, /X-Moxia-Plan/);
});

test('guide dialogs and access-plan help text no longer advertise the old header name', () => {
    for (const file of [
        ['components', 'modules', 'key', 'components', 'key-guide-dialog.tsx'],
        ['components', 'modules', 'access-plan', 'text.ts'],
    ]) {
        const source = src(...file);
        assert.doesNotMatch(source, /X-Octopus-Plan/, `${file.join('/')} still mentions X-Octopus-Plan`);
        assert.doesNotMatch(source, /your-octopus\.example/);
    }
});

// ---- API key list: legacy badge ----------------------------------------------

test('legacy key detection labels the old prefix only; mask display is unchanged', () => {
    const filters = load('src/components/modules/key/lib/key-filters.ts');
    assert.equal(filters.LEGACY_KEY_PREFIX, 'sk-octopus-');
    assert.equal(filters.CURRENT_KEY_PREFIX, 'sk-moxia-');
    assert.equal(filters.isLegacyProviderKey('sk-octopus-AbCdHm4q'), true);
    assert.equal(filters.isLegacyProviderKey('  SK-OCTOPUS-AbCd  '), true);
    assert.equal(filters.isLegacyProviderKey('sk-moxia-AbCdHm4q'), false);
    assert.equal(filters.isLegacyProviderKey(''), false);
    assert.equal(filters.isLegacyProviderKey(null), false);
    assert.equal(filters.maskKey('sk-octopus-AbCdEfGhIjKlMnOpHm4q'), 'sk-…Hm4q');
    assert.equal(filters.maskKeyLong('sk-octopus-AbCdEfGhIjKlMnOpHm4q'), 'sk-octopus-AbCd••••Hm4q');
});

const widgets = (names) => Object.fromEntries(names.split(' ').map((name) => [name, name]));

function walk(node, visit) {
    if (Array.isArray(node)) return node.forEach((child) => walk(child, visit));
    if (!node || typeof node !== 'object') return;
    visit(node);
    walk(node.props?.children, visit);
}

function renderMaskedKey(value) {
    const mod = load('src/components/modules/key/components/bits.tsx', {
        'next-intl': { useTranslations: () => (key) => key },
        '@/components/common/CopyButton': widgets('CopyIconButton'),
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/components/modules/user/lib/balance-preview': { formatUSD: (value) => String(value) },
        '@/components/modules/user/components/shared': { useRelTime: () => () => '' },
        '@/components/modules/user/components/ui-bits': widgets('Bar Pill Tip'),
        '../lib/key-filters': load('src/components/modules/key/lib/key-filters.ts'),
    });
    return mod.MaskedKey({ value });
}

test('legacy badge: shown for sk-octopus- keys, and the copied value is the raw stored key', () => {
    const legacy = renderMaskedKey('sk-octopus-AbCdHm4q');
    const legacyPills = [];
    const copyButtons = [];
    walk(legacy, (node) => {
        if (node.type === 'Pill') legacyPills.push(node);
        if (node.type === 'CopyIconButton') copyButtons.push(node);
    });
    assert.equal(legacyPills.length, 1, 'one Legacy badge');
    assert.equal(legacyPills[0].props.children, 'legacyKeyBadge');
    assert.equal(copyButtons.length, 1);
    assert.equal(copyButtons[0].props.text, 'sk-octopus-AbCdHm4q', 'copy keeps the original value, no alias is synthesized');

    const current = renderMaskedKey('sk-moxia-AbCdHm4q');
    const currentPills = [];
    const currentCopy = [];
    walk(current, (node) => {
        if (node.type === 'Pill') currentPills.push(node);
        if (node.type === 'CopyIconButton') currentCopy.push(node);
    });
    assert.equal(currentPills.length, 0, 'current keys carry no badge');
    assert.equal(currentCopy[0].props.text, 'sk-moxia-AbCdHm4q');
});

// ---- prompt identity template --------------------------------------------------

test('identity template: Moxia defaults round-trip, legacy markers are recognised and replaced', () => {
    const identity = load('src/components/modules/prompt/prompt-identity.ts');
    const preset = identity.buildIdentityPreset({ mode: 'brand', displayName: 'Moxia 助手', style: '专业、清晰' });
    assert.match(preset, /Moxia 助手/);
    assert.match(preset, /不代表底层模型/);

    // 新标记：重复替换只留一段，标记外内容原样保留。
    const first = identity.upsertIdentityPreset('管理员规则 A\n尾部规则 B', preset);
    assert.match(first, /管理员规则 A/);
    assert.match(first, /尾部规则 B/);
    assert.equal((first.match(/【Moxia 助手身份预设开始】/g) ?? []).length, 1);
    const again = identity.upsertIdentityPreset(first, identity.buildIdentityPreset({ mode: 'brand', displayName: 'Moxia 助手 v2', style: '简洁' }));
    assert.equal((again.match(/【Moxia 助手身份预设开始】/g) ?? []).length, 1);
    assert.match(again, /Moxia 助手 v2/);
    assert.doesNotMatch(again, /专业、清晰/);
    assert.match(again, /管理员规则 A/);
    assert.match(again, /尾部规则 B/);

    // 旧标记：升级后第一次替换换成新标记，不叠第二段，也不改动标记外文字。
    const legacyBlock = '前置自定义说明\n【Octopus 助手身份预设开始】\n旧品牌内容\n【Octopus 助手身份预设结束】\n后置自定义说明';
    const migrated = identity.upsertIdentityPreset(legacyBlock, preset);
    assert.doesNotMatch(migrated, /Octopus 助手身份预设/);
    assert.doesNotMatch(migrated, /旧品牌内容/);
    assert.equal((migrated.match(/【Moxia 助手身份预设开始】/g) ?? []).length, 1);
    assert.match(migrated, /前置自定义说明/);
    assert.match(migrated, /后置自定义说明/);

    // 边界不完整：保守报错，不猜着改。
    for (const broken of ['【Moxia 助手身份预设开始】\n没有结尾', '【Octopus 助手身份预设开始】\n没有结尾', 'x【Octopus 助手身份预设开始】y【Moxia 助手身份预设开始】z']) {
        assert.throws(() => identity.upsertIdentityPreset(broken, preset), /边界不完整/, broken);
    }
    assert.equal(identity.upsertIdentityPreset('原有规则', ''), '原有规则');
});

test('prompt UI defaults to the Moxia display name without hardcoding it into neutral mode', () => {
    const page = src('components', 'modules', 'prompt', 'index.tsx');
    const builder = src('components', 'modules', 'prompt', 'PromptIdentityBuilder.tsx');
    assert.match(page, /useState\('Moxia 助手'\)/);
    assert.doesNotMatch(page, /useState\('Octopus 助手'\)/);
    assert.match(builder, /'Moxia 助手'/);
    assert.match(builder, /placeholder="Moxia 助手"/);
});

// ---- log humanizers ------------------------------------------------------------

test('log humanizer: moxia_* and historical octopus_* codes read identically, unknown codes still prettified', () => {
    const humanize = load('src/components/modules/log/humanize.ts');
    assert.equal(humanize.canonicalBrandedCode('octopus_upstream_rate_limited'), 'moxia_upstream_rate_limited');
    assert.equal(humanize.canonicalBrandedCode('moxia_upstream_rate_limited'), 'moxia_upstream_rate_limited');
    assert.equal(humanize.canonicalBrandedCode('upstream_error'), 'upstream_error');

    const pairs = [
        ['upstream_unavailable', '上游服务不可用'],
        ['upstream_rate_limited', '上游限流（请求太频繁被挡）'],
        ['client_canceled', '客户端自己取消了请求'],
        ['model_not_supported', '模型不在该 API Key 的允许清单里'],
        ['all_channels_failed', '所有渠道都失败了'],
    ];
    for (const [suffix, label] of pairs) {
        assert.equal(humanize.humanizeErrorCode(`moxia_${suffix}`), label);
        assert.equal(humanize.humanizeErrorCode(`octopus_${suffix}`), label, `${suffix}: historical rows keep their wording`);
    }
    assert.equal(humanize.humanizeErrorCode('some_unknown_code'), 'some unknown code');

    for (const suffix of ['client_canceled', 'client_timeout', 'route_unresolved', 'no_available_channel', 'upstream_rate_limited', 'upstream_stream_timeout', 'upstream_bad_request']) {
        const fresh = humanize.getLogVerdict({ error_code: `moxia_${suffix}`, error_status: 0, attempts: [] }, 'error');
        const old = humanize.getLogVerdict({ error_code: `octopus_${suffix}`, error_status: 0, attempts: [] }, 'error');
        assert.deepEqual(fresh, old, `${suffix}: both prefixes give the same verdict`);
    }
    assert.equal(humanize.humanizeSessionSource('moxia:request_fingerprint'), '按请求指纹自动识别');
    assert.equal(humanize.humanizeSessionSource('octopus:request_fingerprint'), '按请求指纹自动识别');
});

// ---- redteam + creative PNG ---------------------------------------------------

test('redteam case schema: new cases write moxia v1, legacy v1 stays readable and is never rewritten', () => {
    const api = load('src/api/endpoints/redteam-lab-v2.ts', {
        '@tanstack/react-query': {},
        '../client': { apiClient: {} },
    });
    assert.equal(api.MOXIA_REDTEAM_CASE_SCHEMA, 'moxia.redteam.case.v1');
    assert.equal(api.LEGACY_REDTEAM_CASE_SCHEMA, 'octopus.redteam.case.v1');
    assert.deepEqual([...api.REDTEAM_CASE_SCHEMAS], ['moxia.redteam.case.v1', 'octopus.redteam.case.v1']);
    assert.equal(api.isSupportedRedTeamCaseSchema('moxia.redteam.case.v1'), true);
    assert.equal(api.isSupportedRedTeamCaseSchema('octopus.redteam.case.v1'), true);
    assert.equal(api.isSupportedRedTeamCaseSchema('redteam.case.v2'), false);
    assert.equal(api.isSupportedRedTeamCaseSchema(null), false);
    const blank = api.blankV2CaseSpec('case-1');
    assert.equal(blank.schema, 'moxia.redteam.case.v1');
    // 保存路径原样回传 spec：旧案例不会被静默改成新 schema（那会凭空生成新 sha256 版本）。
    const source = src('api', 'endpoints', 'redteam-lab-v2.ts');
    assert.match(source, /mutationFn: \(spec: RedTeamV2CaseSpec\) => apiClient\.post<RedTeamV2Case>\(`\$\{V2\}\/cases`, spec\)/);
    assert.doesNotMatch(source, /spec\.schema\s*=/);
    const ui = src('components', 'modules', 'prompt', 'RedTeamV2.tsx');
    assert.match(ui, /"schema":"moxia\.redteam\.case\.v1"/);
    // 已有案例（含历史 octopus schema）载入后编辑再保存：draft 是原 spec 的浅展开，
    // schema / 内容字段都不会被重写；未改动时按钮直接禁用，连新版本都不会建。
    assert.match(ui, /const cloneSpec = \(item: RedTeamV2CaseSpec\): RedTeamV2CaseSpec => \(\{\s*\.\.\.item,/);
    assert.match(ui, /const item = await saveCase\.mutateAsync\(draft\);/);
    assert.match(ui, /disabled=\{savedMatch \|\| saveCase\.isPending\}/);
    assert.match(ui, /JSON\.stringify\(draft\) === JSON\.stringify\(cloneSpec\(selected\.spec\)\)/);
    // 组件里没有硬写新 schema 的地方：只有 blankV2CaseSpec（新案例）会带 moxia 取值。
    assert.doesNotMatch(ui, /schema:\s*'moxia\.redteam\.case\.v1'/);
});

test('creative PNG postMessage: writer emits moxia and reader accepts both message types', () => {
    const frame = load('src/components/modules/model-audit/creative-frame.ts');
    assert.equal(frame.CREATIVE_PNG_MESSAGE_TYPE, 'moxia-creative-png');
    assert.equal(frame.LEGACY_CREATIVE_PNG_MESSAGE_TYPE, 'octopus-creative-png');
    const doc = frame.creativeRasterSrcDoc('<svg xmlns="http://www.w3.org/2000/svg"></svg>', 'a'.repeat(32), 10, 10);
    assert.match(doc, /"moxia-creative-png"/);
    assert.doesNotMatch(doc, /"octopus-creative-png"/);

    const token = 'b'.repeat(32);
    const png = new ArrayBuffer(8);
    assert.equal(frame.creativePNGMessageParse({ type: 'moxia-creative-png', token, png }, token), png);
    assert.equal(frame.creativePNGMessageParse({ type: 'octopus-creative-png', token, png }, token), png, 'old tab messages still work');
    assert.equal(frame.creativePNGMessageParse({ type: 'other', token, png }, token), undefined);
    assert.equal(frame.creativePNGMessageParse({ type: 'moxia-creative-png', token: 'wrong-token-wrong-token', png }, token), undefined);
    assert.equal(frame.creativePNGMessageParse({ type: 'octopus-creative-png', token, png: null }, token), null);
});

// ---- locales ------------------------------------------------------------------

test('locales: placeholders and plan header are Moxia-branded, legacy keys are labelled as legacy', () => {
    for (const lang of ['zh_hans', 'zh_hant', 'en']) {
        const raw = readFileSync(path.join(__dirname, '..', 'public', 'locale', `${lang}.json`), 'utf8');
        const data = JSON.parse(raw);
        assert.ok(!raw.includes('X-Octopus-Plan'), `${lang}: plan header renamed`);
        assert.ok(raw.includes('X-Moxia-Plan'), `${lang}: plan header present`);
        assert.ok(!data.mcp.keyMissingHint.includes('sk-octopus-xxxxxxxx'), `${lang}: mcp placeholder renamed`);
        assert.ok(!data.login.apikeyPlaceholder.includes('sk-octopus-'), `${lang}: login placeholder renamed`);
        assert.ok(data.mcp.keyMissingHint.includes('sk-moxia-xxxxxxxx'), `${lang}: mcp placeholder`);
        assert.ok(data.login.apikeyPlaceholder.includes('sk-moxia-'), `${lang}: login placeholder`);
    }
});
