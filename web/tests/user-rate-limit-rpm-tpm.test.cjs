// Run from web/: node --test tests/user-rate-limit-rpm-tpm.test.cjs
//
// Track 22：用户抽屉「限速」页用 RPM / TPM 说话（不再有「单用户例外」这种黑话），
// 也不再置灰。这里执行**生产 TSX**
// （src/components/modules/user/components/user-rate-limit-section.tsx，经
// tests/load-typescript.cjs 加载）来钉行为，而不是只 grep 源码：
//   * 主视图渲染 RPM / TPM 两个输入、状态徽标「已生效」/「未开启（跟随默认）」，
//     顶栏是实底卡片（bg-card），全树没有 opacity-60 / bg-muted/20 这类「看起来没生效」的灰；
//   * 关着时往 RPM / TPM 填一个正数就直接生效，周期空 / 0 一起补成 1 分钟；
//   * 高级区（周期 / 窗口成功数）原先 period>1 或 success>0 时默认展开，旧值原样保留；
//   * 三语叶子键 100% 对齐、没有「单用户」黑话、也没有改版后残留的 period* 孤键；
//   * 抽屉端到端接线：加载 / 新增 / 增量 patch 都带上 request_limit_tpm；
//   * 文件预算（区块 ≤250 行、抽屉 ≤470 行、本测试 ≤400 行）、UTF-8 无 BOM、只有 LF。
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
const physicalLines = (source) => source.replace(/\n$/, '').split('\n').length;

function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' && !Array.isArray(value) ? leafKeys(value, dotted) : [dotted];
    });
}

function placeholders(value) {
    return [...String(value).matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();
}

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
function classNames(node, out = []) {
    if (Array.isArray(node)) { node.forEach((child) => classNames(child, out)); return out; }
    if (!node || typeof node !== 'object') return out;
    if (typeof node.props?.className === 'string') out.push(node.props.className);
    classNames(node.props?.children, out);
    return out;
}

// 用真实 locale 文案做插值：缺键直接红，不会退化成显示键名。
function translator(tag) {
    const dict = parsed[tag].user.drawer;
    return (key, values) => {
        const raw = dict[key];
        assert.equal(typeof raw, 'string', `${tag}: missing user.drawer.${key}`);
        if (!values) return raw;
        return raw.replace(/\{(\w+)\}/g, (match, name) => (name in values ? String(values[name]) : match));
    };
}

const BASE_DRAFT = {
    requestLimitEnabled: false,
    requestLimitWindow: '',
    requestLimitRequests: '',
    requestLimitSuccess: '',
    requestLimitTPM: '',
};

function harness({ tag = 'en', draft = {}, ok = {} } = {}) {
    const patches = [];
    // 与 user-limits-semantics 同一套：函数组件（Pill / Switch）当场调用，这样拿到的
    // 是它们真正落在 DOM 上的 className（实心主色 / 描边都靠它证明）。
    const jsx = (type, props) => (typeof type === 'function' ? type(props) : { type, props });
    const cn = (...parts) => parts.flat().filter(Boolean).join(' ');
    // 真实 ui-bits：input 的 44px 手机触控类与 Pill 的实心/描边口径都在那里，
    // 手抄一份字符串就验不到生产实现（user-limits-semantics 同一条理由）。
    const uiBits = load('src/components/modules/user/components/ui-bits.tsx', {
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': { Check: 'Check', CircleHelp: 'CircleHelp', Minus: 'Minus' },
        '@/components/ui/popover': { Popover: 'Popover', PopoverTrigger: 'PopoverTrigger', PopoverContent: 'PopoverContent' },
        '@/lib/utils': { cn },
    });
    const mod = load(SECTION, {
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useTranslations: () => translator(tag) },
        '@/components/ui/switch': { Switch: (props) => ({ type: 'Switch', props }) },
        '@/lib/utils': { cn },
        './ui-bits': uiBits,
    });
    const h = { patches, mod, uiBits, tag };
    h.render = (over = {}) => mod.UserRateLimitSection({
        draft: { ...BASE_DRAFT, ...draft }, windowOk: true, rpmOk: true, tpmOk: true, successOk: true,
        onChange: (patch) => patches.push(patch), ...ok, ...over,
    });
    const inputs = () => find(h.render(), (node) => node.type === 'input');
    // 主视图两个输入：0 = RPM（request_limit_requests），1 = TPM（request_limit_tpm）。
    h.rpmInput = () => inputs()[0];
    h.tpmInput = () => inputs()[1];
    h.windowInput = () => inputs()[2];
    h.successInput = () => inputs()[3];
    h.details = () => find(h.render(), (node) => node.type === 'details')[0];
    h.dict = () => parsed[tag].user.drawer;
    return h;
}

