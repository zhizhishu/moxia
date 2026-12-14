// Run from web/: node --test tests/user-api-keys.test.cjs
// Source-only contracts: no dependencies, TS loader, build, browser or network.
//
// 覆盖「用户详情抽屉第 7 个独立 API Key 页签」这一批新增契约：
//   1) DrawerTab / TAB_ORDER 七项且顺序固定，手机 Radix Select 与桌面 Seg 同源、不裁切、不落原生 select；
//   2) 标题栏抽到 user-drawer-head.tsx，主文件回到 485 物理行以内、新页签文件 ≤260；
//   3) 独立页签只对已有用户可见，挂载 UserAPIKeys；
//   4) 页签只拉这个人的 Key（useAPIKeyList + userID / useStatsAPIKey），复用 Key 页同一个 KeyDrawer（lockedUser）；
//   5) 行上五个动作（复制 / 编辑 / 启停 / 删除确认 / 看日志），日志按 key id 跳而不是只按人；
//   6) 用量页同样按 userID 拉 Key，标题边按钮切到第 7 页签；
//   7) 冻结的 user i18n 键拼写、占位符与 locale 一致（locale 由 Team C 统一维护，这里只读不写）。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const readSrc = (rel) => fs.readFileSync(path.resolve(__dirname, '..', rel), 'utf8');
const physicalLines = (source) => source.replace(/\n$/, '').split('\n').length;

const USER_DIR = 'src/components/modules/user/components/';
const drawer = readSrc(`${USER_DIR}users-mutate-drawer.tsx`);
const drawerHead = readSrc(`${USER_DIR}user-drawer-head.tsx`);
const keysTab = readSrc(`${USER_DIR}user-api-keys.tsx`);
const usageTab = readSrc(`${USER_DIR}user-usage-tab.tsx`);
const keyDrawer = readSrc('src/components/modules/key/components/key-drawer.tsx');

// 设计规范里「新文件零容忍」的三类 token（与 design-system.test.cjs 同源口径）。
const NON_8PT = /(?<![A-Za-z0-9_-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)(?![A-Za-z0-9_-])/;
const GHOST_UTILITY = /(?<![A-Za-z0-9_-])(?:(?:[a-z0-9-]+:)*)(?:custom-shadow|border-card-border)(?![A-Za-z0-9_-])/;
const ARBITRARY_Z = /(?<![A-Za-z0-9_-])(?:(?:[a-z0-9-]+:)*)z-\[\d+\](?![A-Za-z0-9_-])/;

// ------------------------------- 第 7 个页签 -------------------------------
test('DrawerTab 多了 keys，TAB_ORDER 精确七项且顺序固定', () => {
    assert.match(drawer, /export type DrawerTab = 'profile' \| 'keys' \| 'period' \| 'usage' \| 'access' \| 'client' \| 'limits';/);
    const tuple = drawer.match(/const TAB_ORDER = (\[[^\]]*\]) as const;/);
    assert.ok(tuple, 'TAB_ORDER 必须是 as const 元组（两处页签共用同一份顺序）');
    const order = [...tuple[1].matchAll(/'([a-z]+)'/g)].map((m) => m[1]);
    assert.deepEqual(order, ['profile', 'keys', 'period', 'usage', 'limits', 'access', 'client']);
    assert.equal(order.length, 7, '第 7 个页签就是 keys');
});

