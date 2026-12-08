// Run from web/: node --test tests/log-live-ios-scroll.test.cjs
// (also picked up by `npm test` -> node --test tests/*.test.cjs)
//
// Track 13 回归锁：日志页「实时」整页在 iOS Safari（390px）上滚不动。
// 事故链：LiveTab 的宿主 div 只有 min-h-0 flex-1（不是 flex）→ 面板 section 成了按内容撑高的块
// → section 里的滚动视口写的是 h-full，在 auto 高度上解析不出可视高度，跟着内容一起长
// → 最后只剩 PageWrapper / app 的 overflow-hidden 在裁。所以要锁的是每一节「谁拿到确定高度」：
// 页面根末项是 flex 列 + min-h-0 + flex-1，LiveTab 根与宿主都是 flex 列，面板 section 吃剩余高度，
// 唯一滚动视口是 flex-1 + min-h-0 + overflow-y-auto（不能是 h-full）。
// 纯源码断言：不加载组件、不跑构建、不开浏览器。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '..');
const LOG_DIR = 'src/components/modules/log';
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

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

// 表达式里的 class 字面量：直接字面量 + 递归展开引用到的 const（如 triggerClassForViewer
// = isAdmin ? triggerClass : triggerClassUser），这样两种共享写法都能算出实际 class 文本。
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

// className 取值：字符串字面量直取；{...} 表达式展开成实际 class 字面量列表。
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

// 三个视图共用的最小高度语义（页面根 / PageWrapper 的 motion 子包装）。
const SHELL_MIN = [
    'flex', 'h-full', 'min-h-0', 'flex-col',
    '[&>*]:shrink-0', '[&>*:last-child]:flex', '[&>*:last-child]:min-h-0',
    '[&>*:last-child]:flex-1', '[&>*:last-child]:flex-col',
];

test('log page: live / tasks / requests share the same last-child flex height base', () => {
    const index = read(`${LOG_DIR}/index.tsx`);
    const liveAt = index.indexOf("if (logPanel === 'live')");
    const tasksAt = index.indexOf("if (logPanel === 'tasks')");
    const requestsAt = index.indexOf('return renderLogRequestPage');
    assert.ok(liveAt !== -1 && tasksAt > liveAt && requestsAt > tasksAt, 'live / tasks / requests 三个分支按序存在');

    const liveBlock = index.slice(liveAt, tasksAt);
    const tasksBlock = index.slice(tasksAt, requestsAt);
    const shell = liveBlock.match(/<PageWrapper className=\{([A-Za-z_$][\w$]*)\}>/);
    assert.ok(shell, 'live 标签必须用页面基座常量渲染 PageWrapper');
    assert.ok(
        tasksBlock.includes(`<PageWrapper className={${shell[1]}}>`),
        'live / tasks 必须共用同一个页面基座'
    );
    const shellLiteral = index.match(new RegExp(`const ${shell[1]} = '([^']+)'`));
    assert.ok(shellLiteral, `${shell[1]} 必须是字符串常量`);
    for (const token of SHELL_MIN) assert.ok(hasToken(shellLiteral[1], token), `页面基座必须保留 ${token}`);

    assert.match(liveBlock, /<LiveTab \/>/, 'live 标签仍挂 LiveTab');
    assert.match(tasksBlock, /<MediaTaskPanel \/>/, 'tasks 标签仍挂 MediaTaskPanel');
    assert.match(index, /renderLogRequestPage\(state, logPanelSwitcher\)/, 'requests 视图仍由 log-request-page 渲染');

    // requests 页自己的基座带同一套最小语义（该文件只读，仅作「三个标签一致」的对等证明）。
    const requestsShell = read(`${LOG_DIR}/log-request-page.tsx`).match(/<PageWrapper className="([^"]+)"/);
    assert.ok(requestsShell, 'requests 页必须有自己的 PageWrapper 基座');
    for (const token of SHELL_MIN) assert.ok(hasToken(requestsShell[1], token), `requests 页基座也必须保留 ${token}`);
});

