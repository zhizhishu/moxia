// Run from web/: node --test tests/log-live-ios-scroll.test.cjs
// (also picked up by `npm test` -> node --test tests/*.test.cjs)
//
// Track 18 回归锁：日志页「实时」整页在 iOS Safari（390px）上的滚动与底栏留白。
// 事故链（Track 13）：LiveTab 的宿主 div 只有 min-h-0 flex-1（不是 flex）→ 面板 section 成了
// 按内容撑高的块 → 面板里的滚动视口写的是 h-full，在 auto 高度上解析不出可视高度，跟着内容
// 一起长 → 最后只剩 PageWrapper / app 的 overflow-hidden 在裁。
// Track 18 的定案：实时标签绕开 PageWrapper 的逐子 motion.div layout，改由 plain flex shell
// 给确定高度；整页唯一一个原生纵滚容器在 LiveTab 里，状态条 / chips / 桌面筛选 / 救援与在途
// 列表全都在它里面，外面不许再有第二个纵向滚动。
//
// 底栏留白有且只有一处：globals.css 的 --mobile-nav-height 已经是
// calc(3.5rem + env(safe-area-inset-bottom, 0px))，所以唯一 scrollport 只补 1rem；
// 再叠一次 env(safe-area-inset-bottom) 就是双计（本文件逐字验证两边）。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.resolve(__dirname, '..');
const LOG_DIR = 'src/components/modules/log';
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

// 本次实时标签的四个真源码 + 两个测试文件：全部 UTF-8 无 BOM、纯 LF。
const LIVE_SOURCES = [
    `${LOG_DIR}/index.tsx`,
    `${LOG_DIR}/LiveTab.tsx`,
    `${LOG_DIR}/LiveActivityPanel.tsx`,
    `${LOG_DIR}/live-state-row.tsx`,
    `${LOG_DIR}/live-finished-row.tsx`,
    `${LOG_DIR}/live-intervention-row.tsx`,
    `${LOG_DIR}/live-virtual-rows.tsx`,
];

// 只按 token 判定，class 顺序随便排。
const hasToken = (cls, token) =>
    new RegExp(`(^|\\s)${token.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(\\s|$)`).test(cls);

// at 指向 '<'：取这个开标签（到第一个 '>'；用到的元素开标签内都没有裸 '>'）。
function tagFrom(source, at) {
    assert.notEqual(at, -1, '找不到元素位置');
    const end = source.indexOf('>', at);
    assert.ok(end > at, `index ${at} 处不是完整的开标签`);
    return source.slice(at, end + 1);
}

// marker 之前最近的 <div>：即包裹这个标记的宿主元素。
function hostDivTag(source, marker) {
    const at = source.indexOf(marker);
    assert.notEqual(at, -1, `找不到 ${marker}`);
    return tagFrom(source, source.lastIndexOf('<div', at));
}

// 表达式里的 class 字面量：直接字面量 + 递归展开引用到的 const（三目共享写法也能算出来）。
function resolveExpression(source, expression, seen = new Set(), depth = 0) {
    const parts = [];
    for (const match of expression.matchAll(/'([^'\n]*)'|"([^"\n]*)"/g)) parts.push(match[1] ?? match[2]);
    if (depth >= 4) return parts;
    const consts = new Map(
        [...source.matchAll(/const\s+([A-Za-z_$][\w$]*)\s*=\s*([^;\n]+)/g)].map((match) => [match[1], match[2]])
    );
    for (const match of expression.matchAll(/[A-Za-z_$][\w$]*/g)) {
        const rhs = consts.get(match[0]);
        if (!rhs || seen.has(match[0])) continue;
        seen.add(match[0]);
        parts.push(...resolveExpression(source, rhs, seen, depth + 1));
    }
    return parts;
}

function classParts(source, tag, label) {
    const body = tag.replace(/\s*\/?>$/, '').trimEnd();
    const literal = body.match(/className="([^"]*)"/);
    if (literal) return [literal[1]];
    const braced = body.match(/className=\{([\s\S]*)\}$/);
    assert.ok(braced, `${label}: className 必须是字符串字面量或 {...} 表达式`);
    const parts = resolveExpression(source, braced[1]);
    assert.ok(parts.length, `${label}: className 表达式必须能解析出实际 class`);
    return parts;
}

const classText = (source, tag, label) => classParts(source, tag, label).join(' ');

