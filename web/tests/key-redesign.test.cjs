const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const readSrc = (rel) => fs.readFileSync(path.resolve(__dirname, '..', rel), 'utf8');

const f = load('src/components/modules/key/lib/key-filters.ts');
const g = load('src/components/modules/key/lib/key-guide.ts');
const NOW = 1_800_000_000;
const DAY = 86400;

const key = (over) => ({ id: 1, name: 'k', api_key: 'sk-moxia-AbCdEfGhIjKlMnOpHm4q', user_id: 2, enabled: true, ...over });

// Hook 行为直接读生产代码：旧调用的缓存键不动，新范围仍共享失效前缀。
test('Key 列表范围：旧缓存兼容、mine/all/userID URL 与 enabled 独立生效', async () => {
    const urls = [];
    const { useAPIKeyList } = load('src/api/endpoints/apikey.ts', {
        '@tanstack/react-query': { useQuery: (options) => options },
        '../client': { apiClient: { get: async (url) => { urls.push(url); return []; } } },
        '@/lib/logger': { logger: {} },
        './user': { useAuthStore: () => ({}) },
        './stats': { formatStatsAPIKeyUsage: (value) => value },
    });
    const cases = [
        [undefined, ['apikeys', 'list'], '/api/v1/apikey/list', true],
        [{}, ['apikeys', 'list'], '/api/v1/apikey/list', true],
        [{ enabled: false }, ['apikeys', 'list'], '/api/v1/apikey/list', false],
        [{ scope: 'mine' }, ['apikeys', 'list', { scope: 'mine', userID: null }], '/api/v1/apikey/list?scope=mine', true],
        [{ scope: 'all' }, ['apikeys', 'list', { scope: 'all', userID: null }], '/api/v1/apikey/list?scope=all', true],
        [{ userID: 7 }, ['apikeys', 'list', { scope: null, userID: 7 }], '/api/v1/apikey/list?user_id=7', true],
        [{ scope: 'all', userID: 7, enabled: false }, ['apikeys', 'list', { scope: 'all', userID: 7 }], '/api/v1/apikey/list?scope=all&user_id=7', false],
    ];
    for (const [options, queryKey, url, enabled] of cases) {
        const query = useAPIKeyList(options);
        assert.deepEqual(query.queryKey, queryKey);
        assert.deepEqual(query.queryKey.slice(0, 2), ['apikeys', 'list']);
        assert.equal(query.enabled, enabled);
        assert.equal(query.refetchInterval, 30000);
        await query.queryFn();
        assert.equal(urls.at(-1), url);
    }
});

test('方案 1B：本人页与预取一致，风控仍保留无参全量缓存', () => {
    const page = readSrc('src/components/modules/key/index.tsx');
    const app = readSrc('src/components/app.tsx');
    assert.match(page, /useAPIKeyList\(\{ scope: 'mine' \}\)/);
    assert.match(page, /lockedUser=\{lockedUser\}/);
    // 重复指路的 leadAdminMine / otherUsersHint 两句已删：页面上只留「用户管理」按钮这一条路。
    assert.ok(page.includes("t('page.goUsers')"), '本人页保留用户管理按钮文案');
    for (const gone of ['page.leadAdminMine', 'page.otherUsersHint']) {
        assert.ok(!page.includes(`t('${gone}')`), `重复指路的 ${gone} 不再出现在本人页`);
    }
    assert.match(page, /onClick=\{\(\) => setActiveItem\('user'\)\}/);
    const mine = app.slice(app.indexOf("case 'key':"), app.indexOf("case 'prompt':"));
    assert.match(mine, /queryKey: \['apikeys', 'list', \{ scope: 'mine', userID: null \}\]/);
    assert.match(mine, /apiClient\.get\('\/api\/v1\/apikey\/list\?scope=mine'\)/);
    const riskStart = app.indexOf("case 'risk-audit':");
    assert.notEqual(riskStart, -1);
    const risk = app.slice(riskStart, app.indexOf('break;', riskStart));
    assert.match(risk, /queryKey: \['apikeys', 'list'\]/);
    assert.match(risk, /apiClient\.get\('\/api\/v1\/apikey\/list'\)/);
});

