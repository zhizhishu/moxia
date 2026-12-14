// Run from web/: node --test tests/live-routing.test.cjs
//
// Track C contract for the admin-only Live Routing page:
//   - the route registers right after usage, stays out of every non-admin list,
//     and joins the overview group exactly once;
//   - the navbar long/short labels are exact in all three locales;
//   - the liveRouting dictionary carries exactly the 125 agreed keys with the
//     agreed ICU placeholders (checked against this independent contract, not
//     against another locale, so three languages cannot drop a placeholder together);
//   - once Track B lands the component directory, every key it really references
//     through useTranslations('liveRouting') exists in zh_hans. Until then the
//     scan reports the missing dependency instead of silently passing.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const config = load('src/route/config.tsx', {
    react: { lazy: () => ({}) },
    'lucide-react': new Proxy({}, { get: (_target, name) => ({ displayName: String(name) }) }),
    './lazy-with-preload': { lazyWithPreload: (factory) => ({ preload: factory }) },
});

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const read = (file) => fs.readFileSync(path.join(__dirname, '..', file), 'utf8');
const dictionary = (locale) => JSON.parse(read(`public/locale/${locale}.json`));
const placeholders = (value) => [...new Set([...String(value).matchAll(/\{([A-Za-z][\w]*)\s*[,}]/g)].map((match) => match[1]))].sort();

// 独立契约：125 个键里 92 个不带占位符，其余 33 个的占位符逐个写死在下面。
const PLAIN_KEYS = `
    title liveSubtitle scopeAll scopeUser selectUserPlaceholder searchUserPlaceholder noUsersFound viewingAllHint
    maskToggle maskActive replayBtn expandBtn collapseBtn connected reconnecting
    strategyFillFirst strategySpread strategySpreadTiered strategyPlan strategyDefault
    strategyDescFillFirst strategyDescSpread strategyDescSpreadTiered strategyDescPlan
    waitingTitle waitingDesc waitingUserDesc noRequestYet yourClient
    answering answeringSilent answered failedStatus canceledStatus skippedStatus
    circuitOpenStatus restingStatus riskStopStatus blockedStatus
    tripped stickyTag raceTag
    statRequests statRerouted statErrors jumpLatestError
    figDuration figTtft figTokens figSpeed figCache figCost
    storyTitle storySelectedTitle storyBackToLive
    timingTitle timingGateway timingUpstream timingTotal
    ctxTitle ctxLiveBadge ctxInputTokens ctxOutputTokens ctxCacheRead ctxCacheWrite ctxCacheRate ctxEmpty
    replayTag replayStop replayStarting
    recentRequests groupByRequest groupByUser groupByKey metricsBtn
    metricDuration metricTtft metricTokens metricCache metricSpeed metricCost
    noRequestsYet replayOne hydratedTag unknownUser unknownKey
    channelHealthTitle channelHealthy channelCooldown channelTripped channelIdle noChannelsYet
`.trim().split(/\s+/);
const PLACEHOLDERS = {
    viewingUserHint: ['user'],
    enabledCandidates: ['count'],
    activeCallers: ['count'],
    waitingUserTitle: ['user'],
    restingUntil: ['dur'],
    availableKeys: ['count'],
    priorityTag: ['n'],
    candidatesCount: ['count'],
    savedCost: ['cost'],
    ago: ['dur'],
    capRouting: ['caller', 'model'],
    capPicked: ['channel', 'model'],
    capSticky: ['channel'],
    capFailover: ['channel', 'error'],
    capFailed: ['channel', 'error'],
    capCanceled: ['caller'],
    capAnswered: ['channel', 'model'],
    storyStepRequest: ['caller', 'model', 'endpoint'],
    storyStepPlan: ['plan', 'strategy'],
    storyStepStickyHit: ['channel'],
    storyStepCandidates: ['count', 'first'],
    storyStepTryOk: ['channel', 'model', 'ms'],
    storyStepTryErr: ['channel', 'status', 'error'],
    storyStepTryRunning: ['channel', 'model'],
    storyStepTrySkipped: ['channel', 'reason'],
    storyStepCanceled: ['caller'],
    replayProgress: ['current', 'total'],
    replaySpeed: ['speed'],
    replaySkipping: ['factor'],
    recentRequestsHint: ['count'],
    retryBadge: ['count'],
    channelHealthHint: ['count'],
    channelTally: ['ok', 'err'],
};
const CONTRACT = [...PLAIN_KEYS, ...Object.keys(PLACEHOLDERS)].sort();

test('live routing sits right after usage and is admin-only, including the overview group', () => {
    const ids = config.ROUTES.map((route) => route.id);
    assert.deepEqual(ids.slice(0, 4), ['home', 'dashboard', 'usage', 'live-routing']);
    assert.equal(ids.indexOf('live-routing'), ids.indexOf('usage') + 1);
    assert.deepEqual([...config.ADMIN_ROUTE_IDS].slice(0, 4), ['home', 'dashboard', 'usage', 'live-routing']);

    const overview = config.ADMIN_NAV_GROUPS.find((group) => group.labelKey === 'groupOverview');
    assert.ok(overview, 'groupOverview must stay in ADMIN_NAV_GROUPS');
    assert.deepEqual([...overview.routeIds], ['home', 'dashboard', 'usage', 'live-routing']);

    assert.ok(config.routesForRole('admin').some((route) => route.id === 'live-routing'), 'admins can open it');
    assert.equal(config.USER_ROUTE_IDS.includes('live-routing'), false);
    for (const role of ['user', undefined, null]) {
        const routes = config.routesForRole(role);
        assert.equal(routes.some((route) => route.id === 'live-routing'), false, `${role}: must not see live routing`);
        assert.deepEqual(routes.map((route) => route.id), ['home', 'usage', 'key', 'log', 'mcp'], `${role}: mobile order unchanged`);
    }
});