test('renders RPM and TPM in the primary view with a solid header bar and no greyed-out styling', () => {
    const h = harness({ draft: { requestLimitEnabled: true, requestLimitRequests: '60', requestLimitTPM: '120000' } });
    const tree = h.render();
    const body = text(tree);
    const dict = h.dict();

    assert.ok(body.includes(dict.rateLimitTitle), 'section title comes from the locale');
    assert.ok(body.includes(dict.rateLimitHint), 'the "who wins" sentence is shown');
    assert.ok(body.includes(dict.rateLimitRpm), 'RPM label is rendered');
    assert.ok(body.includes(dict.rateLimitTpm), 'TPM label is rendered');
    assert.ok(body.includes(dict.rateLimitOn), 'enabled state reads 已生效 / Active');
    assert.ok(!body.includes(dict.rateLimitOff), 'the off badge is not rendered while enabled');
    assert.ok(body.includes(dict.rateLimitTpmWindow), 'TPM says it is a fixed 60-second window');

    // 顶栏：实底卡片，不是 bg-muted/20，也不是「灰掉」。
    const bars = classNames(tree).filter((className) => className.includes('bg-card') && className.includes('rounded-2xl') && className.includes('px-4'));
    assert.ok(bars.length >= 1, 'the header bar is a solid rounded card');
    const header = bars[0];
    for (const token of ['rounded-2xl', 'border', 'bg-card', 'px-4', 'py-3']) {
        assert.ok(header.split(/\s+/).includes(token), `header bar must keep ${token} (got ${header})`);
    }
    const all = classNames(tree).join(' ');
    const dimmed = classNames(tree).filter((className) => className.split(/\s+/).some((token) => /^(?:max-md:|md:)?opacity-\d+$/.test(token)));
    assert.deepEqual(dimmed, [], 'nothing may be dimmed with opacity (it looks like the limit is not active)');
    assert.doesNotMatch(all, /bg-muted\/20/, 'the header bar must be solid, not the old muted tint');

    // 状态徽标：开着是实心主色（高对比），关着是清晰描边。
    const pill = find(tree, (node) => typeof node.props?.className === 'string' && node.props.className.includes('rounded-full'))[0];
    assert.ok(pill, 'a state badge exists');
    assert.match(pill.props.className, /bg-primary\b/, 'the on badge is solid primary, not a faint tint');
    assert.match(pill.props.className, /text-primary-foreground/, 'the on badge has high-contrast text');

    // 主输入两等列（手机单列），两个数字框都在主视图，44px 手机触控。
    const grid = classNames(tree).find((className) => /grid-cols-1/.test(className) && /sm:grid-cols-2/.test(className));
    assert.ok(grid, 'primary inputs are a 2-column grid on >=sm, single column on phones');
    const inputs = find(tree, (node) => node.type === 'input');
    assert.ok(inputs.length >= 2);
    for (const index of [0, 1]) {
        assert.match(inputs[index].props.className, /max-md:min-h-11/, '44px touch target on phones');
        assert.match(inputs[index].props.className, /border\b/, 'inputs keep a visible border');
        assert.equal(inputs[index].props.placeholder, dict.rateLimitZeroUnlimited, '0 = unlimited is the placeholder');
        assert.equal(inputs[index].props.type, 'number');
    }
    assert.equal(inputs[0].props.value, '60', 'RPM shows request_limit_requests');
    assert.equal(inputs[1].props.value, '120000', 'TPM shows request_limit_tpm');
    assert.equal(inputs[0].props['aria-label'], dict.rateLimitRpm);
    assert.equal(inputs[1].props['aria-label'], dict.rateLimitTpm);
    // 周期在默认 1 分钟时不写「每 N 分钟」，但 TPM 永远写明固定 60 秒。
    assert.ok(!body.includes(h.dict().rateLimitRpmWindow.replace('{minutes}', '')), 'no dynamic period note at the default 1 minute');
});