test('状态和后端鉴权一样：停用 > 过期 > 用完 > 能用', () => {
    assert.equal(f.keyStatus(key({ enabled: false, expire_at: NOW - 1, max_cost: 1 }), 5, NOW), 'off');
    assert.equal(f.keyStatus(key({ expire_at: NOW - 1, max_cost: 1 }), 5, NOW), 'expired');
    assert.equal(f.keyStatus(key({ max_cost: 1 }), 1.01, NOW), 'used_up');
    assert.equal(f.keyStatus(key({ max_cost: 1 }), 1, NOW), 'used_up', '与后端一致：花到上限（等于）就拒绝');
    assert.equal(f.keyStatus(key({ max_cost: 1 }), 0.99, NOW), 'ok');
    assert.equal(f.keyStatus(key({ expire_at: 0, max_cost: 0 }), 999, NOW), 'ok', '0 = 永久 / 不限');
});

test('遮住 Key：列表只露末 4 位，代码块露前缀；都不是完整 Key', () => {
    const k = 'sk-moxia-AbCdEfGhIjKlMnOpHm4q';
    assert.equal(f.maskKey(k), 'sk-…Hm4q');
    assert.equal(f.maskKeyLong(k), 'sk-moxia-AbCdEf••••Hm4q');
    assert.ok(!f.maskKey(k).includes('AbCd'));
    assert.equal(f.maskKey(''), '');
});

test('协议：空 = 全部，旧字段名和 openai 也认', () => {
    assert.deepEqual(f.keyFamilies(key({})), ['openai-compatible', 'anthropic', 'gemini', 'video']);
    assert.deepEqual(f.keyFamilies(key({ endpoint_families: [] })), ['openai-compatible', 'anthropic', 'gemini', 'video']);
    assert.deepEqual(f.keyFamilies(key({ endpoint_scopes: 'openai,video' })), ['openai-compatible', 'video']);
    assert.equal(f.isAllFamilies(['video', 'gemini', 'anthropic', 'openai-compatible']), true);
});

// ---- 协议配置状态：不限制 vs 白名单 vs 认不出（B2） --------------------------
// 后端把 endpoint_families 当整格：nil / 空数组 = 不限制，非空 = 白名单，认不出整把拒绝。
// 前端因此不能把「空」与「都认不出」当成同一个「全部」，也不能把白名单四个当成不限制。
const ALL4 = ['openai-compatible', 'anthropic', 'gemini', 'video'];

test('协议状态：没配 / null / 空数组 = 不限制（全部协议）', () => {
    for (const raw of [undefined, null, []]) {
        const state = f.inspectKeyFamilies(key({ endpoint_families: raw }));
        assert.equal(state.mode, 'all', `endpoint_families=${JSON.stringify(raw)} 是不限制`);
        assert.deepEqual(state.families, ALL4, '不限制 = 完整四族');
        assert.deepEqual(state.unknown, []);
        assert.equal(state.isLegacySnapshot, false);
    }
    assert.equal(f.inspectKeyFamilies(undefined).mode, 'all');
    assert.equal(f.inspectKeyFamilies(null).mode, 'all');
});

test('协议状态：白名单只算认得出的，四个全列也还是白名单', () => {
    const one = f.inspectKeyFamilies(key({ endpoint_families: ['anthropic'] }));
    assert.equal(one.mode, 'allowlist');
    assert.deepEqual(one.families, ['anthropic']);

    const four = f.inspectKeyFamilies(key({ endpoint_families: ['video', 'openai', 'gemini', 'anthropic'] }));
    assert.equal(four.mode, 'allowlist', '显式列四个 ≠ 不限制');
    assert.deepEqual(four.families, ALL4);
    assert.equal(four.isLegacySnapshot, false, '有 video 就不是老快照');

    const mixed = f.inspectKeyFamilies(key({ endpoint_families: ['gemini', 'mystery-proto'] }));
    assert.equal(mixed.mode, 'allowlist');
    assert.deepEqual(mixed.families, ['gemini']);
    assert.deepEqual(mixed.unknown, ['mystery-proto'], '认不出的写法要能提示出来');
});

test('协议状态：一条都认不出 = invalid，绝不补齐成全部', () => {
    const bad = f.inspectKeyFamilies(key({ endpoint_families: ['mystery-proto', 'nope'] }));
    assert.equal(bad.mode, 'invalid');
    assert.deepEqual(bad.families, [], 'invalid 不能返回完整四族（那样等于默默放开）');
    assert.deepEqual(bad.unknown, ['mystery-proto', 'nope']);
    assert.equal(bad.isLegacySnapshot, false);
    assert.deepEqual(f.keyFamilies(key({ endpoint_families: ['mystery-proto'] })), [], '筛选也不能当全部');
});