test('log page: live branch is a plain definite-height shell (no per-child motion wrapper)', () => {
    const index = read(`${LOG_DIR}/index.tsx`);
    const liveAt = index.indexOf("if (logPanel === 'live')");
    const tasksAt = index.indexOf("if (logPanel === 'tasks')");
    const requestsAt = index.indexOf('return renderLogRequestPage');
    assert.ok(liveAt !== -1 && tasksAt > liveAt && requestsAt > tasksAt, 'live / tasks / requests 三个分支按序存在');

    const liveBlock = index.slice(liveAt, tasksAt);
    const tasksBlock = index.slice(tasksAt, requestsAt);

    // 实时分支必须绕开 PageWrapper：它给每个直属子项套的 motion.div(layout) 会和虚拟行测量抢帧。
    assert.doesNotMatch(liveBlock, /PageWrapper/, '实时分支不能再用 PageWrapper');
    assert.doesNotMatch(liveBlock, /motion\./, '实时分支不许引入 motion 包装');
    const shell = liveBlock.match(/<div className=\{([A-Za-z_$][\w$]*)\}>/);
    assert.ok(shell, 'live 标签必须用 plain flex shell 常量渲染根元素');
    const shellLiteral = index.match(new RegExp(`const ${shell[1]} = '([^']+)'`));
    assert.ok(shellLiteral, `${shell[1]} 必须是字符串常量`);
    // 确定高度链：外壳 h-full + min-h-0 + flex 列，末项（LiveTab）才拿得到 flex-1 的确定高度。
    for (const token of ['flex', 'h-full', 'min-h-0', 'min-w-0', 'flex-col', 'overflow-hidden']) {
        assert.ok(hasToken(shellLiteral[1], token), `实时外壳必须保留 ${token}`);
    }
    assert.match(liveBlock, /<LiveTab \/>/, 'live 标签仍挂 LiveTab');
    assert.ok(liveBlock.includes('{logPanelSwitcher}'), '切换器仍在 shell 里且不被拉伸');

    // 任务 / 请求日志两个标签的载体与行为一个字没动。
    const tasksShell = tasksBlock.match(/<PageWrapper className=\{([A-Za-z_$][\w$]*)\}>/);
    assert.ok(tasksShell, 'tasks 标签必须仍用页面基座常量渲染 PageWrapper');
    const tasksShellLiteral = index.match(new RegExp(`const ${tasksShell[1]} = '([^']+)'`));
    assert.ok(tasksShellLiteral, `${tasksShell[1]} 必须是字符串常量`);
    for (const token of ['flex', 'h-full', 'min-h-0', 'flex-col', '[&>*:last-child]:flex-1', '[&>*:last-child]:flex-col']) {
        assert.ok(hasToken(tasksShellLiteral[1], token), `tasks 页面基座必须保留 ${token}`);
    }
    assert.match(tasksBlock, /<MediaTaskPanel \/>/, 'tasks 标签仍挂 MediaTaskPanel');
    assert.match(index, /renderLogRequestPage\(state, logPanelSwitcher\)/, 'requests 视图仍由 log-request-page 渲染');
    // PageWrapper 仍然被任务标签用着（不是被整体删掉）。
    assert.match(index, /import \{ PageWrapper \}/);
    // 请求日志页的基座带同一套最小语义（该文件只读，仅作「三个标签一致」的对等证明）。
    const requestsShell = read(`${LOG_DIR}/log-request-page.tsx`).match(/<PageWrapper className="([^"]+)"/);
    assert.ok(requestsShell, 'requests 页必须有自己的 PageWrapper 基座');
    for (const token of ['flex', 'h-full', 'min-h-0', 'flex-col']) assert.ok(hasToken(requestsShell[1], token), `requests 页基座也必须保留 ${token}`);
});