test('navbar labels are exact long and short names in every locale', () => {
    const expected = {
        zh_hans: ['实时路由', '路由'],
        zh_hant: ['實時路由', '路由'],
        en: ['Live Routing', 'Routing'],
    };
    for (const locale of LOCALES) {
        const [long, short] = expected[locale];
        assert.equal(dictionary(locale).navbar['live-routing'], long, `${locale}: navbar.live-routing`);
        assert.equal(dictionary(locale).navbar.short['live-routing'], short, `${locale}: navbar.short.live-routing`);
    }
});

test('all 125 liveRouting keys exist with the agreed placeholders and non-blank copy', () => {
    assert.equal(CONTRACT.length, 125);
    assert.equal(new Set(CONTRACT).size, 125, 'the contract itself must not repeat a key');

    for (const locale of LOCALES) {
        const live = dictionary(locale).liveRouting;
        assert.ok(live && typeof live === 'object' && !Array.isArray(live), `${locale}: liveRouting must be an object`);
        assert.deepEqual(Object.keys(live).sort(), CONTRACT, `${locale}: key set differs from the contract`);
        for (const key of CONTRACT) {
            const value = live[key];
            assert.equal(typeof value, 'string', `${locale}: liveRouting.${key} must be a string`);
            assert.ok(value.trim().length > 0, `${locale}: liveRouting.${key} must not be blank`);
            assert.deepEqual(placeholders(value), [...(PLACEHOLDERS[key] ?? [])].sort(), `${locale}: liveRouting.${key} placeholders`);
        }
    }
});

const MODULE_DIR = path.join(__dirname, '..', 'src', 'components', 'modules', 'live-routing');

function sourceFiles(dir) {
    return fs.readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
        const file = path.join(dir, entry.name);
        if (entry.isDirectory()) return sourceFiles(file);
        return /\.(ts|tsx)$/.test(entry.name) ? [file] : [];
    });
}

// 翻译函数别名 → 键前缀。null 表示没有显式命名空间，调用里的键名必须自带 liveRouting.。
// 绑定不限于 useTranslations 这个名字，getTranslations 或项目内的包装函数同样按命名空间算。
function translationPrefixes(source) {
    const prefixes = new Map();
    for (const match of source.matchAll(/(?:const|let|var)\s+(\w+)\s*=\s*(?:await\s+)?[\w$.]+\(\s*(['"])(liveRouting(?:\.[\w.]+)?)\2\s*\)/g)) {
        const namespace = match[3];
        prefixes.set(match[1], namespace === 'liveRouting' ? '' : `${namespace.slice('liveRouting.'.length)}.`);
    }
    for (const match of source.matchAll(/(?:const|let|var)\s+(\w+)\s*=\s*(?:await\s+)?useTranslations\(\s*\)/g)) {
        prefixes.set(match[1], null);
    }
    return prefixes;
}

// 选择表达式只取问号之后的分支，条件里的比较值（如 mode === 'user'）不当成键。
function literalKeys(argument) {
    const question = argument.indexOf('?');
    const branches = question === -1 ? argument : argument.slice(question + 1);
    return [...branches.matchAll(/['"`]([\w.]+)['"`]/g)].map((match) => match[1]);
}

// 只看每个翻译调用的第一个实参；动态片段（模板插值/变量）跳过，由零样本断言报出来。
function referencedKeys(source) {
    const references = new Set();
    // 显式全名（含标签表里的 'liveRouting.title' 字面量）同样算真实引用。
    for (const match of source.matchAll(/['"`](liveRouting\.[\w.]+)['"`]/g)) {
        references.add(match[1].slice('liveRouting.'.length));
    }
    for (const [fn, prefix] of translationPrefixes(source)) {
        const call = new RegExp(`\\b${fn}\\s*\\(([^)]*)`, 'g');
        for (const match of source.matchAll(call)) {
            for (const value of literalKeys(match[1].split(',')[0])) {
                if (prefix === null) {
                    if (value.startsWith('liveRouting.')) references.add(value.slice('liveRouting.'.length));
                } else {
                    references.add(prefix + value);
                }
            }
        }
    }
    return references;
}

test('the live-routing module only references keys that exist in zh_hans', {
    skip: fs.existsSync(MODULE_DIR) ? false : 'src/components/modules/live-routing lands with Track B; verify this scan in the cloud',
}, () => {
    const files = sourceFiles(MODULE_DIR);
    assert.ok(files.length > 0, 'live-routing module directory exists but has no .ts/.tsx files');
    const have = new Set(Object.keys(dictionary('zh_hans').liveRouting));
    const missing = [];
    let referenced = 0;
    for (const file of files) {
        for (const key of referencedKeys(fs.readFileSync(file, 'utf8'))) {
            referenced++;
            if (!have.has(key)) missing.push(`${path.relative(MODULE_DIR, file)}: liveRouting.${key}`);
        }
    }
    assert.deepEqual(missing, [], 'translation keys missing from zh_hans');
    assert.ok(referenced > 0, "no liveRouting translation references found; bind useTranslations('liveRouting') and call it with literal keys");
});