test('协议状态：老版本那三个是快照，不自动补 video', () => {
    const legacy = f.inspectKeyFamilies(key({ endpoint_families: ['openai-compatible', 'anthropic', 'gemini'] }));
    assert.equal(legacy.mode, 'allowlist');
    assert.equal(legacy.isLegacySnapshot, true);
    assert.deepEqual(legacy.families, ['openai-compatible', 'anthropic', 'gemini'], '照原样三个，不扩成四个');

    const twoOfThree = f.inspectKeyFamilies(key({ endpoint_families: ['anthropic', 'gemini'] }));
    assert.equal(twoOfThree.isLegacySnapshot, false, '少一个就不是老快照');
    const polluted = f.inspectKeyFamilies(key({ endpoint_families: ['openai-compatible', 'anthropic', 'gemini', 'mystery-proto'] }));
    assert.equal(polluted.isLegacySnapshot, false, '带认不出的条目就不是老快照');
});

test('协议状态：有内容但条目是空的，不算「不限制」', () => {
    // [''] / [null] / ['  '] 在库里都是「有内容」，后端归一化会报错：整把 Key 被拒。
    // 前端如果当它们没配，就会把一把被拒的 Key 显示成「不限制」，还会在保存时洗成全部。
    for (const raw of [[''], [null], ['  '], [undefined]]) {
        const state = f.inspectKeyFamilies(key({ endpoint_families: raw }));
        assert.equal(state.mode, 'invalid', `${JSON.stringify(raw)} 是「有内容但认不出」`);
        assert.deepEqual(state.families, [], '一条都认不出 = 空清单，不补齐');
        assert.equal(state.unknown.length, 1, '空条目原样留着当未知项');
        assert.deepEqual(f.keyFamilies(key({ endpoint_families: raw })), [], '筛选也不能当全部');
    }
});

test('协议状态：认得出 + 空条目 = 白名单 + 未知项（后端会整把拒绝）', () => {
    const state = f.inspectKeyFamilies(key({ endpoint_families: ['anthropic', ''] }));
    assert.equal(state.mode, 'allowlist');
    assert.deepEqual(state.families, ['anthropic']);
    assert.deepEqual(state.unknown, [''], '空条目不能被吞掉：它会让后端拒掉整把 Key');
    assert.equal(state.isLegacySnapshot, false, '带未知项就不是老快照');
});

test('协议状态：非空标量也不当「不限制」，只有真空白才算没配', () => {
    for (const raw of [0, 1, false, {}, ' , ', ',']) {
        assert.equal(f.inspectKeyFamilies(key({ endpoint_families: raw })).mode, 'invalid', `${JSON.stringify(raw)} 不是空配置`);
    }
    for (const raw of ['', '   ']) {
        assert.equal(f.inspectKeyFamilies(key({ endpoint_families: raw })).mode, 'all', `${JSON.stringify(raw)} 是真空白 = 没配`);
    }
});

test('keyFamilies：现在的字段有内容就只认它，认不出也不退回旧字段 / 全部', () => {
    assert.deepEqual(f.keyFamilies(key({ endpoint_families: [''], endpoint_scopes: 'video' })), [], '认不出的现代字段不能退回旧字段');
    assert.deepEqual(f.keyFamilies(key({ endpoint_families: ['anthropic'], endpoint_scopes: 'video' })), ['anthropic'], '有内容就只认现代字段');
    assert.deepEqual(f.keyFamilies(key({ endpoint_families: [], endpoint_scopes: 'video' })), ['video'], '空数组 = 没配，才回落旧字段');
    assert.deepEqual(f.keyFamilies(key({ endpoint_scopes: [''] })), [], '旧字段认不出也不能当全部');
    assert.deepEqual(f.keyFamilies(key({ allowed_endpoint_families: ['anthropic'] })), ['anthropic'], '旧字段名照旧兼容');
    assert.deepEqual(f.keyFamilies(key({})), ALL4, '都没有 = 全部');
});

test('协议筛选：白名单只匹配勾了的族，认不出的不跟任何族筛选命中', () => {
    const keys = [
        key({ id: 1, endpoint_families: ['anthropic'] }),
        key({ id: 2, endpoint_families: [] }),
        key({ id: 3, endpoint_families: ['mystery-proto'] }),
    ];
    const f2 = { ...f.EMPTY_KEY_FILTERS, families: ['anthropic'] };
    assert.deepEqual(f.filterKeys(keys, f2, () => 0, NOW, () => '').map((k) => k.id), [1, 2], '不限制的那把什么族都算能用');
    const all = { ...f.EMPTY_KEY_FILTERS, families: ['video'] };
    assert.deepEqual(f.filterKeys(keys, all, () => 0, NOW, () => '').map((k) => k.id), [2]);
});