test('live tab: the only native portrait scrollport, sized by flex-1 + min-h-0 (never h-full)', () => {
    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    const rootAt = tab.indexOf('data-live-scroll');
    assert.notEqual(rootAt, -1, 'LiveTab 必须标出唯一滚动视口 data-live-scroll');
    const scroller = classText(tab, hostDivTag(tab, 'data-live-scroll'), '滚动视口');

    for (const token of ['min-h-0', 'min-w-0', 'flex-1', 'overflow-y-auto', 'overscroll-y-contain', 'touch-pan-y', 'relative']) {
        assert.ok(hasToken(scroller, token), `唯一滚动视口必须保留 ${token}`);
    }
    assert.ok(!hasToken(scroller, 'h-full'), '滚动视口不能用 h-full（在内容撑高的父级里解析不出可视高度）');
    assert.ok(!/\bmax-h-/.test(scroller), '唯一滚动视口不许用 max-h 封顶');
    assert.ok(
        /(^|\s)\[-webkit-overflow-scrolling:touch\](\s|$)/.test(scroller),
        'iOS 惯性滚动必须留在唯一滚动视口上'
    );

    // 根只负责高度分配，自己不滚：flex 列 + flex-1 + min-h-0，且没有纵向 overflow。
    // 根 = 唯一滚动视口外层那个 div（从 scrollerStart-1 往前找，否则会命中 scroller 自己的 <div）。
    const scrollerStart = tab.lastIndexOf('<div', rootAt);
    const root = classText(tab, tagFrom(tab, tab.lastIndexOf('<div', scrollerStart - 1)), 'LiveTab 根');
    for (const token of ['flex', 'flex-col', 'flex-1', 'min-h-0', 'min-w-0', 'max-w-full']) {
        assert.ok(hasToken(root, token), `LiveTab 根必须保留 ${token}`);
    }
    assert.ok(!/overflow-y-/.test(root), '根不能再开一条纵向滚动（那就双滚了）');
    assert.ok(hasToken(root, 'overflow-hidden'), '根要裁掉溢出，避免外层再出滚动');
});

test('live tab: dock clearance lands once on the scrollport and never double-counts the safe area', () => {
    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    const scroller = classText(tab, hostDivTag(tab, 'data-live-scroll'), '滚动视口');
    assert.ok(
        /(^|\s)pb-\[calc\(var\(--mobile-nav-height\)\+1rem\)\](\s|$)/.test(scroller),
        '底部要留出底栏（--mobile-nav-height）+ 一行 16px 余量'
    );
    assert.ok(!/safe-area-inset/.test(scroller), '--mobile-nav-height 已含安全区，再写 env() 就是双计');
    assert.ok(hasToken(scroller, 'md:pb-4'), '桌面（md 起底栏消失）保持 16px 底距');

    // 整个实时标签只允许一处底栏留白（内边距不叠在壳层和子页面上）。
    for (const file of LIVE_SOURCES) {
        const source = read(file);
        const declarations = source.match(/var\(--mobile-nav-height\)/g) || [];
        if (file.endsWith('/LiveTab.tsx')) {
            assert.equal(declarations.length, 1, `LiveTab 的底栏留白只能有一处，实际 ${declarations.length}`);
        } else {
            assert.equal(declarations.length, 0, `${file} 不许再留一份底栏底距（会双计）`);
        }
    }
    assert.equal((read(`${LOG_DIR}/LiveTab.tsx`).match(/data-live-scroll/g) || []).length, 1, '实时整页只能有一个滚动主人');
});

