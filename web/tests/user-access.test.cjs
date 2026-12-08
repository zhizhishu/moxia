const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const { load } = require('./load-typescript.cjs');

const readSrc = (rel) => fs.readFileSync(path.resolve(__dirname, '..', rel), 'utf8');
const USER_COMPONENTS = 'src/components/modules/user/components/';

const { clientLabel, accessBadge, lastAccess, windowParts, isNewInWindow, shortList, accessRuleParts } = load('src/components/modules/user/lib/access.ts');

test('客户端名：认得出的给名字 + 版本，认不出的照原文，没带 UA 是 undefined', () => {
    assert.equal(clientLabel('claude-cli/2.0.1 (external, cli)'), 'Claude CLI 2.0.1');
    assert.equal(clientLabel('codex_cli_rs/0.50.0 (Mac OS 15.1; arm64)'), 'Codex CLI 0.50.0');
    assert.equal(clientLabel('CherryStudio/1.5.2'), 'Cherry Studio 1.5.2');
    assert.equal(clientLabel('Mozilla/5.0 (Macintosh)'), '浏览器');
    assert.equal(clientLabel('my-tool/3.1 (+https://github.com/x/y)'), 'my-tool/3.1');
    assert.equal(clientLabel(''), undefined);
    assert.equal(clientLabel(undefined), undefined);
});

test('徽章：IP 过多优先，IP 和客户端一起换合成一个', () => {
    assert.equal(accessBadge([]), null);
    assert.equal(accessBadge(undefined), null);
    assert.equal(accessBadge([{ kind: 'new_ip' }]), 'newIP');
    assert.equal(accessBadge([{ kind: 'new_client' }]), 'newClient');
    assert.equal(accessBadge([{ kind: 'new_ip' }, { kind: 'new_client' }]), 'ipAndClient');
    assert.equal(accessBadge([{ kind: 'many_ips' }, { kind: 'new_client' }]), 'manyIPs');
});

test('最近调用：来源表更新就用它（带客户端），否则退回用户表的 last_relay', () => {
    const s = { last: { ip: '1.1.1.1', user_agent: 'claude-cli/2.0.1', api_key_id: 3, api_key_name: 'k', at: 200 } };
    assert.deepEqual(lastAccess({ last_relay_at: 100, last_relay_ip: '9.9.9.9' }, s), { ip: '1.1.1.1', userAgent: 'claude-cli/2.0.1', keyName: 'k', at: 200 });
    assert.deepEqual(lastAccess({ last_relay_at: 300, last_relay_ip: '1.1.1.1' }, s), { ip: '1.1.1.1', userAgent: 'claude-cli/2.0.1', at: 300 });
    assert.deepEqual(lastAccess({ last_relay_at: 300, last_relay_ip: '9.9.9.9' }, s), { ip: '9.9.9.9', userAgent: undefined, at: 300 });
    assert.equal(lastAccess({ last_relay_at: 0 }, undefined), null);
});

test('窗口文案与「新」标记', () => {
    assert.deepEqual(windowParts(3600), { unit: 'hours', n: 1 });
    assert.deepEqual(windowParts(1800), { unit: 'minutes', n: 30 });
    assert.equal(isNewInWindow(1000, 1000 + 3600, 3600), true);
    assert.equal(isNewInWindow(1000, 1000 + 3601, 3600), false);
    assert.deepEqual(shortList(['a', 'b', 'c', 'd', 'e']), { shown: ['a', 'b', 'c'], rest: 2 });
});

// 与后端 model.UserAccessAlertPreset 相同的四档（后端 TestUserAccessAlertLevels 钉住判定，这里钉住说明文字）。
const PRESETS = {
    off: { window_sec: 3600, many_ips: 0, new_ip: false, new_client: false, ipv4_prefix: 32 },
    loose: { window_sec: 3600, many_ips: 11, new_ip: false, new_client: false, ipv4_prefix: 24 },
    standard: { window_sec: 3600, many_ips: 3, new_ip: true, new_client: true, ipv4_prefix: 32 },
    strict: { window_sec: 3600, many_ips: 2, new_ip: true, new_client: true, ipv4_prefix: 32 },
};

test('风控等级说明：每一档列出的就是它真正会报的', () => {
    const keys = (cfg) => accessRuleParts(cfg).map((p) => p.key);
    assert.deepEqual(keys(PRESETS.off), ['off']);
    assert.deepEqual(keys(PRESETS.loose), ['manyIPs', 'group24']);
    assert.equal(accessRuleParts(PRESETS.loose)[0].n, 11);
    assert.deepEqual(keys(PRESETS.standard), ['manyIPs', 'newIP', 'newClient', 'group32']);
    assert.equal(accessRuleParts(PRESETS.standard)[0].n, 3);
    // 严格：任意第 2 个 IP 已经算「IP 过多」，不再单列「新 IP」。
    assert.deepEqual(keys(PRESETS.strict), ['manyIPs', 'newClient', 'group32']);
    assert.equal(accessRuleParts(PRESETS.strict)[0].n, 2);
    assert.deepEqual(keys(undefined), ['off']);
});