test('手机 Radix Select 与桌面 Seg 都由 TAB_ORDER 渲染七项，44px 高且不裁切', () => {
    // 手机：Radix Select，选项文本来自 tabOptions（= TAB_ORDER.map），每项 min-h-11。
    assert.match(drawer, /const tabOptions = TAB_ORDER\.map\(/);
    assert.ok(drawer.includes('<SelectContent>{tabOptions.map((o) => <SelectItem key={o.value} value={o.value} className="min-h-11">{o.label}</SelectItem>)}</SelectContent>'),
        '七项都从同一份顺序渲染，每项 44px');
    assert.ok(drawer.includes("<SelectTrigger aria-label={t('drawer.tabs')} className={cn(input, 'min-h-11 w-full font-medium')}>"),
        '触发器占满整行、44px，不横向裁切');
    assert.match(drawer, /value === 'keys' \? t\('drawer\.tabKeys'\)/, 'keys 的全名与其它页签同一个 switch');
    // 桌面：Seg 的 options 也由 TAB_ORDER 生成（不另写一份顺序），等宽七格，滑块与标签同宽。
    assert.match(drawer, /<Seg value=\{tab\} onChange=\{changeTab\}[^>]*options=\{TAB_ORDER\.map\(/);
    assert.ok(drawer.includes('className="hidden max-w-full lg:inline-grid"'), '桌面七段 Seg 等宽滑动');
    assert.ok(drawer.includes('itemClassName="md:px-2"'), '桌面七段紧凑间距（8pt 内）');
    assert.doesNotMatch(drawer, /UsageRangeSeg/);
    assert.match(drawer, /<UserUsageTab [^>]*onRangeChange=\{setRange\}/);
    assert.match(usageTab, /<UsageRangeSeg value=\{range\} onChange=\{onRangeChange\}/);
    // 原生 <select> 一律禁止（手机也用 Radix）。
    assert.doesNotMatch(drawer, /<select[\s>]/);
});

test('独立页签只对已有用户可见，挂载 UserAPIKeys', () => {
    // 页签条整块挂在「有 user」之下：新建用户（user=null）看不到七段页签。
    assert.match(drawer, /\{user && \(\s*\/\/ 手机：Radix Select，七项全名/);
    assert.ok(drawer.includes("import { UserAPIKeys } from './user-api-keys';"));
    assert.match(drawer, /\{user && tab === 'keys' \? \(\s*<UserAPIKeys user=\{user\} onClose=\{onClose\}/);
});

// ---------------------------- 标题栏抽取与行数 ----------------------------
test('DialogHead 抽到 user-drawer-head.tsx，主文件 ≤485 行、新页签文件 ≤260 行', () => {
    assert.doesNotMatch(drawer, /function DialogHead/, '主文件不再自带标题栏');
    assert.ok(drawer.includes("import { UserDrawerHead } from './user-drawer-head';"));
    assert.match(drawer, /<UserDrawerHead user=\{user\} onClose=\{onClose\}/);
    assert.match(drawerHead, /export function UserDrawerHead\(\{ user, onClose \}: \{ user: User \| null; onClose: \(\) => void \}\)/);
    // 抽出的是原样行为：DialogTitle（无障碍名）+ 状态 / 身份 / 备注徽标 + 注册信息 + 关闭。
    for (const token of ['<DialogTitle', "t('createTitle')", "t('registerIP', { ip: user.register_ip })", "t('registered', { date: formatDateShort(user.created_at) })", "aria-label={t('close')}"]) {
        assert.ok(drawerHead.includes(token), token);
    }
    assert.ok(physicalLines(drawerHead) <= 60, `user-drawer-head.tsx: ${physicalLines(drawerHead)} 行`);
    assert.ok(physicalLines(drawer) <= 485, `users-mutate-drawer.tsx: ${physicalLines(drawer)} 行 > 485`);
    assert.ok(physicalLines(keysTab) <= 260, `user-api-keys.tsx: ${physicalLines(keysTab)} 行 > 260`);
});

// ------------------------- 只拉这个人的 Key + 复用组件 -------------------------
test('API Key 页签只拉这个人的 Key：useAPIKeyList(userID) + useStatsAPIKey', () => {
    assert.match(keysTab, /const t = useTranslations\('user'\);/);
    assert.match(keysTab, /useAPIKeyList\(\{ userID: user\.id \}\)/);
    assert.match(keysTab, /useStatsAPIKey\(\)/);
    assert.doesNotMatch(keysTab, /useAPIKeyList\(\s*\)/, '不许拉全站再在浏览器里筛');
    // 标题（带用户名）/ 数量 / 新建按钮 / 空态用的都是冻结文案。
    assert.match(keysTab, /t\('keys\.title', \{ name: user\.username \}\)/);
    assert.match(keysTab, /t\('keys\.count', \{ n: keys\.length \}\)/);
    assert.ok(keysTab.includes('<Plus className="size-4" />{t(\'keys.add\')}'), '新建 Key 按钮');
    assert.match(keysTab, /t\('keys\.empty'\)/);
});

test('复用 key 模块的遮罩 / 状态 / 方案 / 协议徽标与状态判定', () => {
    assert.ok(keysTab.includes("import { AccessCell, KeyStatusPill, MaskedKey, PlanCell } from '@/components/modules/key/components/bits';"),
        '四个徽标组件都从 key 模块复用');
    for (const element of ['<MaskedKey value={apiKey.api_key} />', '<KeyStatusPill status={status} />', '<PlanCell apiKey={apiKey} />', '<AccessCell apiKey={apiKey} />']) {
        assert.ok(keysTab.includes(element), element);
    }
    assert.ok(keysTab.includes("import { keyStatus } from '@/components/modules/key/lib/key-filters';"));
    assert.match(keysTab, /keyStatus\(apiKey, spent, nowSec\)/);
});

test('编辑 / 新建复用同一个 KeyDrawer，lockedUser 锁在这个人身上，成功后不关它', () => {
    assert.ok(keysTab.includes("import { KeyDrawer, type KeyDrawerTab } from '@/components/modules/key/components/key-drawer';"));
    assert.match(keysTab, /<KeyDrawer\b/, '复用 Key 页同一个抽屉');
    assert.match(keysTab, /lockedUser=\{user\}/, 'KeyDrawer 的归属锁在这个人身上');
    // 现有必填 props 一个不少（users / plans / spentOf / onDelete / onGuide / onViewLogs）。
    for (const prop of ['users={[user]}', 'plans={plans}', 'spentOf={spentOf}', 'onDelete={handlers.onDelete}', 'onGuide={(key) => openGuide(key)}', 'onViewLogs={handlers.onViewLogs}']) {
        assert.ok(keysTab.includes(prop), prop);
    }
    // 新建成功留明文回显页：不传 onCreated 去把它关掉。
    assert.doesNotMatch(keysTab, /onCreated=/, '新建成功不靠 onCreated 关掉 KeyDrawer');
    // 另一侧的契约（Key 页工人已实现）：KeyDrawer 得接受 lockedUser / onCreated，且两者都是可选的。
    assert.match(keyDrawer, /lockedUser\?:\s*\w+;/, 'KeyDrawer 接受可选的锁定用户');
    assert.match(keyDrawer, /onCreated\?:\s*\(/, 'KeyDrawer 带可选 onCreated');
    const ownerAt = keyDrawer.indexOf('export interface KeyDrawerOwner');
    assert.notEqual(ownerAt, -1, 'KeyDrawerOwner 形状要单独声明');
    const ownerShape = keyDrawer.slice(ownerAt, keyDrawer.indexOf('}', ownerAt));
    for (const field of ['id: number', 'username: string', "access_plans?: User['access_plans']"]) {
        assert.ok(ownerShape.includes(field), `lockedUser 形状缺 ${field}`);
    }
});

// ------------------------------- 行上五个动作 -------------------------------
test('每一行：复制 / 编辑 / 启停 / 删除确认 / 看日志', () => {
    // 复制：拷贝完整 Key + 冻结的成功文案。
    assert.match(keysTab, /await copy\(key\.api_key\); toast\.success\(t\('keys\.copied', \{ name: key\.name \}\)\)/);
    // 编辑：同一把 Key 进 KeyDrawer 的 settings 页。
    assert.match(keysTab, /onEdit: \(key\) => setDrawer\(\{ open: true, keyID: key\.id, tab: 'settings' \}\)/);
    // 启停：走批量接口（单把也走它），成功 / 部分失败分别报。
    assert.match(keysTab, /const batch = useBatchAPIKeys\(\)/);
    assert.match(keysTab, /batch\.mutate\(\{ ids: \[key\.id\], action: key\.enabled \? 'disable' : 'enable' \}/);
    assert.match(keysTab, /toast\.success\(t\('keys\.toggled'\)\)/);
    // 删除：确认弹窗 + 删除接口 + 冻结文案。
    assert.match(keysTab, /const remove = useDeleteAPIKey\(\)/);
    assert.match(keysTab, /<ConfirmDialog[\s\S]*?title=\{t\('keys\.deleteTitle'\)\}/);
    assert.match(keysTab, /t\('keys\.deleteDesc', \{ name: deleteTarget\.name \}\)/);
    assert.match(keysTab, /toast\.success\(t\('keys\.deleted', \{ name: deleteTarget\.name \}\)\)/);
    // 看日志：按这把 Key 的 id 预置筛选（不是只按用户），然后关抽屉跳日志页。
    assert.match(keysTab, /useLogPresetStore\.getState\(\)\.setPreset\(\{ apiKeyId: key\.id \}\)/);
    assert.doesNotMatch(keysTab, /setUserID/, '日志筛选按 Key，不是只按人');
    assert.match(keysTab, /setActiveItem\('log'\)/);
    // 行上五个动作的 aria-label 全用冻结文案。
    for (const label of ["t('keys.copy')", "t('keys.edit')", "t('keys.viewLogs')", "t('keys.delete')", "t('keys.disable')", "t('keys.enable')"]) {
        assert.ok(keysTab.includes(label), label);
    }
    assert.match(keysTab, /apiKey\.enabled \? t\('keys\.disable'\) : t\('keys\.enable'\)/);
    // 手机热区：五个动作都用 iconBtn（max-md:size-11），新建按钮用 btnPrimary（max-md:min-h-11）。
    const hitAreas = keysTab.match(/className=\{iconBtn\}|cn\(iconBtn,/g) || [];
    assert.ok(hitAreas.length >= 5, `行上五个动作都要 44px 热区，实际 ${hitAreas.length}`);
    assert.ok(keysTab.includes("import { btnPrimary, iconBtn } from './ui-bits';"));
});

// ------------------------------- 用量页联动 -------------------------------
test('用量页的「他的 API Key」也按 userID 拉，标题边轻量按钮切到 keys 页签', () => {
    assert.match(usageTab, /const tk = useTranslations\('user'\);/);
    assert.match(usageTab, /useAPIKeyList\(\{ userID: user\.id \}\)/);
    assert.doesNotMatch(usageTab, /useAPIKeyList\(\s*\)/, '用量页也不许拉全站');
    assert.match(usageTab, /onManageKeys\?: \(\) => void/);
    assert.match(usageTab, /tk\('keys\.manageKeys'\)/);
    assert.match(usageTab, /max-sm:min-h-11/, '手机 44px 热区');
    // 抽屉把「切到第 7 页签」交给 use tab：不是新开一个弹窗。
    assert.ok(drawer.includes("onManageKeys={() => changeTab('keys')}"), '用量页标题边的按钮切到 keys 页签');
});

// --------------------------- 冻结的 user i18n ---------------------------
const zhHans = JSON.parse(readSrc('public/locale/zh_hans.json'));
const zhHant = JSON.parse(readSrc('public/locale/zh_hant.json'));
const en = JSON.parse(readSrc('public/locale/en.json'));

function at(source, dotted) {
    return dotted.split('.').reduce((node, segment) => (node && typeof node === 'object' ? node[segment] : undefined), source);
}

// 冻结清单：键 → [出现它的源文件, 源码里的调用片段]（locale 由 Team C 统一写，这里只核对拼写）。
const FROZEN_KEYS = [
    ['user.drawer.tabKeys', drawer, "t('drawer.tabKeys')"],
    ['user.keys.title', keysTab, "t('keys.title', { name: user.username })"],
    ['user.keys.count', keysTab, "t('keys.count', { n: keys.length })"],
    ['user.keys.add', keysTab, "t('keys.add')"],
    ['user.keys.empty', keysTab, "t('keys.empty')"],
    ['user.keys.edit', keysTab, "t('keys.edit')"],
    ['user.keys.copy', keysTab, "t('keys.copy')"],
    ['user.keys.copied', keysTab, "t('keys.copied', { name: key.name })"],
    ['user.keys.enable', keysTab, "t('keys.enable')"],
    ['user.keys.disable', keysTab, "t('keys.disable')"],
    ['user.keys.delete', keysTab, "t('keys.delete')"],
    ['user.keys.deleteTitle', keysTab, "t('keys.deleteTitle')"],
    ['user.keys.deleteDesc', keysTab, "t('keys.deleteDesc', { name: deleteTarget.name })"],
    ['user.keys.deleted', keysTab, "t('keys.deleted', { name: deleteTarget.name })"],
    ['user.keys.toggled', keysTab, "t('keys.toggled')"],
    ['user.keys.failed', keysTab, "t('keys.failed')"],
    ['user.keys.viewLogs', keysTab, "t('keys.viewLogs')"],
    ['user.keys.manageKeys', usageTab, "tk('keys.manageKeys')"],
];

test('冻结的 user i18n：18 个键在三种 locale 里都在，占位符与调用一致', () => {
    assert.equal(FROZEN_KEYS.length, 18);
    for (const [dotted, source, snippet] of FROZEN_KEYS) {
        assert.ok(source.includes(snippet), `${dotted} 的调用片段没找到：${snippet}`);
        for (const [name, locale] of [['zh_hans', zhHans], ['zh_hant', zhHant], ['en', en]]) {
            const value = at(locale, dotted);
            assert.equal(typeof value, 'string', `${name}.json 缺 ${dotted}`);
            // locale 里的每个占位符都要由调用点真的传进来（拼错变量名会静默显示 {name}）。
            for (const [, placeholder] of value.matchAll(/\{(\w+)\}/g)) {
                assert.ok(snippet.includes(`{ ${placeholder}:`) || snippet.includes(`{${placeholder}:`),
                    `${dotted} 的 {${placeholder}} 没有对应的入参`);
            }
        }
    }
});

// ------------------------------ 设计规范 ------------------------------
test('新增/改动文件：无原生 select、无非 8pt 间距、无幽灵类、无裸 z 下标', () => {
    for (const [name, source] of [['users-mutate-drawer.tsx', drawer], ['user-drawer-head.tsx', drawerHead], ['user-api-keys.tsx', keysTab], ['user-usage-tab.tsx', usageTab]]) {
        assert.doesNotMatch(source, /<select[\s>]/, `${name} 禁用原生 select`);
        assert.doesNotMatch(source, NON_8PT, `${name} 出现非 8pt 间距`);
        assert.doesNotMatch(source, GHOST_UTILITY, `${name} 出现兼容期幽灵类`);
        assert.doesNotMatch(source, ARBITRARY_Z, `${name} 出现裸 z-[数字]`);
    }
});