test('live tab phone row: fixed 48px single row, inner 44px targets, green breathing dot', () => {
    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    // 手机顶栏那一行：固定 h-12（不再是 min-h-12 + 上下 py，实测会被顶成 53px）。
    // 这两个 div 的 className 是双引号 JSX 字面量（不是 cn 的单引号），按双引号字面量取 + hasToken 判 token。
    const rowClass = tab.match(/"([^"\n]*h-12 min-w-0 max-w-full items-center[^"\n]*)"/);
    assert.ok(rowClass, '手机状态条必须是 h-12 固定高度的一行');
    assert.ok(hasToken(rowClass[1], 'h-12'), '手机状态条高度固定 48px');
    assert.ok(hasToken(rowClass[1], 'md:hidden'), 'md 起换成筛选行，不再多占一行');
    assert.ok(!/\bpy-/.test(rowClass[1]), '手机上不许再叠纵向内边距（会把 48px 顶高）');
    assert.ok(!/\bmin-h-/.test(rowClass[1]), '固定高度用 h-12，不靠 min-h 叠出来');

    // 筛选入口：44px 热区 + aria-expanded + 数量角标。
    // 不用自制的 JSX 开标签切片：onClick 里的箭头 > 会把标签截断。这里只取 class 字面量（顺序无关）+ 直接查两个属性。
    const toggleClass = tab.match(/'(relative grid size-11[^']*)'/);
    assert.ok(toggleClass, '手机筛选入口必须带 44px 热区的 class');
    for (const token of ['grid', 'size-11', 'shrink-0', 'place-items-center']) {
        assert.ok(hasToken(toggleClass[1], token), `筛选入口必须保留 ${token}`);
    }
    assert.match(tab, /onClick=\{\(\) => setMobileFiltersOpen/, '筛选入口必须真的能开抽屉');
    assert.match(tab, /aria-expanded=\{mobileFiltersOpen\}/, '筛选入口必须带 aria-expanded');
    assert.match(tab, /aria-label=\{activeFilterCount > 0/, '数量要进可访问名');
    assert.match(tab, /data-live-filter-count/, '数量角标必须渲染');

    // 绿点呼吸只在允许动效时动；断连换琥珀 + WifiOff（同一屏只报一次连接状态）。
    assert.match(tab, /bg-emerald-500 motion-safe:animate-pulse/, '在线绿点要带 motion-safe 呼吸');
    assert.equal((tab.match(/data-live-connection/g) || []).length, 1, '连接状态只定义一次（两处摆放，不重复维护）');
    assert.match(tab, /text-amber-600 dark:text-amber-400/, '断连提醒是琥珀色');
    // md 起筛选 / 计数 / 连接全在同一行（筛选格 + 右端计数），不常驻多一行。
    const desktopClass = tab.match(/"([^"\n]*hidden min-w-0 max-w-full items-center gap-2 md:flex[^"\n]*)"/);
    assert.ok(desktopClass, 'md 起必须是一行筛选 + 计数');
    assert.ok(hasToken(desktopClass[1], 'md:flex') && hasToken(desktopClass[1], 'hidden'), '手机隐藏、md 起显示');
    assert.match(tab, /md:grid-cols-4 lg:grid-cols-12/, 'md 4 栅 / lg 12 栅');
});

test('live chips: 外部 FilterPill 自己收住长文案，chips 行换行不横溢', () => {
    // Both the live and history pages share the same removable active filters.
    const model = read(`${LOG_DIR}/log-page-model.tsx`);
    const start = model.indexOf('export function FilterPill');
    assert.notEqual(start, -1, 'FilterPill 必须还在 log-page-model 里');
    const pill = model.slice(start, model.indexOf('\n}', start) + 2);
    assert.match(pill, /max-w-\[14rem\] truncate/, 'FilterPill 文案必须自带 max-w + truncate（长名不会横溢）');
    assert.match(pill, /inline-flex items-center/, 'FilterPill 是紧凑内联芯片');
    const clear = pill.slice(pill.indexOf('<button'), pill.indexOf('</button>'));
    assert.ok(clear.includes('size-11 shrink-0'), '手机清除按钮自身有 44px 热区');
    assert.doesNotMatch(clear, /data-compact="true"/, '不绕过移动端触摸保护');
    assert.ok(clear.includes('aria-label=') && clear.includes('· ' + '$' + '{label}'), '读屏可区分每个筛选条件的清除按钮');

    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    const host = classText(tab, hostDivTag(tab, 'data-live-chips'), 'chips 行');
    for (const token of ['flex', 'flex-wrap', 'min-w-0', 'max-w-full']) {
        assert.ok(hasToken(host, token), `chips 行必须保留 ${token}`);
    }
});

test('globals.css: --mobile-nav-height already contains the bottom safe area (single source of truth)', () => {
    const css = read('src/app/globals.css');
    const declaration = css.match(/--mobile-nav-height:\s*([^;]+);/);
    assert.ok(declaration, 'globals.css 必须声明 --mobile-nav-height');
    assert.equal(declaration[1].trim(), 'calc(3.5rem + env(safe-area-inset-bottom, 0px))');
    // 底栏自己撑安全区、并且 md 起隐藏：所以滚动内容 = 底栏高度 + 16px 就够了。
    const navbar = read('src/components/modules/navbar/navbar.tsx');
    assert.match(navbar, /pb-\[env\(safe-area-inset-bottom,0px\)\] md:hidden/);
});

test('live panel: fullPage adds no second scrollport, embedded keeps its own max-h viewport', () => {
    const panel = read(`${LOG_DIR}/LiveActivityPanel.tsx`);
    // 整页形态把滚动交给宿主：面板里唯一的 overflow-y-auto 就是嵌入形态那一处。
    const scrollers = panel.match(/overflow-y-auto/g) || [];
    assert.equal(scrollers.length, 1, `面板里只允许嵌入形态自带滚动，实际 ${scrollers.length} 处`);
    const embedded = classText(panel, hostDivTag(panel, 'ref={scrollParentRef}'), '嵌入形态视口');
    for (const token of ['max-h-60', 'overflow-y-auto', 'overscroll-contain']) {
        assert.ok(hasToken(embedded, token), `嵌入视口必须保留 ${token}`);
    }
    assert.ok(hasToken(embedded, 'sm:max-h-48'), '嵌入视口保留 sm 高限');
    // 整页形态：行在宿主视口里自然流 / 交给同一个 viewport 的虚拟列表，都不再自己滚。
    assert.match(panel, /scrollElement=\{scrollElement\}/, '整页形态必须把宿主的同一个 viewport 交给虚拟列表');
    assert.match(panel, /<LiveVirtualRows\b/, '超过阈值的在途行挂虚拟子组件');
    assert.doesNotMatch(panel, /useVirtualizer/, '虚拟化只能在 live-virtual-rows 里（这里不许再自建一个）');
    // max-height 关键帧挪走：展开动画不再拉 height，虚拟测量不会被动画拖着抖。
    assert.doesNotMatch(panel, /max-height:\s*\d+px/, '详情展开动画不许再动 max-height');
});

test('live rows: 390px 长文本不横溢，中止按钮在 summary 之外且手机 44px', () => {
    const button = read('src/components/ui/button.tsx');
    // Button 基类自己兜住手机 44px 热区：行内按钮只要别再写更小的 min-* 覆盖掉即可。
    assert.match(button, /max-sm:min-h-11 max-sm:min-w-11/, 'Button 基类必须保留手机 44px 热区');
    // 手机端全局 44px 热区规则跟着 <40rem 走（同 globals.css 口径）。
    const css = read('src/app/globals.css');
    assert.match(css, /@media \(width < 40rem\)/);
    assert.match(css, /min-height:\s*44px/);

    for (const [file, marker] of [['live-state-row.tsx', 'renderLiveStateRow'], ['live-intervention-row.tsx', 'renderLiveInterventionRow']]) {
        const source = read(`${LOG_DIR}/${file}`);
        assert.ok(source.includes(marker), `${file} 必须有 ${marker}`);
        // 行根：可收缩宽度，不许把 390px 撑出横向滚动。
        const row = classText(source, hostDivTag(source, 'items-start gap-2'), `${file} 行根`);
        for (const token of ['min-w-0', 'max-w-full', 'items-start']) {
            assert.ok(hasToken(row, token), `${file} 行根必须保留 ${token}`);
        }
        // summary 是「1fr + auto(固定宽)」两栏：长模型名只会被 truncate，不会挤成 0 宽或撑宽。
        assert.match(source, /grid-cols-\[minmax\(0,1fr\)_auto\]/, `${file}: summary 必须是 minmax(0,1fr) + auto 两栏`);
        assert.match(source, /truncate font-mono text-xs/, `${file}: 模型名必须 truncate`);
        assert.match(source, /break-all/, `${file}: 端点/模型详情必须能断行`);
        // 中止按钮：写在 </details> 之后（不在 summary 里，点它不会顺手展开），宽度不收、手机 44px。
        const abortAt = source.indexOf('aria-busy={stopping}');
        assert.notEqual(abortAt, -1, `${file}: 中止按钮必须带 aria-busy`);
        assert.ok(source.lastIndexOf('</details>', abortAt) < abortAt, `${file}: 中止按钮必须在 </details> 之后（独立于 summary）`);
        const abortTag = tagFrom(source, source.lastIndexOf('<Button', abortAt));
        const abortClass = abortTag.match(/className="([^"]*)"/);
        assert.ok(abortClass, `${file}: 中止按钮必须有 className`);
        for (const token of ['shrink-0', 'size-11', 'sm:size-8']) {
            assert.ok(hasToken(abortClass[1], token), `${file}: 中止按钮必须保留 ${token}`);
        }
        assert.match(abortTag, /variant="ghost"/);
        assert.match(abortTag, /size="icon"/);
    }
});

