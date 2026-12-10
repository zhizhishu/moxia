// Run from web/: node --test tests/user-rate-limit-3layer.test.cjs
//
// 三层请求限制（用户例外 > 方案 > 全站默认）在 UI 上补齐 **TPM** 与 **最大并发数**：
//   * 用户抽屉「限速」页：最大并发数是主视图第 5 个输入（RPM / TPM / 周期 / 成功数之后，
//     仍在 <details> 外面常显），填一个正数同样自动打开开关并把周期补成 1 分钟；抽屉加载 /
//     新增 / 增量 patch 都带 request_limit_max_concurrent（没改就不发），100000 上限保存前拦下；
//   * 方案设置弹窗：TPM 与最大并发数两列写进 request_limit_tpm / request_limit_max_concurrent，
//     0 / 留空 = 跟随全站默认，并发数超过 100000 保存前夹回上限，标签走 text.ts 的 basic.* 键；
//   * 设置页全站默认卡：user_request_limit 的 JSON 读写 max_tpm / max_concurrent，
//     老库缺这两项按 0 读，范围与后端同一档（TPM ≤ 100000000，并发数 ≤ 100000）；
//   * 三语新增 9 个叶子键、缺键直接红；
//   * 本轮改过的文件：UTF-8 无 BOM、纯 LF、无行尾空白、生产文件 ≤ 500 行。
//
// 冻结用例 tests/user-rate-limit-rpm-tpm.test.cjs 钉住了 inputs[0..3]（RPM / TPM / 周期 / 成功数），
// 所以并发数只能排在第 5 位：这里顺手把「它不在 <details> 里」也钉住，避免以后被塞进高级区藏起来。
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');
const parsed = Object.fromEntries(LOCALES.map((name) => [name, JSON.parse(read(`public/locale/${name}.json`))]));

const SECTION = 'src/components/modules/user/components/user-rate-limit-section.tsx';
const DRAWER = 'src/components/modules/user/components/users-mutate-drawer.tsx';
const PLAN_EDITOR = 'src/components/modules/access-plan/components/plan-basics-editor.tsx';
const PLAN_TEXT = 'src/components/modules/access-plan/text.ts';
const SETTING_CARD = 'src/components/modules/setting/RequestLimit.tsx';

const physicalLines = (source) => source.replace(/\n$/, '').split('\n').length;