// ---- 列表「能用」列：不限制 / 白名单 / 认不出 三种读法不能混成一堆 ------------
const tipMocks = () => ({
    'next-intl': { useTranslations: () => (key, values) => (values?.list ? `${key}:${values.list}` : key) },
    '@/components/common/CopyButton': { CopyIconButton: 'CopyIconButton' },
    '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
    '@/components/modules/user/lib/balance-preview': { formatUSD: (value) => String(value) },
    '@/components/modules/user/components/shared': { useRelTime: () => () => '' },
    '@/components/modules/user/components/ui-bits': { Bar: 'Bar', Pill: 'Pill', Tip: 'Tip' },
    '../lib/key-filters': load('src/components/modules/key/lib/key-filters.ts'),
});

function renderAccessCell(endpointFamilies) {
    const bits = load('src/components/modules/key/components/bits.tsx', tipMocks());
    return bits.AccessCell({ apiKey: key({ endpoint_families: endpointFamilies }) });
}

function walkAll(node, visit, out = []) {
    if (Array.isArray(node)) { node.forEach((child) => walkAll(child, visit, out)); return out; }
    if (node == null || typeof node !== 'object') return out;
    visit(node, out);
    walkAll(node.props?.children, visit, out);
    return out;
}

/** 渲染树里所有可见文字（叶子字符串）。 */
function textsOf(node) {
    return walkAll(node, (n, out) => {
        const kids = n.props?.children;
        if (Array.isArray(kids)) kids.forEach((k) => { if (typeof k === 'string') out.push(k); });
        else if (typeof kids === 'string') out.push(kids);
    });
}

/** 所有 Tip 的 content 文字（字符串直取，元素形式的取它里面的文字）。 */
function tipsOf(node) {
    return walkAll(node, (n, out) => {
        if (n.type !== 'Tip') return;
        const content = n.props?.content;
        if (typeof content === 'string') out.push(content);
        else if (content) out.push(...textsOf(content));
    });
}

test('能用列：不限制 = 一句话 + allProtocolsTip，不是四个徽章', () => {
    const cell = renderAccessCell([]);
    assert.ok(textsOf(cell).includes('allProtocols'), '不限制用「全部协议」');
    assert.ok(tipsOf(cell).includes('allProtocolsTip'), '并解释以后新加的也算');
    for (const family of ALL4) assert.ok(!textsOf(cell).includes(family), '不限制不逐族列出来');
});

test('能用列：白名单列具体徽章，四个全列也跟不限制分得开', () => {
    const one = renderAccessCell(['anthropic']);
    assert.ok(textsOf(one).includes('anthropic'));
    assert.ok(!textsOf(one).includes('allProtocols'), '白名单不能写成「全部协议」');

    const four = renderAccessCell(['openai-compatible', 'anthropic', 'gemini', 'video']);
    for (const family of ALL4) assert.ok(textsOf(four).includes(family), `显式列出的 ${family} 要显示`);
    assert.ok(!textsOf(four).includes('allProtocols'), '显式四个 ≠ 不限制');
});

test('能用列：老版本三个快照挂 legacyScopeTip，不自动补 video', () => {
    const cell = renderAccessCell(['openai-compatible', 'anthropic', 'gemini']);
    assert.ok(!textsOf(cell).includes('video'), '不自动扩成四个');
    assert.ok(tipsOf(cell).includes('legacyScopeTip'), '带老快照说明');
});

test('能用列：认不出的只给告警徽章，绝不显示成全部协议', () => {
    const bad = renderAccessCell(['mystery-proto']);
    const tips = tipsOf(bad);
    assert.ok(textsOf(bad).includes('unknownProtocols'), '挂「配置需检查」徽章');
    assert.ok(tips.includes('mystery-proto'), '提示里列出认不出的写法');
    assert.ok(!textsOf(bad).includes('allProtocols'), 'invalid 不能读成不限制');
    assert.ok(!tips.includes('allProtocolsTip'));
    for (const family of ALL4) assert.ok(!textsOf(bad).includes(family), 'invalid 不补任何族');
});

test('能用列：空条目也按「需检查」显示，不冒充不限制', () => {
    // 后端会因为 '' / null / 空格 归一化失败而整把拒绝：列表不能把它读成「全部协议」。
    for (const raw of [[''], [null], ['  ']]) {
        const cell = renderAccessCell(raw);
        assert.ok(textsOf(cell).includes('unknownProtocols'), `${JSON.stringify(raw)} 要告警`);
        assert.ok(!textsOf(cell).includes('allProtocols'), '空条目不能被读成不限制');
        for (const family of ALL4) assert.ok(!textsOf(cell).includes(family), '不补任何族');
    }
});

