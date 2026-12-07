const { readSplitSource } = require('./read-split-source.cjs');
const test = require('node:test');
const assert = require('node:assert/strict');
const readFileSync = readSplitSource;
const path = require('node:path');

const root = path.join(__dirname, '..');
const LOCALES = ['zh_hans', 'zh_hant', 'en'];

function read(rel) {
    return readFileSync(path.join(root, rel), 'utf8');
}

function logList(name) {
    return JSON.parse(read(`public/locale/${name}.json`)).log.list;
}

function placeholders(text) {
    return [...String(text).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort();
}

// 本片从 log/index.tsx 搬进 log.list 的文案。
const FLAT_KEYS = [
    'searchPlaceholder',
    'searchPlaceholderUser',
    'searchTitle',
    'searchTitleUser',
    'activeFilters',
    'clearSearch',
    'clearFilterAria',
    'filtersToggleOff',
    'filtersToggleOn',
    'filtersToggleAriaOff',
    'filtersToggleAriaOn',
    'dateRangeAria',
    'dateRangeTitle',
    'dateRangeFoot',
];
const FILTER_KEYS = ['endpoint', 'provider', 'model', 'allEndpoints', 'allProviders', 'allModels'];
const DATE_RANGE_IDS = ['today', 'last7Days', 'last30Days', 'all'];
// 生效筛选药丸：每一维一个键（heading 是上面的 activeFilters）。
const CHIP_KEYS = ['dateAll', 'date', 'search', 'endpoint', 'provider', 'model', 'status', 'user', 'key'];
// 每个药丸的占位符写死：文案里插错变量时立即红。
const CHIP_PLACEHOLDERS = {
    dateAll: [],
    date: ['range'],
    search: ['keyword'],
    endpoint: ['value'],
    provider: ['value'],
    model: ['model'],
    status: ['value'],
    user: ['name'],
    key: ['name'],
};

test('log.list 的筛选/搜索/日期文案三种语言都齐、都不空', () => {
    for (const name of LOCALES) {
        const list = logList(name);
        for (const key of FLAT_KEYS) {
            assert.equal(typeof list[key], 'string', `${name}: log.list.${key}`);
            assert.ok(list[key].trim().length > 0, `${name}: log.list.${key} 是空的`);
        }
        for (const key of FILTER_KEYS) {
            assert.equal(typeof list.filters[key], 'string', `${name}: log.list.filters.${key}`);
            assert.ok(list.filters[key].trim().length > 0, `${name}: log.list.filters.${key} 是空的`);
        }
        assert.deepEqual(Object.keys(list.dateRanges).sort(), [...DATE_RANGE_IDS].sort(), `${name}: dateRanges 键不对`);
        for (const id of DATE_RANGE_IDS) {
            assert.ok(list.dateRanges[id].trim().length > 0, `${name}: log.list.dateRanges.${id} 是空的`);
        }
        // 生效筛选药丸：键要齐、都不能空，占位符跟约定逐字一致。
        assert.deepEqual(Object.keys(list.chips).sort(), [...CHIP_KEYS].sort(), `${name}: chips 键不对`);
        for (const key of CHIP_KEYS) {
            assert.equal(typeof list.chips[key], 'string', `${name}: log.list.chips.${key}`);
            assert.ok(list.chips[key].trim().length > 0, `${name}: log.list.chips.${key} 是空的`);
            assert.deepEqual(placeholders(list.chips[key]), [...CHIP_PLACEHOLDERS[key]].sort(), `${name}: chips.${key} 占位符不对`);
        }
    }
});

test('改过的键 ICU 占位符三种语言咬得死一致', () => {
    const edited = [...FLAT_KEYS, ...FILTER_KEYS.map((k) => `filters.${k}`), ...DATE_RANGE_IDS.map((k) => `dateRanges.${k}`), ...CHIP_KEYS.map((k) => `chips.${k}`)];
    const at = (list, dotted) => dotted.split('.').reduce((node, part) => node[part], list);

    const baseline = logList(LOCALES[0]);
    for (const key of edited) {
        const expected = placeholders(at(baseline, key));
        for (const name of LOCALES.slice(1)) {
            assert.deepEqual(placeholders(at(logList(name), key)), expected, `${name}: ${key} 占位符和 ${LOCALES[0]} 不一致`);
        }
    }

    // 天数不是写死的 90，而是走占位符，三种语言都得带上它。
    for (const name of LOCALES) {
        assert.deepEqual(placeholders(logList(name).dateRangeTitle), ['days'], `${name}: dateRangeTitle`);
        assert.deepEqual(placeholders(logList(name).dateRangeFoot), ['days'], `${name}: dateRangeFoot`);
    }
});

test('回显筛选的 all 仍是「全部回显」，且 all 仍然省略 mismatch 查询参数', () => {
    for (const name of LOCALES) {
        const filters = logList(name).filters;
        assert.ok(filters.echoAll.trim().length > 0, `${name}: echoAll`);
        // echoAll 不能退化成跟严重程度那个「全部」一样的词，否则下拉里出现两个「全部」。
        assert.notEqual(filters.echoAll, filters.all, `${name}: echoAll 被写成了 all`);
        for (const value of ['mismatch', 'match']) {
            assert.ok(filters[value].trim().length > 0, `${name}: ${value}`);
            assert.notEqual(filters[value], filters.echoAll, `${name}: ${value} 和 echoAll 撞了`);
        }
    }

    const src = read('src/components/modules/log/index.tsx');
    // all → undefined：请求里根本不带这个参数，而不是带一个 "all" 值。
    assert.match(src, /mismatchFilter !== 'all' \? mismatchFilter === 'mismatch' : undefined/);
    // 三处日志查询 + 新增的切面（facets）查询都要带同一个 mismatch 参数，缺一处计数就和列表
    // 对不上；数量从 3 变 4，只增不减。
    assert.equal(src.match(/upstreamModelMismatch: mismatchParam/g)?.length, 4);
});

test('log/index.tsx 的筛选/搜索/日期文案都走 log.list，不再写死中文', () => {
    const src = read('src/components/modules/log/index.tsx');

    const tCalls = [
        "t('list.searchPlaceholder')",
        "t('list.searchTitle')",
        "t('list.clearSearch')",
        "t('list.clearFilterAria')",
        "t('list.filtersToggleOn')",
        "t('list.filtersToggleOff')",
        "t('list.filtersToggleAriaOn')",
        "t('list.filtersToggleAriaOff')",
        "t('list.filters.endpoint')",
        "t('list.filters.provider')",
        "t('list.filters.model')",
        "t('list.filters.allEndpoints')",
        "t('list.filters.allProviders')",
        "t('list.filters.allModels')",
        "t('list.dateRangeAria')",
        "t('list.dateRangeTitle'",
        "t('list.dateRangeFoot'",
        't(`list.dateRanges.${shortcut.id}`)',
    ];
    for (const call of tCalls) {
        assert.ok(src.includes(call), `缺少 ${call}`);
    }

    // 这些曾经写死在这几个控件上的文案，现在必须只存在于语言包里。
    const gone = [
        'placeholder="搜索请求 ID / 令牌 / 错误信息…"',
        '可搜索用户名、API Key 名',
        'aria-label="清除该筛选"',
        'aria-label="清空搜索"',
        "'收起筛选' : '展开筛选'",
        "'收起' : '筛选'",
        'aria-label="选择日期范围"',
        '选择日期（最长 90 天）',
        '最长跨 90 天',
        '<option value="">全部模型</option>',
        "label: '1天'",
        "label: '7天'",
        "label: '30天'",
        'aria-label="端点"',
        'aria-label="厂商"',
        'aria-label="模型"',
    ];
    for (const literal of gone) {
        assert.ok(!src.includes(literal), `还写死在源码里：${literal}`);
    }
});

test('选项值不动：端点/回显/日期快捷的 value 与 id 一个没改', () => {
    const src = read('src/components/modules/log/index.tsx');

    // 端点族前缀是后端匹配口径，改字就等于改协议。控件从原生 <select> 换成可搜索选择器后
    // 写法可能是 value: 'chat' 也可能是 value="chat"，所以这里只钉「值本身没变」。
    for (const value of ['chat', 'responses', 'messages', 'gemini', 'systemone']) {
        assert.match(src, new RegExp(`value[:=]\\s*['"]${value}['"]`), `端点选项少了 ${value}`);
    }
    // 回显三档的值原样（同样与写法无关：JSX option 或 options 数组都算）。
    for (const value of ['all', 'mismatch', 'match']) {
        assert.match(src, new RegExp(`value[:=]\\s*['"]${value}['"]`), `选项值丢了 ${value}`);
    }
    // 日期快捷只留 id，四个 id 与原来一致。
    assert.match(src, /const dateRangeShortcuts: Array<\{ id: LogDateRangeShortcut \}> = \[/);
    for (const id of DATE_RANGE_IDS) {
        assert.ok(src.includes(`{ id: '${id}' }`), `日期快捷少了 ${id}`);
    }
    // 日期范围上限仍然是 90 天，且由同一个常量喂给文案。
    assert.ok(src.includes('const DATE_RANGE_MAX_DAYS = 90;'));
    assert.equal(src.match(/\{ days: DATE_RANGE_MAX_DAYS \}/g)?.length, 2);
});

// 后端普通用户（userProjection，见 internal/op/log_user_projection.go）只拿
// request_api_key_name / request_model_name / request_endpoint / request_path /
// session_key 这几列 + 纯数字日志 ID 做匹配；用户名、渠道名、实际模型、错误正文都是
// 管理员才有的。所以两种角色不能共用一句 title/placeholder：普通用户看到的
// 必须只写真实能搜到的东西，不提管理员专有字段。
const USER_FORBIDDEN_TOKENS = {
    zh_hans: ['用户名', '渠道', '实际模型', '错误信息', '渠道 ID'],
    zh_hant: ['使用者名稱', '渠道', '實際模型', '錯誤訊息', '渠道 ID'],
    en: ['user name', 'channel', 'actual model', 'error message', 'channel ID'],
};
// 普通用户真能搜的维度（对应后端 relayLogUserSearchCond 的列 + 纯数字日志 ID）。
const USER_REQUIRED_TOKENS = {
    zh_hans: ['日志 ID', 'Key 名', '模型', '端点', '路径', '会话 Key'],
    zh_hant: ['日誌 ID', 'Key 名稱', '模型', '端點', '路徑', '工作階段 Key'],
    en: ['log ID', 'key name', 'model', 'endpoint', 'path', 'session key'],
};

test('普通用户的搜索文案只写真实能搜的字段，不提管理员专有字段', () => {
    for (const name of LOCALES) {
        const list = logList(name);
        for (const key of ['searchTitleUser', 'searchPlaceholderUser']) {
            const text = list[key];
            for (const forbidden of USER_FORBIDDEN_TOKENS[name]) {
                assert.ok(!text.includes(forbidden), `${name}: log.list.${key} 不该提管理员才有的「${forbidden}」`);
            }
        }
        // title 必须把普通用户真能搜的维度说全，不能只丢个含糊的名字。
        const title = list.searchTitleUser;
        for (const token of USER_REQUIRED_TOKENS[name]) {
            assert.ok(title.includes(token), `${name}: searchTitleUser 漏了 ${token}`);
        }
    }
});

test('log/index.tsx 按角色取搜索文案：管理员用全量、普通用户用真实能搜的', () => {
    const src = read('src/components/modules/log/index.tsx');
    assert.ok(src.includes("title={isAdmin ? t('list.searchTitle') : t('list.searchTitleUser')}"), 'title 要按角色分');
    assert.ok(src.includes("placeholder={isAdmin ? t('list.searchPlaceholder') : t('list.searchPlaceholderUser')}"), 'placeholder 要按角色分');
});

test('生效筛选的标题与药丸都走 log.list，源码里不再写死中文', () => {
    const src = read('src/components/modules/log/index.tsx');

    const tCalls = [
        "t('list.activeFilters')",
        "t('list.chips.dateAll')",
        "t('list.chips.date'",
        "t('list.chips.search'",
        "t('list.chips.endpoint'",
        "t('list.chips.provider'",
        "t('list.chips.model'",
        "t('list.chips.status'",
        "t('list.chips.user'",
        "t('list.chips.key'",
    ];
    for (const call of tCalls) {
        assert.ok(src.includes(call), `缺少 ${call}`);
    }

    // 之前这十条中文直接写在 activePills 里，换成别的语言就还是中文。
    const gone = [
        '>生效筛选<',
        "label: '全部日期'",
        'label: `日期 ${dl}`',
        'label: `搜索 "${searchKeyword.trim()}"`',
        'label: `接口 ${selectedEndpoint}`',
        'label: `厂商 ${',
        'label: `模型 ${selectedModel}`',
        'label: `状态 ${',
        'label: `用户 ${',
        'label: `Key ${',
    ];
    for (const literal of gone) {
        assert.ok(!src.includes(literal), `还写死在源码里：${literal}`);
    }
});