function find(node, pred, out = []) {
    if (Array.isArray(node)) { node.forEach((child) => find(child, pred, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (pred(node)) out.push(node);
    find(node.props?.children, pred, out);
    return out;
}
function text(node) {
    if (node == null || typeof node === 'boolean') return '';
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(text).join('');
    return text(node.props?.children);
}

// ------------------------- 用户抽屉「限速」页（真 TSX） -------------------------
const BASE_DRAFT = {
    requestLimitEnabled: false, requestLimitWindow: '', requestLimitRequests: '', requestLimitSuccess: '',
    requestLimitTPM: '', requestLimitMaxConcurrent: '',
};

// 键名直通：行为用例不该因为文案还没合并而红（缺键由下面的三语用例负责）。
function harness({ draft = {}, ok = {} } = {}) {
    const patches = [];
    const jsx = (type, props) => (typeof type === 'function' ? type(props) : { type, props });
    const cn = (...parts) => parts.flat().filter(Boolean).join(' ');
    const uiBits = load('src/components/modules/user/components/ui-bits.tsx', {
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': { Check: 'Check', CircleHelp: 'CircleHelp', Minus: 'Minus' },
        '@/components/ui/popover': { Popover: 'Popover', PopoverTrigger: 'PopoverTrigger', PopoverContent: 'PopoverContent' },
        '@/lib/utils': { cn },
    });
    const mod = load(SECTION, {
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useTranslations: () => (key) => key },
        '@/components/ui/switch': { Switch: (props) => ({ type: 'Switch', props }) },
        '@/lib/utils': { cn },
        './ui-bits': uiBits,
    });
    const h = { patches, mod };
    h.render = () => mod.UserRateLimitSection({
        draft: { ...BASE_DRAFT, ...draft }, windowOk: true, rpmOk: true, tpmOk: true, successOk: true, maxConcurrentOk: true,
        onChange: (patch) => patches.push(patch), ...ok,
    });
    h.inputs = () => find(h.render(), (node) => node.type === 'input');
    return h;
}

test('the concurrency field is the fifth input, always visible outside the advanced block', () => {
    const h = harness({ draft: { requestLimitEnabled: true, requestLimitRequests: '60', requestLimitTPM: '120000', requestLimitMaxConcurrent: '3' } });
    const tree = h.render();
    const inputs = h.inputs();
    assert.equal(inputs.length, 5, 'RPM / TPM / period / success cap / max concurrent');
    assert.equal(inputs[0].props['aria-label'], 'rateLimitRpm', 'RPM keeps the first slot (frozen test)');
    assert.equal(inputs[1].props['aria-label'], 'rateLimitTpm', 'TPM keeps the second slot (frozen test)');
    assert.equal(inputs[2].props['aria-label'], 'rateLimitWindow');
    assert.equal(inputs[3].props['aria-label'], 'rateLimitSuccess');

    const concurrent = inputs[4];
    assert.equal(concurrent.props['aria-label'], 'rateLimitMaxConcurrent');
    assert.equal(concurrent.props.value, '3', 'the input shows request_limit_max_concurrent');
    assert.equal(concurrent.props.type, 'number');
    assert.equal(concurrent.props.inputMode, 'numeric');
    assert.equal(concurrent.props.min, 0);
    assert.equal(concurrent.props.max, 100000, 'the input says 100000 is the ceiling');
    assert.equal(concurrent.props.placeholder, 'rateLimitZeroUnlimited', '0 = unlimited is the placeholder');
    assert.match(concurrent.props.className, /max-md:min-h-11/, '44px touch target on phones');
    assert.match(concurrent.props.className, /border\b/, 'the border stays visible like the other inputs');
    assert.doesNotMatch(concurrent.props.className, /border-destructive/, 'a valid value keeps the normal border');

    // 主视图常显：只有周期与成功次数在 <details> 里，并发数不在（不能藏进高级区）。
    const details = find(tree, (node) => node.type === 'details')[0];
    assert.ok(details, 'the advanced block exists');
    assert.deepEqual(find(details, (node) => node.type === 'input').map((node) => node.props['aria-label']),
        ['rateLimitWindow', 'rateLimitSuccess'], 'only period + success cap live inside <details>');
    assert.ok(text(tree).includes('rateLimitMaxConcurrentHint'), 'a one-line hint explains the field');
});

test('typing a positive concurrency switches the layer on and fills a 1-minute period', () => {
    const h = harness({ draft: {} });
    h.inputs()[4].props.onChange({ target: { value: '3' } });
    assert.deepEqual(h.patches.at(-1), { requestLimitMaxConcurrent: '3', requestLimitEnabled: true, requestLimitWindow: '1' });

    // 0 不算「要限速」：只改数字，不动开关与周期。
    const before = h.patches.length;
    h.inputs()[4].props.onChange({ target: { value: '0' } });
    assert.deepEqual(h.patches.at(-1), { requestLimitMaxConcurrent: '0' });
    assert.equal(h.patches.length, before + 1, '0 keeps the layer off and only updates the field');

    // 已经开着时改数：只改数，非数字一律清掉。
    const on = harness({ draft: { requestLimitEnabled: true, requestLimitWindow: '5' } });
    on.inputs()[4].props.onChange({ target: { value: '1a2' } });
    assert.deepEqual(on.patches.at(-1), { requestLimitMaxConcurrent: '12' });

    // 越界标红：100001 走危险色，100000 仍是常态边框。
    const bad = harness({ draft: { requestLimitEnabled: true, requestLimitMaxConcurrent: '100001' }, ok: { maxConcurrentOk: false } });
    assert.match(bad.inputs()[4].props.className, /border-destructive/, 'out-of-range concurrency is flagged');
    const edge = harness({ draft: { requestLimitEnabled: true, requestLimitMaxConcurrent: '100000' } });
    assert.doesNotMatch(edge.inputs()[4].props.className, /border-destructive/, '100000 is still valid');
});

test('the drawer loads, creates and patches request_limit_max_concurrent, and only when it changed', () => {
    const drawer = read(DRAWER);
    assert.match(drawer, /requestLimitMaxConcurrent: user\?\.request_limit_max_concurrent \? String\(user\.request_limit_max_concurrent\) : ''/,
        'the draft loads request_limit_max_concurrent');
    assert.match(drawer, /const limitMaxConcurrentNum = draft\.requestLimitMaxConcurrent\.trim\(\) === '' \? 0 : Number\(draft\.requestLimitMaxConcurrent\);/,
        'empty means 0 (unlimited)');
    assert.match(drawer, /limitMaxConcurrentNum <= 100000/, 'the drawer enforces the 100000 ceiling');
    assert.match(drawer, /if \(!limitMaxConcurrentOk\) \{ toast\.error\(t\('drawer\.rateLimitBadConcurrent'\)\); return; \}/,
        'an out-of-range value blocks the save with its own message');
    assert.match(drawer, /request_limit_max_concurrent: limitMaxConcurrentNum/, 'create sends request_limit_max_concurrent');
    assert.match(drawer, /const openMaxConcurrent = openedWith\.requestLimitMaxConcurrent\.trim\(\) === '' \? 0 : Number\(openedWith\.requestLimitMaxConcurrent\);/,
        'the patch compares against the value seen when the drawer opened');
    assert.match(drawer, /if \(limitMaxConcurrentNum !== openMaxConcurrent\) req\.request_limit_max_concurrent = limitMaxConcurrentNum;/,
        'the incremental patch only sends a changed value');
    assert.match(drawer, /maxConcurrentOk=\{limitMaxConcurrentOk\}/, 'the drawer tells the section when to flag the field');

    const types = read('src/api/endpoints/user/types.ts');
    assert.match(types, /request_limit_max_concurrent\?: number/, 'the User type carries request_limit_max_concurrent');
    const management = read('src/api/endpoints/user/management.ts');
    assert.match(management, /request_limit_max_concurrent\?: number/, 'CreateUserRequest carries it');
    assert.match(management, /request_limit_max_concurrent: number/, 'PatchUserRequest carries it');
});

// ---------------------------- 方案层（方案设置弹窗） ----------------------------
test('the plan editor writes TPM and max concurrent, with 0 = follow the site default', () => {
    const plan = read(PLAN_EDITOR);
    const planTextModule = load(PLAN_TEXT);
    // 标签走 text.ts 的 basic.* 键，不许出现「渲染成键名」的裸路径。
    assert.equal(planTextModule.accessPlanText('basic.requestLimitTpm'), 'TPM（每分钟 Token 数）');
    assert.equal(planTextModule.accessPlanText('basic.requestLimitMaxConcurrent'), '最大并发数');
    assert.equal(planTextModule.accessPlanText('basic.requestLimitHint'), '0 = 跟随全站默认');
    assert.match(planTextModule.accessPlanText('basic.requestLimitPlanHint'), /60 秒/, 'the fixed 60-second window is stated');

    assert.ok(plan.includes("t('basic.requestLimitTpm')"), 'the TPM column is labelled from text.ts');
    assert.ok(plan.includes("t('basic.requestLimitMaxConcurrent')"), 'the concurrency column is labelled from text.ts');
    assert.ok(plan.includes("t('basic.requestLimitHint')"), '0 = follow the site default is on screen');

    // 草稿 / 开窗快照 / 打开时回填 / 脏判定：四列同一套跟踪方式。
    assert.match(plan, /const \[requestLimitTpm, setRequestLimitTpm\] = useState\(String\(plan\.request_limit_tpm \?\? 0\)\)/);
    assert.match(plan, /const \[requestLimitMaxConcurrent, setRequestLimitMaxConcurrent\] = useState\(String\(plan\.request_limit_max_concurrent \?\? 0\)\)/);
    assert.match(plan, /requestLimitTpm: String\(p\.request_limit_tpm \?\? 0\)/);
    assert.match(plan, /requestLimitMaxConcurrent: String\(p\.request_limit_max_concurrent \?\? 0\)/);
    assert.match(plan, /const currentDraft = \{ displayName, slug, enabled, isDefault, requestLimitRequests, requestLimitSuccess, requestLimitTpm, requestLimitMaxConcurrent \}/,
        'both new columns take part in dirty tracking');
    assert.match(plan, /setRequestLimitTpm\(base\.requestLimitTpm\);/);
    assert.match(plan, /setRequestLimitMaxConcurrent\(base\.requestLimitMaxConcurrent\);/);

    // 保存 payload：空串 / 0 = 跟随全站默认，并发数夹回 100000。
    assert.match(plan, /request_limit_tpm: limitNumber\(requestLimitTpm\)/);
    assert.match(plan, /request_limit_max_concurrent: Math\.min\(limitNumber\(requestLimitMaxConcurrent\), MAX_CONCURRENT_LIMIT\)/);
    assert.match(plan, /const MAX_CONCURRENT_LIMIT = 100000;/);
    assert.match(plan, /max=\{MAX_CONCURRENT_LIMIT\}/, 'the input advertises the ceiling');
    // 只认数字：四个限制输入都是 digits-only onChange。
    assert.equal((plan.match(/event\.target\.value\.replace\(\/\[\^\\d\]\/g, ''\)/g) || []).length, 4,
        'requests / success / TPM / concurrency all strip non-digits');

    const accessPlan = read('src/api/endpoints/access-plan.ts');
    assert.match(accessPlan, /request_limit_tpm\?: number/, 'AccessPlan carries request_limit_tpm');
    assert.match(accessPlan, /request_limit_max_concurrent\?: number/, 'AccessPlan carries request_limit_max_concurrent');
});

// ------------------------- 全站默认层（设置页的卡） -------------------------
function loadSettingCard() {
    return load(SETTING_CARD, {
        react: { useState: (initial) => [typeof initial === 'function' ? initial() : initial, () => {}], useEffect: () => {}, useRef: () => ({ current: '' }) },
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': { Gauge: 'Gauge' },
        '@/components/ui/input': { Input: 'Input' },
        '@/components/ui/switch': { Switch: 'Switch' },
        '@/components/ui/button': { Button: 'Button' },
        '@/api/endpoints/setting': { useSettingList: () => ({ data: [] }), useSetSetting: () => ({ mutate: () => {}, isPending: false }), SettingKey: { UserRequestLimit: 'user_request_limit' } },
        '@/components/common/Toast': { toast: { error: () => {}, success: () => {} } },
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
    });
}

test('the site-default card reads and writes max_tpm / max_concurrent with 0 for missing values', () => {
    const card = loadSettingCard();
    const fresh = card.parseRequestLimitConfig(undefined);
    assert.equal(fresh.max_tpm, 0, 'no stored value means 0 (unlimited)');
    assert.equal(fresh.max_concurrent, 0, 'no stored value means 0 (unlimited)');

    // 老库里的 JSON 只有前四项：后两项按 0 读，不炸、不当成 undefined。
    const legacy = card.parseRequestLimitConfig('{"enabled":true,"window_minutes":5,"max_requests":10,"max_success":2}');
    assert.equal(legacy.max_tpm, 0);
    assert.equal(legacy.max_concurrent, 0);

    const stored = card.parseRequestLimitConfig('{"enabled":true,"window_minutes":1,"max_requests":0,"max_success":0,"max_tpm":90000,"max_concurrent":8}');
    assert.equal(stored.max_tpm, 90000);
    assert.equal(stored.max_concurrent, 8);
    // 存回去时六项一起写（后端按这个 JSON 覆盖）。
    assert.deepEqual(JSON.parse(card.serializeRequestLimitConfig(stored)), {
        enabled: true, window_minutes: 1, max_requests: 0, max_success: 0, max_tpm: 90000, max_concurrent: 8,
    });

    const draft = { windowMinutes: '1', maxRequests: '10', maxSuccess: '2', maxTpm: '100000000', maxConcurrent: '100000' };
    assert.equal(card.REQUEST_LIMIT_MAX_CONCURRENT, 100000);
    assert.equal(card.requestLimitDraftError(draft), null, 'the ceilings themselves are valid');
    assert.equal(card.requestLimitDraftError({ ...draft, maxConcurrent: '0' }), null, '0 = unlimited is valid');
    assert.equal(card.requestLimitDraftError({ ...draft, maxTpm: '100000001' }), 'badTpm');
    assert.equal(card.requestLimitDraftError({ ...draft, maxConcurrent: '100001' }), 'badConcurrent');
    assert.equal(card.requestLimitDraftError({ ...draft, maxConcurrent: '' }), 'badConcurrent', 'blank is not a number');
    assert.equal(card.requestLimitDraftError({ ...draft, windowMinutes: '0' }), 'badWindow', 'the period keeps its own range');

    const source = read(SETTING_CARD);
    assert.equal((source.match(/\{field\('/g) || []).length, 5, 'five fields: period / requests / success / TPM / concurrency');
    // 页面上是驼峰草稿键，落库的 JSON 用后端读的 snake_case。
    for (const [key, column] of [['maxTpm', 'max_tpm'], ['maxConcurrent', 'max_concurrent']]) {
        assert.ok(source.includes(`{field('${key}', t('${key}'), t('${key}Hint'))}`), `${key} renders through the shared field helper`);
        assert.ok(source.includes(`${column}: Number(draft.${key})`), `${column} is saved into the JSON payload`);
    }
});

// --------------------------------- 三语文案 ---------------------------------
test('all three locales carry the nine new keys with the same meaning', () => {
    const at = (object, dotted) => dotted.split('.').reduce((node, key) => (node && typeof node === 'object' ? node[key] : undefined), object);
    const keys = [
        'user.drawer.rateLimitMaxConcurrent', 'user.drawer.rateLimitMaxConcurrentHint', 'user.drawer.rateLimitBadConcurrent',
        'setting.requestLimit.maxTpm', 'setting.requestLimit.maxTpmHint',
        'setting.requestLimit.maxConcurrent', 'setting.requestLimit.maxConcurrentHint',
        'setting.requestLimit.badTpm', 'setting.requestLimit.badConcurrent',
    ];
    const concurrentWord = { zh_hans: /并发/, zh_hant: /並發/, en: /concurrent/i };
    for (const tag of LOCALES) {
        for (const key of keys) {
            const value = at(parsed[tag], key);
            assert.equal(typeof value, 'string', `${tag}: ${key} must exist`);
            assert.ok(value.trim(), `${tag}: ${key} must not be blank`);
        }
        assert.match(at(parsed[tag], 'user.drawer.rateLimitMaxConcurrent'), concurrentWord[tag], `${tag}: the label names concurrency`);
        assert.match(at(parsed[tag], 'setting.requestLimit.maxConcurrent'), concurrentWord[tag], `${tag}: the site-default label names concurrency`);
        assert.match(at(parsed[tag], 'setting.requestLimit.maxTpm'), /TPM/, `${tag}: the TPM label names TPM`);
        assert.match(at(parsed[tag], 'setting.requestLimit.badTpm'), /100000000/, `${tag}: the TPM error states the ceiling`);
        assert.match(at(parsed[tag], 'setting.requestLimit.badConcurrent'), /100000/, `${tag}: the concurrency error states the ceiling`);
        assert.match(at(parsed[tag], 'user.drawer.rateLimitBadConcurrent'), /100000/, `${tag}: the drawer error states the ceiling`);
    }
    // 三语真的各不相同（不是把中文抄进 en）。
    assert.notEqual(at(parsed.en, 'user.drawer.rateLimitMaxConcurrent'), at(parsed.zh_hans, 'user.drawer.rateLimitMaxConcurrent'));
    assert.notEqual(at(parsed.zh_hant, 'user.drawer.rateLimitMaxConcurrent'), at(parsed.zh_hans, 'user.drawer.rateLimitMaxConcurrent'));
});

// ------------------------------- 文件卫生 -------------------------------
test('every file touched by this change is UTF-8 without BOM, LF only and within the 500-line cap', () => {
    const files = [
        'src/api/endpoints/user/types.ts', 'src/api/endpoints/user/management.ts',
        'src/api/endpoints/access-plan.ts', 'src/api/endpoints/setting.ts',
        SECTION, DRAWER, PLAN_TEXT, PLAN_EDITOR, SETTING_CARD,
        'tests/user-rate-limit-3layer.test.cjs',
    ];
    for (const file of files) {
        const raw = read(file);
        assert.notEqual(raw.charCodeAt(0), 0xfeff, `${file}: UTF-8 BOM is forbidden`);
        assert.ok(!raw.includes('\r'), `${file}: LF only, no CR bytes`);
        assert.ok(raw.endsWith('\n'), `${file}: missing final LF`);
        assert.ok(!raw.endsWith('\n\n'), `${file}: more than one final newline`);
        assert.doesNotMatch(raw, /[ \t]+$/m, `${file}: trailing whitespace`);
        assert.ok(physicalLines(raw) <= 500, `${file}: ${physicalLines(raw)} physical lines > 500`);
    }
    // 页面真的还有东西（防止把实现退化成空壳）。
    assert.ok(physicalLines(read(SECTION)) > 60);
    assert.match(read(SECTION), /requestLimitMaxConcurrent/, 'the section really wires the field');
});