// 真模块的纯逻辑：筛选维度计数与 chips 文案（值必须原样出现，不许缩写/改写）。
function loadLiveTabModule() {
    const jsx = (type, props) => ({ type, props: props ?? {} });
    return load(`${LOG_DIR}/LiveTab.tsx`, {
        react: { useState: (value) => [value, () => {}], useMemo: (factory) => factory(), useCallback: (fn) => fn, useRef: (value) => ({ current: value }), useEffect() {}, useLayoutEffect() {} },
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
        'next-intl': { useTranslations: () => (key) => key },
        '@/lib/utils': { cn: (...parts) => parts.filter(Boolean).join(' ') },
        '@/api/endpoints/log': { useRequestStateStream: () => ({ states: [], isConnected: true }) },
        '@/api/endpoints/user': { useAuthStore: (select) => select({ user: { role: 'admin' } }) },
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/badge': { Badge: 'Badge' },
        '@/components/ui/dialog': { Dialog: 'Dialog', DialogContent: 'DialogContent', DialogHeader: 'DialogHeader', DialogTitle: 'DialogTitle' },
        '@/components/ui/searchable-select': { SearchableSelect: 'SearchableSelect' },
        './LiveActivityPanel': { LiveActivityPanel: 'LiveActivityPanel' },
    });
}