test('live tab: root and panel host are shrinkable flex columns', () => {
    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    const returnAt = tab.indexOf('return (');
    assert.notEqual(returnAt, -1, 'LiveTab 必须有顶层 return');
    const root = classText(tab, tagFrom(tab, tab.indexOf('<div', returnAt)), 'LiveTab 根');
    for (const token of ['flex', 'flex-col', 'flex-1', 'min-h-0', 'min-w-0', 'max-w-full']) {
        assert.ok(hasToken(root, token), `LiveTab 根必须保留 ${token}`);
    }

    const host = classText(tab, hostDivTag(tab, '<LiveActivityPanel'), '面板宿主');
    for (const token of ['flex', 'flex-col', 'flex-1', 'min-h-0', 'min-w-0']) {
        assert.ok(hasToken(host, token), `面板宿主必须是可收缩的 flex 列（缺 ${token} 时面板的 flex-1 只是空声明）`);
    }
});

test('live panel: fullPage section takes the remaining height, embedded keeps natural height', () => {
    const panel = read(`${LOG_DIR}/LiveActivityPanel.tsx`);
    const sectionAt = panel.indexOf('<section');
    assert.notEqual(sectionAt, -1, '面板必须仍是 <section>');
    const parts = classParts(panel, tagFrom(panel, sectionAt), '面板 section');

    const base = parts.find((cls) => hasToken(cls, 'live-activity-panel'));
    assert.ok(base, 'section 必须有 live-activity-panel 基础类');
    for (const token of ['flex', 'flex-col', 'min-h-0']) assert.ok(hasToken(base, token), `section 基础类必须保留 ${token}`);

    const fullPage = parts.find((cls) => hasToken(cls, 'flex-1'));
    assert.ok(fullPage, 'fullPage 分支必须显式拿剩余高度（flex-1）');
    for (const token of ['min-w-0', 'max-w-full']) assert.ok(hasToken(fullPage, token), `fullPage 分支必须保留 ${token}`);

    assert.ok(parts.some((cls) => hasToken(cls, 'flex-none')), '嵌入形态（!fullPage）仍按内容高度撑开');
});

test('live panel scroll viewport: flex-1 + min-h-0 (not h-full) with iOS touch and mobile safe area', () => {
    const panel = read(`${LOG_DIR}/LiveActivityPanel.tsx`);
    const branches = classParts(panel, hostDivTag(panel, 'ref={scrollParentRef}'), '滚动视口');
    assert.equal(branches.length, 2, '滚动视口要保留 fullPage 与嵌入两个分支');
    const fullPage = branches.find((cls) => hasToken(cls, 'flex-1'));
    const embedded = branches.find((cls) => hasToken(cls, 'max-h-60'));
    assert.ok(fullPage && embedded, '两个分支必须各自可识别');

    for (const token of ['min-h-0', 'min-w-0', 'flex-1', 'overflow-y-auto', 'overscroll-y-contain', 'touch-pan-y']) {
        assert.ok(hasToken(fullPage, token), `fullPage 滚动视口必须保留 ${token}`);
    }
    assert.ok(!hasToken(fullPage, 'h-full'), '滚动视口不能用 h-full（在内容撑高的父级里解析不出可视高度）');
    assert.ok(!hasToken(fullPage, 'max-h-60'), 'fullPage 视口由 flex-1 定高，不用 max-h 封顶');
    assert.ok(
        /(^|\s)\[-webkit-overflow-scrolling:touch\](\s|$)/.test(fullPage),
        'iOS 惯性滚动必须留在滚动视口上'
    );
    assert.ok(
        /(^|\s)pb-\[calc\(var\(--mobile-nav-height\)\+env\(safe-area-inset-bottom\)\+1\.25rem\)\](\s|$)/.test(fullPage),
        '底部要留出底栏（--mobile-nav-height）+ 安全区 + 一行余量'
    );
    assert.ok(hasToken(fullPage, 'md:pb-4'), '桌面保持 16px 底距');
    for (const token of ['max-h-60', 'overflow-y-auto', 'overscroll-contain']) {
        assert.ok(hasToken(embedded, token), `嵌入视口必须保留 ${token}`);
    }
});