// ---- 抽屉三态：pending / error+retry / success-empty 必须是互斥分支（不能拿 !data 当 loading） ----
const THREE_STATE_FILES = [
    ['user-access.tsx', readSrc(`${USER_COMPONENTS}user-access.tsx`)],
    ['user-client.tsx', readSrc(`${USER_COMPONENTS}user-client.tsx`)],
    ['user-usage-tab.tsx', readSrc(`${USER_COMPONENTS}user-usage-tab.tsx`)],
    ['key/guest/guest-detail.tsx', readSrc('src/components/modules/key/guest/guest-detail.tsx')],
];

test('抽屉三态：每个数据面板都把加载、失败、空态分开，失败带真实原因和重试', () => {
    const helper = readSrc(`${USER_COMPONENTS}query-state.tsx`);
    // 失败原因走共享 helper，且按钮真的调用 refetch；重试中禁用，避免连点。
    assert.match(helper, /getApiErrorMessage\(error, fallback\)/);
    assert.match(helper, /t\('retry'\)/);
    assert.match(helper, /disabled=\{retrying\}/);
    for (const [name, source] of THREE_STATE_FILES) {
        assert.match(source, /LoadPending/, `${name}: pending 必须用显式加载态`);
        assert.match(source, /LoadFailure/, `${name}: 失败必须用带原因的失败态`);
        assert.match(source, /isError/, `${name}: 必须显式判断查询失败`);
        assert.match(source, /refetch\(\)/, `${name}: 失败态必须能重试`);
        assert.doesNotMatch(source, /isLoading\s*\|\|\s*!data/, `${name}: 不能把「还没数据」当成 endless loading`);
        assert.doesNotMatch(source, /isLoading\s*\|\|\s*!query\.data/, `${name}: 不能把「还没数据」当成 endless loading`);
    }
    // 成功但没有记录时仍是空态，不是错误态。
    assert.match(readSrc(`${USER_COMPONENTS}user-access.tsx`), /if \(!data\.last\)/);
    assert.match(readSrc(`${USER_COMPONENTS}user-client.tsx`), /if \(all\.length === 0\)/);
    assert.match(readSrc('src/components/modules/key/guest/guest-detail.tsx'), /if \(!data\.last\)/);
    // user-usage-tab 的主查询失败不落到空图表；他们的 Key 列表也单独给失败/重试。
    const usageTab = readSrc(`${USER_COMPONENTS}user-usage-tab.tsx`);
    assert.match(usageTab, /if \(!usage\) \{[\s\S]*?<LoadFailure/);
    assert.match(usageTab, /keysError \? \([\s\S]*?<LoadFailure/);
});

test('错误横幅可达：有数据时保留内联失败+重试，无数据才整块失败，不出现不可达分支', () => {
    const files = [
        ['user-access.tsx', readSrc(`${USER_COMPONENTS}user-access.tsx`)],
        ['user-client.tsx', readSrc(`${USER_COMPONENTS}user-client.tsx`)],
        ['user-usage-tab.tsx', readSrc(`${USER_COMPONENTS}user-usage-tab.tsx`)],
        ['guest-detail.tsx', readSrc('src/components/modules/key/guest/guest-detail.tsx')],
        ['key-usage-tab.tsx', readSrc('src/components/modules/key/components/key-usage-tab.tsx')],
    ];
    for (const [name, source] of files) {
        assert.doesNotMatch(source, /if \(isError \|\| !data\)/, `${name}: 早退后仍写 isError 横幅会不可达`);
        assert.doesNotMatch(source, /isError \|\| !usage/, `${name}: usage 面板同理`);
    }
    // 有数据时只多一条内联错误条；无数据时才是整块失败页。
    assert.match(readSrc(`${USER_COMPONENTS}user-access.tsx`), /if \(!data\) \{[\s\S]*?<LoadFailure/);
    assert.match(readSrc(`${USER_COMPONENTS}user-client.tsx`), /if \(!data\) \{[\s\S]*?<LoadFailure/);
    assert.match(readSrc('src/components/modules/key/guest/guest-detail.tsx'), /if \(!data\) \{[\s\S]*?<LoadFailure/);
    assert.match(readSrc('src/components/modules/key/components/key-usage-tab.tsx'), /!usage \?[\s\S]*?<LoadFailure/);
    assert.match(readSrc(`${USER_COMPONENTS}user-usage-tab.tsx`), /if \(!usage\) \{[\s\S]*?<LoadFailure/);
    // 有数据时恰好一条内联错误条（不是整块失败页，也不是重复的两条）。
    assert.match(readSrc(`${USER_COMPONENTS}user-access.tsx`), /\{isError && <LoadFailure/);
    assert.match(readSrc(`${USER_COMPONENTS}user-client.tsx`), /\{isError && <LoadFailure/);
    const guest = readSrc('src/components/modules/key/guest/guest-detail.tsx');
    assert.match(guest, /\{isError && data && <LoadFailure/);
    assert.match(guest, /\{isError && <LoadFailure/);
    assert.match(readSrc('src/components/modules/key/components/key-usage-tab.tsx'), /\{isError && usage && <LoadFailure/);
    assert.match(readSrc(`${USER_COMPONENTS}user-usage-tab.tsx`), /\{Boolean\(error\) && <LoadFailure/);
});

test('用户/Key 查询键按当前会话分域，失效只命中本会话且保留原前缀', () => {
    const access = readSrc('src/api/endpoints/user/access.ts');
    const management = readSrc('src/api/endpoints/user/management.ts');
    assert.match(access, /const viewer = useAuthStore\(\(state\) => state\.sessionId\);/);
    for (const key of [
        "['users', 'access', viewer]",
        "['users', 'access', 'detail', viewer, id]",
        "['users', 'telemetry', viewer, userId ?? 0, userId ? 0 : apiKeyId ?? 0]",
        "['users', 'access', 'config', viewer]",
    ]) assert.ok(access.includes(key), `access.ts 缺会话域键：${key}`);
    assert.match(management, /const viewer = useAuthStore\(\(state\) => state\.sessionId\);/);
    for (const key of [
        "['users', 'list', viewer]",
        "['users', 'balance-log', viewer, id, limit]",
        "['users', 'usage', viewer, id, range]",
    ]) assert.ok(management.includes(key), `management.ts 缺会话域键：${key}`);
    // mutation 失效保留原 broad 前缀，并且 predicate 排除其它会话。
    assert.match(management, /getViewerScope\(\)/);
    assert.match(management, /predicate: \(query\) => query\.queryKey\.includes\(viewer\)/);
    assert.match(management, /invalidateViewerQueries\(queryClient, \['users'\]\)/);
    assert.match(management, /invalidateViewerQueries\(queryClient, \['users', 'list'\]\)/);
    assert.doesNotMatch(management, /queryKey: \['users', 'list'\]/);
    // Key 页的「我的状态」也按会话分域，兑换后写缓存必须用同一个键。
    const keyPage = readSrc('src/components/modules/key/index.tsx');
    const redeemUserCode = readSrc('src/components/modules/key/components/redeem-code-dialog.tsx');
    assert.match(keyPage, /queryKey: \['user', 'status', viewer\]/);
    assert.match(redeemUserCode, /setQueryData\(\['user', 'status', viewer\], user\)/);
});

test('兑换码删除是二次确认：先选中目标，带取消和 pending 保护，不再点一下直接删', () => {
    const redeem = readSrc(`${USER_COMPONENTS}redeem-dialog.tsx`);
    assert.match(redeem, /const \[deleteTarget, setDeleteTarget\] = useState<RedeemCode \| null>\(null\)/);
    assert.match(redeem, /onClick=\{\(\) => setDeleteTarget\(code\)\}/);
    assert.doesNotMatch(redeem, /onClick=\{\(\) => remove\.mutate\(code\.id\)\}/);
    assert.match(redeem, /<ConfirmDialog[\s\S]*?open=\{deleteTarget !== null\}/);
    assert.match(redeem, /<ConfirmDialog[\s\S]*?confirmLabel=\{t\('delete'\)\}/);
    assert.match(redeem, /<ConfirmDialog[\s\S]*?pending=\{remove\.isPending\}/);
    assert.match(redeem, /onOpenChange=\{\(next\) => \{ if \(!next\) setDeleteTarget\(null\); \}\}/);
});

test('风控等级说明：自定义按填的数拼，全关等于不提示', () => {
    const keys = (cfg) => accessRuleParts(cfg).map((p) => p.key);
    assert.deepEqual(keys({ window_sec: 600, many_ips: 0, new_ip: true, new_client: false, ipv4_prefix: 24 }), ['newIP', 'group24']);
    assert.equal(accessRuleParts({ window_sec: 600, many_ips: 0, new_ip: true, new_client: false, ipv4_prefix: 24 })[0].windowSec, 600);
    assert.deepEqual(keys({ window_sec: 600, many_ips: 0, new_ip: false, new_client: true, ipv4_prefix: 24 }), ['newClient']);
    assert.deepEqual(keys({ window_sec: 600, many_ips: 0, new_ip: false, new_client: false, ipv4_prefix: 32 }), ['off']);
    assert.deepEqual(keys({ window_sec: 0, many_ips: 3, new_ip: true, new_client: true, ipv4_prefix: 32 }), ['off']);
});

test('抽屉错误/重试只复用现有三语 key，不新增 locale 依赖', () => {
    const at = (obj, dotted) => dotted.split('.').reduce((node, key) => node?.[key], obj);
    const locales = ['zh_hans', 'zh_hant', 'en'].map((name) => JSON.parse(readSrc(`public/locale/${name}.json`)));
    for (const dotted of ['user.toast.failed', 'user.usage.costTip', 'keys.toast.failed', 'keys.guest.toast.failed', 'usageReport.retry']) {
        for (const [index, locale] of locales.entries()) {
            const value = at(locale, dotted);
            assert.equal(typeof value, 'string', `${['zh_hans', 'zh_hant', 'en'][index]}.json 缺 ${dotted}`);
            assert.ok(value.trim().length > 0, `${dotted} 不能为空`);
        }
    }
});