test('live filters: honest count + chips that carry the real values', () => {
    const { countLiveFilters, liveFilterChips } = loadLiveTabModule();
    const t = (key, values) => (values ? `${key}:${JSON.stringify(values)}` : key);

    assert.equal(countLiveFilters({ userKey: '', channel: '', model: '', endpoint: '' }), 0, '没有生效筛选时是 0（角标和清空都不出现）');
    assert.equal(countLiveFilters({ userKey: 'u:7', channel: '', model: '', endpoint: '' }), 1);
    assert.equal(countLiveFilters({ userKey: 'u:7', channel: 'claude-max', model: 'gpt-5.1-codex', endpoint: 'chat' }), 4);

    assert.deepEqual(liveFilterChips({ userKey: '', channel: '', model: '', endpoint: '' }, t, t), [], '空筛选不出 chips');
    const chips = liveFilterChips({ userKey: 'u:7', channel: 'claude-max', model: 'gpt-5.1-codex', endpoint: 'chat' }, t, t);
    assert.deepEqual(chips.map((chip) => chip.key), ['userKey', 'channel', 'model', 'endpoint'], 'chips 顺序固定');
    const labels = Object.fromEntries(chips.map((chip) => [chip.key, chip.label]));
    // 真实值逐字出现：渠道名与模型名一个字符都不许被改写/缩写。
    assert.ok(labels.channel.includes('claude-max'), `渠道 chip 必须带真实渠道名：${labels.channel}`);
    assert.equal(labels.model, 'list.chips.model:{"model":"gpt-5.1-codex"}');
    assert.equal(labels.userKey, 'list.chips.user:{"name":"7"}');
    // 端点 chip 走真实族的显示名（log.list.filters.endpointLabels.chat），不是裸 value。
    assert.equal(labels.endpoint, 'list.chips.endpoint:{"value":"list.filters.endpointLabels.chat"}');
    // Key 维度用 k: 前缀，显示仍然是 Key 的那条已存在文案。
    assert.equal(
        liveFilterChips({ userKey: 'k:42', channel: '', model: '', endpoint: '' }, t, t)[0].label,
        'list.chips.key:{"name":"42"}'
    );
});