test('the off state is clearly outlined and says it follows the defaults', () => {
    const h = harness({ draft: {} });
    const tree = h.render();
    const body = text(tree);
    assert.ok(body.includes(h.dict().rateLimitOff), 'off state reads 未开启（跟随默认）');
    assert.ok(!body.includes(h.dict().rateLimitOn));
    const pill = find(tree, (node) => typeof node.props?.className === 'string' && node.props.className.includes('rounded-full'))[0];
    assert.match(pill.props.className, /border-border/, 'the off badge is a crisp outline');
    assert.doesNotMatch(pill.props.className, /bg-primary\b/, 'the off badge is not filled like a live limit');
    // 关着也照样渲染两个输入，不置灰、不禁用。
    const inputs = find(tree, (node) => node.type === 'input');
    assert.equal(inputs[0].props.value, '');
    assert.equal(inputs[0].props.disabled, undefined);
});

test('typing a positive RPM or TPM switches the layer on and fills the period with 1 minute', () => {
    const h = harness({ draft: {} });
    h.rpmInput().props.onChange({ target: { value: '5' } });
    assert.deepEqual(h.patches.at(-1), { requestLimitRequests: '5', requestLimitEnabled: true, requestLimitWindow: '1' });

    h.tpmInput().props.onChange({ target: { value: '90000' } });
    assert.deepEqual(h.patches.at(-1), { requestLimitTPM: '90000', requestLimitEnabled: true, requestLimitWindow: '1' });

    // '1a2' 归成 12 —— 正数，所以在「关着」的 harness 里同样连开关和周期一起打开。
    h.rpmInput().props.onChange({ target: { value: '1a2' } });
    assert.deepEqual(h.patches.at(-1), { requestLimitRequests: '12', requestLimitEnabled: true, requestLimitWindow: '1' });

    // 0 不算「要限速」：只改数字，不动开关与周期。
    const before = h.patches.length;
    h.tpmInput().props.onChange({ target: { value: '0' } });
    assert.deepEqual(h.patches.at(-1), { requestLimitTPM: '0' });
    assert.equal(h.patches.length, before + 1, '0 keeps the layer off and only updates the field');

    // 已经开着时改数：只改数（非数字同样被清掉），不再动开关与周期。
    const on = harness({ draft: { requestLimitEnabled: true, requestLimitWindow: '5' } });
    on.tpmInput().props.onChange({ target: { value: '7' } });
    assert.deepEqual(on.patches.at(-1), { requestLimitTPM: '7' });
    on.rpmInput().props.onChange({ target: { value: '1a2' } });
    assert.deepEqual(on.patches.at(-1), { requestLimitRequests: '12' });
});

test('the period note appears only when the window is longer than one minute', () => {
    const h = harness({ draft: { requestLimitEnabled: true, requestLimitWindow: '5' } });
    const body = text(h.render());
    assert.ok(body.includes(h.dict().rateLimitRpmWindow.replace('{minutes}', '5')), 'RPM is explained as "per 5 minutes"');
    const single = harness({ draft: { requestLimitEnabled: true, requestLimitWindow: '1' } });
    assert.ok(!text(single.render()).includes(single.dict().rateLimitRpmWindow.replace('{minutes}', '5')));
});