test('能用列：认得出 + 空条目 = 正常徽章 + 需检查徽章', () => {
    const cell = renderAccessCell(['anthropic', '']);
    assert.ok(textsOf(cell).includes('anthropic'), '认得出的照常显示');
    assert.ok(textsOf(cell).includes('unknownProtocols'), '空条目会让后端整把拒绝，必须同时告警');
    assert.ok(!textsOf(cell).includes('allProtocols'));
    assert.ok(tipsOf(cell).includes('—'), '空条目用中性占位显示');
});

// ---- 抽屉里的 KeyFamilyPicker：模式 + 四个胶囊 + 未知告警 --------------------
// 原先这四个胶囊的栅格契约锁在 key-drawer.tsx 里；抽到 key-family-picker.tsx 后，
// 同一语义在这里按「picker + drawer 分文件读」重新锁住，不降约束。
test('KeyFamilyPicker：等宽两列胶囊 + 全部/白名单模式 + 至少留一个 + 未知告警', () => {
    const picker = readSrc('src/components/modules/key/components/key-family-picker.tsx');
    const drawer = readSrc('src/components/modules/key/components/key-drawer.tsx');
    const grid = picker.match(/<div className="([^"]+)">\s*\{KEY_FAMILIES\.map\(/);
    assert.ok(grid, '四个胶囊必须有自己的容器（picker 里）');
    const tokens = grid[1].split(/\s+/);
    assert.ok(tokens.includes('grid'), '胶囊容器保持 grid');
    assert.ok(tokens.includes('gap-2'), '胶囊容器保持 8pt 沟槽 gap-2');
    assert.ok(tokens.includes('grid-cols-2') || tokens.includes('grid-cols-4'), '保持等宽两列栅格');
    assert.ok(!tokens.includes('flex') && !tokens.includes('flex-wrap'), '不能退回不均分的 flex');

    for (const key of ['familyModeAll', 'familyModeAllowlist', 'familyModeAllHint', 'familyModeAllowlistHint', 'familyUnknownWarn']) {
        assert.ok(picker.includes(`t('${key}'`), `picker 用冻结文案键 ${key}`);
    }
    assert.match(picker, /if \(next\.length === 0\) return;/, '白名单至少留一个');
    assert.match(picker, /if \(next !== mode\) onChange/, '只真换模式才回调（没动过不写库）');
    assert.match(picker, /cn\(chip, 'h-9 min-w-0 px-3 max-sm:min-h-11'/, '胶囊复用 chip 并明写手机 44px 高度');
    assert.doesNotMatch(picker, /text-amber-\d+/, '提示条用语义色，不硬写 amber');
    // 老三个快照的提示在抽屉里也要看得见（沿用列表的冻结文案，不新增键）。
    assert.match(picker, /useTranslations\('keys\.table'\)/, 'picker 复用 keys.table 的冻结文案');
    assert.match(picker, /tt\('legacyScopeTip'\)/, '老快照提示用 legacyScopeTip');

    assert.match(drawer, /<KeyFamilyPicker [^>]*mode=\{draft\.familyMode\}/, '抽屉用 picker 渲染协议段');
    assert.doesNotMatch(drawer, /function FamiliesField/, '旧的窄版勾选组件已摘除');
    assert.match(drawer, /useState\(!apiKey\)/, '新建按弹窗选择建，编辑从「没动过」起');
    assert.match(drawer, /familyMode: family\.mode === 'all' \? 'all' : 'allowlist'/, 'invalid 不自动扩成不限制');
    assert.match(drawer, /familyLegacy: family\.isLegacySnapshot/, '老快照标记进了草稿');
    assert.match(drawer, /legacySnapshot=\{draft\.familyLegacy\}/, '草稿把提示传给 picker');
    assert.match(drawer, /familyLegacy: false/, '真改过清单后老快照提示收起来');
    assert.match(drawer, /familyMode: draft\.familyMode,\s*familiesTouched,/, '保存时把模式与「动没动过」一起交上去');
    assert.match(drawer, /max-sm:min-h-11/, '抽屉里的输入类保留手机 44px 高度');
    // 方案 1B 再抽出模型字段，旧 547 行豁免不再需要。
    const lines = drawer.split('\n').length - Number(drawer.endsWith('\n'));
    assert.ok(lines <= 500, 'key-drawer 必须保持 500 行以内');
    assert.ok(picker.split('\n').length - 1 <= 160, 'key-family-picker 不超 160 行');
});