test('live tab 390px filters: 2/4/12 grid, four full-width selects, count outside the grid', () => {
    const tab = read(`${LOG_DIR}/LiveTab.tsx`);
    const selects = [...tab.matchAll(/<SearchableSelect\b[\s\S]*?\/>/g)].map((match) => match[0]);
    assert.equal(selects.length, 4, `实时筛选必须正好 4 个 SearchableSelect，实际 ${selects.length}`);
    for (const block of selects) {
        const cls = classText(tab, block, '筛选控件');
        assert.ok(hasToken(cls, 'w-full'), '每个筛选控件必须撑满所在栅格列（w-full）');
        assert.ok(hasToken(cls, 'min-w-0'), '每个筛选控件必须能在 390px 里收缩（min-w-0）');
        assert.ok(
            /(^|\s)(?:max-(?:sm|md):)?min-h-11(\s|$)/.test(cls),
            '手机端筛选控件保持 44px 高（min-h-11）'
        );
    }

    // 管理员 4 个下拉各占 3 栏、普通用户 3 个各占 4 栏：两种共享 class 都要铺满 12 栏。
    assert.ok(tab.includes('lg:col-span-3'), '管理员视图的控件按 lg:col-span-3 铺满 12 栏');
    assert.ok(tab.includes('lg:col-span-4'), '普通用户视图的控件按 lg:col-span-4 铺满 12 栏');

    const gridAt = tab.indexOf('md:grid-cols-4');
    assert.notEqual(gridAt, -1, '实时筛选必须保留 md:grid-cols-4');
    const grid = classText(tab, hostDivTag(tab, 'md:grid-cols-4'), '筛选栅格');
    for (const token of ['grid', 'grid-cols-2', 'md:grid-cols-4', 'lg:grid-cols-12', 'min-w-0']) {
        assert.ok(hasToken(grid, token), `筛选栅格必须保留 ${token}`);
    }

    // 在途计数是栅格的兄弟状态行，不是某一格。
    const gridCloseAt = tab.indexOf('</div>', tab.lastIndexOf('<div', gridAt));
    const countAt = tab.indexOf('inFlight');
    assert.notEqual(countAt, -1, '在途计数必须仍然渲染');
    assert.ok(countAt > gridCloseAt, '在途计数必须落在筛选栅格之外（独立状态行）');
});

const SOURCES = [
    `${LOG_DIR}/index.tsx`,
    `${LOG_DIR}/LiveActivityPanel.tsx`,
    `${LOG_DIR}/LiveTab.tsx`,
    `${LOG_DIR}/live-state-row.tsx`,
    'tests/log-live-ios-scroll.test.cjs',
];

test('track 13 sources: UTF-8 without BOM, LF line endings', () => {
    for (const rel of SOURCES) {
        const bytes = fs.readFileSync(path.join(ROOT, rel));
        assert.ok(!(bytes[0] === 0xEF && bytes[1] === 0xBB && bytes[2] === 0xBF), `${rel}: 不能带 UTF-8 BOM`);
        const text = bytes.toString('utf8');
        assert.ok(Buffer.from(text, 'utf8').equals(bytes), `${rel}: 必须是合法 UTF-8（解码再编码字节不变）`);
        assert.ok(!text.includes('\r'), `${rel}: 必须只有 LF，不能出现 CR`);
        assert.ok(!text.includes('\uFFFD'), `${rel}: 不能有 U+FFFD 乱码字符`);
    }
});