test('advanced details keep the legacy period and success cap and open themselves by default', () => {
    const legacy = harness({ draft: { requestLimitEnabled: true, requestLimitWindow: '5', requestLimitSuccess: '40' } });
    const details = legacy.details();
    assert.ok(details, 'the advanced block exists');
    assert.equal(details.props.open, true, 'period > 1 or success > 0 opens the advanced block so old values stay visible');
    const body = text(legacy.render());
    assert.ok(body.includes(legacy.dict().rateLimitAdvanced), 'advanced title is rendered');
    assert.ok(body.includes(legacy.dict().rateLimitWindow), 'period label is rendered');
    assert.ok(body.includes(legacy.dict().rateLimitSuccess), 'success cap label is rendered');
    assert.equal(legacy.windowInput().props.value, '5', 'the legacy period is preserved');
    assert.equal(legacy.successInput().props.value, '40', 'the legacy success cap is preserved');
    assert.equal(legacy.windowInput().props.placeholder, '1', 'an empty period defaults to 1 minute');
    assert.equal(legacy.successInput().props.placeholder, legacy.dict().rateLimitZeroUnlimited);
    assert.ok(body.includes(legacy.dict().rateLimitFootnote), 'the 429 / retry-after note lives in the advanced block');

    // 全新用户：收起，别用一个没人设过的周期把主视图撑满。
    const fresh = harness({ draft: {} });
    assert.equal(fresh.details().props.open, false);
    const oneMinute = harness({ draft: { requestLimitWindow: '1' } });
    assert.equal(oneMinute.details().props.open, false, 'the default 1 minute does not force the advanced block open');
});

test('the drawer wires RPM / TPM into load, create and the incremental patch', () => {
    const drawer = read(DRAWER);
    assert.match(drawer, /import \{ UserRateLimitSection \} from '\.\/user-rate-limit-section'/, 'the section is extracted, not inlined');
    assert.doesNotMatch(drawer, /PeriodLimitSection/, 'the old inline section is gone');
    assert.doesNotMatch(drawer, /opacity-60/, 'the drawer never greys the limit section out');
    assert.match(drawer, /requestLimitTPM: user\?\.request_limit_tpm \? String\(user\.request_limit_tpm\) : ''/, 'the draft loads request_limit_tpm');
    assert.match(drawer, /request_limit_tpm: limitTPMNum/, 'create sends request_limit_tpm');
    assert.match(drawer, /if \(limitTPMNum !== openTPM\) req\.request_limit_tpm = limitTPMNum;/, 'the patch only sends a changed TPM');
    assert.match(drawer, /request_limit_window_minutes: limitWindowPayload/, 'an empty period is submitted as 1 minute');
    assert.match(drawer, /t\('drawer\.rateLimitTab'\)/, 'the tab label comes from the new key');
    assert.match(drawer, /<UserRateLimitSection draft=\{draft\} windowOk=\{limitWindowOk\} rpmOk=\{limitRequestsOk\} tpmOk=\{limitTPMOk\}/);

    const types = read('src/api/endpoints/user/types.ts');
    assert.match(types, /request_limit_tpm\?: number/, 'the User type carries request_limit_tpm');
    const management = read('src/api/endpoints/user/management.ts');
    assert.match(management, /request_limit_tpm\?: number/, 'CreateUserRequest carries request_limit_tpm');
    assert.match(management, /request_limit_tpm: number/, 'PatchUserRequest carries request_limit_tpm');
});