test('live sources: every referenced i18n key exists in all three locales (real families/groups too)', () => {
    const locales = ['zh_hans', 'zh_hant', 'en'].map((name) => JSON.parse(read(`public/locale/${name}.json`)));
    const at = (node, dotted) => dotted.split('.').reduce((current, part) => current?.[part], node);
    // 每个文件里哪个翻译器对应哪个命名空间（注释与模版字面量不参与：动态键单独用真模块清单验）。
    const scopes = {
        'LiveTab.tsx': { t: 'log.liveTab', tLog: 'log', tToolbar: 'toolbar.popover.filter' },
        'LiveActivityPanel.tsx': { t: 'log.live' },
        'live-state-row.tsx': { t: 'log.live', tLog: 'log' },
        'live-finished-row.tsx': { t: 'log.live' },
        'live-intervention-row.tsx': { t: 'log.live' },
    };
    const referenced = new Set(['log.tabs.live', 'log.tabs.requests', 'log.tabs.tasks']);
    for (const [file, scope] of Object.entries(scopes)) {
        for (const match of read(`${LOG_DIR}/${file}`).matchAll(/\b(t|tLog|tToolbar)\('([^']+)'/g)) {
            referenced.add(`${scope[match[1]]}.${match[2]}`);
        }
    }
    // 端点族 / 分组的键是拼出来的：用真模块的清单逐项查，不靠字符串。
    const model = load(`${LOG_DIR}/log-page-model.tsx`, {
        react: { useEffect() {}, useState: (value) => [value, () => {}] },
        'react/jsx-runtime': { jsx: (type, props) => ({ type, props: props ?? {} }), jsxs: (type, props) => ({ type, props: props ?? {} }), Fragment: 'Fragment' },
        'lucide-react': new Proxy({}, { get: (_target, key) => String(key) }),
    });
    for (const entry of model.endpointFilters) {
        referenced.add(`log.${entry.labelKey}`);
        if (entry.group) referenced.add(`log.list.filters.endpointGroups.${entry.group}`);
    }
    assert.ok(referenced.size >= 40, `键清单太小，像是扫错了源码（${referenced.size}）`);

    const missing = [];
    for (const [index, name] of ['zh_hans', 'zh_hant', 'en'].entries()) {
        for (const dotted of referenced) {
            const value = at(locales[index], dotted);
            if (typeof value !== 'string' || value.trim().length === 0) missing.push(`${name}: ${dotted}`);
        }
    }
    assert.deepEqual(missing, [], '实时标签引用的每个文案键都必须在三种语言里都有真实文案');
    // 占位符名字也得对得上：{count} 的键不能写成别的（否则界面上会直接露出花括号）。
    for (const [dotted, expected] of Object.entries({
        'log.liveTab.inFlight': ['count'],
        'log.live.retryRound': ['count'],
        'log.live.collapsedRescue': ['count'],
        'log.live.collapsedRetrying': ['count'],
        'log.list.chips.model': ['model'],
        'log.list.chips.endpoint': ['value'],
        'log.list.chips.user': ['name'],
        'log.list.chips.key': ['name'],
    })) {
        for (const [index, name] of ['zh_hans', 'zh_hant', 'en'].entries()) {
            const found = [...String(at(locales[index], dotted)).matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();
            assert.deepEqual(found, [...expected].sort(), `${name}: ${dotted} 的占位符不对`);
        }
    }
});

test('live tab: dropdowns come from the live set, count/sorting/high-water contracts kept', () => {
    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    // SSE 常开——实时标签本身就是实时。
    assert.match(tab, /useRequestStateStream\(true\)/);
    // PR3 起：顶部计数只算在途（running），刚结束的请求留在下方「刚结束」分区，
    // 由服务端 expires_at（30–60s 保留期）过期——不再「结束即从列表移走」。
    assert.match(tab, /state\.status === 'running'/);
    // 下拉框不是文本框，选项取当前在途集合里出现过的值；原生 <select> 一个都不许剩。
    assert.doesNotMatch(tab, /type="text"/);
    assert.doesNotMatch(tab, /<select\b/);
    assert.equal((tab.match(/<SearchableSelect\b/g) || []).length, 4, '实时筛选必须正好 4 个 SearchableSelect');
    assert.match(tab, /uniq\(liveRows\.map/);
    assert.match(tab, /userKeyOptions/);
    assert.match(tab, /isAdmin && \(/, '用户/Key 下拉仅管理员');
    assert.match(tab, /inFlight', \{ count: inFlightCount \}\)/, '在途总数只算 running（终态不进计数）');
    assert.match(tab, /return ta - tb/, '默认按已耗时倒序（开始最早的在最前）');
    assert.match(tab, /fullPage/);
    // 真实端点族/分组/搜索池不变（后端按族前缀匹配，一个字都不能改）。
    assert.match(tab, /endpointFilterFamily/);
    assert.match(tab, /endpointGroups\.\$\{entry\.group\}/);
    assert.match(tab, /keywords: \[\.\.\.new Set\(\[key, \.\.\.raws\]\)\]\.join\(' '\)/);
});

test('live panel: no collapse header in fullPage, virtual rows only inside live-virtual-rows', () => {
    const panel = read(`${LOG_DIR}/LiveActivityPanel.tsx`);
    // 整页形态没有可折叠表头（计数已在顶栏）；嵌入形态的折叠门控必须还在。
    assert.match(panel, /\{!fullPage && \(/);
    assert.match(panel, /\{!fullPage && !collapsed && \(/);
    assert.match(panel, /const collapsed = fullPage \? false : collapsedStateValue/);
    assert.match(panel, /<LiveVirtualRows\b/);
    assert.match(panel, /LIVE_VIRTUAL_THRESHOLD/);
    assert.doesNotMatch(panel, /useVirtualizer/, '虚拟化只允许在 live-virtual-rows 里');
    const rows = read(`${LOG_DIR}/live-virtual-rows.tsx`);
    assert.match(rows, /useVirtualizer/);
    assert.match(rows, /'use no memo';/, '虚拟子组件要退出编译期 memo');
    assert.match(rows, /getItemKey: \(index\) => states\[index\]\?\.id/, '稳定 key 用行 id');
    assert.match(rows, /measureElement/, '行高实测（details 展开会变高）');
    assert.match(rows, /translateY\(\$\{virtualRow\.start - scrollMargin\}px\)/, '行位置 = start - 动态 offset');
    assert.match(rows, /scrollMargin,/);
});

test('all three locales carry every new log key the components render', () => {
    const locales = ['zh_hans.json', 'zh_hant.json', 'en.json'].map((name) => JSON.parse(read(`public/locale/${name}`)));
    const tabsKeys = ['live', 'requests', 'tasks'];
    const liveTabKeys = ['filterUserKey', 'filterChannel', 'filterModel', 'filterEndpoint', 'inFlight', 'userPrefix'];
    const mediaKeys = [
        'typeFilter', 'typeAll', 'typeImage', 'typeVideo', 'statusFilter', 'statusAll', 'modelFilter', 'dateFilter',
        'total', 'refresh', 'updating', 'loading', 'empty', 'emptyFiltered', 'emptyHint', 'loadFailed', 'retry',
        'submit', 'progress', 'finish', 'submitTime', 'finishTime', 'preview', 'resultLoadFailed', 'resultLoadFailedHint',
        'download', 'duration', 'prevPage', 'nextPage', 'pageOf',
        'statusQueued', 'statusInProgress', 'statusSuccess', 'statusFailed', 'statusUnknown',
        'userFilter', 'userAll',
    ];
    for (const locale of locales) {
        for (const key of tabsKeys) assert.ok(locale.log.tabs[key], `tabs.${key}`);
        for (const key of liveTabKeys) assert.ok(locale.log.liveTab[key], `liveTab.${key}`);
        for (const key of mediaKeys) assert.ok(locale.log.mediaTasks[key], `mediaTasks.${key}`);
    }
});

test('track 18 sources: UTF-8 without BOM, LF line endings, within the 500-line budget', () => {
    // Track 21 起，这条卫生检查也盖住实时标签身份段的改动：web 侧类型/新测试与 Go 侧的
    // 鉴权上下文、实时状态、入口与单测（Go 用 ../ 相对 web/，字节口径与 archguard 的 500 行一致）。
    const track21Sources = [
        'src/api/endpoints/log/hooks/types.ts',
        'tests/log-live-caller-and-expand.test.cjs',
        '../internal/server/middleware/auth.go',
        '../internal/relay/request_state.go',
        '../internal/relay/request_state_test.go',
        '../internal/relay/relay_entry.go',
    ];
    for (const rel of [...LIVE_SOURCES, 'tests/log-live-ios-scroll.test.cjs', 'tests/log-tabs-1127.test.cjs', ...track21Sources]) {
        const bytes = fs.readFileSync(path.join(ROOT, rel));
        assert.ok(!(bytes[0] === 0xEF && bytes[1] === 0xBB && bytes[2] === 0xBF), `${rel}: 不能带 UTF-8 BOM`);
        const text = bytes.toString('utf8');
        assert.ok(Buffer.from(text, 'utf8').equals(bytes), `${rel}: 必须是合法 UTF-8（解码再编码字节不变）`);
        assert.ok(!text.includes('\r'), `${rel}: 必须只有 LF，不能出现 CR`);
        assert.ok(!text.includes('\uFFFD'), `${rel}: 不能有 U+FFFD 乱码字符`);
        const physical = text.split('\n').length - Number(text.endsWith('\n'));
        assert.ok(physical <= 500, `${rel}: 必须 ≤500 物理行（现在 ${physical}）`);
    }
});