test('KeyFamilyPicker 行为：全部协议不摆胶囊，白名单才四个；认不出的配置点一个就成 1 项', () => {
    const { KeyFamilyPicker } = load('src/components/modules/key/components/key-family-picker.tsx', {
        'lucide-react': { Check: 'Check' },
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/components/modules/user/components/ui-bits': { HelpTip: 'HelpTip', Seg: 'Seg', chip: 'chip', chipOn: 'chipOn' },
        '../lib/key-filters': load('src/components/modules/key/lib/key-filters.ts'),
        './bits': { useFamilyLabel: () => (family) => family },
    });
    const capsules = (tree) => walkAll(tree, (n, out) => { if (n.type === 'button') out.push(n); });

    const allMode = KeyFamilyPicker({ mode: 'all', families: ALL4, unknown: [], onChange: () => { throw new Error('没改配置不该回调'); } });
    assert.equal(capsules(allMode).length, 0, '全部协议只给一句话 + 提示，不摆四个用不了的胶囊');
    assert.ok(textsOf(allMode).includes('familyModeAllHint'));

    const calls = [];
    const invalid = KeyFamilyPicker({ mode: 'allowlist', families: [], unknown: ['mystery-proto'], onChange: (next) => calls.push(next) });
    const four = capsules(invalid);
    assert.equal(four.length, 4, '白名单展开四个胶囊');
    for (const button of four) assert.equal(button.props.disabled, false, '空清单时四个都能点');
    assert.ok(textsOf(invalid).includes('familyUnknownWarn'), '认不出的配置给提示条');
    assert.ok(textsOf(invalid).includes('mystery-proto'), '把认不出的写法原样列出来');
    four[0].props.onClick();
    assert.deepEqual(calls, [{ mode: 'allowlist', families: ['openai-compatible'] }], '第一次点击就给 1 项，父组件据此置 touched');

    const one = KeyFamilyPicker({ mode: 'allowlist', families: ['anthropic'], unknown: [], onChange: (next) => calls.push(next) });
    const last = capsules(one).find((button) => button.props.title === 'familyPath.anthropic');
    assert.equal(last.props.disabled, true, '最后一个勾上的不能再点掉（至少留一个）');
    last.props.onClick();
    assert.equal(calls.length, 1, '点最后一个不回调');

    // 老三个快照：抽屉里也要给一句说明（复用列表的冻结文案）。
    const legacy = KeyFamilyPicker({ mode: 'allowlist', families: ['openai-compatible', 'anthropic', 'gemini'], unknown: [], legacySnapshot: true, onChange: () => {} });
    assert.ok(textsOf(legacy).includes('legacyScopeTip'), '老快照在抽屉里也有提示');
    const plain = KeyFamilyPicker({ mode: 'allowlist', families: ['anthropic'], unknown: [], onChange: () => {} });
    assert.ok(!textsOf(plain).includes('legacyScopeTip'), '普通白名单不提示');
});

test('抽屉归属用可搜下拉（按用户名），不再用原生 select', () => {
    const drawer = readSrc('src/components/modules/key/components/key-drawer.tsx');
    assert.doesNotMatch(drawer, /<select/, '原生 select 已换掉');
    assert.match(drawer, /<SearchableSelect[\s\S]*?ariaLabel=\{t\('owner'\)\}/, '下拉带无障碍名');
    assert.match(drawer, /id="key-owner"/, '下拉带 id，方便外部关联');
    assert.match(drawer, /keywords: `\$\{u\.username\} #\$\{u\.id\}`/, '能按用户名 / #id 搜');
    assert.match(drawer, /onValueChange=\{\(value\) => changeOwner\(Number\(value\)\)\}/, '值仍是 user id');
});