test('all three locales keep the same leaves, the same placeholders and no "single-user" jargon', () => {
    // 比较**排序后的叶子键集合**（不比较 JSON 对象键顺序：riskAudit.decision 之类的既有键序本来就不同）。
    const expected = leafKeys(parsed.zh_hans).sort();
    for (const tag of LOCALES.slice(1)) {
        assert.deepEqual(leafKeys(parsed[tag]).sort(), expected, `${tag}: leaf key set must match zh_hans`);
    }
    // 插值只验本次 rateLimit*（尤其 {minutes}）：既有文案里有英文 ICU plural、重复引用的 tier 名，
    // 与中文写法合法不同 —— 不为迁就测试去改无关翻译。
    for (const key of Object.keys(parsed.zh_hans.user.drawer).filter((name) => name.startsWith('rateLimit'))) {
        for (const tag of LOCALES.slice(1)) {
            assert.deepEqual(placeholders(parsed[tag].user.drawer[key]), placeholders(parsed.zh_hans.user.drawer[key]), `${tag}: user.drawer.${key} placeholders differ`);
        }
    }
    const jargon = /单用户|單使用者|single-user/i;
    for (const tag of LOCALES) {
        const source = read(`public/locale/${tag}.json`);
        assert.doesNotMatch(source, jargon, `${tag}: "单用户" jargon must be gone`);
        const drawerKeys = Object.keys(parsed[tag].user.drawer);
        assert.deepEqual(drawerKeys.filter((key) => key.startsWith('period')), [], `${tag}: no orphan period* keys left behind`);
        for (const key of ['rateLimitTab', 'rateLimitTitle', 'rateLimitHint', 'rateLimitOn', 'rateLimitOff', 'rateLimitRpm', 'rateLimitTpm',
            'rateLimitRpmWindow', 'rateLimitTpmWindow', 'rateLimitZeroUnlimited', 'rateLimitAdvanced', 'rateLimitWindow',
            'rateLimitSuccess', 'rateLimitFootnote', 'rateLimitBadWindow', 'rateLimitBadRpm', 'rateLimitBadTpm', 'rateLimitBadSuccess']) {
            assert.equal(typeof parsed[tag].user.drawer[key], 'string', `${tag}: user.drawer.${key} must exist`);
            assert.ok(parsed[tag].user.drawer[key].trim(), `${tag}: user.drawer.${key} must not be blank`);
        }
        // scopeHint 在「设置 → 请求次数限制」卡片上（setting.requestLimit），不在 userLimits 里。
        assert.match(parsed[tag].setting.requestLimit.scopeHint, /限速|rate limit/i, `${tag}: scope hint mentions the per-user rate limit`);
        assert.match(parsed[tag].setting.requestLimit.scopeHint, /用户独立限速|用戶獨立限速|per-user rate limit/i, `${tag}: scope hint names the per-user layer`);
        assert.doesNotMatch(parsed[tag].setting.requestLimit.scopeHint, jargon, `${tag}: scope hint must not use the old jargon`);
    }
    // 组件与抽屉里用到的键必须真的存在于三语文案（没有孤键、也没有缺键）。
    const sources = read(SECTION) + read(DRAWER);
    const used = new Set([...sources.matchAll(/\bt\('(?:drawer\.)?(rateLimit[A-Za-z]+)'/g)].map((match) => match[1]));
    const declared = new Set(Object.keys(parsed.zh_hans.user.drawer).filter((key) => key.startsWith('rateLimit')));
    assert.deepEqual([...used].sort(), [...declared].sort(), 'every rateLimit* key is used and every used key exists');
});

test('file budgets, UTF-8 without BOM and LF only', () => {
    const budgets = [[SECTION, 250], [DRAWER, 470], ['tests/user-rate-limit-rpm-tpm.test.cjs', 400]];
    for (const [file, cap] of budgets) {
        const raw = read(file);
        assert.notEqual(raw.charCodeAt(0), 0xfeff, `${file}: UTF-8 BOM is forbidden`);
        assert.ok(!raw.includes('\r'), `${file}: LF only, no CR bytes`);
        assert.ok(raw.endsWith('\n'), `${file}: missing final LF`);
        assert.ok(!raw.endsWith('\n\n'), `${file}: more than one final newline`);
        assert.ok(physicalLines(raw) <= cap, `${file}: ${physicalLines(raw)} physical lines > ${cap}`);
    }
    assert.ok(physicalLines(read(SECTION)) > 60, 'the section really holds the UI (not a stub)');
});