test('KeyDrawer 锁定归属、模型字段抽离与一次性创建回显契约', () => {
    const drawer = readSrc('src/components/modules/key/components/key-drawer.tsx');
    const models = readSrc('src/components/modules/key/components/key-models-field.tsx');
    const panel = readSrc('src/components/modules/key/components/key-created-panel.tsx');
    assert.match(drawer, /lockedUser\?:/);
    assert.match(drawer, /onCreated\?: \(created: APIKey\) => void/);
    assert.match(drawer, /userID: lockedUser \? lockedUser\.id : draft\.userID/);
    assert.match(drawer, /ownerID=\{lockedUser \? lockedUser\.id : isAdmin \? draft\.userID : undefined\}/);
    assert.match(drawer, /lockedUser \? \([\s\S]*?data-key-owner-locked[\s\S]*?\) : isAdmin && \([\s\S]*?<SearchableSelect/);
    assert.ok(drawer.includes("t('ownerLocked')"));
    assert.match(drawer, /import \{ ModelsField \} from '\.\/key-models-field'/);
    assert.doesNotMatch(drawer, /function ModelsField/);
    assert.match(models, /useAPIKeyModels\(ownerID, \{ enabled: mode === 'only' \}\)/);
    assert.match(drawer, /setCreated\(made\)/);
    assert.match(drawer, /if \(created\) return <KeyCreatedPanel created=\{created\} onDone=\{finish\}/);
    assert.match(drawer, /setCreated\(null\)/);
    assert.match(drawer, /dropCreateData\(\)/);
    for (const key of ['createdTitle', 'createdHint', 'createdBaseUrl', 'createdKey', 'createdCopyBoth', 'createdDone']) {
        assert.ok(panel.includes(`t('${key}'`), `创建回显使用冻结 keys.drawer.${key}`);
    }
    for (const source of [drawer, models, panel]) assert.doesNotMatch(source, /<select\b/);
});

test('创建回显：地址 / 完整 Key 分别复制、复制两者，只有完成关闭', async () => {
    const copied = [];
    let closed = 0;
    const { KeyCreatedPanel } = load('src/components/modules/key/components/key-created-panel.tsx', {
        'lucide-react': { Check: 'Check', Copy: 'Copy' },
        'next-intl': { useTranslations: () => (key) => key },
        '@uidotdev/usehooks': { useCopyToClipboard: () => [null, async (value) => { copied.push(value); }] },
        '@/components/ui/dialog': { DialogDescription: 'DialogDescription', DialogHeader: 'DialogHeader', DialogTitle: 'DialogTitle' },
        '@/components/common/Toast': { toast: { success: () => {} } },
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/components/modules/user/components/ui-bits': { btn: 'btn', btnPrimary: 'btnPrimary', label: 'label' },
        './key-guide-dialog': { useBaseUrl: () => 'https://gateway.example' },
    });
    const created = key({ name: 'fixture', api_key: 'fixture-key-not-a-secret' });
    const tree = KeyCreatedPanel({ created, onDone: () => { closed += 1; } });
    const buttons = walkAll(tree, (node, out) => { if (node.type === 'button') out.push(node); });
    assert.equal(buttons.length, 4);
    for (const button of buttons) assert.match(button.props.className, /max-sm:min-h-11/, '每个回显操作手机至少 44px');
    assert.ok(textsOf(tree).includes(created.api_key), '成功区显示完整 Key，不是遮罩');
    for (const button of buttons.slice(0, 3)) await button.props.onClick();
    assert.deepEqual(copied, ['https://gateway.example', created.api_key, `createdBaseUrl: https://gateway.example\ncreatedKey: ${created.api_key}`]);
    assert.equal(closed, 0, '复制不会关闭或丢失明文');
    buttons[3].props.onClick();
    assert.equal(closed, 1);
});

test('模型：空 = 全部模型（不限），有值 = 只限这些', () => {
    assert.deepEqual(f.keyModels(key({})), []);
    assert.deepEqual(f.keyModels(key({ supported_models: 'a, b,,c' })), ['a', 'b', 'c']);
});

test('筛选 + 计数：页签数字按其他筛选算，不随当前页签变', () => {
    const keys = [
        key({ id: 1, name: '笔记本', user_id: 2 }),
        key({ id: 2, name: '服务器', user_id: 2, enabled: false }),
        key({ id: 3, name: 'CI', user_id: 3, expire_at: NOW - DAY }),
        key({ id: 4, name: '试用', user_id: 3, max_cost: 1, endpoint_families: ['video'] }),
    ];
    const spent = (id) => (id === 4 ? 2 : 0);
    const owner = (id) => (id === 2 ? 'chen.wei' : 'xu.na');
    const all = { ...f.EMPTY_KEY_FILTERS };
    assert.deepEqual(f.keyStatusCounts(keys, all, spent, NOW, owner), { all: 4, ok: 1, off: 1, expired: 1, used_up: 1 });
    assert.deepEqual(f.filterKeys(keys, { ...all, status: 'used_up' }, spent, NOW, owner).map((k) => k.id), [4]);
    assert.deepEqual(f.filterKeys(keys, { ...all, search: 'chen' }, spent, NOW, owner).map((k) => k.id), [1, 2]);
    assert.deepEqual(f.filterKeys(keys, { ...all, search: 'hm4q' }, spent, NOW, owner).length, 4, '按末 4 位搜');
    assert.deepEqual(f.filterKeys(keys, { ...all, search: '#3' }, spent, NOW, owner).map((k) => k.id), [3]);
    assert.deepEqual(f.filterKeys(keys, { ...all, owners: [3] }, spent, NOW, owner).map((k) => k.id), [3, 4]);
    assert.deepEqual(f.filterKeys(keys, { ...all, families: ['video'] }, spent, NOW, owner).map((k) => k.id), [1, 2, 3, 4]);
    assert.deepEqual(f.filterKeys(keys, { ...all, families: ['gemini'] }, spent, NOW, owner).map((k) => k.id), [1, 2, 3]);
    const c = f.keyStatusCounts(keys, { ...all, status: 'off', owners: [3] }, spent, NOW, owner);
    assert.equal(c.all, 2);
    assert.equal(c.off, 0);
});

test('已用 / 上限：80% 起算快用完，超过算用完；0 = 不限', () => {
    assert.equal(f.spendState(5, 0).limited, false);
    assert.equal(f.spendState(79, 100).level, 'ok');
    assert.equal(f.spendState(80, 100).level, 'near');
    assert.equal(f.spendState(101, 100).level, 'over');
    assert.equal(f.spendState(101, 100).pct, 100);
    assert.equal(f.spendState(30, 100).left, 70);
});

test('有效期：永久 / 还剩 N 天 / 过期 N 天；快捷按钮能认回来', () => {
    assert.deepEqual(f.expiryState(0, NOW), { kind: 'forever' });
    assert.deepEqual(f.expiryState(NOW + 3 * DAY, NOW), { kind: 'left', days: 3, soon: true });
    assert.deepEqual(f.expiryState(NOW + 40 * DAY, NOW), { kind: 'left', days: 40, soon: false });
    assert.deepEqual(f.expiryState(NOW - 2 * DAY, NOW), { kind: 'past', days: 2 });
    const plus30 = f.expireAfterDays(30, NOW);
    assert.ok(plus30 > NOW + 29 * DAY && plus30 <= NOW + 31 * DAY);
    assert.equal(f.matchExpirePreset(plus30, [1, 30, 90], NOW), 30);
    assert.equal(f.matchExpirePreset(0, [1, 30, 90], NOW), 0);
    assert.equal(f.matchExpirePreset(plus30 + 60, [1, 30, 90], NOW), null);
    assert.equal(f.localInputToUnix(f.unixToLocalInput(plus30)), plus30);
    assert.equal(f.normalizeMoneyInput('$1,0.5.0'), '10.50');
});

test('接入说明：各客户端的片段', () => {
    const base = { baseUrl: 'https://octo.example', apiKey: 'sk-FULL', models: [], shell: 'unix' };
    const claude = g.buildGuide('claude', { ...base, plan: 'svip' });
    assert.match(claude[0].code, /export ANTHROPIC_BASE_URL="https:\/\/octo\.example"/);
    assert.match(claude[0].code, /export ANTHROPIC_AUTH_TOKEN="sk-FULL"/);
    assert.match(claude[0].code, /ANTHROPIC_CUSTOM_HEADERS="X-Moxia-Plan: svip"/);
    assert.equal(JSON.parse(claude[1].code).env.ANTHROPIC_AUTH_TOKEN, 'sk-FULL');
    const ps = g.buildGuide('gemini', { ...base, shell: 'powershell' });
    assert.match(ps[0].code, /^\$env:GOOGLE_GEMINI_BASE_URL="https:\/\/octo\.example"$/m);
    assert.match(ps[0].code, /^\$env:GEMINI_API_KEY="sk-FULL"$/m);
    const codex = g.buildGuide('codex', { ...base, models: ['claude-x', 'gpt-5.1-codex'] });
    assert.match(codex[0].code, /base_url = "https:\/\/octo\.example\/v1"/);
    assert.match(codex[0].code, /wire_api = "responses"/);
    assert.match(codex[0].code, /model = "gpt-5.1-codex"/, '限定模型时挑名字对得上的');
    assert.match(codex[1].code, /MOXIA_API_KEY="sk-FULL"/);
    assert.doesNotMatch(codex[0].code, /sk-FULL/, 'Key 不写进 config.toml，走环境变量');
    const video = g.buildGuide('video', base);
    assert.equal(video.length, 2);
    assert.match(video[1].code, /\/v1\/videos\/<id>/);
    assert.equal(g.pickModel([], 'claude'), 'claude-sonnet-4.5');
    assert.equal(g.pickModel(['only-this'], 'gemini'), 'only-this');
});
